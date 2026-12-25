package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// recordPass is the hand-built record that passes every rule (testdata/README.md says how each of
// its readings was built).
const recordPass = "testdata/record-pass"

// deadline is R4's: 20 h from the time the cycle became due.
const deadline = 20 * time.Hour

// alteredCopies is each altered copy alter writes, by the name it writes it under, with the one rule
// it must fail on: each copy cf-production's negative control lists, and the copies that keep a
// reading's claimed spans and empty its rows. A copy that fails another rule beside its own is a
// copy whose alteration broke more than the fault it stands for, and fails the test.
var alteredCopies = map[string]string{
	// a daily age of 200,000,000 for pg_type
	"pg-type-age-at-limit": "age-reading",
	// readings below 150,000,000 whose interval bound crosses 200,000,000
	"bound-crosses-limit": "age-bound",
	// an embeddings wraparound vacuum that started after the deploy
	"embeddings-wraparound-after-deploy": "wraparound",
	// a cycle unfinished at the deadline
	"cycle-unfinished-at-deadline": "cycle-deadline",
	// a cycle hour with a tenth of the baseline's vector changes
	"vector-changes-a-tenth": "write-rate",
	// a cycle hour whose meaning-timeout share is twice the worst baseline hour's
	"meaning-timeout-share-doubled": "search-share",
	// a release whose apply failed while its migration's wait named a maintenance backend
	"release-failed-behind-maintenance": "release",
	// an old index with scans whose replacement has none
	"replacement-without-scans": "replacement-scans",
	// an EXPLAIN (ANALYZE) timed inside the traffic window
	"explain-inside-window": "statement-in-window",
	// a record missing its seven days of write counts
	"write-counts-without-baseline": "missing:write-counts",
	// write counts that claim the seven days and the cycle's hours and hold no row
	"write-counts-rows-empty": "missing:write-counts",
	// write counts with no row of any class on one day of the seven
	"write-counts-baseline-day-empty": "missing:write-counts",
	// write counts with no row of any class in one hour of the cycle
	"write-counts-cycle-hour-empty": "missing:write-counts",
	// search records that claim their spans and hold no hour
	"search-records-rows-empty": "missing:search-records",
	// search records with no entry for one hour of the cycle
	"search-records-cycle-hour-empty": "missing:search-records",
	// a record missing the measured platform factor
	"platform-factor-missing": "missing:platform-factor",
	// a record whose platform factor divides the two cycles' durations instead of their rebuild windows
	"platform-factor-from-cycles": "platform-factor",
	// a table whose daily age passed R1's threshold, with no done freeze line before its next reading,
	// which is still past it
	"relation-past-threshold-not-frozen": "freeze-each-past-threshold",
}

// benignCopies is each copy cf-production's negative control says passes, and the copy whose
// relation past R1's threshold the freeze froze.
var benignCopies = []string{
	// an 11-minute wraparound vacuum of pg_authid, a shared catalog, reported
	"pg-authid-wraparound-reported",
	// statements inside the window that are only the catalog and statistics reads
	"catalog-reads-inside-window",
	// a table whose daily age passed R1's threshold, with a done freeze line before its next reading
	"relation-past-threshold-frozen",
}

func evaluateDir(t *testing.T, dir string) Verdict {
	t.Helper()
	record, err := readRecord(dir)
	if err != nil {
		t.Fatalf("read the record %s: %v", dir, err)
	}
	return evaluate(record, deadline)
}

