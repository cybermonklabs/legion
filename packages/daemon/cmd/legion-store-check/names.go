package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

type word string

const noWord word = "none"

func say(format string, args ...any) word {
	cleared := make([]any, len(args))
	for i, arg := range args {
		switch arg.(type) {
		case word, verdict, difference, int, int64, float64:
			cleared[i] = arg
		default:
			cleared[i] = word("(text that was not cleared)")
		}
	}
	return word(fmt.Sprintf(format, cleared...))
}

func joined(words []word, separator string) word {
	var b strings.Builder
	for i, w := range words {
		if i > 0 {
			b.WriteString(separator)
		}
		b.WriteString(string(w))
	}
	return word(b.String())
}

var (
	literal    = regexp.MustCompile(`'["{]?([A-Za-z0-9_,-]+)["}]?'`)
	identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

type vocabulary struct{ values, identifiers map[string]bool }

var listed = sync.OnceValue(func() vocabulary {
	v := vocabulary{map[string]bool{}, map[string]bool{}}
	all, err := migrations.All()
	if err != nil {
		return v
	}
	for _, migration := range all {
		sql := statements(migration)
		for _, match := range literal.FindAllStringSubmatch(sql, -1) {
			for name := range strings.SplitSeq(match[1], ",") {
				v.values[name] = true
			}
		}
		for _, name := range identifier.FindAllString(sql, -1) {
			v.identifiers[name] = true
		}
	}
	for _, name := range identifier.FindAllString(baseReadsSchema, -1) {
		v.identifiers[name] = true
	}
	if m, err := loadManifest(reviewedJSON); err == nil {
		for _, name := range m.named() {
			v.values[name] = true
		}
	}
	return v
})

func (m *manifest) named() []string {
	named := slices.Clone(m.Words)
	for _, entry := range m.Changes {
		for _, allowed := range entry.Match {
			named = append(named, allowed...)
		}
		for _, column := range entry.Columns {
			if _, field, nested := strings.Cut(column, "."); nested {
				named = append(named, field)
			}
		}
	}
	return named
}

type place struct{ at, unit, query word }

var identifierPlaces = map[string]place{
	"schema":     {"the name of a schema", "name(s)", "select nspname from pg_namespace"},
	"relation":   {"the name of a table, view, index or sequence", "name(s)", "select oid::regclass, relkind from pg_class where oid >= 16384"},
	"column":     {"the name of a column", "name(s)", "select attrelid::regclass, attname from pg_attribute where attrelid >= 16384 and attnum > 0"},
	"constraint": {"the name of a constraint", "name(s)", "select conrelid::regclass, conname from pg_constraint where oid >= 16384"},
	"trigger":    {"the name of a trigger, rule or policy", "name(s)", "select tgrelid::regclass, tgname from pg_trigger where not tgisinternal union select tablename::regclass, rulename from pg_rules union select polrelid::regclass, polname from pg_policy"},
	"function":   {"the name of a function", "name(s)", "select oid::regprocedure from pg_proc where oid >= 16384"},
	"type":       {"the name of a type", "name(s)", "select oid::regtype from pg_type where oid >= 16384"},
	"other":      {"the name of an extension, language, event trigger or other object", "name(s)", "select pg_describe_object(classid, objid, 0) from pg_depend where objid >= 16384"},
	"record":     {"a name in SNAPSHOT_RECORD", "name(s)", "read its rows"},
	"error":      {"a constraint in an error of the server", "name(s)", "select conrelid::regclass, conname from pg_constraint"},
}

func valuesOf(table, column, value word) place {
	return place{table + "." + column, "row(s)", say("select %s, count(*) from %s group by 1", value, table)}
}

type unlisted struct {
	number int
	at     place
}

type names struct {
	sync.Mutex
	built   map[string]bool
	numbers map[string]int
	rows    map[unlisted]map[word]int64
}

func (n *names) value(at place, stage word, text string, rows int64) word {
	switch {
	case text == "":
		return noWord
	case listed().values[text]:
		return word(text)
	}
	return n.number(at, stage, text, rows)
}

func (n *names) builds(names ...string) {
	n.Lock()
	defer n.Unlock()
	if n.built == nil {
		n.built = map[string]bool{}
	}
	for _, name := range names {
		n.built[name] = true
	}
}

func (n *names) knows(name string) bool {
	n.Lock()
	defer n.Unlock()
	return listed().identifiers[name] || n.built[name]
}

func (n *names) identifier(kind, name string) word {
	if n.knows(name) {
		return word(name)
	}
	return n.number(identifierPlaces[kind], "", name, 1)
}

func (n *names) relation(schema, name string) word {
	if schema == "public" {
		return n.identifier("relation", name)
	}
	return n.identifier("schema", schema) + "." + n.identifier("relation", name)
}

func (n *names) column(name string) word {
	column, field, nested := strings.Cut(name, ".")
	if !nested {
		return n.identifier("column", column)
	}
	if !listed().values[field] {
		return n.identifier("column", column) + ".(no field name)"
	}
	return n.identifier("column", column) + "." + word(field)
}

func (n *names) columns(names []string) []word {
	if len(names) == 0 {
		return nil
	}
	cleared := make([]word, len(names))
	for i, name := range names {
		cleared[i] = n.column(name)
	}
	return cleared
}

func (n *names) number(at place, stage word, text string, rows int64) word {
	n.Lock()
	defer n.Unlock()
	if n.numbers == nil {
		n.numbers, n.rows = map[string]int{}, map[unlisted]map[word]int64{}
	}
	if n.numbers[text] == 0 {
		n.numbers[text] = len(n.numbers) + 1
	}
	seen := unlisted{n.numbers[text], at}
	if n.rows[seen] == nil {
		n.rows[seen] = map[word]int64{}
	}
	n.rows[seen][stage] += rows
	return say("(unlisted word %d)", seen.number)
}

func (n *names) explained() []word {
	seen := slices.SortedFunc(maps.Keys(n.rows), func(a, b unlisted) int {
		return cmp.Or(cmp.Compare(a.number, b.number), cmp.Compare(a.at.at, b.at.at), cmp.Compare(a.at.query, b.at.query))
	})
	lines := make([]word, 0, len(seen))
	for _, u := range seen {
		lines = append(lines, say("unlisted word %d: %s, %d %s. Neither the migrations nor the review list name this word, so it is not printed. "+
			"To read it, run on a copy of the store: %s", u.number, u.at.at, slices.Max(slices.Collect(maps.Values(n.rows[u]))), u.at.unit, u.at.query))
	}
	return lines
}

func projectKey(text string) (word, bool) { return word(text), claim.IsProjectKey(text) }

var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,15}-[0-9]{1,9}$`)

type issues map[word]bool

func (s issues) add(key string) {
	switch {
	case key == "":
	case issueKey.MatchString(key):
		s[word(key)] = true
	default:
		s["(no issue key)"] = true
	}
}

func issuesOf(keys []string) issues {
	named := issues{}
	for _, key := range keys {
		named.add(key)
	}
	return named
}

func (s issues) sorted() []word {
	return slices.SortedFunc(maps.Keys(s), func(a, b word) int { return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) })
}

const shownNames = 20

func shown(names []word) word {
	if len(names) <= shownNames {
		return joined(names, " ")
	}
	return say("%s and %d more", joined(names[:shownNames], " "), len(names)-shownNames)
}

func bracketed(keys issues) word {
	if len(keys) == 0 {
		return ""
	}
	return " (" + shown(keys.sorted()) + ")"
}

var serverStates = strings.Fields(`08000 08001 08003 08004 08006 0A000 21000 22000 22001 22003 22004 22007 22008 22012 22021 22023 22030 22032 22033
	22034 22P02 22P03 22P04 22P05 23000 23001 23502 23503 23505 23514 23P01 25001 25006 25P02 26000 28000 28P01 2BP01 34000 3D000 3F000 40001 40P01
	42501 42601 42602 42611 42622 42701 42702 42703 42704 42710 42723 42725 42804 42830 42846 42883 42P01 42P02 42P04 42P06 42P07 42P16 42P17 42P18
	53000 53100 53200 53300 53400 54000 54001 54011 55000 55006 55P03 57000 57014 57P01 57P02 57P03 57P04 58000 58030 58P01
	P0000 P0001 P0002 P0003 P0004 XX000 XX001 XX002`)

var unknownField = regexp.MustCompile(`unknown field "([^"]*)"`)

