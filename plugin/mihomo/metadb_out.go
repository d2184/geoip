package mihomo

import (
	"encoding/json"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"geoip/lib"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
	"go4.org/netipx"
)

const (
	TypeMetaDBOut = "metadb"
	DescMetaDBOut = "Convert data to MetaDB (Meta-geoip0) metadb format"
)

var (
	defaultMetaDBOutputName = "geoip.metadb"
	defaultMetaDBOutputDir  = filepath.Join(".", "output", "metadb")
)

func init() {
	lib.RegisterOutputConfigCreator(TypeMetaDBOut, func(action lib.Action, data json.RawMessage) (lib.OutputConverter, error) {
		return NewMetaDBOutFromBytes(action, data)
	})
	lib.RegisterOutputConverter(TypeMetaDBOut, &metadb_out{
		Description: DescMetaDBOut,
	})
}

type metadb_out struct {
	Type        string
	Action      lib.Action
	Description string
	OutputName  string
	OutputDir   string
	Want        []string
	Exclude     []string
	OnlyIPType  lib.IPType
}

func NewMetaDBOut(action lib.Action, opts ...lib.OutputOption) (lib.OutputConverter, error) {
	m := &metadb_out{
		Type:        TypeMetaDBOut,
		Action:      action,
		Description: DescMetaDBOut,
		OutputName:  defaultMetaDBOutputName,
		OutputDir:   defaultMetaDBOutputDir,
	}

	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}

	return m, nil
}

func WithMetaDBOutputName(name string) lib.OutputOption {
	return func(m lib.OutputConverter) {
		name = strings.TrimSpace(name)
		if name == "" {
			name = defaultMetaDBOutputName
		}

		m.(*metadb_out).OutputName = name
	}
}

func WithMetaDBOutputDir(dir string) lib.OutputOption {
	return func(m lib.OutputConverter) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			dir = defaultMetaDBOutputDir
		}

		m.(*metadb_out).OutputDir = dir
	}
}

func WithMetaDBOutWantedList(lists []string) lib.OutputOption {
	return func(m lib.OutputConverter) {
		m.(*metadb_out).Want = lists
	}
}

func WithMetaDBOutExcludedList(lists []string) lib.OutputOption {
	return func(m lib.OutputConverter) {
		m.(*metadb_out).Exclude = lists
	}
}

func WithMetaDBOutOnlyIPType(onlyIPType lib.IPType) lib.OutputOption {
	return func(m lib.OutputConverter) {
		m.(*metadb_out).OnlyIPType = onlyIPType
	}
}

func NewMetaDBOutFromBytes(action lib.Action, data []byte) (lib.OutputConverter, error) {
	var tmp struct {
		OutputName string     `json:"outputName"`
		OutputDir  string     `json:"outputDir"`
		Want       []string   `json:"wantedList"`
		Exclude    []string   `json:"excludedList"`
		OnlyIPType lib.IPType `json:"onlyIPType"`
	}

	if len(data) > 0 {
		if err := json.Unmarshal(data, &tmp); err != nil {
			return nil, fmt.Errorf("❌ [type %s | action %s] %w", TypeMetaDBOut, action, err)
		}
	}

	return NewMetaDBOut(
		action,
		WithMetaDBOutputName(tmp.OutputName),
		WithMetaDBOutputDir(tmp.OutputDir),
		WithMetaDBOutWantedList(tmp.Want),
		WithMetaDBOutExcludedList(tmp.Exclude),
		WithMetaDBOutOnlyIPType(tmp.OnlyIPType),
	)
}

func (m *metadb_out) GetType() string {
	return m.Type
}

func (m *metadb_out) GetAction() lib.Action {
	return m.Action
}

func (m *metadb_out) GetDescription() string {
	return m.Description
}

