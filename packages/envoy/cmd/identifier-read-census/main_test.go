package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/cmd/internal/routegraph"
)

// TestAQuotedPartIsNoFilter holds the classifier to the constants B writes: a part the census
// cannot read inside a quoted literal, alone or with a suffix, filters no column and names no JSON
// member key, so the site holds the table by its other keys; and a conversion of a value the
// census reads, a method's receiver among them, is that value, so a kind B fixes is a filter, as
// the control.
func TestAQuotedPartIsNoFilter(t *testing.T) {
	columns := map[string]map[string]bool{"graph_nodes": {"id": true, "kind": true}}
	matches := func(src, name string) []string {
		var out []string
		for _, s := range functionStatements(t, src, name) {
			sites, _ := classify(s, migrated{tables: columns})
			for _, st := range sites {
				out = append(out, st.Table+" "+st.Rule+" "+strings.Join(st.Keys, "+")+" "+fmt.Sprintf("%q", st.Match["kind"]))
			}
		}
		slices.Sort(out)
		return out
	}
	const runtime = `package p

func read(kind string) string {
	return "select n.id from graph_nodes n where n.kind = '" + kind + "' and n.id = $1"
}

func block(kind string) string {
	return "select n.id from graph_nodes n where n.kind = '" + kind + "_block' and n.id = $1"
}

func member(key string) string {
	return "select n.id from graph_nodes n where n.kind ->> '" + key + "' = $2 and n.id = $1"
}

func unknown(names []string) string { return read(names[0]) + block(names[1]) + member(names[2]) }
`
	for _, name := range []string{"read", "block", "member"} {
		if got, want := matches(runtime, name), []string{"graph_nodes keyed id []"}; !slices.Equal(got, want) {
			t.Errorf("%s: a quoted part the census cannot read must filter no column: %q, want %q", name, got, want)
		}
	}
	const fixed = `package p

type kind string

const comment kind = "comment"

func (k kind) block() string { return string(k) + "_block" }

func read() string {
	return "select n.id from graph_nodes n where n.kind = '" + comment.block() + "' and n.id = $1"
}
`
	if got, want := matches(fixed, "read"), []string{`graph_nodes keyed id ["comment_block"]`, "graph_nodes keyed id []"}; !slices.Equal(got, want) {
		t.Errorf("a kind B fixes through a conversion of its receiver must be its constant, and its own text no filter: %q, want %q", got, want)
	} else {
		t.Logf("control a constant B writes filters: %q", got)
	}
}

// TestAPartAfterACommentOrADollarQuoteIsNotQuoted holds quoted to the literals SQL writes: an
// apostrophe in a comment, in a dollar-quoted string or in a double-quoted name opens no literal,
// an escaped quote closes none, and a part inside a single-quoted literal is quoted.
func TestAPartAfterACommentOrADollarQuoteIsNotQuoted(t *testing.T) {
	for before, want := range map[string]bool{
		"select 1 where k = '":                                    true,
		"select 1 where k = 'it''s ":                              true,
		"select 1 where k = E'it\\'s ":                            true,
		"select 1 where k = 'a' and j = ":                         false,
		"select 1 -- the issue's key\n where k = ":                false,
		"select 1 /* the issue's key */ where k = ":               false,
		"select 1 where k = $$it's$$ and j = ":                    false,
		"select 1 where k = $tag$it's$tag$ and j = ":              false,
		"select \"it's\" where k = ":                              false,
		"select 1 where k = ⟨strings.Join(kinds, \"', '\")⟩ and ": false,
	} {
		if got := quoted(before); got != want {
			t.Errorf("quoted(%q) = %v, want %v", before, got, want)
		}
	}
}

// TestARebuildIsFoundByItsStatementsText holds each hand rebuild to the statement it was made
// from, found by its file and its text, not its line: the statement takes its rebuild at any line
// of its file, however its whitespace runs, and no other file's statement of the same text takes
// it. As the must-fail control, a change to the source that renders it takes no rebuild, and
// unusedRebuilds then fails naming the rebuild's file and text.
func TestARebuildIsFoundByItsStatementsText(t *testing.T) {
	for i, r := range rebuilds {
		for _, line := range []int{1, 4000 + i} {
			s := statement{pos: r.file + ":" + strconv.Itoa(line), text: "\n\t" + strings.ReplaceAll(r.template, " ", "\n\t\t") + "\n"}
			if got, ok := rebuildOf(s); !ok || got.template != r.template {
				t.Errorf("the statement the rebuild of %s was made from must take it at line %d: %v", r.file, line, ok)
			}
		}
		if _, ok := rebuildOf(statement{pos: "internal/dispatch/other.go:1", text: r.template}); ok {
			t.Errorf("a statement of another file must take no rebuild of %s", r.file)
		}
	}
	at := slices.IndexFunc(rebuilds, func(r rebuild) bool { return strings.HasSuffix(r.template, "do nothing") })
	if at < 0 {
		t.Fatal("no rebuild of queueBlockRefs' insert")
	}
	r := rebuilds[at]
	changed := statement{pos: r.file + ":7", text: strings.Replace(r.template, "do nothing", "do update set kind = excluded.kind", 1)}
	if _, ok := rebuildOf(changed); ok {
		t.Errorf("a changed statement must take no rebuild")
	}
	var rendered []statement
	for i, r := range rebuilds {
		if i != at {
			rendered = append(rendered, statement{pos: r.file + ":" + strconv.Itoa(i+1), text: r.template})
		}
	}
	if err := unusedRebuilds(append(rendered, changed)); err == nil || !strings.Contains(err.Error(), r.file) || !strings.Contains(err.Error(), "do nothing") {
		t.Errorf("a changed statement must leave its rebuild unused and fail naming it: %v", err)
	} else {
		t.Logf("must-fail control a changed source: %v", err)
	}
}

// TestUnusedRebuildFailsByName holds the census to taking each rebuild: statements rendered with
// every rebuild's text pass, an inlined fragment's among them, wherever their files put them. As
// the must-fail controls, the same statements with one of them gone fail naming its rebuild, as
// they do where only a walk's unreached start renders its text.
func TestUnusedRebuildFailsByName(t *testing.T) {
	var rendered []statement
	for i, r := range rebuilds {
		rendered = append(rendered, statement{pos: r.file + ":" + strconv.Itoa(9000+i), text: r.template, inlined: strings.HasPrefix(r.template, ", up as") || strings.HasPrefix(r.template, "coalesce((select r.target")})
	}
	if err := unusedRebuilds(rendered); err != nil {
		t.Errorf("a statement rendering each rebuild's text must pass: %v", err)
	}
	at := slices.IndexFunc(rendered, func(s statement) bool { return strings.HasPrefix(s.text, "and item.artifact_id") })
	if at < 0 {
		t.Fatal("no rebuild of the document scope of an item prefix")
	}
	gone := slices.Delete(slices.Clone(rendered), at, at+1)
	if err := unusedRebuilds(gone); err == nil || !strings.Contains(err.Error(), "and item.artifact_id") {
		t.Errorf("a rebuild no statement renders must fail naming it: %v", err)
	} else {
		t.Logf("must-fail control a statement no longer rendered: %v", err)
	}
	unreached := append(gone, statement{pos: rendered[at].pos, text: rendered[at].text, walkUnreached: true})
	if err := unusedRebuilds(unreached); err == nil || !strings.Contains(err.Error(), "and item.artifact_id") {
		t.Errorf("a walk's unreached start must take no rebuild: %v", err)
	}
}

// TestStructFieldTableReadsEachLiteral holds the census to reading a table that a field of a
// struct value names as each composite literal of the struct's type gives it, through a call that
// gives the field among several results, and to recording that rule and the texts it read; and to
// failing, naming the statement, the field and the statement that assigns it, where some statement
// assigns that field, so no closed set of tables can be read and the statement's sites lose it.
func TestStructFieldTableReadsEachLiteral(t *testing.T) {
	const src = `package p

type tables struct{ items, blocks, item string }

type kind string

func (k kind) tables() tables {
	if k == "ask" {
		return tables{items: "asks", blocks: "ask_blocks", item: "ask_id"}
	}
	return tables{items: "comments", blocks: "comment_blocks", item: "comment_id"}
}

func blocksOf(t tables) string {
	return "select b.block_id from " + t.blocks + " b join " + t.items + " i on i.id = b." + t.item + " where i.id = $1"
}

func itemTable(k kind) (string, string) {
	t := k.tables()
	return t.items, t.item
}

func deleted(k kind) string {
	items, _ := itemTable(k)
	return "select deleted_at from " + items + " where id = $1"
}
`
	const pos = "p.go:15"
	columns := map[string]map[string]bool{
		"asks":           {"id": true, "deleted_at": true},
		"comments":       {"id": true, "deleted_at": true},
		"ask_blocks":     {"block_id": true, "ask_id": true},
		"comment_blocks": {"block_id": true, "comment_id": true},
	}
	closed := functionStatements(t, src, "blocksOf")
	want := []string{"ask_blocks keyed ask_id", "asks keyed id", "comment_blocks keyed comment_id", "comments keyed id"}
	if got := siteRules(closed, columns); !slices.Equal(got, want) {
		t.Errorf("a statement over a struct value must read each table its type's literals name: %q, want %q", got, want)
	}
	if got := resolve(closed, columns); len(got) != 1 || !slices.Equal(got[0].Rules, []string{"field"}) || !slices.Equal(got[0].Texts["tables.blocks"], []string{"ask_blocks", "comment_blocks"}) {
		t.Errorf("the census must record the field rule and the texts it read: %+v", got)
	}
	if err := unreadStatements(closed); err != nil {
		t.Errorf("a statement whose every table its code names is read must pass: %v", err)
	}
	if got, want := siteRules(functionStatements(t, src, "deleted"), columns), []string{"asks keyed id", "comments keyed id"}; !slices.Equal(got, want) {
		t.Errorf("a field given among several results of a call must read each literal's: %q, want %q", got, want)
	}
	opened := functionStatements(t, src+"\nfunc rename(t *tables) { t.blocks = \"blocks\" }\n", "blocksOf")
	if got := siteRules(opened, columns); slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "_blocks") }) {
		t.Errorf("a field some statement assigns names no closed set of tables: %q", got)
	}
	const why = "field tables.blocks is assigned at p.go:28"
	if err := unreadStatements(opened); err == nil || !strings.Contains(err.Error(), pos) || !strings.Contains(err.Error(), why) {
		t.Errorf("a statement whose table its code does not close must fail naming %s and %q: %v", pos, why, err)
	} else {
		t.Logf("must-fail control a field some statement assigns: %v", err)
	}
}

// TestAFieldTheChosenLiteralDoesNotNameIsEmpty holds the census to reading a string field of a
// struct value, where the literal chosen for the value names no such field, as "", the value Go
// gives it, so a call that passes the field on binds the texts of the literals that name it; and
// to failing, naming the call, where a literal gives the field a value the census cannot read.
func TestAFieldTheChosenLiteralDoesNotNameIsEmpty(t *testing.T) {
	const src = `package p

type arm struct {
	kind        string
	projectedIn string
}

var arms = []arm{
	{kind: "anchored_to", projectedIn: "asks"},
	{kind: "part_of"},
}

func carries(table string) string {
	return "exists (select 1 from " + table + " projected where projected.node_address = r.from_id)"
}

func (a arm) tupleSQL() string {
	return "select 1 from graph_tuples r where r.kind = '" + a.kind + "' and " + carries(a.projectedIn)
}
`
	columns := map[string]map[string]bool{"asks": {"id": true}}
	stmts := functionStatements(t, src, "carries")
	if got, want := siteRules(stmts, columns), []string{"asks whole "}; !slices.Equal(got, want) {
		t.Errorf("a field passed on must be read as each literal's value: %q, want %q", got, want)
	}
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a field whose literals name each table or none must pass: %v", err)
	}
	runtime := strings.Replace(src, `{kind: "part_of"},`, `{kind: "part_of"},
}

func more(name string) []arm {
	return []arm{{kind: "owned_by", projectedIn: name}}`, 1)
	const named = `parameter table of carries: the call at p.go:22 passes "⟨name⟩"`
	if err := unreadStatements(functionStatements(t, runtime, "carries")); err == nil || !strings.Contains(err.Error(), named) {
		t.Errorf("a literal that gives the field a runtime value must fail naming %q: %v", named, err)
	} else {
		t.Logf("must-fail control a literal giving the field a runtime value: %v", err)
	}
}

// TestStructChoicesTakeTheFewestLiteralsFirst holds structChoices to choosing the struct values
// with the fewest literals first: a table and its key column, two fields of one nested value, are
// read from one literal even where the value that holds it can be more literals than maxVariants
// leaves room for, so no text pairs one item kind's table with another's column.
func TestStructChoicesTakeTheFewestLiteralsFirst(t *testing.T) {
	var src strings.Builder
	src.WriteString(`package p

type itemTables struct{ state, item string }

type kind int

func (k kind) tables() (itemTables, bool) {
	switch k {
	case 1:
		return itemTables{state: "ask_block_state", item: "ask_id"}, true
	case 2:
		return itemTables{state: "comment_block_state", item: "comment_id"}, true
	}
	return itemTables{}, false
}

type indexer struct {
	tables itemTables
	id     string
}

func (i indexer) queue() string {
	what := "index " + i.id
	_ = what
	return "update " + i.tables.state + " set x = 1 where " + i.tables.item + " = $1"
}
`)
	for n := range narrowVariants/2 + 1 {
		fmt.Fprintf(&src, "\nfunc new%d(k kind) indexer {\n\tt, _ := k.tables()\n\treturn indexer{tables: t, id: %q}\n}\n", n, strconv.Itoa(n))
	}
	stmts := functionStatements(t, src.String(), "queue")
	if len(stmts) != 1 {
		t.Fatalf("want one statement: %+v", stmts)
	}
	want := []string{"update ask_block_state set x = 1 where ask_id = $1", "update comment_block_state set x = 1 where comment_id = $1"}
	if got := strings.Split(stmts[0].variants, variantSep); !slices.Equal(got, want) {
		t.Errorf("two fields of one nested value must be read from one literal: %q, want %q", got, want)
	}
}

// TestAZeroValuedStructGivesItsFieldsEmpty holds the field rule to the zero value: a string field
// read over every literal of its type is also "" where a value of the type is zero (a literal that
// names no field, a variable declared without a value), so a filter that some callers leave out is
// read both ways; and, as the control, only as the literals give it where no value is zero.
func TestAZeroValuedStructGivesItsFieldsEmpty(t *testing.T) {
	const src = `package p

type sourceFilter struct{ failed string }

var touched = sourceFilter{failed: " and e.message_id = any($2)"}

func sources(filter sourceFilter) string {
	return "select e.id from events e where e.actor_id = $1" + filter.failed
}

func touchedSources() string { return sources(touched) }
`
	const failed = " and e.message_id = any($2)"
	columns := map[string]map[string]bool{"events": {"actor_id": true, "message_id": true}}
	read := func(src string) []string {
		got := resolve(functionStatements(t, src, "sources"), columns)
		if len(got) != 1 {
			t.Fatalf("want one statement: %+v", got)
		}
		return got[0].Texts["sourceFilter.failed"]
	}
	for _, zero := range []string{"\nfunc window() string { return sources(sourceFilter{}) }\n", "\nfunc window() string {\n\tvar all sourceFilter\n\treturn sources(all)\n}\n"} {
		if got, want := read(src+zero), []string{"", failed}; !slices.Equal(got, want) {
			t.Errorf("a field some zero value leaves empty must be read empty too: %q, want %q", got, want)
		}
	}
	if got, want := read(src), []string{failed}; !slices.Equal(got, want) {
		t.Errorf("a field every value names must be read as the literals give it: %q, want %q", got, want)
	} else {
		t.Logf("control with no zero value: %q", got)
	}
}

// TestTableParameterReadsEachCallersText holds the census to reading a table that a parameter
// names as each text every call of its function passes there, through callers that pass on their
// own parameters up to callerDepth calls up, and to recording that rule and the texts it read;
// and to failing, naming the statement, the parameter and why, where a call passes a runtime
// value, or a parameter whose text lies one call past the limit.
func TestTableParameterReadsEachCallersText(t *testing.T) {
	const src = `package p

func chainOf(chain, from string) string {
	return chain + " as (select i.key from " + from + " where i.key = $1)"
}

func listing() string { return "with " + chainOf("chain", "issues i") + " select key from chain" }

func page(seed string) string { return chainOf("page_chain", seed) }

func pages() string { return page("subjects s join projects i on i.key = s.key") }
`
	const pos = "p.go:4"
	columns := map[string]map[string]bool{"issues": {"key": true}, "projects": {"key": true}}
	closed := functionStatements(t, src, "chainOf")
	if got, want := siteRules(closed, columns), []string{"issues keyed key", "projects keyed key"}; !slices.Equal(got, want) {
		t.Errorf("a statement over a table parameter must read each table its calls pass: %q, want %q", got, want)
	}
	if got := resolve(closed, columns); len(got) != 1 || !slices.Equal(got[0].Rules, []string{"parameter"}) || !slices.Equal(got[0].Texts["chainOf(from)"], []string{"issues i", "subjects s join projects i on i.key = s.key"}) {
		t.Errorf("the census must record the parameter rule and the texts it read: %+v", got)
	}
	if err := unreadStatements(closed); err != nil {
		t.Errorf("a statement whose every table its calls pass is read must pass: %v", err)
	}
	opened := functionStatements(t, src+"\nfunc (caller) runtime(names []string) string { return page(names[0]) }\n\ntype caller struct{}\n", "chainOf")
	if got := siteRules(opened, columns); len(got) != 0 {
		t.Errorf("a parameter a call passes an unread text names no closed set of tables: %q", got)
	}
	const runtime = `parameter from of chainOf: the call at p.go:9 passes "⟨seed⟩"; parameter seed of page: the call at p.go:13 passes "⟨names[0]⟩"`
	if err := unreadStatements(opened); err == nil || !strings.Contains(err.Error(), pos) || !strings.Contains(err.Error(), runtime) {
		t.Errorf("a statement whose table a call passes at run time must fail naming %s and %q: %v", pos, runtime, err)
	} else {
		t.Logf("must-fail control a call that passes a runtime value: %v", err)
	}
	filtered := functionStatements(t, src+"\nfunc kinds(names []string) string { return page(\"projects i join lateral (select 1 where i.kind in (\" + names[0] + \")) k on true\") }\n", "chainOf")
	if got, want := siteRules(filtered, columns), []string{"issues keyed key", "projects keyed key"}; !slices.Equal(got, want) {
		t.Errorf("a text a call passes whose unread part names no table must be read: %q, want %q", got, want)
	}
	if err := unreadStatements(filtered); err != nil {
		t.Errorf("a text a call passes whose unread part names no table must pass: %v", err)
	}
	const chain = `package p

func chainOf(from string) string { return "select i.key from " + from + " where i.key = $1" }

func one(a string) string { return chainOf(a) }

func two(b string) string { return one(b) }

func top() string { return two("issues i") }
`
	if got, want := siteRules(functionStatements(t, chain, "chainOf"), columns), []string{"issues keyed key"}; !slices.Equal(got, want) {
		t.Errorf("a parameter whose text is %d calls up must be read: %q, want %q", callerDepth, got, want)
	}
	deeper := functionStatements(t, chain+"\nfunc three(c string) string { return two(c) }\n\nfunc top3() string { return three(\"issues i\") }\n", "chainOf")
	const limit = `the call at p.go:11 passes "⟨c⟩", the text of parameter c of three, which the census reads no further than 3 calls up`
	if err := unreadStatements(deeper); err == nil || !strings.Contains(err.Error(), "p.go:3") || !strings.Contains(err.Error(), "parameter from of chainOf") || !strings.Contains(err.Error(), limit) {
		t.Errorf("a parameter whose text lies one call past the limit must fail naming p.go:3, the parameter and %q: %v", limit, err)
	} else {
		t.Logf("must-fail control a text one call past the limit: %v", err)
	}

	const literal = `package p

func arms() string {
	arm := func(relation string) string { return "select r.key from " + relation + " where r.key = $1" }
	return arm("issues r") + " union all " + arm("projects r")
}

func use(f func(string) string) string { return f("") }
`
	if got, want := siteRules(functionStatements(t, literal, "arms.literal"), columns), []string{"issues keyed key", "projects keyed key"}; !slices.Equal(got, want) {
		t.Errorf("a parameter of a function literal must be read as each text the calls of its variable pass: %q, want %q", got, want)
	}
	passed := functionStatements(t, strings.Replace(literal, `" union all " + arm("projects r")`, `use(arm)`, 1), "arms.literal")
	const escaped = "parameter relation of the function literal at p.go:4: p.go:5 names arm other than as a call"
	if err := unreadStatements(passed); err == nil || !strings.Contains(err.Error(), escaped) {
		t.Errorf("a function literal its variable passes on must fail naming %q: %v", escaped, err)
	} else {
		t.Logf("must-fail control a function literal passed as a value: %v", err)
	}
}

// TestANameTheStatementDefinesReadsNoTable holds the census to reading a part it cannot read,
// written where a table is named, as no table where the statement's own text defines that name as
// a common table expression, and to failing a statement that reads the same part with no such
// definition.
func TestANameTheStatementDefinesReadsNoTable(t *testing.T) {
	const defined = "with ⟨name⟩_fit as materialized (select i.key from issues i) select l.key from ⟨name⟩_fit l"
	if readsUnreadTable(statement{text: defined}) {
		t.Errorf("a name the statement defines must read no table: %s", defined)
	}
	const undefined = "with own_fit as (select i.key from issues i) select l.key from ⟨name⟩_fit l"
	if !readsUnreadTable(statement{text: undefined}) {
		t.Errorf("a name the statement does not define must read a table the census cannot name: %s", undefined)
	} else {
		t.Logf("must-fail control a name no common table expression of the statement defines: %s", undefined)
	}
}

// TestAPartThatNamesATableIsReadAlone holds the census to the part rule: a statement whose texts
// number past wideVariants is read with the part that names its table as each text that part takes
// alone, its other parts as written, and records the rule and those texts; and to failing, naming
// the statement, where a call passes that part a text the census cannot read.
func TestAPartThatNamesATableIsReadAlone(t *testing.T) {
	var src strings.Builder
	src.WriteString("package p\n\nfunc read(table string, k int) string {\n\tnarrow, order := \"\", \"\"\n")
	for _, local := range []string{"narrow", "order"} {
		src.WriteString("\tswitch k {\n")
		for i := range 65 {
			fmt.Fprintf(&src, "\tcase %d:\n\t\t%s = \"t.%s%d = $1\"\n", i, local, local, i)
		}
		src.WriteString("\t}\n")
	}
	src.WriteString("\treturn \"select t.id from \" + table + \" t where \" + narrow + \" and \" + order\n}\n\nfunc issues() string { return read(\"issues\", 1) }\n\nfunc projects() string { return read(\"projects\", 2) }\n")
	columns := map[string]map[string]bool{"issues": {"id": true}, "projects": {"id": true}}
	stmts := functionStatements(t, src.String(), "read")
	if got, want := siteRules(stmts, columns), []string{"issues whole ", "projects whole "}; !slices.Equal(got, want) {
		t.Errorf("a statement past reading must read each table its table part takes: %q, want %q", got, want)
	}
	if got := resolve(stmts, columns); len(got) != 1 || !slices.Contains(got[0].Rules, "part") || !slices.Equal(got[0].Texts["part table"], []string{"issues", "projects"}) {
		t.Errorf("the census must record the part rule and the texts it read: %+v", got)
	}
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a statement whose table part the part rule reads must pass: %v", err)
	}
	opened := functionStatements(t, src.String()+"\nfunc (caller) runtime(name string) string { return read(name, 3) }\n\ntype caller struct{}\n", "read")
	const pos, why = "p.go:269", "parameter table of read: the call at p.go:"
	if err := unreadStatements(opened); err == nil || !strings.Contains(err.Error(), pos) || !strings.Contains(err.Error(), why) {
		t.Errorf("a table part a call passes at run time must fail naming %s and %q: %v", pos, why, err)
	} else {
		t.Logf("must-fail control a table part a call passes at run time: %v", err)
	}
}

// TestAStatementNoTextOfWhichParsesHoldsItsTablesWhole holds the census to the unparsed rule where
// no text of a statement parses: each schema table its texts name is held whole and unclassified,
// and the record names the rule, how many texts and the parser's error; it fails naming the
// statement only where a text names a table it cannot name, as the must-fail control; and, as the
// control, the same statement reads its table keyed where a text of it parses.
func TestAStatementNoTextOfWhichParsesHoldsItsTablesWhole(t *testing.T) {
	const src = `package p

func read(table string) string { return "select i.key from " + table + " i where i.key = $1 ((" }

func issues() string { return read("issues") }
`
	columns := map[string]map[string]bool{"issues": {"key": true}}
	stmts := functionStatements(t, src, "read")
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a statement no text of which parses, whose texts name their tables, must pass: %v", err)
	}
	if got, want := siteRules(stmts, columns), []string{"issues whole-unclassified "}; !slices.Equal(got, want) {
		t.Errorf("a statement no text of which parses must hold its tables whole: %q, want %q", got, want)
	}
	if got := resolve(stmts, columns); len(got) != 1 || !slices.Contains(got[0].Rules, "unparsed") || got[0].UnparsedTexts == 0 || !strings.Contains(got[0].Unparsed, "syntax error") {
		t.Errorf("the record must name the unparsed rule, its texts and the parser's error: %+v", got)
	}
	const pos = "p.go:3"
	if err := unreadStatements(functionStatements(t, src+"\nfunc (caller) runtime(names []string) string { return read(names[0]) }\n\ntype caller struct{}\n", "read")); err == nil || !strings.Contains(err.Error(), pos) {
		t.Errorf("a statement that does not parse and names a table the census cannot name must fail naming %s: %v", pos, err)
	} else {
		t.Logf("must-fail control a table a call passes at run time: %v", err)
	}
	if got, want := siteRules(functionStatements(t, strings.Replace(src, " ((", "", 1), "read"), columns), []string{"issues keyed key"}; !slices.Equal(got, want) {
		t.Errorf("a statement a text of which parses must read its table keyed: %q, want %q", got, want)
	}
}

// TestAnyTextThatReadsAnUnreadTableFails holds the census to failing, naming the statement, where
// any text of its last reading reads a table it cannot name, beside texts that name their tables;
// as the control, the same statement passes where every value is one a literal gives.
func TestAnyTextThatReadsAnUnreadTableFails(t *testing.T) {
	const src = `package p

type tables struct{ items string }

var asks = tables{items: "asks"}

func read(t tables) string { return "select i.id from " + t.items + " i where i.id = $1" }

func askRead() string { return read(asks) }
`
	if err := unreadStatements(functionStatements(t, src, "read")); err != nil {
		t.Errorf("a statement every text of which names its table must pass: %v", err)
	}
	const named = src + "\nfunc named(name string) tables { return tables{items: name} }\n\nfunc namedRead(name string) string { return read(named(name)) }\n"
	if err := unreadStatements(functionStatements(t, named, "read")); err == nil || !strings.Contains(err.Error(), "p.go:7") || !strings.Contains(err.Error(), "⟨t.items⟩") {
		t.Errorf("a text that reads a table the census cannot name, beside one that names its table, must fail naming p.go:7: %v", err)
	} else {
		t.Logf("must-fail control a literal that gives a table at run time: %v", err)
	}
}

// TestATablePartAfterACommaOrUsingIsRead holds the census to reading a part that continues a FROM
// list after a comma, or follows USING, as any other table part: as each text the calls pass, and
// a name it completes as each schema table it can complete to; as the must-fail control, the
// census fails naming the statement where a call passes a table at run time; and a part after a
// comma outside a FROM list is none.
func TestATablePartAfterACommaOrUsingIsRead(t *testing.T) {
	for what, text := range map[string]string{
		"after a comma": `"select x.id from issues i, " + table + " x where x.id = i.id"`,
		"after USING":   `"delete from issues i using " + table + " x where x.id = i.id"`,
	} {
		src := "package p\n\nfunc read(table string) string { return " + text + " }\n\nfunc asks() string { return read(\"asks\") }\n"
		columns := map[string]map[string]bool{"issues": {"id": true}, "asks": {"id": true}}
		stmts := functionStatements(t, src, "read")
		if got := siteRules(stmts, columns); !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "asks ") }) {
			t.Errorf("%s: a table part must be read as each text its calls pass: %q", what, got)
		}
		if err := unreadStatements(stmts); err != nil {
			t.Errorf("%s: a table part every call passes a text for must pass: %v", what, err)
		}
		if err := unreadStatements(functionStatements(t, src+"\nfunc (caller) runtime(names []string) string { return read(names[0]) }\n\ntype caller struct{}\n", "read")); err == nil || !strings.Contains(err.Error(), "p.go:3") {
			t.Errorf("%s: a table part a call passes at run time must fail naming p.go:3: %v", what, err)
		} else {
			t.Logf("must-fail control a table part %s passed at run time: %v", what, err)
		}
	}
	if got := unreadTableParts("select distinct on (a) a, ⟨column⟩ from issues i where i.key in (k, ⟨list⟩) order by a, ⟨order⟩"); len(got) != 0 {
		t.Errorf("a part after a comma outside a FROM list must be no table part: %q", got)
	}
	if got, want := unreadTableParts("select 1 from issues i join asks a on a.issue_key = i.key and a.id = 'x', ⟨more⟩ m where (select 1 from comments c, ⟨inner⟩ n) is null"), []string{"more", "inner"}; !slices.Equal(got, want) {
		t.Errorf("a part after a comma that continues a FROM list, after a join's ON or in a subquery, must be a table part: %q, want %q", got, want)
	}
	columns := map[string]map[string]bool{"issues": {"id": true}, "meaning_vectors": {"id": true}}
	for _, text := range []string{"select m.id from issues i, meaning_⟨k⟩s m", "delete from issues i using meaning_⟨k⟩s m"} {
		if got, _ := completions(statement{text: text}, migrated{tables: columns}); !slices.Equal(got["completed meaning_…s"], []string{"meaning_vectors"}) {
			t.Errorf("a name a part completes in %q must read each table it can complete to: %q", text, got)
		}
	}
	if got, _ := completions(statement{text: "select i.id, meaning_⟨k⟩s from issues i"}, migrated{tables: columns}); len(got) != 0 {
		t.Errorf("a name a part completes outside a FROM list must read none: %q", got)
	}
}

