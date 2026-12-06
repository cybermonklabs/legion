package textcheck

import (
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

// The walk reads every value a function gives a local, so a call whose text a later assignment
// changes is one statement for each text it can send, all of one key and one line: a clause one
// branch adds (the shape of store.PausePodHoldsSince's issue set), a query grown by += in one
// branch, one rewritten by q = q + ..., in which q is each value it held before, a local read
// twice, directly or through another local, which takes one value both times, a fragment
// function's own local, and a helper's two templates, each filled with each text of its argument.
// A helper that calls itself, directly or through another helper, sends its own text: each call
// through it is one statement of that text, whichever helper of the loop the walk reads first.
// A send whose texts combine more than 64 ways fails the walk, naming the send and the count.
func TestTheClaimsWalkReadsEveryValueALocalIsGiven(t *testing.T) {
	t.Parallel()
	root, _ := plantStore(t, `package store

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

func again(ctx any, tx querier, filter string, twice bool) {
	if twice {
		again(ctx, tx, filter, false)
	}
	tx.Query(ctx, "select token from claims where "+filter)
}

func throughAgain(ctx any, tx querier) {
	again(ctx, tx, "token = $1", true)
}

func first(ctx any, tx querier, filter string, twice bool) {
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
`)
	result, err := claimwalk.Walk(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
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
		"internal/store throughAgain 1":  {"select token from claims where token = $1"},
		"internal/store throughFirst 1":  {"select token from claims where token = $1"},
		"internal/store throughSecond 1": {"select token from claims where issue = $1"},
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

	tooMany := `package store

type querier interface{ Query(any, string, ...any) (any, error) }

func tooMany(ctx any, tx querier, a, b, c, d, e, f, g bool) {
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
`
	root, path := plantStore(t, tooMany)
	line := strings.Count(tooMany[:strings.Index(tooMany, "tx.Query")], "\n") + 1
	if _, err := claimwalk.Walk(root, "claims"); err == nil {
		t.Error("the walk of a send whose seven two-valued locals combine 128 ways passed")
	} else if site := path + ":" + strconv.Itoa(line); !strings.Contains(err.Error(), "internal/store tooMany sends at "+site) ||
		!strings.Contains(err.Error(), " 128 combinations") {
		t.Errorf("the walk failed with %q, want it to name internal/store tooMany at %s and 128 combinations", err, site)
	}
}
