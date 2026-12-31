package cistore

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	recordRunsOwner  = "example-org"
	recordRunsRepo   = "example-repo"
	recordRunsNumber = "42"
	recordRunsSHA    = "abcdef1234567890abcdef1234567890abcdef12"
)

func recordRunsCheck(name string, id uint64, status, conclusion, observedAt string) contracts.CIObservation {
	return contracts.CIObservation{
		Owner:      recordRunsOwner,
		Repo:       recordRunsRepo,
		Number:     recordRunsNumber,
		SHA:        recordRunsSHA,
		CheckName:  name,
		CheckRunID: id,
		URL:        fmt.Sprintf("https://github.com/example-org/example-repo/runs/%d", id),
		Status:     status,
		Conclusion: conclusion,
		ObservedAt: observedAt,
	}
}

var recordRunsKey = Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)

func recordRunsFake() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC))
}

func openRecordRunsStore(t *testing.T, conn *natsgo.Conn, fake *clocktest.Fake) *Store {
	t.Helper()
	return openStore(t, conn, WithClock(stampsOn(t, fake)))
}

func readyHead(t *testing.T, s *Store) {
	t.Helper()
	recordAll(t, s, recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z"))
	waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 1)
}

func waitHeadCached(t *testing.T, s *Store, done func(State) bool) {
	t.Helper()
	testwait.Until(t, "the store's cache to hold the record of the head wanted", func() (State, bool) {
		st, ok := s.cachedState(recordRunsKey)
		return st, ok && done(st)
	})
}

func recordRunsStored(t *testing.T, s *Store) (State, uint64) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), recordRunsKey)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	return st, entry.Revision()
}

var (
	concludedSkipped = recordRunsCheck("go-tests", 300, "completed", "skipped", "2026-11-22T00:05:00Z")
	concludedFailed  = recordRunsCheck("go-tests", 200, "completed", "failure", "2026-11-22T00:04:00Z")
)

func recordAll(t *testing.T, s *Store, runs ...contracts.CIObservation) {
	t.Helper()
	for _, run := range runs {
		if _, err := s.Record(t.Context(), run); err != nil {
			t.Fatalf("record %s run %d: %v", run.CheckName, run.CheckRunID, err)
		}
	}
}

func settleRecordRunsHead(t *testing.T, s *Store, fake *clocktest.Fake) (State, uint64) {
	t.Helper()
	recorded, _ := recordRunsStored(t, s)
	putRecord(t, s, head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}, func(st *State) {
		*st = recorded
		st.SettledEmitted = true
		st.EmittedCount = 1
		st.SettledHash = recorded.Hash()
		st.LastEventAt = fake.Now().Add(-time.Minute).UnixMilli()
	})
	return recordRunsStored(t, s)
}