// TestASanitizedIdentifierIsTheNameItQuotes holds the renderer to pgx's Identifier.Sanitize: a
// literal whose every part the census reads is the quoted name the call writes, so a statement
// that names a migration runner's version table through it reads that table; as the must-fail
// control, a part a caller gives at run time leaves the statement's table unread, and the census
// fails naming it.
func TestASanitizedIdentifierIsTheNameItQuotes(t *testing.T) {
	const src = `package p

import "github.com/jackc/pgx/v5"

const versionTable = "schema_migrations"

func readRecorded(table string) string {
	return "select version from " + pgx.Identifier{table}.Sanitize() + " order by version"
}

func reconcile() string { return readRecorded(versionTable) }
`
	columns := map[string]map[string]bool{"schema_migrations": {"version": true}}
	stmts := functionStatements(t, src, "readRecorded")
	if got := siteRules(stmts, columns); !slices.Contains(got, "schema_migrations whole ") {
		t.Errorf("a version table named through Sanitize must be read: %q", got)
	}
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a statement whose Sanitize parts the census reads must pass: %v", err)
	}
	if got, want := sanitized(`a"b`+"\x00"), `"a""b"`; got != want {
		t.Errorf("a part must be quoted as pgx quotes it: %q, want %q", got, want)
	}
	runtime := src + "\nfunc (caller) fromRow(names []string) string { return readRecorded(names[0]) }\n\ntype caller struct{}\n"
	if err := unreadStatements(functionStatements(t, runtime, "readRecorded")); err == nil || !strings.Contains(err.Error(), "p.go:8") {
		t.Errorf("a Sanitize part given at run time must fail naming p.go:8: %v", err)
	} else {
		t.Logf("must-fail control a part given at run time: %v", err)
	}
}

// TestAPlainInsertsUnreadTargetReadsNoTable holds the census to a plain INSERT reading none of its
// target's rows: a target it cannot name, as a partition named at run time, holds no site and
// fails nothing, and the statement's other reads stand; as the must-fail controls, a target an ON
// CONFLICT meets, a MERGE's and a SELECT INTO's stay unread tables.
func TestAPlainInsertsUnreadTargetReadsNoTable(t *testing.T) {
	for text, unread := range map[string]bool{
		"insert into ⟨child⟩ (a) select a from moved": false,
		"with moved as (delete from t where k = $1 returning a), copied as (insert into ⟨child⟩ (a) select * from moved returning a) insert into r (a) select a from copied": false,
		"insert into ⟨child⟩ (a) values ('x)') on conflict (a) do nothing":                                                                                                   true,
		"with c as (insert into ⟨child⟩ (a) values ($1) on conflict do nothing returning a) select a from c":                                                                 true,
		"merge into ⟨child⟩ c using t on c.a = t.a when matched then do nothing":                                                                                             true,
		"select a into ⟨child⟩ from t": true,
	} {
		if got := len(unreadTableParts(text)) > 0; got != unread {
			t.Errorf("%q: unread table %v, want %v", text, got, unread)
		}
	}
	const src = `package p

import "github.com/jackc/pgx/v5"

func attach(table string) string {
	child := pgx.Identifier{"public", table}.Sanitize()
	return "with moved as (delete from public.meaning_vectors_default where project_key=$1 returning kind, id), copied as (insert into " + child + " (kind, id) select * from moved returning kind, id) insert into public.meaning_vectors_owner_repairs (kind, owner_id) select kind, id from copied"
}

func (caller) fromRow(names []string) string { return attach(names[0]) }

type caller struct{}
`
	columns := map[string]map[string]bool{"meaning_vectors_default": {"project_key": true, "kind": true, "id": true}, "meaning_vectors_owner_repairs": {"kind": true, "owner_id": true}}
	stmts := functionStatements(t, src, "attach")
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a plain insert into a partition named at run time must read no table: %v", err)
	}
	if got := siteRules(stmts, columns); !slices.Contains(got, "meaning_vectors_default keyed project_key") {
		t.Errorf("the statement's other reads must stand: %q", got)
	}
	conflicting := strings.Replace(src, "select * from moved returning", "select * from moved on conflict do nothing returning", 1)
	if err := unreadStatements(functionStatements(t, conflicting, "attach")); err == nil || !strings.Contains(err.Error(), "p.go:7") {
		t.Errorf("an insert into a partition named at run time that an ON CONFLICT meets must fail naming p.go:7: %v", err)
	} else {
		t.Logf("must-fail control an ON CONFLICT into an unread target: %v", err)
	}
}

// TestATextThatDoesNotParseHoldsItsTablesWhole holds the census to the unparsed rule beside texts
// that parse: a text of a statement's reading that does not parse holds each schema table whose
// name it holds whole and unclassified, wherever the name stands in its SQL, a double-quoted name
// and a name after a quote the text leaves open among them, a table that a parsing text holds
// keyed among them, and the record names the rule; as the controls, a statement each text of which
// parses holds none so, nor does a name that stands only in a string literal, a comment or a part
// the census could not read, which reads no table.
func TestATextThatDoesNotParseHoldsItsTablesWhole(t *testing.T) {
	const src = `package p

type tables struct{ items string }

var asks = tables{items: "asks"}

func read(t tables) string { return "select i.id from " + t.items + " i where i.id = $1" }

func askRead() string { return read(asks) }
`
	columns := map[string]map[string]bool{"asks": {"id": true}, "projects": {"id": true}}
	if got, want := siteRules(functionStatements(t, src+"\nvar projects = tables{items: \"projects\"}\n", "read"), columns), []string{"asks keyed id", "projects keyed id"}; !slices.Equal(got, want) {
		t.Errorf("texts that each parse must read their tables keyed: %q, want %q", got, want)
	}
	for _, c := range []struct{ what, items, table string }{
		{"a table no parsing text names", "projects where (((", "projects"},
		{"a table a parsing text holds keyed", "asks where (((", "asks"},
		{"a table after a comma", "asks a, projects where (((", "projects"},
		{"a table after USING", "asks using projects where (((", "projects"},
		{"a double-quoted name", `asks join "projects" p on true where (((`, "projects"},
		{"a double-quoted name a word touches", `asks join"projects"p on true where (((`, "projects"},
		{"a name after a quote the text leaves open", "asks where x = 'it ((( and y in (select 1 from asks a, projects p)", "projects"},
		{"a name after a double quote the text leaves open", `asks where x = "it ((( and y in (select 1 from asks a, projects p)`, "projects"},
		{"a name after a line comment the text does not end", "asks where ((( -- projects", "projects"},
		{"a name after a block comment the text leaves open", "asks where ((( /* projects", "projects"},
		{"a name after a dollar quote the text leaves open", "asks where ((( $x$ projects", "projects"},
	} {
		stmts := functionStatements(t, src+fmt.Sprintf("\nvar other = tables{items: %q}\n", c.items), "read")
		if err := unreadStatements(stmts); err != nil {
			t.Errorf("%s: a text that does not parse and names its tables must pass: %v", c.what, err)
		}
		table := c.table
		if got := siteRules(stmts, columns); !slices.Contains(got, table+" whole-unclassified ") || !slices.Contains(got, "asks keyed id") {
			t.Errorf("%s: a text that does not parse must hold %s whole beside the keyed read: %q", c.what, table, got)
		}
		if got := resolve(stmts, columns); len(got) != 1 || !slices.Contains(got[0].Rules, "unparsed") || got[0].Unparsed == "" {
			t.Errorf("%s: the record must name the unparsed rule and the parser's error: %+v", c.what, got)
		}
	}
	literal := functionStatements(t, src+"\nvar other = tables{items: \"asks where currval(pg_get_serial_sequence('projects', 'id')) /* projects */ (((\"}\n", "read")
	if got := siteRules(literal, columns); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "projects ") }) {
		t.Errorf("a name only a string literal or a comment holds must hold no table: %q", got)
	}
	inPart := functionStatements(t, src+"\nvar projects func() string\n\nvar other = tables{items: \"asks where ((( \" + projects()}\n", "read")
	if got := siteRules(inPart, columns); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "projects ") }) {
		t.Errorf("a name only a part the census could not read holds must hold no table: %q", got)
	}
}

// TestAParameterTheBodyAppendsToIsReadWithItsAppends holds the renderer to reading a parameter a
// call binds as a local variable is read: alone and with what the body's += appends to it, so a
// condition a callee joins with " and " only where it is given one is read with that " and ".
func TestAParameterTheBodyAppendsToIsReadWithItsAppends(t *testing.T) {
	const src = `package p

func gated(gate string) string {
	if gate != "" {
		gate += " and "
	}
	return gate + "e.issue_key = $1"
}

func read() string { return "select e.id from events e where " + gated("e.kind = 'x'") }
`
	const want = "select e.id from events e where e.kind = 'x' and e.issue_key = $1"
	var variants []string
	for _, s := range functionStatements(t, src, "read") {
		variants = append(variants, strings.Split(s.variants, variantSep)...)
	}
	if !slices.Contains(variants, want) {
		t.Errorf("a parameter the body appends to must be read with the append: %q, want %q among them", variants, want)
	}
	const written = `package p

import "example.com/codec"

func read(table string, b []byte) string {
	_ = codec.Decode(b, &table)
	return "select i.id from " + table + " i where i.id = $1"
}

func issues(b []byte) string { return read("issues", b) }
`
	for what, src := range map[string]string{
		"through its address":                written,
		"by a range":                         strings.Replace(written, "_ = codec.Decode(b, &table)", "for _, table = range []string{string(b)} { _ = codec.Decode(b, nil) }", 1),
		"from a map index":                   strings.Replace(written, "_ = codec.Decode(b, &table)", "table, _ = map[string]string{\"x\": codec.Decode(b, nil).Error()}[string(b)]", 1),
		"through its address in parentheses": strings.Replace(written, "&table", "&(table)", 1),
		"by a range in parentheses":          strings.Replace(written, "_ = codec.Decode(b, &table)", "for _, (table) = range []string{string(b)} { _ = codec.Decode(b, nil) }", 1),
		"in parentheses from a map index":    strings.Replace(written, "_ = codec.Decode(b, &table)", "(table), _ = map[string]string{\"x\": codec.Decode(b, nil).Error()}[string(b)]", 1),
	} {
		if err := unreadStatements(functionStatements(t, src, "read")); err == nil || !strings.Contains(err.Error(), "p.go:7") {
			t.Errorf("a parameter the body writes %s, which the census cannot read, must stay unread and fail naming p.go:7: %v", what, err)
		} else {
			t.Logf("must-fail control a parameter the body writes %s: %v", what, err)
		}
	}
}

// TestASchemaQualifiedTablePartIsRead holds the census to reading a part written where a table is
// named after public. as any other table part: as each text the calls pass, each table held as
// its text reads it; and, as the must-fail control, to failing naming the statement where a call
// passes a table at run time.
func TestASchemaQualifiedTablePartIsRead(t *testing.T) {
	const src = `package p

func notGiven(table string) string { return "select x.id::text from public." + table + " x where x.id = any($1)" }

func comments() string { return notGiven("comments") }

func asks() string { return notGiven("asks") }
`
	columns := map[string]map[string]bool{"comments": {"id": true}, "asks": {"id": true}}
	stmts := functionStatements(t, src, "notGiven")
	if got, want := siteRules(stmts, columns), []string{"asks keyed id", "comments keyed id"}; !slices.Equal(got, want) {
		t.Errorf("a table part after public. must be read as each text its calls pass: %q, want %q", got, want)
	}
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a schema-qualified table part every call passes a text for must pass: %v", err)
	}
	if err := unreadStatements(functionStatements(t, src+"\nfunc (caller) runtime(names []string) string { return notGiven(names[0]) }\n\ntype caller struct{}\n", "notGiven")); err == nil || !strings.Contains(err.Error(), "p.go:3") {
		t.Errorf("a schema-qualified table part a call passes at run time must fail naming p.go:3: %v", err)
	} else {
		t.Logf("must-fail control a schema-qualified table passed at run time: %v", err)
	}
}

// TestAPartAnEmptyTableLeavesWhereATableIsNamedIsReadToo holds the part rule to the parts its own
// texts leave where a table is named: where a table part takes "" (a literal that names no such
// field), the part after it stands there, and is read as each text it takes too, so the statement
// passes with the tables that part joins; as the control, the same statement with that part a
// value the census cannot read fails naming it.
func TestAPartAnEmptyTableLeavesWhereATableIsNamedIsReadToo(t *testing.T) {
	var src strings.Builder
	src.WriteString("package p\n\ntype arm struct{ from, stored string }\n\nvar arms = []arm{{from: \"comments c\"}, {stored: \"x\"}}\n\nfunc counts(k int) (string, string) {\n\tcounted, join := \"\", \"\"\n")
	for _, local := range []string{"counted", "join"} {
		src.WriteString("\tswitch k {\n")
		for i := range 65 {
			text := fmt.Sprintf("c.n%d", i)
			if local == "join" {
				text = fmt.Sprintf(" cross join lateral (select %d) x%d", i, i)
				if i == 0 {
					text = " join members m on m.comment_id = c.id"
				}
			}
			fmt.Fprintf(&src, "\tcase %d:\n\t\t%s = %q\n", i, local, text)
		}
		src.WriteString("\t}\n")
	}
	src.WriteString("\treturn counted, join\n}\n\nfunc (a arm) sql(k int) string {\n\tcounted, join := counts(k)\n\treturn \"select \" + counted + \" from \" + a.from + join + \" where c.id = $1\"\n}\n")
	columns := map[string]map[string]bool{"comments": {"id": true}, "members": {"comment_id": true}}
	stmts := functionStatements(t, src.String(), "sql")
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a part an empty table part leaves where a table is named must be read: %v", err)
	}
	if got := siteRules(stmts, columns); !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "members ") }) {
		t.Errorf("the table that part joins must be read: %q", got)
	}
	opened := strings.Replace(src.String(), "counted, join := counts(k)", "counted, _ := counts(k)\n\tjoin := hidden()", 1) + "\nvar hidden func() string\n"
	if err := unreadStatements(functionStatements(t, opened, "sql")); err == nil || !strings.Contains(err.Error(), "hidden()") {
		t.Errorf("a part an empty table part leaves that the census cannot read must fail naming it: %v", err)
	} else {
		t.Logf("must-fail control a part the census cannot read left where a table is named: %v", err)
	}
}

// TestANameARunTimePartCompletesReadsEachTableItCanName holds the census to the completion rule: a
// name in a table position that a part the census cannot read completes, or that ends a text and
// names no table the schema or the text holds, is read as each schema table it can complete to,
// held whole, and the record says so. As the controls: a text that ends a schema table's whole name
// reads that table alone, not the longer names it starts; a name the text defines as a common table
// expression reads none; a name no schema table completes reads none; and, as the must-fail
// control, a part that starts the name is a table part the census cannot read.
func TestANameARunTimePartCompletesReadsEachTableItCanName(t *testing.T) {
	columns := map[string]map[string]bool{"issues": {"id": true}, "meaning_vectors": {"id": true}, "meaning_vectors_fill": {"id": true}}
	const src = `package p

var kinds = map[int]string{}

func leg(k int) string { return "meaning_" + kinds[k] }

func read(k int) string { return "select m.id from " + leg(k) + " m where m.id = $1" }

func arm() string { return "union all select * from meaning_" }
`
	want := []string{"meaning_vectors whole ", "meaning_vectors_fill whole "}
	for _, name := range []string{"read", "arm"} {
		stmts := functionStatements(t, src, name)
		if got := siteRules(stmts, columns); !slices.Equal(got, want) {
			t.Errorf("%s: a name completed at run time must read each schema table it can complete to: %q, want %q", name, got, want)
		}
		if got := resolve(stmts, columns); len(got) != 1 || !slices.Contains(got[0].Rules, "completed") || !slices.Equal(got[0].Texts["completed meaning_…"], []string{"meaning_vectors", "meaning_vectors_fill"}) {
			t.Errorf("%s: the census must record the completion rule and the tables it read: %+v", name, got)
		}
	}
	stmts := functionStatements(t, strings.ReplaceAll(src, "meaning_", "own_window_"), "read")
	if got := siteRules(stmts, columns); len(got) != 0 {
		t.Errorf("a name no schema table completes must read none: %q", got)
	}
	const ends = `package p

func whole() string { return "union all select * from meaning_vectors" }

func defined() string { return "with meaning_ as (select 1) select * from meaning_" }

func started(k int) string { return "select m.id from " + kinds[k] + "_vectors m where m.id = $1" }

var kinds = map[int]string{}
`
	if got, want := siteRules(functionStatements(t, ends, "whole"), columns), []string{"meaning_vectors whole "}; !slices.Equal(got, want) {
		t.Errorf("a text that ends a schema table's whole name must read that table alone: %q, want %q", got, want)
	}
	if got := siteRules(functionStatements(t, ends, "defined"), columns); len(got) != 0 {
		t.Errorf("a name the text defines as a common table expression must read no table: %q", got)
	}
	if err := unreadStatements(functionStatements(t, ends, "started")); err == nil || !strings.Contains(err.Error(), "p.go:7") {
		t.Errorf("a part that starts a table's name must fail naming p.go:7: %v", err)
	} else {
		t.Logf("must-fail control a part that starts a table's name: %v", err)
	}
}

// TestThePartRuleReadsEachOtherPart holds the part rule to the parts that name no table: each
// that is an expression of the statement is read as each text it takes, so a table only such a
// part joins, whose texts the first reading could not take, is read too. As the must-fail control,
// such a part that joins a table the census cannot name fails the census. As the controls, a part
// that stands at no table's place and is no expression of the statement stays unread and the
// statement passes: one that a text of another part holds, and one that a module global's text
// holds where the statement's own text reads that global.
func TestThePartRuleReadsEachOtherPart(t *testing.T) {
	var src strings.Builder
	src.WriteString("package p\n\nfunc joins(k int) string {\n\tswitch k {\n\tcase 0:\n\t\treturn \" join members m on m.issue_id = t.id\"\n")
	for i := 1; i < 40; i++ {
		fmt.Fprintf(&src, "\tcase %d:\n\t\treturn \" cross join lateral (select %d) x%d\"\n", i, i, i)
	}
	src.WriteString("\t}\n\treturn \"\"\n}\n\nfunc read(table string, k int) string {\n\tnarrow, order := \"\", \"\"\n")
	for _, local := range []string{"narrow", "order"} {
		src.WriteString("\tswitch k {\n")
		for i := range 65 {
			fmt.Fprintf(&src, "\tcase %d:\n\t\t%s = \"t.%s%d = $1\"\n", i, local, local, i)
		}
		src.WriteString("\t}\n")
	}
	src.WriteString("\treturn \"select t.id from \" + table + \" t\" + joins(k) + \" where \" + narrow + \" and \" + order\n}\n\nfunc issues() string { return read(\"issues\", 1) }\n")
	columns := map[string]map[string]bool{"issues": {"id": true}, "members": {"issue_id": true}}
	stmts := functionStatements(t, src.String(), "read")
	got := siteRules(stmts, columns)
	if !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "members ") }) {
		t.Errorf("a table only another part of a statement the part rule reads joins must be read: %q", got)
	}
	if res := resolve(stmts, columns); len(res) != 1 || !slices.Contains(res[0].Texts["part joins(k)"], " join members m on m.issue_id = t.id") {
		t.Errorf("the census must record the texts the other part takes: %+v", res)
	}
	const members, one = `return " join members m on m.issue_id = t.id"`, `return " cross join lateral (select 1) x1"`
	opened := strings.Replace(src.String(), members, `return " join " + hidden() + " x on true"`, 1) + "\nvar hidden func() string\n"
	if err := unreadStatements(functionStatements(t, opened, "read")); err == nil || !strings.Contains(err.Error(), "hidden()") {
		t.Errorf("another part that joins a table the census cannot name must fail naming it: %v", err)
	} else {
		t.Logf("must-fail control another part that joins a table the census cannot name: %v", err)
	}
	held := strings.Replace(src.String(), one, `return " cross join lateral (select " + hidden() + ") x1"`, 1) + "\nvar hidden func() string\n"
	if err := unreadStatements(functionStatements(t, held, "read")); err != nil {
		t.Errorf("a part another part's text holds, no expression of the statement, that names no table must stay unread and pass: %v", err)
	}
	const tail = `" and " + order`
	global := strings.Replace(src.String(), tail, tail+" + tail", 1) + "\nvar hidden func() string\n\nvar tail = \" and t.id <> \" + hidden()\n"
	stmts = functionStatements(t, global, "read")
	if err := unreadStatements(stmts); err != nil {
		t.Errorf("a part a global's text holds, no expression of the statement, that names no table must stay unread and pass: %v", err)
	}
	if res := resolve(stmts, columns); len(res) != 1 || !strings.Contains(stmts[0].text, "⟨hidden()⟩") || res[0].Texts["part hidden()"] != nil || !slices.Contains(res[0].Texts["part joins(k)"], " join members m on m.issue_id = t.id") {
		t.Errorf("a part of the statement's own text that is no expression of it must stay unread beside the parts that are: %q %+v", stmts[0].text, res)
	}
}

// TestTheRecordNamesTheRuleThatRead holds the statement record to the rule that read each
// position: the walk rule for a walk start the closure cannot reach, a statement none of whose
// texts parses with the parser's error, and the field rule only for a field every member of whose
// set is read, the others under unread.
func TestTheRecordNamesTheRuleThatRead(t *testing.T) {
	stmts := []statement{
		{pos: "p.go:1", text: "select 1 from graph_tuples", walkUnreached: true},
		{pos: "p.go:2", text: "dispatch: no such ((", variants: "dispatch: no such (("},
		{pos: "p.go:3", text: "select i.id from ⟨t.items⟩ i", variants: "select i.id from asks i", parsed: "select i.id from asks i", read: `{"tables.items":["asks"]}`},
		{pos: "p.go:4", text: "select i.id from issues i where i.root = ⟨f.root⟩", variants: "select i.id from issues i where i.root = ⟨f.root⟩", parsed: "select i.id from issues i where i.root = ⟨f.root⟩", read: `{"filters.root":["","⟨query.Get(\"root\")⟩"]}`},
	}
	got := resolve(stmts, map[string]map[string]bool{"asks": {"id": true}, "issues": {"id": true}, "graph_tuples": {"from_id": true}})
	rules := map[string][]string{}
	for _, res := range got {
		rules[res.Pos] = res.Rules
	}
	for pos, want := range map[string][]string{"p.go:1": {"walk"}, "p.go:2": {"unparsed"}, "p.go:3": {"field"}, "p.go:4": {"classifier"}} {
		if !slices.Equal(rules[pos], want) {
			t.Errorf("%s: the record must name the rule %q: %q", pos, want, rules[pos])
		}
	}
	if len(got) == 4 && (got[1].Unparsed == "" || !slices.Equal(got[3].Unread["filters.root"], []string{"", "⟨query.Get(\"root\")⟩"})) {
		t.Errorf("the record must hold the parser's error and the unread set: %+v", got)
	}
}

// TestAStructACallTheCensusDoesNotReadFillsIsNoClosedSet holds the field rule to the values a call
// whose body the census does not read can give: where a value of a struct type goes by reference to
// such a call, or to a module function as an interface value it can hand on, a field of the type is
// no closed set, and a statement that reads a table it names fails naming the type, the call and
// its position; as the controls, the same statement passes where no such call takes a value of the
// type, or a module function takes it as itself.
func TestAStructACallTheCensusDoesNotReadFillsIsNoClosedSet(t *testing.T) {
	const src = `package p

type tables struct{ items string }

var asks = tables{items: "asks"}

func read(t tables) string { return "select i.id from " + t.items + " i where i.id = $1" }

func askRead() string { return read(asks) }
`
	if err := unreadStatements(functionStatements(t, src, "read")); err != nil {
		t.Errorf("a field every value of which a literal gives must pass: %v", err)
	}
	const decoded = src + `
func load(decode func(any) error) string {
	var t tables
	_ = decode(&t)
	return read(t)
}
`
	const why = "field tables.items: a value of tables goes by reference to, or comes from, the call of the function value decode at p.go:13, which takes it as any"
	if err := unreadStatements(functionStatements(t, decoded, "read")); err == nil || !strings.Contains(err.Error(), "p.go:7") || !strings.Contains(err.Error(), why) {
		t.Errorf("a field a call the census does not read can fill must fail naming %q: %v", why, err)
	} else {
		t.Logf("must-fail control a value decoded by a call the census does not read: %v", err)
	}
	if err := unreadStatements(functionStatements(t, src+"\nfunc keep(t *tables) {}\n\nfunc kept() string {\n\tvar t tables\n\tkeep(&t)\n\treturn read(t)\n}\n", "read")); err != nil {
		t.Errorf("a value a module function takes as itself must stay closed: %v", err)
	}
	const pending = "\ntype pending interface{ Queue() }\n\nfunc (t *tables) Queue() {}\n\nfunc withPending(p pending) {}\n\nfunc pend() string {\n\tvar t tables\n\twithPending(&t)\n\treturn read(t)\n}\n"
	if err := unreadStatements(functionStatements(t, src+pending, "read")); err != nil {
		t.Errorf("a value a module function takes as an interface the module declares, with methods, must stay closed: %v", err)
	}
	const anyWhy = "a value of tables goes by reference to, or comes from, the call of " + modulePath + "/p.decodeInto at p.go:15, which takes it as any"
	if err := unreadStatements(functionStatements(t, src+"\nfunc decodeInto(v any) {}\n\nfunc load() string {\n\tvar t tables\n\tdecodeInto(&t)\n\treturn read(t)\n}\n", "read")); err == nil || !strings.Contains(err.Error(), anyWhy) {
		t.Errorf("a value a module function takes as an interface value must fail naming %q: %v", anyWhy, err)
	} else {
		t.Logf("must-fail control a value a module function takes as any: %v", err)
	}
}

// TestACallOfAnotherModuleFillsIsNoClosedSet holds the field rule to the calls of another module:
// a value of a struct type that goes by reference to such a call, or comes back from one, has no
// closed field, nor has a type a literal of which names its fields by position, and errors.As,
// which sets its target, is such a call; as the controls, a carrier that only holds the value, and
// a call that takes the value as itself, keep the type closed.
func TestACallOfAnotherModuleFillsIsNoClosedSet(t *testing.T) {
	const src = `package p

import (
	"context"
	"errors"

	"example.com/codec"
)

type tables struct{ items string }

func (tables) Error() string { return "" }

var asks = tables{items: "asks"}

func read(t tables) string { return "select i.id from " + t.items + " i where i.id = $1" }

func askRead() string { return read(asks) }

func use(ctx context.Context, err error, b []byte) {
	_, _, _ = ctx, errors.New(""), codec.Decode(b, err)
}
`
	if err := unreadStatements(functionStatements(t, src, "read")); err != nil {
		t.Errorf("a field every value of which a literal gives must pass: %v", err)
	}
	held := src + "\nfunc hold(ctx context.Context) context.Context {\n\tvar t tables\n\treturn context.WithValue(ctx, 0, &t)\n}\n"
	if err := unreadStatements(functionStatements(t, held, "read")); err != nil {
		t.Errorf("a value a carrier only holds must stay closed: %v", err)
	}
	copied := src + "\nfunc send(b []byte) string {\n\tt := asks\n\t_ = codec.Decode(b, t)\n\treturn read(t)\n}\n"
	if err := unreadStatements(functionStatements(t, copied, "read")); err != nil {
		t.Errorf("a value a call of another module takes as itself, a copy, must stay closed: %v", err)
	}
	for _, c := range []struct{ what, call, why string }{
		{"goes by reference to a call of another module", "_ = codec.Decode(b, &t)", "the call of example.com/codec.Decode at p.go:26, whose body the census does not read"},
		{"comes back from a call of another module", "t = codec.Load[tables]()", "the call of example.com/codec.Load at p.go:26, whose body the census does not read"},
		{"goes by reference to errors.As", "_ = errors.As(err, &t)", "the call of errors.As at p.go:26, whose body the census does not read"},
	} {
		filled := src + "\nfunc fill(err error, b []byte) string {\n\tvar t tables\n\t" + c.call + "\n\treturn read(t)\n}\n"
		if err := unreadStatements(functionStatements(t, filled, "read")); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("a value that %s must fail naming %q: %v", c.what, c.why, err)
		} else {
			t.Logf("must-fail control a value that %s: %v", c.what, err)
		}
	}
	const why = "field tables.items: a literal of tables at p.go:24 names its fields by position"
	if err := unreadStatements(functionStatements(t, src+"\nvar projects = tables{\"projects\"}\n", "read")); err == nil || !strings.Contains(err.Error(), why) {
		t.Errorf("a literal that names its fields by position must fail naming %q: %v", why, err)
	} else {
		t.Logf("must-fail control a literal that names its fields by position: %v", err)
	}
}

