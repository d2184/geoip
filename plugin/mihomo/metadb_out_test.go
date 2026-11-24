package mihomo

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"geoip/lib"

	"github.com/maxmind/mmdbwriter/mmdbtype"
	mihomoMMDB "github.com/metacubex/mihomo/component/mmdb"
)

func TestNewMetaDBOut(t *testing.T) {
	tests := []struct {
		name string
		opts []lib.OutputOption
		want *metadb_out
	}{
		{
			name: "defaults",
			opts: []lib.OutputOption{nil},
			want: &metadb_out{
				Type: TypeMetaDBOut, Action: lib.ActionOutput, Description: DescMetaDBOut,
				OutputName: defaultMetaDBOutputName, OutputDir: defaultMetaDBOutputDir,
			},
		},
		{
			name: "blank output name and dir fall back to defaults",
			opts: []lib.OutputOption{
				WithMetaDBOutputName("custom.metadb"), WithMetaDBOutputName("  "),
				WithMetaDBOutputDir("custom"), WithMetaDBOutputDir("  "),
			},
			want: &metadb_out{
				Type: TypeMetaDBOut, Action: lib.ActionOutput, Description: DescMetaDBOut,
				OutputName: defaultMetaDBOutputName, OutputDir: defaultMetaDBOutputDir,
			},
		},
		{
			name: "all options",
			opts: []lib.OutputOption{
				WithMetaDBOutputName(" tidy.metadb "),
				WithMetaDBOutputDir(" dir "),
				WithMetaDBOutWantedList([]string{"cn"}),
				WithMetaDBOutExcludedList([]string{"us"}),
				WithMetaDBOutOnlyIPType(lib.IPv4),
			},
			want: &metadb_out{
				Type: TypeMetaDBOut, Action: lib.ActionOutput, Description: DescMetaDBOut,
				OutputName: "tidy.metadb", OutputDir: "dir",
				Want: []string{"cn"}, Exclude: []string{"us"}, OnlyIPType: lib.IPv4,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv, err := NewMetaDBOut(lib.ActionOutput, tt.opts...)
			if err != nil {
				t.Fatal(err)
			}
			got := conv.(*metadb_out)
			if got.Type != tt.want.Type || got.Action != tt.want.Action || got.Description != tt.want.Description ||
				got.OutputName != tt.want.OutputName || got.OutputDir != tt.want.OutputDir ||
				!slices.Equal(got.Want, tt.want.Want) || !slices.Equal(got.Exclude, tt.want.Exclude) ||
				got.OnlyIPType != tt.want.OnlyIPType {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			if got.GetType() != TypeMetaDBOut || got.GetAction() != lib.ActionOutput || got.GetDescription() != DescMetaDBOut {
				t.Fatal("unexpected getter results")
			}
		})
	}
}

func TestNewMetaDBOutFromBytes(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr bool
		want    *metadb_out
	}{
		{name: "empty", data: "", want: &metadb_out{OutputName: defaultMetaDBOutputName, OutputDir: defaultMetaDBOutputDir}},
		{name: "invalid json", data: "{", wantErr: true},
		{name: "wrong field type", data: `{"wantedList":"cn"}`, wantErr: true},
		{
			name: "full",
			data: `{"outputName":"custom.metadb","outputDir":"dir","wantedList":["cn"],"excludedList":["us"],"onlyIPType":"ipv6"}`,
			want: &metadb_out{OutputName: "custom.metadb", OutputDir: "dir", Want: []string{"cn"}, Exclude: []string{"us"}, OnlyIPType: lib.IPv6},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv, err := NewMetaDBOutFromBytes(lib.ActionOutput, []byte(tt.data))
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := conv.(*metadb_out)
			if got.OutputName != tt.want.OutputName || got.OutputDir != tt.want.OutputDir ||
				!slices.Equal(got.Want, tt.want.Want) || !slices.Equal(got.Exclude, tt.want.Exclude) ||
				got.OnlyIPType != tt.want.OnlyIPType {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestMetaDBOut_filterEntries(t *testing.T) {
	c := newTestContainer(t, map[string][]string{
		"CN": {"1.0.0.0/24"},
		"US": {"8.8.8.0/24"},
		"JP": {"2.0.0.0/24"},
	})

	tests := []struct {
		name    string
		want    []string
		exclude []string
		expect  []string
	}{
		{name: "all sorted", expect: []string{"CN", "JP", "US"}},
		{name: "exclude", exclude: []string{" us ", ""}, expect: []string{"CN", "JP"}},
		{name: "wanted sorted", want: []string{"us", " cn ", ""}, expect: []string{"CN", "US"}},
		{name: "wanted deduplicated", want: []string{"us", "cn", "CN", " us "}, expect: []string{"CN", "US"}},
		{name: "wanted includes missing", want: []string{"xx"}, expect: []string{"XX"}},
		{name: "wanted all excluded", want: []string{"cn"}, exclude: []string{"CN"}, expect: []string{}},
		{name: "wanted only blanks", want: []string{" ", ""}, expect: []string{"CN", "JP", "US"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &metadb_out{Want: tt.want, Exclude: tt.exclude}
			got := m.filterEntries(c)
			if !slices.Equal(got, tt.expect) {
				t.Fatalf("got %v, want %v", got, tt.expect)
			}
		})
	}
}

func TestMetaDBOut_Output(t *testing.T) {
	container := newTestContainer(t, map[string][]string{
		"CN": {"192.0.2.0/24", "2001:db8::/32"},
		"DE": {"192.0.2.192/26", "2001:db8:1:8000::/49"},
		"JP": {"192.0.2.128/25", "2001:db8:1::/48"},
		"US": {"192.0.2.128/25", "2001:db8:1::/48"},
	})
	tests := []struct {
		name string
		opts []lib.OutputOption
		want map[string][]string
	}{
		{
			name: "overlapping IPv4 and IPv6 categories",
			want: map[string][]string{
				"192.0.2.1":          {"cn"},
				"192.0.2.129":        {"cn", "jp", "us"},
				"192.0.2.193":        {"cn", "de", "jp", "us"},
				"2001:db8:2::1":      {"cn"},
				"2001:db8:1::1":      {"cn", "jp", "us"},
				"2001:db8:1:8000::1": {"cn", "de", "jp", "us"},
				"198.51.100.1":       nil,
			},
		},
		{
			name: "wanted categories, exclusions and IPv4 only",
			opts: []lib.OutputOption{
				WithMetaDBOutWantedList([]string{" cn ", "jP", "elsewhere"}),
				WithMetaDBOutExcludedList([]string{" jp "}),
				WithMetaDBOutOnlyIPType(lib.IPv4),
			},
			want: map[string][]string{
				"192.0.2.193":   {"cn"},
				"2001:db8:1::1": nil,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			out, err := NewMetaDBOut(lib.ActionOutput, append([]lib.OutputOption{WithMetaDBOutputDir(dir)}, tt.opts...)...)
			if err != nil {
				t.Fatal(err)
			}
			if err := out.Output(container); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "geoip.metadb")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !mihomoMMDB.Verify(path) {
				t.Fatal("Mihomo could not verify the generated database")
			}
			// Mihomo stores the reader in a process-wide singleton.
			mihomoMMDB.ReloadIP()
			t.Cleanup(mihomoMMDB.ReloadIP)
			mihomoMMDB.LoadFromBytes(data)
			reader := mihomoMMDB.IPInstance()
			if got := reader.Metadata.DatabaseType; got != "Meta-geoip0" {
				t.Errorf("database type = %q, want Meta-geoip0", got)
			}
			for addr, want := range tt.want {
				got := reader.LookupCode(net.ParseIP(addr))
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("Mihomo LookupCode(%s) = %v, want %v", addr, got, want)
				}
			}
		})
	}
}

func TestMetaDBOut_EmptyContainer(t *testing.T) {
	dir := t.TempDir()
	out, err := NewMetaDBOut(lib.ActionOutput, WithMetaDBOutputDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Output(lib.NewContainer()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "geoip.metadb")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty output: Stat() error = %v, want %v", err, os.ErrNotExist)
	}
}

func TestMetaDBOut_NoFileAndErrors(t *testing.T) {
	container := newTestContainer(t, map[string][]string{
		"CN": {"192.0.2.0/24"},
		"US": {"198.51.100.0/24"},
	})

	t.Run("all wanted excluded writes no file", func(t *testing.T) {
		dir := t.TempDir()
		out, err := NewMetaDBOut(lib.ActionOutput,
			WithMetaDBOutputDir(dir),
			WithMetaDBOutWantedList([]string{"cn"}),
			WithMetaDBOutExcludedList([]string{"CN"}),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := out.Output(container); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "geoip.metadb")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Stat() error = %v, want %v", err, os.ErrNotExist)
		}
	})

	t.Run("no prefixes matching onlyIPType writes no file", func(t *testing.T) {
		dir := t.TempDir()
		out, err := NewMetaDBOut(lib.ActionOutput,
			WithMetaDBOutputDir(dir),
			WithMetaDBOutOnlyIPType(lib.IPv6),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := out.Output(container); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "geoip.metadb")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Stat() error = %v, want %v", err, os.ErrNotExist)
		}
	})

	t.Run("output dir is a file", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "file")
		writeFile(t, file, []byte("x"))
		out, err := NewMetaDBOut(lib.ActionOutput, WithMetaDBOutputDir(file))
		if err != nil {
			t.Fatal(err)
		}
		err = out.Output(container)
		if err == nil || !strings.Contains(err.Error(), "[type metadb | action output]") {
			t.Fatalf("Output() error = %v, want wrapped error", err)
		}
	})

	t.Run("output file path is a directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "geoip.metadb"), 0755); err != nil {
			t.Fatal(err)
		}
		out, err := NewMetaDBOut(lib.ActionOutput, WithMetaDBOutputDir(dir))
		if err != nil {
			t.Fatal(err)
		}
		err = out.Output(container)
		if err == nil || !strings.Contains(err.Error(), "[type metadb | action output]") {
			t.Fatalf("Output() error = %v, want wrapped error", err)
		}
	})
}

