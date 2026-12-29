package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

type verdict string

const (
	verdictKept     verdict = "kept elsewhere"
	verdictUnneeded verdict = "no longer needed"
	verdictUnsure   verdict = "UNSURE"
)

type difference string

const (
	rowsDeleted   difference = "deleted"
	rowsChanged   difference = "changed"
	rowsAdded     difference = "added"
	columnDropped difference = "column_dropped"
	tableDropped  difference = "table_dropped"
)

const bootCause = "boot:"

type manifest struct {
	Migrations []reviewedMigration   `json:"migrations"`
	Tables     map[string]tableRules `json:"tables"`
	Maps       renames               `json:"maps"`
	Words      []string              `json:"words"`
	Changes    []change              `json:"changes"`
	Unread     []unreadRule          `json:"unread"`
}

type reviewedMigration struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Effect effect `json:"effect"`
}

type tableRules struct {
	Issue  string          `json:"issue,omitempty"`
	Groups []discriminator `json:"groups,omitempty"`
}

type discriminator struct {
	Name   string `json:"name"`
	Column string `json:"column"`
	Expr   string `json:"expr,omitempty"`
}

type renames struct {
	Tables  map[string]string `json:"tables"`
	Columns map[string]string `json:"columns"`
}

type change struct {
	ID         string           `json:"id"`
	Table      string           `json:"table"`
	Difference difference       `json:"difference"`
	Columns    []string         `json:"columns,omitempty"`
	Match      map[string]words `json:"match,omitempty"`
	To         map[string]words `json:"to,omitempty"`
	Cause      string           `json:"migration"`
	Reason     string           `json:"reason"`
	Verdict    verdict          `json:"verdict"`
}

type unreadRule struct {
	Name    string  `json:"name"`
	Reason  string  `json:"reason"`
	Verdict verdict `json:"verdict"`
}

type words []string

func (w *words) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*w = words{one}
		return nil
	}
	return json.Unmarshal(data, (*[]string)(w))
}

type effect struct{ changes []string }

func (e *effect) UnmarshalJSON(data []byte) error {
	var word string
	if err := json.Unmarshal(data, &word); err == nil {
		if word != "adds" {
			return fmt.Errorf("an effect is %q or a list of change ids, not %q", "adds", word)
		}
		return nil
	}
	return json.Unmarshal(data, &e.changes)
}

func loadManifest(data []byte) (*manifest, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var m manifest
	if err := decoder.Decode(&m); err != nil {
		return nil, err
	}
	return &m, m.validate()
}

func (m *manifest) validate() error {
	var faults []error
	fault := func(format string, args ...any) { faults = append(faults, fmt.Errorf(format, args...)) }
	byID := map[string]change{}
	for _, entry := range m.Changes {
		if _, repeated := byID[entry.ID]; repeated || entry.ID == "" {
			fault("change id %q is empty or used twice", entry.ID)
		}
		byID[entry.ID] = entry
		if !slices.Contains([]verdict{verdictKept, verdictUnneeded, verdictUnsure}, entry.Verdict) || strings.TrimSpace(entry.Reason) == "" {
			fault("change %s has no reason or an unknown verdict", entry.ID)
		}
		if !slices.Contains([]difference{rowsDeleted, rowsChanged, columnDropped, tableDropped}, entry.Difference) || entry.Table == "" {
			fault("change %s names no table or an unknown difference", entry.ID)
		}
		if (entry.Difference == rowsChanged || entry.Difference == columnDropped) != (len(entry.Columns) > 0) {
			fault("change %s must name its columns, and only a changed row or a dropped column has them", entry.ID)
		}
		for _, sides := range []map[string]words{entry.Match, entry.To} {
			for name := range sides {
				if !slices.ContainsFunc(m.Tables[entry.Table].Groups, func(d discriminator) bool { return d.Name == name }) {
					fault("change %s matches %s, which is no group of %s", entry.ID, name, entry.Table)
				}
			}
		}
	}
	caused, listed := map[string]bool{}, map[string]bool{}
	for _, migration := range m.Migrations {
		listed[migration.Name] = true
		if len(migration.SHA256) != sha256.Size*2 {
			fault("migration %s has no sha256", migration.Name)
		}
		for _, id := range migration.Effect.changes {
			if entry, ok := byID[id]; !ok || entry.Cause != migration.Name {
				fault("migration %s names the change %s, which is not one that it causes", migration.Name, id)
			}
			caused[id] = true
		}
	}
	for _, entry := range m.Changes {
		if !caused[entry.ID] && listed[entry.Cause] {
			fault("the migration %s does not name its change %s", entry.Cause, entry.ID)
		}
	}
	for _, rule := range m.Unread {
		if rule.Name == "" || rule.Reason == "" || !slices.Contains([]verdict{verdictKept, verdictUnneeded, verdictUnsure}, rule.Verdict) {
			fault("unread entry %q has no name, no reason or an unknown verdict", rule.Name)
		}
	}
	return errors.Join(faults...)
}

func migrationName(m migrations.Migration) string {
	_, slug, _ := strings.Cut(strings.TrimSuffix(m.Name, ".up.sql"), "_")
	return slug
}

func statements(m migrations.Migration) string {
	var b strings.Builder
	for line := range strings.Lines(m.SQL) {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			b.WriteString(line)
		}
	}
	return b.String()
}

func migrationDigest(m migrations.Migration) string {
	digest := sha256.Sum256([]byte(statements(m)))
	return hex.EncodeToString(digest[:])
}

func (m *manifest) reviewed(name, digest string) (known, same bool) {
	for _, migration := range m.Migrations {
		if migration.Name == name {
			known, same = true, same || migration.SHA256 == digest
		}
	}
	return known, same
}

func (e change) covers(g *group, column string) bool {
	whole, _, _ := strings.Cut(column, ".")
	if e.Table != g.Table || e.Difference != g.Difference || column != "" && !slices.Contains(e.Columns, column) && !slices.Contains(e.Columns, whole) {
		return false
	}
	for name, allowed := range e.Match {
		if !slices.Contains(allowed, g.Values[name]) {
			return false
		}
	}
	for name, allowed := range e.To {
		now, moved := g.Now[name]
		if !moved {
			now = g.Values[name]
		}
		if !slices.Contains(allowed, now) {
			return false
		}
	}
	return true
}

func (m *manifest) best(g *group, column string, causes func(string) bool) *change {
	var best *change
	for i := range m.Changes {
		entry := &m.Changes[i]
		if !causes(entry.Cause) || !entry.covers(g, column) {
			continue
		}
		if best == nil || len(entry.Match)+len(entry.To) > len(best.Match)+len(best.To) {
			best = entry
		}
	}
	return best
}

func (m *manifest) review(g *group, causes func(string) bool) {
	columns := g.Columns
	if len(columns) == 0 {
		columns = []string{""}
	}
	for _, column := range columns {
		entry := m.best(g, column, causes)
		if entry == nil {
			g.Unreviewed = append(g.Unreviewed, column)
			continue
		}
		if !slices.Contains(g.entries, entry) {
			g.entries = append(g.entries, entry)
		}
	}
}
