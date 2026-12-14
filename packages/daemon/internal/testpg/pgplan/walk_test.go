package pgplan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// captured is the plan of a fixture of testdata/, captured from PostgreSQL 18 with the command its
// first comment line names (each file's first two lines are comments: the command and the
// server's version). A .out file also holds the lines psql printed around the plan, which
// capturedLines reads.
func captured(t *testing.T, name string) json.RawMessage {
	t.Helper()
	plan, _ := capturedWithLines(t, name)
	return plan
}

func capturedWithLines(t *testing.T, name string) (json.RawMessage, []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	var plan, other []string
	inPlan := false
	for line := range strings.SplitSeq(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "-- "):
		case line == "[":
			inPlan = true
			plan = append(plan, line)
		case inPlan:
			plan = append(plan, line)
			if line == "]" {
				inPlan = false
			}
		case strings.TrimSpace(line) != "":
			other = append(other, line)
		}
	}
	return OnePlan(t, []byte(strings.Join(plan, "\n"))), other
}

// Each captured plan (testdata/*.out) begins with the psql command that captured it and the
// PostgreSQL 18 version line of the server it ran on. testdata also holds the fixtures' SQL
// (fixture.go), which captures nothing.
func TestEachCapturedFixtureNamesItsCommandAndServer(t *testing.T) {
	t.Parallel()
	captures, err := filepath.Glob(filepath.Join("testdata", "*.out"))
	if err != nil {
		t.Fatal(err)
	}
	if len(captures) == 0 {
		t.Fatal("testdata holds no captured plan")
	}
	for _, path := range captures {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.SplitN(string(raw), "\n", 3)
		if len(lines) < 3 || !strings.Contains(lines[0], "psql \"$DSN\"") || !strings.HasPrefix(lines[1], "-- PostgreSQL 18") {
			t.Errorf("%s does not begin with its capture command and a PostgreSQL 18 version line", filepath.Base(path))
		}
	}
}