// copies runs alter over the passing record into a new directory and answers that directory and
// the list alter wrote of what it made.
func copies(t *testing.T) (string, []Copy) {
	t.Helper()
	into := filepath.Join(t.TempDir(), "copies")
	if err := alter(recordPass, into); err != nil {
		t.Fatalf("alter: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(into, fileCopies))
	if err != nil {
		t.Fatalf("read the list of copies: %v", err)
	}
	var made Copies
	if err := json.Unmarshal(raw, &made); err != nil {
		t.Fatalf("decode the list of copies: %v", err)
	}
	return into, made.Copies
}

// TestTheUnalteredRecordPasses is the control that the evaluation can pass at all: the record
// built by hand from the readings' shapes passes every rule, and its verdict reports the cycle.
func TestTheUnalteredRecordPasses(t *testing.T) {
	t.Parallel()
	verdict := evaluateDir(t, recordPass)
	if !verdict.Pass || len(verdict.Failures) != 0 {
		t.Fatalf("the passing record failed: %+v", verdict.Failures)
	}
	if verdict.Reported.Cycle.End == nil || verdict.Reported.Cycle.Start.IsZero() {
		t.Fatalf("the verdict reports no cycle: %+v", verdict.Reported.Cycle)
	}
	if got := len(verdict.Reported.Rebuilds); got != 3 {
		t.Errorf("the verdict reports %d rebuilds, want the record's 3", got)
	}
}

// TestTheEvaluationFailsEachAlteredCopy: each altered copy of the negative control fails on its
// own rule and on no other, so each rule is shown to catch the fault it is for, and the passing
// record's other readings still pass beside it.
func TestTheEvaluationFailsEachAlteredCopy(t *testing.T) {
	t.Parallel()
	into, made := copies(t)
	seen := map[string]bool{}
	for _, copy := range made {
		if copy.Expect != expectFail {
			continue
		}
		seen[copy.Name] = true
		want, listed := alteredCopies[copy.Name]
		if !listed {
			t.Errorf("alter wrote the altered copy %s, which the negative control does not list", copy.Name)
			continue
		}
		if copy.Rule != want {
			t.Errorf("alter lists %s as failing %s, want %s", copy.Name, copy.Rule, want)
		}
		t.Run(copy.Name, func(t *testing.T) {
			verdict := evaluateDir(t, filepath.Join(into, copy.Name))
			if verdict.Pass {
				t.Fatalf("%s passed; want it to fail on %s", copy.Name, want)
			}
			if rules := failedRules(verdict); !slices.Equal(rules, []string{want}) {
				t.Fatalf("%s failed on %v; want %s alone: %+v", copy.Name, rules, want, verdict.Failures)
			}
			if verdict.Rule != want {
				t.Errorf("%s's verdict names the rule %q, want %q", copy.Name, verdict.Rule, want)
			}
		})
	}
	for name := range alteredCopies {
		if !seen[name] {
			t.Errorf("alter wrote no altered copy %s", name)
		}
	}
}

// TestTheEvaluationPassesTheBenignCopies: an 11-minute wraparound vacuum of pg_authid passes and is
// reported, and so do statements inside the window that are only the catalog and statistics reads,
// and a table past R1's threshold that the freeze froze before its next daily reading.
func TestTheEvaluationPassesTheBenignCopies(t *testing.T) {
	t.Parallel()
	into, made := copies(t)
	var benign []string
	for _, copy := range made {
		if copy.Expect == expectPass {
			benign = append(benign, copy.Name)
		}
	}
	slices.Sort(benign)
	want := slices.Sorted(slices.Values(benignCopies))
	if !slices.Equal(benign, want) {
		t.Fatalf("alter wrote the benign copies %v, want %v", benign, want)
	}
	for _, name := range benign {
		t.Run(name, func(t *testing.T) {
			verdict := evaluateDir(t, filepath.Join(into, name))
			if !verdict.Pass {
				t.Fatalf("%s failed: %+v", name, verdict.Failures)
			}
		})
	}
	verdict := evaluateDir(t, filepath.Join(into, "pg-authid-wraparound-reported"))
	reported := verdict.Reported.SharedCatalogs.Wraparounds
	if len(reported) != 1 || reported[0].Relation != "pg_catalog.pg_authid" ||
		reported[0].EndedAt.Sub(reported[0].StartedAt) != 11*time.Minute {
		t.Fatalf("the verdict reports the shared catalogs' wraparound vacuums %+v, want pg_authid's of 11 minutes", reported)
	}
	statements := evaluateDir(t, filepath.Join(into, "catalog-reads-inside-window"))
	passing := evaluateDir(t, recordPass)
	if got, want := statements.Reported.StatementsInsideWindow, passing.Reported.StatementsInsideWindow+6; got != want {
		t.Errorf("the copy reports %d statements inside the window, want the passing record's %d and the six catalog and statistics reads",
			got, passing.Reported.StatementsInsideWindow)
	}
}

// TestARecordLackingAReadingFails: a record that lacks any one of its files fails on that
// reading's own missing rule, so no reading's absence passes as a reading that found nothing.
func TestARecordLackingAReadingFails(t *testing.T) {
	t.Parallel()
	for file, rule := range map[string]string{
		fileAges:        "missing:ages",
		fileSharedAges:  "missing:shared-ages",
		fileXIDs:        "missing:transaction-ids",
		fileWraparounds: "missing:wraparound-vacuums",
		fileActivity:    "missing:activity",
		fileWriteCounts: "missing:write-counts",
		fileSearches:    "missing:search-records",
		fileIndexScans:  "missing:index-scans",
		fileServerLines: "missing:server-lines",
		fileReleases:    "missing:releases",
		fileStatements:  "missing:statement-times",
		filePlans:       "missing:plans",
		fileGrowth:      "missing:growth",
		filePlatform:    "missing:platform-factor",
	} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			record, err := readRecord(recordPass)
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range record.files() {
				if member.name == file {
					clearMember(member.value)
				}
			}
			verdict := evaluate(record, deadline)
			if verdict.Pass || !slices.Contains(failedRules(verdict), rule) {
				t.Fatalf("a record without %s gave %+v; want it to fail on %s", file, verdict.Failures, rule)
			}
		})
	}
}

