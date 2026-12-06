package textcheck

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// plantStore writes source as internal/store/planted.go under a new root, and is the root and the
// file's path.
func plantStore(t *testing.T, source string) (string, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "store")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "planted.go")
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, path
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

// The walk reads every value a function gives a string variable, a local, a parameter and a named
// result alike (claimwalk's package doc), so a call whose text a later assignment changes is one
// statement for each text it can send, all of one key and one line: a clause one branch adds (the
// shape of store.PausePodHoldsSince's issue set), a query grown by += in one branch, one rewritten
// by q = q + ..., in which q is each value it held before, a local read twice, directly or through
// another local, which takes one value both times, a fragment function's own local, and a helper's
// two templates, each filled with each text of its argument. It reads the values a function gives
// with no assignment too: a `var x string` with no value is "", as is the zero value of a string
// type the package declares, a parameter holds its incoming value before any the body gives it (a
// helper's parameter, the {name} its template writes, a parameter of another type and a receiver
// alike), a named result holds "" before any the body gives it (a closure's here, a function's own
// in TestTheClaimsWalkReadsANamedResultsEmptyValue), and a return in a function whose result is
// named, bare or not, reads every value of that result, one a deferred function literal gives
// among them. Where one return of a fragment function holds table text, each of its returns, ""
// included, is one text of each call. A multiple assignment gives each variable its own value; one
// from a call of several results gives each variable that result of every return, named results'
// values and table text among them, and a call whose one argument is such a call gives each
// parameter its result. A value given in a switch case, a function literal or a deferred one is a
// value like any other; a type switch's variable and `v.(T)` read v, the comma-ok form T's zero
// value besides; a comma-ok map index or receive gives the value its one-value form gives, an
// unread part. A range over texts the walk reads that hold no table text, a comma-ok form's second
// value and an implicitly repeated constant are each the one part {name}. A value the walk does not
// read is its own variable's: another block's variable of the same name, whose address the function
// takes, fails no send that reads the first. A method called on its own receiver is that receiver
// type's method, whatever another type declares under the name. SQL's empty array literal '{}' is
// text the walk read, so the matcher does not let it stand for other text.
func TestTheClaimsWalkReadsEveryValueALocalIsGiven(t *testing.T) {
	t.Parallel()
	root, _ := plantStore(t, `package store

import (
	"fmt"

	"example/fragment"
)

const selection = fragment.Selection
var alias = selection

type querier interface{ Query(any, string, ...any) (any, error) }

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

func indexed(ctx any, tx querier, clauses map[string]string, key string) {
	where := ""
	if key != "" {
		var ok bool
		where, ok = clauses[key]
		_ = ok
	}
	tx.Query(ctx, "select session from claims"+where)
}

func received(ctx any, tx querier, clauses chan string, wait bool) {
	where := ""
	if wait {
		var ok bool
		where, ok = <-clauses
		_ = ok
	}
	tx.Query(ctx, "select role from claims"+where)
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

func (c sqlClause) send(ctx any, tx querier, byIssue bool) {
	if byIssue {
		c = " where issue = $1"
	}
	tx.Query(ctx, fmt.Sprintf("select project from claims%s", c))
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
		"internal/store indexed 1": {
			"select session from claims",
			"select session from claims{*ast.IndexExpr}",
		},
		"internal/store received 1": {
			"select role from claims",
			"select role from claims{*ast.UnaryExpr}",
		},
		"internal/store present 1":  {"select tree from claims where {ok}"},
		"internal/store tables 1":   {"delete from {table} using claims holder where holder.token = $1"},
		"internal/store repeated 1": {"select generation from claims{again}"},
		"internal/store declaredType 1": {
			"select token from claims",
			"select token from claims where token = $1",
		},
		"internal/store sqlClause.send 1": {
			"select project from claims where issue = $1",
			"select project from claims{c}",
		},
		"internal/store limited 1": {
			"select token from claims where true limit 10",
			"select token from claims where true limit {limit}",
		},
		"internal/store shadowed 1": {"select issue from claims where token = $1"},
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
// helper; a call that two helper methods of one name could answer; and each use of claims text that
// no statement's reading visits: a struct's field, a strings.Builder's text and a strings.Join's
// part. A send whose text reads a variable that takes a value of a form the walk does not read as an
// expression fails at that send, naming the send and the form's place, wherever the variable cannot
// be written as one part (claimwalk's package doc): beside a value the walk reads, a write through
// its address, an address kept in a local and a method called on it, an increment, an assignment by
// another operator than +=, and a zero value of a type that is no string type; where the value can
// hold table text, a function literal's parameter and a range over a parameter; a range over table
// text, at a send whose text holds no other, and a range over a shared local's table text; and a
// package-level variable a function assigns.
// Readable uses of the same constant, local or fragment function hide none. A walk that fails
// on such uses alone (claimwalk.UnreadUses) still returns every statement it read; any other
// failure returns none.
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
			name: "a fragment function that calls itself",
			source: `func deeper(n int) string {
	if n > 0 {
		return deeper(n-1) + " and true"
	}
	return "select token from claims where true"
}

func deep(ctx any, t querier) {
	t.Query(ctx, deeper(3))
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
			name: "two helper methods of one name",
			source: `type tokens struct{}

func (k tokens) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select token from claims where "+filter)
}

type issues struct{}

func (i issues) read(ctx any, tx querier, filter string) {
	tx.Query(ctx, "select issue from claims where "+filter)
}

func either(ctx any, tx querier, k tokens) {
	k.read(ctx, tx, "token = $1")
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store either calls k.read at " + at("k.read(") + ", which can be any of the methods tokens.read, issues.read"}
			},
		},
		{
			name: "a shared constant copied into an unread send",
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
				return []string{
					"internal/store copied " + at("copy := selection") + ": selection",
					"internal/store copied " + at("b.WriteString(copy)") + ": copy",
				}
			},
			kept: map[string]string{"internal/store copied 1": "select token from claims"},
		},
		{
			name: "a shared fragment function in a builder",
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
				return []string{"internal/store builtTwice " + at("b.WriteString(selectionText())") + ": selectionText()"}
			},
			kept: map[string]string{"internal/store builtTwice 1": "select token from claims"},
		},
		{
			name: "a shared local passed through a loop",
			source: `const selection = "select token from claims"

func looped(ctx any, tx querier) {
	local := selection
	tx.Query(ctx, local)
	for _, sql := range []string{local} {
		tx.Query(ctx, sql)
	}
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store looped sends at " + at("tx.Query(ctx, sql)") + " a text that reads the local sql, which takes a value the walk does not read (a range) at " +
					at("range []string{local}") + ", and that value is drawn from table text"}
			},
		},
		{
			name: "a shared helper parameter in an unread send",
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
				return []string{
					"the walk cannot read 1 uses of table text",
					"internal/store mixed " + at("sql.WriteString(q)") + ": q",
				}
			},
			kept: map[string]string{"internal/store caller 1": "select token from claims where token = $1"},
		},
		{
			name: "a shared parameter through nested helpers",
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
				return []string{
					"the walk cannot read 2 uses of table text",
					"internal/store mixed " + at("copy := q") + ": q",
					"internal/store mixed " + at("sql.WriteString(copy)") + ": copy",
				}
			},
			kept: map[string]string{"internal/store caller 1": "select token from claims where token = $1"},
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
			name: "literals no statement's text holds",
			source: `type queries struct{ read string }

func field(ctx any, t querier) {
	q := queries{read: "select token from claims"}
	t.Query(ctx, q.read)
}

func built(ctx any, t querier) {
	var b strings.Builder
	b.WriteString("select token from claims where token = $1")
	t.Query(ctx, b.String())
}

func joined(ctx any, t querier) {
	t.Query(ctx, strings.Join([]string{"select issue", "from claims"}, " "))
}

func readable(ctx any, t querier) {
	t.Query(ctx, "select session from claims where token = $1")
}
`,
			want: func(at func(string) string) []string {
				return []string{
					"the walk cannot read 3 uses of table text",
					at(`"select token from claims"`) + `: "select token from claims"`,
					at("b.WriteString") + `: "select token from claims where token = $1"`,
					at("strings.Join([]string") + `: "from claims"`,
				}
			},
			kept: map[string]string{"internal/store readable 1": "select session from claims where token = $1"},
		},
		{
			name: "a range over table text",
			source: `func ranged(ctx any, t querier) {
	for _, q := range []string{"update claims set state = 'x'"} {
		t.Exec(ctx, q)
	}
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store ranged sends at " + at("t.Exec") + " a text that reads the local q, which takes a value the walk does not read (a range) at " +
					at("update claims") + ", and that value is drawn from table text"}
			},
		},
		{
			name: "a range over a parameter",
			source: `func ranged(ctx any, tx querier, wheres []string) {
	for _, where := range wheres {
		tx.Query(ctx, "select token from claims"+where)
	}
}

func callsRanged(ctx any, tx querier) { ranged(ctx, tx, []string{"", " where token = $1"}) }
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store ranged sends at " + at("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a range) at " +
					at("range wheres") + ", and that value can hold table text"}
			},
		},
		{
			name: "a range beside a value the walk reads",
			source: `func rangedBeside(ctx any, tx querier) {
	where := " where token = $1"
	for _, where = range []string{""} {
	}
	tx.Query(ctx, "select token from claims"+where)
}
`,
			want: func(at func(string) string) []string {
				return []string{"internal/store rangedBeside sends at " + at("tx.Query") + " a text that reads the local where, which takes a value the walk does not read (a range) at " +
					at("range []string") + ", beside a value the walk reads"}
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