func TestASkippedRunKeepsTheOlderFailedRunOfItsName(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name          string
		first, second contracts.CIObservation
	}{
		{"the failed run arrives after the skipped run", concludedSkipped, concludedFailed},
		{"the failed run arrives before the skipped run", concludedFailed, concludedSkipped},
	} {
		t.Run(order.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := recordRunsFake()
			s := openRecordRunsStore(t, conn, fake)
			recordAll(t, s, recordRunsCheck("build", 100, "completed", "success", "2026-11-22T00:03:00Z"), order.first)
			settled, revision := settleRecordRunsHead(t, s, fake)
			fake.Advance(time.Second)
			recordAll(t, s, order.second)
			st, written := recordRunsStored(t, s)
			if written <= revision || st.Hash() == settled.Hash() || st.SettledEmitted || st.SettledHash != "" ||
				st.Generation != settled.Generation+1 || st.LastEventAt != fake.Now().UnixMilli() {
				t.Fatalf("run %d did not change the record as a change does: before %+v, after %+v", order.second.CheckRunID, settled, st)
			}
			want := Check{
				Name: "go-tests", CheckRunID: 300, URL: concludedSkipped.URL, Status: "completed", Conclusion: "skipped", ObservedAt: concludedSkipped.ObservedAt,
				Concluded: ConcludedRun{CheckRunID: 200, Conclusion: "failure", URL: concludedFailed.URL, ObservedAt: concludedFailed.ObservedAt},
			}
			if got := st.Checks["go-tests"]; got != want {
				t.Fatalf("go-tests is %+v, want the skipped run keeping the failed run, %+v", got, want)
			}

			sum := SummaryOf(st)
			wantRuns := []CheckRunRef{{Name: "build", ID: 100, Conclusion: "success"}, {Name: "go-tests", ID: 300, Conclusion: "skipped"}}
			if !slices.Equal(sum.CheckRuns, wantRuns) || !slices.Equal(sum.Skipped.Checks, []string{"go-tests"}) || sum.Failed.Count != 0 || len(sum.FailingChecks) != 0 {
				t.Fatalf("the settlement names runs %+v, skipped %v, failed %v, failing %+v; want the skipped run in check_runs and skipped, and no failure",
					sum.CheckRuns, sum.Skipped.Checks, sum.Failed.Checks, sum.FailingChecks)
			}
			if want := []ConcludedRunRef{{Name: "go-tests", ID: 200, Conclusion: "failure", Group: "failed"}}; !slices.Equal(sum.ConcludedRuns, want) {
				t.Fatalf("the settlement names concluded runs %+v, want %+v", sum.ConcludedRuns, want)
			}
			plain := st
			plain.Checks = maps.Clone(st.Checks)
			check := plain.Checks["go-tests"]
			check.Concluded = ConcludedRun{}
			plain.Checks["go-tests"] = check
			today := SummaryOf(plain)
			sum.Snapshot, sum.ConcludedRuns, today.Snapshot = "", nil, ""
			if !reflect.DeepEqual(sum, today) {
				t.Fatalf("the concluded run changed the settlement's other fields:\n%+v\nwant, as without it,\n%+v", sum, today)
			}

			recordAll(t, s, concludedFailed)
			if _, again := recordRunsStored(t, s); again != written {
				t.Fatalf("the failed run delivered again moved the record's revision from %d to %d", written, again)
			}
		})
	}
}

func TestANewerRunThatConcludesClearsTheConcludedRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reruns []contracts.CIObservation
	}{
		{"a passed re-run", []contracts.CIObservation{recordRunsCheck("go-tests", 400, "completed", "success", "2026-11-22T00:07:00Z")}},
		{"a re-run that starts and then passes", []contracts.CIObservation{
			recordRunsCheck("go-tests", 400, "in_progress", "", "2026-11-22T00:06:00Z"),
			recordRunsCheck("go-tests", 400, "completed", "success", "2026-11-22T00:07:00Z"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			recordAll(t, s, concludedSkipped, concludedFailed)
			if held, _ := recordRunsStored(t, s); held.Checks["go-tests"].Concluded.CheckRunID != 200 {
				t.Fatalf("go-tests is %+v, want the skipped run keeping the failed run 200", held.Checks["go-tests"])
			}
			last := len(tc.reruns) - 1
			for _, run := range tc.reruns[:last] {
				recordAll(t, s, run)
				st, _ := recordRunsStored(t, s)
				if got := st.Checks["go-tests"]; got.CheckRunID != 400 || got.Concluded.CheckRunID != 200 || got.Concluded.Conclusion != "failure" {
					t.Fatalf("while run 400 is %s, go-tests is %+v; want run 400 keeping the failed run 200", run.Status, got)
				}
				if sum := SummaryOf(st); sum.ConcludedRuns != nil || !slices.Equal(sum.Running.Checks, []string{"go-tests"}) {
					t.Fatalf("while run 400 is %s, the settlement names running %v and concluded runs %+v; want go-tests running and no concluded run",
						run.Status, sum.Running.Checks, sum.ConcludedRuns)
				}
			}
			recordAll(t, s, tc.reruns[last])
			st, _ := recordRunsStored(t, s)
			if got := st.Checks["go-tests"]; got.CheckRunID != 400 || got.Conclusion != "success" || got.Concluded != (ConcludedRun{}) {
				t.Fatalf("go-tests is %+v, want the passed re-run 400 keeping no concluded run", got)
			}
			entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), recordRunsKey)
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}
			var wire struct {
				Checks map[string]map[string]json.RawMessage `json:"checks"`
			}
			if err := json.Unmarshal(entry.Value(), &wire); err != nil {
				t.Fatalf("decode the record: %v", err)
			}
			if raw, ok := wire.Checks["go-tests"]["concluded"]; ok {
				t.Fatalf("the record still writes go-tests's concluded run %s", raw)
			}
			sum := SummaryOf(st)
			payload, err := json.Marshal(sum)
			if err != nil {
				t.Fatalf("encode the settlement: %v", err)
			}
			var settlement map[string]json.RawMessage
			if err := json.Unmarshal(payload, &settlement); err != nil {
				t.Fatalf("decode the settlement: %v", err)
			}
			if raw, ok := settlement["concluded_runs"]; ok || !slices.Equal(sum.Passed.Checks, []string{"go-tests"}) {
				t.Fatalf("the settlement names passed %v and concluded_runs %s; want go-tests passed and no concluded_runs", sum.Passed.Checks, raw)
			}
		})
	}
}

