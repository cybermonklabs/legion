package textcheck

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// plantStore writes source as internal/store/planted.go under a new root, a module (example) whose
// one main package imports internal/store, so the walk reads the file (claimwalk's package doc: the
// packages a main package reaches), and is the root and the file's path.
func plantStore(t *testing.T, source string) (string, string) {
	t.Helper()
	root := t.TempDir()
	plantFile(t, root, "go.mod", "module example\n")
	plantFile(t, root, filepath.Join("cmd", "planted", "main.go"), "package main\n\nimport _ \"example/internal/store\"\n\nfunc main() {}\n")
	path := filepath.Join("internal", "store", "planted.go")
	plantFile(t, root, path, source)
	return root, filepath.Join(root, path)
}

// plantFile writes content as the file name under root, making its directories.
func plantFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// plantedAt is the path:line of the first line of source, planted at path, that holds marker.
func plantedAt(t *testing.T, source, path, marker string) string {
	t.Helper()
	at := strings.Index(source, marker)
	if at < 0 {
		t.Fatalf("the planted source holds no %q", marker)
	}
	return path + ":" + strconv.Itoa(strings.Count(source[:at], "\n")+1)
}

// The common value-set rule reads initializers, zero values, assignments, +=, multiple assignments,
// local multi-result calls, named results and explicit or bare returns. Branches, switches,
// closures and deferred closures contribute alternatives without control-flow analysis.
//
// Repeated reads in one evaluation share a value (twice, keptTables); reads through an alias's
// initializer choose independently (throughLocal, mixed). mixed requires the actual project-then-
// issue query as well as the conservative extra combinations. A closure-written variable chooses
// at each read (closureTwice).
//
// Locals that every assignment gives values together take one statement's values in one
// evaluation (paired: two texts, not four). A local also assigned alone (unpaired), a pair read
// once inside an alias's value built before a later assignment (pairedBefore, whose actual
// token-then-issue text must be listed), a pair a closure assigns (pairedInClosure) and a pair
// whose names a block shadows (pairedShadow) all still choose each read alone.
//
// Finite ranges read literal elements, appended elements, helper returns and caller arguments:
// tables, finiteTables, assembled, carried, clearHolders, callsRangedOver, rangedBeside,
// rangedUpdate and looped. A statement lists only its texts that read claims, and only after every
// text is fully read: finiteTables, renamed, carried and clearHolders drop their texts of other
// tables. clearIssue, clearChange, carriedPlan and clearRows callers must produce
// no claims statements after all their finite inputs are read. The clearRows shape includes
// declared-string parameters, typed methods, receiver binding and string conversions, matching
// clearIssueBy.relatedRows. renamed and fieldRead read struct-literal fields. byType and
// byIssueType each resolve read from the receiver's declared type, tokenReader's and issueReader's.
//
// Known numeric and boolean values may remain placeholders (limited, present, rangeIndex).
// Every readable clause function is expanded, even when its returns contain no table name:
// clearClaimsOfTree reads its finite predicates, and broadened must list both the bounded query
// and the query with "or true". Unknown suffixes are refusal controls in
// TestTheClaimsWalkRefusesUnknownPartsInListedSQL. Shadowed address-taken variables do not poison
// another variable of the same name (shadowed). SQL's '{}' is a literal, not an unread placeholder.
//
// strings.Join reads the sequence each reading takes of its collection: joinedParts lists the
// whole-table text and the text one branch's append bounds, never the bounded one alone, and
// joinedLiteral the one text its literal joins. strings.ReplaceAll gives the text Go computes
// (quotedOnce). A builder whose arguments the walk knows is run as Go runs it where the rule of
// every value cannot read it (built): heldClause ranges over a package-level list of struct
// literals and appends under a condition, as record's pauseFreeClause does. heldFree and
// standsAtStep state their defined string type; standsAtStep fills a slice by index from an
// append of two package-level lists, as record's issueStandsAtStepSQL does. Their text is listed.
// fragment function that calls itself is run to its one text where its count is a literal
// (nestedThrice); TestTheClaimsWalkFailsWhereItCannotRead holds the count the walk does not know.
// A value-receiver method of a declared string type called on one of its constants takes that
// constant as its receiver and gives the one text it selects (matchedByKey, matchedByTree), as
// record's clearedIssue.relatedRows() does; on a receiver the walk does not know, or one a function
// writes, the send fails (TestTheClaimsWalkRefusesUnknownPartsInListedSQL).
func TestTheClaimsWalkReadsEveryValueALocalIsGiven(t *testing.T) {
	t.Parallel()
	root, _ := plantStore(t, `package store

import (
	"fmt"
	"strings"

	"example/fragment"
)

const selection = fragment.Selection
const alias = selection

type querier interface {
	Query(any, string, ...any) (any, error)
	Exec(any, string, ...any) (any, error)
}

type process interface{ Exec(string, []string, []string) error }

func processExec(p process, path string, args, env []string) {
	p.Exec(path, append([]string{path}, args...), env)
	p.Exec(path, args, env)
}

func ofIssues(ctx any, tx querier, issues []string) {
	ofIssues := ""
	if len(issues) > 0 {
		ofIssues = " and c.issue = any($2::text[])"
	}
	tx.Query(ctx, "select 1 from claims c where c.project = $1"+ofIssues)
}

func grown(ctx any, tx querier, live bool) {
	q := "select token from claims where project = $1"
	if live {
		q += " and state <> 'retired'"
	}
	tx.Query(ctx, q)
}

func rewritten(ctx any, tx querier, live, ordered bool) {
	q := "select token from claims where project = $1"
	if live {
		q = "select token from claims where project = $1 and state <> 'retired'"
	}
	if ordered {
		q = q + " order by token"
	}
	tx.Query(ctx, q)
}

func twice(ctx any, tx querier, second bool) {
	issue := "$1"
	if second {
		issue = "$2"
	}
	tx.Query(ctx, "select 1 from claims a join claims b on b.issue = "+issue+" where a.issue = "+issue)
}

func throughLocal(ctx any, tx querier, second bool) {
	issue := "$1"
	if second {
		issue = "$2"
	}
	where := "a.issue = " + issue
	tx.Query(ctx, "select 1 from claims a where a.tree = "+issue+" and "+where)
}

func liveClause(live bool) string {
	where := "project = $1"
	if live {
		where += " and state <> 'retired'"
	}
	return "select token from claims where " + where
}

func throughFragment(ctx any, tx querier, live bool) {
	tx.Query(ctx, liveClause(live)+" order by token")
}

func helper(ctx any, tx querier, filter string, locked bool) {
	q := "select token from claims where " + filter
	if locked {
		q += " for update"
	}
	tx.Query(ctx, q)
}

func throughHelper(ctx any, tx querier, one bool) {
	filter := "token = $1"
	if one {
		filter = "issue = $1"
	}
	helper(ctx, tx, filter, one)
}

func unassigned(ctx any, tx querier, issue string) {
	sel := "select c.token from claims c"
	var where string
	if issue != "" {
		where = " where c.issue = $1"
	}
	tx.Query(ctx, sel+where)
}

func inClosure(ctx any, tx querier, issue bool) {
	read := func() (where string) {
		if issue {
			where = " where c.issue = $1"
		}
		tx.Query(ctx, "select c.token from claims c"+where)
		return where
	}
	read()
}

func liveFilter(ctx any, tx querier, filter string, live bool) {
	if live {
		filter += " and not c.retired"
	}
	tx.Query(ctx, "select c.token from claims c where "+filter)
}

func throughLiveFilter(ctx any, tx querier, live bool) {
	liveFilter(ctx, tx, "c.issue = $1", live)
}

func claimsOf(live bool) string {
	if live {
		return "select token from claims where not retired"
	}
	return "select token from claims where true"
}

func throughReturns(ctx any, tx querier, live bool) {
	tx.Query(ctx, claimsOf(live)+" order by token")
}

type claimsReader struct{}

func (c claimsReader) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select token from claims where "+filter)
}

func (c claimsReader) byToken(ctx any, tx querier) {
	c.read(ctx, tx, "token = $1")
}

type otherReader struct{}

func (o otherReader) read(ctx any, tx querier, filter string) {}

func emptyArray(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where tags = '{}'")
}

func names(selection string) {}

func definitions(ctx any, tx querier) {
	type selection string
	var _ selection
	type row struct{ selection string }
	_ = row{selection: ""}
	_ = row{}.selection
selection:
	for selection := range []string{} {
		break selection
	}
	func() { tx.Query(ctx, alias) }()
}

func named(byIssue bool) (clause string) {
	if byIssue {
		return " where issue = (select issue from claims where token = $1)"
	}
	return
}

func throughNamed(ctx any, tx querier, byIssue bool) {
	tx.Query(ctx, "select token from claims"+named(byIssue))
}

func deferredClause(all bool) (clause string) {
	defer func() {
		if all {
			clause = ""
		}
	}()
	return " where issue = (select issue from claims where token = $1)"
}

func throughDeferred(ctx any, tx querier, all bool) {
	tx.Query(ctx, "select token from claims"+deferredClause(all))
}

func clauseOf(byIssue bool) (string, error) {
	if byIssue {
		return " where issue = $1", nil
	}
	return "", nil
}

func multiple(ctx any, tx querier, byIssue bool) {
	where, err := clauseOf(byIssue)
	_ = err
	tx.Query(ctx, "select token from claims"+where)
}

func namedClauseOf(byIssue bool) (clause string, err error) {
	if byIssue {
		clause = " where issue = $1"
	}
	return
}

func namedMultiple(ctx any, tx querier, byIssue bool) {
	clause, _ := namedClauseOf(byIssue)
	tx.Query(ctx, "select token from claims"+clause)
}

func claimQuery() (string, []any) {
	return "select role from claims where token = $1", nil
}

func lost(ctx any, t querier) {
	q, args := claimQuery()
	t.Query(ctx, q, args...)
}

func parts(byIssue bool) (string, string) {
	where := ""
	if byIssue {
		where = " where issue = $1"
	}
	return "token", where
}

func selectOf(what, where string) string {
	return "select " + what + " from claims" + where
}

func forwarded(ctx any, tx querier, byIssue bool) {
	tx.Query(ctx, selectOf(parts(byIssue)))
}

func swapped(ctx any, tx querier, kind int) {
	what, where := "token", ""
	switch kind {
	case 1:
		what, where = "issue", " where token = $1"
	case 2:
		where = " where issue = $1"
	}
	tx.Query(ctx, "select "+what+" from claims"+where)
}

func inDefer(ctx any, tx querier) {
	where := " where token = $1"
	defer func() { where = "" }()
	tx.Query(ctx, "select token from claims"+where)
}

func switchedType(ctx any, tx querier, byToken bool) {
	var v any = ""
	if byToken {
		v = " where token = $1"
	}
	switch where := v.(type) {
	case string:
		tx.Query(ctx, "select token from claims"+where)
	}
}

func asserted(ctx any, tx querier) {
	var v any = " where token = $1"
	where, ok := v.(string)
	_ = ok
	tx.Query(ctx, "select token from claims"+where)
}

func present(ctx any, tx querier, clauses map[string]string) {
	_, ok := clauses["token"]
	tx.Query(ctx, fmt.Sprintf("select tree from claims where %v", ok))
}

func tables(ctx any, tx querier) {
	for _, table := range []string{"parked", "kept"} {
		tx.Exec(ctx, "delete from "+table+" using claims holder where holder.token = $1")
	}
}

func repeated(ctx any, tx querier) {
	const (
		column = " where token = $1"
		again
	)
	tx.Query(ctx, "select generation from claims"+again)
}

type sqlClause string

func declaredType(ctx any, tx querier, byToken bool) {
	var where sqlClause
	if byToken {
		where = " where token = $1"
	}
	tx.Query(ctx, fmt.Sprintf("select token from claims%s", where))
}

func limited(ctx any, tx querier, limit int, capped bool) {
	if capped {
		limit = 10
	}
	tx.Query(ctx, fmt.Sprintf("select token from claims where true limit %d", limit))
}

func shadowed(ctx any, tx querier, scan func(...any) error) {
	{
		where := " where token = $1"
		tx.Query(ctx, "select issue from claims"+where)
	}
	var where *bool
	_ = scan(&where)
}

func mixed(ctx any, tx querier) {
	where := " where project = $1"
	first := "select token from claims" + where
	where = " where issue = $1"
	tx.Query(ctx, first+" union select token from claims"+where)
}

func finiteTables(ctx any, tx querier) {
	for _, table := range []string{"claims", "outbox"} {
		tx.Query(ctx, "select token from "+table+" where token = $1")
	}
}

func assembled(ctx any, tx querier) {
	from := "select token from "
	tx.Query(ctx, from+"claims where token = $1")
}

func renamed(ctx any, tx querier) {
	for _, read := range []struct {
		table string
		sql   string
	}{
		{"outbox", "select id from outbox where issue = $1"},
		{"claims", "select token from claims where issue = $1"},
	} {
		tx.Query(ctx, read.sql)
	}
}

type queries struct{ read string }

func fieldRead(ctx any, tx querier) {
	q := queries{read: "select token from claims where token = $1"}
	tx.Query(ctx, q.read)
}

func carried(ctx any, tx querier, keep bool) {
	tasks := "insert into plan_tasks select * from plan_tasks where issue = $1"
	var names []string
	if keep {
		tasks = "insert into plan_tasks select * from plan_tasks where issue = $1 and kept"
		names = []string{"insert into plan_branches select b.* from plan_branches b join claims c on c.token = b.claim where c.issue = $1"}
	}
	for _, statement := range append([]string{"insert into issue_plans select * from issue_plans where issue = $1", tasks}, names...) {
		tx.Exec(ctx, statement)
	}
}

func carriedPlan(ctx any, tx querier, keep bool) {
	tasks := "insert into plan_tasks select * from plan_tasks where issue = $1"
	var names []string
	if keep {
		names = []string{"insert into plan_branches select * from plan_branches where issue = $1"}
	}
	for _, statement := range append([]string{"insert into issue_plans select * from issue_plans where issue = $1", tasks}, names...) {
		tx.Exec(ctx, statement)
	}
}

func clearClauses(where, phases string) []string {
	return []string{
		"update pull_requests set head_run = null where " + where,
		"delete from phases where " + phases + " and step <> (select max(step) from phases where " + phases + ")",
	}
}

func runClear(ctx any, tx querier, statements []string, key string) {
	for _, statement := range statements {
		tx.Exec(ctx, statement, key)
	}
}

func clearOf(ctx any, tx querier, where, key string) {
	statements := append(clearClauses(where, where), "delete from design_news_told where "+where)
	runClear(ctx, tx, statements, key)
}

const clearedIssue = "issue = $1"

func clearIssue(ctx any, tx querier, key string) {
	clearOf(ctx, tx, clearedIssue, key)
}

type role string

const roleArchitect role = "architect"

func clearChange(ctx any, tx querier, key string) {
	phases := clearedIssue + " and role <> '" + string(roleArchitect) + "'"
	runClear(ctx, tx, clearClauses(clearedIssue, phases), key)
}

func clearHolders(ctx any, tx querier, key string) {
	runClear(ctx, tx, append(clearClauses(clearedIssue, clearedIssue), "delete from claims where issue = $1"), key)
}

func rangedOver(ctx any, tx querier, wheres []string) {
	for _, where := range wheres {
		tx.Query(ctx, "select token from claims"+where)
	}
}

func callsRangedOver(ctx any, tx querier) {
	rangedOver(ctx, tx, []string{"", " where token = $1"})
}

func rangedBeside(ctx any, tx querier) {
	where := " where token = $1"
	for _, where = range []string{""} {
	}
	tx.Query(ctx, "select token from claims"+where)
}

func rangedUpdate(ctx any, tx querier) {
	for _, q := range []string{"update claims set state = 'x' where token = $1"} {
		tx.Exec(ctx, q)
	}
}

func keptTables(ctx any, tx querier) {
	for _, table := range []string{"parked", "kept"} {
		tx.Exec(ctx, "delete from "+table+" using claims holder where "+table+".held_by_claim = holder.token")
	}
}

func rangeIndex(ctx any, tx querier) {
	for i := range []string{"a", "b"} {
		tx.Query(ctx, fmt.Sprintf("select token from claims where position = %d", i))
	}
}

type tokenReader struct{}

func (k tokenReader) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select token from claims where "+filter)
}

type issueReader struct{}

func (i issueReader) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select issue from claims where "+filter)
}

func byType(ctx any, tx querier, k tokenReader) {
	k.read(ctx, tx, "token = $1")
}

func byIssueType(ctx any, tx querier, i issueReader) {
	i.read(ctx, tx, "issue = $1")
}

type clearBy string

const (
	clearByKey  clearBy = "key"
	clearByTree clearBy = "tree"
)

func (by clearBy) rows() string {
	if by == clearByKey {
		return "issue = $1"
	}
	return "issue in (select key from issues where " + string(by) + " = $1)"
}

func clearRows(ctx any, tx querier, by clearBy, key string) {
	where := by.rows()
	runClear(ctx, tx, append(clearClauses(where, where), "delete from told where "+where), key)
}

func clearRowsOfIssue(ctx any, tx querier, key string) { clearRows(ctx, tx, clearByKey, key) }

func clearRowsOfTree(ctx any, tx querier, key string) { clearRows(ctx, tx, clearByTree, key) }

func clearClaimsBy(ctx any, tx querier, by clearBy, key string) {
	tx.Exec(ctx, "delete from claims where "+by.rows(), key)
}

func clearClaimsOfTree(ctx any, tx querier, key string) { clearClaimsBy(ctx, tx, clearByTree, key) }

func closureTwice(ctx any, tx querier) {
	where := " where token = $1"
	reset := func() { where = " where issue = $1" }
	reset()
	tx.Query(ctx, "select token from claims"+where+" union select token from claims"+where)
}

func paired(ctx any, tx querier, byIssue bool) {
	column, where := "token", " where token = $1"
	if byIssue {
		column, where = "issue", " where issue = $1"
	}
	tx.Query(ctx, "select "+column+" from claims"+where)
}

func unpaired(ctx any, tx querier, byIssue, byProject bool) {
	column, where := "token", " where token = $1"
	if byIssue {
		column, where = "issue", " where issue = $1"
	}
	if byProject {
		where = " where project = $1"
	}
	tx.Query(ctx, "select "+column+" from claims"+where)
}

func pairedBefore(ctx any, tx querier) {
	column, where := "token", " where token = $1"
	first := "select " + column + " from claims"
	column, where = "issue", " where issue = $1"
	tx.Query(ctx, first+where)
}

func pairedInClosure(ctx any, tx querier) {
	column, where := "token", " where token = $1"
	reset := func() { column, where = "issue", " where issue = $1" }
	reset()
	tx.Query(ctx, "select "+column+" from claims"+where)
}

func pairedShadow(ctx any, tx querier, byIssue bool) {
	column, where := "token", " where token = $1"
	if byIssue {
		column, where := "issue", " where issue = $1"
		_, _ = column, where
	}
	tx.Query(ctx, "select "+column+" from claims"+where)
}

func optionalBroadening(all bool) string {
	if all {
		return " or true"
	}
	return ""
}

func broadened(ctx any, tx querier, all bool) {
	tx.Query(ctx, "select token from claims where token = $1"+optionalBroadening(all))
}

func joinedParts(ctx any, tx querier, filtered bool) {
	parts := []string{"select token from claims"}
	if filtered {
		parts = append(parts, "where token = $1")
	}
	tx.Query(ctx, strings.Join(parts, " "))
}

func joinedLiteral(ctx any, tx querier) {
	tx.Query(ctx, strings.Join([]string{"select issue", "from claims"}, " "))
}

type heldKind struct{ kind, op string }

var heldKinds = []heldKind{{kind: "notice"}, {kind: "supervise", op: "start"}, {kind: "it's"}}

func heldClause(holds []heldKind) string {
	var kinds, shapes []string
	for _, hold := range holds {
		if hold.op == "" {
			kinds = append(kinds, sqlQuoted(hold.kind))
			continue
		}
		shapes = append(shapes, "(kind = "+sqlQuoted(hold.kind)+" and op = "+sqlQuoted(hold.op)+")")
	}
	held := append([]string{"kind in (" + strings.Join(kinds, ", ") + ")"}, shapes...)
	return "not (" + strings.Join(held, " or ") + ")"
}

func sqlQuoted(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

type builtSQL string

var heldFree = builtSQL(heldClause(heldKinds))

type walkStep string

var stepOrder = []walkStep{"plan", "review"}

var walkSteps = append([]walkStep{"step"}, stepOrder...)

var standsAtStep = builtSQL(func() string {
	steps := make([]string, len(walkSteps))
	for i, p := range walkSteps {
		steps[i] = sqlQuoted(string(p))
	}
	return "phase in (" + strings.Join(steps, ", ") + ")"
}())

func built(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where "+string(heldFree)+" and "+string(standsAtStep))
}

func quotedOnce(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where role = "+sqlQuoted("reviewer's"))
}

func nested(n int) string {
	if n > 0 {
		return nested(n-1) + " and true"
	}
	return "select token from claims where true"
}

func nestedThrice(ctx any, tx querier) {
	tx.Query(ctx, nested(3))
}

type scopeBy string

const (
	scopeByKey  scopeBy = "key"
	scopeByTree scopeBy = "tree"
)

func (by scopeBy) match() string {
	if by == scopeByKey {
		return "issue = $1"
	}
	return "issue in (select key from issues where " + string(by) + " = $1)"
}

func matchedByKey(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where "+scopeByKey.match())
}

func matchedByTree(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where "+scopeByTree.match())
}

func looped(ctx any, tx querier) {
	local := selection
	tx.Query(ctx, local)
	for _, sql := range []string{local} {
		tx.Query(ctx, sql)
	}
}
`)
	dir := filepath.Join(root, "fragment")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fragment.go"), []byte(
		"package fragment\nconst Selection = \"select token from claims where true\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := claimwalk.Walk(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	const emptyArray = "select token from claims where tags = '{}'"
	want := map[string][]string{
		"internal/store ofIssues 1": {
			"select 1 from claims c where c.project = $1",
			"select 1 from claims c where c.project = $1 and c.issue = any($2::text[])",
		},
		"internal/store grown 1": {
			"select token from claims where project = $1",
			"select token from claims where project = $1 and state <> 'retired'",
		},
		"internal/store rewritten 1": {
			"select token from claims where project = $1",
			"select token from claims where project = $1 and state <> 'retired'",
			"select token from claims where project = $1 and state <> 'retired' order by token",
			"select token from claims where project = $1 order by token",
		},
		"internal/store twice 1": {
			"select 1 from claims a join claims b on b.issue = $1 where a.issue = $1",
			"select 1 from claims a join claims b on b.issue = $2 where a.issue = $2",
		},
		"internal/store throughLocal 1": {
			"select 1 from claims a where a.tree = $1 and a.issue = $1",
			"select 1 from claims a where a.tree = $1 and a.issue = $2",
			"select 1 from claims a where a.tree = $2 and a.issue = $1",
			"select 1 from claims a where a.tree = $2 and a.issue = $2",
		},
		"internal/store throughFragment 1": {
			"select token from claims where project = $1 and state <> 'retired' order by token",
			"select token from claims where project = $1 order by token",
		},
		"internal/store throughHelper 1": {
			"select token from claims where issue = $1",
			"select token from claims where issue = $1 for update",
			"select token from claims where token = $1",
			"select token from claims where token = $1 for update",
		},
		"internal/store unassigned 1": {
			"select c.token from claims c",
			"select c.token from claims c where c.issue = $1",
		},
		"internal/store inClosure 1": {
			"select c.token from claims c",
			"select c.token from claims c where c.issue = $1",
		},
		"internal/store throughLiveFilter 1": {
			"select c.token from claims c where c.issue = $1",
			"select c.token from claims c where c.issue = $1 and not c.retired",
		},
		"internal/store throughReturns 1": {
			"select token from claims where not retired order by token",
			"select token from claims where true order by token",
		},
		"internal/store claimsReader.byToken 1": {"select token from claims where token = $1"},
		"internal/store emptyArray 1":           {emptyArray},
		"internal/store definitions 1":          {"select token from claims where true"},
		"internal/store throughNamed 1": {
			"select token from claims",
			"select token from claims where issue = (select issue from claims where token = $1)",
		},
		"internal/store throughDeferred 1": {
			"select token from claims",
			"select token from claims where issue = (select issue from claims where token = $1)",
		},
		"internal/store multiple 1": {
			"select token from claims",
			"select token from claims where issue = $1",
		},
		"internal/store namedMultiple 1": {
			"select token from claims",
			"select token from claims where issue = $1",
		},
		"internal/store lost 1": {"select role from claims where token = $1"},
		"internal/store forwarded 1": {
			"select token from claims",
			"select token from claims where issue = $1",
		},
		"internal/store swapped 1": {
			"select issue from claims",
			"select issue from claims where issue = $1",
			"select issue from claims where token = $1",
			"select token from claims",
			"select token from claims where issue = $1",
			"select token from claims where token = $1",
		},
		"internal/store inDefer 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store switchedType 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store asserted 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store present 1": {"select tree from claims where {ok}"},
		"internal/store tables 1": {
			"delete from kept using claims holder where holder.token = $1",
			"delete from parked using claims holder where holder.token = $1",
		},
		"internal/store repeated 1": {"select generation from claims where token = $1"},
		"internal/store declaredType 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store limited 1": {
			"select token from claims where true limit 10",
			"select token from claims where true limit {limit}",
		},
		"internal/store shadowed 1": {"select issue from claims where token = $1"},
		"internal/store mixed 1": {
			"select token from claims where issue = $1 union select token from claims where issue = $1",
			"select token from claims where issue = $1 union select token from claims where project = $1",
			"select token from claims where project = $1 union select token from claims where issue = $1",
			"select token from claims where project = $1 union select token from claims where project = $1",
		},
		"internal/store finiteTables 1": {
			"select token from claims where token = $1",
		},
		"internal/store assembled 1": {
			"select token from claims where token = $1",
		},
		"internal/store renamed 1": {
			"select token from claims where issue = $1",
		},
		"internal/store fieldRead 1": {
			"select token from claims where token = $1",
		},
		"internal/store carried 1": {
			"insert into plan_branches select b.* from plan_branches b join claims c on c.token = b.claim where c.issue = $1",
		},
		"internal/store clearHolders 1": {
			"delete from claims where issue = $1",
		},
		"internal/store callsRangedOver 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store rangedBeside 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store rangedUpdate 1": {
			"update claims set state = 'x' where token = $1",
		},
		"internal/store looped 1": {
			"select token from claims where true",
		},
		"internal/store looped 2": {
			"select token from claims where true",
		},
		"internal/store keptTables 1": {
			"delete from kept using claims holder where kept.held_by_claim = holder.token",
			"delete from parked using claims holder where parked.held_by_claim = holder.token",
		},
		"internal/store rangeIndex 1": {
			"select token from claims where position = {i}",
		},
		"internal/store byType 1": {
			"select token from claims where token = $1",
		},
		"internal/store byIssueType 1": {
			"select issue from claims where issue = $1",
		},
		"internal/store clearClaimsOfTree 1": {
			"delete from claims where issue = $1",
			"delete from claims where issue in (select key from issues where tree = $1)",
		},
		"internal/store broadened 1": {
			"select token from claims where token = $1",
			"select token from claims where token = $1 or true",
		},
		"internal/store closureTwice 1": {
			"select token from claims where issue = $1 union select token from claims where issue = $1",
			"select token from claims where issue = $1 union select token from claims where token = $1",
			"select token from claims where token = $1 union select token from claims where issue = $1",
			"select token from claims where token = $1 union select token from claims where token = $1",
		},
		"internal/store paired 1": {
			"select issue from claims where issue = $1",
			"select token from claims where token = $1",
		},
		"internal/store unpaired 1": {
			"select issue from claims where issue = $1",
			"select issue from claims where project = $1",
			"select issue from claims where token = $1",
			"select token from claims where issue = $1",
			"select token from claims where project = $1",
			"select token from claims where token = $1",
		},
		"internal/store pairedBefore 1": {
			"select issue from claims where issue = $1",
			"select issue from claims where token = $1",
			"select token from claims where issue = $1",
			"select token from claims where token = $1",
		},
		"internal/store pairedInClosure 1": {
			"select issue from claims where issue = $1",
			"select issue from claims where token = $1",
			"select token from claims where issue = $1",
			"select token from claims where token = $1",
		},
		"internal/store pairedShadow 1": {
			"select issue from claims where issue = $1",
			"select issue from claims where token = $1",
			"select token from claims where issue = $1",
			"select token from claims where token = $1",
		},
		"internal/store joinedParts 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store joinedLiteral 1": {"select issue from claims"},
		"internal/store built 1": {
			"select token from claims where not (kind in ('notice', 'it''s') or (kind = 'supervise' and op = 'start')) and phase in ('step', 'plan', 'review')",
		},
		"internal/store quotedOnce 1":    {"select token from claims where role = 'reviewer''s'"},
		"internal/store nestedThrice 1":  {"select token from claims where true and true and true and true"},
		"internal/store matchedByKey 1":  {"select token from claims where issue = $1"},
		"internal/store matchedByTree 1": {"select token from claims where issue in (select key from issues where tree = $1)"},
	}
	got := map[string][]string{}
	sites := map[string]string{}
	for _, statement := range result.Statements {
		got[statement.Key()] = append(got[statement.Key()], statement.Text)
		site := statement.File + ":" + strconv.Itoa(statement.Line)
		if seen, ok := sites[statement.Key()]; ok && seen != site {
			t.Errorf("%s's texts name the calls at %s and %s, want one call", statement.Key(), seen, site)
		}
		sites[statement.Key()] = site
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		texts := got[key]
		slices.Sort(texts)
		if wanted := slices.Sorted(slices.Values(want[key])); !slices.Equal(texts, wanted) {
			t.Errorf("the walk read %s as\n\t%s\nwant\n\t%s", key, strings.Join(texts, "\n\t"), strings.Join(wanted, "\n\t"))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[key]; !ok {
			t.Errorf("the walk found %s, which the planted file does not send: %q", key, got[key])
		}
	}
	matcher := result.Matcher()
	if found := matcher.Match(emptyArray); !slices.ContainsFunc(found, func(s claimwalk.Statement) bool { return s.Key() == "internal/store emptyArray 1" }) {
		t.Errorf("%q as sent matches %v, want internal/store emptyArray 1 among them", emptyArray, found)
	}
	if other := strings.Replace(emptyArray, "'{}'", "'x'", 1); len(matcher.Match(other)) != 0 {
		t.Errorf("%q matches %v: the '{}' of %q stands for other text, as a part the walk could not read does", other, matcher.Match(other), emptyArray)
	}
}

// The walk fails, naming the place, wherever it cannot read a text of claims, and never lists what
// it could not read as text: a send whose text reads a local inside one of its own values (a
// cycle), directly or through a fragment function's return that holds no table text, and one whose
// read descends past maxDepth, through a fragment function that calls itself, through a long text
// or through a long fragment function's return; a send whose texts combine more than 64 ways, with
// the count; a helper that sends through itself, directly or through another helper, naming the
// helper; a call that two helper methods of one name could answer; and a variable a loop grows by
// reading itself, whose texts have no end; and a send whose text reads a range's key over a map, a
// value that can hold any text. A send that shows no table text fails wherever a part of
// its text can hold any (claimwalk's package doc), so an unknown value never passes as one that
// reads no table: a strings.Builder's text, a strings.Join's of a collection the walk cannot read
// as one sequence (one an element write changes, one a channel gives), a struct's field written with
// claims text, a map's element and a slice's element, each written with claims text, and each of
// these as the whole text: an element of a []string parameter that a caller gives as a field, or of
// one whose function the source names as a value, a function literal's parameter, a query written
// through its address, a parameter's field, a map's and a slice's element, a receive, a result of a
// call outside the walk, and a package-level comma-ok value. A literal a readable statement holds
// that reaches such a part too fails there: through a builder, a function literal's parameter, a
// receive, a helper's parameter and nested helpers. A send whose text reads a variable that takes a
// value of a form the walk does not read as an expression fails at that send, naming the send and
// the form's place, wherever the variable cannot be written as one part: beside a value the walk
// reads, a write through its address, an address kept in a local and a method called on it, an
// increment, an assignment by another operator than +=, and a zero value of a type that is no
// string type; where the value can hold table text, a function literal's parameter; and a
// package-level variable a function assigns. Readable uses of the same constant, local or fragment
// function hide none. A walk that fails on uses alone that no send reads (claimwalk.UnreadUses), a
// fragment's parameter written to a builder that is never sent, still returns every statement it
// read; any other failure returns none.
func TestTheClaimsWalkFailsWhereItCannotRead(t *testing.T) {
	t.Parallel()
	const head = "package store\n\n" +
		"import (\n\t\"fmt\"\n\t\"strings\"\n)\n\n" +
		"var _, _ = fmt.Sprintf, strings.Join\n\n" +
		"type querier interface {\n\tQuery(any, string, ...any) (any, error)\n\tExec(any, string, ...any) (any, error)\n}\n\n"
	long := `"select token from claims where true"` + strings.Repeat(` + " and true"`, 70)
	for _, tc := range []struct {
		name, source string
		// want is each text the walk's error must hold; at is the path:line of the first planted
		// line that holds marker.
		want func(at func(marker string) string) []string
		// kept is each statement, by key, and its one text, that the Result returned beside the
		// error holds: set where the walk fails on unread uses alone, and empty elsewhere.
		kept map[string]string
	}{
		{
			name: "a cycle of values",
			source: `func cycle(ctx any, t querier, flip bool) {
	a := "select token from claims where token = $1"
	b := a
	if flip {
		a = b
	}
	t.Query(ctx, a, "x")
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store cycle sends at " + at("t.Query") + " a text that reads the local a inside one of its own values"}
			},
		},
		{
			name: "a fragment function that calls itself, called with a count the walk does not know",
			source: `func deeper(n int) string {
	if n > 0 {
		return deeper(n-1) + " and true"
	}
	return "select token from claims where true"
}

func deep(ctx any, t querier, n int) {
	t.Query(ctx, deeper(n))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store deep sends at " + at("t.Query") + " a text whose read descends past maxDepth (64)"}
			},
		},
		{
			name:   "a long text",
			source: "func long(ctx any, t querier) {\n\tt.Query(ctx, " + long + ")\n}\n",
			want: func(at func(string) string) []string {
				return []string{"internal/store long sends at " + at("t.Query") + " a text whose read descends past maxDepth (64)"}
			},
		},
		{
			name: "a long fragment function's return",
			source: "func longClaims() string {\n\treturn " + long + "\n}\n\n" +
				"func throughLong(ctx any, t querier) {\n\tt.Query(ctx, longClaims())\n}\n",
			want: func(at func(string) string) []string {
				return []string{"internal/store longClaims returns at " + at("return") + " a text whose read descends past maxDepth (64)"}
			},
		},
		{
			name: "a fragment function's return that reads a cycle of values",
			source: `func cyclic(byIssue, flip bool) string {
	if byIssue {
		return " where issue = (select issue from claims where token = $1)"
	}
	a := " where true"
	b := a
	if flip {
		a = b
	}
	return a
}

func throughCyclic(ctx any, tx querier, byIssue, flip bool) {
	tx.Query(ctx, "select token from claims"+cyclic(byIssue, flip))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store throughCyclic sends at " + at("tx.Query") + " a text that reads the local a inside one of its own values"}
			},
		},
		{
			name: "texts that combine 128 ways",
			source: `func tooMany(ctx any, tx querier, a, b, c, d, e, f, g bool) {
	byA, byB, byC, byD, byE, byF, byG := "", "", "", "", "", "", ""
	if a {
		byA = " and a"
	}
	if b {
		byB = " and b"
	}
	if c {
		byC = " and c"
	}
	if d {
		byD = " and d"
	}
	if e {
		byE = " and e"
	}
	if f {
		byF = " and f"
	}
	if g {
		byG = " and g"
	}
	tx.Query(ctx, "select 1 from claims where true"+byA+byB+byC+byD+byE+byF+byG)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store tooMany sends at " + at("tx.Query"), " 128 combinations"}
			},
		},
		{
			name: "a helper that calls itself",
			source: `func again(ctx any, tx querier, filter string, twice bool) {
	if twice {
		again(ctx, tx, filter, false)
	}
	tx.Query(ctx, "select token from claims where "+filter)
}

func throughAgain(ctx any, tx querier) {
	again(ctx, tx, "token = $1", true)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store again calls the helper internal/store again at " + at("again(ctx, tx, filter, false)")}
			},
		},
		{
			name: "a helper that calls itself through another",
			source: `func first(ctx any, tx querier, filter string, twice bool) {
	if twice {
		second(ctx, tx, filter)
	}
	tx.Query(ctx, "select token from claims where "+filter)
}

func second(ctx any, tx querier, filter string) {
	first(ctx, tx, filter, false)
}

func throughFirst(ctx any, tx querier) {
	first(ctx, tx, "token = $1", true)
}

func throughSecond(ctx any, tx querier) {
	second(ctx, tx, "issue = $1")
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store second calls the helper internal/store first at " + at("first(ctx, tx, filter, false)")}
			},
		},
		{
			name: "two helper methods of one name called on a value of no type that declares one",
			source: `type tokens struct{}

func (k tokens) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select token from claims where "+filter)
}

type issues struct{}

func (i issues) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select issue from claims where "+filter)
}

type reader interface{ read(any, querier, string) }

func either(ctx any, tx querier, k reader) {
	k.read(ctx, tx, "token = $1")
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store either calls k.read at " + at("k.read(") + ", which can be any of the methods tokens.read, issues.read"}
			},
		},
		{
			name: "a shared constant copied into a builder that is sent",
			source: `const selection = "select token from claims"

func copied(ctx any, tx querier) {
	tx.Query(ctx, selection)
	copy := selection
	var b strings.Builder
	b.WriteString(copy)
	tx.Query(ctx, b.String())
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store copied sends at " + at("tx.Query(ctx, b.String())") +
					" a text that holds no table text the walk can see, but holds {b.String()}, a part it cannot read (a call whose text the walk does not read) at " +
					at("tx.Query(ctx, b.String())") + ", which can hold table text"}
			},
		},
		{
			name: "a shared fragment function in a builder that is sent",
			source: `const selection = "select token from claims"

func selectionText() string { return selection }

func builtTwice(ctx any, tx querier) {
	tx.Query(ctx, selectionText())
	var b strings.Builder
	b.WriteString(selectionText())
	tx.Query(ctx, b.String())
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store builtTwice sends at " + at("tx.Query(ctx, b.String())") + " a text that holds no table text the walk can see, but holds {b.String()}"}
			},
		},
		{
			name: "a shared helper parameter in a builder that is sent",
			source: `const selection = "select token from claims"

func mixed(ctx any, tx querier, q string) {
	tx.Query(ctx, q+" where token = $1")
	var sql strings.Builder
	sql.WriteString(q)
	tx.Query(ctx, sql.String())
}

func unrelated(ctx any, tx querier, q string) {
	var sql strings.Builder
	sql.WriteString(q)
	tx.Query(ctx, sql.String())
}

func caller(ctx any, tx querier) { mixed(ctx, tx, selection) }
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store mixed sends at " + at("tx.Query(ctx, sql.String())") + " a text that holds no table text the walk can see, but holds {sql.String()}"}
			},
		},
		{
			name: "a shared parameter through nested helpers in a builder that is sent",
			source: `const selection = "select token from claims"

func mixed(ctx any, tx querier, q string) {
	tx.Query(ctx, q+" where token = $1")
	copy := q
	var sql strings.Builder
	sql.WriteString(copy)
	tx.Query(ctx, sql.String())
}

func forward(ctx any, tx querier, q string) { mixed(ctx, tx, q) }

func caller(ctx any, tx querier) { forward(ctx, tx, selection) }
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store mixed sends at " + at("tx.Query(ctx, sql.String())") + " a text that holds no table text the walk can see, but holds {sql.String()}"}
			},
		},
		{
			name: "a shared fragment parameter in a builder",
			source: `const selection = "select token from claims"

func fragment(q string) string {
	var sql strings.Builder
	sql.WriteString(q)
	return "select issue from claims union " + q
}

func caller(ctx any, tx querier) { tx.Query(ctx, fragment(selection)) }
`,
			want: func(at func(string) string) []string {
				return []string{
					"the walk cannot read 1 uses of table text",
					"internal/store fragment " + at("sql.WriteString(q)") + ": q",
				}
			},
			kept: map[string]string{"internal/store caller 1": "select issue from claims union select token from claims"},
		},
		{
			name: "a builder's text sent whole",
			source: `func built(ctx any, t querier) {
	var b strings.Builder
	b.WriteString("select token from claims where token = $1")
	t.Query(ctx, b.String())
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store built sends at " + at("t.Query(ctx, b.String())") + " a text that holds no table text the walk can see, but holds {b.String()}"}
			},
		},
		{
			name: "a strings.Join of a received collection sent whole",
			source: `func joined(ctx any, t querier, c chan []string) {
	parts := <-c
	t.Query(ctx, strings.Join(parts, " "))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store joined sends at " + at("t.Query(ctx, strings.Join") + " a text that holds no table text the walk can see, but holds {strings.Join()}"}
			},
		},
		{
			name: "a strings.Join of a collection an element write changes",
			source: `type query struct{ suffix string }

func joinedWritten(ctx any, t querier, q query) {
	parts := []string{"select token from claims", "where token = $1"}
	parts[1] = q.suffix
	t.Query(ctx, strings.Join(parts, " "))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store joinedWritten sends at " + at("t.Query(ctx, strings.Join") + " a text that holds no table text the walk can see, but holds {strings.Join()}"}
			},
		},
		{
			name: "a map element written with claims text",
			source: `func mapped(ctx any, t querier) {
	queries := map[string]string{}
	queries["read"] = "select token from claims where token = $1"
	t.Query(ctx, queries["read"])
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store mapped sends at " + at(`t.Query(ctx, queries["read"])`) +
					" a text that holds no table text the walk can see, but holds {*ast.IndexExpr}, a part it cannot read (an element of a map or a slice)"}
			},
		},
		{
			name: "a slice element written with claims text",
			source: `func sliced(ctx any, t querier) {
	queries := make([]string, 1)
	queries[0] = "select issue from claims where token = $1"
	t.Query(ctx, queries[0])
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store sliced sends at " + at("t.Query(ctx, queries[0])") +
					" a text that holds no table text the walk can see, but holds {*ast.IndexExpr}, a part it cannot read (an element of a map or a slice)"}
			},
		},
		{
			name: "a struct field written with claims text",
			source: `type queries struct{ read string }

func fielded(ctx any, t querier) {
	var q queries
	q.read = "select role from claims where token = $1"
	t.Query(ctx, q.read)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store fielded sends at " + at("t.Query(ctx, q.read)") +
					" a text that holds no table text the walk can see, but holds {q.read}, a part it cannot read (a write of its field or element) at " + at("q.read = ")}
			},
		},
		{
			name: "a write through its address",
			source: `func empty(p *string) { *p = "" }

func addressed(ctx any, tx querier) {
	where := " where token = $1"
	empty(&where)
	tx.Query(ctx, "select token from claims"+where)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store addressed sends at " + at("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a write through its address) at " +
					at("empty(&where)") + ", beside a value the walk reads"}
			},
		},
		{
			name: "an address kept in a local",
			source: `func kept(ctx any, tx querier) {
	where := " where token = $1"
	p := &where
	*p = ""
	tx.Query(ctx, "select token from claims"+where)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store kept sends at " + at("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a write through its address) at " +
					at("p := &where") + ", beside a value the walk reads"}
			},
		},
		{
			name: "a method called on it",
			source: `type sqlClause string

func (c *sqlClause) clear() { *c = "" }

func method(ctx any, tx querier) {
	var where sqlClause = " where token = $1"
	where.clear()
	tx.Query(ctx, fmt.Sprintf("select token from claims%s", where))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store method sends at " + at("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a method called on it, which can write it through its address) at " +
					at("where.clear()") + ", beside a value the walk reads"}
			},
		},
		{
			name: "a function literal's parameter",
			source: `func literal(ctx any, tx querier) {
	read := func(where string) {
		tx.Query(ctx, "select token from claims"+where)
	}
	read("")
	read(" where token = $1")
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store literal sends at " + at("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a parameter of a function literal, whose calls the walk does not read) at " +
					at("func(where string)") + ", and that value can hold table text"}
			},
		},
		{
			name: "an increment",
			source: `func incremented(ctx any, tx querier, second bool) {
	n := 1
	if second {
		n++
	}
	tx.Query(ctx, fmt.Sprintf("select token from claims where token = $%d", n))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store incremented sends at " + at("tx.Query") + " a text that reads the local n, which takes a value the walk does not read (x++) at " +
					at("n++") + ", beside a value the walk reads"}
			},
		},
		{
			name: "an assignment by another operator",
			source: `func multiplied(ctx any, tx querier, more bool) {
	limit := 10
	if more {
		limit *= 2
	}
	tx.Query(ctx, fmt.Sprintf("select token from claims where true limit %d", limit))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store multiplied sends at " + at("tx.Query") + " a text that reads the local limit, which takes a value the walk does not read (x *= y) at " +
					at("limit *= 2") + ", beside a value the walk reads"}
			},
		},
		{
			name: "a zero value of a type that is no string type",
			source: `func zero(ctx any, tx querier, capped bool) {
	var limit int
	if capped {
		limit = 10
	}
	tx.Query(ctx, fmt.Sprintf("select token from claims where true limit %d", limit))
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store zero sends at " + at("tx.Query") + " a text that reads the local limit, which takes a value the walk does not read (the zero value of a type that is no string type) at " +
					at("var limit int") + ", beside a value the walk reads"}
			},
		},
		{
			name: "a package-level variable a function assigns",
			source: `var where = " where token = $1"

func clearWhere() { where = "" }

func packaged(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims"+where)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store packaged sends at " + at("tx.Query") + " a text that reads the package-level variable where, which internal/store clearWhere gives a value the walk does not read at " +
					at(`where = ""`)}
			},
		},
		{
			name: "an element of a []string parameter that a caller gives as a field",
			source: `type config struct{ statements []string }

func runAll(ctx any, tx querier, statements []string) {
	for _, statement := range statements {
		tx.Exec(ctx, statement)
	}
}

func fromConfig(ctx any, tx querier, c config) {
	runAll(ctx, tx, c.statements)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store fromConfig sends at " + at("runAll(ctx, tx, c.statements)") +
					" a text that holds no table text the walk can see, but holds {statements}, a part it cannot read (an element of a collection the walk does not read) at " +
					at("runAll(ctx, tx, c.statements)")}
			},
		},
		{
			name: "an element of a []string parameter whose function the source names as a value",
			source: `func runAll(ctx any, tx querier, statements []string) {
	for _, statement := range statements {
		tx.Exec(ctx, statement)
	}
}

var runner = runAll
`,
			want: func(at func(string) string) []string {
				return []string{
					"internal/store runAll sends at " + at("tx.Exec(ctx, statement)") + " a text that holds no table text the walk can see, but holds {statement}",
					"the source names at " + at("var runner = runAll") + " other than in a call the walk reads",
				}
			},
		},
		{
			name: "a function literal's parameter sent whole",
			source: `func literalSent(ctx any, tx querier) {
	run := func(q string) {
		tx.Exec(ctx, q)
	}
	run("select 1")
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store literalSent sends at " + at("tx.Exec(ctx, q)") +
					" a text that reads the local q, which takes a value the walk does not read (a parameter of a function literal, whose calls the walk does not read) at " +
					at("func(q string)") + ", and that value can hold table text"}
			},
		},
		{
			name: "a query written through its address, sent whole",
			source: `func fill(p *string) { *p = "select token from claims where token = $1" }

func addressedSent(ctx any, tx querier) {
	q := "select 1"
	fill(&q)
	tx.Exec(ctx, q)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store addressedSent sends at " + at("tx.Exec(ctx, q)") +
					" a text that reads the local q, which takes a value the walk does not read (a write through its address) at " + at("fill(&q)") +
					", beside a value the walk reads"}
			},
		},
		{
			name: "a parameter's field sent whole",
			source: `type job struct{ sql string }

func fieldSent(ctx any, tx querier, j job) {
	tx.Exec(ctx, j.sql)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store fieldSent sends at " + at("tx.Exec(ctx, j.sql)") +
					" a text that holds no table text the walk can see, but holds {j.sql}, a part it cannot read (a field of a value the walk does not read) at " +
					at("tx.Exec(ctx, j.sql)")}
			},
		},
		{
			name: "a map element sent whole",
			source: `func mapSent(ctx any, tx querier, queries map[string]string, name string) {
	tx.Exec(ctx, queries[name])
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store mapSent sends at " + at("tx.Exec(ctx, queries[name])") +
					" a text that holds no table text the walk can see, but holds {*ast.IndexExpr}, a part it cannot read (an element of a map or a slice)"}
			},
		},
		{
			name: "a slice element sent whole",
			source: `func sliceSent(ctx any, tx querier, queries []string) {
	tx.Exec(ctx, queries[0])
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store sliceSent sends at " + at("tx.Exec(ctx, queries[0])") +
					" a text that holds no table text the walk can see, but holds {*ast.IndexExpr}, a part it cannot read (an element of a map or a slice)"}
			},
		},
		{
			name: "a receive sent whole",
			source: `func receiveSent(ctx any, tx querier, queue chan string) {
	q := <-queue
	tx.Exec(ctx, q)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store receiveSent sends at " + at("tx.Exec(ctx, q)") +
					" a text that holds no table text the walk can see, but holds {*ast.UnaryExpr}, a part it cannot read (a receive from a channel) at " + at("q := <-queue")}
			},
		},
		{
			name: "a result of a call outside the walk sent whole",
			source: `func outsideSent(ctx any, tx querier, raw string) {
	q, _, _ := strings.Cut(raw, ";")
	tx.Exec(ctx, q)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store outsideSent sends at " + at("tx.Exec(ctx, q)") +
					" a text that holds no table text the walk can see, but holds {strings.Cut()}, a part it cannot read (a result of a call of a function outside the walk) at " +
					at("strings.Cut(raw")}
			},
		},
		{
			name: "a package-level comma-ok value sent whole",
			source: `var anyQuery any = "select 1"

var packageQuery, packageOK = anyQuery.(string)

func packageSent(ctx any, tx querier) {
	tx.Exec(ctx, packageQuery)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store packageSent sends at " + at("tx.Exec(ctx, packageQuery)") +
					" a text that reads the package-level variable internal/store.packageQuery declared at " + at("var packageQuery")}
			},
		},
		{
			name: "a shared literal through a function literal's parameter",
			source: `const selection = "select token from claims"

func one(ctx any, tx querier) {
	tx.Query(ctx, selection+" where token = $1")
}

func other(ctx any, tx querier) {
	run := func(q string) {
		tx.Query(ctx, q)
	}
	run(selection)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store other sends at " + at("tx.Query(ctx, q)") +
					" a text that reads the local q, which takes a value the walk does not read (a parameter of a function literal, whose calls the walk does not read) at " +
					at("func(q string)") + ", and that value can hold table text"}
			},
		},
		{
			name: "a shared literal through a receive",
			source: `const selection = "select token from claims"

func one(ctx any, tx querier) {
	tx.Query(ctx, selection+" where token = $1")
}

func other(ctx any, tx querier, queue chan string) {
	queue <- selection
	tx.Query(ctx, <-queue)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store other sends at " + at("tx.Query(ctx, <-queue)") +
					" a text that holds no table text the walk can see, but holds {*ast.UnaryExpr}, a part it cannot read (a receive from a channel)"}
			},
		},
		{
			name: "a loop that grows a text",
			source: `func grown(ctx any, tx querier, filters []string) {
	q := "select token from claims where true"
	for range filters {
		q += " and true"
	}
	tx.Query(ctx, q)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store grown sends at " + at("tx.Query(ctx, q)") +
					" a text that reads the local q inside one of its own values: the values form a cycle, and the text has no end"}
			},
		},
		{
			name: "a range's key over a map",
			source: `func mapKey(ctx any, tx querier, clauses map[string]bool) {
	for where := range clauses {
		tx.Query(ctx, "select token from claims"+where)
	}
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store mapKey sends at " + at("tx.Query") +
					" a text that reads the local where, which takes a value the walk does not read (a range's key, or its element where it gives no value variable, which the walk does not read) at " +
					at("for where := range clauses") + ", and that value can hold table text"}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := head + tc.source
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err == nil {
				t.Fatalf("the walk passed, finding %v", result.Statements)
			}
			for _, want := range tc.want(func(marker string) string { return plantedAt(t, source, path, marker) }) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the walk failed with\n\t%s\nwant it to hold %q", err, want)
				}
			}
			var unread *claimwalk.UnreadUses
			if errors.As(err, &unread) != (tc.kept != nil) {
				t.Errorf("the walk failed with a %T, want a *claimwalk.UnreadUses exactly where it fails on unread uses alone", err)
			}
			got := map[string]string{}
			for _, statement := range result.Statements {
				got[statement.Key()] = statement.Text
			}
			if !maps.Equal(got, tc.kept) {
				t.Errorf("the walk returned the statements %v beside its failure, want %v", got, tc.kept)
			}
		})
	}
}