// TestATypeParameterACallTheCensusDoesNotReadFillsIsNoClosedSet holds the field rule to generic
// code: where a generic function or type hands a value of its type parameter on to a call whose
// body the census does not read, the struct types each instance of it is given, inferred from an
// argument or written, are taken as that call takes them, through other generic code too; as the
// controls, generic code that only holds the value, or is given a copy, keeps the type closed.
func TestATypeParameterACallTheCensusDoesNotReadFillsIsNoClosedSet(t *testing.T) {
	const src = `package p

import "example.com/codec"

type tables struct{ items string }

var asks = tables{items: "asks"}

func read(t tables) string { return "select i.id from " + t.items + " i where i.id = $1" }

func askRead() string { return read(asks) }

func decode[T any](b []byte, v *T) error { return codec.Decode(b, v) }

func outer[T any](b []byte, v *T) error { return decode(b, v) }

func encode[T any](v T) error { return codec.Decode(nil, v) }

func keep[T any](v *T) *T { return v }

type box[T any] struct{ v T }

func (b *box[T]) fill(data []byte) error { return codec.Decode(data, &b.v) }
`
	fill := func(call string) string {
		return src + "\nfunc fill(b []byte) string {\n\tvar t tables\n\t" + call + "\n\treturn read(t)\n}\n"
	}
	for _, call := range []string{"_ = keep(&t)", "_ = encode(t)"} {
		if err := unreadStatements(functionStatements(t, fill(call), "read")); err != nil {
			t.Errorf("%s: generic code given a value it only holds, or a copy, must stay closed: %v", call, err)
		}
	}
	const decoded = "the instance of " + modulePath + "/p.decode at p.go:27, which hands its type parameter T to the call of example.com/codec.Decode, whose body the census does not read"
	for _, c := range []struct{ what, call, why string }{
		{"a type parameter inferred from an argument", "_ = decode(b, &t)", decoded},
		{"a type parameter written", "_ = decode[tables](b, &t)", decoded},
		{"a type parameter handed on through other generic code", "_ = outer(b, &t)", "the instance of " + modulePath + "/p.outer at p.go:27, which hands its type parameter T to the instance of " + modulePath + "/p.decode, which hands its type parameter T to the call of example.com/codec.Decode, whose body the census does not read"},
		{"a type parameter given a pointer", "_ = encode(&t)", "the instance of " + modulePath + "/p.encode at p.go:27, which hands its type parameter T to the call of example.com/codec.Decode, whose body the census does not read"},
		{"a generic type's parameter", "var x box[tables]\n\t_ = x.fill(b)\n\tt = x.v", "the instance of " + modulePath + "/p.box at p.go:27, which hands its type parameter T to the call of example.com/codec.Decode, whose body the census does not read"},
	} {
		if err := unreadStatements(functionStatements(t, fill(c.call), "read")); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s must fail naming %q: %v", c.what, c.why, err)
		} else {
			t.Logf("must-fail control %s: %v", c.what, err)
		}
	}
}

// TestAFragmentIsReadInTheTextsItTakes holds the census to reading the tables of a fragment no
// text of which parses, a common table expression of a WITH list another function sends on, in
// each text the renderer reads it as, a local function literal's call among them, and to failing
// one whose table a text it takes still leaves unread.
func TestAFragmentIsReadInTheTextsItTakes(t *testing.T) {
	const src = `package p

type joiner interface {
	Join(a []string, sep string) string
}

var strs joiner

func use() {}

func keptPulls(keeps string, arrays []string) string {
	unnest := func(names ...string) string {
		return "unnest(" + strs.Join(arrays, ", ") + ") with ordinality as answer (" + strs.Join(names, ", ") + ", place)"
	}
	kept := ""
	if keeps != "" {
		kept = "kept as materialized (select distinct answer.repo from " + unnest("repo", "number") + " where " + keeps + "), "
	}
	return kept
}
`
	if err := unreadStatements(functionStatements(t, src, "keptPulls")); err != nil {
		t.Errorf("a fragment whose every table the texts it takes name must pass: %v", err)
	}
	const pos = "p.go:17"
	if err := unreadStatements(functionStatements(t, strings.Replace(src, `unnest("repo", "number")`, `keeps + " cross join " + unnest("repo")`, 1), "keptPulls")); err == nil || !strings.Contains(err.Error(), pos) {
		t.Errorf("a fragment whose table its texts leave unread must fail naming %s: %v", pos, err)
	} else {
		t.Logf("must-fail control a fragment whose table no text names: %v", err)
	}
}

// resolve is the resolution of stmts, each classified with columns.
func resolve(stmts []statement, columns map[string]map[string]bool) []resolution {
	classified := map[statement][]site{}
	for _, s := range stmts {
		classified[s], _ = classify(s, migrated{tables: columns})
	}
	return resolutions(stmts, classified, migrated{tables: columns})
}

// TestEachCallPathBindsItsArgumentsTogether holds the parameter rule to the call paths: a
// statement read again is read once with the texts each call passes together, so a table is read
// with the key its own callers write; and, as the control, read with every call's texts merged,
// it pairs one call's table with another's key and holds the table whole.
func TestEachCallPathBindsItsArgumentsTogether(t *testing.T) {
	var src strings.Builder
	src.WriteString("package p\n\nfunc read(table, narrow, order string) string {\n\treturn \"select t.id from \" + table + \" t where \" + narrow + \" order by \" + order\n}\n")
	for i := range 40 {
		table, narrow := "issues", "t.id = $1"
		if i%2 == 1 {
			table, narrow = "projects", "t.key = $1"
		}
		fmt.Fprintf(&src, "\nfunc call%d() string { return read(%q, %q, \"t.o%d\") }\n", i, table, narrow, i)
	}
	columns := map[string]map[string]bool{"issues": {"id": true}, "projects": {"key": true}}
	want := []string{"issues keyed id", "projects keyed key"}
	if got := siteRules(functionStatements(t, src.String(), "read"), columns); !slices.Equal(got, want) {
		t.Errorf("each call path must bind its table with its own key: %q, want %q", got, want)
	}
	if got := siteRules(functionStatements(t, src.String(), "read.merged"), columns); slices.Equal(got, want) {
		t.Errorf("the control, every call's texts merged, must pair a table with another call's key: %q", got)
	} else {
		t.Logf("control with the calls' texts merged: %q", got)
	}
}

// TestOneStructValueBindsItsFieldsTogether holds the parameter rule to the struct values a call
// passes: the arguments one value's fields give are bound together, so a table is read with the
// key that same value names, and with no other. The second case checks the test, not the rule: a
// call that passes two values' fields is read with the pairing the first assertion rules out, so
// the test's columns show such a pairing where it reaches a site.
func TestOneStructValueBindsItsFieldsTogether(t *testing.T) {
	const src = `package p

type itemTables struct{ refs, item string }

func tablesOf(kind int) itemTables {
	if kind == 0 {
		return itemTables{refs: "ask_block_refs", item: "ask_id"}
	}
	return itemTables{refs: "comment_block_refs", item: "comment_id"}
}

func holds(refs, item string) string {
	return "select b.id from " + refs + " b where b." + item + " = $1"
}

func read(kind int) string {
	t := tablesOf(kind)
	return holds(t.refs, t.item)
}
`
	columns := map[string]map[string]bool{"ask_block_refs": {"id": true, "ask_id": true}, "comment_block_refs": {"id": true, "comment_id": true}}
	want := []string{"ask_block_refs keyed ask_id", "comment_block_refs keyed comment_id"}
	if got := siteRules(functionStatements(t, src, "holds"), columns); !slices.Equal(got, want) {
		t.Errorf("one struct value's fields must bind together: %q, want %q", got, want)
	}
	mixed := strings.Replace(src, "holds(t.refs, t.item)", "holds(t.refs, tablesOf(kind+1).item)", 1)
	if got := siteRules(functionStatements(t, mixed, "holds"), columns); slices.Equal(got, want) {
		t.Errorf("two values' fields must show the pairing the first assertion rules out: %q", got)
	} else {
		t.Logf("check of the test, two values' fields: %q", got)
	}
}

// functionStatements is the statements the census renders in the function name of src, a package
// of the module that imports only the packages of outside, read with the struct literals and calls
// of src alone; name.literal is the first function literal the function name holds, and
// name.merged the function read with its calls' texts merged rather than kept apart by call path.
func functionStatements(t *testing.T, src, name string) []statement {
	t.Helper()
	return functionStatementsCalling(t, src, name, nil)
}

// functionStatementsCalling is functionStatements, a call of a function the migrations leave
// (called, migrated.called) making a text SQL.
func functionStatementsCalling(t *testing.T, src, name string, called *regexp.Regexp) []statement {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	if _, err := (&types.Config{Importer: outsideImporter{fset, map[string]*types.Package{}}}).Check(modulePath+"/p", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	pkgs := []*packages.Package{{Syntax: []*ast.File{file}, TypesInfo: info}}
	structs, vars := moduleStructs(pkgs)
	calls, escapes := moduleCalls(pkgs)
	at := func(p token.Pos) string { return "p.go:" + strconv.Itoa(fset.Position(p).Line) }
	place := func(p token.Pos) string { return at(p) + ":" + strconv.Itoa(fset.Position(p).Column) }
	r := &renderer{globals: renderGlobals(pkgs), globalExprs: moduleGlobals(pkgs), funcs: moduleFuncs(pkgs), structs: structs, varStructs: vars, calls: calls, escapes: escapes, position: at, place: place, called: called}
	name, merged := strings.CutSuffix(name, ".merged")
	outer, literal := strings.CutSuffix(name, ".literal")
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != outer {
			continue
		}
		obj := info.Defs[fn.Name].(*types.Func)
		if literal {
			var lit *ast.FuncLit
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if l, ok := n.(*ast.FuncLit); ok && lit == nil {
					lit = l
				}
				return lit == nil
			})
			litName := "the function literal at " + at(lit.Pos())
			b := binder{name: litName, params: lit.Type.Params, bind: func() map[types.Object][]string {
				return r.literalTexts(lit, info, fn.Body, obj, litName, callerDepth)
			}, paths: func() []map[types.Object][]string { return r.siteBound[boundKey{lit: lit, depth: callerDepth}] }}
			return r.bodyStatements(info, lit.Body, lit.Type, b, at)
		}
		b := binder{name: name, params: fn.Type.Params, bind: func() map[types.Object][]string { return r.paramTexts(obj, callerDepth) },
			paths: func() []map[types.Object][]string { return r.siteBound[boundKey{fn: obj, depth: callerDepth}] }}
		if merged {
			b.paths = nil
		}
		return r.bodyStatements(info, fn.Body, fn.Type, b, at)
	}
	t.Fatalf("no function %s", name)
	return nil
}

// outside is the source of each package of another module a package of the tests imports: a
// codec that writes through what it is given and gives back a value of any type, and stand-ins for
// a carrier, for errors, for fmt's Sprintf and for pgx's Identifier and a connection's calls.
var outside = map[string]string{
	"example.com/codec":       "package codec\n\nfunc Decode(b []byte, v any) error { return nil }\n\nfunc Load[T any]() T { var t T; return t }\n",
	"context":                 "package context\n\ntype Context interface{ Value(key any) any }\n\nfunc WithValue(parent Context, key, val any) Context { return parent }\n",
	"errors":                  "package errors\n\nfunc New(text string) error { return nil }\n\nfunc As(err error, target any) bool { return false }\n",
	"fmt":                     "package fmt\n\nfunc Sprintf(format string, a ...any) string { return \"\" }\n",
	"github.com/jackc/pgx/v5": "package pgx\n\nimport \"context\"\n\ntype Identifier []string\n\nfunc (ident Identifier) Sanitize() string { return \"\" }\n\ntype Conn struct{}\n\nfunc (c *Conn) Query(sql string, args ...any) error { return nil }\n\nfunc (c *Conn) Exec(sql string, args ...any) error { return nil }\n\nfunc (c *Conn) QueryRow(ctx context.Context, sql string, args ...any) error { return nil }\n\nfunc (c *Conn) WriteString(s string) (int, error) { return 0, nil }\n",
	"strings":                 "package strings\n\ntype Builder struct{ buf []byte }\n\nfunc (b *Builder) WriteString(s string) (int, error) { return 0, nil }\n\nfunc (b *Builder) String() string { return \"\" }\n\nfunc Contains(s, substr string) bool { return false }\n",
	"io":                      "package io\n\ntype Writer interface{ Write(p []byte) (int, error) }\n\ntype StringWriter interface{ WriteString(s string) (int, error) }\n",
	"log/slog":                "package slog\n\ntype Logger struct{}\n\nfunc (l *Logger) Info(msg string, args ...any) {}\n",
	"example.com/vend":        "package vend\n\nfunc Note(s string) {}\n",
	"github.com/google/uuid":  "package uuid\n\nfunc Validate(s string) error { return nil }\n",
	"example.com/sqlvalued":   "package sqlvalued\n\nfunc Note(s string) {}\n",
	"example.com/sqldriven":   "package sqldriven\n\nfunc Note(s string) {}\n",
	"example.com/loose":       "package loose\n\nfunc Note(s string) {}\n",
}

// outsideImporter type-checks the packages of outside from their source, each importing the
// others.
type outsideImporter struct {
	fset *token.FileSet
	done map[string]*types.Package
}

func (im outsideImporter) Import(path string) (*types.Package, error) {
	if p, ok := im.done[path]; ok {
		return p, nil
	}
	src, ok := outside[path]
	if !ok {
		return nil, fmt.Errorf("no package %s", path)
	}
	file, err := parser.ParseFile(im.fset, path+".go", src, 0)
	if err != nil {
		return nil, err
	}
	p, err := (&types.Config{Importer: im}).Check(path, im.fset, []*ast.File{file}, nil)
	im.done[path] = p
	return p, err
}

// siteRules is each site of stmts as its table, rule and keys, sorted.
func siteRules(stmts []statement, columns map[string]map[string]bool) []string {
	var out []string
	for _, s := range stmts {
		sites, _ := classify(s, migrated{tables: columns})
		for _, st := range sites {
			out = append(out, st.Table+" "+st.Rule+" "+strings.Join(st.Keys, "+"))
		}
	}
	slices.Sort(out)
	return out
}

// TestClassifyBindsOnlyValuesTheClosureSelects holds the classifier to the walk rule: a column of a
// common table expression binds a key only where each arm copies it from a read the closure keys,
// a recursive arm's own step included, and a scalar subquery only where its own read is keyed. A
// copy from a read the census holds whole, a computed column, and a subquery over an unkeyed read
// bind nothing, and leave the site whole. A schema-qualified name inside a common table expression
// of the table's own name is the table, and a text of B's code keys no read by a filter on a
// column of a common table expression, since it can be a fragment of its statement.
func TestClassifyBindsOnlyValuesTheClosureSelects(t *testing.T) {
	keyed, whole := cteRules(false)
	keyed(t, "a CTE arm that copies from a keyed read",
		`with c as (select id from asks where issue_key = $1) select m.id from comments m join c on m.ask_id = c.id`, "comments")
	whole(t, "a CTE arm that copies from a whole read",
		`with c as (select id from asks) select m.id from comments m join c on m.ask_id = c.id`, "comments")
	whole(t, "a computed CTE column",
		`with c as (select id::text || 'x' as id from asks where issue_key = $1) select m.id from comments m join c on m.ask_id = c.id`, "comments")
	keyed(t, "a recursive walk whose start is keyed",
		`with recursive ancestors as (select p.key, p.parent_key from issues p where p.key = (select parent_key from issues where key = $1) union select n.key, n.parent_key from issues n join ancestors a on n.key = a.parent_key) select key from ancestors`, "issues")
	keyed(t, "a scalar subquery over a keyed read",
		`select i.title from issues i where i.key = (select parent_key from issues where key = $1)`, "issues")
	whole(t, "a scalar subquery over an unkeyed read",
		`select i.title from issues i where i.key = (select parent_key from issues order by key limit 1)`, "issues")
	whole(t, "a schema-qualified read inside a CTE that takes the table's own name, in a text of B's code",
		`with issues as not materialized (select * from public.issues where title <> '') select title from issues where key = $1`, "issues")
	whole(t, "a filter on a CTE column that copies a column row for row, in a text of B's code",
		`with c as (select a.id as ask, a.issue_key from asks a) select c.ask from c where c.issue_key = $1`, "asks")
}

// TestAWholeStatementsFilterKeysTheReadACTECopies holds the classifier, in a statement the census
// writes whole (classifyRead), to keying the read a column of a common table expression copies
// row for row where the statement reads the expression once and its own filter sets that column:
// so a read of a table through its shadow, which takes the table's own name, keys the shadow's
// read of public.<table>. As the controls, an arm that limits, offsets, groups, filters its groups,
// takes distinct rows, numbers its rows or names a window, a set operation that limits its rows,
// a computed column, a left join's condition, a second read of the expression, a correlated
// subquery's filter and a recursive walk key nothing.
func TestAWholeStatementsFilterKeysTheReadACTECopies(t *testing.T) {
	keyed, whole := cteRules(true)
	keyed(t, "a schema-qualified read inside a CTE that takes the table's own name, as a shadow does",
		`with issues as not materialized (select * from public.issues where title <> '') select title from issues where key = $1`, "issues")
	keyed(t, "a schema-qualified read inside a CTE that takes the table's own name, its columns named",
		`with issues as not materialized (select i.key, i.title from public.issues i) select title from issues where key = $1`, "issues")
	whole(t, "a CTE that takes the table's own name, read unkeyed",
		`with issues as not materialized (select * from public.issues where title <> '') select title from issues`, "issues")
	keyed(t, "a filter on a CTE column that copies a column row for row",
		`with c as (select a.id as ask, a.issue_key from asks a) select c.ask from c where c.issue_key = $1`, "asks")
	keyed(t, "a filter on a JSON member of a CTE column that copies a column",
		`with c as (select * from public.asks) select c.id from c where c.issue_key->>'x' = $1`, "asks")
	keyed(t, "a filter on a CTE column each arm of a union copies at its place",
		`with c as (select a.id, a.issue_key from asks a union all select b.id, b.issue_key from asks b) select c.id from c where c.issue_key = $1`, "asks")
	tree := parseText(`with c as (select a.id, a.issue_key from asks a union all select m.id as issue_key, m.ask_id as id from comments m) select c.id from c where c.issue_key = $1`)
	if got, _ := classifyRead("t.go:1", tree, migrated{tables: map[string]map[string]bool{"asks": {"id": true, "issue_key": true}, "comments": {"id": true, "ask_id": true}}}, true); !slices.ContainsFunc(got, func(s site) bool { return s.Table == "comments" && slices.Equal(s.Keys, []string{"ask_id"}) }) {
		t.Errorf("a filter on a CTE column must key each arm's column at that column's place, not its name: %+v", got)
	}
	whole(t, "a filter on a CTE column of an arm that limits its rows",
		`with c as (select a.id, a.issue_key from asks a order by a.id limit 5) select c.id from c where c.issue_key = $1`, "asks")
	whole(t, "a filter on a CTE column of an arm that numbers its rows",
		`with c as (select a.id, a.issue_key, row_number() over (order by a.id) as n from asks a) select c.id from c where c.issue_key = $1`, "asks")
	whole(t, "a filter on a computed CTE column",
		`with c as (select a.id, a.issue_key || '' as issue_key from asks a) select c.id from c where c.issue_key = $1`, "asks")
	whole(t, "a filter on a CTE column under a left join's condition",
		`with c as (select a.id, a.issue_key from asks a) select i.key from issues i left join c on c.issue_key = $1`, "asks")
	whole(t, "a filter on a column of a CTE the statement reads twice",
		`with c as (select a.id, a.issue_key from asks a) select c.id from c where c.issue_key = $1 union all select d.id from c d`, "asks")
	whole(t, "a correlated subquery's filter on a column of an outer CTE",
		`with c as (select a.id, a.issue_key from asks a) select c.id from c where exists (select 1 from issues i where c.issue_key = $1)`, "asks")
	whole(t, "a filter on a column of a recursive CTE",
		`with recursive c as (select a.id, a.issue_key from asks a union all select a.id, a.issue_key from asks a join c on a.id = c.id) select c.id from c where c.issue_key = $1`, "asks")
	for what, arm := range map[string]string{
		"takes distinct rows":    `select distinct a.id, a.issue_key from asks a`,
		"takes distinct rows on": `select distinct on (a.id) a.id, a.issue_key from asks a order by a.id, a.issue_key`,
		"groups its rows":        `select a.issue_key, count(*) as id from asks a group by a.issue_key`,
		"filters its groups":     `select a.id, a.issue_key from asks a having count(*) > 0`,
		"offsets its rows":       `select a.id, a.issue_key from asks a offset 5`,
		"names a window":         `select a.id, a.issue_key from asks a window w as (order by a.id)`,
	} {
		whole(t, "a filter on a CTE column of an arm that "+what, `with c as (`+arm+`) select c.id from c where c.issue_key = $1`, "asks")
	}
	whole(t, "a filter on a CTE column of a set operation that limits its rows",
		`with c as ((select a.id, a.issue_key from asks a) union all (select b.id, b.issue_key from asks b) limit 5) select c.id from c where c.issue_key = $1`, "asks")
	whole(t, "a filter on a CTE column of a set operation nested in an arm that limits its rows",
		`with c as (((select a.id, a.issue_key from asks a) union all (select b.id, b.issue_key from asks b) limit 5) union all (select d.id, d.issue_key from asks d)) select c.id from c where c.issue_key = $1`, "asks")
}

// cteRules is a check that a statement reads a table keyed and one that it leaves it whole, read
// by classifyRead with whole as given.
func cteRules(wholeStatement bool) (keyed, whole func(t *testing.T, what, sql, table string)) {
	columns := map[string]map[string]bool{
		"issues":   {"key": true, "parent_key": true, "title": true},
		"asks":     {"id": true, "issue_key": true},
		"comments": {"id": true, "ask_id": true},
	}
	rules := func(t *testing.T, sql, table string) []string {
		t.Helper()
		tree := parseText(sql)
		if tree == nil {
			t.Fatalf("%q does not parse", sql)
		}
		var out []string
		sites, _ := classifyRead("t.go:1", tree, migrated{tables: columns}, wholeStatement)
		for _, s := range sites {
			if s.Table == table {
				out = append(out, s.Rule)
			}
		}
		if len(out) == 0 {
			t.Fatalf("no site of %s in %q", table, sql)
		}
		return out
	}
	keyed = func(t *testing.T, what, sql, table string) {
		t.Helper()
		if got := rules(t, sql, table); slices.Contains(got, "whole") || !slices.Contains(got, "keyed") {
			t.Errorf("%s must read %s keyed: %v", what, table, got)
		}
	}
	whole = func(t *testing.T, what, sql, table string) {
		t.Helper()
		if got := rules(t, sql, table); slices.Contains(got, "keyed") {
			t.Errorf("%s must leave %s whole: %v", what, table, got)
		} else {
			t.Logf("must-fail control %s: %s read %v", what, table, got)
		}
	}
	return keyed, whole
}

// TestUnreadPartsStandWhereTheyStand holds unreadParts to standing each unread part in for what
// stands in its place, so the text parses and its own reads are classified: common table
// expressions first in a WITH list, after an ended one, before another or before the SELECT, with
// the WITH where the part opens the list, a name a suffix completes, a fragment of a WITH list a
// part ends, and a CASE's WHEN arms. A part that names a definition stays a name, and one that ends
// a select list stays a parameter, since a text is read as a statement before it is read as a
// fragment of a WITH list.
func TestUnreadPartsStandWhereTheyStand(t *testing.T) {
	columns := map[string]map[string]bool{
		"issues":             {"key": true, "parent_key": true},
		"messages":           {"id": true, "body": true},
		"pull_request_heads": {"repo": true, "issue_key": true},
	}
	for _, c := range []struct{ what, sql, table string }{
		{"CTE parts first in a WITH list and before its SELECT",
			`with recursive ⟨terms()⟩, ⟨heads(2, "")⟩ select repo from pull_request_heads where issue_key = $1`, "pull_request_heads"},
		{"CTE parts after an ended definition and before another",
			`with recursive subjects as (⟨subjects⟩), ⟨advances⟩, ⟨components⟩, chain as (select i.key from issues i where i.key = $1) select key from chain`, "issues"},
		{"a name a suffix completes, in a WITH list a part ends",
			`⟨resolved⟩_chain as (select i.key from issues i where i.key = $1), ⟨answer(resolved)⟩`, "issues"},
		{"WITH lists a part opens, first in the text and first in parentheses",
			`⟨roots⟩ select r.key from issues r join lateral (⟨thread("r.key")⟩, root as (select m.body from messages m where m.id = $2) select body from root) t on true where r.key = $1`, "messages"},
		{"a CASE's WHEN arms",
			`(case ⟨kind⟩ when 'issue' then ⟨id⟩ else case⟨arms⟩ else (select i.parent_key from issues i where i.key = $1) end end)`, "issues"},
		{"WHEN arms read alone",
			`when '⟨string(item)⟩' then (select i.parent_key from issues i where i.key = ⟨idExpr⟩)`, "issues"},
		{"a name first in an alias's column list",
			`select h.repo from unnest($1::text[]) with ordinality as answer (⟨strings.Join(names, ", ")⟩, place) join pull_request_heads h on h.repo = answer.repo where h.issue_key = $2`, "pull_request_heads"},
		{"a name last in a common table expression's column list",
			`with pulls (repo, ⟨strings.Join(names, ", ")⟩) as (select h.repo, h.issue_key from pull_request_heads h where h.issue_key = $1) select repo from pulls`, "pull_request_heads"},
		{"a select list after DISTINCT ON's expressions",
			`select distinct on (⟨relation⟩) ⟨columns⟩ from issues i where i.key = $1 order by ⟨relation⟩`, "issues"},
		{"a part that starts a subquery a clause of its query follows",
			`select c.key from (⟨candidates⟩ limit $2) c join issues i on i.key = c.key where i.key = $1`, "issues"},
		{"the arms of a UNION ALL",
			`with t as materialized (⟨first⟩ union all⟨second⟩) select i.key from issues i where i.key = $1`, "issues"},
		{"a body after AS NOT MATERIALIZED",
			`v as not materialized ⟨versions.SQL()⟩, t as (select i.key from issues i where i.key = $1)`, "issues"},
		{"parts side by side before the statement's SELECT",
			`with recursive s as (select 1), ⟨walk⟩⟨terms⟩ select i.key from issues i where i.key = $1`, "issues"},
		{"a FROM list a part starts and a join continues",
			`⟨candidates⟩ cross join lateral (select i.key from issues i where i.key = $1) c`, "issues"},
		{"a LATERAL join to the enclosing statement",
			`lateral (select i.key from issues i where i.key = $1) v`, "issues"},
		{"a predicate the code closes",
			`and not (exists (select 1 from issues i where i.key = $1 and (i.parent_key = ⟨parent⟩`, "issues"},
		{"a WITH list the code appends its SELECT to",
			`with t as materialized (select i.key from issues i where i.key = $1), ⟨rest⟩`, "issues"},
		{"a part after a quoted collation",
			`select i.key from issues i where i.key = $1 order by i.key collate "C" ⟨direction⟩`, "issues"},
		{"WHEN arms after a simple CASE's operand, before its END",
			`select (case (case when i.kind = 'block' then 'lens' else i.kind end)⟨cases⟩ end) from issues i where i.key = $1`, "issues"},
		{"WHEN arms after a simple CASE's operand, before its ELSE",
			`select i.key from issues i where i.key = $1 and (case i.kind ⟨arms⟩ else i.kind end) = 'x'`, "issues"},
	} {
		tree := parseText(c.sql)
		if tree == nil {
			t.Errorf("%s: %q does not parse, read as %q and %q", c.what, c.sql, unreadParts(c.sql, false), unreadParts(c.sql, true))
			continue
		}
		var got []string
		sites, _ := classifyTree("t.go:1", tree, migrated{tables: columns})
		for _, s := range sites {
			if s.Table == c.table {
				got = append(got, s.Rule)
			}
		}
		if !slices.Contains(got, "keyed") || slices.Contains(got, "whole") {
			t.Errorf("%s must read %s keyed: %v", c.what, c.table, got)
		}
	}
	if got, want := unreadParts(`with ⟨name⟩ as (select 1) select 1`, false), `with census_unread_901 as (select 1) select 1`; got != want {
		t.Errorf("a part that names a definition must stay a name: %q, want %q", got, want)
	}
	const listEnd = `select coalesce(i.key, i.parent_key), ⟨cols⟩`
	if got := unreadParts(listEnd, true); !strings.Contains(got, "census_unread_901 as (select 1)") {
		t.Errorf("the fragment reading must stand a part that ends the text after a list item as a definition: %q", got)
	}
	if got, want := unreadParts(listEnd, false), `select coalesce(i.key, i.parent_key), $901`; got != want || parseText(listEnd) == nil {
		t.Errorf("a part that ends a select list must stay a parameter in the statement reading: %q, want %q", got, want)
	}
}

