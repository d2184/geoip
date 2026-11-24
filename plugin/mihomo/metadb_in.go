package mihomo

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"geoip/lib"

	"github.com/oschwald/maxminddb-golang/v2"
)

const (
	TypeMetaDBIn = "metadb"
	DescMetaDBIn = "Convert MetaDB (Meta-geoip0) metadb database to other formats"
)

var (
	defaultMetaDBInputFile = filepath.Join(".", "metadb", "geoip.metadb")
)

func init() {
	lib.RegisterInputConfigCreator(TypeMetaDBIn, func(action lib.Action, data json.RawMessage) (lib.InputConverter, error) {
		return NewMetaDBInFromBytes(action, data)
	})
	lib.RegisterInputConverter(TypeMetaDBIn, &metadb_in{
		Description: DescMetaDBIn,
	})
}

type metadb_in struct {
	Type        string
	Action      lib.Action
	Description string
	URI         string
	Want        map[string]bool
	OnlyIPType  lib.IPType
}

func NewMetaDBIn(action lib.Action, opts ...lib.InputOption) (lib.InputConverter, error) {
	m := &metadb_in{
		Type:        TypeMetaDBIn,
		Action:      action,
		Description: DescMetaDBIn,
		URI:         defaultMetaDBInputFile,
	}

	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}

	if m.URI == "" {
		return nil, fmt.Errorf("❌ [type %s | action %s] uri must be specified", m.Type, m.Action)
	}

	return m, nil
}

func WithMetaDBURI(uri string) lib.InputOption {
	uri = strings.TrimSpace(uri)
	return func(m lib.InputConverter) {
		inputURI := uri
		if inputURI == "" {
			inputURI = defaultMetaDBInputFile
		}

		m.(*metadb_in).URI = inputURI
	}
}

func WithMetaDBInWantedList(lists []string) lib.InputOption {
	return func(m lib.InputConverter) {
		wantList := make(map[string]bool)
		for _, want := range lists {
			if want = strings.ToUpper(strings.TrimSpace(want)); want != "" {
				wantList[want] = true
			}
		}

		m.(*metadb_in).Want = wantList
	}
}

func WithMetaDBInOnlyIPType(onlyIPType lib.IPType) lib.InputOption {
	return func(m lib.InputConverter) {
		m.(*metadb_in).OnlyIPType = onlyIPType
	}
}

func NewMetaDBInFromBytes(action lib.Action, data []byte) (lib.InputConverter, error) {
	var tmp struct {
		URI        string     `json:"uri"`
		Want       []string   `json:"wantedList"`
		OnlyIPType lib.IPType `json:"onlyIPType"`
	}

	if len(data) > 0 {
		if err := json.Unmarshal(data, &tmp); err != nil {
			return nil, fmt.Errorf("❌ [type %s | action %s] %w", TypeMetaDBIn, action, err)
		}
	}

	return NewMetaDBIn(
		action,
		WithMetaDBURI(tmp.URI),
		WithMetaDBInWantedList(tmp.Want),
		WithMetaDBInOnlyIPType(tmp.OnlyIPType),
	)
}

func (m *metadb_in) GetType() string {
	return m.Type
}

func (m *metadb_in) GetAction() lib.Action {
	return m.Action
}

func (m *metadb_in) GetDescription() string {
	return m.Description
}

func (m *metadb_in) Input(container lib.Container) (lib.Container, error) {
	var content []byte
	var err error
	switch {
	case strings.HasPrefix(strings.ToLower(m.URI), "http://"), strings.HasPrefix(strings.ToLower(m.URI), "https://"):
		content, err = lib.GetRemoteURLContent(m.URI)
	default:
		content, err = os.ReadFile(m.URI)
	}
	if err != nil {
		return nil, fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, err)
	}

	entries := make(map[string]lib.Entry)
	err = m.generateEntries(content, entries)
	if err != nil {
		return nil, fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, err)
	}

	if len(entries) == 0 {
		return nil, fmt.Errorf("❌ [type %s | action %s] no entry is generated", m.Type, m.Action)
	}

	ignoreIPType := lib.GetIgnoreIPType(m.OnlyIPType)

	for _, entry := range entries {
		switch m.Action {
		case lib.ActionAdd:
			if err := container.Add(entry, ignoreIPType); err != nil {
				return nil, fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, err)
			}
		case lib.ActionRemove:
			if err := container.Remove(entry, lib.CaseRemovePrefix, ignoreIPType); err != nil {
				return nil, fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, err)
			}
		default:
			return nil, fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, lib.ErrUnknownAction)
		}
	}

	return container, nil
}

func (m *metadb_in) generateEntries(content []byte, entries map[string]lib.Entry) error {
	db, err := maxminddb.OpenBytes(content, maxminddb.DisableStringCache())
	if err != nil {
		return err
	}
	defer db.Close()

	// Cache resolved entries per data-section offset so each shared record is
	// decoded, normalized, and filtered only once.
	offsetCache := make(map[uintptr][]lib.Entry)

	// Note: db.Verify() is intentionally not called because MetaDB is a
	// non-standard MMDB format whose metadata description map may be empty.
	for network := range db.Networks() {
		if err := network.Err(); err != nil {
			return err
		}
		if !network.Found() {
			continue
		}

		offset := network.Offset()
		matched, cached := offsetCache[offset]
		if !cached {
			matched, err = m.resolveEntries(network, entries)
			if err != nil {
				return err
			}
			offsetCache[offset] = matched
		}

		if len(matched) == 0 {
			continue
		}

		prefix := network.Prefix()
		for _, entry := range matched {
			if err := entry.AddPrefix(prefix); err != nil {
				return err
			}
		}
	}

	return nil
}

func (m *metadb_in) resolveEntries(network maxminddb.Result, entries map[string]lib.Entry) ([]lib.Entry, error) {
	names, err := decodeMetaDBRecord(network)
	if err != nil {
		return nil, fmt.Errorf("decode metadb record for network %s: %w", network.Prefix(), err)
	}

	var matched []lib.Entry
	for _, name := range names {
		if len(m.Want) > 0 && !m.Want[name] {
			continue
		}

		entry, found := entries[name]
		if !found {
			entry = lib.NewEntry(name)
			entries[name] = entry
		}
		matched = append(matched, entry)
	}

	return matched, nil
}

func decodeMetaDBRecord(network maxminddb.Result) ([]string, error) {
	// MetaDB record is either a single string or an array of strings.
	var raw any
	if err := network.Decode(&raw); err != nil {
		return nil, err
	}

	switch v := raw.(type) {
	case string:
		if s := strings.ToUpper(strings.TrimSpace(v)); s != "" {
			return []string{s}, nil
		}
		return nil, nil

	case []any:
		var names []string
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("unexpected element type %T in array", item)
			}
			s = strings.ToUpper(strings.TrimSpace(s))
			if s == "" || slices.Contains(names, s) {
				continue
			}
			names = append(names, s)
		}
		return names, nil

	default:
		return nil, fmt.Errorf("unexpected record type %T", raw)
	}
}