func (m *metadb_out) Output(container lib.Container) error {
	names := m.filterEntries(container)
	if len(names) == 0 {
		return nil
	}

	writer, err := mmdbwriter.New(mmdbwriter.Options{
		DatabaseType:            "Meta-geoip0",
		IPVersion:               6,
		RecordSize:              24,
		DisableIPv4Aliasing:     true,
		IncludeReservedNetworks: true,
	})
	if err != nil {
		return fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, err)
	}

	updated := false
	for _, name := range names {
		entry, found := container.GetEntry(name)
		if !found {
			log.Printf("❌ entry %s not found\n", name)
			continue
		}

		inserted, err := m.marshalData(writer, entry)
		if err != nil {
			return fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, err)
		}
		updated = updated || inserted
	}

	if updated {
		if err := m.writeFile(writer); err != nil {
			return fmt.Errorf("❌ [type %s | action %s] %w", m.Type, m.Action, err)
		}
	}

	return nil
}

func (m *metadb_out) filterEntries(container lib.Container) []string {
	excludeMap := make(map[string]bool)
	for _, exclude := range m.Exclude {
		if exclude = strings.ToUpper(strings.TrimSpace(exclude)); exclude != "" {
			excludeMap[exclude] = true
		}
	}

	hasWantedList := false
	wantList := make([]string, 0, len(m.Want))
	for _, want := range m.Want {
		if want = strings.ToUpper(strings.TrimSpace(want)); want != "" {
			hasWantedList = true
			if !excludeMap[want] {
				wantList = append(wantList, want)
			}
		}
	}

	if hasWantedList {
		if len(wantList) == 0 {
			return []string{}
		}

		// Sort the list
		slices.Sort(wantList)
		return wantList
	}

	list := make([]string, 0, container.Len())
	for entry := range container.Loop() {
		name := entry.GetName()
		if excludeMap[name] {
			continue
		}
		list = append(list, name)
	}

	// Sort the list
	slices.Sort(list)

	return list
}

func (m *metadb_out) marshalData(writer *mmdbwriter.Tree, entry lib.Entry) (bool, error) {
	prefixes, err := m.entryPrefixes(entry)
	if err != nil {
		return false, err
	}
	if len(prefixes) == 0 {
		return false, nil
	}

	code := strings.ToLower(entry.GetName())
	insert := func(existing mmdbtype.DataType) (mmdbtype.DataType, error) {
		return m.mergeRecord(existing, code)
	}
	for _, prefix := range prefixes {
		if err := writer.InsertFunc(netipx.PrefixIPNet(prefix), insert); err != nil {
			return false, err
		}
	}

	return true, nil
}

func (m *metadb_out) entryPrefixes(entry lib.Entry) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix

	if m.OnlyIPType != lib.IPv6 && entry.HasIPv4Builder() {
		ipv4Set, err := entry.GetIPv4Set()
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, ipv4Set.Prefixes()...)
	}

	if m.OnlyIPType != lib.IPv4 && entry.HasIPv6Builder() {
		ipv6Set, err := entry.GetIPv6Set()
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, ipv6Set.Prefixes()...)
	}

	return prefixes, nil
}

func (m *metadb_out) mergeRecord(existing mmdbtype.DataType, code string) (mmdbtype.DataType, error) {
	if code == "" {
		return existing, nil
	}

	switch r := existing.(type) {
	case nil:
		return mmdbtype.String(code), nil

	case mmdbtype.String:
		if string(r) == code {
			return r, nil
		}
		return mmdbtype.Slice{r, mmdbtype.String(code)}, nil

	case mmdbtype.Slice:
		for _, item := range r {
			if s, ok := item.(mmdbtype.String); ok && string(s) == code {
				return r, nil
			}
		}
		res := make(mmdbtype.Slice, len(r)+1)
		copy(res, r)
		res[len(r)] = mmdbtype.String(code)
		return res, nil

	default:
		return nil, fmt.Errorf("unexpected metadb record type %T", existing)
	}
}

func (m *metadb_out) writeFile(writer *mmdbwriter.Tree) error {
	if err := os.MkdirAll(m.OutputDir, 0755); err != nil {
		return err
	}

	f, err := os.OpenFile(filepath.Join(m.OutputDir, m.OutputName), os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err := writer.WriteTo(f); err != nil {
		return err
	}

	log.Printf("✅ [%s] %s --> %s", m.Type, m.OutputName, m.OutputDir)

	return nil
}