// TestADayWithoutItsDailyReadIsMissing: the daily reads of ages and of legion_read.activity()
// cover each UTC day of the acceptance; a day with no read is a missing measurement, not a pass.
func TestADayWithoutItsDailyReadIsMissing(t *testing.T) {
	t.Parallel()
	t.Run("ages", func(t *testing.T) {
		t.Parallel()
		record, err := readRecord(recordPass)
		if err != nil {
			t.Fatal(err)
		}
		first := record.Ages.Readings[0].ReadAt.UTC().Truncate(24 * time.Hour)
		record.Ages.Readings = slices.DeleteFunc(record.Ages.Readings, func(r AgeReading) bool {
			return r.ReadAt.UTC().Truncate(24 * time.Hour).Equal(first)
		})
		verdict := evaluate(record, deadline)
		if !slices.Contains(failedRules(verdict), "missing:ages") {
			t.Fatalf("a record without the catalog read of %s gave %+v; want missing:ages", first.Format(time.DateOnly), verdict.Failures)
		}
	})
	t.Run("activity", func(t *testing.T) {
		t.Parallel()
		record, err := readRecord(recordPass)
		if err != nil {
			t.Fatal(err)
		}
		last := record.Activity.Reads[len(record.Activity.Reads)-1].ReadAt.UTC().Truncate(24 * time.Hour)
		record.Activity.Reads = slices.DeleteFunc(record.Activity.Reads, func(r ActivityRead) bool {
			return r.ReadAt.UTC().Truncate(24 * time.Hour).Equal(last)
		})
		verdict := evaluate(record, deadline)
		if !slices.Contains(failedRules(verdict), "missing:activity") {
			t.Fatalf("a record without the read of legion_read.activity() of %s gave %+v; want missing:activity", last.Format(time.DateOnly), verdict.Failures)
		}
	})
}

// TestAStatementMarkedWronglyIsStillCaught: the timing rule reads each statement's text as well as
// its mark, so an EXPLAIN (ANALYZE) or a read of embeddings inside the window fails even when the
// record marks it as unable to scan a measured index; a catalog read naming the table only as a
// parameter is not caught.
func TestAStatementMarkedWronglyIsStillCaught(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]bool{
		"EXPLAIN (ANALYZE, FORMAT JSON) select 1 from embeddings":                                   true,
		"explain (analyze) select 1":                                                                true,
		"select count(*) from public.embeddings":                                                    true,
		"select id from meaning_vectors_p_dsp where id = $1":                                        true,
		"select relname, idx_scan from pg_stat_user_indexes where relname = $1":                     false,
		"select class, sum(n) from public.embeddings_write_counts group by 1":                       false,
		"select c.relname from pg_class c join pg_index i on i.indexrelid = c.oid where c.oid = $1": false,
		"select * from legion_read.activity()":                                                      false,
		"select 'embeddings' as name from pg_class":                                                 false,
		"explain (format json) select 1":                                                            false,
	} {
		if got := canScanMeasuredIndex(sql); got != want {
			t.Errorf("canScanMeasuredIndex(%q) = %t, want %t", sql, got, want)
		}
	}
	record, err := readRecord(recordPass)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := deriveCycle(record)
	record.Statements.Statements = append(record.Statements.Statements, Statement{At: c.Start.Add(time.Hour), Purpose: "marked as a catalog read",
		SQL: "explain (analyze, format json) select 1 from embeddings e order by e.embedding <=> $1::vector limit 20"})
	if rules := failedRules(evaluate(record, deadline)); !slices.Equal(rules, []string{"statement-in-window"}) {
		t.Fatalf("an EXPLAIN (ANALYZE) inside the window marked as unable to scan an index failed on %v, want statement-in-window alone", rules)
	}
}