func TestANeutralRunIsNoSkippedRunForTheConcludedRun(t *testing.T) {
	t.Parallel()
	neutral := recordRunsCheck("go-tests", 300, "completed", "neutral", "2026-11-22T00:05:00Z")
	for _, order := range []struct {
		name          string
		first, second contracts.CIObservation
		lateFailure   bool
	}{
		{"the failed run arrives after the neutral run", neutral, concludedFailed, true},
		{"the failed run arrives before the neutral run", concludedFailed, neutral, false},
	} {
		t.Run(order.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			recordAll(t, s, order.first)
			before, _ := recordRunsStored(t, s)
			recordAll(t, s, order.second)
			st, _ := recordRunsStored(t, s)
			if order.lateFailure && (st.Hash() != before.Hash() || st.Generation != before.Generation || len(st.Runs["go-tests"]) != 1) {
				t.Fatalf("the failed run under the neutral run moved the snapshot or the generation, or was not kept: before %+v, after %+v", before, st)
			}
			want := Check{Name: "go-tests", CheckRunID: 300, URL: neutral.URL, Status: "completed", Conclusion: "neutral", ObservedAt: neutral.ObservedAt}
			if got := st.Checks["go-tests"]; got != want {
				t.Fatalf("go-tests is %+v, want the neutral run alone, %+v", got, want)
			}
			if sum := SummaryOf(st); sum.ConcludedRuns != nil || !slices.Equal(sum.Skipped.Checks, []string{"go-tests"}) || sum.Failed.Count != 0 {
				t.Fatalf("the settlement names skipped %v, failed %v and concluded runs %+v; want go-tests skipped alone",
					sum.Skipped.Checks, sum.Failed.Checks, sum.ConcludedRuns)
			}
		})
	}
}