// TestCallReadsALocalFunctionLiteral holds the renderer to reading a call of a function literal
// that a local variable is given once as the values its return statements give, its parameters
// bound to the call's arguments, and to leaving the call unread where the variable is given more
// than one value.
func TestCallReadsALocalFunctionLiteral(t *testing.T) {
	const src = `package p

func once() string {
	unnest := func(names string) string {
		return "unnest($1::text[]) with ordinality as answer (" + names + ", place)"
	}
	return "select answer.repo from " + unnest("repo")
}

func twice(other bool) string {
	unnest := func(names string) string { return "unnest($1::text[]) as answer (" + names + ")" }
	if other {
		unnest = func(names string) string { return "issues" }
	}
	return "select 1 from " + unnest("repo")
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{}).Check("p", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []string {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
				ret := fn.Body.List[len(fn.Body.List)-1].(*ast.ReturnStmt)
				return (&renderer{}).alts(renderScope{info: info, body: fn.Body, visiting: map[types.Object]bool{}}, ret.Results[0])
			}
		}
		t.Fatalf("no function %s", name)
		return nil
	}
	if got, want := read("once"), []string{"select answer.repo from unnest($1::text[]) with ordinality as answer (repo, place)"}; !slices.Equal(got, want) {
		t.Errorf("a function literal a local is given once must be read through: %q, want %q", got, want)
	}
	if got := read("twice"); len(got) != 1 || !strings.Contains(got[0], "⟨unnest(\"repo\")⟩") {
		t.Errorf("a local given two function literals must stay unread: %q", got)
	} else {
		t.Logf("must-fail control a local given two function literals: %q", got)
	}
}

// routePackage is src type-checked as one route file of a package p, as routesAtCut reads api.
func routePackage(t *testing.T, src string) *packages.Package {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "route_p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	pkg, err := (&types.Config{}).Check("p", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	return &packages.Package{PkgPath: "p", Types: pkg, TypesInfo: info, Syntax: []*ast.File{file}, CompiledGoFiles: []string{"route_p.go"}, Fset: fset}
}

// TestARouteReadsAtACutWhereItsReadClassAnswersAsOf holds routesAtCut to the as_of gate: a route
// reads at a cut, at each path it is mounted at, where its read class can hold asOfAnswers, and a
// /api/v2 row whose class v2AsOf takes from a /api/v1 route that answers reads at none, nor does a
// class a variable or a function gives asOfNoHistory. As the must-fail controls, that row reads at
// a cut where v2AsOf keeps asOfAnswers, and a class the census cannot read fails naming its route.
func TestARouteReadsAtACutWhereItsReadClassAnswersAsOf(t *testing.T) {
	const src = `package p

type asOfKind int

const (
	asOfNoHistory asOfKind = iota + 1
	asOfAnswers
	asOfCaller
	asOfMemberReads
)

type readEntry struct {
	AsOf   asOfKind
	AtACut string
}

type versions int

const (
	both versions = iota
	onlyV2
)

type routeDecl struct {
	Method, Pattern string
	Read            readEntry
}

type routeRow struct {
	Method, Pattern string
	Versions        versions
	Read            readEntry
}

var readNoHistory = readEntry{AsOf: asOfNoHistory}

func readNoHistoryNoted(note string) readEntry { return readEntry{AsOf: asOfNoHistory, AtACut: note} }

var declarations = map[string]routeDecl{}

func declaredRoute(name string) (routeDecl, bool) {
	route, ok := declarations[name]
	return route, ok
}

func declaredRead(name string) readEntry {
	route, declared := declaredRoute(name)
	if !declared {
		return readEntry{}
	}
	return v2AsOf(route.Read)
}

func v2AsOf(entry readEntry) readEntry {
	if entry.AsOf != asOfCaller && entry.AsOf != asOfMemberReads {
		entry.AsOf, entry.AtACut = asOfNoHistory, ""
	}
	return entry
}

var routes = []any{
	routeDecl{Method: "GET", Pattern: "/api/v1/answers", Read: readEntry{AsOf: asOfAnswers}},
	routeDecl{Method: "GET", Pattern: "/api/v1/present", Read: readNoHistory},
	routeDecl{Method: "GET", Pattern: "/api/v1/noted", Read: readNoHistoryNoted("x")},
	routeDecl{Method: "POST", Pattern: "/api/v1/write"},
	routeRow{Method: "GET", Pattern: "/answers", Versions: onlyV2, Read: declaredRead("GET /api/v1/answers")},
	routeRow{Method: "GET", Pattern: "/both", Read: readEntry{AsOf: asOfAnswers}},
}
`
	got, err := routesAtCut(routePackage(t, src))
	if want := []string{"GET /api/v1/answers", "GET /api/v1/both", "GET /api/v2/both"}; err != nil || !slices.Equal(slices.Sorted(maps.Keys(got)), want) {
		t.Errorf("the routes that read at a cut must be those whose class can hold asOfAnswers: %v %q, want %q", err, slices.Sorted(maps.Keys(got)), want)
	}
	kept := strings.Replace(src, "entry.AsOf != asOfCaller && ", "entry.AsOf != asOfAnswers && entry.AsOf != asOfCaller && ", 1)
	if got, err := routesAtCut(routePackage(t, kept)); err != nil || !got["GET /api/v2/answers"] {
		t.Errorf("a /api/v2 row whose class v2AsOf keeps asOfAnswers must read at a cut: %v %v", err, got)
	} else {
		t.Logf("must-fail control v2AsOf keeps asOfAnswers: GET /api/v2/answers reads at a cut")
	}
	unread := strings.Replace(src, `Read: readNoHistory}`, `Read: pick()}`, 1) + "\nfunc pick() readEntry {\n\tfor range 2 {\n\t}\n\treturn readNoHistory\n}\n"
	if _, err := routesAtCut(routePackage(t, unread)); err == nil || !strings.Contains(err.Error(), "GET /api/v1/present") {
		t.Errorf("a read class the census cannot read must fail naming its route: %v", err)
	} else {
		t.Logf("must-fail control a read class it cannot read: %v", err)
	}
}

// TestAReadAtACutReadsItsTablesShadow holds the shadow rule to the statement the store sends at a
// cut: a keyed read of issues reads the issues shadow, so it holds issues by its key and each table
// the shadow reads, the issue's events by its key among them; a prefix column stays a prefix, and a
// constant a constant; and a read of comments holds the migration runner's row of the migration
// that began the post history. As the must-fail controls, a shadow that reads a table no migration
// creates, the runner's own among them where the census holds no columns of it, fails naming that
// table and the read's position.
func TestAReadAtACutReadsItsTablesShadow(t *testing.T) {
	sch, err := schemaOf(filepath.Join("..", "..", migrationsAt))
	if err != nil {
		t.Fatal(err)
	}
	columns := sch.tables
	schema := maps.Clone(columns)
	columns["schema_migrations"] = map[string]bool{"version": true, "applied_at": true}
	rules := func(t *testing.T, st site) []string {
		t.Helper()
		sites, bound, err := shadowSites(st, migrated{tables: columns})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(bound, "with "+st.Table+" as not materialized (") {
			t.Errorf("the read of %s must be bound to its shadow: %q", st.Table, bound)
		}
		var out []string
		for _, s := range sites {
			out = append(out, fmt.Sprintf("%s %s %v %v %v", s.Table, s.Rule, s.Keys, s.Prefix, s.Match))
		}
		return out
	}
	got := rules(t, site{Table: "issues", Pos: "p.go:1", Rule: "keyed", Keys: []string{"key"}})
	for _, want := range []string{"issues keyed [key] [] map[]", "events keyed [issue_key] [] map[]", "artifact_versions keyed [artifact_id] [] map[]"} {
		if !slices.Contains(got, want) {
			t.Errorf("a keyed read of issues at a cut must hold %q: %q", want, got)
		}
	}
	if got := rules(t, site{Table: "issues", Pos: "p.go:1", Rule: "whole"}); !slices.Contains(got, "issues whole [] [] map[]") || !slices.Contains(got, "events keyed [issue_key] [] map[]") {
		t.Errorf("a whole read of issues at a cut must hold issues whole and the events of each: %q", got)
	}
	if got := rules(t, site{Table: "asks", Pos: "p.go:1", Rule: "keyed", Prefix: []string{"id"}}); !slices.Contains(got, "asks keyed [] [id] map[]") {
		t.Errorf("a prefix read of asks at a cut must hold asks by the prefix: %q", got)
	}
	if got := rules(t, site{Table: "events", Pos: "p.go:1", Rule: "matched", Match: map[string][]string{"type": {"ask.opened"}}}); !slices.Equal(got, []string{"events matched [] [] map[type:[ask.opened]]"}) {
		t.Errorf("a matched read of events at a cut must hold events by its constants: %q", got)
	}
	if got := rules(t, site{Table: "comments", Pos: "p.go:1", Rule: "keyed", Keys: []string{"id"}}); !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "schema_migrations matched [] [] map[version:[") }) {
		t.Errorf("a read of comments at a cut must hold the migration runner's row of the post history's start: %q", got)
	}
	for what, held := range map[string]map[string]map[string]bool{"post_body_history": columns, "schema_migrations": schema} {
		dropped := maps.Clone(held)
		delete(dropped, what)
		if _, _, err := shadowSites(site{Table: "comments", Pos: "p.go:1", Rule: "whole"}, migrated{tables: dropped}); err == nil || !strings.Contains(err.Error(), what) || !strings.Contains(err.Error(), "p.go:1") {
			t.Errorf("a shadow that reads %s, which the census holds no columns of, must fail naming it and the position: %v", what, err)
		} else {
			t.Logf("must-fail control %s dropped: %v", what, err)
		}
	}
}

// TestARouteHoldsWhatItReadsAtACutAndWhatItsMembersRead holds completeRoutes to the routes it
// completes: a route that reads at a cut gains the shadow's reads of each of its sites of a
// shadowed table, the layers' among them, and none for a conflict's; a route that does not read
// at a cut gains none; and a route that serves other routes through a mux holds each member's
// reads, those it reads at a cut among them. As the must-fail controls, a member no route is, a
// member that itself serves a mux, which the census reads one mux deep, and a serving route the
// census does not hold fail naming it.
func TestARouteHoldsWhatItReadsAtACutAndWhatItsMembersRead(t *testing.T) {
	list := &siteList{index: map[string]int{}}
	add := func(st site) int { return list.add(st, review{site: st}) }
	issues := add(site{Table: "issues", Pos: "h.go:1", Rule: "keyed", Keys: []string{"key"}})
	conflict := add(site{Table: "asks", Pos: "h.go:2", Rule: "conflict", Inserted: map[string]insertedValue{"id": {Bound: true}}})
	layer := add(site{Table: "projects", Pos: "layer.go:1", Rule: "keyed", Keys: []string{"key"}})
	people := add(site{Table: "people", Pos: "m.go:1", Rule: "whole"})
	var asked []string
	cut := newCutReads(list, func(st site) ([]site, string, error) {
		asked = append(asked, st.Table)
		return []site{st, {Table: "events", Pos: st.Pos, Rule: "keyed", Keys: []string{st.Table}}}, "bound", nil
	})
	routes := map[string][]int{
		"GET /at":      {issues, conflict, layer},
		"GET /present": {issues, conflict, layer},
		"GET /member":  {people, layer},
		"GET /many":    {layer},
	}
	shadowed := func(ids []int) []string {
		var out []string
		for _, id := range ids {
			if st := list.sites[id]; st.Table == "events" {
				out = append(out, st.Keys...)
			}
		}
		slices.Sort(out)
		return out
	}
	n, err := cut.completeRoutes(routes, map[string]bool{"GET /at": true}, map[string][]string{"GET /many": {"GET /at", "GET /member"}})
	if err != nil || n != 1 {
		t.Fatalf("one route reads at a cut: %d %v", n, err)
	}
	if got := shadowed(routes["GET /at"]); !slices.Equal(got, []string{"issues", "projects"}) || slices.Contains(asked, "asks") {
		t.Errorf("a route at a cut must hold the shadow's reads of its sites, the layers' among them, and none of a conflict's: %q, read %q", got, asked)
	}
	if got := shadowed(routes["GET /present"]); len(got) != 0 {
		t.Errorf("a route at no cut must hold no shadow's reads: %q", got)
	}
	if got := shadowed(routes["GET /many"]); !slices.Equal(got, []string{"issues", "projects"}) || !slices.Contains(routes["GET /many"], people) {
		t.Errorf("a route that serves others through a mux must hold each member's reads, at a cut too: %q %v", got, routes["GET /many"])
	}
	for what, c := range map[string]struct {
		members map[string][]string
		named   string
	}{
		"a member no route is":                     {map[string][]string{"GET /many": {"GET /missing"}}, "GET /missing"},
		"a member that itself serves a mux":        {map[string][]string{"GET /many": {"GET /present"}, "GET /present": {"GET /member"}}, "GET /present"},
		"a serving route the census does not hold": {map[string][]string{"GET /nowhere": {"GET /member"}}, "GET /nowhere"},
	} {
		if _, err := cut.completeRoutes(routes, nil, c.members); err == nil || !strings.Contains(err.Error(), c.named) {
			t.Errorf("%s must fail naming %s: %v", what, c.named, err)
		} else {
			t.Logf("must-fail control %s: %v", what, err)
		}
	}
}

// TestAMuxOfRoutesIsReadByItsList holds routeMuxes to the mux a function builds of other routes'
// layers: the field it is stored in serves the routes of the package list it ranges over, and
// routeHandler, which mounts each route alone, and the router, which mounts each route of the
// server's route table (routes) in a mux its caller gives, build none; the router's mount of a
// variable it gives each row's handler, in a mux a local variable holds and a field of the server
// stores, under a condition on the row, serves the routes the condition admits. As the must-fail
// controls, a builder whose routes are no package list of names, whose mux is stored in no field,
// that takes routeLayers as a method value, that mounts routeHandler, that mounts routeHandler in a
// mux its caller gives for routes other than the table's, that mounts only the table's rows a
// condition or a continue lets through, or that writes the table's variable or the row before it
// mounts fails naming it; so does a router whose conditional mount is under a condition or a
// function the census cannot read, in a mux stored in no field, or whose handler's variable is
// also used otherwise; and a server with no routeLayers, or no server, fails naming it.
func TestAMuxOfRoutesIsReadByItsList(t *testing.T) {
	const src = `package p

type apiRoute struct{ Method, Pattern string }

type mux struct{ handlers map[string]func() }

func (m *mux) Handle(name string, h func()) { m.handlers[name] = h }

type server struct {
	reads *mux
	agent *mux
	count int
}

var readRoutes = []string{"GET /api/v1/a", "GET /api/v1/b"}

func (s *server) routeLayers(route apiRoute) func() { return func() {} }

func (s *server) routeHandler(route apiRoute) func() { return s.routeLayers(route) }

func readsMux(s *server, byName map[string]apiRoute) *mux {
	m := &mux{handlers: map[string]func(){}}
	for _, name := range readRoutes {
		m.Handle(name, s.routeLayers(byName[name]))
	}
	return m
}

func (s *server) register(byName map[string]apiRoute) { s.reads = readsMux(s, byName) }

func (s *server) routes() []apiRoute { return nil }

func (s *server) route(m *mux) {
	routes := s.routes()
	for _, r := range routes {
		m.Handle(r.Method+" "+r.Pattern, s.routeHandler(r))
	}
}

func agentRead(pattern string) bool {
	switch pattern {
	case "/api/v1/a", "/api/v1/c":
		return true
	}
	return false
}

func (s *server) routeAgents(m *mux) {
	agent := &mux{handlers: map[string]func(){}}
	s.agent = agent
	for _, r := range s.routes() {
		h := s.routeHandler(r)
		m.Handle(r.Method+" "+r.Pattern, h)
		if r.Method == "GET" && agentRead(r.Pattern) {
			agent.Handle(r.Method+" "+r.Pattern, h)
		}
	}
}
`
	names := []string{"GET /api/v1/a", "GET /api/v1/b", "GET /api/v1/c", "POST /api/v1/a"}
	got, err := routeMuxes(routePackage(t, src), names)
	var fields []string
	for field, names := range got {
		fields = append(fields, field.Name()+" "+strings.Join(names, ","))
	}
	slices.Sort(fields)
	if want := []string{"agent GET /api/v1/a,GET /api/v1/c", "reads GET /api/v1/a,GET /api/v1/b"}; err != nil || !slices.Equal(fields, want) {
		t.Errorf("the field a mux of other routes is stored in must serve the routes of its list: %v %q, want %q", err, fields, want)
	}
	for what, changed := range map[string]struct{ src, named string }{
		"routes no package list names":         {strings.Replace(src, "range readRoutes", "range names()", 1) + "\nfunc names() []string { return readRoutes }\n", "readsMux"},
		"a mux stored in no field":             {strings.Replace(src, "s.reads = readsMux(s, byName)", "_ = readsMux(s, byName)", 1), "readsMux"},
		"routeLayers taken as a method value":  {src + "\nfunc layers(s *server) func(apiRoute) func() { return s.routeLayers }\n", "layers"},
		"a mux of routeHandler":                {src + "\nfunc handlers(s *server, r apiRoute) *mux { return &mux{handlers: map[string]func(){\"x\": s.routeHandler(r)}} }\n", "handlers"},
		"members mounted in a caller's mux":    {src + "\nfunc mountReads(m *mux, s *server, byName map[string]apiRoute) {\n\tfor _, name := range readRoutes {\n\t\tm.Handle(name, s.routeHandler(byName[name]))\n\t}\n}\n", "mountReads"},
		"some rows a condition mounts":         {src + "\nfunc (s *server) mountSome(m *mux) {\n\tfor _, r := range s.routes() {\n\t\tif r.Method == \"GET\" {\n\t\t\tm.Handle(r.Method+\" \"+r.Pattern, s.routeHandler(r))\n\t\t}\n\t}\n}\n", "mountSome"},
		"some rows a continue lets through":    {src + "\nfunc (s *server) skipSome(m *mux) {\n\tfor _, r := range s.routes() {\n\t\tif r.Method == \"GET\" {\n\t\t\tcontinue\n\t\t}\n\t\tm.Handle(r.Method+\" \"+r.Pattern, s.routeHandler(r))\n\t}\n}\n", "skipSome"},
		"a table its variable is cut from":     {src + "\nfunc (s *server) mountCut(m *mux) {\n\troutes := s.routes()\n\troutes = routes[:1]\n\tfor _, r := range routes {\n\t\tm.Handle(r.Method+\" \"+r.Pattern, s.routeHandler(r))\n\t}\n}\n", "mountCut"},
		"a row the body writes":                {src + "\nfunc (s *server) mountOther(m *mux) {\n\tfor _, r := range s.routes() {\n\t\tr = apiRoute{Method: \"GET\"}\n\t\tm.Handle(r.Method+\" \"+r.Pattern, s.routeHandler(r))\n\t}\n}\n", "mountOther"},
		"a server with no routeLayers":         {strings.ReplaceAll(src, "routeLayers", "layers"), "routeLayers"},
		"no server":                            {strings.ReplaceAll(src, "server", "srv"), "no server"},
		"a condition the census cannot read":   {strings.Replace(src, `r.Method == "GET" && agentRead(r.Pattern)`, "len(r.Pattern) > 1", 1), "routeAgents"},
		"a function the census cannot read":    {strings.Replace(src, "\treturn false\n}", "\treturn pattern == \"/x\"\n}", 1), "agentRead"},
		"a conditional mux stored in no field": {strings.Replace(src, "s.agent = agent", "_ = agent", 1), "routeAgents"},
		"a handler used beside its mounts":     {strings.Replace(src, "\t\th := s.routeHandler(r)\n", "\t\th := s.routeHandler(r)\n\t\tkeep(h)\n", 1) + "\nfunc keep(func()) {}\n", "routeAgents"},
	} {
		if _, err := routeMuxes(routePackage(t, changed.src), names); err == nil || !strings.Contains(err.Error(), changed.named) {
			t.Errorf("%s must fail naming %s: %v", what, changed.named, err)
		} else {
			t.Logf("must-fail control %s: %v", what, err)
		}
	}
}

// TestTheMigrationRunnersTableIsReadFromItsCreate holds migrationVersionsTable to the store's own
// declaration of the table its runner records migrations in: its name, and the columns its create
// statement names. As the must-fail control, a store whose create statement the census cannot
// find fails naming the table.
func TestTheMigrationRunnersTableIsReadFromItsCreate(t *testing.T) {
	const src = `package store

const versionTable = "schema_migrations"

var identity = "name text"

func create() string {
	return ` + "`" + `
		create table if not exists schema_migrations (
			version bigint primary key,
			applied_at timestamptz not null default now(),
			` + "`" + ` + identity + ` + "`" + `
		)` + "`" + `
}
`
	store := func(src string) []*packages.Package {
		p := routePackage(t, src)
		p.PkgPath = modulePath + "/internal/dispatch/store"
		return []*packages.Package{p}
	}
	name, columns, err := migrationVersionsTable(store(src))
	if err != nil || name != "schema_migrations" || !maps.Equal(columns, map[string]bool{"version": true, "applied_at": true}) {
		t.Errorf("the runner's table must be read from its create statement: %q %v %v", name, columns, err)
	}
	if _, _, err := migrationVersionsTable(store(strings.Replace(src, "create table if not exists", "create table", 1))); err == nil || !strings.Contains(err.Error(), "schema_migrations") {
		t.Errorf("a store whose create statement the census cannot find must fail naming its table: %v", err)
	} else {
		t.Logf("must-fail control no create statement: %v", err)
	}
}

// TestEveryReadOfTheMigrationRunnersTableIsHeld holds the census's columns (censusSchema) to the
// migration runner's table beside the migrations' tables, so any statement of B that reads it, not
// only a shadow's, holds it as it reads it: whole for a health check's maximum version, keyed for
// a read of one version. As the must-fail control, the migrations' tables alone hold no site of it.
func TestEveryReadOfTheMigrationRunnersTableIsHeld(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "0001_init.up.sql"), []byte("create table issues (key text primary key);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := routePackage(t, `package store

const versionTable = "schema_migrations"

const create = "create table if not exists schema_migrations (\n\tversion bigint primary key,\n\tapplied_at timestamptz not null default now()\n)"
`)
	store.PkgPath = modulePath + "/internal/dispatch/store"
	sch, err := censusSchema(dir, []*packages.Package{store})
	if err != nil || sch.tables["issues"] == nil || !sch.tables["schema_migrations"]["version"] {
		t.Fatalf("the census's columns must hold the migrations' tables and the runner's: %v %v", sch.tables, err)
	}
	columns := sch.tables
	const src = `package p

func health() string { return "select coalesce(max(version), 0)::bigint from schema_migrations" }

func began() string { return "select m.applied_at from schema_migrations m where m.version = $1" }
`
	for name, want := range map[string]string{"health": "schema_migrations whole ", "began": "schema_migrations keyed version"} {
		if got := siteRules(functionStatements(t, src, name), columns); !slices.Contains(got, want) {
			t.Errorf("%s must read %q: %q", name, want, got)
		}
	}
	migrations, err := schemaOf(dir)
	schema := migrations.tables
	if err != nil {
		t.Fatal(err)
	}
	if got := siteRules(functionStatements(t, src, "health"), schema); len(got) != 0 {
		t.Errorf("the migrations' tables alone must hold no site of the runner's table: %q", got)
	} else {
		t.Logf("must-fail control the migrations' tables alone: %q", got)
	}
}

// TestAViewReadHoldsTheTablesItsDefinitionReads holds schemaOf and the classifier to the views the
// migrations leave: a read of a view holds each table its definition reads, as the definition
// reads it, through a view the definition reads too, by the definition a CREATE OR REPLACE VIEW
// leaves, a renamed view by its new name, a view over a table renamed since by the table's new
// name, which a new table of the old name does not take, and a materialized view by its definition
// and by its own rows, whole, in a text that parses and as a word of one that does not. As the
// must-fail controls, a dropped view's name, a view a DROP ... CASCADE of the table under it
// dropped, and a name neither a table nor a view are unknown, and schemaOf fails naming a view
// that also defines a common table expression of a renamed table's name. unnamedRelations then
// fails naming each unknown name and its position (TestEachExemptionIsHeldToItsStatement).
func TestAViewReadHoldsTheTablesItsDefinitionReads(t *testing.T) {
	dir := t.TempDir()
	for name, sql := range map[string]string{
		"0001_init.up.sql": "create table files (repo text, number int, base_ref text);\ncreate table pushes (repo text, base_ref text, at timestamptz);\ncreate table old_lists (repo text);\ncreate table drafts (repo text);\ncreate table cascaded (repo text);\n",
		"0002_views.up.sql": "create view current_files as select f.repo, f.number from files f left join pushes p on p.repo = f.repo and p.base_ref = f.base_ref where p.at is null;\n" +
			"create view lists as select repo from old_lists;\ncreate view nested as select c.repo from current_files c;\ncreate view gone as select repo from files;\ncreate view before as select repo from pushes;\n" +
			"create view over_drafts as select repo from drafts;\ncreate view over_cascaded as select repo from cascaded;\ncreate view over_over as select repo from over_cascaded;\n",
		"0003_replace.up.sql": "create or replace view lists as select repo from files;\ndrop view gone;\nalter view before rename to after;\ncreate materialized view figures as select repo from pushes;\n" +
			"alter table drafts rename to drafts_old;\ncreate table drafts (repo text, kept boolean);\ndrop table cascaded cascade;\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(sql), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sch, err := schemaOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	const src = `package p

func current() string { return "select c.number from current_files c where c.repo = $1" }

func nestedRead() string { return "select n.repo from nested n" }

func nestedWord() string { return "select n.repo from nested n order by" }

func replaced() string { return "select l.repo from lists l" }

func renamed() string { return "select a.repo from after a" }

func figures() string { return "select f.repo from figures f" }

func dropped() string { return "select g.repo from gone g" }

func unknown() string { return "select u.repo from unmigrated u" }

func catalog() string { return "select c.relname from pg_catalog.pg_class c join pg_inherits h on h.inhrelid = c.oid" }

func fragment() string { return "select o.repo from own_rows o" }

func defines() string { return "own_rows as (select repo from files)" }

func aliased(table string) string { return "select t.repo from " + table + " t" }

func emptyTable() string { return aliased("") }

var walkOf func(string) string

func standingRead() string { return "(" + walkOf(` + "`standing`" + `) + " select s.repo from standing s)" }

var kindOf func() string

func legName() string { return "own_window_" + kindOf() }

func legs() string { return legName() + " as (select repo from files)" }

func legsRead() string { return "select 1 from own_window_" }

func idleRead() string { return "select i.repo from idle_subjects i" }

func removalRead() string { return "select max(removal.repo) from removal" }

func overDrafts() string { return "select d.repo from over_drafts d" }

func cascadedRead() string { return "select o.repo from over_over o" }