// A package string collection is finite only when every walked use preserves its elements and
// exposes no alias. Writes in test files are outside the source walk. A write counts by the
// collection's name, as every write of a package-level variable does, so a local that shadows the
// name and is written refuses the send too (shadowed local).
func TestTheClaimsWalkReadsReadOnlyPackageCollections(t *testing.T) {
	t.Parallel()
	const bounded = "select token from claims where token = $1"
	for _, tc := range []struct {
		name, declaration, extra string
		unrelated, refuses       bool
	}{
		{name: "slice", declaration: `var statements = []string{"select 1", selection}`},
		{name: "array", declaration: `var statements = [2]string{"select 1", selection}`},
		{name: "ellipsis array", declaration: `var statements = [...]string{"select 1", selection}`},
		{name: "sparse array refused", declaration: `var statements = [2]string{selection}`, refuses: true},
		{name: "sparse slice refused", declaration: `var statements = []string{1: selection}`, refuses: true},
		{name: "map values", declaration: `var statements = map[string]string{"other": "select 1", "query": selection}`},
		{name: "no claims", declaration: `var statements = []string{"select 2", selection}`, unrelated: true},
		{
			name:        "shadowed local",
			declaration: `var statements = []string{selection}`,
			extra: `func local() {
	statements := []string{"select 1"}
	statements[0] = "select 2"
	_ = statements
}`,
			refuses: true,
		},
		{
			name:        "read-only helper",
			declaration: `var statements = []string{selection}`,
			extra: `func observe(values []string) { for range values {} }
func use() { observe(statements) }`,
		},
		{
			name: "element write", declaration: `var statements = []string{selection}`,
			extra: `func change() { statements[0] = "" }`, refuses: true,
		},
		{
			name: "whole collection write", declaration: `var statements = []string{selection}`,
			extra: `func change() { statements = []string{""} }`, refuses: true,
		},
		{
			name: "local alias", declaration: `var statements = []string{selection}`,
			extra: `func change() { alias := statements; alias[0] = "" }`, refuses: true,
		},
		{
			name: "package alias", declaration: `var statements = []string{selection}`,
			extra: `var alias = statements`, refuses: true,
		},
		{
			name: "returned alias", declaration: `var statements = []string{selection}`,
			extra: `func expose() []string { return statements }`, refuses: true,
		},
		{
			name: "address escape", declaration: `var statements = []string{selection}`,
			extra: `func expose() { _ = &statements }`, refuses: true,
		},
		{
			name: "mutating helper", declaration: `var statements = []string{selection}`,
			extra: `func change(values []string) { values[0] = "" }
func use() { change(statements) }`, refuses: true,
		},
		{
			name: "slice alias", declaration: `var statements = []string{selection}`,
			extra: `func expose() { _ = statements[:] }`, refuses: true,
		},
		{
			name: "channel escape", declaration: `var statements = []string{selection}`,
			extra: `func expose(ch chan []string) { ch <- statements }`, refuses: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			selection := bounded
			if tc.unrelated {
				selection = "select 1"
			}
			source := fmt.Sprintf(`package store

type querier interface{ Exec(any, string, ...any) (any, error) }
const selection = %q
%s
%s
func read(ctx any, tx querier) {
	for _, statement := range statements {
		tx.Exec(ctx, statement)
	}
}
`, selection, tc.declaration, tc.extra)
			root, path := plantStore(t, source)
			plantFile(t, root, filepath.Join("internal", "store", "mutation_test.go"),
				"package store\nfunc testOnly() { statements = statements }\n")
			result, err := claimwalk.Walk(root, "claims")
			if tc.refuses {
				at := plantedAt(t, source, path, "tx.Exec(ctx, statement)")
				if err == nil || !strings.Contains(err.Error(), "sends at "+at) || !strings.Contains(err.Error(), "{statement}") {
					t.Fatalf("the walk returned %v, %v; want refusal at %s naming {statement}", result.Statements, err, at)
				}
				var unread *claimwalk.UnreadUses
				if errors.As(err, &unread) {
					t.Fatalf("the walk refused only an unused literal, not the send: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, statement := range result.Statements {
				got = append(got, statement.Key()+"\t"+statement.Text)
			}
			var want []string
			if !tc.unrelated {
				want = []string{"internal/store read 1\t" + bounded}
			}
			if !slices.Equal(got, want) {
				t.Errorf("the walk listed %v, want %v", got, want)
			}
		})
	}
}

// Imported package collections use the import path, not the local alias. A write from any reached
// package invalidates the read-only proof, including a write outside the declaring package.
func TestTheClaimsWalkChecksImportedPackageCollections(t *testing.T) {
	t.Parallel()
	const query = "select token from claims where token = $1"
	const source = `package store
import texts "example/internal/texts"
type querier interface{ Exec(any, string, ...any) (any, error) }
func read(ctx any, tx querier) {
	for _, statement := range texts.Statements {
		tx.Exec(ctx, statement)
	}
}
`
	for _, mutation := range []string{"", `texts.Statements[0] = ""`} {
		t.Run(fmt.Sprintf("mutation=%t", mutation != ""), func(t *testing.T) {
			t.Parallel()
			root, path := plantStore(t, source)
			plantFile(t, root, filepath.Join("internal", "texts", "texts.go"),
				fmt.Sprintf("package texts\nvar Statements = []string{\"select 1\", %q}\n", query))
			main := "package main\nimport (\n_ \"example/internal/store\"\ntexts \"example/internal/texts\"\n)\nfunc main() { " + mutation + " }\n"
			if mutation == "" {
				main = "package main\nimport _ \"example/internal/store\"\nfunc main() {}\n"
			}
			plantFile(t, root, filepath.Join("cmd", "planted", "main.go"), main)
			result, err := claimwalk.Walk(root, "claims")
			if mutation != "" {
				at := plantedAt(t, source, path, "tx.Exec(ctx, statement)")
				if err == nil || !strings.Contains(err.Error(), "sends at "+at) || !strings.Contains(err.Error(), "{statement}") {
					t.Fatalf("the walk returned %v, %v; want refusal at %s naming {statement}", result.Statements, err, at)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Statements) != 1 || result.Statements[0].Key() != "internal/store read 1" || result.Statements[0].Text != query {
				t.Errorf("the walk listed %v, want exactly the imported query", result.Statements)
			}
		})
	}
}

// A readable string field cannot escape an unrelated SQL helper method of the same name.
// A method value on an interface with no resolved receiver still makes that helper escape.
func TestTheClaimsWalkDistinguishesFieldsFromUnknownMethodValues(t *testing.T) {
	t.Parallel()
	const query = "select token from claims where token = $1"
	for _, escaped := range []bool{false, true} {
		t.Run(fmt.Sprintf("escaped=%t", escaped), func(t *testing.T) {
			t.Parallel()
			source := `package store
type querier interface{ Query(any, string, ...any) (any, error) }
type claimsReader struct{}
func (r claimsReader) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select token from claims where "+filter)
}
func call(ctx any, tx querier) {
	var r claimsReader
	r.read(ctx, tx, "token = $1")
}
type queries struct{ read string }
func fieldRead(ctx any, tx querier) {
	q := queries{read: "select token from claims where token = $1"}
	tx.Query(ctx, q.read)
}
`
			if escaped {
				source += `func expose(reader interface{ read(any, querier, string) }) any {
	return reader.read
}
`
			}
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if escaped {
				at := plantedAt(t, source, path, `tx.Query(ctx, "select token from claims where "+filter)`)
				if err == nil || !strings.Contains(err.Error(), "sends at "+at) || !strings.Contains(err.Error(), "{filter}") {
					t.Fatalf("the walk returned %v, %v; want refusal of the escaped method at %s naming {filter}", result.Statements, err, at)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, statement := range result.Statements {
				got[statement.Key()] = statement.Text
			}
			want := map[string]string{"internal/store call 1": query, "internal/store fieldRead 1": query}
			if !maps.Equal(got, want) {
				t.Errorf("the walk listed %v, want %v", got, want)
			}
		})
	}
}

// A constant of a package outside the module is read from the directory the module's go.mod
// replaces that module with, through a constant alias into another package of it, both directly
// and through a constant of the walked package. A variable there, a constant two files declare (two
// build-tagged variants) and a package no local replacement holds stay unread, so a send that reads
// one fails at the send. The replaced module's own sends are no source of the walk.
func TestTheClaimsWalkReadsReplacedModuleConstants(t *testing.T) {
	t.Parallel()
	const words = `package words

import "example.com/dep/internal/kinds"

type querier interface{ Query(any, string, ...any) (any, error) }

const Step = kinds.Step

var Mutable = "step"

func Send(ctx any, tx querier) { tx.Query(ctx, "select role from claims where token = $1") }
`
	for _, tc := range []struct{ name, expr, part string }{
		{name: "constant alias through a constant of the package", expr: "placeStep"},
		{name: "constant alias read directly", expr: "words.Step"},
		{name: "mutable variable", expr: "words.Mutable", part: "{words.Mutable}"},
		{name: "constant declared in two files", expr: "words.Variant", part: "{words.Variant}"},
		{name: "package no local replacement holds", expr: "other.Step", part: "{other.Step}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := fmt.Sprintf(`package store

import (
	"example.com/dep/words"
	other "example.org/other"
)

type querier interface{ Query(any, string, ...any) (any, error) }

const placeStep = words.Step

var _ = other.Step

func read(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where kind = '"+%s+"'")
}
`, tc.expr)
			root, path := plantStore(t, source)
			plantFile(t, root, "go.mod", "module example\n\nrequire example.com/dep v0.0.0\n\nreplace (\n\texample.com/dep v0.0.0 => ./deps/dep\n)\n")
			plantFile(t, root, filepath.Join("deps", "dep", "go.mod"), "module example.com/dep\n")
			plantFile(t, root, filepath.Join("deps", "dep", "words", "words.go"), words)
			plantFile(t, root, filepath.Join("deps", "dep", "words", "variant_linux.go"), "package words\n\nconst Variant = \"a\"\n")
			plantFile(t, root, filepath.Join("deps", "dep", "words", "variant_darwin.go"), "package words\n\nconst Variant = \"b\"\n")
			plantFile(t, root, filepath.Join("deps", "dep", "internal", "kinds", "kinds.go"), "package kinds\n\nconst Step = \"step\"\n")
			result, err := claimwalk.Walk(root, "claims")
			if tc.part != "" {
				at := plantedAt(t, source, path, "tx.Query")
				if err == nil || !strings.Contains(err.Error(), "sends at "+at) || !strings.Contains(err.Error(), tc.part) {
					t.Fatalf("the walk returned %v, %v; want a refusal at %s naming %s", result.Statements, err, at, tc.part)
				}
				var unread *claimwalk.UnreadUses
				if errors.As(err, &unread) {
					t.Fatalf("the walk failed only on unused text instead of refusing the send: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, statement := range result.Statements {
				got[statement.Key()] = statement.Text
			}
			want := map[string]string{"internal/store read 1": "select token from claims where kind = 'step'"}
			if !maps.Equal(got, want) {
				t.Errorf("the walk listed %v, want %v", got, want)
			}
		})
	}
}

// A package-level value reads another package's collection as Go gave it, though a use elsewhere
// shares its elements, where each such use is in a package that imports the reader's (claimwalk's
// package doc): Go runs no function of such a package before it has given the reader's package its
// values. So steps, an append of order.Order that a package-level function literal of store reads,
// holds order.Order's literal while only a package that imports store shares that slice, as
// record's stepPhases holds phase.Order's. A use that shares it in a package that does not import
// store, or in store itself, could run first, so the send fails there.
func TestTheClaimsWalkReadsACollectionOnlyLaterPackagesShare(t *testing.T) {
	t.Parallel()
	const store = `package store

import (
	"strings"

	"example/internal/order"
)

type querier interface{ Query(any, string, ...any) (any, error) }

var steps = append([]string{"step"}, order.Order...)

type builtSQL string

var stands = builtSQL(func() string {
	quoted := make([]string, len(steps))
	for i, step := range steps {
		quoted[i] = "'" + step + "'"
	}
	return "phase in (" + strings.Join(quoted, ", ") + ")"
}())

func read(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where "+string(stands))
}
`
	const shares = `
type walk struct{ line []string }

func today() walk { return walk{line: order.Order} }
`
	for _, tc := range []struct {
		name, pkg, imports string
		reads              bool
	}{
		{
			name: "a package that imports the reader's shares it", pkg: "later", reads: true,
			imports: "import (\n\t\"example/internal/order\"\n\t_ \"example/internal/store\"\n)\n",
		},
		{name: "a package that does not import the reader's shares it", pkg: "other", imports: "import \"example/internal/order\"\n"},
		{name: "the reader's own package shares it", pkg: "store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := store
			if tc.pkg == "store" {
				source += shares
			}
			root, path := plantStore(t, source)
			plantFile(t, root, filepath.Join("internal", "order", "order.go"), "package order\n\nvar Order = []string{\"plan\", \"review\"}\n")
			if tc.pkg != "store" {
				plantFile(t, root, filepath.Join("internal", tc.pkg, "shares.go"), "package "+tc.pkg+"\n\n"+tc.imports+shares)
				plantFile(t, root, filepath.Join("cmd", "planted", "main.go"),
					"package main\n\nimport (\n\t_ \"example/internal/"+tc.pkg+"\"\n\t_ \"example/internal/store\"\n)\n\nfunc main() {}\n")
			}
			result, err := claimwalk.Walk(root, "claims")
			if !tc.reads {
				at := plantedAt(t, source, path, "tx.Query")
				if err == nil || !strings.Contains(err.Error(), "sends at "+at) || !strings.Contains(err.Error(), "{*ast.FuncLit()}") {
					t.Fatalf("the walk returned %v, %v; want a refusal at %s naming {*ast.FuncLit()}", result.Statements, err, at)
				}
				var unread *claimwalk.UnreadUses
				if errors.As(err, &unread) {
					t.Fatalf("the walk failed only on unused text instead of refusing the send: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, statement := range result.Statements {
				got[statement.Key()] = statement.Text
			}
			want := map[string]string{"internal/store read 1": "select token from claims where phase in ('step', 'plan', 'review')"}
			if !maps.Equal(got, want) {
				t.Errorf("the walk listed %v, want %v", got, want)
			}
		})
	}
}

// The walk reads the packages a main package of the module reaches through the imports of
// non-test files, and those alone (claimwalk's package doc): a package a reached package imports is
// read, so its statement is listed, while a package only a test file imports and a package nothing
// imports are not. A root with no main package fails the walk, which would read nothing.
func TestTheClaimsWalkReadsThePackagesAMainPackageReaches(t *testing.T) {
	t.Parallel()
	const send = "package %s\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\n\nfunc %s(ctx any, tx querier) { tx.Query(ctx, %q) }\n"
	root := t.TempDir()
	plantFile(t, root, "go.mod", "module example\n")
	plantFile(t, root, filepath.Join("cmd", "app", "main.go"), "package main\n\nimport _ \"example/internal/a\"\n\nfunc main() {}\n")
	plantFile(t, root, filepath.Join("internal", "a", "a.go"), "package a\n\nimport _ \"example/internal/b\"\n")
	plantFile(t, root, filepath.Join("internal", "a", "a_test.go"), "package a\n\nimport _ \"example/internal/c\"\n")
	plantFile(t, root, filepath.Join("internal", "b", "b.go"), fmt.Sprintf(send, "b", "Reached", "select token from claims where token = $1"))
	plantFile(t, root, filepath.Join("internal", "c", "c.go"), fmt.Sprintf(send, "c", "TestedOnly", "select issue from claims where token = $1"))
	plantFile(t, root, filepath.Join("internal", "d", "d.go"), fmt.Sprintf(send, "d", "Unimported", "select role from claims where token = $1"))
	result, err := claimwalk.Walk(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, statement := range result.Statements {
		keys = append(keys, statement.Key())
	}
	if want := []string{"internal/b Reached 1"}; !slices.Equal(keys, want) {
		t.Fatalf("the walk listed %v, want %v: the statement of the package internal/a imports, and none of a package only a test or nothing imports", keys, want)
	}
	if err := os.Remove(filepath.Join(root, "cmd", "app", "main.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := claimwalk.Walk(root, "claims"); err == nil || !strings.Contains(err.Error(), "holds no main package") {
		t.Fatalf("the walk of a root with no main package returned %v, want it to fail naming the missing main package", err)
	}
}

// A listed claims prefix proves nothing about an unknown suffix. Every source alternative must be
// readable before the walk accepts either a whole query or a partially known one. These controls
// also cover returned collection aliases: the mutation constructs no new claims literal that the
// unread-use check could catch instead of refusing the send.
func TestTheClaimsWalkRefusesUnknownPartsInListedSQL(t *testing.T) {
	t.Parallel()
	const head = `package store

import (
	"fmt"
	"strconv"
	"strings"
)

var _, _, _ = fmt.Sprintf, strconv.Unquote, strings.Cut

type querier interface{ Exec(any, string, ...any) (any, error) }

`
	for _, tc := range []struct {
		name, body, marker, part string
	}{
		{
			name: "field suffix",
			body: `type query struct{ suffix string }
func field(ctx any, tx querier, q query) {
	tx.Exec(ctx, "select token from claims where token = $1"+q.suffix)
}
`,
			marker: "tx.Exec",
			part:   "{q.suffix}",
		},
		{
			name: "map suffix assigned with comma-ok",
			body: `func indexed(ctx any, tx querier, clauses map[string]string, key string) {
	where := ""
	if key != "" {
		var ok bool
		where, ok = clauses[key]
		_ = ok
	}
	tx.Exec(ctx, "select session from claims"+where)
}
`,
			marker: "tx.Exec",
			part:   "{*ast.IndexExpr}",
		},
		{
			name: "slice suffix",
			body: `func indexed(ctx any, tx querier, clauses []string) {
	tx.Exec(ctx, "select token from claims where token = $1"+clauses[0])
}
`,
			marker: "tx.Exec",
			part:   "{*ast.IndexExpr}",
		},
		{
			name: "receive suffix assigned with comma-ok",
			body: `func received(ctx any, tx querier, clauses chan string, wait bool) {
	where := ""
	if wait {
		var ok bool
		where, ok = <-clauses
		_ = ok
	}
	tx.Exec(ctx, "select role from claims"+where)
}
`,
			marker: "tx.Exec",
			part:   "{*ast.UnaryExpr}",
		},
		{
			name: "external multi-result suffix",
			body: `func outside(ctx any, tx querier, raw string) {
	where := ""
	if raw != "" {
		var err error
		where, err = strconv.Unquote(raw)
		_ = err
	}
	tx.Exec(ctx, "select state from claims"+where)
}
`,
			marker: "tx.Exec",
			part:   "{strconv.Unquote()}",
		},
		{
			name: "package comma-ok suffix",
			body: `var anyClause any = " where token = $1"
var packageClause, packageOK = anyClause.(string)
func packageCommaOK(ctx any, tx querier) {
	tx.Exec(ctx, "select locator from claims"+packageClause)
}
`,
			marker: "tx.Exec",
			part:   "reads the package-level variable internal/store.packageClause declared at ",
		},
		{
			name: "unbound string receiver suffix",
			body: `type sqlClause string
func (c sqlClause) send(ctx any, tx querier, byIssue bool) {
	if byIssue {
		c = " where issue = $1"
	}
	tx.Exec(ctx, fmt.Sprintf("select project from claims%s", c))
}
`,
			marker: "tx.Exec",
			part:   "{c}",
		},
		{
			name: "string suffix helper receives an unknown field",
			body: `type query struct{ suffix string }
func addSuffix(ctx any, tx querier, suffix string) {
	tx.Exec(ctx, "select token from claims where token = $1"+suffix)
}
func caller(ctx any, tx querier, q query) {
	addSuffix(ctx, tx, q.suffix)
}
`,
			marker: "addSuffix(ctx, tx, q.suffix)",
			part:   "{q.suffix}",
		},
		{
			name: "process Exec is not SQL but unknown string SQL is",
			body: `type process interface{ Exec(string, []string, []string) error }
func both(ctx any, tx querier, p process, path, raw string, args, env []string) {
	p.Exec(path, append([]string{path}, args...), env)
	p.Exec(path, args, env)
	query, err := strconv.Unquote(raw)
	_ = err
	tx.Exec(ctx, query)
}
`,
			marker: "tx.Exec(ctx, query)",
			part:   "{strconv.Unquote()}",
		},
		{
			name: "returned parameter aliases the original slice",
			body: `const selection = "select token from claims where token = $1"
func identity(statements []string) []string { return statements }
func aliased(ctx any, tx querier) {
	tx.Exec(ctx, selection)
	originals := []string{selection}
	alias := identity(originals)
	alias[0], _, _ = strings.Cut(alias[0], " where")
	for _, statement := range originals {
		tx.Exec(ctx, statement)
	}
}
`,
			marker: "tx.Exec(ctx, statement)",
			part:   "{statement}",
		},
		{
			name: "helper returning package collection",
			body: `const selection = "select token from claims where token = $1"
var queries = []string{selection}
func shared() []string { return queries }
func packaged(ctx any, tx querier) {
	tx.Exec(ctx, selection)
	alias := shared()
	alias[0], _, _ = strings.Cut(alias[0], " where")
	for _, statement := range shared() {
		tx.Exec(ctx, statement)
	}
}
`,
			marker: "tx.Exec(ctx, statement)",
			part:   "{statement}",
		},
		{
			name: "returned local collection retains its mutation check",
			body: `const selection = "select token from claims where token = $1"
func changed() []string {
	originals := []string{selection}
	alias := identity(originals)
	alias[0], _, _ = strings.Cut(alias[0], " where")
	return originals
}
func identity(statements []string) []string { return statements }
func returned(ctx any, tx querier) {
	tx.Exec(ctx, selection)
	for _, statement := range changed() {
		tx.Exec(ctx, statement)
	}
}
`,
			marker: "tx.Exec(ctx, statement)",
			part:   "{statement}",
		},
		{
			name: "builder over a package collection a function writes",
			body: `var kinds = []string{"token"}
func change() { kinds[0] = "claims" }
func quoted(names []string) string {
	var out []string
	for _, name := range names {
		out = append(out, "'"+name+"'")
	}
	return strings.Join(out, ", ")
}
type builtSQL string
var clause = builtSQL(quoted(kinds))
func built(ctx any, tx querier) {
	tx.Exec(ctx, "select token from claims where kind in ("+string(clause)+")")
}
`,
			marker: "tx.Exec",
			part:   "reads the local out inside one of its own values",
		},
		{
			name: "value-receiver method on a package variable a function writes",
			body: `type scopeBy string
var current scopeBy = "key"
func widen() { current = "tree" }
func (by scopeBy) match() string {
	if by == "key" {
		return "issue = $1"
	}
	return "issue in (select key from issues where " + string(by) + " = $1)"
}
func matched(ctx any, tx querier) {
	tx.Exec(ctx, "select token from claims where "+current.match())
}
`,
			marker: "tx.Exec",
			part:   "{current.match()}",
		},
		{
			name: "value-receiver method on a receiver the walk does not know",
			body: `type scopeBy string
func (by scopeBy) match() string {
	if by == "key" {
		return "issue = $1"
	}
	return "issue in (select key from issues where " + string(by) + " = $1)"
}
type job struct{ by scopeBy }
func matched(ctx any, tx querier, j job) {
	tx.Exec(ctx, "select token from claims where "+j.by.match())
}
`,
			marker: "tx.Exec",
			part:   "{j.by.match()}",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := head + tc.body
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err == nil {
				t.Fatalf("the walk accepted an unknown SQL-capable value and listed %v", result.Statements)
			}
			at := plantedAt(t, source, path, tc.marker)
			if !strings.Contains(err.Error(), "sends at "+at) || !strings.Contains(err.Error(), tc.part) {
				t.Errorf("the walk refused with %v, want the send at %s and part %s", err, at, tc.part)
			}
			var unread *claimwalk.UnreadUses
			if errors.As(err, &unread) {
				t.Errorf("the walk failed only on unused text instead of refusing the SQL send: %v", err)
			}
		})
	}
}

// Each of the four forms that write a variable (claimwalk's package doc) is found wherever it
// stands: an assignment or an x++, a range that gives a value with =, an &, and a method call.
//
// A package-level variable is read only where no form writes it, found by name in every function
// body and package-level value, a local's name that shadows it among them, and each write fails
// the send that reads it, naming the send and the write: an assignment in a function literal
// nested in a function literal of a package-level initializer (nestedInitializer), a := that
// declares a local of its name (shadowingDefine), an x++ (incremented), a range that gives it a
// value with = (rangedPackage), an & in a function literal of a package-level initializer
// (addressInInitializer), an & through an import's alias in a package-level initializer of another
// package (aliasedAddress), a call of a pointer-receiver method (pointerMethod), and a call on it
// beside a local of its name whose type has a value-receiver method of the call's name
// (shadowedPair), which fails at that call and not at the := after it. A call of a value-receiver
// method of its declared type (valueMethod) and a package-level function literal that only reads
// it (readInLiteral) do not write it; their defined-string variables remain readable.
//
// A local takes each value an assignment gives it, in a function literal too (assignedLocal), and
// each element a range gives it with = (rangedLocal). A send that reads it fails where the code
// takes its address (addressedLocal), calls a pointer-receiver method on it (pointerLocal) or a
// value-receiver method an embedded field promotes (promotedLocal), and reads it where the method
// is declared directly on its declared type with a value receiver (valueLocal).
func TestTheClaimsWalkFindsEachFormThatWritesAVariable(t *testing.T) {
	t.Parallel()
	const head = "package store\n\nimport \"fmt\"\n\nvar _ = fmt.Sprintf\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\n\n"
	const where = "var Where = \" where token = $1\"\n\n"
	const many = "func many(ctx any, tx querier) { tx.Query(ctx, \"select token from claims\"+Where) }\n"
	const clause = "type clause string\n\n"
	const manyClause = "func many(ctx any, tx querier) { tx.Query(ctx, \"select token from claims\"+string(Where)) }\n"
	for _, tc := range []struct {
		name, source string
		// other is the source of internal/other, which the main package imports too, "" for none.
		other string
		// want is each text the walk's error must hold, made with the path:line of the first line
		// of the store's or the other package's source that holds a marker; texts, where want is
		// nil, is each text the walk must list for each key.
		want  func(store, other func(marker string) string) []string
		texts map[string][]string
	}{
		{
			name: "nestedInitializer",
			source: where + `var _ = func() int {
	return func() int {
		Where = ""
		return 0
	}()
}()

` + many,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Where, which internal/store declaration _ gives a value the walk does not read at " + store(`Where = ""`)}
			},
		},
		{
			name: "shadowingDefine",
			source: where + `func shadow() {
	Where := ""
	_ = Where
}

` + many,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Where, which internal/store shadow gives a value the walk does not read at " + store(`Where := ""`)}
			},
		},
		{
			name: "incremented",
			source: `var Limit = 10

func bump() { Limit++ }

func many(ctx any, tx querier) { tx.Query(ctx, fmt.Sprintf("select token from claims limit %d", Limit)) }
`,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Limit, which internal/store bump gives a value the walk does not read at " + store("Limit++")}
			},
		},
		{
			name: "rangedPackage",
			source: where + `func ranged() {
	for _, Where = range []string{""} {
	}
}

` + many,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Where, which internal/store ranged gives a value the walk does not read at " + store("for _, Where = range")}
			},
		},
		{
			name: "addressInInitializer",
			source: where + `var _ = func() int {
	p := &Where
	*p = ""
	return 0
}()

` + many,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Where, which internal/store declaration _ gives a value the walk does not read at " + store("p := &Where")}
			},
		},
		{
			name:   "aliasedAddress",
			source: where + many,
			other: `package other

import st "example/internal/store"

var _ = func() int {
	p := &st.Where
	*p = ""
	return 0
}()
`,
			want: func(store, other func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Where, which internal/other declaration _ gives a value the walk does not read at " + other("p := &st.Where")}
			},
		},
		{
			name: "pointerMethod",
			source: clause + `func (c *clause) clear() { *c = "" }

var Where clause = " where token = $1"

func clearWhere() { Where.clear() }

` + manyClause,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Where, which internal/store clearWhere gives a value the walk does not read at " + store("Where.clear()")}
			},
		},
		{
			name: "shadowedPair",
			source: `type sqlText string

func (t *sqlText) Set(s string) { *t = sqlText(s) }

type plain struct{ text string }

func (p plain) Set(s string) { _ = s }

var Where sqlText = " where token = $1"

func reset() {
	Where.Set("")
	Where := plain{text: ""}
	Where.Set("")
}

` + manyClause,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " a text that reads the package-level variable Where, which internal/store reset gives a value the walk does not read at " + store(`Where.Set("")`)}
			},
		},
		{
			name: "valueMethod",
			source: clause + `func (c clause) String() string { return string(c) }

var Where clause = " where token = $1"

func describe() string { return Where.String() }

` + manyClause,
			texts: map[string][]string{"internal/store many 1": {"select token from claims where token = $1"}},
		},
		{
			name:   "readInLiteral",
			source: clause + "var Where clause = \" where token = $1\"\n\nvar whereLength = func() int { return len(Where) }()\n\n" + manyClause,
			texts:  map[string][]string{"internal/store many 1": {"select token from claims where token = $1"}},
		},
		{
			name: "assignedLocal",
			source: `func one(ctx any, tx querier, byIssue bool) {
	where := " where token = $1"
	if byIssue {
		where = " where issue = $1"
	}
	reset := func() { where = "" }
	reset()
	tx.Query(ctx, "select token from claims"+where)
}
`,
			texts: map[string][]string{"internal/store one 1": {
				"select token from claims",
				"select token from claims where issue = $1",
				"select token from claims where token = $1",
			}},
		},
		{
			name: "rangedLocal",
			source: `func one(ctx any, tx querier) {
	where := " where token = $1"
	for _, where = range []string{" where issue = $1"} {
	}
	tx.Query(ctx, "select token from claims"+where)
}
`,
			texts: map[string][]string{"internal/store one 1": {
				"select token from claims where issue = $1",
				"select token from claims where token = $1",
			}},
		},
		{
			name: "addressedLocal",
			source: `func one(ctx any, tx querier) {
	where := " where token = $1"
	p := &where
	*p = ""
	tx.Query(ctx, "select token from claims"+where)
}
`,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store one sends at " + store("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a write through its address) at " + store("p := &where")}
			},
		},
		{
			name: "pointerLocal",
			source: clause + `func (c *clause) clear() { *c = "" }

func one(ctx any, tx querier) {
	var where clause = " where token = $1"
	where.clear()
	tx.Query(ctx, "select token from claims"+string(where))
}
`,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store one sends at " + store("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a method called on it, which can write it through its address) at " + store("where.clear()")}
			},
		},
		{
			name: "valueLocal",
			source: clause + `func (c clause) String() string { return string(c) }

func one(ctx any, tx querier) {
	var where clause = " where token = $1"
	_ = where.String()
	tx.Query(ctx, "select token from claims"+string(where))
}
`,
			texts: map[string][]string{"internal/store one 1": {"select token from claims where token = $1"}},
		},
		{
			name: "promotedLocal",
			source: `type inner struct{ n int }

func (i inner) describe() string { return "" }

type query struct {
	inner
	text string
}

func one(ctx any, tx querier) {
	q := query{text: "select token from claims where token = $1"}
	_ = q.describe()
	tx.Query(ctx, q.text)
}
`,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store one sends at " + store("tx.Query") + " a text that", "(a method called on it, which can write it through its address) at " + store("q.describe()")}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := head + tc.source
			root := t.TempDir()
			plantFile(t, root, "go.mod", "module example\n")
			imports := "_ \"example/internal/store\""
			if tc.other != "" {
				imports = "_ \"example/internal/other\"\n\t" + imports
				plantFile(t, root, filepath.Join("internal", "other", "other.go"), tc.other)
			}
			plantFile(t, root, filepath.Join("cmd", "planted", "main.go"), "package main\n\nimport (\n\t"+imports+"\n)\n\nfunc main() {}\n")
			plantFile(t, root, filepath.Join("internal", "store", "planted.go"), source)
			store := func(marker string) string {
				return plantedAt(t, source, filepath.Join(root, "internal", "store", "planted.go"), marker)
			}
			other := func(marker string) string {
				return plantedAt(t, tc.other, filepath.Join(root, "internal", "other", "other.go"), marker)
			}
			result, err := claimwalk.Walk(root, "claims")
			if tc.want != nil {
				if err == nil {
					t.Fatalf("the walk passed, finding %v", result.Statements)
				}
				for _, want := range tc.want(store, other) {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the walk failed with\n\t%s\nwant it to hold %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for _, statement := range result.Statements {
				got[statement.Key()] = append(got[statement.Key()], statement.Text)
			}
			for key, want := range tc.texts {
				texts := slices.Sorted(slices.Values(got[key]))
				if wanted := slices.Sorted(slices.Values(want)); !slices.Equal(texts, wanted) {
					t.Errorf("the walk read %s as\n\t%s\nwant\n\t%s", key, strings.Join(texts, "\n\t"), strings.Join(wanted, "\n\t"))
				}
			}
		})
	}
}

// Package string variables are not source-only text: embeddedString is filled by //go:embed,
// constantInitializer can be set by linker -X despite its constant initializer, and uninitialized
// has no initializer. stringConversion is still plain string. namedNoInitializer has a safe type
// but no initializer for the walk to read.
// variableInitializer and functionBuiltReadsReplaceable check recursive inputs; the latter states
// query's defined string type so that its replaceable input, not query, refuses the send.
// unclassifiedInitializer and formattedInitializer refuse outside calls.
// lengthOfString, numericFunction and numericDirective keep numeric placeholders from hiding
// reads of a refused string variable or a non-string variable with a directive.
// Each refuses the send, including a read through a fragment, helper, collection or builder.
// linkedCollection and linkedJoin read a non-string //go:linkname variable; specDirective and
// declarationDirective cover both doc comment groups and an arbitrary //go: directive.
func TestTheClaimsWalkRefusesToolchainPackageValues(t *testing.T) {
	t.Parallel()
	const head = `package store

import (
	_ "embed"
	format "fmt"
	kind "example/internal/kinds"
	"strings"
	"strconv"
	_ "unsafe"
)

type querier interface{ Query(any, string, ...any) (any, error) }

`
	for _, tc := range []struct {
		name, declaration, body string
	}{
		{
			name: "embeddedString",
			declaration: `//go:embed planted.sql
var query string
`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, query) }`,
		},
		{
			name:        "constantInitializer",
			declaration: `var query = "select token from claims"`,
			body:        `func many(ctx any, tx querier) { tx.Query(ctx, query) }`,
		},
		{
			name:        "uninitialized",
			declaration: `var query string`,
			body:        `func many(ctx any, tx querier) { tx.Query(ctx, "select token from claims"+query) }`,
		},
		{
			name:        "stringConversion",
			declaration: `var query = string("select token from claims")`,
			body:        `func many(ctx any, tx querier) { tx.Query(ctx, query) }`,
		},
		{
			name: "namedNoInitializer",
			declaration: `type sqlText string
var query sqlText`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, string(query)) }`,
		},
		{
			name: "variableInitializer",
			declaration: `var replaceable = "select token from claims"
var query = replaceable`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, query) }`,
		},
		{
			name: "functionBuiltReadsReplaceable",
			declaration: `type sqlText string
var replaceable = "select token from claims"
func build() string { return replaceable }
var query = sqlText(build())`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, string(query)) }`,
		},
		{
			name:        "unclassifiedInitializer",
			declaration: `var query string = strings.Join([]string{"select token from claims"}, "")`,
			body:        `func many(ctx any, tx querier) { tx.Query(ctx, query) }`,
		},
		{
			name:        "formattedInitializer",
			declaration: `var query = format.Sprintf("%s", "select token from claims")`,
			body:        `func many(ctx any, tx querier) { tx.Query(ctx, query) }`,
		},
		{
			name:        "lengthOfString",
			declaration: `var query = "select token from claims"`,
			body:        `func many(ctx any, tx querier) { tx.Query(ctx, "select token from claims limit "+strconv.Itoa(len(query))) }`,
		},
		{
			name: "numericFunction",
			declaration: `var query = "select token from claims"
func width() int { return len(query) }`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, "select token from claims limit "+strconv.Itoa(width())) }`,
		},
		{
			name: "numericDirective",
			declaration: `//go:linkname query example/elsewhere.limit
var query int`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, "select token from claims limit "+strconv.Itoa(query)) }`,
		},
		{
			name:        "throughFragment",
			declaration: `var query = "select token from claims"`,
			body: `func fragment() string { return query }
func many(ctx any, tx querier) { tx.Query(ctx, fragment()) }`,
		},
		{
			name:        "throughHelper",
			declaration: `var query = "select token from claims"`,
			body: `func helper(ctx any, tx querier, text string) { tx.Query(ctx, text) }
func many(ctx any, tx querier) { helper(ctx, tx, query) }`,
		},
		{
			name:        "throughCollection",
			declaration: `var query = "select token from claims"`,
			body: `func many(ctx any, tx querier) {
	for _, text := range []string{query} { tx.Query(ctx, text) }
}`,
		},
		{
			name:        "throughBuilder",
			declaration: `var query = "select token from claims"`,
			body: `func built() string {
	parts := make([]string, 1)
	parts[0] = query
	return strings.Join(parts, "")
}
func many(ctx any, tx querier) { tx.Query(ctx, built()) }`,
		},
		{
			name:        "constantLookingExpression",
			declaration: `var query = " or true"`,
			body:        `func many(ctx any, tx querier) { tx.Query(ctx, "select token from claims where token = $1"+(query+"")) }`,
		},
		{
			name: "linkedCollection",
			declaration: `//go:linkname query example/elsewhere.queries
var query []string
`,
			body: `func many(ctx any, tx querier) {
	for _, text := range query { tx.Query(ctx, text) }
}`,
		},
		{
			name: "linkedJoin",
			declaration: `//go:linkname query example/elsewhere.queries
var query = []string{"select token from claims"}
`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, strings.Join(query, "")) }`,
		},
		{
			name: "specDirective",
			declaration: `var (
	//go:linkname query example/elsewhere.queries
	query = []string{"select token from claims"}
)`,
			body: `func many(ctx any, tx querier) {
	for _, text := range query { tx.Query(ctx, text) }
}`,
		},
		{
			name: "declarationDirective",
			declaration: `// A directive can appear after other documentation.
//go:custom query
var query = []string{"select token from claims"}
`,
			body: `func many(ctx any, tx querier) { tx.Query(ctx, strings.Join(query, "")) }`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := head + tc.declaration + "\n\n" + tc.body + "\n"
			root, path := plantStore(t, source)
			plantFile(t, root, filepath.Join("internal", "kinds", "kinds.go"), "package kinds\n\ntype Text string\n")
			plantFile(t, root, filepath.Join("internal", "store", "planted.sql"), "select token from claims")
			result, err := claimwalk.Walk(root, "claims")
			if err == nil {
				t.Fatalf("the walk accepted a toolchain-supplied package value and listed %v", result.Statements)
			}
			marker := "tx.Query"
			if tc.name == "throughHelper" {
				marker = "helper(ctx, tx, query)"
			}
			at := plantedAt(t, source, path, marker)
			if !strings.Contains(err.Error(), "many sends at "+at) {
				t.Errorf("the walk refused with %v, want the send in many at %s", err, at)
			}
			var unread *claimwalk.UnreadUses
			if errors.As(err, &unread) {
				t.Errorf("the walk refused only an unread use, not the send: %v", err)
			}
		})
	}
}