func TestAnOlderRunThatDidNotConcludeIsNoConcludedRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  contracts.CIObservation
	}{
		{"queued", recordRunsCheck("go-tests", 200, "queued", "", "2026-11-22T00:01:00Z")},
		{"in progress", recordRunsCheck("go-tests", 200, "in_progress", "", "2026-11-22T00:02:00Z")},
		{"completed with no conclusion", recordRunsCheck("go-tests", 200, "completed", "", "2026-11-22T00:03:00Z")},
		{"skipped", recordRunsCheck("go-tests", 200, "completed", "skipped", "2026-11-22T00:04:00Z")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			recordAll(t, s, concludedSkipped)
			before, _ := recordRunsStored(t, s)
			recordAll(t, s, tc.run)
			st, _ := recordRunsStored(t, s)
			if st.Checks["go-tests"] != before.Checks["go-tests"] || st.Hash() != before.Hash() || st.Generation != before.Generation {
				t.Fatalf("the %s run 200 changed go-tests from %+v to %+v; want no change of what the settlement reads",
					tc.name, before.Checks["go-tests"], st.Checks["go-tests"])
			}
			if kept := st.Runs["go-tests"]; len(kept) != 1 || kept[0].CheckRunID != 200 {
				t.Fatalf("the %s run 200 is kept as %+v, want it among the name's other runs", tc.name, kept)
			}
			if sum := SummaryOf(st); sum.ConcludedRuns != nil {
				t.Fatalf("the settlement names concluded runs %+v, want none", sum.ConcludedRuns)
			}
		})
	}
}

func TestAnOlderRunReplayedWithNoAppKeepsItsAppAndTheHeadSettles(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	const app = "9000"
	older := recordRunsCheck("lint", 100, "completed", "failure", "2026-12-24T00:01:00Z")
	older.AppID, older.SuiteID = app, "500"
	newer := recordRunsCheck("lint", 200, "completed", "success", "2026-12-24T00:02:00Z")
	newer.AppID, newer.SuiteID = app, "501"
	recordAll(t, s, older, newer)
	before, _ := recordRunsStored(t, s)
	if kept := before.Runs["lint"]; len(kept) != 1 || kept[0].CheckRunID != 100 || kept[0].AppID != app {
		t.Fatalf("run 100 is kept as %+v, want it among lint's other runs with App %s", kept, app)
	}
	if !SettlementReady(before) {
		t.Fatalf("before the replay the record is not ready to settle: %+v", before)
	}
	replayed := older
	replayed.AppID = ""
	recordAll(t, s, replayed)
	st, _ := recordRunsStored(t, s)
	if kept := st.Runs["lint"]; len(kept) != 1 || kept[0].CheckRunID != 100 || kept[0].AppID != app {
		t.Errorf("run 100 replayed with no App is kept as %+v, want App %s", kept, app)
	}
	if !SettlementReady(st) {
		t.Fatalf("after run 100 is replayed with no App the record is held for suite gaps %+v, want it ready", suiteGaps(st, ""))
	}
}

func TestAnOlderCopyThatNamesTheAppFillsARunStoredWithNone(t *testing.T) {
	t.Parallel()
	const app = "9000"
	for _, row := range []struct {
		name      string
		withApp   uint64
		withNone  uint64
		noneSuite string
	}{
		{name: "an older run", withApp: 200, withNone: 100, noneSuite: "500"},
		{name: "the newest run", withApp: 100, withNone: 200, noneSuite: "501"},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			other := recordRunsCheck("lint", row.withApp, "completed", "success", "2026-12-24T00:02:00Z")
			other.AppID, other.SuiteID = app, map[uint64]string{100: "500", 200: "501"}[row.withApp]
			none := recordRunsCheck("lint", row.withNone, "completed", "failure", "2026-12-24T00:05:00Z")
			none.SuiteID = row.noneSuite
			recordAll(t, s, other, none)
			before, _ := recordRunsStored(t, s)
			if SettlementReady(before) {
				t.Fatalf("run %d stored with no App leaves the record ready to settle, want it held for suite %s", row.withNone, row.noneSuite)
			}
			named := none
			named.AppID, named.ObservedAt = app, "2026-12-24T00:01:00Z"
			wantDecision := DecisionTransition
			if row.withNone < row.withApp {
				wantDecision = DecisionRepeat
			}
			if decision, err := s.Record(t.Context(), named); err != nil || decision != wantDecision {
				t.Errorf("run %d's App-only fill answered %q, %v, want %q", row.withNone, decision, err, wantDecision)
			}
			st, _ := recordRunsStored(t, s)
			var got Check
			for run := range st.eachRun() {
				if run.CheckRunID == checkRunID(row.withNone) {
					got = run
				}
			}
			if got.AppID != app || got.ObservedAt != none.ObservedAt || got.Conclusion != "failure" {
				t.Errorf("run %d after an older copy that names App %s is %+v, want the stored copy with App %s", row.withNone, app, got, app)
			}
			if !SettlementReady(st) {
				t.Errorf("run %d's older copy names App %s and the record is still held for suite gaps %+v, want it ready", row.withNone, app, suiteGaps(st, ""))
			}
		})
	}
}

