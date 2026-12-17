package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordRunsHead is the head every test below writes.
const (
	recordRunsOwner  = "example-org"
	recordRunsRepo   = "example-repo"
	recordRunsNumber = "42"
	recordRunsSHA    = "abcdef1234567890abcdef1234567890abcdef12"
)

// recordRunsCheck is one check run of recordRunsHead.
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

// recordRunsStored is recordRunsHead's record as the bucket holds it, with its revision, read
// through the bucket's jetstream handle, whose Get takes the test's deadline as its context.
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

// recordRunsPut is when the bucket last put recordRunsHead's record, read as recordRunsStored reads
// it: the Created a carriage of the record answers where it carries the head (Carriage.Created).
func recordRunsPut(t *testing.T, s *Store) time.Time {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA))
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	return entry.Created()
}

// A head's runs are one write, and every rule a run meets written alone holds inside it: a queued
// run never replaces the same run finished (observationMayReplace), an older run never replaces a
// newer one of its name (checkRunIDIsOlder), and a run the record lacks is recorded. The write
// moves the record's revision once, and a batch that changes nothing writes nothing.
func TestRecordRunsKeepsEveryRuleOfARunInOneWrite(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	for _, seed := range []contracts.CIObservation{
		recordRunsCheck("build", 7, "completed", "success", "2026-11-22T00:05:00Z"),
		recordRunsCheck("ci-ok", 9, "completed", "success", "2026-11-22T00:05:00Z"),
	} {
		if err := s.Record(ctx, seed); err != nil {
			t.Fatalf("seed %s: %v", seed.CheckName, err)
		}
	}
	_, before := recordRunsStored(t, s)

	stale := []contracts.CIObservation{
		recordRunsCheck("build", 7, "queued", "", "2026-11-22T00:04:00Z"),
		recordRunsCheck("ci-ok", 5, "queued", "", "2026-11-22T00:01:00Z"),
	}
	changed, err := s.recordRuns(ctx, append(stale, recordRunsCheck("lint", 11, "in_progress", "", "2026-11-22T00:06:00Z")))
	if err != nil || !changed {
		t.Fatalf("recordRuns = %v, %v; want the new run to change the record", changed, err)
	}
	st, after := recordRunsStored(t, s)
	if after != before+1 {
		t.Fatalf("the record's revision moved from %d to %d, want one write", before, after)
	}
	if got := st.Checks["build"]; got.CheckRunID != 7 || got.Status != "completed" {
		t.Errorf("build is %+v, want run 7 completed: a queued observation replaced the same run finished", got)
	}
	if got := st.Checks["ci-ok"]; got.CheckRunID != 9 || got.Status != "completed" {
		t.Errorf("ci-ok is %+v, want run 9 completed: an older run replaced a newer one", got)
	}
	if got := st.Checks["lint"]; got.CheckRunID != 11 || got.Status != "in_progress" {
		t.Errorf("lint is %+v, want run 11 in_progress", got)
	}

	changed, err = s.recordRuns(ctx, stale)
	if err != nil || changed {
		t.Fatalf("recordRuns of runs the record's rules refuse = %v, %v; want no change", changed, err)
	}
	if _, again := recordRunsStored(t, s); again != after {
		t.Fatalf("the record's revision moved from %d to %d for a batch that changed nothing", after, again)
	}
}

// A batch that would take the record past its bound is refused whole, never written in part: the
// record is written as it was, marked Overflowed, holding none of the batch's runs, and it never
// settles. Written one at a time, the runs that fitted would have landed before the refusal.
func TestRecordRunsPastTheRecordBoundWritesNoneOfThem(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	if err := s.Record(ctx, recordRunsCheck("seed", 1, "completed", "success", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("seed: %v", err)
	}
	// Job names at the envelope text cap, in a character that costs six bytes in the record, twice
	// over: about 16 of them fill the record's bound, and 200 pass it.
	runs := make([]contracts.CIObservation, 0, 200)
	for i := range 200 {
		name := fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i)
		runs = append(runs, recordRunsCheck(name, uint64(1000+i), "completed", "success", "2026-11-22T00:06:00Z"))
	}

	changed, err := s.recordRuns(ctx, runs)
	if !errors.Is(err, bus.ErrTooLarge) || changed {
		t.Fatalf("recordRuns past the bound = %v, %v; want bus.ErrTooLarge and no change", changed, err)
	}
	st, _ := recordRunsStored(t, s)
	if !st.Overflowed {
		t.Fatalf("the record is not marked Overflowed: %+v", st)
	}
	if len(st.Checks) != 1 || st.Checks["seed"].CheckRunID != 1 {
		t.Fatalf("the record holds %d checks, want the seed alone: a refused batch wrote part of itself", len(st.Checks))
	}
	waitCacheOverflowed(t, s)
	pub := &recPub{}
	runSummaryTick(s, pub, 0, logging.New("test"))
	if pub.count() != 0 {
		t.Fatalf("published %d settlements for a record a refused batch overflowed, want none", pub.count())
	}
}