// TestThePlanScansAreReadFromThePlan: the indexes a plan scans are read from its nodes, nested
// plans and subplans included, never from a member the record writes beside it.
func TestThePlanScansAreReadFromThePlan(t *testing.T) {
	t.Parallel()
	plan := json.RawMessage(`[{"Plan":{"Node Type":"Limit","Plans":[{"Node Type":"Subquery Scan","Plans":[
		{"Node Type":"Index Scan","Index Name":"embeddings_cosine_issue","Parent Relationship":"InitPlan","Subplan Name":"CTE meaning_issue_walk"},
		{"Node Type":"Bitmap Heap Scan","Plans":[{"Node Type":"Bitmap Index Scan","Index Name":"embeddings_kind_project"}]},
		{"Node Type":"Seq Scan","Relation Name":"issues"}]}]}}]`)
	got, err := planScans(plan)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := []string{"embeddings_cosine_issue", "embeddings_kind_project"}; !slices.Equal(got, want) {
		t.Fatalf("planScans = %v, want %v", got, want)
	}
	if _, err := planScans(json.RawMessage(`{"not":"a plan"}`)); err == nil {
		t.Error("planScans read a value that is no EXPLAIN (FORMAT JSON) output")
	}
}

// TestTheWriteRateComparesTheQuietestSameHour: an hour of the cycle is judged against the same
// UTC hour of each of the seven days before, at the fewest writes of that class among them: one
// write fewer than that fails, as many passes.
func TestTheWriteRateComparesTheQuietestSameHour(t *testing.T) {
	t.Parallel()
	record, err := readRecord(recordPass)
	if err != nil {
		t.Fatal(err)
	}
	cycle, ok := deriveCycle(record)
	if !ok {
		t.Fatal("the passing record has no cycle")
	}
	hour := cycle.Start.UTC().Truncate(time.Hour)
	quietest := int64(-1)
	for day := 1; day <= 7; day++ {
		n := countOf(record.WriteCounts.Hours, "update_vector", hour.Add(-time.Duration(day)*24*time.Hour))
		if quietest < 0 || n < quietest {
			quietest = n
		}
	}
	for _, row := range []struct {
		n    int64
		fail bool
	}{{quietest, false}, {quietest - 1, true}} {
		for at := range record.WriteCounts.Hours {
			counted := &record.WriteCounts.Hours[at]
			if counted.Class == "update_vector" && counted.Hour.Equal(hour) {
				counted.N = row.n
			}
		}
		failed := slices.Contains(failedRules(evaluate(record, deadline)), "write-rate")
		if failed != row.fail {
			t.Errorf("update_vector at %s with %d writes, the quietest same hour's %d: write-rate failed %t, want %t",
				hour.Format(time.RFC3339), row.n, quietest, failed, row.fail)
		}
	}
}

// TestThePlatformReadingIsCheckedPartByPart: a platform reading whose estimate is not the
// formula's at its own factor, whose verdict against the deadline is the wrong one, or whose rebuild
// window or copy's build setting is not the server's lines' fails on platform-factor alone.
func TestThePlatformReadingIsCheckedPartByPart(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Platform){
		"an estimate an hour long":        func(p *Platform) { p.Estimate += Duration(time.Hour) },
		"the estimate past the deadline":  func(p *Platform) { p.EstimatePassesDeadline = true },
		"another deadline":                func(p *Platform) { p.Deadline = Duration(24 * time.Hour) },
		"a rebuild window a minute short": func(p *Platform) { p.RebuildWindow -= Duration(time.Minute) },
		"the copy under another setting":  func(p *Platform) { p.Copy.BuildSetting.Workers = 8 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record, err := readRecord(recordPass)
			if err != nil {
				t.Fatal(err)
			}
			change(record.Platform)
			if rules := failedRules(evaluate(record, deadline)); !slices.Equal(rules, []string{"platform-factor"}) {
				t.Fatalf("the record failed on %v, want platform-factor alone", rules)
			}
		})
	}
}