// Package constants remain readable, whether plainConstant is a string constant or namedConstant
// has a named string type. Both sends must be listed with the same complete SQL text.
func TestTheClaimsWalkReadsPackageStringConstants(t *testing.T) {
	t.Parallel()
	root, _ := plantStore(t, `package store

type querier interface{ Query(any, string, ...any) (any, error) }
type sqlText string

const plainConstant string = "select token from claims"
const namedConstant sqlText = "select token from claims"

func plain(ctx any, tx querier) { tx.Query(ctx, plainConstant) }
func named(ctx any, tx querier) { tx.Query(ctx, string(namedConstant)) }
`)
	result, err := claimwalk.Walk(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, statement := range result.Statements {
		got[statement.Key()] = statement.Text
	}
	want := map[string]string{
		"internal/store plain 1": "select token from claims",
		"internal/store named 1": "select token from claims",
	}
	if !maps.Equal(got, want) {
		t.Errorf("the walk listed %v, want %v", got, want)
	}
}

// A defined string type, not the initializer's shape, makes cached SQL readable. sourceCall and
// convertedCall cover a function call with an explicit type and a whole-initializer conversion;
// literalCall covers a function literal. namedInput reads another safely typed variable.
// namedString, namedConversion and importedNamedString keep literal and imported-underlying-type
// controls readable too. Every case lists the complete text "select token from claims".
func TestTheClaimsWalkReadsCachedFunctionBuiltStrings(t *testing.T) {
	t.Parallel()
	for _, declaration := range []string{
		`func build() sqlText { return "select token from claims" }
var query sqlText = build() // sourceCall`,
		`func build() string { return "select token from claims" }
var query = sqlText(build()) // convertedCall`,
		`var query = sqlText(func() string { return "select token from claims" }()) // literalCall`,
		`func build() string { return "select token from claims" }
var built = sqlText(build())
var query sqlText = built // namedInput`,
		`var query sqlText = "select token from claims" // namedString`,
		`var query = sqlText("select token from claims") // namedConversion`,
		`type importedText kind.Text
var query importedText = "select token from claims" // importedNamedString`,
	} {
		t.Run(declaration, func(t *testing.T) {
			t.Parallel()
			root, _ := plantStore(t, "package store\n\nimport kind \"example/internal/kinds\"\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\ntype sqlText string\n\n"+
				declaration+"\n\nfunc many(ctx any, tx querier) { tx.Query(ctx, string(query)) }\n")
			plantFile(t, root, filepath.Join("internal", "kinds", "kinds.go"), "package kinds\n\ntype Text string\n")
			result, err := claimwalk.Walk(root, "claims")
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Statements) != 1 || result.Statements[0].Key() != "internal/store many 1" ||
				result.Statements[0].Text != "select token from claims" {
				t.Errorf("the walk listed %v, want many's complete cached SQL", result.Statements)
			}
		})
	}
}