// The walks read each shape a plan of claims takes as PostgreSQL 18 writes it.
func TestTheWalksReadTheCapturedPlans(t *testing.T) {
	t.Parallel()
	t.Run("a sequential scan", func(t *testing.T) {
		t.Parallel()
		plan := captured(t, "seq-scan.out")
		if scans := SeqScans(t, plan, "claims"); len(scans) != 1 {
			t.Fatalf("SeqScans = %v, want the one Seq Scan of claims", scans)
		}
		if scans := IndexScans(t, plan, "claims"); len(scans) != 0 {
			t.Errorf("IndexScans = %v, want none", scans)
		}
	})
	t.Run("an index scan", func(t *testing.T) {
		t.Parallel()
		plan := captured(t, "index-scan.out")
		scans := IndexScans(t, plan, "claims")
		if len(scans) != 1 || scans[0].Type != "Index Scan" || scans[0].Index != "claims_issue" ||
			!equalityOn(scans[0].IndexCond, "issue") || !equalityOn(scans[0].IndexCond, "project") {
			t.Fatalf("IndexScans = %v, want one Index Scan of claims_issue on issue and project", scans)
		}
		if scans[0].IndexSearches != 1 {
			t.Errorf("Index Searches = %v, want 1", scans[0].IndexSearches)
		}
	})
	t.Run("an index-only scan", func(t *testing.T) {
		t.Parallel()
		scans := IndexScans(t, captured(t, "index-only-scan.out"), "claims")
		if len(scans) != 1 || scans[0].Type != "Index Only Scan" || scans[0].Index != "claims_issue" {
			t.Fatalf("IndexScans = %v, want one Index Only Scan of claims_issue", scans)
		}
	})
	t.Run("a bitmap over two indexes", func(t *testing.T) {
		t.Parallel()
		scans := IndexScans(t, captured(t, "bitmap-or.out"), "claims")
		var indexes []string
		for _, scan := range scans {
			if scan.Type != "Bitmap Index Scan" || scan.Relation != "claims" {
				t.Errorf("scan %v is not a Bitmap Index Scan given the relation of its heap scan", scan)
			}
			indexes = append(indexes, scan.Index)
		}
		slices.Sort(indexes)
		if !slices.Equal(indexes, []string{"claims_issue", "claims_tree"}) {
			t.Fatalf("the bitmap's index scans read %v, want claims_issue and claims_tree", indexes)
		}
	})
	t.Run("a lossy bitmap", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"bitmap-lossy.out", "bitmap-lossy-loops.out"} {
			lossy := LossyScans(t, captured(t, name), "claims")
			if len(lossy) != 1 || lossy[0].LossyBlocks == 0 || lossy[0].RowsRemovedByIndexRecheck == 0 {
				t.Errorf("%s: LossyScans = %v, want one scan with lossy blocks and rows removed by recheck", name, lossy)
			}
		}
		if lossy := LossyScans(t, captured(t, "bitmap-or.out"), "claims"); len(lossy) != 0 {
			t.Errorf("an exact bitmap reads as lossy: %v", lossy)
		}
	})
	t.Run("a Gather and a Gather Merge", func(t *testing.T) {
		t.Parallel()
		for name, want := range map[string]string{"parallel.out": "Gather", "parallel-merge.out": "Gather Merge"} {
			gathers := ParallelNodes(t, captured(t, name))
			if len(gathers) != 1 || gathers[0].Type != want || gathers[0].WorkersLaunched != 1 {
				t.Errorf("%s: ParallelNodes = %v, want one %s with one worker launched", name, gathers, want)
			}
		}
		if gathers := ParallelNodes(t, captured(t, "index-scan.out")); len(gathers) != 0 {
			t.Errorf("a serial plan names %v", gathers)
		}
	})
	t.Run("a worker's search reaches only the shared statistics", func(t *testing.T) {
		t.Parallel()
		plan, lines := capturedWithLines(t, "parallel-index.out")
		gathers := ParallelNodes(t, plan)
		if len(gathers) != 1 || !gathers[0].SingleCopy || gathers[0].WorkersLaunched != 1 {
			t.Fatalf("ParallelNodes = %v, want one single-copy Gather with one worker", gathers)
		}
		scans := IndexScans(t, plan, "claims")
		if len(scans) != 1 || scans[0].IndexSearches != 1 {
			t.Fatalf("IndexScans = %v, want one scan with one search", scans)
		}
		counts := map[string][2]int64{}
		for _, line := range lines {
			fields := strings.Split(line, "|")
			if len(fields) != 3 {
				continue
			}
			leader, err1 := strconv.ParseInt(fields[1], 10, 64)
			shared, err2 := strconv.ParseInt(fields[2], 10, 64)
			if err1 != nil || err2 != nil {
				t.Fatalf("the line %q holds no two counts", line)
			}
			counts[fields[0]] = [2]int64{leader, shared}
		}
		before, after := counts["before"], counts["after"]
		if after[0]-before[0] != 0 || after[1]-before[1] != 1 {
			t.Fatalf("the leader's searches moved by %d and the shared ones by %d, want 0 and 1: the worker's search counts in the shared statistics alone",
				after[0]-before[0], after[1]-before[1])
		}
		nodes := Nodes(t, plan)
		if planned := indexSearchesOf(nodes, "claims", map[string]bool{"claims_project": true, scans[0].Index: true}); planned != 1 {
			t.Errorf("the plan reports %d searches, want 1", planned)
		}
	})
	t.Run("an index scan in loops", func(t *testing.T) {
		t.Parallel()
		scans := IndexScans(t, captured(t, "nested-loop.out"), "claims")
		if len(scans) != 1 || scans[0].Loops < 2 || scans[0].IndexSearches != scans[0].Loops {
			t.Fatalf("IndexScans = %v, want one scan whose searches total its loops", scans)
		}
	})
	t.Run("a session's digest", func(t *testing.T) {
		t.Parallel()
		scans := IndexScans(t, captured(t, "session-digest.out"), "claims")
		if len(scans) != 1 || scans[0].Index != "claims_session" || !equalityOn(scans[0].IndexCond, "md5(session)") {
			t.Fatalf("IndexScans = %v, want one scan of claims_session on md5(session)", scans)
		}
	})
	t.Run("a generic plan", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"generic.out", "analyzed-generic.out"} {
			scans := IndexScans(t, captured(t, name), "claims")
			if len(scans) != 1 || !strings.Contains(scans[0].IndexCond, "$1") || !equalityOn(scans[0].IndexCond, "issue") {
				t.Errorf("%s: IndexScans = %v, want one scan whose condition holds $1 on issue", name, scans)
			}
		}
	})
	t.Run("an upsert's arbiter", func(t *testing.T) {
		t.Parallel()
		plan := captured(t, "upsert-arbiter.out")
		if arbiters := ConflictArbiters(t, plan); !slices.Equal(arbiters, []string{"claims_pkey"}) {
			t.Errorf("ConflictArbiters = %v, want claims_pkey alone", arbiters)
		}
		if conflicting := ConflictingTuples(t, plan); conflicting != 1 {
			t.Errorf("ConflictingTuples = %d, want 1", conflicting)
		}
		if scans := Scans(t, plan, "claims"); len(scans) != 0 {
			t.Errorf("the upsert scans claims: %v", scans)
		}
		if searches := indexSearchesOf(Nodes(t, plan), "claims", map[string]bool{"claims_pkey": true}); searches != 1 {
			t.Errorf("the upsert's arbiter probes count %d searches, want 1", searches)
		}
	})
	t.Run("shared blocks", func(t *testing.T) {
		t.Parallel()
		if blocks := SharedBlocks(t, captured(t, "index-scan.out")); blocks.Hit+blocks.Read == 0 {
			t.Errorf("SharedBlocks = %+v, want the blocks the scan touched", blocks)
		}
	})
}

