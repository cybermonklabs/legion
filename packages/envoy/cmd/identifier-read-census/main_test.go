package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

// TestRebuildDriftFailsByName holds each hand rebuild to the statement it was made from: the
// statement passes, however its whitespace runs, and a change to the source that renders it fails
// the census naming its position.
func TestRebuildDriftFailsByName(t *testing.T) {
	for pos, r := range rebuilds {
		if err := r.drift(statement{pos: pos, text: "\n\t" + strings.ReplaceAll(r.template, " ", "\n\t\t") + "\n"}); err != nil {
			t.Errorf("the statement the rebuild at %s was made from must pass: %v", pos, err)
		}
	}
	const pos = "internal/dispatch/refs/item_blocks.go:1271"
	r, ok := rebuilds[pos]
	if !ok {
		t.Fatalf("no rebuild at %s", pos)
	}
	changed := strings.Replace(r.template, "do nothing", "do update set kind = excluded.kind", 1)
	if err := r.drift(statement{pos: pos, text: changed}); err == nil || !strings.Contains(err.Error(), pos) {
		t.Errorf("a changed statement must fail naming %s: %v", pos, err)
	} else {
		t.Logf("must-fail control a changed source: %v", err)
	}
}

// prefixStatementsAtB is each statement of refs/prefix.go the census reads by hand, by its position,
// as the census renders it at the tested main the census file was taken at (222d669e).
var prefixStatementsAtB = map[string]string{
	"internal/dispatch/refs/prefix.go:288": `and item.artifact_id = (select id from artifacts where ref_key = ⟨args.param(scope.Document)⟩)`,
	"internal/dispatch/refs/prefix.go:291": `select item.id::text, item.issue_key, coalesce(issue.project_key, doc.project_key, ''), coalesce(doc.slug, ''), item.⟨column⟩, ⟨ItemKind(kind).postMarkColumns("item")⟩ from ⟨table⟩ item left join issues issue on issue.key = item.issue_key left join artifacts doc on doc.id = item.artifact_id where item.id >= ⟨low⟩::uuid and item.id <= ⟨high⟩::uuid⟨scoped⟩⟨visible⟩ order by item.id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
	"internal/dispatch/refs/prefix.go:335": `select m.id, m.issue_key, m.body, ⟨ItemMessage.postMarkColumns("m")⟩ from messages m where m.id >= ⟨args.param(lower)⟩::uuid and m.id <= ⟨args.param(upper)⟩::uuid`,
	"internal/dispatch/refs/prefix.go:341": `(select message_issue.project_key from issues message_issue where message_issue.key = m.issue_key)`,
	"internal/dispatch/refs/prefix.go:345": `, up as ( select c.id as candidate, m.id as node, m.target, m.in_reply_to from candidates c join messages m on m.id = c.id where c.issue_key is null union all select u.candidate, m.id, m.target, m.in_reply_to from up u join messages m on m.id = u.in_reply_to ), root as (select candidate, node, target from up where in_reply_to is null), thread as ( select candidate, node from root union all select t.candidate, m.id from thread t join messages m on m.in_reply_to = t.node )`,
	"internal/dispatch/refs/prefix.go:360": `coalesce((select r.target from root r where r.candidate = c.id) = ⟨args.param("session:" + viewer.Session)⟩, false) or exists ( select 1 from thread t join messages m on m.id = t.node where t.candidate = c.id and m.author->>'kind' = 'session' and m.author->>'id' = ⟨args.param(viewer.Session)⟩ )`,
	"internal/dispatch/refs/prefix.go:366": `with recursive candidates as (⟨candidates⟩)⟨threads⟩ select c.id::text, c.issue_key, coalesce(i.project_key, ''), c.body, c.edited_at, c.deleted_at, c.deleted_by, ⟨inConversation⟩ from candidates c left join issues i on i.key = c.issue_key order by c.id`,
	"internal/dispatch/refs/prefix.go:450": `select ⟨documentColumns("a")⟩, a.name from artifacts a where a.id >= ⟨low⟩::uuid and a.id <= ⟨high⟩::uuid⟨scoped⟩⟨visible⟩ order by a.id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
	"internal/dispatch/refs/prefix.go:506": `select t.block_id, t.text, ⟨documentColumns("a")⟩ from artifacts a cross join lateral ( select distinct on (b.block_id) b.block_id, b.text from document_block_texts b where b.artifact_id = a.id and b.version <= ⟨version⟩ and starts_with(lower(b.block_id), ⟨written⟩) order by b.block_id, b.version desc ) t where a.ref_key = ⟨document⟩ and t.text is not null and exists (select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = ⟨version⟩)⟨visible⟩ order by t.block_id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
	"internal/dispatch/refs/prefix.go:520": `select d.block_id, d.excerpt, ⟨documentColumns("a")⟩ from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = ⟨document⟩ and starts_with(lower(d.block_id), ⟨written⟩)⟨visible⟩ order by d.block_id limit ⟨strconv.Itoa(prefixCandidateLimit)⟩`,
	"internal/dispatch/refs/prefix.go:627": `coalesce((select item_issue.project_key from issues item_issue where item_issue.key = item.issue_key), (select item_document.project_key from artifacts item_document where item_document.id = item.artifact_id))`,
}

// TestPrefixRebuildsSitAtBsStatements holds the rebuilds of refs/prefix.go to the statements B
// renders there: each has a rebuild at its position made from its text, and no rebuild of the file
// sits where B renders none. The census drifts only where a statement lands on a rebuild's
// position, so a statement that moves elsewhere would leave its rebuild unused and be read by the
// classifier instead.
func TestPrefixRebuildsSitAtBsStatements(t *testing.T) {
	const file = "internal/dispatch/refs/prefix.go:"
	for pos, text := range prefixStatementsAtB {
		r, ok := rebuilds[pos]
		if !ok {
			t.Errorf("B renders a statement at %s and no rebuild sits there", pos)
			continue
		}
		if err := r.drift(statement{pos: pos, text: text}); err != nil {
			t.Error(err)
		}
	}
	for pos := range rebuilds {
		if _, rendered := prefixStatementsAtB[pos]; strings.HasPrefix(pos, file) && !rendered {
			t.Errorf("the rebuild at %s sits where B renders no statement", pos)
		}
	}
}

// TestClassifyBindsOnlyValuesTheClosureSelects holds the classifier to the walk rule: a column of a
// common table expression binds a key only where each arm copies it from a read the closure keys,
// a recursive arm's own step included, and a scalar subquery only where its own read is keyed. A
// copy from a read the census holds whole, a computed column, and a subquery over an unkeyed read
// bind nothing, and leave the site whole.
func TestClassifyBindsOnlyValuesTheClosureSelects(t *testing.T) {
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
		for _, s := range classifyTree("t.go:1", tree, columns) {
			if s.Table == table {
				out = append(out, s.Rule)
			}
		}
		if len(out) == 0 {
			t.Fatalf("no site of %s in %q", table, sql)
		}
		return out
	}
	keyed := func(t *testing.T, what, sql, table string) {
		t.Helper()
		if got := rules(t, sql, table); slices.Contains(got, "whole") || !slices.Contains(got, "keyed") {
			t.Errorf("%s must read %s keyed: %v", what, table, got)
		}
	}
	whole := func(t *testing.T, what, sql, table string) {
		t.Helper()
		if got := rules(t, sql, table); slices.Contains(got, "keyed") {
			t.Errorf("%s must leave %s whole: %v", what, table, got)
		} else {
			t.Logf("must-fail control %s: %s read %v", what, table, got)
		}
	}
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
	} {
		tree := parseText(c.sql)
		if tree == nil {
			t.Errorf("%s: %q does not parse, read as %q and %q", c.what, c.sql, unreadParts(c.sql, false), unreadParts(c.sql, true))
			continue
		}
		var got []string
		for _, s := range classifyTree("t.go:1", tree, columns) {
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
