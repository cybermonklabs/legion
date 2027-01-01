package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

type verdict string

const (
	verdictKept     verdict = "kept elsewhere"
	verdictUnneeded verdict = "no longer needed"
	verdictHold     verdict = "hold"
)

const neededBeforeTheMove word = "Needed before the move: "

type basis string

const (
	byRows     basis = "rows"
	byDecision basis = "decision"
	bySource   basis = "source"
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
	Classes    []class               `json:"classes"`
}

type reviewedMigration struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Effect effect `json:"effect"`
}

type tableRules struct {
	Issue         string          `json:"issue,omitempty"`
	Groups        []discriminator `json:"groups,omitempty"`
	OtherProjects word            `json:"other_projects,omitempty"`
}

func (m *manifest) projectOf(t *table) string {
	switch {
	case m.Tables[t.label()].OtherProjects != "":
		return ""
	case t.column("project") != nil:
		return "project"
	case m.protects(t.label()) && t.column("issue") != nil:
		return "split_part(issue, '-', 1)"
	}
	return ""
}

type discriminator struct {
	Name   word   `json:"name"`
	Column string `json:"column"`
	Expr   string `json:"expr,omitempty"`
}

type renames struct {
	Tables  map[string]string `json:"tables"`
	Columns map[string]string `json:"columns"`
}

type change struct {
	ID         word           `json:"id"`
	Table      string         `json:"table"`
	Difference difference     `json:"difference"`
	Columns    []string       `json:"columns,omitempty"`
	Match      map[word]words `json:"match,omitempty"`
	Before     string         `json:"before,omitempty"`
	After      string         `json:"after,omitempty"`
	Cause      words          `json:"migration"`
	Reason     word           `json:"reason"`
	Verdict    verdict        `json:"verdict"`
	Basis      basis          `json:"basis,omitempty"`
	Cites      word           `json:"cites,omitempty"`
	Evidence   word           `json:"evidence,omitempty"`

	differs []word
}

func (e *change) unproven(differs []word) *change {
	held := *e
	held.Verdict, held.Basis, held.Cites = verdictHold, "", ""
	held.Reason, held.differs = "The rows do not prove what this entry says of them, so it does not let them go. It says: "+e.Reason, differs
	if len(differs) > 0 {
		held.Reason += " What the store held before the move gives this start another value in: " + joined(differs, ", ") + "."
	}
	held.Evidence = cmp.Or(e.Evidence, "the coordinator's decision on each of these rows.")
	return &held
}

func (e *change) founded() error {
	proves := e.Before+e.After != ""
	switch {
	case e.Verdict == verdictHold && (e.Basis != "" || e.Cites != ""):
		return fmt.Errorf("entry %s holds its rows, so it rests on nothing", e.ID)
	case e.Verdict == verdictHold:
		return nil
	case e.Basis == byRows && (!proves || e.Cites != ""):
		return fmt.Errorf("entry %s rests on the rows, and must have a condition that they meet and nothing else", e.ID)
	case (e.Basis == byDecision || e.Basis == bySource) && e.Cites == "":
		return fmt.Errorf("entry %s must cite the %s on which it rests", e.ID, e.Basis)
	case !slices.Contains([]basis{byRows, byDecision, bySource}, e.Basis):
		return fmt.Errorf("entry %s lets its rows go and rests on nothing", e.ID)
	}
	return nil
}

func (m *manifest) counts() (proven, cited, held int) {
	for _, entry := range m.Changes {
		switch {
		case entry.Verdict == verdictHold:
			held++
		case entry.Basis == byRows:
			proven++
		default:
			cited++
		}
	}
	return proven, cited, held + len(m.Unread)
}