// TestEachPastThresholdReadingNeedsADoneLineOrAReadingBelowIt: on the copy whose table passes R1's
// threshold unfrozen, either clause of freeze-each-past-threshold alone passes it, a done line
// between the two readings or a next reading back at the threshold; a done line after the next
// reading, a line of another outcome, or one naming another relation is none, and the copy fails
// on that rule alone. A TOAST table past the threshold is judged through its table.
func TestEachPastThresholdReadingNeedsADoneLineOrAReadingBelowIt(t *testing.T) {
	t.Parallel()
	line := func(at time.Time, table, outcome string) ServerLine {
		return ServerLine{At: at, Level: "INFO", Message: freezeLine, Fields: map[string]string{"table": table, "outcome": outcome}}
	}
	for name, row := range map[string]struct {
		change func(r *Record, first, next *AgeReading)
		fail   bool
	}{
		"no change": {func(*Record, *AgeReading, *AgeReading) {}, true},
		"a done line between the readings": {func(r *Record, first, _ *AgeReading) {
			r.ServerLines.Lines = append(r.ServerLines.Lines, line(first.ReadAt.Add(time.Hour), pastThresholdRelation, "done"))
		}, false},
		"the next reading at the threshold": {func(_ *Record, _, next *AgeReading) { next.Age = freezeThreshold }, false},
		"a done line after the next reading": {func(r *Record, _, next *AgeReading) {
			r.ServerLines.Lines = append(r.ServerLines.Lines, line(next.ReadAt.Add(time.Minute), pastThresholdRelation, "done"))
		}, true},
		"a lock_not_taken line between the readings": {func(r *Record, first, _ *AgeReading) {
			r.ServerLines.Lines = append(r.ServerLines.Lines, line(first.ReadAt.Add(time.Hour), pastThresholdRelation, "lock_not_taken"))
		}, true},
		"a done line of another relation": {func(r *Record, first, _ *AgeReading) {
			r.ServerLines.Lines = append(r.ServerLines.Lines, line(first.ReadAt.Add(time.Hour), "public.embeddings", "done"))
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record, err := readRecord(recordPass)
			if err != nil {
				t.Fatal(err)
			}
			if err := pastThreshold(record, false); err != nil {
				t.Fatal(err)
			}
			var first, next *AgeReading
			for at := range record.Ages.Readings {
				if reading := &record.Ages.Readings[at]; reading.Relation == pastThresholdRelation {
					if first == nil {
						first = reading
					} else {
						next = reading
					}
				}
			}
			row.change(record, first, next)
			rules := failedRules(evaluate(record, deadline))
			if want := []string{"freeze-each-past-threshold"}; row.fail && !slices.Equal(rules, want) || !row.fail && len(rules) != 0 {
				t.Fatalf("the record failed on %v, want a failure of freeze-each-past-threshold alone: %t", rules, row.fail)
			}
		})
	}
	t.Run("a TOAST table's own readings past the threshold", func(t *testing.T) {
		t.Parallel()
		record, err := readRecord(recordPass)
		if err != nil {
			t.Fatal(err)
		}
		for at, reading := range record.Ages.Readings {
			if reading.Kind == "t" {
				record.Ages.Readings[at].Age = freezeThreshold + 2_000_000
			}
		}
		if rules := failedRules(evaluate(record, deadline)); len(rules) != 0 {
			t.Fatalf("a TOAST table's readings past the threshold failed the record on %v; its table's readings judge it", rules)
		}
	})
}

// TestTheEvaluationNamesEveryRuleItApplies keeps the rules the verdict can name in one list, so a
// rule the evaluation adds is a rule the README describes.
func TestTheEvaluationNamesEveryRuleItApplies(t *testing.T) {
	t.Parallel()
	readme, err := os.ReadFile("testdata/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range rules {
		if !strings.Contains(string(readme), "`"+rule+"`") {
			t.Errorf("testdata/README.md does not describe the rule %s", rule)
		}
	}
}