func qualified() string { return "select p.repo from public.own_rows p" }
`
	reads := func(name string) ([]string, []string) {
		stmts := functionStatements(t, src, name)
		var unknown []string
		for _, s := range stmts {
			_, names := classify(s, sch)
			unknown = append(unknown, names...)
		}
		return siteRules(stmts, sch.tables), unknown
	}
	viewRules := func(stmts []statement) []string {
		var out []string
		for _, s := range stmts {
			sites, _ := classify(s, sch)
			for _, st := range sites {
				out = append(out, st.Table+" "+st.Rule+" "+strings.Join(st.Keys, "+"))
			}
		}
		slices.Sort(out)
		return out
	}
	for name, want := range map[string][]string{
		"current":    {"files whole ", "pushes keyed base_ref+repo"},
		"nestedRead": {"files whole ", "pushes keyed base_ref+repo"},
		"nestedWord": {"files whole-unclassified ", "pushes whole-unclassified "},
		"replaced":   {"files whole "},
		"renamed":    {"pushes whole "},
		"figures":    {"figures whole ", "pushes whole "},
		"overDrafts": {"drafts_old whole "},
	} {
		if got := viewRules(functionStatements(t, src, name)); !slices.Equal(got, want) {
			t.Errorf("%s must read %q: %q", name, want, got)
		}
	}
	for name, want := range map[string][]string{
		"dropped":      {"gone"},
		"unknown":      {"unmigrated"},
		"cascadedRead": {"over_over"},
		"catalog":      {"pg_catalog.pg_class", "pg_inherits"},
		"fragment":     {"own_rows"},
		"qualified":    {"public.own_rows"},
		"aliased":      {"census_unread_901", "t…"},
		"standingRead": {"standing"},
		"legsRead":     {"own_window_…"},
		"idleRead":     {"idle_subjects"},
		"removalRead":  {"removal…"},
	} {
		if got, unknown := reads(name); len(got) != 0 || !slices.Equal(unknown, want) {
			t.Errorf("%s must read no table and name %q unknown: %q %q", name, want, got, unknown)
		}
	}
	shadowed := t.TempDir()
	if err := os.WriteFile(filepath.Join(shadowed, "0001_init.up.sql"), []byte("create table t (a int);\ncreate view w as with t as (select a from t) select a from t;\nalter table t rename to t2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := schemaOf(shadowed); err == nil || !strings.Contains(err.Error(), "view w") || !strings.Contains(err.Error(), "0001_init.up.sql") {
		t.Errorf("a rename of a table a view reads beside a common table expression of its name must fail naming the view and the file: %v", err)
	} else {
		t.Logf("must-fail control a rename a view's names cannot follow: %v", err)
	}
	var stmts []statement
	unknown := map[statement][]string{}
	for _, name := range []string{"dropped", "unknown", "cascadedRead", "catalog", "fragment", "qualified", "defines", "aliased", "standingRead", "legs", "legsRead", "idleRead", "removalRead"} {
		for _, s := range functionStatements(t, src, name) {
			stmts = append(stmts, s)
			_, unknown[s] = classify(s, sch)
		}
	}
	literals := []moduleLiteral{
		{place: "p.go:90:1", text: "), idle_subjects as (", enclosing: "with attempts as (select 1), idle_subjects as (", users: []string{"p.go:90"}},
		{place: "p.go:91:1", text: " removal", enclosing: "select max(removal.repo) from ⟨tables.texts⟩ removal", users: []string{"p.go:91"}},
	}
	err = unnamedRelations(stmts, literals, unknown, func(string) []uint64 { return []uint64{1} }, func(statement) reach { return reachesDB }, nil)
	for _, named := range []string{"p.go:15: gone", "p.go:17: unmigrated", "p.go:47: over_over", "p.go:49: public.own_rows"} {
		if err == nil || !strings.Contains(err.Error(), named) {
			t.Errorf("a dropped view's name, a view a cascade dropped, a name no migration creates and a qualified name sharing a common table expression's must fail naming each and its position (%s): %v", named, err)
		}
	}
	t.Logf("must-fail control names no migration creates: %v", err)
	for _, held := range []string{"pg_catalog.pg_class", "pg_inherits", "own_rows", "census_unread_901", "t…", "standing", "own_window_…", "idle_subjects", "removal…"} {
		if err != nil && regexp.MustCompile(`(?m): `+regexp.QuoteMeta(held)+`$`).MatchString(err.Error()) {
			t.Errorf("a name that holds none of Dispatch's rows (%s) must pass: %v", held, err)
		}
	}
}

// TestEachExemptionIsHeldToItsStatement holds unnamedRelations to its reasons, each read in the
// statement's own texts or in a definition whose code every walk that reaches the statement's
// function reaches (walksAt): a common table expression the statement's own texts define passes a
// name, even where no walk is known to reach it, and one another statement or a module literal's
// expression defines passes it only so; a name each writing of which in the statement lies in a
// literal whose code only walks that reach a definition reach passes, every such literal; a name
// every module literal writes only in an expression that defines it passes anywhere; a completed
// name passes by a common table expression whose name starts and ends as it does; an alias after
// a part, public's among them, a name handed to a part and a literal that begins with an alias
// pass where the statement's own texts hold them; the census's whole stand-ins, unqualified or in
// public, the catalogs, the events database and the broker's migration table pass, each
// unqualified but for the catalogs' and the events database's schemas; every name of a text that
// reaches no database call, a route's description or a log line, passes; of a text dbReach can
// tell neither of, a name SQL cannot follow as the text does (unfollowed) passes; and every name
// of such a text a reviewed entry names by its position and exact text passes, the text itself
// named in the failure where no entry does. As the must-fail controls, each name whose reason sits
// only where some walk reaching the statement does not reach, or that no walk is known to reach, a
// name one of whose carriers such a walk reaches or one writing of which no literal carries, an
// alias after a part, a handed name and an alias literal that only another statement or no
// statement writes, a qualified name of another schema or of public but for a stand-in or an alias
// after a part, a stand-in within a name, a completed name whose end no common table expression
// shares, a name a literal writes outside a defining expression, a function whose body the census
// cannot read, prose's words in a text that reaches a database call, and a name SQL can follow in
// a text dbReach can tell neither of, fail naming the statement; and a reviewed entry whose text
// changed, whose position is gone, or whose text dbReach shows reaches a database call fails
// naming the entry and passes no name.
func TestEachExemptionIsHeldToItsStatement(t *testing.T) {
	statements := []struct {
		s       statement
		unknown []string
	}{
		{statement{pos: "q.go:1", text: "select o.repo from own_rows o"}, []string{"own_rows"}},
		{statement{pos: "q.go:2", text: "own_rows as (select repo from files)"}, nil},
		{statement{pos: "q.go:3", text: "select 1 from tv"}, []string{"tv…"}},
		{statement{pos: "q.go:4", text: "tv_versions as (select 1)"}, nil},
		{statement{pos: "q.go:5", text: "select 1 from meaning_⟨k⟩_x m"}, []string{"meaning_…_x"}},
		{statement{pos: "q.go:6", text: "meaning_doc as (select 1)"}, nil},
		{statement{pos: "q.go:7", text: "select 1 from leg_⟨k⟩_fit m"}, []string{"leg_…_fit"}},
		{statement{pos: "q.go:8", text: "leg_doc_fit as (select 1)"}, nil},
		{statement{pos: "q.go:9", text: "select 1 from census_outer join files f on true"}, []string{"census_outer", "information_schema.tables", "events.x", "broker_schema_migrations", "pg_class", "census_unread_902", "public.census_unread_903", "census_unread_901_x", "public.census_unread_904_x", "other.census_outer", "public.broker_schema_migrations", "public.pg_x"}},
		{statement{pos: "q.go:10", text: "select 1 from idle i"}, []string{"idle"}},
		{statement{pos: "q.go:11", text: "select r.x from removal where r.x = 1"}, []string{"removal…"}},
		{statement{pos: "q.go:12", text: "select f(1)"}, []string{"f(text) has a body written in c, which the census does not read"}},
		{statement{pos: "q.go:13", text: "select 1 from aa"}, []string{"aa"}},
		{statement{pos: "q.go:14", text: "select 1 from ⟨t⟩ aa"}, []string{"aa"}},
		{statement{pos: "q.go:15", text: "select 1 from bb"}, []string{"bb"}},
		{statement{pos: "q.go:16", text: "⟨walk(`bb`)⟩ select 1"}, []string{"bb"}},
		{statement{pos: "q.go:17", text: "select c.x from cc"}, []string{"cc…"}},
		{statement{pos: "q.go:18", text: "select 1 from jj j union select 1 from jj k"}, []string{"jj"}},
		{statement{pos: "q.go:19", text: "select 1 from kk k join kk m on true"}, []string{"kk"}},
		{statement{pos: "q.go:28", text: "select 1 from ee", own: "ee as (select 1)"}, []string{"ee"}},
		{statement{pos: "q.go:29", text: "select 1 from ff_⟨k⟩", own: "ff_⟨k⟩ as (select 1)"}, []string{"ff_…"}},
		{statement{pos: "q.go:30", text: "select 1 from public.⟨t⟩ gg"}, []string{"public.gg"}},
		{statement{pos: "q.go:31", text: "select 1 from public.gg"}, []string{"public.gg"}},
		{statement{pos: "q.go:32", text: "select 1 from hh_⟨k⟩", own: "hh_doc as (select 1)"}, []string{"hh_…"}},
		{statement{pos: "q.go:33", text: "Move under a parent from above and update the issue"}, []string{"above" + unfollowed}},
		{statement{pos: "q.go:34", text: "dispatch: the room closes and the document settles from the store"}, []string{"the"}},
	}
	var stmts []statement
	unknown := map[statement][]string{}
	for _, st := range statements {
		stmts = append(stmts, st.s)
		unknown[st.s] = st.unknown
	}
	literal := func(at, text, enclosing string) moduleLiteral {
		return moduleLiteral{place: at + ":1", text: text, enclosing: enclosing, users: []string{at}}
	}
	literals := []moduleLiteral{
		literal("q.go:50", "), idle as (", "with a as (select 1), idle as ("),
		literal("q.go:51", "idle i join issues", "with idle as (select 1) select 1 from idle i join issues"),
		literal("q.go:52", " removal where r.x = 1", "select r.x from ⟨t⟩ removal where r.x = 1"),
		literal("q.go:53", "from idle", "select 1 from idle"),
		literal("q.go:54", " cc on true", "select c.x from ⟨t⟩ cc on true"),
		literal("q.go:55", "from jj j", "select 1 from jj j"),
		literal("q.go:56", "from jj k", "select 1 from jj k"),
		literal("q.go:57", "jj as (select 1)", "jj as (select 1)"),
		literal("q.go:58", "from kk k", "select 1 from kk k"),
		literal("q.go:59", "kk as (select 1)", "kk as (select 1)"),
	}
	everywhere := func(string) []uint64 { return []uint64{0b11} }
	// Route 1 holds every statement and route 2 only the statements: the definitions and the
	// literals sit on route 1 alone, but where overrides gives other walks, or none for 0.
	split := func(overrides map[string]uint64) func(string) []uint64 {
		return func(at string) []uint64 {
			if w, ok := overrides[at]; ok {
				if w == 0 {
					return nil
				}
				return []uint64{w}
			}
			if n, _ := strconv.Atoi(strings.TrimPrefix(at, "q.go:")); n >= 50 || slices.Contains([]int{2, 4, 6, 8}, n) {
				return []uint64{0b01}
			}
			return []uint64{0b11}
		}
	}
	named := func(err error, s string) bool {
		return err != nil && regexp.MustCompile(`(?m)^\t`+regexp.QuoteMeta(s)+`$`).MatchString(err.Error())
	}
	reachAll := func(statement) reach { return reachesDB }
	err := unnamedRelations(stmts, literals, unknown, everywhere, reachAll, nil)
	for _, passes := range []string{"q.go:1: own_rows", "q.go:3: tv…", "q.go:7: leg_…_fit", "q.go:9: census_outer", "q.go:9: information_schema.tables", "q.go:9: events.x", "q.go:9: broker_schema_migrations", "q.go:9: pg_class", "q.go:9: census_unread_902", "q.go:9: public.census_unread_903", "q.go:10: idle", "q.go:11: removal…", "q.go:14: aa", "q.go:16: bb", "q.go:18: jj", "q.go:19: kk", "q.go:28: ee", "q.go:29: ff_…", "q.go:30: public.gg", "q.go:32: hh_…"} {
		if named(err, passes) {
			t.Errorf("%s must pass where every walk reaching it reaches its reason's text: %v", passes, err)
		}
	}
	for _, fails := range []string{"q.go:5: meaning_…_x", "q.go:9: census_unread_901_x", "q.go:9: public.census_unread_904_x", "q.go:9: other.census_outer", "q.go:9: public.broker_schema_migrations", "q.go:9: public.pg_x", "q.go:12: f(text) has a body written in c, which the census does not read", "q.go:13: aa", "q.go:15: bb", "q.go:17: cc…", "q.go:31: public.gg", "q.go:33: above", "q.go:34: the"} {
		if !named(err, fails) {
			t.Errorf("%s must fail naming it: %v", fails, err)
		}
	}
	t.Logf("must-fail control names no reason passes: %v", err)
	prose := func(class reach) func(statement) reach {
		return func(s statement) reach {
			if s.pos == "q.go:33" || s.pos == "q.go:34" {
				return class
			}
			return reachesDB
		}
	}
	err = unnamedRelations(stmts, literals, unknown, everywhere, prose(reachesNone), nil)
	if err == nil || strings.Contains(err.Error(), "q.go:33") || strings.Contains(err.Error(), "q.go:34") || !named(err, "q.go:13: aa") {
		t.Errorf("the names of a text that reaches no database call must pass, and the census must still fail on the others: %v", err)
	}
	err = unnamedRelations(stmts, literals, unknown, everywhere, prose(reachesUnknown), nil)
	if named(err, "q.go:33: above") || !named(err, "q.go:34: the") || !named(err, "q.go:13: aa") {
		t.Errorf("in a text dbReach can tell neither of, a name SQL cannot follow must pass and one SQL can follow must fail: %v", err)
	}
	room := "dispatch: the room closes and the document settles from the store"
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("\tq.go:34: %q", room)) {
		t.Errorf("an undecided statement whose name fails must be named with its text, for a reviewed entry: %v", err)
	}
	reviewed := func(pos, text string) []undecidedText {
		return []undecidedText{{pos: pos, text: text, why: "a log message"}}
	}
	err = unnamedRelations(stmts, literals, unknown, everywhere, prose(reachesUnknown), reviewed("q.go:34", room))
	if named(err, "q.go:34: the") || named(err, "q.go:34") || !named(err, "q.go:13: aa") {
		t.Errorf("a reviewed entry of an undecided statement's position and text must pass its names, and the census must still fail on the others: %v", err)
	}
	for _, entry := range []undecidedText{{pos: "q.go:34", text: "dispatch: the room closes"}, {pos: "q.go:99", text: room}} {
		err = unnamedRelations(stmts, literals, unknown, everywhere, prose(reachesUnknown), []undecidedText{entry})
		if !named(err, "q.go:34: the") || !named(err, entry.pos) || !strings.Contains(err.Error(), "rewrite or remove each") {
			t.Errorf("an entry whose text changed or whose position is gone must fail naming it, and pass no name: %v", err)
		} else {
			t.Logf("must-fail control a stale reviewed entry: %v", err)
		}
	}
	err = unnamedRelations(stmts, literals, unknown, everywhere, reachAll, reviewed("q.go:34", room))
	if !named(err, "q.go:34: the") || !named(err, "q.go:34") || !strings.Contains(err.Error(), "so no entry passes it") {
		t.Errorf("an entry of a text dbReach shows reaches a database call must fail naming it, and pass no name: %v", err)
	} else {
		t.Logf("must-fail control a reviewed entry of a strict text: %v", err)
	}
	if got := reviewedAt([]reviewedText{{at: []reviewedPlace{{"b1", "q.go:34"}, {"b2", "q.go:99"}}, text: room}}, "b1"); len(got) != 1 || got[0].pos != "q.go:34" || got[0].text != room {
		t.Errorf("only the entries read at the run's tested main may apply, and another's must neither pass nor fail as gone: %v", got)
	}
	err = unnamedRelations(stmts, literals, unknown, split(map[string]uint64{"q.go:53": 0b11, "q.go:56": 0b10}), reachAll, nil)
	for _, fails := range []string{"q.go:1: own_rows", "q.go:3: tv…", "q.go:7: leg_…_fit", "q.go:10: idle", "q.go:18: jj", "q.go:19: kk"} {
		if !named(err, fails) {
			t.Errorf("%s must fail where a walk reaching it reaches no definition, nor its carriers only such walks: %v", fails, err)
		}
	}
	t.Logf("must-fail control reasons a walk reaching the statement does not reach: %v", err)
	err = unnamedRelations(stmts, literals, unknown, split(nil), reachAll, nil)
	for _, passes := range []string{"q.go:10: idle", "q.go:18: jj"} {
		if named(err, passes) {
			t.Errorf("%s must pass where only walks that reach a definition reach each literal that writes it in the statement: %v", passes, err)
		}
	}
	for _, fails := range []string{"q.go:1: own_rows", "q.go:19: kk"} {
		if !named(err, fails) {
			t.Errorf("%s must fail where a walk reaching it reaches no definition and a writing of it lies in no literal: %v", fails, err)
		}
	}
	err = unnamedRelations(stmts, literals, unknown, split(map[string]uint64{"q.go:1": 0, "q.go:28": 0, "q.go:29": 0, "q.go:32": 0}), reachAll, nil)
	for _, passes := range []string{"q.go:28: ee", "q.go:29: ff_…", "q.go:32: hh_…"} {
		if named(err, passes) {
			t.Errorf("%s must pass by the statement's own definition where no walk is known to reach it: %v", passes, err)
		}
	}
	if !named(err, "q.go:1: own_rows") {
		t.Errorf("a name another statement defines must fail where no walk is known to reach the statement: %v", err)
	}
	if err := unnamedRelations(stmts, literals[:2], unknown, split(nil), reachAll, nil); named(err, "q.go:10: idle") {
		t.Errorf("a name every literal of which sits in an expression that defines it must pass: %v", err)
	}
}

// TestALiteralIsSentByTheCodeThatReadsIt holds moduleLiterals to the code that sends each literal:
// a literal in a function is sent where it is written, and one in a global's initializer by each
// function that reads that global, through each global whose initializer reads it. As the
// must-fail controls, the global's own initializer and a function that reads no such global send
// none.
func TestALiteralIsSentByTheCodeThatReadsIt(t *testing.T) {
	const src = `package p

const inner = "with idle as (select 1) "

var outer = inner + "select 1 from idle"

func reads() string { return outer }

func readsInner() string { return inner + "select 2" }

func other() string { return "select 3 from files" }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	if _, err := (&types.Config{}).Check(modulePath+"/p", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	pkgs := []*packages.Package{{Syntax: []*ast.File{file}, TypesInfo: info}}
	place := func(p token.Pos) string {
		pos := fset.Position(p)
		return "p.go:" + strconv.Itoa(pos.Line) + ":" + strconv.Itoa(pos.Column)
	}
	got := map[string][]string{}
	for _, l := range moduleLiterals(pkgs, renderGlobals(pkgs), place) {
		for _, u := range l.users {
			got[l.text] = append(got[l.text], u[:strings.LastIndex(u, ":")])
		}
	}
	for text, want := range map[string][]string{
		"with idle as (select 1) ": {"p.go:7", "p.go:9"},
		"select 1 from idle":       {"p.go:7"},
		"select 2":                 {"p.go:9"},
		"select 3 from files":      {"p.go:11"},
	} {
		if users := slices.Compact(slices.Sorted(slices.Values(got[text]))); !slices.Equal(users, want) {
			t.Errorf("%q must be sent by the code at %q: %q", text, want, users)
		}
	}
}

// TestAGlobalsInitializerRunsWhatItsGlobalsRun holds initCallees to the functions a global's
// initializer runs, through each global it reads: a function that reads outer, whose initializer
// calls wrap on inner, reaches wrap and build, inner's initializer's call. As the must-fail
// control, a function no global it reads runs is no successor.
func TestAGlobalsInitializerRunsWhatItsGlobalsRun(t *testing.T) {
	const src = `package p

var inner = build()

var outer = wrap(inner)

func build() string { return "advances as (select 1)" }

func wrap(s string) string { return "with " + s + " select 1 from advances" }

func unused() string { return "select 1" }

type server struct{}

func (s *server) reads() string { return outer }
`
	prog, p := ssaRoutes(t, src)
	reads := prog.FuncValue(p.Types.Scope().Lookup("server").Type().(*types.Named).Method(0))
	var got []string
	for _, f := range initCallees(prog, reads, moduleGlobals([]*packages.Package{p})) {
		got = append(got, f.Name())
	}
	slices.Sort(got)
	if want := []string{"build", "wrap"}; !slices.Equal(got, want) {
		t.Errorf("a function that reads outer must reach %q, inner's initializer's call among them: %q", want, got)
	}
}

// migrationsDir is a directory of migration files, by name.
func migrationsDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, sql := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(sql), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// functionsSrc writes statements that call the functions, and write the tables with the triggers,
// TestACallOfAMigratedFunctionReadsWhatItsBodyReads's migrations leave.
const functionsSrc = `package p

import "github.com/jackc/pgx/v5"

func sqlBody() string { return "select i.key from issues i where visible($1, i.project_key)" }

func nestedCall() string { return "select nested($1)" }

func atomicBody() string { return "select counted($1) from projects p" }

func throughView() string { return "select v.key from visible_issues v" }

func fragment() string { return "or visible($1, p.key)" }

func unparsed() string { return "select visible($1, p.key) from projects p where ((" }

func temporary() string { return "select scratch()" }

func inserts() string { return "insert into audit (id) values ($1)" }

func deletes() string { return "delete from audit where id = $1" }

func merges() string { return "merge into ledger l using projects p on l.id = 1 when not matched then insert (id) values (1)" }

func dynamicCall() string { return "select dynamic($1)" }

func ghostCall() string { return "select ghostly() from projects" }

func updates() string { return "update audit set id = $2 where id = $1" }

func notes() string { return "insert into notes (id) values ($1)" }

type tx interface {
	CopyFrom(table pgx.Identifier, rows [][]any) (int64, error)
}

func copies(t tx) { t.CopyFrom(pgx.Identifier{"audit"}, nil) }

func copiesNamed(t tx, name string) { t.CopyFrom(pgx.Identifier{name}, nil) }

func copiesLater(t tx) func(pgx.Identifier, [][]any) (int64, error) { return t.CopyFrom }

type pool struct{ t tx }

func (p *pool) CopyFrom(table pgx.Identifier, rows [][]any) (int64, error) { return p.t.CopyFrom(table, rows) }
`

// TestACallOfAMigratedFunctionReadsWhatItsBodyReads holds schemaOf and the classifier to the
// functions and triggers the migrations leave: a call of a function, in a text that parses or as a
// word a parenthesis follows in one that does not, holds whole each table its body reads, a
// LANGUAGE sql body, a BEGIN ATOMIC body and a plpgsql body's statements, expressions and
// assignments alike, through each function it calls; a view that calls one holds what the function
// reads; a temporary table its body creates is its own; a text that only calls such a function is
// a statement (looksSQL); and a write fires each trigger on its table whose events hold it, an
// INSERT's, a DELETE's, a MERGE's and a COPY FROM's (copyFrom) among them, holding what the
// trigger's function and WHEN condition read, a transition table its REFERENCING clause names as
// the trigger's table and a locking clause's names as the FROM list's, but no trigger of another
// event, and a CopyFrom that passes its own table on sends nothing of its own. As the must-fail
// controls, a call of a function whose body runs a statement it writes at run time, or reads a
// name no migration creates, and a write whose trigger runs a function no migration creates, are
// named with why for unnamedRelations to fail naming, and a COPY of a table the census cannot read
// and a CopyFrom method value fail naming their positions (unreadStatements).
func TestACallOfAMigratedFunctionReadsWhatItsBodyReads(t *testing.T) {
	dir := migrationsDir(t, map[string]string{
		"0001_init.up.sql": "create table issues (key text primary key, project_key text);\ncreate table projects (key text primary key);\ncreate table access_rows (person text, project_key text);\ncreate table members (person text);\ncreate table audit (id bigint);\ncreate table logs (id bigint);\ncreate table ledger (id bigint);\ncreate table notes (id bigint, issue_key text);\n",
		"0002_functions.up.sql": `create function visible(p text, k text) returns boolean language sql stable as $$ select exists (select 1 from access_rows a where a.person = p and a.project_key = k) $$;
create function nested(p text) returns boolean language plpgsql as $$
declare n bigint;
begin
  select count(*) into n from projects;
  n := (select count(*) from members);
  return visible(p, 'x');
end $$;
create function counted(k text) returns bigint language sql begin atomic select count(*) from issues where project_key = k; end;
create function dynamic(t text) returns void language plpgsql as $$ begin execute format('delete from %I', t); end $$;
create function ghostly() returns bigint language sql as $$ select count(*) from ghost $$;
create function scratch() returns bigint language plpgsql as $$ begin create temp table scratch_rows (id int) on commit drop; insert into scratch_rows select 1; return (select count(*) from scratch_rows); end $$;
create function log_audit() returns trigger language plpgsql as $$ begin insert into logs (id) values (new.id); return new; end $$;
create function forget() returns trigger language plpgsql as $$ begin delete from members; return old; end $$;
create trigger audit_log after insert on audit for each row execute function log_audit();
create trigger audit_forget after delete on audit for each row execute function forget();
create trigger audit_missing after update on audit for each row execute function missing();
create trigger ledger_log after insert on ledger for each row when (visible('a', 'b')) execute function log_audit();
create function note_issues() returns trigger language plpgsql as $$ declare k text; begin select i.key into k from fresh f join issues i on i.key = f.issue_key for no key update of i; return null; end $$;
create trigger notes_fresh after insert on notes referencing new table as fresh for each statement execute function note_issues();
create view visible_issues as select i.key from issues i where visible('a', i.project_key);
`,
	})
	sch, err := schemaOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	reads := func(name string) (sites, unknown []string) {
		for _, s := range functionStatementsCalling(t, functionsSrc, name, sch.called) {
			got, names := classify(s, sch)
			for _, st := range got {
				sites = append(sites, st.Table+" "+st.Rule+" "+strings.Join(st.Keys, "+"))
			}
			unknown = append(unknown, names...)
		}
		slices.Sort(sites)
		return sites, unknown
	}
	for name, want := range map[string][]string{
		"sqlBody":     {"access_rows whole ", "issues whole "},
		"nestedCall":  {"access_rows whole ", "members whole ", "projects whole "},
		"atomicBody":  {"issues whole ", "projects whole "},
		"throughView": {"access_rows whole ", "issues whole "},
		"fragment":    {"access_rows whole "},
		"unparsed":    {"access_rows whole-unclassified ", "projects whole-unclassified "},
		"temporary":   nil,
		"inserts":     {"logs whole "},
		"deletes":     {"audit keyed id", "members whole "},
		"merges":      {"access_rows whole ", "ledger whole ", "logs whole ", "projects whole "},
		"copies":      {"logs whole "},
		"notes":       {"issues whole ", "notes whole "},
	} {
		if got, unknown := reads(name); !slices.Equal(got, want) || len(unknown) != 0 {
			t.Errorf("%s must read %q and name nothing unknown: %q %q", name, want, got, unknown)
		}
	}
	if got := functionStatements(t, functionsSrc, "fragment"); len(got) != 0 {
		t.Errorf("a text that calls no function the migrations leave, read with none, must be no statement: %v", got)
	}
	if got := functionStatementsCalling(t, functionsSrc, "CopyFrom", sch.called); len(got) != 0 {
		t.Errorf("a CopyFrom that passes its own table on must send nothing of its own: %v", got)
	}
	for name, why := range map[string]string{
		"dynamicCall": "dynamic(text) runs a statement it writes at run time: EXECUTE format('delete from %I', t)",
		"ghostCall":   "ghostly() reads ghost, which no migration creates as a table or a view",
		"updates":     "the trigger audit_missing on audit runs missing, which no migration creates",
	} {
		if _, unknown := reads(name); !slices.Contains(unknown, why) {
			t.Errorf("%s must name %q for unnamedRelations to fail naming: %q", name, why, unknown)
		} else {
			t.Logf("must-fail control %s: %q", name, why)
		}
	}
	for name, text := range map[string]string{"copiesNamed": "copy ⟨pgx.Identifier{…}⟩ from stdin", "copiesLater": "copy ⟨t.CopyFrom⟩ from stdin"} {
		if err := unreadStatements(functionStatementsCalling(t, functionsSrc, name, sch.called)); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s, a COPY of a table the census cannot read, must fail naming %q: %v", name, text, err)
		} else {
			t.Logf("must-fail control %s: %v", name, err)
		}
	}
}