type unreadRule struct {
	Name     word    `json:"name"`
	Reason   word    `json:"reason"`
	Verdict  verdict `json:"verdict"`
	Evidence word    `json:"evidence,omitempty"`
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

func judged(name word, v verdict, reason, evidence word) error {
	switch {
	case !slices.Contains([]verdict{verdictKept, verdictUnneeded, verdictHold}, v) || strings.TrimSpace(string(reason)) == "":
		return fmt.Errorf("entry %s has no reason or an unknown verdict", name)
	case v == verdictHold && evidence == "":
		return fmt.Errorf("entry %s must name the evidence that it needs", name)
	}
	return nil
}

func (m *manifest) validate() error {
	var faults []error
	fault := func(format string, args ...any) { faults = append(faults, fmt.Errorf(format, args...)) }
	byID := map[string]change{}
	for _, entry := range m.Changes {
		if _, repeated := byID[string(entry.ID)]; repeated || entry.ID == "" {
			fault("change id %q is empty or used twice", entry.ID)
		}
		byID[string(entry.ID)] = entry
		faults = append(faults, judged(entry.ID, entry.Verdict, entry.Reason, entry.Evidence), entry.founded())
		if !slices.Contains([]difference{rowsDeleted, rowsChanged, rowsAdded, columnDropped, tableDropped}, entry.Difference) || entry.Table == "" {
			fault("change %s names no table or an unknown difference", entry.ID)
		}
		if (entry.Difference == rowsChanged || entry.Difference == columnDropped) != (len(entry.Columns) > 0) {
			fault("change %s must name its columns, and only a changed row or a dropped column has them", entry.ID)
		}
		if entry.Difference == rowsChanged && entry.Before+entry.After == "" {
			fault("change %s does not say from which value to which value its row changes", entry.ID)
		}
		if entry.Verdict == verdictKept && entry.After == "" {
			fault("change %s says that its row is kept elsewhere, and not where the store then holds it", entry.ID)
		}
		for name := range entry.Match {
			if !slices.ContainsFunc(m.Tables[entry.Table].Groups, func(d discriminator) bool { return d.Name == name }) {
				fault("change %s matches %s, which is no group of %s", entry.ID, name, entry.Table)
			}
		}
	}
	caused, listed := map[[2]string]bool{}, map[string]bool{}
	for _, migration := range m.Migrations {
		listed[migration.Name] = true
		if len(migration.SHA256) != sha256.Size*2 {
			fault("migration %s has no sha256", migration.Name)
		}
		for _, id := range migration.Effect.changes {
			if !slices.Contains(byID[id].Cause, migration.Name) {
				fault("migration %s names the change %s, which is not one that it causes", migration.Name, id)
			}
			caused[[2]string{migration.Name, id}] = true
		}
	}
	for _, entry := range m.Changes {
		for _, cause := range entry.Cause {
			if listed[cause] && !caused[[2]string{cause, string(entry.ID)}] {
				fault("the migration %s does not name its change %s", cause, entry.ID)
			}
		}
	}
	for _, rule := range m.Unread {
		if rule.Name == "" {
			fault("an unread entry has no name")
		}
		faults = append(faults, judged(rule.Name, rule.Verdict, rule.Reason, rule.Evidence))
		if rule.Verdict != verdictHold {
			fault("the unread entry %s does not hold", rule.Name)
		}
	}
	for _, name := range protectedClasses {
		if !slices.ContainsFunc(m.Classes, func(one class) bool { return one.Name == name }) {
			fault("no line says which rows are the %s", name)
		}
	}
	for from, to := range m.Maps.Tables {
		for _, one := range m.Classes {
			if one.Table == from || one.Table == to {
				fault("the %s are in %s, which another table takes over", one.Name, one.Table)
			}
		}
	}
	for _, one := range m.Classes {
		if one.Name == "" || one.Table == "" || one.Where == "" || one.Source == "" || len(one.Control) == 0 {
			fault("the class %q lacks its name, table, condition, source or control row", one.Name)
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

func (e *change) covers(column string) bool {
	whole, _, _ := strings.Cut(column, ".")
	return column == "" || slices.Contains(e.Columns, column) || slices.Contains(e.Columns, whole)
}

func (e *change) matches(names []discriminator, l *loss) bool {
	if e.Difference != l.difference || !slices.ContainsFunc(l.columns, e.covers) && len(l.columns) > 0 {
		return false
	}
	for name, allowed := range e.Match {
		at := slices.IndexFunc(names, func(d discriminator) bool { return d.Name == name })
		if at < 0 {
			return false
		}
		if value := l.values[at]; value == "" && !slices.Contains(allowed, string(noWord)) || value != "" && !slices.Contains(allowed, value) {
			return false
		}
	}
	return true
}