// The record's bound counts every run it keeps, the runs of one name in each of its suites among
// them: a batch of one name's runs in 200 suites, each counted or of an unknown event and each kept,
// is past the bound and refused whole, the record written as it was and marked Overflowed, as a
// batch of many names' runs is.
func TestRecordRunsOfOneNameInManySuitesPastTheRecordBoundWritesNoneOfThem(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	if err := s.Record(ctx, recordRunsCheck("seed", 1, "completed", "success", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("seed: %v", err)
	}
	name := fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), 0)
	runs := make([]contracts.CIObservation, 0, 200)
	for i := range 200 {
		run := recordRunsCheck(name, uint64(1000+i), "completed", "success", "2026-11-22T00:06:00Z")
		run.SuiteID = fmt.Sprint(5000 + i)
		runs = append(runs, run)
	}

	changed, err := s.recordRuns(ctx, runs)
	if !errors.Is(err, bus.ErrTooLarge) || changed {
		t.Fatalf("recordRuns past the bound = %v, %v; want bus.ErrTooLarge and no change", changed, err)
	}
	st, _ := recordRunsStored(t, s)
	if !st.Overflowed || len(st.Checks) != 1 || st.Checks["seed"].CheckRunID != 1 {
		t.Fatalf("the record is overflowed %v with %d checks, want it marked Overflowed with the seed alone", st.Overflowed, len(st.Checks))
	}
}

// waitCacheOverflowed waits (testwait.Until) until the store's cache holds recordRunsHead's record
// marked Overflowed, so a summary pass reads the record the bucket holds.
func waitCacheOverflowed(t *testing.T, s *Store) {
	t.Helper()
	key := Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	testwait.Until(t, "the cache to hold "+key+" marked Overflowed", func() (string, bool) {
		st, ok := s.cachedState(key)
		if !ok {
			return "no record of " + key, false
		}
		return fmt.Sprintf("overflowed %v, %d checks", st.Overflowed, len(st.Checks)), st.Overflowed
	})
}

// A write carries the runs of one head: runs of two heads are refused before anything is read,
// and neither head gets a record.
func TestRecordRunsRefusesTheRunsOfTwoHeads(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	other := recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:05:00Z")
	other.SHA = "0123456789abcdef0123456789abcdef01234567"

	changed, err := s.recordRuns(context.Background(), []contracts.CIObservation{
		recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z"),
		other,
	})
	if err == nil || changed {
		t.Fatalf("recordRuns of two heads = %v, %v; want a refusal", changed, err)
	}
	for _, sha := range []string{recordRunsSHA, other.SHA} {
		if _, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, sha)); !errors.Is(err, jetstream.ErrKeyNotFound) {
			t.Fatalf("head %s after a refused write: %v, want no record (%v)", sha, err, jetstream.ErrKeyNotFound)
		}
	}
}

// concludedSkipped and concludedFailed are two runs of go-tests on recordRunsHead: the job of the
// pull_request workflow run, which skipped it, and the same job of a workflow_dispatch run of the
// head, which failed and has the lower check-run id.
var (
	concludedSkipped = recordRunsCheck("go-tests", 300, "completed", "skipped", "2026-11-22T00:05:00Z")
	concludedFailed  = recordRunsCheck("go-tests", 200, "completed", "failure", "2026-11-22T00:04:00Z")
)

// recordAll records each run of runs through s's webhook path, in order.
func recordAll(t *testing.T, s *Store, runs ...contracts.CIObservation) {
	t.Helper()
	for _, run := range runs {
		if err := s.Record(t.Context(), run); err != nil {
			t.Fatalf("record %s run %d: %v", run.CheckName, run.CheckRunID, err)
		}
	}
}

// settleRecordRunsHead writes recordRunsHead's record back settled at its own snapshot, its last
// event a minute before fake's now, so the next write that changes it must re-arm it, and answers
// the record and its revision.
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

// A run that concluded skipped does not hide an older run of its name that concluded otherwise:
// with graph-only CI the pull_request workflow run's skipped job can have a higher check-run id
// than a workflow_dispatch run's failed job of the same name, and either may arrive first. In both
// orders the record keeps the skipped run as the check, the highest id as for every check, and the
// failed run as its concluded run (Check.Concluded), and the second run's write is a change like
// any other: it moves the snapshot, re-arms the settled head, clears its settled hash and restarts
// its quiet period. The settlement names the skipped run in check_runs and in the skipped group,
// and no failure in failed or failing_checks, exactly as without the concluded run, which it names
// in concluded_runs with its group alone. The failed run delivered again changes nothing.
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

// A newer run of the name that concludes decides the check alone: a re-run that passed, with a
// higher id than the skipped run, leaves the record no concluded run, and its settlement names no
// concluded_runs. A re-run that has not finished keeps the concluded run in the record, where the
// settlement names it nowhere, since the check's own run did not conclude skipped, and the re-run's
// pass then clears it.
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

// A neutral run is a conclusion its job chose, not a skip: a neutral run newer than a failed run of
// its name decides the check alone, as it did before checks kept concluded runs, in either order the
// two arrive, and the failed run arriving after it changes nothing. The record keeps no concluded
// run, and the settlement names the check in the skipped group, where classify puts a neutral run,
// and in no concluded_runs.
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
			_, revision := recordRunsStored(t, s)
			recordAll(t, s, order.second)
			st, written := recordRunsStored(t, s)
			if order.lateFailure && written != revision {
				t.Fatalf("the failed run under the neutral run moved the record's revision from %d to %d", revision, written)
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

// An older run that did not conclude is no concluded run: under a skipped run of its name, an older
// run that is queued, in progress, completed with no conclusion (which classify reads as running)
// or itself skipped changes nothing, so the record keeps no concluded run and the settlement names
// none.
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
			_, revision := recordRunsStored(t, s)
			recordAll(t, s, tc.run)
			st, written := recordRunsStored(t, s)
			if written != revision || st.Checks["go-tests"].Concluded != (ConcludedRun{}) {
				t.Fatalf("the %s run 200 moved the record's revision from %d to %d and left go-tests %+v; want no change",
					tc.name, revision, written, st.Checks["go-tests"])
			}
			if sum := SummaryOf(st); sum.ConcludedRuns != nil {
				t.Fatalf("the settlement names concluded runs %+v, want none", sum.ConcludedRuns)
			}
		})
	}
}