// A lossy scan breaks every bound, though the index entries it read are within its key's rows: its
// recheck read rows of other keys that an entry count does not hold.
func TestALossyPlanFailsTheBoundAnEntryCountWouldPass(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"bitmap-lossy.out", "bitmap-lossy-loops.out"} {
		plan := captured(t, name)
		statement := &Statement{SQL: name, Measured: []Measurement{{Plan: plan, RowsRead: 1, HeapRowsFetched: 1}}}
		breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_issue", Key: []string{"project"}, Rows: 1 << 20}}})
		if len(breaches) == 0 || !strings.Contains(strings.Join(breaches, "\n"), "lossy") {
			t.Errorf("%s: the bound passes a lossy plan: %v", name, breaches)
		}
	}
}

// A scan whose condition does not hold its key's equality, or the range its row names, or a
// sequential scan, breaks the bound.
func TestTheBoundHoldsEachScanToItsKey(t *testing.T) {
	t.Parallel()
	statement := &Statement{SQL: "seq", Measured: []Measurement{{Plan: captured(t, "seq-scan.out")}}}
	if breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_issue", Key: []string{"issue"}, Rows: 100000}}}); len(breaches) == 0 {
		t.Error("the bound passes a sequential scan")
	}
	statement = &Statement{SQL: "index", Measured: []Measurement{{Plan: captured(t, "index-scan.out"), RowsRead: 5, HeapRowsFetched: 5}}}
	if breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: 5}}}); len(breaches) != 0 {
		t.Errorf("the bound fails a keyed scan within its rows: %v", breaches)
	}
	if breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_issue", Key: []string{"issue", "tree"}, Rows: 5}}}); len(breaches) == 0 {
		t.Error("the bound passes a scan with no equality on a key column")
	}
	if breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_issue", Key: []string{"issue"}, Rows: 4}}}); len(breaches) == 0 {
		t.Error("the bound passes a scan that read more rows than its key holds")
	}
	if breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_tree", Key: []string{"tree"}, Rows: 5}}}); len(breaches) == 0 {
		t.Error("the bound passes a scan of an index its row does not name")
	}
	if breaches := Breaches(t, statement, "claims", Bound{Scans: []Scan{{Index: "claims_issue", Key: []string{"issue"}, Range: "token", Rows: 5}}}); len(breaches) == 0 {
		t.Error("the bound passes a scan with no range on the column its row names")
	}
}

func TestEqualityOnReadsTheConditionsPostgreSQLWrites(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cond, column string
		want         bool
	}{
		{"((issue = 'LEGION-7'::text) AND (project = 'legion'::text))", "issue", true},
		{"((c.issue = $1) AND (c.project = $2))", "project", true},
		{"(((issue)::text = (i_3.key)::text) AND (project = $1))", "issue", true},
		{"(((c.issue)::text = ($1)::text) AND (project = $2))", "issue", true},
		{"(((issue)::text >= ($1)::text) AND (project = $2))", "issue", false},
		{"((project = (issue)::text) AND (other = $1))", "issue", false},
		{"(issue = ANY ($1))", "issue", true},
		{"((project = $1) AND ((token)::text > ($2)::text))", "token", false},
		{"(md5(session) = md5($4))", "md5(session)", true},
		{"(md5(c.session) = '6b1a'::text)", "md5(session)", true},
		{"(other_issue = $1)", "issue", false},
		{"(issue >= $1)", "issue", false},
		// record.HeldTodoWake's held read through outbox_project_todo, generic and custom, as
		// PostgreSQL 18 writes it: the pair pins both columns.
		{"((ROW(project, next_at) >= ROW($1, $2)) AND (ROW(project, next_at) <= ROW($1, $2)))", "project", true},
		{"((ROW(project, next_at) >= ROW('LEGION'::text, '2100-01-01 00:00:00+00'::timestamp with time zone)) AND (ROW(project, next_at) <= ROW('LEGION'::text, '2100-01-01 00:00:00+00'::timestamp with time zone)))", "next_at", true},
		{"((ROW(o.project, o.next_at) >= ROW('a(b'::text, $2)) AND (ROW(o.project, o.next_at) <= ROW('a(b'::text, $2)))", "project", true},
		// One bound, two different rows, or another column pins nothing.
		{"(ROW(project, next_at) >= ROW($1, $2))", "project", false},
		{"((ROW(project, next_at) >= ROW($1, $2)) AND (ROW(project, next_at) <= ROW($1, $3)))", "project", false},
		{"((ROW(project, next_at) > ROW($1, $2)) AND (ROW(project, next_at) <= ROW($1, $2)))", "project", false},
		{"((ROW(project, next_at) >= ROW($1, $2)) AND (ROW(project, next_at) <= ROW($1, $2)))", "issue", false},
	} {
		if got := equalityOn(c.cond, c.column); got != c.want {
			t.Errorf("equalityOn(%q, %q) = %t, want %t", c.cond, c.column, got, c.want)
		}
	}
}