func (n *names) cause(err error) word {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		text := word("an SQLSTATE that is not listed")
		if slices.Contains(serverStates, refused.Code) {
			text = "SQLSTATE " + word(refused.Code)
		}
		if refused.ConstraintName != "" {
			text += ", constraint " + n.identifier("error", refused.ConstraintName)
		}
		return text
	}
	var connection *pgconn.ConnectError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "the check was stopped"
	case errors.As(err, &connection), errors.As(err, &network):
		return "no connection to the scratch server"
	case errors.Is(err, store.ErrRetainedTaskInput):
		return word(store.ErrRetainedTaskInput.Error())
	case errors.Is(err, errNotBegun):
		return word(errNotBegun.Error())
	case errors.Is(err, errPanicked):
		return word(errPanicked.Error())
	}
	if match := unknownField.FindStringSubmatch(err.Error()); match != nil {
		if listed().values[match[1]] {
			return "a field that the build does not know: " + word(match[1])
		}
		return "a field that the build does not know: (no field name)"
	}
	if strings.Contains(err.Error(), "unknown kind") || strings.Contains(err.Error(), "notice kind") {
		return "a kind that the build does not know"
	}
	return "a value that the build refuses"
}

var buildMigrations = migrations.All

func (n *names) recorded(name string) word {
	if schema, table, whole := strings.Cut(name, "."); whole && (schema == "public" || n.knows(schema)) && n.knows(table) {
		return word(name)
	}
	return n.number(identifierPlaces["record"], "", name, 1)
}

func (n *names) condition(text string) word {
	if strings.Contains(obsoleteHoldsPrecheck, "'"+text+"'") {
		return word(text)
	}
	return "a condition that the precheck does not name"
}