func TestMetaDBRoundTripViaConfig(t *testing.T) {
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "input.metadb")
	outputPath := filepath.Join(dir, "roundtrip.metadb")
	writeFile(t, inputPath, buildMetaDB(t, map[string]mmdbtype.DataType{
		"192.0.2.0/24":  mmdbtype.Slice{mmdbtype.String("cn"), mmdbtype.String("us")},
		"2001:db8::/32": mmdbtype.String("jp"),
	}))

	config, err := json.Marshal(map[string][]map[string]any{
		"input":  {{"type": "metadb", "action": "add", "args": map[string]any{"uri": inputPath}}},
		"output": {{"type": "metadb", "args": map[string]any{"outputDir": dir, "outputName": filepath.Base(outputPath)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	instance, err := lib.NewInstance()
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.InitConfigFromBytes(config); err != nil {
		t.Fatal(err)
	}
	if err := instance.Run(); err != nil {
		t.Fatal(err)
	}

	in, err := NewMetaDBIn(lib.ActionAdd, WithMetaDBURI(outputPath))
	if err != nil {
		t.Fatal(err)
	}
	container, err := in.Input(lib.NewContainer())
	if err != nil {
		t.Fatal(err)
	}
	if got := container.Len(); got != 3 {
		t.Fatalf("got %d entries, want 3", got)
	}
	assertCIDRs(t, entryCIDRs(t, container, "CN"), []string{"192.0.2.0/24"})
	assertCIDRs(t, entryCIDRs(t, container, "US"), []string{"192.0.2.0/24"})
	assertCIDRs(t, entryCIDRs(t, container, "JP"), []string{"2001:db8::/32"})
}

func TestMetaDBOut_IPv4AndBroadIPv6Overlap(t *testing.T) {
	// In an IPv6 MMDB tree, IPv4 prefixes live under ::/96 (depth 96..128).
	// A broad IPv6 prefix covering ::/96 must merge with, not overwrite, IPv4 prefixes.
	container := newTestContainer(t, map[string][]string{
		"CN": {"192.0.2.0/24"},
		"ZZ": {"::/32"},
	})

	dir := t.TempDir()
	out, err := NewMetaDBOut(lib.ActionOutput, WithMetaDBOutputDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Output(container); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "geoip.metadb")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !mihomoMMDB.Verify(path) {
		t.Fatal("Mihomo could not verify the generated database")
	}

	mihomoMMDB.ReloadIP()
	t.Cleanup(mihomoMMDB.ReloadIP)
	mihomoMMDB.LoadFromBytes(data)
	reader := mihomoMMDB.IPInstance()

	got := reader.LookupCode(net.ParseIP("192.0.2.1"))
	slices.Sort(got)
	if !slices.Equal(got, []string{"cn", "zz"}) {
		t.Fatalf("Mihomo LookupCode(192.0.2.1) = %v, want [cn zz]", got)
	}
	gotV6 := reader.LookupCode(net.ParseIP("::1:0:0:1"))
	if !slices.Equal(gotV6, []string{"zz"}) {
		t.Fatalf("Mihomo LookupCode(::1:0:0:1) = %v, want [zz]", gotV6)
	}
}

func TestMetaDBOut_DuplicateWantedListAndMergeRecord(t *testing.T) {
	m := &metadb_out{}
	if _, err := m.mergeRecord(mmdbtype.Uint32(1), "cn"); err == nil {
		t.Fatal("expected error for unexpected record type")
	}

	container := newTestContainer(t, map[string][]string{
		"CN": {"192.0.2.0/24"},
	})
	dir := t.TempDir()
	out, err := NewMetaDBOut(lib.ActionOutput,
		WithMetaDBOutputDir(dir),
		WithMetaDBOutWantedList([]string{"cn", "CN"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Output(container); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "geoip.metadb")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mihomoMMDB.ReloadIP()
	t.Cleanup(mihomoMMDB.ReloadIP)
	mihomoMMDB.LoadFromBytes(data)
	got := mihomoMMDB.IPInstance().LookupCode(net.ParseIP("192.0.2.1"))
	if !slices.Equal(got, []string{"cn"}) {
		t.Fatalf("LookupCode(192.0.2.1) = %v, want [cn]", got)
	}
}