func TestRangeOnReadsTheConditionsPostgreSQLWrites(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		cond, column string
		want         bool
	}{
		// The operator's page through claims_project, generic and custom, as PostgreSQL 18 writes it.
		{"((project = $1) AND (token > ($2)::text))", "token", true},
		{`((project = 'legion'::text) AND (token > ''::text COLLATE "C"))`, "token", true},
		{"((project = $1) AND ((token)::text > ($2)::text))", "token", true},
		{"((c.project = $1) AND (c.token >= $2))", "token", true},
		{"(token < $1)", "token", true},
		{"(token <= $1)", "token", true},
		{"(project = $1)", "token", false},
		{"(token = $1)", "token", false},
		{"(token <> $1)", "token", false},
		{"(other_token > $1)", "token", false},
	} {
		if got := rangeOn(c.cond, c.column); got != c.want {
			t.Errorf("rangeOn(%q, %q) = %t, want %t", c.cond, c.column, got, c.want)
		}
	}
}

func TestOutboxBlockGrowthLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                            string
		baseBlocks, baseRows, grownRows int64
		grownBlocks                     int64
		wantBreach                      bool
	}{
		{"planted notice walk", 3, 0, 0, 46, true},
		{"fixed notice lookup", 3, 0, 0, 4, false},
		{"due output grows", 1150, 53673, 537030, 11447, false},
		{"zero base answers at limit", 10, 0, 2, 33, false},
		{"zero base answers above limit", 10, 0, 2, 34, true},
	} {
		limit, err := OutboxBlockGrowthLimit(tc.baseBlocks, tc.baseRows, tc.grownRows)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got := float64(tc.grownBlocks) > limit; got != tc.wantBreach {
			t.Errorf("%s: grown %d, limit %g, breach = %t", tc.name, tc.grownBlocks, limit, got)
		}
	}
	for _, tc := range [][3]int64{{-1, 0, 0}, {0, -1, 0}, {0, 0, -1}} {
		if _, err := OutboxBlockGrowthLimit(tc[0], tc[1], tc[2]); err == nil {
			t.Errorf("negative inputs %v were accepted", tc)
		}
	}
}

// countingTB records Errorf calls instead of failing, so a test can drive RequireOutboxGrowth
// through its breach cases and check it both returns false and reports.
type countingTB struct {
	testing.TB
	errors int
}

func (c *countingTB) Errorf(string, ...any) { c.errors++ }
func (c *countingTB) Helper()               {}

func TestRequireOutboxGrowth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		base, grown OutboxGrowth
		wantHeld    bool
	}{
		{"flat within excess and blocks (DueRows 4->7)", OutboxGrowth{4, 2, 3}, OutboxGrowth{7, 2, 4}, true},
		{"excess grows but stays within 28", OutboxGrowth{4, 2, 3}, OutboxGrowth{30, 2, 4}, true},
		{"excess past 28 at grown", OutboxGrowth{4, 2, 3}, OutboxGrowth{31, 2, 4}, false},
		{"excess past 28 at base", OutboxGrowth{129, 100, 3}, OutboxGrowth{130, 100, 4}, false},
		{"returned rows account for reads", OutboxGrowth{60, 50, 3}, OutboxGrowth{160, 150, 4}, true},
		{"blocks grow past the limit", OutboxGrowth{4, 2, 3}, OutboxGrowth{7, 2, 46}, false},
		{"answers exceed reads", OutboxGrowth{2, 5, 3}, OutboxGrowth{7, 2, 4}, false},
		{"negative read", OutboxGrowth{-1, 0, 3}, OutboxGrowth{7, 2, 4}, false},
	} {
		c := &countingTB{TB: t}
		if held := RequireOutboxGrowth(c, tc.name, tc.base, tc.grown); held != tc.wantHeld {
			t.Errorf("%s: held = %t, want %t (errors=%d)", tc.name, held, tc.wantHeld, c.errors)
		}
		if tc.wantHeld && c.errors != 0 {
			t.Errorf("%s: held but logged %d errors", tc.name, c.errors)
		}
		if !tc.wantHeld && c.errors == 0 {
			t.Errorf("%s: breached but logged no error", tc.name)
		}
	}
}