func TestAnAppFillThatMovesARunByAppReArmsASettledHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		first, second        contracts.CIObservation
		fill                 uint64
		fillApp              string
		byApp                string
		wantByAppRun         checkRunID
		wantByAppAfterFilled bool
	}{
		{
			name:   "the newest run takes the App an older run is filed under",
			first:  withApp(recordRunsCheck("lint", 100, "completed", "failure", "2026-12-24T00:01:00Z"), "9000"),
			second: recordRunsCheck("lint", 200, "completed", "success", "2026-12-24T00:05:00Z"),
			fill:   200, fillApp: "9000", byApp: "9000", wantByAppRun: 100, wantByAppAfterFilled: false,
		},
		{
			name:   "an older run takes an App other than the newest run's",
			first:  withApp(recordRunsCheck("lint", 200, "completed", "success", "2026-12-24T00:02:00Z"), "9000"),
			second: recordRunsCheck("lint", 100, "completed", "failure", "2026-12-24T00:05:00Z"),
			fill:   100, fillApp: "7000", byApp: "7000", wantByAppRun: 100, wantByAppAfterFilled: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := recordRunsFake()
			s := openRecordRunsStore(t, conn, fake)
			recordAll(t, s, row.first, row.second)
			stored, _ := recordRunsStored(t, s)
			if _, filed := stored.ChecksByApp["lint"][row.byApp]; filed == row.wantByAppAfterFilled {
				t.Fatalf("before the fill App %s's run of lint is filed %v, want %v: %+v", row.byApp, filed, !row.wantByAppAfterFilled, stored.ChecksByApp)
			}
			settled, _ := settleRecordRunsHead(t, s, fake)
			fake.Advance(time.Second)
			named := row.second
			named.AppID, named.ObservedAt = row.fillApp, "2026-12-24T00:00:30Z"
			if decision, err := s.Record(t.Context(), named); err != nil || decision != DecisionTransition {
				t.Errorf("run %d's App fill changed the per-App evidence and answered %q, %v, want transition", row.fill, decision, err)
			}
			st, _ := recordRunsStored(t, s)
			var filled Check
			for run := range st.eachRun() {
				if run.CheckRunID == checkRunID(row.fill) {
					filled = run
				}
			}
			if filled.AppID != row.fillApp || filled.ObservedAt != row.second.ObservedAt {
				t.Errorf("run %d after an older copy that names App %s is %+v, want the stored copy with that App", row.fill, row.fillApp, filled)
			}
			run, filed := st.ChecksByApp["lint"][row.byApp]
			if filed != row.wantByAppAfterFilled || filed && run.CheckRunID != row.wantByAppRun {
				t.Errorf("after the fill App %s's run of lint is %+v (filed %v), want filed %v with run %d", row.byApp, run, filed, row.wantByAppAfterFilled, row.wantByAppRun)
			}
			if st.Hash() == settled.Hash() || st.SettledEmitted || st.SettledHash != "" ||
				st.Generation != settled.Generation+1 || st.LastEventAt != fake.Now().UnixMilli() {
				t.Errorf("the fill moved the runs by App and did not re-arm the settled head once: before %+v, after %+v", settled, st)
			}
		})
	}
}

func withApp(run contracts.CIObservation, app string) contracts.CIObservation {
	run.AppID = app
	return run
}
