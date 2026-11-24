package mihomo

import (
	"bytes"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"geoip/lib"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
	"github.com/oschwald/maxminddb-golang/v2/mmdbdata"
)

func buildMetaDB(t *testing.T, records map[string]mmdbtype.DataType) []byte {
	t.Helper()
	db, err := mmdbwriter.New(mmdbwriter.Options{
		DatabaseType:            "Meta-geoip0",
		DisableIPv4Aliasing:     true,
		IncludeReservedNetworks: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for prefix, record := range records {
		_, network, err := net.ParseCIDR(prefix)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Insert(network, record); err != nil {
			t.Fatalf("Insert(%s): %v", prefix, err)
		}
	}
	var buf bytes.Buffer
	if _, err := db.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNewMetaDBIn(t *testing.T) {
	tests := []struct {
		name  string
		opts  []lib.InputOption
		check func(t *testing.T, m *metadb_in)
	}{
		{
			name: "defaults",
			opts: []lib.InputOption{nil},
			check: func(t *testing.T, m *metadb_in) {
				if m.URI != defaultMetaDBInputFile || m.Want != nil || m.OnlyIPType != "" {
					t.Fatalf("unexpected defaults: %+v", m)
				}
				if m.GetType() != TypeMetaDBIn || m.GetAction() != lib.ActionAdd || m.GetDescription() != DescMetaDBIn {
					t.Fatalf("unexpected getters: %s %s %s", m.GetType(), m.GetAction(), m.GetDescription())
				}
			},
		},
		{
			name: "blank uri falls back to default",
			opts: []lib.InputOption{WithMetaDBURI("custom.metadb"), WithMetaDBURI("   ")},
			check: func(t *testing.T, m *metadb_in) {
				if m.URI != defaultMetaDBInputFile {
					t.Fatalf("URI = %q, want %q", m.URI, defaultMetaDBInputFile)
				}
			},
		},
		{
			name: "all options",
			opts: []lib.InputOption{
				WithMetaDBURI(" custom.metadb "),
				WithMetaDBInWantedList([]string{" cn ", "US", "  ", ""}),
				WithMetaDBInOnlyIPType(lib.IPv6),
			},
			check: func(t *testing.T, m *metadb_in) {
				if m.URI != "custom.metadb" {
					t.Errorf("URI = %q, want custom.metadb", m.URI)
				}
				if !maps.Equal(m.Want, map[string]bool{"CN": true, "US": true}) {
					t.Errorf("Want = %v", m.Want)
				}
				if m.OnlyIPType != lib.IPv6 {
					t.Errorf("OnlyIPType = %q, want %q", m.OnlyIPType, lib.IPv6)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv, err := NewMetaDBIn(lib.ActionAdd, tt.opts...)
			if err != nil {
				t.Fatalf("NewMetaDBIn() error = %v", err)
			}
			tt.check(t, conv.(*metadb_in))
		})
	}
}

func TestNewMetaDBInFromBytes(t *testing.T) {
	tests := []struct {
		name    string
		action  lib.Action
		data    string
		wantErr bool
		check   func(t *testing.T, m *metadb_in)
	}{
		{
			name:   "empty data",
			action: lib.ActionAdd,
			check: func(t *testing.T, m *metadb_in) {
				if m.URI != defaultMetaDBInputFile || len(m.Want) != 0 || m.OnlyIPType != "" {
					t.Fatalf("unexpected: %+v", m)
				}
			},
		},
		{
			name:   "empty json object",
			action: lib.ActionRemove,
			data:   `{}`,
			check: func(t *testing.T, m *metadb_in) {
				if m.GetAction() != lib.ActionRemove || m.URI != defaultMetaDBInputFile {
					t.Fatalf("unexpected: %+v", m)
				}
			},
		},
		{
			name:   "full config",
			action: lib.ActionAdd,
			data:   `{"uri":" https://example.com/geoip.metadb ","wantedList":["cn"," jp "],"onlyIPType":"ipv4"}`,
			check: func(t *testing.T, m *metadb_in) {
				if m.URI != "https://example.com/geoip.metadb" || !maps.Equal(m.Want, map[string]bool{"CN": true, "JP": true}) || m.OnlyIPType != lib.IPv4 {
					t.Fatalf("unexpected: %+v", m)
				}
			},
		},
		{name: "invalid json", action: lib.ActionAdd, data: `{`, wantErr: true},
		{name: "wrong field type", action: lib.ActionAdd, data: `{"wantedList":"cn"}`, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv, err := NewMetaDBInFromBytes(tt.action, []byte(tt.data))
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewMetaDBInFromBytes() error = %v", err)
			}
			tt.check(t, conv.(*metadb_in))
		})
	}
}

func TestMetaDBIn_Input(t *testing.T) {
	data := buildMetaDB(t, map[string]mmdbtype.DataType{
		"192.0.2.0/25":     mmdbtype.String(" cN "),
		"192.0.2.128/25":   mmdbtype.Slice{mmdbtype.String("cn"), mmdbtype.String(" CN "), mmdbtype.String(" US "), mmdbtype.String(" ")},
		"198.51.100.0/24":  mmdbtype.String(" cN "),
		"203.0.113.0/25":   mmdbtype.String("   "),
		"203.0.113.128/25": mmdbtype.Slice{},
		"2001:db8::/32":    mmdbtype.Slice{mmdbtype.String("cn"), mmdbtype.String("us")},
	})
	path := filepath.Join(t.TempDir(), "input.metadb")
	writeFile(t, path, data)

	t.Run("local file with scalar and array records", func(t *testing.T) {
		in, err := NewMetaDBIn(lib.ActionAdd, WithMetaDBURI(path))
		if err != nil {
			t.Fatal(err)
		}
		container, err := in.Input(lib.NewContainer())
		if err != nil {
			t.Fatal(err)
		}
		if got := container.Len(); got != 2 {
			t.Fatalf("got %d entries, want 2", got)
		}
		assertCIDRs(t, entryCIDRs(t, container, "CN"), []string{"192.0.2.0/24", "198.51.100.0/24", "2001:db8::/32"})
		assertCIDRs(t, entryCIDRs(t, container, "US"), []string{"192.0.2.128/25", "2001:db8::/32"})
	})

	t.Run("remote file with category and address family filters", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(data)
		}))
		t.Cleanup(server.Close)

		in, err := NewMetaDBIn(lib.ActionAdd,
			WithMetaDBURI(server.URL),
			WithMetaDBInWantedList([]string{" cn "}),
			WithMetaDBInOnlyIPType(lib.IPv6),
		)
		if err != nil {
			t.Fatal(err)
		}
		container, err := in.Input(lib.NewContainer())
		if err != nil {
			t.Fatal(err)
		}
		if got := container.Len(); got != 1 {
			t.Fatalf("got %d entries, want 1", got)
		}
		assertCIDRs(t, entryCIDRs(t, container, "CN"), []string{"2001:db8::/32"})
	})

	t.Run("remove selected prefixes", func(t *testing.T) {
		in, err := NewMetaDBIn(lib.ActionRemove,
			WithMetaDBURI(path),
			WithMetaDBInWantedList([]string{"us"}),
		)
		if err != nil {
			t.Fatal(err)
		}
		container := newTestContainer(t, map[string][]string{
			"US": {"192.0.2.0/24", "2001:db8::/32"},
			"CN": {"192.0.2.0/24"},
		})
		got, err := in.Input(container)
		if err != nil {
			t.Fatal(err)
		}
		assertCIDRs(t, entryCIDRs(t, got, "US"), []string{"192.0.2.0/25"})
		assertCIDRs(t, entryCIDRs(t, got, "CN"), []string{"192.0.2.0/24"})
	})
}

