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
	plantFile(t, root, "go.mod", "module example\n\ngo 1.27.3\n")
	plantFile(t, root, filepath.Join("cmd", "planted", "main.go"), "package main\n\nimport _ \"example/internal/store\"\n\nfunc main() {}\n")
	path := filepath.Join("internal", "store", "planted.go")
	plantFile(t, root, path, source)
	return root, filepath.Join(root, path)
}

// plantFile writes content under root. Versionless planted modules use the
// daemon's language version; an explicit go directive is preserved.
func plantFile(t *testing.T, root, name, content string) {
	t.Helper()
	if filepath.Base(name) == "go.mod" {
		hasVersion := false
		for line := range strings.SplitSeq(content, "\n") {
			if words := strings.Fields(line); len(words) > 0 && words[0] == "go" {
				hasVersion = true
				break
			}
		}
		if !hasVersion {
			content += "\ngo 1.27.3\n"
		}
	}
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

// The walk reads SSA values: initializers, zero values, assignments, +=, multiple assignments,
// local multi-result calls, named results and explicit or bare returns. Branches and switches
// contribute each alternative, whatever their conditions, and a function no code calls takes every
// branch.
//
// Each statement's texts hold every text its code can send, and can hold texts it cannot: each
// read of a value is a free choice (twice, keptTables, throughLocal). A value is read as it stands
// at the send: mixed sends the project-then-issue query, closureTwice reads the value its closure
// wrote, and a deferred write runs after the send (inDefer). swapped holds the three pairs its
// switch assigns.
//
// paired holds the two pairs its assignments give together, and unpaired the four pairs its two
// conditions give. pairedBefore sends its alias's token text with the later issue clause,
// pairedInClosure the pair its closure assigns, and pairedShadow its outer pair, which a shadowing
// block leaves. A comma-ok assertion that holds gives its value (asserted).
//
// Finite ranges read literal elements, appended elements, helper returns and caller arguments:
// tables, finiteTables, assembled, carried, clearHolders, callsRangedOver, rangedBeside,
// rangedUpdate and looped. A statement lists only its texts that read claims, and only after every
// text is fully read: finiteTables, renamed, carried and clearHolders drop their texts of other
// tables, and clearIssue, clearChange, carriedPlan and clearRows read their finite inputs. The
// clearRows shape includes declared-string parameters, typed methods, receiver binding and string
// conversions, matching clearIssueBy.relatedRows. renamed and fieldRead read struct-literal
// fields. byType and byIssueType each resolve read from the receiver's declared type,
// tokenReader's and issueReader's.
//
// Known numeric and boolean values are formatted as Go formats them (rangeIndex); unknown ones
// remain placeholders (limited, present). Every readable clause function is expanded, even when
// its returns contain no table name: clearClaimsOfTree holds the predicate its argument selects,
// and broadened holds both the bounded query and the query with "or true". Unknown
// suffixes are refusal controls in
// TestTheClaimsWalkRefusesUnknownPartsInListedSQL. Shadowed address-taken variables do not poison
// another variable of the same name (shadowed). SQL's '{}' is a literal, not an unread placeholder.
//
// strings.Join reads the sequence each reading takes of its collection: joinedParts holds the
// whole-table text and the text one branch's append bounds, and joinedLiteral the text its
// literal joins. strings.ReplaceAll gives the text Go computes
// (quotedOnce). A builder whose arguments the walk knows is run as Go runs it where the rule of
// every value cannot read it (built): heldClause ranges over a package-level list of struct
// literals and appends under a condition, as record's pauseFreeClause does. heldFree and
// standsAtStep state their defined string type; standsAtStep fills a slice by index from an
// append of two package-level lists, as record's issueStandsAtStepSQL does. Their text is listed.
// A fragment function that calls itself is run, where its count is a literal, to the text that
// count gives (nestedThrice); TestTheClaimsWalkFailsWhereItCannotRead holds the count the walk
// does not know. A value-receiver method of a declared string type called on one of its constants
// takes that constant as its receiver and gives the text it selects (matchedByKey,
// matchedByTree), as record's clearedIssue.relatedRows() does; on a receiver the walk does not
// know, or one a function writes, the send fails (TestTheClaimsWalkRefusesUnknownPartsInListedSQL).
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
		_ = selection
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
			"select issue from claims where token = $1",
			"select token from claims",
			"select token from claims where issue = $1",
		},
		"internal/store inDefer 1": {
			"select token from claims where token = $1",
		},
		"internal/store switchedType 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store asserted 1": {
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
			"select token from claims where project = $1 union select token from claims where issue = $1",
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
			"select token from claims where position = 0",
			"select token from claims where position = 1",
		},
		"internal/store byType 1": {
			"select token from claims where token = $1",
		},
		"internal/store byIssueType 1": {
			"select issue from claims where issue = $1",
		},
		"internal/store clearClaimsOfTree 1": {
			"delete from claims where issue in (select key from issues where tree = $1)",
		},
		"internal/store broadened 1": {
			"select token from claims where token = $1",
			"select token from claims where token = $1 or true",
		},
		"internal/store closureTwice 1": {
			"select token from claims where issue = $1 union select token from claims where issue = $1",
		},
		"internal/store paired 1": {
			"select issue from claims where issue = $1",
			"select token from claims where token = $1",
		},
		"internal/store unpaired 1": {
			"select issue from claims where issue = $1",
			"select issue from claims where project = $1",
			"select token from claims where project = $1",
			"select token from claims where token = $1",
		},
		"internal/store pairedBefore 1": {
			"select token from claims where issue = $1",
		},
		"internal/store pairedInClosure 1": {
			"select issue from claims where issue = $1",
		},
		"internal/store pairedShadow 1": {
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
		for _, text := range want[key] {
			if !slices.Contains(texts, text) {
				t.Errorf("the walk read %s as\n\t%s\nwhich does not hold\n\t%s", key, strings.Join(texts, "\n\t"), text)
			}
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

// The walk fails at the send, naming it and the value it cannot read, wherever it cannot read a
// text of claims, and never lists what it could not read as text: a read that descends past
// maxDepth, through a fragment function that calls itself a number of times the walk does not
// know; a send whose texts outnumber maxCombinations, with the count; and a variable a loop grows
// by reading itself. A send that shows no table text fails wherever a part of its text can hold
// any (claimwalk's package doc), so an unknown value never passes as one that reads no table: a
// strings.Builder's text, a strings.Join of a collection the walk cannot read as one sequence (one
// an unknown element write changes, one a channel gives), and as the whole text an element of a
// []string parameter that a caller gives as a field or whose function the source names as a value,
// a query written through its address, a parameter's field, a parameter map's and slice's element,
// a receive, a result of a call outside the walk, a package-level comma-ok value and a range's key
// over a map. A literal a readable statement holds that reaches such a part too fails there:
// through a builder, a receive, a helper's parameter and nested helpers. A send whose text reads a
// local fails where the code takes its address, passes it to a function or calls a pointer method
// on it, naming that place; one that reads a package-level variable a function assigns names the
// variable and the assignment. Readable uses of the same constant, local or fragment function hide
// none. A walk that fails on uses alone that no send reads (claimwalk.UnreadUses), a fragment's
// parameter written to a builder that is never sent, still returns every statement it read; any
// other failure returns none.
func TestTheClaimsWalkFailsWhereItCannotRead(t *testing.T) {
	t.Parallel()
	const head = "package store\n\n" +
		"import (\n\t\"fmt\"\n\t\"strings\"\n)\n\n" +
		"var _, _ = fmt.Sprintf, strings.Join\n\n" +
		"type querier interface {\n\tQuery(any, string, ...any) (any, error)\n\tExec(any, string, ...any) (any, error)\n}\n\n"
	// tooMany is a send whose text joins a part that each of conditions independent conditions
	// chooses, so it combines 1<<conditions ways. claimwalk's maxCombinations (1024) takes 10
	// bits, so 11 conditions give 2048 texts, more than the bound.
	const conditions = 11
	var tooMany, parameters, parts strings.Builder
	for i := range conditions {
		fmt.Fprintf(&parameters, ", c%d", i)
		fmt.Fprintf(&parts, "+by%d", i)
	}
	fmt.Fprintf(&tooMany, "func tooMany(ctx any, tx querier%s bool) {\n", parameters.String())
	for i := range conditions {
		fmt.Fprintf(&tooMany, "\tby%[1]d := \"\"\n\tif c%[1]d {\n\t\tby%[1]d = \" and c%[1]d\"\n\t}\n", i)
	}
	fmt.Fprintf(&tooMany, "\ttx.Query(ctx, \"select 1 from claims where true\"%s)\n}\n", parts.String())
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
				return []string{"internal/store deep sends at " + at("t.Query") + " ", "maxDepth (64)"}
			},
		},
		{
			name:   "texts that combine more ways than the walk's bound",
			source: tooMany.String(),
			want: func(at func(string) string) []string {
				return []string{"internal/store tooMany sends at " + at("tx.Query") + " ", " " + strconv.Itoa(1<<conditions) + " combinations, more than maxCombinations"}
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
				return []string{"internal/store copied sends at " + at("tx.Query(ctx, b.String())") + " ", "{b.String()}"}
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
				return []string{"internal/store builtTwice sends at " + at("tx.Query(ctx, b.String())") + " ", "{b.String()}"}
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
				return []string{"internal/store mixed sends at " + at("tx.Query(ctx, sql.String())") + " ", "{sql.String()}"}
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
				return []string{"internal/store mixed sends at " + at("tx.Query(ctx, sql.String())") + " ", "{sql.String()}"}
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
				return []string{"internal/store built sends at " + at("t.Query(ctx, b.String())") + " ", "{b.String()}"}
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
				return []string{"internal/store joined sends at " + at("t.Query(ctx, strings.Join") + " ", "{strings.Join()}"}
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
				return []string{"internal/store joinedWritten sends at " + at("t.Query(ctx, strings.Join") + " ", "{strings.Join()}"}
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
				return []string{"internal/store addressed sends at " + at("tx.Query") + " ", "{where}", at("empty(&where)") + ","}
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
				return []string{"internal/store kept sends at " + at("tx.Query") + " ", "{where}", at("p := &where") + ","}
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
				return []string{"internal/store method sends at " + at("tx.Query") + " ", "{where}", at("where.clear()") + ","}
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
				return []string{"internal/store packaged sends at " + at("tx.Query") + " ", "internal/store.where", at(`where = ""`) + ","}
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
				return []string{"internal/store fromConfig sends at " + at("runAll(ctx, tx, c.statements)") + " "}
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
				return []string{"internal/store runAll sends at " + at("tx.Exec(ctx, statement)") + " ", "{statement}", at("var runner = runAll")}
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
				return []string{"internal/store addressedSent sends at " + at("tx.Exec(ctx, q)") + " ", "{q}", at("fill(&q)") + ","}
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
				return []string{"internal/store fieldSent sends at " + at("tx.Exec(ctx, j.sql)") + " ", "{j.sql}"}
			},
		},
		{
			name: "a map element sent whole",
			source: `func mapSent(ctx any, tx querier, queries map[string]string, name string) {
	tx.Exec(ctx, queries[name])
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store mapSent sends at " + at("tx.Exec(ctx, queries[name])") + " "}
			},
		},
		{
			name: "a slice element sent whole",
			source: `func sliceSent(ctx any, tx querier, queries []string) {
	tx.Exec(ctx, queries[0])
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store sliceSent sends at " + at("tx.Exec(ctx, queries[0])") + " "}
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
				return []string{"internal/store receiveSent sends at " + at("tx.Exec(ctx, q)") + " "}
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
				return []string{"internal/store outsideSent sends at " + at("tx.Exec(ctx, q)") + " ", "{strings.Cut()}"}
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
				return []string{"internal/store packageSent sends at " + at("tx.Exec(ctx, packageQuery)") + " ", "internal/store.packageQuery", at("var packageQuery") + ","}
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
				return []string{"internal/store other sends at " + at("tx.Query(ctx, <-queue)") + " "}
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
				return []string{"internal/store grown sends at " + at("tx.Query(ctx, q)") + " "}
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
				return []string{"internal/store mapKey sends at " + at("tx.Query") + " ", "{where}"}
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

// SSA proves each value these sends can carry, and the walk lists exactly those texts: the test
// checks that the walk lists these statements and no other, each at its key and line with those
// texts and no other. A cycle of locals that copies one constant reads that constant, directly or
// through a fragment function's return (cycle, throughCyclic). A function literal called only
// statically reads the argument of each call, listed at that call (literal, literalSent, other),
// and so does a helper that calls itself, directly or through another, with its own parameter
// (throughAgain, throughFirst, throughSecond). A call of an interface method reads every input
// method that answers it (either). An increment, an assignment by another operator and the zero
// value of an int give known numbers, which a format reads. A long constant expression is one
// constant, sent or returned (long, throughLong). A local map, slice or struct written with a
// constant before the send gives that constant (mapped, sliced, fielded). A package initializer
// builds clause from kinds before any function can run change, so clause holds the initializer's
// one text (built). A conversion to another interface type with the same methods keeps the value's
// dynamic type, so a comma-ok assertion of that type holds, read directly (named) or by running
// the function, which make needs (executed).
func TestTheClaimsWalkReadsTheValuesSSAProves(t *testing.T) {
	t.Parallel()
	const head = "package store\n\n" +
		"import (\n\t\"fmt\"\n\t\"strings\"\n)\n\n" +
		"var _, _ = fmt.Sprintf, strings.Join\n\n" +
		"type querier interface {\n\tQuery(any, string, ...any) (any, error)\n\tExec(any, string, ...any) (any, error)\n}\n\n"
	long := `"select token from claims where true"` + strings.Repeat(` + " and true"`, 70)
	longText := "select token from claims where true" + strings.Repeat(" and true", 70)
	// listed is a statement's key and a marker of the planted line it is listed at.
	type listed struct{ key, marker string }
	for _, tc := range []struct {
		name, source string
		// want is every statement the walk lists and its texts; nil for none.
		want map[listed][]string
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
			want: map[listed][]string{{"internal/store cycle 1", "t.Query"}: {"select token from claims where token = $1"}},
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
			want: map[listed][]string{
				{"internal/store literal 1", `read("")`}:                  {"select token from claims"},
				{"internal/store literal 2", `read(" where token = $1")`}: {"select token from claims where token = $1"},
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
			want: map[listed][]string{{"internal/store incremented 1", "tx.Query"}: {
				"select token from claims where token = $1",
				"select token from claims where token = $2",
			}},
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
			want: map[listed][]string{{"internal/store multiplied 1", "tx.Query"}: {
				"select token from claims where true limit 10",
				"select token from claims where true limit 20",
			}},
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
			want: map[listed][]string{{"internal/store zero 1", "tx.Query"}: {
				"select token from claims where true limit 0",
				"select token from claims where true limit 10",
			}},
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
			want: map[listed][]string{
				{"internal/store one 1", "tx.Query(ctx, selection"}: {"select token from claims where token = $1"},
				{"internal/store other 1", "run(selection)"}:        {"select token from claims"},
			},
		},
		{
			name: "a builder over a package collection a function writes after initialization",
			source: `var kinds = []string{"token"}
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
			want: map[listed][]string{{"internal/store built 1", "tx.Exec"}: {"select token from claims where kind in ('token')"}},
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
			want: map[listed][]string{{"internal/store throughCyclic 1", "tx.Query"}: {
				"select token from claims where issue = (select issue from claims where token = $1)",
				"select token from claims where true",
			}},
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
			want: map[listed][]string{{"internal/store throughAgain 1", `again(ctx, tx, "token = $1", true)`}: {"select token from claims where token = $1"}},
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
			want: map[listed][]string{
				{"internal/store throughFirst 1", `first(ctx, tx, "token = $1", true)`}: {"select token from claims where token = $1"},
				{"internal/store throughSecond 1", `second(ctx, tx, "issue = $1")`}:     {"select token from claims where issue = $1"},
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
			want: map[listed][]string{{"internal/store either 1", "k.read("}: {
				"select issue from claims where token = $1",
				"select token from claims where token = $1",
			}},
		},
		{
			name:   "a long text",
			source: "func long(ctx any, t querier) {\n\tt.Query(ctx, " + long + ")\n}\n",
			want:   map[listed][]string{{"internal/store long 1", "t.Query"}: {longText}},
		},
		{
			name: "a long fragment function's return",
			source: "func longClaims() string {\n\treturn " + long + "\n}\n\n" +
				"func throughLong(ctx any, t querier) {\n\tt.Query(ctx, longClaims())\n}\n",
			want: map[listed][]string{{"internal/store throughLong 1", "t.Query"}: {longText}},
		},
		{
			name: "a map element written with claims text",
			source: `func mapped(ctx any, t querier) {
	queries := map[string]string{}
	queries["read"] = "select token from claims where token = $1"
	t.Query(ctx, queries["read"])
}
`,
			want: map[listed][]string{{"internal/store mapped 1", `t.Query(ctx, queries["read"])`}: {"select token from claims where token = $1"}},
		},
		{
			name: "a slice element written with claims text",
			source: `func sliced(ctx any, t querier) {
	queries := make([]string, 1)
	queries[0] = "select issue from claims where token = $1"
	t.Query(ctx, queries[0])
}
`,
			want: map[listed][]string{{"internal/store sliced 1", "t.Query(ctx, queries[0])"}: {"select issue from claims where token = $1"}},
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
			want: map[listed][]string{{"internal/store fielded 1", "t.Query(ctx, q.read)"}: {"select role from claims where token = $1"}},
		},
		{
			name: "an interface name change keeps the dynamic type",
			source: `type box any

func named(ctx any, tx querier) {
	var raw any = " where token = $1"
	suffix, _ := box(raw).(string)
	tx.Query(ctx, "select token from claims"+suffix)
}

func executed(ctx any, tx querier) {
	parts := make([]string, 1)
	parts[0] = " where issue = $1"
	var raw any = parts[0]
	tail, _ := box(raw).(string)
	tx.Query(ctx, "select token from claims"+tail)
}
`,
			want: map[listed][]string{
				{"internal/store named 1", `"select token from claims"+suffix`}:  {"select token from claims where token = $1"},
				{"internal/store executed 1", `"select token from claims"+tail`}: {"select token from claims where issue = $1"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := head + tc.source
			root, path := plantStore(t, source)
			result, err := claimwalk.Walk(root, "claims")
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for _, statement := range result.Statements {
				at := statement.Key() + " at " + statement.File + ":" + strconv.Itoa(statement.Line)
				got[at] = append(got[at], statement.Text)
			}
			want := map[string][]string{}
			for statement, texts := range tc.want {
				want[statement.key+" at "+plantedAt(t, source, path, statement.marker)] = slices.Sorted(slices.Values(texts))
			}
			for at := range got {
				slices.Sort(got[at])
			}
			if !maps.EqualFunc(got, want, slices.Equal) {
				t.Errorf("the walk listed %v, want %v", got, want)
			}
		})
	}
}

// A package string collection is finite only when every walked use preserves its elements and
// exposes no alias. Writes in test files are outside the source walk. An element a composite
// literal leaves out holds "", which is no claims text (sparse array, sparse slice). Uses SSA
// shows cannot write the collection keep it readable: a local of its name that SSA tells apart
// (shadowed local), a slice expression and an address whose results nothing uses (slice alias,
// address escape), and a return from a function nothing calls (returned alias). Each write, alias
// a store keeps or call outside the proof refuses the send, naming the value it reads.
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
		{name: "sparse array", declaration: `var statements = [2]string{selection}`},
		{name: "sparse slice", declaration: `var statements = []string{1: selection}`},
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
			extra: `func expose() []string { return statements }`,
		},
		{
			name: "address escape", declaration: `var statements = []string{selection}`,
			extra: `func expose() { _ = &statements }`,
		},
		{
			name: "mutating helper", declaration: `var statements = []string{selection}`,
			extra: `func change(values []string) { values[0] = "" }
func use() { change(statements) }`, refuses: true,
		},
		{
			name: "slice alias", declaration: `var statements = []string{selection}`,
			extra: `func expose() { _ = statements[:] }`,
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

// Export data supplies dependency constants without adding dependency bodies to
// the walk's input. Replaced-module aliases, target-specific constants and a
// standard-library constant without a replacement are all readable. A mutable
// dependency variable still refuses at its send.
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
		{name: "mutable variable", expr: "words.Mutable", part: "a package variable outside the input"},
		{name: "target-specific dependency constants", expr: "words.Variant"},
		{name: "dependency without a local replacement", expr: "other.GOOS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := fmt.Sprintf(`package store

import (
	"example.com/dep/words"
	other "runtime"
)

type querier interface{ Query(any, string, ...any) (any, error) }

const placeStep = words.Step

var _ = other.GOOS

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
			var got []string
			for _, statement := range result.Statements {
				got = append(got, statement.Key()+"\t"+statement.Text)
			}
			values := []string{"step"}
			if tc.expr == "words.Variant" {
				values = []string{"a", "b"}
			} else if tc.expr == "other.GOOS" {
				values = []string{"darwin", "linux"}
			}
			var want []string
			for _, value := range values {
				want = append(want, "internal/store read 1\tselect token from claims where kind = '"+value+"'")
			}
			if !slices.Equal(got, want) {
				t.Errorf("the walk listed %v, want %v", got, want)
			}
		})
	}
}

// A package-level value reads another package's collection as Go gave it, though a use elsewhere
// shares its elements, where no such use can run before the read (claimwalk's package doc): Go
// runs no function of a package that imports the reader's before it has given the reader's
// package its values, and runs a function of the reader's own package then only where its
// initializer calls it. So steps, an append of order.Order that a package-level function literal
// of store reads, holds order.Order's literal while only a package that imports store, or a
// function of store its initializer never calls, shares that slice, as record's stepPhases holds
// phase.Order's. A use that shares it in a package that does not import store could run first,
// so the send fails there.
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
		{name: "the reader's own package shares it", pkg: "store", reads: true},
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
				if err == nil || !strings.Contains(err.Error(), "sends at "+at) {
					t.Fatalf("the walk returned %v, %v; want a refusal at %s", result.Statements, err, at)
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
		// part is the unread value the error names; "" where it has no name but its expression.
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
			part:   "",
		},
		{
			name: "slice suffix",
			body: `func indexed(ctx any, tx querier, clauses []string) {
	tx.Exec(ctx, "select token from claims where token = $1"+clauses[0])
}
`,
			marker: "tx.Exec",
			part:   "",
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
			part:   "",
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
			part:   "internal/store.current",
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
// A package-level variable is read only where SSA shows no write to it outside its package
// initializer and no use of its address other than a load, and each write fails the send that
// reads it, naming the send, the variable and, where SSA stores there, the write: an assignment in
// a function literal nested in a function literal of a package-level initializer
// (nestedInitializer), an x++ (incremented), a range that gives it a value with = (rangedPackage),
// a call of a pointer-receiver method (pointerMethod), and a call on it beside a local of its name
// whose type has a value-receiver method of the call's name (shadowedPair), which fails at that
// call and not at the := after it. A write through a pointer taken in an initializer of its own
// package (addressInInitializer) or of another through an import's alias (aliasedAddress) fails
// the send too. A := that declares a local of its name (shadowingDefine) writes no package
// variable; that plain string variable refuses the send by its type. A call of a value-receiver
// method of its declared type (valueMethod) and a package-level function literal that only reads
// it (readInLiteral) do not write it; their defined-string variables remain readable. A
// defined-string variable declared with no initializer that nothing writes (zeroValue) holds its
// type's zero value, "", which no linker flag can set, so its send lists exactly the literal text.
//
// A local takes the value each path to the send gives it: assignedLocal's closure sets it to ""
// on every path before the send, so the send has that one text, and rangedLocal's range may give
// it an element with =. A send that reads it fails where the code takes its address
// (addressedLocal) or calls a pointer-receiver method on it (pointerLocal), naming that place. It
// is read where a value-receiver method is declared directly on its declared type (valueLocal) or
// promoted from an embedded field (promotedLocal): that method gets a copy and cannot write it.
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
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Where", store(`Where = ""`) + ","}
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
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Where", store("var Where") + ","}
			},
		},
		{
			name: "incremented",
			source: `var Limit = 10

func bump() { Limit++ }

func many(ctx any, tx querier) { tx.Query(ctx, fmt.Sprintf("select token from claims limit %d", Limit)) }
`,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Limit", store("Limit++") + ","}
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
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Where", store("for _, Where = range") + ","}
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
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Where"}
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
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Where"}
			},
		},
		{
			name: "pointerMethod",
			source: clause + `func (c *clause) clear() { *c = "" }

var Where clause = " where token = $1"

func clearWhere() { Where.clear() }

` + manyClause,
			want: func(store, _ func(string) string) []string {
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Where", store("Where.clear()") + ","}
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
				return []string{"internal/store many sends at " + store("tx.Query") + " ", "internal/store.Where", store(`Where.Set("")`) + ","}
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
			name:   "zeroValue",
			source: clause + "var Where clause\n\n" + manyClause,
			texts:  map[string][]string{"internal/store many 1": {"select token from claims"}},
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
			// reset runs before every send, so where is "" there.
			texts: map[string][]string{"internal/store one 1": {"select token from claims"}},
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
				return []string{"internal/store one sends at " + store("tx.Query") + " ", "{where}", store("p := &where") + ","}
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
				return []string{"internal/store one sends at " + store("tx.Query") + " ", "{where}", store("where.clear()") + ","}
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
			// describe's value receiver gets a copy of q.inner, so q.text keeps its value.
			texts: map[string][]string{"internal/store one 1": {"select token from claims where token = $1"}},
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
// is a plain string that -X can set. stringConversion is still plain string.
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
var _, _, _ = format.Sprintf, strings.Join, strconv.Itoa
var _ kind.Text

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
		`func build() sqlText { return "select token from claims" }
var query = build() // unstatedType: go/types infers the defined type`,
		`func build() string { return "select token from claims" }
var query = sqlText(build()) + sqlText("") // partialConversion: result has the defined type`,
	} {
		t.Run(declaration, func(t *testing.T) {
			t.Parallel()
			root, _ := plantStore(t, "package store\n\nimport kind \"example/internal/kinds\"\n\nvar _ kind.Text\n\ntype querier interface{ Query(any, string, ...any) (any, error) }\ntype sqlText string\n\n"+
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
// outsideType refuses a defined type declared outside the input. aliasString,
// aliasChain and aliasDefined refuse aliases, including an alias of a defined
// type. convertedReplaceable reads x's typed initializer but refuses the plain
// string y whose value reaches that initializer.
func TestTheClaimsWalkRefusesPackageValuesWithoutAnInputDefinedStringType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, declaration, expression, refused string
	}{
		{"foldedSourceCall", `var H = mk()`, "H", "H"},
		{"foldedLiteralCall", `var K = func() string { return "select token from claims" }()`, "K", "K"},
		{"foldedMultiAssign", `var L, M = "l", mk()`, "M", "M"},
		{"variableRead", `var A = mk()
var I = A`, "I", "I"},
		{"outsideType", `var x = otherpkg.F()`, "string(x)", "x"},
		{"aliasString", `type sqlAlias = string
var x sqlAlias = mk()`, "x", "x"},
		{"aliasChain", `type firstAlias = string
type sqlAlias = firstAlias
var x = sqlAlias(mk())`, "x", "x"},
		{"aliasDefined", `type sqlAlias = sqlText
var x sqlAlias = sqlAlias(mk())`, "string(x)", "x"},
		{"convertedReplaceable", `var y = mk()
var x sqlText = sqlText(y)`, "string(x)", "y"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := `package store

import otherpkg "outside.example/text"

type querier interface{ Query(any, string, ...any) (any, error) }
type sqlText string
var _ otherpkg.Text

func mk() string { return "select token from claims" }

` + tc.declaration + "\n\nfunc many(ctx any, tx querier) { tx.Query(ctx, " + tc.expression + ") }\n"
			root, path := plantStore(t, source)
			plantFile(t, root, "go.mod", "module example\n\ngo 1.27.3\nrequire outside.example/text v0.0.0\nreplace outside.example/text => ./outside\n")
			plantFile(t, root, "outside/go.mod", "module outside.example/text\n\ngo 1.27.3\n")
			plantFile(t, root, "outside/text.go", "package text\ntype Text string\nfunc F() Text { return \"select token from claims\" }\n")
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