// TestTheMigrationsAreReadWholeOrFailByName holds schemaOf to what each migration leaves: a DO
// block's statements are read as the migration's own, a table it creates among them, and a
// statement it writes at run time from a format string as that string writes it; a rename of a
// table moves its triggers and is followed in a BEGIN ATOMIC body; a function is called by the
// name a rename gives it, and a dropped one by none. As the must-fail controls, a migration that
// does not parse, a DO block that writes a statement at run time from no format string or that
// names a relation by a format's argument, and a statement that calls a function whose body
// changes the schema, fail naming the file.
func TestTheMigrationsAreReadWholeOrFailByName(t *testing.T) {
	sch, err := schemaOf(migrationsDir(t, map[string]string{
		"0001_init.up.sql": "create table files (repo text);\ncreate table audit (id bigint);\ncreate table logs (id bigint);\n" +
			"do $$ begin create table made_in_do (id int); end $$;\n" +
			"do $$ declare h int := 3; begin execute format('alter table files add constraint short check (length(repo) < %s) not valid', h); end $$;\n",
		"0002_renames.up.sql": "create function log_audit() returns trigger language plpgsql as $$ begin insert into files (repo) values ('x'); return new; end $$;\n" +
			"create trigger audit_log after insert on audit for each row execute function log_audit();\nalter table audit rename to audit_old;\n" +
			"create function counted() returns bigint language sql begin atomic select count(*) from logs; end;\nalter table logs rename to logs_old;\n" +
			"create function old_name() returns bigint language sql as $$ select count(*) from files $$;\nalter function old_name() rename to new_name;\n" +
			"create function dropped() returns bigint language sql as $$ select 1 $$;\ndrop function dropped();\n" +
			"create function replaced() returns bigint language sql as $$ select count(*) from audit_old $$;\ncreate or replace function replaced() returns bigint language sql as $$ select count(*) from files $$;\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if sch.tables["made_in_do"] == nil {
		t.Errorf("a table a DO block creates must be one the migrations leave: %v", slices.Sorted(maps.Keys(sch.tables)))
	}
	if got := sch.fired["audit_old"][onInsert].tables; !slices.Equal(got, []string{"files"}) {
		t.Errorf("a renamed table's trigger must fire on its new name: %q", got)
	}
	if got := sch.calls["counted"].tables; !slices.Equal(got, []string{"logs_old"}) {
		t.Errorf("a BEGIN ATOMIC body must follow a rename of the table it reads: %q", got)
	}
	if _, old := sch.calls["old_name"]; old || !slices.Equal(sch.calls["new_name"].tables, []string{"files"}) {
		t.Errorf("a renamed function must be called by its new name alone: %v", slices.Sorted(maps.Keys(sch.calls)))
	}
	if _, ok := sch.calls["dropped"]; ok {
		t.Errorf("a dropped function must be called by no name")
	}
	if got := sch.calls["replaced"].tables; !slices.Equal(got, []string{"files"}) {
		t.Errorf("a function CREATE OR REPLACE replaced must read what its last body reads: %q", got)
	}
	for what, sql := range map[string]string{
		"a migration that does not parse":                    "create table (;\n",
		"a DO block's statement written from no format":      "do $$ declare q text := 'create table x (id int)'; begin execute q; end $$;\n",
		"a DO block's relation named by a format argument":   "do $$ begin execute format('create table %I (id int)', 'x'); end $$;\n",
		"a call of a function whose body changes the schema": "create function mk() returns void language plpgsql as $$ begin create table mk_t (id int); end $$;\nselect mk();\n",
		"such a call in a DO block's expression":             "create function mk() returns boolean language plpgsql as $$ begin create table mk_t (id int); return true; end $$;\ndo $$ begin if mk() then null; end if; end $$;\n",
	} {
		if _, err := schemaOf(migrationsDir(t, map[string]string{"0001_bad.up.sql": sql})); err == nil || !strings.Contains(err.Error(), "0001_bad.up.sql") {
			t.Errorf("%s must fail naming the file: %v", what, err)
		} else {
			t.Logf("must-fail control %s: %v", what, err)
		}
	}
}

// TestAStandInWithinANameIsReadAsItsCompletion holds classify to a name a run-time part completes
// inside it (meaning_⟨k⟩_x, meaning_⟨k⟩s) or from its start (⟨k⟩issues, as a schema prefix's part
// writes one): it reads each table its start and end can complete to, held whole, and, where it
// completes to none, names the completion start…end unknown, never the census's stand-in for the
// part. As the must-fail control, a part that stands alone where a table is named completes to no
// table and stays the whole stand-in, the table part unreadStatements fails naming.
func TestAStandInWithinANameIsReadAsItsCompletion(t *testing.T) {
	const src = `package p

func underscored(k string) string { return "select m.id from meaning_" + k + "_x m where m.id = $1" }

func lettered(k string) string { return "select m.id from meaning_" + k + "s m where m.id = $1" }

func prefixed(k string) string { return "select m.id from " + k + "issues m where m.id = $1" }

func bare(k string) string { return "select m.id from " + k + " m where m.id = $1" }
`
	for _, c := range []struct {
		fn      string
		tables  map[string]map[string]bool
		sites   []string
		unknown []string
	}{
		{"underscored", map[string]map[string]bool{"meaning_doc_x": {"id": true}}, []string{"meaning_doc_x whole "}, nil},
		{"underscored", map[string]map[string]bool{"issues": {"id": true}}, nil, []string{"meaning_…_x"}},
		{"lettered", map[string]map[string]bool{"meaning_vectors": {"id": true}}, []string{"meaning_vectors whole "}, nil},
		{"lettered", map[string]map[string]bool{"issues": {"id": true}}, nil, []string{"meaning_…s"}},
		{"prefixed", map[string]map[string]bool{"issues": {"id": true}, "old_issues": {"id": true}}, []string{"issues whole ", "old_issues whole "}, nil},
		{"prefixed", map[string]map[string]bool{"projects": {"id": true}}, nil, []string{"…issues"}},
		{"bare", map[string]map[string]bool{"issues": {"id": true}}, nil, []string{"census_unread_901"}},
	} {
		var sites, unknown []string
		for _, s := range functionStatements(t, src, c.fn) {
			got, names := classify(s, migrated{tables: c.tables})
			for _, st := range got {
				sites = append(sites, st.Table+" "+st.Rule+" "+strings.Join(st.Keys, "+"))
			}
			unknown = append(unknown, names...)
		}
		if !slices.Equal(sites, c.sites) || !slices.Equal(unknown, c.unknown) {
			t.Errorf("%s over %v must read %q and name %q unknown: %q %q", c.fn, slices.Sorted(maps.Keys(c.tables)), c.sites, c.unknown, sites, unknown)
		}
	}
}

// TestAnUnparsedTextNamesOnlyRelationsTheCensusKnows holds unparsedRelations to each name a text
// that does not parse reads where FROM or JOIN names a relation: a table, of public or unqualified,
// a view, a common table expression the text defines, a function's call, a name a part completes,
// a system catalog, and the FROM of IS DISTINCT FROM and of EXTRACT's arguments pass. Any other
// name, unqualified or of another schema, is named, marked unfollowed where SQL cannot go on as
// the text does after the relation and any alias, a word of prose among them; as the must-fail
// controls, a name followed as SQL follows a relation (the text's end, a comma, a parenthesis,
// WHERE, an alias and a join, a star) is named unmarked, as classify names it.
func TestAnUnparsedTextNamesOnlyRelationsTheCensusKnows(t *testing.T) {
	sch := migrated{tables: map[string]map[string]bool{"files": {"repo": true}, "pushes": {"repo": true}}, views: map[string]any{"recent": map[string]any{}}}
	for text, want := range map[string][]string{
		"select x.id from nowhere x where ((":                                     {"nowhere"},
		"select f.repo from files f join other.thing o on true where ((":          {"other.thing"},
		"select f.repo from public.files f join pushes p on true where ((":        nil,
		"select r.repo from recent r where ((":                                    nil,
		"with w as (select 1) select * from w where ((":                           nil,
		"select extract(epoch from at) from files where ((":                       nil,
		"select 1 from files where a is distinct from b ((":                       nil,
		"select * from unnest($1) u where ((":                                     nil,
		"select * from meaning_⟨k⟩ m where ((":                                    nil,
		"select c.relname from pg_catalog.pg_class c join pg_inherits h where ((": nil,
		"select 1 from nowhere":                                                   {"nowhere"},
		"select 1 from nowhere as n, files f where ((":                            {"nowhere"},
		"select 1 from nowhere * where ((":                                        {"nowhere"},
		"select 1 from nowhere n natural join files where ((":                     {"nowhere"},
		"Move under a parent from above and update the issue":                     {"above" + unfollowed},
		"settled from the store will never hold, and select the rest":             {"the" + unfollowed},
		"select 1 from other.place it holds; update":                              {"other.place" + unfollowed},
		"from that version. answers 200 the report":                               {"that" + unfollowed},
	} {
		code, _ := sqlCode(placeholder.ReplaceAllString(text, "\x00"))
		if got := unparsedRelations(text, strings.ToLower(code), sch); !slices.Equal(got, want) {
			t.Errorf("%q must name %q: %q", text, want, got)
		}
	}
	_, unknown := classify(statement{pos: "p.go:1", text: "select x.id from nowhere x where ((", variants: "select x.id from nowhere x where (("}, sch)
	if !slices.Contains(unknown, "nowhere") {
		t.Errorf("classify must name an unparsed text's unknown relation: %q", unknown)
	} else {
		t.Logf("must-fail control an unparsed text's unknown relation: %q", unknown)
	}
}

// reachSrc writes texts that reach a database call, reach none, and that dbReach can tell neither
// of, for TestATextThatReachesADatabaseCallIsSQL.
const reachSrc = `package p

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"example.com/loose"
	"example.com/vend"
	"github.com/jackc/pgx/v5"
)

type route struct{ Description string }

func declared() route { return route{Description: "Move under a parent from above and update the issue"} }

func shown(r route) string { return fmt.Sprintf("%s", r.Description) }

func queried(c *pgx.Conn) { c.Query("select 1 from nowhere and so on") }

func run(c *pgx.Conn, sql string) { c.Exec(sql) }

func passed(c *pgx.Conn) { run(c, "select 1 from elsewhere and so on") }

type kept struct{ sql string }

func held() kept { return kept{sql: "select 1 from stored and so on"} }

func sent(c *pgx.Conn, k kept) { c.Query(k.sql) }

func valued() func() string { return func() string { return "select 1 from hidden and so on" } }

func wrapped(c *pgx.Conn) { err := errors.New("select 1 from wrapped and so on"); c.Query(err.Error()) }

func built(c *pgx.Conn) { var b strings.Builder; b.WriteString("select 1 from built and so on"); c.Query(b.String()) }

func noted() { vend.Note("select 1 from noted and so on") }

type queryer interface{ Query(sql string, args ...any) error }

func asked(q queryer) { q.Query("select 1 from asked and so on") }

type dbWriter struct{ c *pgx.Conn }

func (w dbWriter) Write(p []byte) (int, error) { w.c.Exec(string(p)); return 0, nil }

func written(w io.Writer, p []byte) { copy(p, "select 1 from written and so on"); w.Write(p) }

type service struct{ logger *slog.Logger }

func (s *service) log() *slog.Logger { return s.logger }

func logged(s *service) { s.log().Info("settled from the store will never hold, and select the rest") }

func loggedSQL(s *service) { s.log().Info("select 1 from nowhere_logged where id = ((") }

func queriedProse(c *pgx.Conn) { c.Query("Move under a parent from above and update the issue") }

func loosed() { loose.Note("select 1 from loosed and so on") }

func streamed(w io.StringWriter) { w.WriteString("select 1 from streamed and so on") }

func parameter(c *pgx.Conn, note string) { c.Exec("select 1", note) }

func parameterized(c *pgx.Conn) { parameter(c, "Move under a parent from above and update the issue") }

type rewriter string

func (r rewriter) RewriteQuery() string { return string(r) }

func rewritten(c *pgx.Conn) { c.Exec("select 1", rewriter("select 1 from rewritten and so on")) }

func askedNote(q queryer) { q.Query("select 1", "Move under a parent from above and update the issue") }
`

// TestATextThatReachesADatabaseCallIsSQL holds dbReach and unnamedRelations to the three classes
// of a text. A text handed to a database call, itself, as a module function's parameter, through a
// struct field a database call reads, through the result of a call outside the module, through the
// variable a method of such a call with a pointer receiver keeps it in, or to a method of an
// interface the module declares and a database package's type implements, reaches one, as does a
// text in a call's variadic ...any arguments whose type has methods (a QueryRewriter). A struct
// field's description read only into a format the code returns to no one, a text that reaches a
// database call only through its variadic ...any arguments with a type of no methods, a bind
// parameter, and a text handed to a package whose imports, followed by the path of the package
// each loads (a vendored one's differs from its source path), lead to no database package, reach
// none. A text a function value returns, one handed to a method of an interface a module type
// implements, or that a database package's type implements though neither such a package nor the
// module declares it (io's), one a *slog.Logger a module method returns is handed, and one handed
// to a package whose imports the census did not load, are neither, each naming where the census
// found the call, with the variables, fields and parameters it went through, or first stopped.
// pgx's stand-in imports nothing, so only its being a database package makes the call one. As the
// must-fail controls, a text handed to a query fails naming its unknown relation, prose-shaped or
// not; and an undecided text fails naming an unknown relation SQL can follow as the text does,
// while a word of the log line beside it that SQL cannot follow, and the description, pass.
func TestATextThatReachesADatabaseCallIsSQL(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", reachSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	imported := map[string]*types.Package{}
	if _, err := (&types.Config{Importer: outsideImporter{fset, imported}}).Check(modulePath+"/p", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	pgx := &packages.Package{PkgPath: "github.com/jackc/pgx/v5", Types: imported["github.com/jackc/pgx/v5"]}
	vend := &packages.Package{PkgPath: "example.com/vend", Imports: map[string]*packages.Package{"golang.org/x/thing": {PkgPath: "vendor/golang.org/x/thing"}}}
	databases := newDBReach([]*packages.Package{{PkgPath: modulePath + "/p", Syntax: []*ast.File{file}, TypesInfo: info, Fset: fset, Imports: map[string]*packages.Package{pgx.PkgPath: pgx, vend.PkgPath: vend}}}, fset, func(name string) string { return name })
	for name, want := range map[string]reach{
		"declared": reachesNone, "noted": reachesNone, "parameterized": reachesNone, "askedNote": reachesNone,
		"queried": reachesDB, "passed": reachesDB, "held": reachesDB, "wrapped": reachesDB, "built": reachesDB, "asked": reachesDB, "queriedProse": reachesDB, "rewritten": reachesDB,
		"valued.literal": reachesUnknown, "written": reachesUnknown, "logged": reachesUnknown, "loggedSQL": reachesUnknown, "loosed": reachesUnknown, "streamed": reachesUnknown,
	} {
		stmts := functionStatementsCalling(t, reachSrc, name, nil)
		if len(stmts) != 1 {
			t.Fatalf("%s must render one statement: %v", name, stmts)
		}
		if _, _, ok := databases.exprAt(stmts[0].where()); !ok {
			t.Errorf("%s's statement must be found at %s", name, stmts[0].where())
		}
		if got := databases.reaches(stmts[0]); got != want {
			t.Errorf("%s's text must reach %d (none 0, unknown 1, a database call 2), got %d", name, want, got)
		}
	}
	reasons := strings.Join(databases.reasons(), "\n")
	for _, why := range []string{
		"p.go:21: a call of (*github.com/jackc/pgx/v5.Conn).Query, whose package is a database package",
		"p.go:23: a call of (*github.com/jackc/pgx/v5.Conn).Exec, whose package is a database package (through sql at p.go:23)",
		"p.go:33: the results of a function literal used as a value",
		"p.go:43: a call of interface method (" + modulePath + "/p.queryer).Query, which a database package declares or the module declares over a database package's types",
		"p.go:49: a call of interface method (io.Writer).Write, which module types implement",
		"p.go:55: a write to *ast.CallExpr",
		"p.go:61: a call of example.com/loose.Note, whose package's imports the census did not load",
		"p.go:63: a call of interface method (io.StringWriter).WriteString, which a database package's type implements, though neither a database package nor the module declares it",
	} {
		if !strings.Contains(reasons, why) {
			t.Errorf("the census must name where it found a text's database call or first stopped following it, %q among them: %s", why, reasons)
		}
	}
	var stmts []statement
	unknown := map[statement][]string{}
	for _, name := range []string{"declared", "queried", "logged", "loggedSQL", "queriedProse"} {
		for _, s := range functionStatementsCalling(t, reachSrc, name, nil) {
			stmts = append(stmts, s)
			_, unknown[s] = classify(s, migrated{})
		}
	}
	err = unnamedRelations(stmts, nil, unknown, func(string) []uint64 { return []uint64{1} }, databases.reaches, nil)
	if !failsNaming(err, "p.go:21: nowhere") || !failsNaming(err, "p.go:57: nowhere_logged") || !failsNaming(err, "p.go:59: above") || failsNaming(err, "p.go:17: above") || failsNaming(err, "p.go:55: the") {
		t.Errorf("a text handed to a query must fail naming each unknown relation, an undecided one each SQL can follow, and a description no database call reads and a log line's word SQL cannot follow must pass: %v", err)
	} else {
		t.Logf("must-fail controls a query's prose and an undecided text's SQL: %v", err)
	}
}

// TestAReachIsTheSameWhateverOrderTheFilesLoadIn holds dbReach to an order of a text's uses that
// the order the files were parsed in, which go/packages leaves to its goroutines, does not change:
// a global's text one file queries and another executes reaches its first database call at the
// same place, and names the same reasons, whichever file the file set holds first. As the
// must-fail control, the two orders are each run, so a census that follows uses in the file set's
// order names a.go's call for one and b.go's for the other.
func TestAReachIsTheSameWhateverOrderTheFilesLoadIn(t *testing.T) {
	files := map[string]string{
		"a.go": "package p\n\nimport \"github.com/jackc/pgx/v5\"\n\nvar sql = \"select 1 from nowhere and so on\"\n\nfunc queried(c *pgx.Conn) { c.Query(sql) }\n",
		"b.go": "package p\n\nimport \"github.com/jackc/pgx/v5\"\n\nfunc executed(c *pgx.Conn) { c.Exec(sql) }\n",
	}
	reasons := func(order ...string) []string {
		fset := token.NewFileSet()
		var parsed []*ast.File
		for _, name := range order {
			f, err := parser.ParseFile(fset, name, files[name], 0)
			if err != nil {
				t.Fatal(err)
			}
			parsed = append(parsed, f)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
		if _, err := (&types.Config{Importer: outsideImporter{fset, map[string]*types.Package{}}}).Check(modulePath+"/p", fset, parsed, info); err != nil {
			t.Fatal(err)
		}
		databases := newDBReach([]*packages.Package{{PkgPath: modulePath + "/p", Syntax: parsed, TypesInfo: info, Fset: fset}}, fset, func(name string) string { return name })
		if got := databases.reaches(statement{pos: "a.go:5", place: "a.go:5:11"}); got != reachesDB {
			t.Fatalf("the global's text must reach a database call, got %d", got)
		}
		return databases.reasons()
	}
	if ab, ba := reasons("a.go", "b.go"), reasons("b.go", "a.go"); !slices.Equal(ab, ba) {
		t.Errorf("the reach must not depend on the order the files were parsed in: %q against %q", ab, ba)
	}
}

// driverSrc hands texts to packages outside the module that import database/sql/driver, for
// TestAReviewedPackageImportsTheDriverPackageForValuesAlone.
const driverSrc = `package p

import (
	"example.com/sqldriven"
	"example.com/sqlvalued"
	"github.com/google/uuid"
)

func validated() { uuid.Validate("select 1 from validated and so on") }

func valued() { sqlvalued.Note("select 1 from valued and so on") }

func driven() { sqldriven.Note("select 1 from driven and so on") }
`

// TestAReviewedPackageImportsTheDriverPackageForValuesAlone holds importsDB to its reviewed
// packages (driverValues): a text handed to github.com/google/uuid, which imports
// database/sql/driver only for its values, reaches no database call. As the must-fail controls, a
// text handed to another package that imports database/sql/driver reaches one, naming that
// package, and one handed to a package that imports two database packages names the first in path
// order, pgx's before database/sql.
func TestAReviewedPackageImportsTheDriverPackageForValuesAlone(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", driverSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	if _, err := (&types.Config{Importer: outsideImporter{fset, map[string]*types.Package{}}}).Check(modulePath+"/p", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	imports := func(path string, deps ...*packages.Package) *packages.Package {
		p := &packages.Package{PkgPath: path, Imports: map[string]*packages.Package{}}
		for _, d := range deps {
			p.Imports[d.PkgPath] = d
		}
		return p
	}
	driver := imports("database/sql/driver")
	pkg := imports(modulePath+"/p",
		imports("github.com/google/uuid", driver),
		imports("example.com/sqlvalued", driver),
		imports("example.com/sqldriven", imports("example.com/apgx", imports("github.com/jackc/pgx/v5")), imports("example.com/bsql", imports("database/sql"))))
	pkg.Syntax, pkg.TypesInfo, pkg.Fset = []*ast.File{file}, info, fset
	databases := newDBReach([]*packages.Package{pkg}, fset, func(name string) string { return name })
	for name, want := range map[string]reach{"validated": reachesNone, "valued": reachesDB, "driven": reachesDB} {
		stmts := functionStatementsCalling(t, driverSrc, name, nil)
		if len(stmts) != 1 {
			t.Fatalf("%s must render one statement: %v", name, stmts)
		}
		if got := databases.reaches(stmts[0]); got != want {
			t.Errorf("%s's text must reach %d (none 0, unknown 1, a database call 2), got %d", name, want, got)
		}
	}
	reasons := strings.Join(databases.reasons(), "\n")
	for _, why := range []string{
		"p.go:11: a call of example.com/sqlvalued.Note, whose package imports the database package database/sql/driver",
		"p.go:13: a call of example.com/sqldriven.Note, whose package imports the database package github.com/jackc/pgx/v5",
	} {
		if !strings.Contains(reasons, why) {
			t.Errorf("the census must name the database package a call's package imports, %q among them: %s", why, reasons)
		}
	}
	if strings.Contains(reasons, "github.com/google/uuid") {
		t.Errorf("a text handed to a reviewed package must reach no database call: %s", reasons)
	}
}

// contextSrc hands a text to a database call in a context and as its SQL, for
// TestATextInADatabaseCallsContextIsNoSQL.
const contextSrc = `package p

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type routeKey struct{}

func described(c *pgx.Conn, ctx context.Context) {
	ctx = context.WithValue(ctx, routeKey{}, "Move under a parent from above and update the issue")
	c.QueryRow(ctx, "select 1")
}

func queriedRow(c *pgx.Conn, ctx context.Context) { c.QueryRow(ctx, "select 1 from nowhere and so on") }
`

// TestATextInADatabaseCallsContextIsNoSQL holds dbReach to the context.Context parameter of a
// database call taking no SQL: a text a context carries into the call reaches no database call.
// As the must-fail control, a text in the same call's SQL parameter reaches one.
func TestATextInADatabaseCallsContextIsNoSQL(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", contextSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	imported := map[string]*types.Package{}
	if _, err := (&types.Config{Importer: outsideImporter{fset, imported}}).Check(modulePath+"/p", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	pgx := &packages.Package{PkgPath: "github.com/jackc/pgx/v5", Types: imported["github.com/jackc/pgx/v5"]}
	databases := newDBReach([]*packages.Package{{PkgPath: modulePath + "/p", Syntax: []*ast.File{file}, TypesInfo: info, Fset: fset, Imports: map[string]*packages.Package{pgx.PkgPath: pgx}}}, fset, func(name string) string { return name })
	for name, want := range map[string]reach{"described": reachesNone, "queriedRow": reachesDB} {
		stmts := functionStatementsCalling(t, contextSrc, name, nil)
		if len(stmts) != 1 {
			t.Fatalf("%s must render one statement: %v", name, stmts)
		}
		if got := databases.reaches(stmts[0]); got != want {
			t.Errorf("%s's text must reach %d (none 0, unknown 1, a database call 2), got %d: %s", name, want, got, strings.Join(databases.reasons(), "\n"))
		}
	}
}

// holdSrc hands texts on through a result of several and through a boolean, for
// TestATextGoesOnlyWhereAValueCanHoldIt.
const holdSrc = `package p

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

func split(s string) (string, []any) { return "select 1", []any{s} }

func splitQueried(c *pgx.Conn) {
	sql, args := split("Move under a parent from above and update the issue")
	c.Exec(sql, args...)
}

func splitSQL(s string) (string, []any) { return s, nil }

func splitSQLQueried(c *pgx.Conn) {
	sql, args := splitSQL("select 1 from nowhere and so on")
	c.Exec(sql, args...)
}

func checked(c *pgx.Conn) {
	found := strings.Contains("Move under a parent from above and update the issue", "x")
	c.Query(fmt.Sprintf("%v", found))
}
`

// TestATextGoesOnlyWhereAValueCanHoldIt holds dbReach to the values that can hold a text: a text
// a function returns as one of several results reaches only that result's variable at a call that
// assigns each its own, so one returned beside the SQL among a call's bind values reaches no
// database call, and a boolean an outside call returns holds no text. As the must-fail control,
// a text returned as the SQL result reaches the call.
func TestATextGoesOnlyWhereAValueCanHoldIt(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", holdSrc, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	imported := map[string]*types.Package{}
	if _, err := (&types.Config{Importer: outsideImporter{fset, imported}}).Check(modulePath+"/p", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	pgx := &packages.Package{PkgPath: "github.com/jackc/pgx/v5", Types: imported["github.com/jackc/pgx/v5"]}
	databases := newDBReach([]*packages.Package{{PkgPath: modulePath + "/p", Syntax: []*ast.File{file}, TypesInfo: info, Fset: fset, Imports: map[string]*packages.Package{pgx.PkgPath: pgx}}}, fset, func(name string) string { return name })
	for name, want := range map[string]reach{"splitQueried": reachesNone, "splitSQLQueried": reachesDB, "checked": reachesNone} {
		stmts := functionStatementsCalling(t, holdSrc, name, nil)
		if len(stmts) != 1 {
			t.Fatalf("%s must render one statement: %v", name, stmts)
		}
		if got := databases.reaches(stmts[0]); got != want {
			t.Errorf("%s's text must reach %d (none 0, unknown 1, a database call 2), got %d: %s", name, want, got, strings.Join(databases.reasons(), "\n"))
		}
	}
}

// failsNaming reports whether err names the line want, a position and a name, whole.
func failsNaming(err error, want string) bool {
	return err != nil && regexp.MustCompile(`(?m)\t`+regexp.QuoteMeta(want)+`$`).MatchString(err.Error())
}

// TestABaselineStandsForTheFilesItCovers holds schemaOf to the files a pgmigrate baseline
// covers: the baseline, which sorts after a file it does not cover, leaves the columns that file
// adds. As the must-fail control, a baseline that covers a file the directory does not hold fails
// naming the file.
func TestABaselineStandsForTheFilesItCovers(t *testing.T) {
	write := func(dir string, files map[string]string) {
		for name, sql := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(sql), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	baseline := "-- pgmigrate:baseline\n-- pgmigrate:from " + strings.Repeat("a", 40) + "\n-- pgmigrate:release " + strings.Repeat("b", 40) +
		"\n-- pgmigrate:covers 0001_init.up.sql sha256:" + strings.Repeat("c", 64) + " applied sha256:" + strings.Repeat("c", 64) +
		"\ncreate table public.people (login text primary key);\n"
	dir := t.TempDir()
	write(dir, map[string]string{
		"0001_init.up.sql":            "create table people (login text primary key);\n",
		"0002_people_name.up.sql":     "alter table people add column name text;\n",
		"0003_baseline.up.sql":        baseline,
		"0004_people_signin.up.sql":   "alter table people add column signin_epoch bigint;\n",
		"0004_people_signin.down.sql": "alter table people drop column signin_epoch;\n",
	})
	sch, err := schemaOf(dir)
	columns := sch.tables
	if want := map[string]bool{"login": true, "name": true, "signin_epoch": true}; err != nil || !maps.Equal(columns["people"], want) {
		t.Errorf("the columns must be those the files a baseline covers and the others leave: %v %v, want %v", columns["people"], err, want)
	}
	missing := t.TempDir()
	write(missing, map[string]string{"0002_people_name.up.sql": "create table people (login text primary key, name text);\n", "0003_baseline.up.sql": baseline})
	if _, err := schemaOf(missing); err == nil || !strings.Contains(err.Error(), "0001_init.up.sql") {
		t.Errorf("a baseline that covers a file the migrations do not hold must fail naming it: %v", err)
	} else {
		t.Logf("must-fail control a covered file missing: %v", err)
	}
}

// ssaRoutes is src type-checked and built to SSA as the file route_p.go of one package of the
// module, so the walk enters its functions (routegraph.Walkable) and the census reads its route
// declarations.
func ssaRoutes(t *testing.T, src string) (*ssa.Program, *packages.Package) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "route_p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Scopes: map[ast.Node]*types.Scope{},
		Instances: map[*ast.Ident]types.Instance{}, FileVersions: map[*ast.File]string{},
	}
	pkg, err := (&types.Config{}).Check(modulePath+"/p", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatal(err)
	}
	prog := ssa.NewProgram(fset, ssa.InstantiateGenerics)
	prog.CreatePackage(pkg, []*ast.File{file}, info, true).Build()
	return prog, &packages.Package{PkgPath: pkg.Path(), Types: pkg, TypesInfo: info, Syntax: []*ast.File{file}, CompiledGoFiles: []string{"route_p.go"}, Fset: fset}
}

// ssaPackage is src built as ssaRoutes builds it, with the server's method of each name.
func ssaPackage(t *testing.T, src string) (prog *ssa.Program, methods map[string]*ssa.Function, server *types.Struct) {
	t.Helper()
	prog, p := ssaRoutes(t, src)
	named := p.Types.Scope().Lookup("server").Type()
	methods = map[string]*ssa.Function{}
	set := types.NewMethodSet(types.NewPointer(named))
	for i := range set.Len() {
		fn := set.At(i).Obj().(*types.Func)
		methods[fn.Name()] = prog.FuncValue(fn)
	}
	return prog, methods, named.Underlying().(*types.Struct)
}

// handlersSrc is a server whose methods reach its handler called in each way a route can run
// another route's handler, read or store its mux field, and step a loop of states each of which
// loads the next from a field.
const handlersSrc = `package p

type mux struct{ n int }

func (m *mux) serve() { m.n++ }

type server struct {
	reads   *mux
	hook    func()
	later   func()
	via     func()
	wrapped func()
	made    func()
	pointed func()
	asserts func()
}

func (s *server) setLater(f func()) { s.later = f }

func (s *server) wire() { s.setLater(s.called) }

func (s *server) fires() { s.later() }

func store(s *server, f func()) { s.via = f }

var kept = store

func (s *server) wireVia() { kept(s, s.called) }

func (s *server) firesVia() { s.via() }

func (s *server) setWrapped(f func()) { s.wrapped = func() { f() } }

func (s *server) wireWrapped() { s.setWrapped(s.called) }

func (s *server) firesWrapped() { s.wrapped() }

func wrap(f func()) func() { return func() { f() } }

func (s *server) wireMade() { s.made = wrap(s.called) }

func (s *server) firesMade() { s.made() }

func (s *server) wirePointed() {
	p := &s.pointed
	set := func() { *p = s.called }
	set()
}

func (s *server) firesPointed() { s.pointed() }

func (s *server) setAsserts(x any) { s.asserts = func() { x.(func())() } }

func (s *server) wireAsserts() { s.setAsserts(s.called) }

func (s *server) firesAsserts() { s.asserts() }

func (s *server) assertsHere(x any) {
	run := func() { x.(func())() }
	run()
}

func (s *server) wireAssertsHere() { s.assertsHere(s.called) }

type runner func()

func (r runner) run() { r() }

type running interface{ run() }

func (s *server) boxRunner() running { return runner(s.called) }

func (s *server) runsRunner(x running) { x.run() }

type work struct{}

func (w *work) Go(f func()) { go func() { f() }() }

func (s *server) elsewhere() {}

func (s *server) goes(w *work) { w.Go(s.called) }

func (s *server) goesElsewhere(w *work) { w.Go(s.elsewhere) }

type state func() state

type machine struct{ start, next, last state }

var states *machine

func init() { states = &machine{start: first, next: second, last: third} }

func first() state  { return states.next }
func second() state { return states.last }
func third() state  { return nil }

func (s *server) steps() {
	for f := states.start; f != nil; f = f() {
	}
}

func (s *server) setHook() { s.hook = s.called }

func apply(f func()) { f() }

func (s *server) passes() { f := s.hook; apply(f) }

func (s *server) binds() {
	f := s.hook
	go func() { f() }()
}

type caller interface{ called() }

func (s *server) called() { s.reads = nil }

func (s *server) calls() { s.called() }

func (s *server) names() func() { return s.called }

func (s *server) runs() { h := s.called; h() }

func (s *server) thunk() { f := (*server).called; f(s) }

func (s *server) invokes() { var c caller = s; c.called() }

func (s *server) anon() { var c interface{ called() } = s; c.called() }

type other struct{}

func (other) called() {}

func (s *server) both(o bool) {
	var c caller = s
	if o {
		c = other{}
	}
	c.called()
}

type box[T any] struct{}

func (box[T]) called() {}

func (s *server) boxes() { var c caller = box[int]{}; c.called() }

func run[T any](s *server) { s.called() }

func (s *server) generic() { run[int](s) }

func each(yield func(int) bool) { yield(1) }

func (s *server) ranges() {
	for i := range each {
		_ = i
		s.called()
	}
}

func (s *server) serves() { s.reads.serve() }

func (s *server) tests() bool { return s.reads == nil }

func (s *server) stores() { s.reads = &mux{} }

func (m *mux) ServeHTTP() { m.n++ }

func (s *server) servesHTTP() { s.reads.ServeHTTP() }

func keepMux(m *mux) {}

func (s *server) handsOn() { keepMux(s.reads) }
`

// TestARouteEntersEveryHandlerItReachesAndReadsTheMuxItServes holds the walk (walkRoute,
// flows.successors) to another route's handler the route reaches: it enters it whether the route
// calls it, runs it through a method value, a method expression or an interface, the interface a
// module type, a type literal or a generic type's instance implements, calls it from a generic
// instance or a range-over-func body, hands a value a field holds to a function or a closure that
// calls it, calls a field a parameter was stored in by code the route does not reach, by a call
// of the function or a call through a value of its signature, itself or in a closure that calls
// it, which the store or a call that returns it makes, calls a field a closure stores it into
// through a pointer it captured, runs a closure, stored or its own, that asserts an interface it
// captured to a function, invokes a method of a function type whose receiver is it, or only names
// it, so its reads are held on the route; an invoke enters each implementation, and a loop of
// states each of which loads the next from a field enters each state (resolve's fixpoint). It
// holds the mux field a route reads to readsField and servedMuxes: reading it, a test of it
// included, serves the mux's routes, and storing into it does not. As the must-fail controls, a
// route that does not read the field serves none, and a route that hands a function a parameter
// gives a closure enters none another route hands it.
func TestARouteEntersEveryHandlerItReachesAndReadsTheMuxItServes(t *testing.T) {
	prog, methods, server := ssaPackage(t, handlersSrc)
	values := newFlows(prog, false, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
	walk := func(name string) []*ssa.Function {
		return walkRoute([]*ssa.Function{methods[name]}, values.successors)
	}
	method := func(fns []*ssa.Function, recv string) bool {
		return slices.ContainsFunc(fns, func(fn *ssa.Function) bool {
			return fn.Name() == "called" && fn.Signature.Recv() != nil && strings.HasSuffix(fn.Signature.Recv().Type().String(), recv)
		})
	}
	for _, name := range []string{"calls", "names", "runs", "thunk", "invokes", "anon", "generic", "ranges", "passes", "binds", "fires", "firesVia", "firesWrapped", "firesMade", "firesPointed", "firesAsserts", "assertsHere", "runsRunner", "goes"} {
		if !slices.Contains(walk(name), methods["called"]) {
			t.Errorf("a route that reaches another route's handler (%s) must enter it: %v", name, walk(name))
		}
	}
	if got := walk("both"); !slices.Contains(got, methods["called"]) || !method(got, "p.other") {
		t.Errorf("an invoke must enter each type's method that implements it: %v", got)
	}
	if got := walk("boxes"); !method(got, "p.box[int]") {
		t.Errorf("an invoke must enter the method of a generic type's instance: %v", got)
	}
	if got := walk("goesElsewhere"); slices.Contains(got, methods["called"]) {
		t.Errorf("a function a parameter hands a closure must run only where it is passed: %v", got)
	}
	stepped := walk("steps")
	for _, name := range []string{"first", "second", "third"} {
		if !slices.ContainsFunc(stepped, func(fn *ssa.Function) bool { return fn.Name() == name }) {
			t.Errorf("a loop of states must enter each state, %s among them: %v", name, stepped)
		}
	}
	if err := values.err(); err != nil {
		t.Errorf("every call must resolve: %v", err)
	}
	muxes := map[*types.Var][]string{server.Field(0): {"GET /api/v1/a", "GET /api/v1/b"}}
	for name, want := range map[string][]string{"serves": {"reads"}, "tests": {"reads"}, "stores": nil, "calls": nil} {
		var got []string
		for _, field := range servedMuxes(walk(name), muxes) {
			got = append(got, field.Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s must serve the muxes of %q: %q", name, want, got)
		}
	}
}

// TestEachPathOfARouteHoldsItsReadsAndMembers holds routeReads to each path a route is mounted at:
// both paths of a route both versions serve hold the sites of its walk and the routes of the mux
// it reads, a path whose declaration names a function beside its handler (extra) holds that
// function's reads too, and the routes with the same roots share one walk. A mux field no route
// reads, that a function no route reaches reads only to serve a request with it (ServeHTTP),
// serves no route and is named with that function. As the must-fail controls, extra naming a
// route no route is, a mux field no function of the program reads, and a mux field no route reads
// that such a function uses otherwise, calling another method of it, testing it or handing it to
// another function, fail naming it.
func TestEachPathOfARouteHoldsItsReadsAndMembers(t *testing.T) {
	prog, methods, server := ssaPackage(t, handlersSrc)
	reach := func(roots []*ssa.Function) []*ssa.Function {
		return walkRoute(roots, func(fn *ssa.Function) []*ssa.Function { return routegraph.Successors(prog, fn, nil) })
	}
	order := []string{"called", "serves", "stores"}
	sitesOf := func(fns []*ssa.Function) []int {
		var out []int
		for _, fn := range fns {
			if i := slices.Index(order, fn.Name()); i >= 0 {
				out = append(out, i)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	routes := []routegraph.Route{
		{Method: "GET", Pattern: "/x", Roots: []*ssa.Function{methods["serves"]}},
		{Method: "POST", Pattern: "/api/v2/y", Roots: []*ssa.Function{methods["stores"]}},
	}
	muxes := map[*types.Var][]string{server.Field(0): {"GET /api/v1/a"}}
	extra := map[string][]*ssa.Function{"POST /api/v2/y": {methods["calls"]}}
	program := slices.Collect(maps.Values(methods))
	sites, members, outside, walks, err := routeReads(routes, extra, muxes, program, reach, sitesOf)
	if err != nil || outside != nil {
		t.Fatal(outside, err)
	}
	for _, name := range []string{"GET /api/v1/x", "GET /api/v2/x"} {
		if !slices.Equal(sites[name], []int{1}) || !slices.Equal(members[name], []string{"GET /api/v1/a"}) {
			t.Errorf("each path of a route must hold its walk's sites and its mux's routes: %s %v %q", name, sites[name], members[name])
		}
	}
	if got := sites["POST /api/v2/y"]; !slices.Equal(got, []int{0, 2}) || members["POST /api/v2/y"] != nil {
		t.Errorf("a path must hold the reads of a function its declaration names beside its handler: %v %q", got, members["POST /api/v2/y"])
	}
	if len(walks) != 2 || !slices.Contains(walks[0], methods["serves"]) || !slices.Contains(walks[1], methods["called"]) {
		t.Errorf("the routes must make one walk for each set of roots, each the functions it reaches: %v", walks)
	}
	serving := []*ssa.Function{methods["servesHTTP"], methods["stores"], methods["calls"], methods["called"]}
	if _, members, outside, _, err := routeReads(routes[1:], nil, muxes, serving, reach, sitesOf); err != nil || members["POST /api/v2/y"] != nil || len(outside) != 1 || !strings.Contains(outside[0], "reads (read by ") || !strings.Contains(outside[0], ".servesHTTP") {
		t.Errorf("a mux only a function no route reaches reads, to serve a request with it, must serve no route and name that function: %q %q %v", members, outside, err)
	}
	for _, other := range []string{"serves", "tests", "handsOn"} {
		if _, _, _, _, err := routeReads(routes[1:], nil, muxes, append(slices.Clone(serving), methods[other]), reach, sitesOf); err == nil || !strings.Contains(err.Error(), "reads (by ") || !strings.Contains(err.Error(), "."+other) {
			t.Errorf("a mux no route reads that %s uses other than to serve a request must fail naming it: %v", other, err)
		} else {
			t.Logf("must-fail control a mux %s uses otherwise: %v", other, err)
		}
	}
	ghost := map[*types.Var][]string{types.NewVar(token.NoPos, nil, "ghost", server.Field(0).Type()): {"GET /api/v1/a"}}
	for what, c := range map[string]struct {
		routes []routegraph.Route
		extra  map[string][]*ssa.Function
		muxes  map[*types.Var][]string
		named  string
	}{
		"a declaration's functions of a route no route is": {routes, map[string][]*ssa.Function{"POST /nowhere": {methods["calls"]}}, muxes, "POST /nowhere"},
		"a mux no function reads":                          {routes, nil, ghost, "ghost"},
	} {
		if _, _, _, _, err := routeReads(c.routes, c.extra, c.muxes, program, reach, sitesOf); err == nil || !strings.Contains(err.Error(), c.named) {
			t.Errorf("%s must fail naming %s: %v", what, c.named, err)
		} else {
			t.Logf("must-fail control %s: %v", what, err)
		}
	}
}

// TestAPositionIsReachedByTheWalksOfItsFunction holds walkCover to the walks routeReads gives: a
// position is reached by each walk that reaches the innermost function whose source holds it, by
// line and column, so a closure on the same line takes none of its enclosing function's, and by
// every walk where the route layers' walk reaches that function. As the must-fail controls, a
// position in a closure no walk reaches, though a walk reaches the function it is written in, and
// a position in no function, are reached by none.
func TestAPositionIsReachedByTheWalksOfItsFunction(t *testing.T) {
	prog, methods, _ := ssaPackage(t, handlersSrc)
	reach := func(roots ...*ssa.Function) []*ssa.Function {
		return walkRoute(roots, func(fn *ssa.Function) []*ssa.Function { return routegraph.Successors(prog, fn, nil) })
	}
	place := func(p token.Pos) string {
		pos := prog.Fset.Position(p)
		return pos.Filename + ":" + strconv.Itoa(pos.Line) + ":" + strconv.Itoa(pos.Column)
	}
	position := func(p token.Pos) string {
		pos := prog.Fset.Position(p)
		return pos.Filename + ":" + strconv.Itoa(pos.Line)
	}
	end := func(fn *ssa.Function) string { return place(fn.Syntax().End() - 1) }
	program := slices.Collect(maps.Values(methods))
	for _, fn := range methods {
		program = append(program, fn.AnonFuncs...)
	}
	closure := methods["wirePointed"].AnonFuncs[0]
	walks := [][]*ssa.Function{reach(methods["calls"]), reach(methods["serves"]), {methods["wirePointed"]}, {methods["setWrapped"]}}
	cover := newWalkCover(walks, nil, program, prog.Fset, position)
	for what, c := range map[string]struct {
		at   string
		want []uint64
	}{
		"a function one walk reaches":                       {end(methods["called"]), []uint64{0b0001}},
		"a function another walk reaches":                   {end(methods["serves"]), []uint64{0b0010}},
		"a function past its closure":                       {end(methods["wirePointed"]), []uint64{0b0100}},
		"a function past a closure on the same line":        {end(methods["setWrapped"]), []uint64{0b1000}},
		"a closure no walk reaches, in a function one does": {place(closure.Syntax().Pos()), nil},
		"no function": {"route_p.go:100000:1", nil},
	} {
		if got := cover.walksAt(c.at); !slices.Equal(got, c.want) {
			t.Errorf("%s (%s) must be reached by %b: %b", what, c.at, c.want, got)
		}
	}
	if got := newWalkCover(walks, reach(methods["serves"]), program, prog.Fset, position).walksAt(end(methods["serves"])); !slices.Equal(got, []uint64{0b1111}) {
		t.Errorf("a function the route layers' walk reaches must be reached by every walk: %b", got)
	}
}

// columnsSrc declares two routes as the route files and the keyed tables of api do: a /api/v2 row
// whose replay wraps its method in a generic helper and whose reread is a method expression, and
// a /api/v1 route whose replay an entry of a map keyed by its name gives through a variable.
const columnsSrc = `package p

type replay func()

type routeRow struct {
	Method, Pattern string
	Handler         func()
	Replay          replay
	Reread          func(*server)
}

type keyedRoute struct{ replay replay }

type server struct{ kept replay }

func declareRow(row func(*server) routeRow) bool { return true }

func recovered[T any](s *server, f func(T)) replay { return func() { var v T; f(v) } }

func (s *server) create() {}

func (s *server) replayV2(int) {}

func (s *server) replayV1(string) {}

func (s *server) reread() {}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: "POST", Pattern: "/api/v2/things", Handler: s.create, Replay: recovered(s, s.replayV2), Reread: (*server).reread}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: "POST", Pattern: "/api/v1/things", Handler: s.create}
})

func (s *server) keyedReplays() map[string]keyedRoute {
	upload := recovered(s, s.replayV1)
	return map[string]keyedRoute{"POST /api/v1/things": {replay: upload}}
}
`

// TestARouteHoldsWhatItsDeclarationsColumnsName holds routeColumnRoots to the functions a route's
// declaration names beside its handler, which the route layers call: a keyed write's replay, with
// the generic helper's instance that wraps it, a reread named as a method expression, and the
// replay an entry of a map keyed by the route's name gives through a variable. As the must-fail
// controls, a column whose function the census cannot name, and an entry keyed by a route the
// census does not hold, fail naming it.
func TestARouteHoldsWhatItsDeclarationsColumnsName(t *testing.T) {
	held := map[string]bool{"POST /api/v2/things": true, "POST /api/v1/things": true}
	read := func(src string) (map[string][]string, error) {
		prog, p := ssaRoutes(t, src)
		d, err := routeColumnRoots(prog, p, held)
		if err != nil {
			return nil, err
		}
		out := map[string][]string{}
		for name, fns := range d.roots {
			for _, fn := range fns {
				out[name] = append(out[name], fn.Name())
			}
			slices.Sort(out[name])
		}
		return out, err
	}
	got, err := read(columnsSrc)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"POST /api/v2/things": {"create", "recovered[int]", "replayV2", "reread"},
		"POST /api/v1/things": {"create", "recovered[string]", "replayV1"},
	}
	for name, fns := range want {
		if !slices.Equal(got[name], fns) {
			t.Errorf("%s must hold the functions its declaration names: %q, want %q", name, got[name], fns)
		}
	}
	for what, c := range map[string]struct{ src, named string }{
		"a replay the census cannot name": {strings.Replace(columnsSrc, "Replay: recovered(s, s.replayV2)", "Replay: s.kept", 1), "Replay"},
		"an entry of a route no route is": {strings.Replace(columnsSrc, `"POST /api/v1/things": {replay`, `"POST /api/v1/nowhere": {replay`, 1), "POST /api/v1/nowhere"},
		"an entry the census cannot name": {strings.Replace(columnsSrc, "upload := recovered(s, s.replayV1)", "upload := s.kept", 1), "POST /api/v1/things"},
	} {
		if _, err := read(c.src); err == nil || !strings.Contains(err.Error(), c.named) {
			t.Errorf("%s must fail naming %s: %v", what, c.named, err)
		} else {
			t.Logf("must-fail control %s: %v", what, err)
		}
	}
}

// importer is the packages a test program built before the one it type-checks.
type importer map[string]*types.Package

func (i importer) Import(path string) (*types.Package, error) {
	if p, ok := i[path]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("no package %s", path)
}

// ssaModule is srcs built to SSA as packages of the module, each at modulePath/<its name> and
// type-checked in order, so each can import those before it; a source whose first line is a
// comment "// path <path>" is the package at that path, as a dependency stands in for the one it
// names, and one outside the module is built from its types alone, as routegraph.Load builds a
// dependency, so its functions have no body.
func ssaModule(t *testing.T, srcs ...string) *ssa.Program {
	t.Helper()
	fset := token.NewFileSet()
	prog := ssa.NewProgram(fset, ssa.InstantiateGenerics)
	built := importer{}
	for i, src := range srcs {
		file, err := parser.ParseFile(fset, fmt.Sprintf("p%d.go", i), src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{
			Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
			Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Scopes: map[ast.Node]*types.Scope{},
			Instances: map[*ast.Ident]types.Instance{}, FileVersions: map[*ast.File]string{},
		}
		path := modulePath + "/" + file.Name.Name
		if named, ok := strings.CutPrefix(src, "// path "); ok {
			path, _, _ = strings.Cut(named, "\n")
		}
		pkg, err := (&types.Config{Importer: built}).Check(path, fset, []*ast.File{file}, info)
		if err != nil {
			t.Fatal(err)
		}
		built[path] = pkg
		if strings.HasPrefix(path, modulePath+"/") {
			prog.CreatePackage(pkg, []*ast.File{file}, info, true)
		} else {
			prog.CreatePackage(pkg, nil, nil, true)
		}
	}
	prog.Build()
	return prog
}

// TestACallThroughAFieldRunsWhatTheProgramStoresThere holds the walk to a call through a function
// field that another package of the program writes, as cmd/dispatch writes api's Deps: the walk
// enters each function the program stores there (flows). In the server's whole program
// (complete), a field no package writes is nil, as a hook only a test sets is, and runs nothing.
// As the must-fail control, where the census does not hold the whole program, it fails naming
// the call and the field no package it loads writes.
func TestACallThroughAFieldRunsWhatTheProgramStoresThere(t *testing.T) {
	const api = `package p

type Deps struct{ Resolve func() }

type server struct{ deps *Deps }

func (s *server) write() { s.deps.Resolve() }
`
	const wiring = `package q

import "github.com/sjawhar/envoy/p"

func Wire() *p.Deps { return &p.Deps{Resolve: func() { read() }} }

func read() {}
`
	walk := func(complete bool, srcs ...string) ([]string, error) {
		prog := ssaModule(t, srcs...)
		values := newFlows(prog, complete, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
		api := prog.ImportedPackage(modulePath + "/p")
		server := api.Type("server").Type()
		write := prog.FuncValue(types.NewMethodSet(types.NewPointer(server)).Lookup(api.Pkg, "write").Obj().(*types.Func))
		var names []string
		for _, fn := range walkRoute([]*ssa.Function{write}, values.successors) {
			names = append(names, fn.String())
		}
		return names, values.err()
	}
	if names, err := walk(false, api, wiring); err != nil || !slices.Contains(names, modulePath+"/q.read") {
		t.Errorf("a call through a field another package writes must run what it stores: %v %q", err, names)
	}
	if names, err := walk(true, api); err != nil || len(names) != 1 {
		t.Errorf("in the whole program, a field no package writes must run nothing: %v %q", err, names)
	}
	if _, err := walk(false, api); err == nil || !strings.Contains(err.Error(), "p0.go:7") || !strings.Contains(err.Error(), "p.Deps#0, which no code of the program writes") {
		t.Errorf("a call through a field no loaded package writes must fail naming the call and the field: %v", err)
	} else {
		t.Logf("must-fail control the writer's package not loaded: %v", err)
	}
}

// TestACallThroughAnAtomicPointerRunsWhatItsStoreGives holds the walk to a function a
// sync/atomic Pointer holds: a call through what Load returns runs each function a Store on the
// same field gives (heldMethod), a Store through a Pointer a caller passes among them, and a Load
// through a pointer to the field a closure captured, or that a closure stored into a variable it
// captured; and to a local variable a call stores through its address: a call through it runs what
// the store gives (placed). As the must-fail controls, a call through a pointer another call
// returns, one through a local variable no store writes whose address a call takes, and one through
// an atomic Pointer a Store the census cannot place writes, fail naming the call or the store.
func TestACallThroughAnAtomicPointerRunsWhatItsStoreGives(t *testing.T) {
	const atomic = `// path sync/atomic
package atomic

type Pointer[T any] struct{ v *T }

func (x *Pointer[T]) Load() *T { return x.v }

func (x *Pointer[T]) Store(val *T) { x.v = val }
`
	const api = `package p

import "sync/atomic"

type server struct {
	hook, other, ptr atomic.Pointer[func()]
	f, g             func()
}

func (s *server) called() {}

func (s *server) set() { f := s.called; s.hook.Store(&f) }

func (s *server) fires() {
	if h := s.hook.Load(); h != nil {
		(*h)()
	}
}

func (s *server) pointer() *func() { return s.hook.Load() }

func (s *server) through() { (*s.pointer())() }

func fill(p *func()) { *p = func() {} }

func (s *server) fills() {
	var f func()
	fill(&f)
	f()
}

func keep(p *func()) {}

func (s *server) lends() {
	var f func()
	keep(&f)
	f()
}

func put(p *atomic.Pointer[func()], f *func()) { p.Store(f) }

func (s *server) setOther() { f := s.called; put(&s.other, &f) }

func (s *server) firesOther() { (*s.other.Load())() }

func (s *server) setPtr() { g := s.called; s.ptr.Store(&g) }

func (s *server) wirePtr() {
	p := &s.ptr
	s.f = func() { (*p.Load())() }
}

func (s *server) firesPtr() { s.f() }

func (s *server) wireLater() {
	var p *atomic.Pointer[func()]
	set := func() { p = &s.ptr }
	set()
	s.g = func() { (*p.Load())() }
}

func (s *server) firesLater() { s.g() }
`
	walk := func(name string, srcs ...string) ([]string, error) {
		prog := ssaModule(t, srcs...)
		p := prog.ImportedPackage(modulePath + "/p")
		method := prog.FuncValue(types.NewMethodSet(types.NewPointer(p.Type("server").Type())).Lookup(p.Pkg, name).Obj().(*types.Func))
		values := newFlows(prog, false, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
		var names []string
		for _, fn := range walkRoute([]*ssa.Function{method}, values.successors) {
			names = append(names, fn.String())
		}
		return names, values.err()
	}
	if got, err := walk("fires", atomic, api); !slices.Contains(got, "("+modulePath+"/p.server).called") && !slices.Contains(got, "(*"+modulePath+"/p.server).called") || err != nil {
		t.Errorf("a call through what an atomic Pointer's Load returns must run what its Store gives: %v %q", err, got)
	}
	if got, err := walk("fills", atomic, api); !slices.Contains(got, modulePath+"/p.fill$1") || err != nil {
		t.Errorf("a call through a local variable a call stores through its address must run what the store gives: %v %q", err, got)
	}
	if got, err := walk("firesOther", atomic, api); !slices.Contains(got, "(*"+modulePath+"/p.server).called") || err != nil {
		t.Errorf("a call through what an atomic Pointer a caller passes holds must run what the Store gives: %v %q", err, got)
	}
	if got, err := walk("firesPtr", atomic, api); !slices.Contains(got, "(*"+modulePath+"/p.server).called") || err != nil {
		t.Errorf("a call through what an atomic Pointer a closure captured a pointer to holds must run what the Store gives: %v %q", err, got)
	}
	if got, err := walk("firesLater", atomic, api); !slices.Contains(got, "(*"+modulePath+"/p.server).called") || err != nil {
		t.Errorf("a call through what an atomic Pointer a closure stored a pointer to holds must run what the Store gives: %v %q", err, got)
	}
	unplaced := api + "\nfunc (s *server) hookAt() *atomic.Pointer[func()] { return &s.hook }\n\nfunc (s *server) setVia() { f := s.called; s.hookAt().Store(&f) }\n"
	for name, c := range map[string]struct{ why, src string }{
		"through": {"a pointer a call returns", api},
		"lends":   {"a local variable, which no code of the program writes", api},
		"fires":   {"which the census cannot place in a slot", unplaced},
	} {
		if _, err := walk(name, atomic, c.src); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s must fail naming the call or the store: %v", name, err)
		} else {
			t.Logf("must-fail control %s: %v", name, err)
		}
	}
}

// TestAShadowsDefinitionIsTheCutRules holds the walk to asof's shadow table: a call through a
// shadow's Definition writes the statement the store binds at a cut, which the census writes
// itself for each route that reads at a cut (shadowSites), so the walk enters none of the
// definitions (isShadowDefinition). As the must-fail control, a table of another type's
// definitions is entered.
func TestAShadowsDefinitionIsTheCutRules(t *testing.T) {
	const asof = `// path github.com/sjawhar/envoy/internal/dispatch/asof
package asof

type shadow struct {
	Table      string
	Definition func(cut string) string
}

var shadows = [...]shadow{{Table: "events", Definition: createdByTheCut("events")}}

func createdByTheCut(table string) func(cut string) string {
	return func(cut string) string { return "select * from public." + table + " where created_at <= " + cut }
}

func shadowList(cut string) string { return shadows[0].Definition(cut) }
`
	walk := func(src string) []string {
		prog := ssaModule(t, src)
		values := newFlows(prog, false, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
		var names []string
		for _, fn := range walkRoute([]*ssa.Function{prog.ImportedPackage(modulePath + "/internal/dispatch/asof").Func("shadowList")}, values.successors) {
			names = append(names, fn.Name())
		}
		if err := values.err(); err != nil {
			t.Errorf("every call must resolve: %v", err)
		}
		return names
	}
	if got := walk(asof); slices.Contains(got, "createdByTheCut$1") {
		t.Errorf("the walk must leave a shadow's definition to the cut rule: %q", got)
	}
	if got := walk(strings.NewReplacer("shadow struct", "view struct", "[...]shadow{", "[...]view{").Replace(asof)); !slices.Contains(got, "createdByTheCut$1") {
		t.Errorf("a call through another table's definitions must run them: %q", got)
	} else {
		t.Logf("must-fail control a table of another type: %q", got)
	}
}

// declaredSrc is a route whose declaration stores a function the route layers call through a
// pointer column, an interface column and a helper that returns a function a map holds, and
// layers that call those and two functions stored outside any declaration: by an assignment, and
// in a map literal whose key is no constant.
const declaredSrc = `package p

type replay func()

type hooks struct{ replay replay }

type routeRow struct {
	Method, Pattern string
	Handler         func()
	Replay          replay
	Hooks           *hooks
	Any             any
}

type keyedRoute struct{ replay replay }

type server struct{ table map[string]replay }

func declareRow(row func(*server) routeRow) bool { return true }

func (s *server) create()     {}
func (s *server) viaPointer() {}
func (s *server) viaAny()     {}
func (s *server) viaHelper()  {}
func (s *server) viaAssign()  {}
func (s *server) viaKey()     {}

func (s *server) stored() replay { return s.table["x"] }

func (s *server) fill() { s.table["x"] = s.viaHelper }

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: "POST", Pattern: "/api/v2/things", Handler: s.create, Hooks: &hooks{replay: s.viaPointer}, Any: s.viaAny, Replay: s.stored()}
})

func (s *server) patch(row *routeRow) { row.Replay = s.viaAssign }

func (s *server) keyed(name string) map[string]keyedRoute {
	return map[string]keyedRoute{name: {replay: s.viaKey}}
}

func (s *server) layers(route routeRow, keyed keyedRoute) {
	route.Handler()
	route.Replay()
	route.Hooks.replay()
	route.Any.(func())()
	keyed.replay()
}
`

// TestAFunctionTheLayersCallIsHeldWhereverItIsStored holds the census to each function the route
// layers call for a route: one the route's declaration stores, through a pointer column, an
// interface column or a helper that returns what a map holds, is a root of that route
// (flows.attribute), and one stored outside any declaration, by an assignment or under a key that
// is no constant, is one the layers' call runs on every route (flows.successors), so each is held.
// As the must-fail control, a declaration whose pointer column stores what a pointer a call
// returns holds fails naming the declaration's line.
func TestAFunctionTheLayersCallIsHeldWhereverItIsStored(t *testing.T) {
	prog, p := ssaRoutes(t, declaredSrc)
	d, err := routeColumnRoots(prog, p, map[string]bool{"POST /api/v2/things": true})
	if err != nil {
		t.Fatal(err)
	}
	values := newFlows(prog, false, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
	static := func(roots []*ssa.Function) []*ssa.Function {
		return walkRoute(roots, func(fn *ssa.Function) []*ssa.Function { return routegraph.Successors(prog, fn, nil) })
	}
	if err := values.attribute(d, static); err != nil {
		t.Fatal(err)
	}
	layers := p.Types.Scope().Lookup("server").Type()
	layersFn := prog.FuncValue(types.NewMethodSet(types.NewPointer(layers)).Lookup(p.Types, "layers").Obj().(*types.Func))
	held := append(walkRoute(d.roots["POST /api/v2/things"], values.successors), walkRoute([]*ssa.Function{layersFn}, values.successors)...)
	for _, name := range []string{"viaPointer", "viaAny", "viaHelper", "viaAssign", "viaKey"} {
		if !slices.ContainsFunc(held, func(fn *ssa.Function) bool { return fn.Name() == name }) {
			t.Errorf("the route must hold %s, which the layers call for it", name)
		}
	}
	if err := values.err(); err != nil {
		t.Errorf("every call must resolve: %v", err)
	}
	untraced := strings.Replace(declaredSrc, "Hooks: &hooks{replay: s.viaPointer}", "Hooks: &hooks{replay: *s.replayAt()}", 1) + "\nfunc (s *server) replayAt() *replay { return nil }\n"
	prog, p = ssaRoutes(t, untraced)
	if d, err = routeColumnRoots(prog, p, map[string]bool{"POST /api/v2/things": true}); err != nil {
		t.Fatal(err)
	}
	values = newFlows(prog, false, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
	if err := values.attribute(d, static); err == nil || !strings.Contains(err.Error(), "route_p.go:33") || !strings.Contains(err.Error(), "a pointer a call returns") {
		t.Errorf("a declaration storing what the census cannot trace must fail naming its line: %v", err)
	} else {
		t.Logf("must-fail control a declaration's untraced column: %v", err)
	}
}

// otherModuleSrcs are stand-ins for packages of other modules, built without bodies as the
// census builds a dependency, and a server whose routes take functions from them.
var otherModuleSrcs = []string{`// path sync
package sync

func OnceValue[T any](f func() T) func() T { return f }

type Map struct{}

func (m *Map) Load(key any) (value any, ok bool) { return nil, false }

func (m *Map) Store(key, value any) {}

func (m *Map) Range(f func(key, value any) bool) {}
`, `// path context
package context

type Context interface{ Value(key any) any }

func WithValue(parent Context, key, val any) Context { return parent }

type CancelFunc func()

func WithCancel(parent Context) (Context, CancelFunc) { return parent, func() {} }
`, `// path io
package io

type Writer interface{ Write(p []byte) (int, error) }
`, `// path example.com/other
package other

func Get() any { return nil }

func Hook() func() { return nil }

type Getter interface{ Get() any }
`, `// path example.com/registry
package registry

func Register(f func()) {}

func Get() func() { return nil }

func Wrap(f func()) func() { return f }
`, `// path example.com/options
package options

type Options struct{ Hook func() }

func (o *Options) Next() func() { return nil }
`, `// path example.com/plugins
package plugins

func Use(v any) {}

func Current() func() { return nil }
`, `// path example.com/bus
package bus

type Subscriber interface{ On(f func()) }

func Last() func() { return nil }
`, `// path example.com/compose
package compose

func All(fs ...func()) {}

func Last() func() { return nil }
`, `// path example.com/sets
package sets

func Keep[T any](v T) {}

func Current() func() { return nil }
`, `// path example.com/dial
package dial

func Dial(opts ...func()) {}

func Hook() func() { return nil }
`, `// path example.com/boxes
package boxes

func Put(v any) {}

func Last() func() { return nil }
`, `// path example.com/boxlist
package boxlist

func Put(v any) {}

func Last() func() { return nil }
`, `// path example.com/chans
package chans

func Take(c chan func()) {}

func Last() func() { return nil }
`, `// path example.com/ptrs
package ptrs

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/lits
package lits

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/ifaces
package ifaces

func Take(v any) {}

func Last() func() { return nil }
`, `// path example.com/structs
package structs

func Take(v any) {}

func Last() func() { return nil }
`, `// path example.com/gather
package gather

func All(fs ...func()) {}

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path iter
package iter

type Seq[V any] func(yield func(V) bool)
`, `// path slices
package slices

import "iter"

func Values[Slice ~[]E, E any](s Slice) iter.Seq[E] { return nil }

func SortFunc[S ~[]E, E any](x S, cmp func(a, b E) int) {}

func Collect[E any](seq iter.Seq[E]) []E { return nil }
`, `// path example.com/writers
package writers

import "io"

func Take(w io.Writer) {}

func Last() func() { return nil }
`, `// path example.com/anyptrs
package anyptrs

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/converts
package converts

func Take(v any) {}

func Last() func() { return nil }
`, `// path callbacks
package callbacks

func Each(n int, f func(func())) {}

func After(f func()) {}
`, `// path net/http
package http

type Handler interface{ ServeHTTP() }

type HandlerFunc func()

func (f HandlerFunc) ServeHTTP() { f() }
`, `// path container/list
package list

type Element struct{ Value any }

type List struct{}

func (l *List) PushBack(v any) *Element { return nil }

func (l *List) Front() *Element { return nil }
`, `// path example.com/visit
package visit

func Add(f func()) {}

func Each(g func(func())) {}

func AddInt(f func(int)) {}

func EachInt(g func(func(int))) {}

func Run() {}
`, `// path example.com/routers
package routers

import "net/http"

func Mount(h http.Handler) {}

func Last() func() { return nil }
`, `// path example.com/runs
package runs

func Keep[T interface{ Run() }](v T) {}

func Last() func() { return nil }
`, `// path example.com/regs
package regs

func Registrar() func(func()) { return nil }

func Last() func() { return nil }
`, `// path example.com/defaults
package defaults

type Config struct{ Hook func() }

var Global Config

func Run() {}

func Last() func() { return nil }
`, `// path example.com/lists
package lists

type Conf struct{ Hook func() }

func Add(f func(string)) {}

func All() []func(string) { return nil }

func Keep(f func()) {}

func Config() *Conf { return nil }
`, `// path example.com/arrs
package arrs

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/kvs
package kvs

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/loads
package loads

func Take(v any) {}

func Last() func() { return nil }
`, `// path example.com/ranged
package ranged

func Take(v any) {}

func Last() func() { return nil }
`, `// path example.com/anylists
package anylists

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/queries
package queries

func Query(sql string, args ...any) {}
`, `// path example.com/fills
package fills

func Query(sql string, args ...any) {}
`, `// path example.com/anykeys
package anykeys

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/anyrefs
package anyrefs

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/rkeys
package rkeys

func Take(v any) {}

func Last() func() { return nil }
`, `// path example.com/anyrefrefs
package anyrefrefs

func Keep[T any](v T) {}

func Last() func() { return nil }
`, `// path example.com/ctxs
package ctxs

type Context interface {
	Get(k int) any
	Set(k int, v any)
}

func New() Context { return nil }

func Use(v any) {}

func Run() {}

func Last() func() { return nil }
`, `// path example.com/servers
package servers

type Server struct{ OnLoad func() }

func New() *Server { return nil }

func (s *Server) Apply() {}

func (s *Server) Visit(f func(func(int))) {}
`, `// path example.com/groups
package groups

type Group struct{ n int }

func (g *Group) Go(f func()) {}

func (g *Group) Wait() {}
`, `package p

import (
	"callbacks"
	"container/list"
	"context"
	"io"
	"iter"
	"net/http"
	"slices"
	"sync"

	"example.com/anykeys"
	"example.com/anylists"
	"example.com/anyptrs"
	"example.com/anyrefrefs"
	"example.com/anyrefs"
	"example.com/arrs"
	"example.com/boxes"
	"example.com/boxlist"
	"example.com/bus"
	"example.com/chans"
	"example.com/compose"
	"example.com/ctxs"
	"example.com/groups"
	"example.com/converts"
	"example.com/defaults"
	"example.com/dial"
	"example.com/fills"
	"example.com/gather"
	"example.com/ifaces"
	"example.com/kvs"
	"example.com/lists"
	"example.com/lits"
	"example.com/loads"
	"example.com/options"
	"example.com/other"
	"example.com/plugins"
	"example.com/ptrs"
	"example.com/queries"
	"example.com/ranged"
	"example.com/registry"
	"example.com/regs"
	"example.com/rkeys"
	"example.com/routers"
	"example.com/runs"
	"example.com/servers"
	"example.com/sets"
	"example.com/structs"
	"example.com/visit"
	"example.com/writers"
)

type server struct {
	hook     func()
	m        sync.Map
	list     []func()
	hookList []func()
	byName   map[string]func()
	ch       chan func()
	stop     chan struct{}
	jobs     chan func(int)
	taken    []func(string)
	conf     *lists.Conf
	anyKeys  map[any]int
	wide     sync.Map
	visited  func(int)
	eached   func(int)
}

func (s *server) called() {}

func reached() {}

var query = sync.OnceValue(func() string { reached(); return "select 1" })

func (s *server) once() { _ = query() }

type observerKey struct{}

func withObserver(ctx context.Context, f func()) context.Context {
	return context.WithValue(ctx, observerKey{}, f)
}

func (s *server) wire(ctx context.Context) context.Context { return withObserver(ctx, s.called) }

func (s *server) observes(ctx context.Context) {
	if f, ok := ctx.Value(observerKey{}).(func()); ok {
		f()
	}
}

func (s *server) cancels(ctx context.Context) {
	_, cancel := context.WithCancel(ctx)
	cancel()
}

type sink struct{ s *server }

func (k sink) Write(p []byte) (int, error) { k.s.called(); return 0, nil }

func (s *server) writes(w io.Writer) { w.Write(nil) }

func fill(p *func(), f func()) { *p = f }

func (s *server) fills() { fill(&s.hook, s.called) }

func (s *server) fires() { s.hook() }

func (s *server) at() *func() { return &s.hook }

func (s *server) gets() { other.Get().(func())() }

func (s *server) hooks() { other.Hook()() }

func (s *server) getsVia(g other.Getter) { g.Get().(func())() }

func (s *server) registers() { registry.Register(s.called) }

func (s *server) fromRegistry() { registry.Get()() }

func (s *server) configures() *options.Options { return &options.Options{Hook: s.called} }

func (s *server) fromOptions(o *options.Options) { o.Next()() }

func (s *server) unrelated() {}

func (s *server) wraps() { registry.Wrap(s.unrelated)() }

func (s *server) remembers() { s.m.Store("k", s.called) }

func (s *server) recalls() {
	if v, ok := s.m.Load("k"); ok {
		v.(func())()
	}
}

func (s *server) recallsEach() { s.m.Range(func(_, v any) bool { v.(func())(); return true }) }

type plugin struct{}

func (plugin) Run() { pluginRan() }

func pluginRan() {}

func (s *server) installs() { plugins.Use(plugin{}) }

func (s *server) runsPlugin() { plugins.Current()() }

func (s *server) subscribes(b bus.Subscriber) { b.On(s.called) }

func (s *server) fromBus() { bus.Last()() }

func (s *server) composes() { compose.All(s.called) }

func (s *server) fromCompose() { compose.Last()() }

type job struct{ run func() }

func (s *server) sets() { sets.Keep(job{run: s.called}) }

func (s *server) fromSets() { sets.Current()() }

func dialOptions(f func()) []func() { return append([]func(){}, f) }

func (s *server) dials() { dial.Dial(dialOptions(s.called)...) }

func (s *server) fromDial() { dial.Hook()() }

func (s *server) putsBoxed() { boxes.Put(s.called) }

func (s *server) fromBoxes() { boxes.Last()() }

func (s *server) putsList() { boxlist.Put([]func(){s.called}) }

func (s *server) fromBoxList() { boxlist.Last()() }

func (s *server) sendsOn(c chan func()) { c <- s.called }

func (s *server) handsChan(c chan func()) { chans.Take(c) }

func (s *server) fromChans() { chans.Last()() }

func (s *server) keepsList() { ptrs.Keep(&s.list) }

func (s *server) fromPtrs() { ptrs.Last()() }

func (s *server) keepsLiteral() { lits.Keep(&job{run: s.called}) }

func (s *server) fromLits() { lits.Last()() }

func (s *server) use(v any) { ifaces.Take(v) }

func (s *server) usesCalled() { s.use(s.called) }

func (s *server) fromIfaces() { ifaces.Last()() }

func (s *server) takesJob() { structs.Take(job{run: s.called}) }

func (s *server) fromStructs() { structs.Last()() }

func addHook(fs *[]func(), f func()) { *fs = append(*fs, f) }

func (s *server) gathered() {}

func (s *server) copied() {}

func (s *server) fielded() {}

func (s *server) gathers() {
	var fs []func()
	addHook(&fs, s.gathered)
	gather.All(fs...)
}

func (s *server) copies() {
	dst := make([]func(), 1)
	copy(dst, []func(){s.copied})
	gather.All(dst...)
}

func (s *server) gathersJobs() { gather.Keep([]job{{run: s.fielded}}) }

func (s *server) fromGather() { gather.Last()() }

func (s *server) fillsHooks() { s.hookList = append(s.hookList, s.called) }

func (s *server) eachHook() {
	for f := range slices.Values(s.hookList) {
		f()
	}
}

func (s *server) namesHook() { s.byName["k"] = s.called }

func (s *server) eachNamed() {
	for _, f := range s.byName {
		f()
	}
}

func (s *server) sendsCh() { s.ch <- s.called }

func (s *server) receives() {
	select {
	case f := <-s.ch:
		f()
	case <-s.stop:
	}
}

func (s *server) eachCallback() { callbacks.Each(1, func(g func()) { g() }) }

func (s *server) handsWriter(w io.Writer) { writers.Take(w) }

func (s *server) fromWriters() { writers.Last()() }

func (s *server) keepsAny() {
	var a any = s.called
	anyptrs.Keep(&a)
}

func (s *server) fromAnyptrs() { anyptrs.Last()() }

type anything interface{}

func (s *server) usesNamed(v anything) { converts.Take(any(v)) }

func (s *server) wiresNamed() { s.usesNamed(s.called) }

func (s *server) fromConverts() { converts.Last()() }

func (s *server) adds() { visit.Add(s.called) }

func (s *server) eachVisit() { visit.Each(func(f func()) { f() }) }

func (s *server) runs() { visit.Run() }

func (s *server) visitor() func(func()) { return func(f func()) { f() } }

func (s *server) handsVisitor() { visit.Each(s.visitor()) }

func (s *server) makesVisitor() { _ = s.visitor() }

func (s *server) take(int) {}

func (s *server) offers() {
	select {
	case s.jobs <- s.take:
	case <-s.stop:
	}
}

func (s *server) works() {
	select {
	case f := <-s.jobs:
		f(1)
	case <-s.stop:
	}
}

func runAll(seq iter.Seq[func()]) {
	for f := range seq {
		f()
	}
}

func (s *server) eachVia() { runAll(slices.Values(s.hookList)) }

func sortWith(fs []func(), cmp func(a, b func()) int) { slices.SortFunc(fs, cmp) }

func (s *server) sortsVia() { sortWith(s.hookList, func(a, b func()) int { a(); return 0 }) }

func (s *server) mounts(h http.Handler) { routers.Mount(h) }

func (s *server) wiresMount() { s.mounts(http.HandlerFunc(s.called)) }

func (s *server) fromRouters() { routers.Last()() }

func visitEach(f func()) { f() }

func eachBound(cb func(func())) { callbacks.Each(1, func(g func()) { cb(g) }) }

func bindsEach() { eachBound(visitEach) }

func (s *server) visitsEach() { visitEach(s.called) }

type task struct{}

func (task) Run() { ran() }

func ran() {}

func (s *server) keepsTask() { runs.Keep(task{}) }

func (s *server) fromRuns() { runs.Last()() }

func (s *server) registersVia() { regs.Registrar()(s.called) }

func (s *server) fromRegs() { regs.Last()() }

func (s *server) setsGlobal() { defaults.Global.Hook = s.called }

func (s *server) fromDefaults() { defaults.Last()() }

func (s *server) runsDefaults() { defaults.Run() }

func (s *server) named(string) {}

func (s *server) addsNamed() { lists.Add(s.named) }

func (s *server) keepsAll() { s.taken = lists.All() }

func (s *server) callsTaken() {
	for _, f := range s.taken {
		f("")
	}
}

func (s *server) keepsHook() { lists.Keep(s.called) }

func (s *server) keepsConf() { s.conf = lists.Config() }

func (s *server) callsConf() { s.conf.Hook() }

func (s *server) pushes() {
	var l list.List
	l.PushBack(s.called)
	l.Front().Value.(func())()
}

func (s *server) keepsArray() { arrs.Keep([1]func(){s.called}) }

func (s *server) fromArrs() { arrs.Last()() }

func (s *server) keepsMap() { kvs.Keep(map[string]func(){"k": s.called}) }

func (s *server) fromKvs() { kvs.Last()() }

func (s *server) handsLoaded() {
	v, _ := s.m.Load("k")
	loads.Take(v)
}

func (s *server) fromLoads() { loads.Last()() }

func (s *server) handsRanged() { s.m.Range(func(_, v any) bool { ranged.Take(v); return true }) }

func (s *server) fromRanged() { ranged.Last()() }

func (s *server) keepsAnyList() {
	var a any = s.called
	anylists.Keep([]*any{&a})
}

func (s *server) fromAnylists() { anylists.Last()() }

func (s *server) listsOther() []any { return []any{s.other} }

func (s *server) queriesList() {
	queries.Query("select 1", 1, s.called)
	queries.Query("select 2")
}

func (s *server) query(sql string, args ...any) { queries.Query(sql, args...) }

func (s *server) queriesVia() { s.query("select 1", s.called) }

func (s *server) filled() {}

var filler func()

func (s *server) setsFiller() { filler = s.filled }

func fillArgs(args []any) { args[0] = filler }

func (s *server) queriesFilled() {
	args := []any{1}
	fillArgs(args)
	fills.Query("select 1", args...)
}

func (s *server) keepsAnyKeys() { anykeys.Keep(map[any]int{}) }

func (s *server) fromAnykeys() { anykeys.Last()() }

func anyRef() *any { return new(any) }

func (s *server) keepsAnyRef() { anyrefs.Keep(anyRef()) }

func (s *server) fromAnyrefs() { anyrefs.Last()() }

func (s *server) callsKeys() {
	for k := range s.anyKeys {
		k.(func())()
	}
}

func (s *server) handsKeys() {
	for k := range s.anyKeys {
		rkeys.Take(k)
	}
}

func (s *server) fromRkeys() { rkeys.Last()() }

func (s *server) keysCalled() { s.anyKeys[s.called] = 1 }

func (s *server) keepsAnyRefRef() {
	p := new(any)
	anyrefrefs.Keep(&p)
}

func (s *server) fromAnyrefrefs() { anyrefrefs.Last()() }

func (s *server) runsWith(f func()) { f() }

func (s *server) storesWide() {
	s.wide.Store("w", s.runsWith)
	s.wide.Store("w", s.called)
}

func (s *server) afterLoaded() {
	if v, ok := s.wide.Load("w"); ok {
		callbacks.After(v.(func()))
	}
}

func (s *server) keepsRegistrar() { s.wide.Store("r", regs.Registrar()) }

func (s *server) callsWide() {
	if v, ok := s.wide.Load("r"); ok {
		v.(func(func(int)))(s.take)
	}
}

func numbers() iter.Seq[int] { return func(yield func(int) bool) { yield(1) } }

func (s *server) collects() { _ = slices.Collect(numbers()) }

func (s *server) keepsCtx() {
	c := ctxs.New()
	c.Set(1, s.called)
	ctxs.Use(c.Get(1))
}

func (s *server) fromCtxs() { ctxs.Last()() }

func (s *server) runsCtxs() { ctxs.Run() }

func (s *server) wiresServer() *servers.Server {
	srv := servers.New()
	srv.OnLoad = s.called
	return srv
}

func (s *server) applies(srv *servers.Server) { srv.Apply() }

func (s *server) storesVisited(srv *servers.Server) { srv.Visit(func(f func(int)) { s.visited = f }) }

func (s *server) firesVisited() { s.visited(1) }

func (s *server) addsTake() { visit.AddInt(s.take) }

func (s *server) storesEach() { visit.EachInt(func(f func(int)) { s.eached = f }) }

func (s *server) firesEach() { s.eached(1) }

func (s *server) other() {}

func (s *server) spawnsOther() {
	var g groups.Group
	g.Go(s.other)
	g.Wait()
}

func (s *server) waits() {
	var g groups.Group
	g.Go(s.called)
	g.Wait()
}
`}

// TestAFunctionAnotherModuleGivesIsFollowedOrFailsByName holds resolve to what another module's
// code gives a call.
//
// The standard library: a function sync.OnceValue returns runs the function it was handed; a
// context's Value is what context.WithValue stores under its key's type; a sync.Map's Load and the
// function its Range is handed are what its Store gives; a context's cancel function runs the
// context's own code; a function a standard-library iterator yields, or a sort's comparison is
// passed, is an element of the slice the call was handed, the iterator or the comparison passed
// on through a parameter too, while a function a closure so handed binds is not itself handed, a
// function of another type than the call takes is not handed to it, and an iterator handed to the
// library takes the library's own yield; a function a range over a map or a select's receive
// gives is an element of the map or the channel, a select's send among the writers, and a key of
// a range over a map is what the program writes as a key of a map of its type.
//
// A third-party package: a function it returns runs its own code where the program hands that
// package nothing and, where it does, each function and each method of a module type's value the
// program hands it. The program hands a value by a call, of a function the package returns too, or
// an invoke of its interface, a receiver among them, boxed in an interface, inside a list, an
// array or a map, a key of a map among them, a list boxed in an interface, a channel, a pointer, a
// pointer to an interface variable inside a list, a literal's address, one a module function
// returns, a struct, its fields boxed in an interface too, an interface parameter's argument, a
// function type of another module with methods, a value whose methods a type parameter's
// constraint names, written into a list by a helper, by copy or into a field of an element, a
// value a sync.Map holds, a value an interface of the package returns whose value one of its
// functions gave, what the program hands that interface's methods, or by a store into a field of
// the package's type. A call of the package's code runs what its receiver and arguments carry, as
// a hook stored into an exported field of the value whose method it calls, and, where it calls a
// function that is no method, what the program hands the package's own state: an argument of such
// a call, and a store into a field of the package's global; it runs nothing the program hands
// another value of the package. A list the program builds and hands on, a variadic call's among
// them, also through a parameter, carries what the program stores into it and not what it stores
// into another list of its type, but where a call writes into it, which makes it a list of its
// type. So a parameter of a function handed to the package is what that call carries, and a list
// the package returns, or a field of its type, holds what its own state was handed. A call
// through a value that a function of the package gave hands it the call's arguments only where
// the function returns a value of the called value's type. An invoke of an interface another
// module declares runs each module type's method that implements it, and in the whole program a
// field a call stores into through a pointer parameter runs what the store gives.
//
// As the must-fail controls, each fails naming the call, the store or the value: an interface
// another module's function gives, one an interface another module declares gives, also where the
// program hands it to a third-party package, a context's Value where a context.WithValue's key has
// a type the census cannot read, a call through a field a store the census cannot place may
// write, a function's parameter the standard library passes from no list it was handed, a field of
// a standard-library type only that library writes, a pointer to a pointer to an interface
// variable handed to a third-party package, a pointer so handed that the census cannot place,
// and a conversion between type parameters a generic function hands a third-party package.
func TestAFunctionAnotherModuleGivesIsFollowedOrFailsByName(t *testing.T) {
	walk := func(name string, srcs ...string) ([]string, error) {
		prog := ssaModule(t, srcs...)
		p := prog.ImportedPackage(modulePath + "/p")
		method := prog.FuncValue(types.NewMethodSet(types.NewPointer(p.Type("server").Type())).Lookup(p.Pkg, name).Obj().(*types.Func))
		values := newFlows(prog, true, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
		var names []string
		for _, fn := range walkRoute([]*ssa.Function{method}, values.successors) {
			names = append(names, fn.String())
		}
		return names, values.err()
	}
	called := "(*" + modulePath + "/p.server).called"
	for name, want := range map[string]string{
		"once": modulePath + "/p.reached", "observes": called, "writes": called, "fires": called, "fromRegistry": called, "fromOptions": called,
		"wraps": called, "recalls": called, "recallsEach": called, "runsPlugin": modulePath + "/p.pluginRan", "fromBus": called, "fromCompose": called, "fromSets": called, "fromDial": called,
		"fromBoxes": called, "fromBoxList": called, "fromChans": called, "fromPtrs": called, "fromLits": called, "fromIfaces": called, "fromStructs": called,
		"eachHook": called, "eachNamed": called, "receives": called, "fromWriters": called, "fromAnyptrs": called, "fromConverts": called,
		"eachVisit": called, "runs": called, "makesVisitor": called, "works": "(*" + modulePath + "/p.server).take", "eachVia": called, "sortsVia": called,
		"fromRouters": called, "fromRuns": modulePath + "/p.ran", "fromRegs": called, "fromDefaults": called,
		"callsTaken": "(*" + modulePath + "/p.server).named", "callsConf": called,
		"fromArrs": called, "fromKvs": called, "fromLoads": called, "fromRanged": called, "visitsEach": called,
		"callsKeys": called, "fromRkeys": called, "fromAnykeys": called, "fromAnylists": called, "queriesList": called, "queriesVia": called,
		"queriesFilled": "(*" + modulePath + "/p.server).filled", "cancels": "", "hooks": "",
		"afterLoaded": called, "collects": modulePath + "/p.numbers$1", "fromCtxs": called, "applies": called, "waits": called,
		"firesVisited": called, "firesEach": "(*" + modulePath + "/p.server).take", "runsDefaults": called, "runsCtxs": called,
	} {
		got, err := walk(name, otherModuleSrcs...)
		if err != nil || want != "" && !slices.Contains(got, want) || want == "" && slices.Contains(got, called) {
			t.Errorf("%s must run %q and resolve every call: %v %q", name, want, err, got)
		}
	}
	got, err := walk("fromGather", otherModuleSrcs...)
	for _, name := range []string{"gathered", "copied", "fielded"} {
		if err != nil || !slices.Contains(got, "(*"+modulePath+"/p.server)."+name) {
			t.Errorf("a list a helper, a copy or an element's field writes, handed to a third-party package, must run %s: %v %q", name, err, got)
		}
	}
	if got, _ := walk("fromRegs", otherModuleSrcs...); slices.Contains(got, "(*"+modulePath+"/p.server).take") {
		t.Errorf("a call through a value of another type than a third-party function returns must hand that package nothing: %q", got)
	}
	if got, _ := walk("waits", otherModuleSrcs...); slices.Contains(got, "(*"+modulePath+"/p.server).other") {
		t.Errorf("a call of a method of a third-party value must run nothing the program hands another value of the package: %q", got)
	}
	for _, name := range []string{"queriesList", "queriesVia"} {
		if got, _ := walk(name, otherModuleSrcs...); slices.Contains(got, "(*"+modulePath+"/p.server).other") {
			t.Errorf("%s: a list handed to a third-party package must run only what the program stores into that list: %q", name, got)
		}
	}
	changed := func(add string) []string {
		srcs := slices.Clone(otherModuleSrcs)
		srcs[len(srcs)-1] += add
		return srcs
	}
	for name, c := range map[string]struct {
		why  string
		srcs []string
	}{
		"gets":           {"an interface a function of another module gives", otherModuleSrcs},
		"getsVia":        {"an interface another module declares", otherModuleSrcs},
		"fires":          {"which the census cannot place in a slot", changed("\nfunc (s *server) misplaced() { *s.at() = s.called }\n")},
		"observes":       {"which the census cannot place in a slot", changed("\nvar anyKey any = observerKey{}\n\nfunc withAny(ctx context.Context, f func()) context.Context { return context.WithValue(ctx, anyKey, f) }\n")},
		"fromBoxes":      {"an interface another module declares", changed("\nfunc (s *server) putsForeign(g other.Getter) { boxes.Put(g.Get()) }\n")},
		"eachCallback":   {"which the standard library passes", otherModuleSrcs},
		"pushes":         {"of a standard-library type", otherModuleSrcs},
		"fromAnyrefrefs": {"whose variable the census cannot name", otherModuleSrcs},
		"fromAnyrefs":    {"a pointer the census cannot place", otherModuleSrcs},
		"runsPlugin":     {"a *ssa.MultiConvert that", changed("\nfunc handsConverted[T ~string | ~[]byte, U ~string](v T) { plugins.Use(U(v)) }\n")},
	} {
		if _, err := walk(name, c.srcs...); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s must fail naming the call or the store: %v", name, err)
		} else {
			t.Logf("must-fail control %s: %v", name, err)
		}
	}
}

// TestAnInvokeRunsOnlyTheServersTypes holds the walk, in the server's whole program, to the module
// types the Dispatch command's packages declare: an invoke runs no method of a type of a package
// the command does not import, such as a test's fake clock (serverPackages). As the must-fail
// control, the same walk where the census does not hold the command runs it.
func TestAnInvokeRunsOnlyTheServersTypes(t *testing.T) {
	srcs := []string{`package p

type clock interface{ Sleep() }

type server struct{ c clock }

type wall struct{}

func (wall) Sleep() {}

func (s *server) waits() { s.c.Sleep() }
`, `package q

type fake struct{}

func (fake) Sleep() {}
`, `// path ` + serverPath + `
package main

import _ "` + modulePath + `/p"

func main() {}
`}
	walk := func(complete bool) []string {
		prog := ssaModule(t, srcs...)
		p := prog.ImportedPackage(modulePath + "/p")
		waits := prog.FuncValue(types.NewMethodSet(types.NewPointer(p.Type("server").Type())).Lookup(p.Pkg, "waits").Obj().(*types.Func))
		values := newFlows(prog, complete, func(pos token.Pos) string { return prog.Fset.Position(pos).String() })
		var names []string
		for _, fn := range walkRoute([]*ssa.Function{waits}, values.successors) {
			names = append(names, fn.String())
		}
		return names
	}
	fake := "(" + modulePath + "/q.fake).Sleep"
	if got := walk(true); slices.Contains(got, fake) || !slices.Contains(got, "("+modulePath+"/p.wall).Sleep") {
		t.Errorf("an invoke in the server's program must run its own types' methods alone: %q", got)
	}
	if got := walk(false); !slices.Contains(got, fake) {
		t.Errorf("an invoke where the census does not hold the server's program must run every module type's method: %q", got)
	} else {
		t.Logf("must-fail control the program not held: %q", got)
	}
}

// TestASprintfReadsEachArgumentItsVerbsIndex holds the renderer to fmt.Sprintf's explicit argument
// indexes, as accessrule.PersonSeesProjectSQL writes its rule: each %[n]s is the text of argument
// n, so the statement a module function gives through one parses and reads the tables it names.
// As the must-fail control, a format with no index reads its arguments in order.
func TestASprintfReadsEachArgumentItsVerbsIndex(t *testing.T) {
	const src = `package p

import "fmt"

func sees(person, alias string) string {
	return fmt.Sprintf("(%[2]s.owner = %[1]s or exists (select 1 from project_access listed where listed.project_key = %[2]s.key and listed.principal = %[1]s))", person, alias)
}

func read() string {
	return "select p.key from projects p where " + sees("$1", "p")
}
`
	const want = "select p.key from projects p where (p.owner = $1 or exists (select 1 from project_access listed where listed.project_key = p.key and listed.principal = $1))"
	var got []string
	for _, s := range functionStatements(t, src, "read") {
		got = append(got, strings.Split(s.variants, variantSep)...)
		if strings.Join(strings.Fields(s.text), " ") == want {
			got = append(got, s.text)
		}
	}
	if !slices.Contains(got, want) {
		t.Errorf("a Sprintf's indexed verbs must read their arguments: %q", got)
	}
	if text := sprintfText("%s.%[1]s %s", []string{"a", "b"}); text != "a.a b" {
		t.Errorf("a verb after an index must read the argument after it: %q", text)
	}
	if text := sprintfText("%s %s %%", []string{"a", "b"}); text != "a b %" {
		t.Errorf("a format with no index must read its arguments in order: %q", text)
	}
}

// TestACallNothingRunsPassesNoText holds the parameter rule to the calls that can run: a call
// written in a function nothing in the module calls or names passes no text the census cannot
// read, so the statement reads the texts the live calls pass, also where the call it makes passes
// its parameter on through a live function. As the must-fail control, the same function named as
// a value can run, and its call passes a text the census cannot read.
func TestACallNothingRunsPassesNoText(t *testing.T) {
	const src = `package p

func reads(table string) string { return "select 1 from " + table }

func live() string { return reads("issues") }

type server struct{}

func (server) route() string { return live() }

func dead(table string) string { return reads(table) }
`
	read := func(src string) (bool, []string) {
		for _, s := range functionStatements(t, src, "reads") {
			if strings.Contains(s.text, "select 1 from") {
				return readsUnreadTable(s), strings.Split(s.variants, variantSep)
			}
		}
		t.Fatal("no statement in reads")
		return false, nil
	}
	const through = `package p

func reads(table string) string { return "select 1 from " + table }

func pass(table string) string { return reads(table) }

func live() string { return pass("issues") }

type server struct{}

func (server) route() string { return live() }

func dead(table string) string { return pass(table) }
`
	for name, src := range map[string]string{"direct": src, "through a live function": through} {
		if unread, variants := read(src); unread || !slices.Contains(variants, "select 1 from issues") {
			t.Errorf("%s: a call in a function nothing runs must pass no text: unread %v, %q", name, unread, variants)
		}
	}
	if unread, variants := read(src + "\nvar kept = dead\n"); !unread {
		t.Errorf("a call in a function named as a value must pass its parameter: %q", variants)
	} else {
		t.Logf("must-fail control a caller named as a value: %q", variants)
	}
}

// TestTheCensusLoadsTheServersFiles holds the census's load (serverLoad) to the files of the
// program the harness runs: a file only the server's tags build (serverTags) and one only linux
// builds are loaded, and one linux leaves out is not, whatever platform the census runs on. As the
// must-fail control, the same module loaded without the tags, for the platform the environment
// names, loads the other files.
func TestTheCensusLoadsTheServersFiles(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":              "module " + modulePath + "\n\ngo 1.21\n",
		"p/p.go":              "package p\n\nvar Hook func()\n",
		"p/hook_testhooks.go": "//go:build " + serverTags + "\n\npackage p\n\nfunc init() { Hook = func() {} }\n",
		"p/os_linux.go":       "package p\n\nconst OS = \"linux\"\n",
		"p/os_other.go":       "//go:build !linux\n\npackage p\n\nconst OS = \"other\"\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOOS", "windows")
	loaded := func(cfg routegraph.LoadConfig) []string {
		prog, err := routegraph.Load(cfg, "./...")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, p := range prog.Packages {
			for _, file := range p.CompiledGoFiles {
				names = append(names, filepath.Base(file))
			}
		}
		slices.Sort(names)
		return names
	}
	var errs strings.Builder
	if got, want := loaded(serverLoad(dir, &errs)), []string{"hook_testhooks.go", "os_linux.go", "p.go"}; !slices.Equal(got, want) || errs.Len() > 0 {
		t.Errorf("the census must load the files the server's tags and linux build: %q, want %q: %s", got, want, errs.String())
	}
	if got := loaded(routegraph.LoadConfig{Dir: dir, Errors: &errs}); slices.Contains(got, "hook_testhooks.go") || !slices.Contains(got, "os_other.go") {
		t.Errorf("check of the test, a load without the tags for windows: %q", got)
	} else {
		t.Logf("must-fail control a load without the tags for windows: %q", got)
	}
}