// foldedSourceCall (H), foldedLiteralCall (K), foldedMultiAssign (M beside L) and variableRead
// (I reading A) are the four forms the compiler can fold and the linker's -X can replace on
// go1.27.3. Each plain-string variable refuses its send, regardless of its initializer.
// unstatedType refuses even a call returning a defined string type: the declaration does not
// state that type. outsideType refuses a type the input cannot read. aliasString, aliasChain and
// aliasDefined refuse aliases, including an alias of a defined type. convertedReplaceable reads
// x's safe initializer and refuses through the plain-string y it reads, naming y rather than x.
// partialConversion refuses a defined-string conversion that is not the whole initializer.
func TestTheClaimsWalkRefusesPackageValuesWithoutAStatedDefinedStringType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, declaration, expression, refused string
	}{
		{"foldedSourceCall", `var H = mk()`, "H", "H"},
		{"foldedLiteralCall", `var K = func() string { return "select token from claims" }()`, "K", "K"},
		{"foldedMultiAssign", `var L, M = "l", mk()`, "M", "M"},
		{"variableRead", `var A = mk()
var I = A`, "I", "I"},
		{"unstatedType", `func f() sqlText { return "select token from claims" }
var x = f()`, "string(x)", "x"},
		{"outsideType", `var x = otherpkg.F()`, "x", "x"},
		{"aliasString", `type sqlAlias = string
var x sqlAlias = mk()`, "x", "x"},
		{"aliasChain", `type firstAlias = string
type sqlAlias = firstAlias
var x = sqlAlias(mk())`, "x", "x"},
		{"aliasDefined", `type sqlAlias = sqlText
var x sqlAlias = sqlAlias(mk())`, "string(x)", "x"},
		{"convertedReplaceable", `var y = mk()
var x sqlText = sqlText(y)`, "string(x)", "y"},
		{"partialConversion", `var x = sqlText(mk()) + sqlText("")`, "string(x)", "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := `package store

import otherpkg "outside.example/text"

type querier interface{ Query(any, string, ...any) (any, error) }
type sqlText string

func mk() string { return "select token from claims" }

` + tc.declaration + "\n\nfunc many(ctx any, tx querier) { tx.Query(ctx, " + tc.expression + ") }\n"
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err == nil {
				t.Fatalf("the walk accepted %s and listed %v", tc.name, result.Statements)
			}
			for _, want := range []string{
				"many sends at " + plantedAt(t, source, path, "tx.Query"),
				"reads the package-level variable internal/store." + tc.refused + " declared at ",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the walk refused with %v, want %q", err, want)
				}
			}
			var unread *claimwalk.UnreadUses
			if errors.As(err, &unread) {
				t.Errorf("the walk refused only an unread use, not the send: %v", err)
			}
		})
	}
}