func TestMetaDBIn_InputErrors(t *testing.T) {
	badRecord := buildMetaDB(t, map[string]mmdbtype.DataType{"192.0.2.0/24": mmdbtype.Uint32(42)})
	badArrayElement := buildMetaDB(t, map[string]mmdbtype.DataType{
		"192.0.2.0/24": mmdbtype.Slice{mmdbtype.String("cn"), mmdbtype.Uint32(7)},
	})
	valid := buildMetaDB(t, map[string]mmdbtype.DataType{"192.0.2.0/24": mmdbtype.String("cn")})
	tests := []struct {
		name      string
		action    lib.Action
		data      []byte
		wanted    []string
		wantErr   error
		invalidDB bool
		message   string
	}{
		{name: "missing file", action: lib.ActionAdd, wantErr: os.ErrNotExist},
		{name: "invalid database", action: lib.ActionAdd, data: []byte("not an MMDB"), invalidDB: true},
		{name: "unsupported record", action: lib.ActionAdd, data: badRecord, message: "decode metadb record for network 192.0.2.0/24"},
		{name: "unsupported array element", action: lib.ActionAdd, data: badArrayElement, message: "decode metadb record for network 192.0.2.0/24"},
		{name: "no matching categories", action: lib.ActionAdd, data: valid, wanted: []string{"US"}, message: "no entry is generated"},
		{name: "unknown action", action: lib.Action("unknown"), data: valid, wantErr: lib.ErrUnknownAction},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input.metadb")
			if tt.data != nil {
				writeFile(t, path, tt.data)
			}
			in, err := NewMetaDBIn(tt.action, WithMetaDBURI(path), WithMetaDBInWantedList(tt.wanted))
			if err != nil {
				t.Fatal(err)
			}
			_, err = in.Input(lib.NewContainer())
			if err == nil || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("Input() error = %v, want %v with message containing %q", err, tt.wantErr, tt.message)
			}
			if tt.invalidDB {
				if _, ok := errors.AsType[mmdbdata.InvalidDatabaseError](err); !ok {
					t.Fatalf("Input() error = %v, want InvalidDatabaseError", err)
				}
			}
		})
	}
}
