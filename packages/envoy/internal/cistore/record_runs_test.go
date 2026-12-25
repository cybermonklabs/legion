package cistore

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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

func recordRunsStored(t *testing.T, s *Store) (State, uint64) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA))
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
		if err := s.Record(t.Context(), run); err != nil {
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
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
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
			entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA))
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
