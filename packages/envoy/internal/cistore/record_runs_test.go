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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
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
		URL:        fmt.Sprintf("https://github.com/example-org/example-repo/actions/runs/1/job/%d", id),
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

func recordRunsPut(t *testing.T, s *Store) time.Time {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA))
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	return entry.Created()
}

func TestRecordRunsKeepsEveryRuleOfARunInOneWrite(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	for _, seed := range []contracts.CIObservation{
		recordRunsCheck("build", 7, "completed", "success", "2026-11-22T00:05:00Z"),
		recordRunsCheck("ci-ok", 9, "completed", "success", "2026-11-22T00:05:00Z"),
	} {
		if _, err := s.Record(ctx, seed); err != nil {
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

// If this test fails because it is brittle, delete it.
func TestRecordRunsPastTheRecordBoundWritesNoneOfThem(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	if _, err := s.Record(ctx, recordRunsCheck("seed", 1, "completed", "success", "2026-11-22T00:05:00Z")); err != nil {
		t.Fatalf("seed: %v", err)
	}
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

func TestRecordRunsRefusesTheRunsOfTwoHeads(t *testing.T) {
	t.Parallel()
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
			if order.lateFailure && (st.Hash() == before.Hash() || st.Generation <= before.Generation || len(st.Runs["go-tests"]) != 1) {
				t.Fatalf("the unresolved failed run did not move reporting identity or was not kept: before %+v, after %+v", before, st)
			}
			want := Check{Name: "go-tests", CheckRunID: 300, URL: neutral.URL, Status: "completed", Conclusion: "neutral", ObservedAt: neutral.ObservedAt}
			if got := st.Checks["go-tests"]; got != want {
				t.Fatalf("go-tests is %+v, want the neutral run alone, %+v", got, want)
			}
			if sum := SummaryOf(st); sum.ConcludedRuns != nil || !slices.Equal(sum.Skipped.Checks, []string{"go-tests"}) || sum.Failed.Count != 0 {
				t.Fatalf("the settlement names skipped %v, failed %v and concluded runs %+v; want go-tests skipped alone",
					sum.Skipped.Checks, sum.Failed.Checks, sum.ConcludedRuns)
			}
			if sum := SummaryOf(st); sum.RunCounts == nil || sum.RunCounts.Unresolved != 2 ||
				len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].Conclusion != "failure" {
				t.Fatalf("the unknown-App failure was lost from reporting: %+v", sum.CheckRunDetails)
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
			if st.Checks["go-tests"] != before.Checks["go-tests"] || st.Hash() == before.Hash() || st.Generation <= before.Generation {
				t.Fatalf("the %s run 200 changed the name-level check or did not rearm reporting: before %+v, after %+v",
					tc.name, before, st)
			}
			if kept := st.Runs["go-tests"]; len(kept) != 1 || kept[0].CheckRunID != 200 {
				t.Fatalf("the %s run 200 is kept as %+v, want it among the name's other runs", tc.name, kept)
			}
			if sum := SummaryOf(st); sum.ConcludedRuns != nil {
				t.Fatalf("the settlement names concluded runs %+v, want none", sum.ConcludedRuns)
			}
			sum := SummaryOf(st)
			if sum.RunCounts == nil || sum.RunCounts.Unresolved != 2 || len(sum.CheckRunDetails) != 2 ||
				sum.CheckRunDetails[0].ID != 200 || sum.CheckRunDetails[0].Status != tc.run.Status {
				t.Fatalf("the %s run was lost from the unresolved report: %+v", tc.name, sum.CheckRunDetails)
			}
		})
	}
}

func TestARepeatOfAnOlderResultIsNoNewsOnceTheNewerRunLostItsOwn(t *testing.T) {
	t.Parallel()
	const app = "271000"
	type step struct {
		id        uint64
		state, at string
	}
	both := []step{{101, "success", "15:02"}, {102, "success", "15:03"}}
	skipped := step{102, "skipped", "15:06"}
	passed := []ConcludedRunRef{{Name: "test", ID: 101, Conclusion: "success", Group: "passed"}}
	failed := []ConcludedRunRef{{Name: "test", ID: 100, Conclusion: "failure", Group: "failed"}}
	for n, tc := range []struct {
		name        string
		first, then []step
		kept        []ConcludedRunRef
		unlinked    bool
		packed      bool
	}{
		{name: "the newer run is reset before it is skipped", first: both, then: []step{{102, "queued", "15:04"}, {102, "in_progress", "15:05"}, skipped}, kept: passed},
		{name: "the newer run is skipped at once", first: both, then: []step{skipped}, kept: passed},
		{name: "the repeat has no link", first: both, then: []step{{102, "in_progress", "15:04"}, skipped}, kept: passed, unlinked: true},
		{name: "the record is packed", first: both, then: []step{{102, "in_progress", "15:04"}, skipped}, kept: passed, packed: true},
		{name: "the older run is reset too", first: both, then: []step{{101, "in_progress", "15:04"}, skipped}},
		{name: "the older run is skipped too", first: append(both[:2:2], skipped), then: []step{{101, "skipped", "15:07"}}},
		{name: "the older run is skipped after a newer one that never had a result", first: []step{both[0], skipped}, then: []step{{101, "skipped", "15:07"}}},
		{name: "the older run is skipped too, and one before it failed", first: append([]step{{100, "failure", "15:01"}}, both[0], both[1], skipped), then: []step{{101, "skipped", "15:07"}}, kept: failed},
		{name: "the older run is skipped too, and the failure before it comes last", first: append(both[:2:2], skipped), then: []step{{101, "skipped", "15:07"}, {100, "failure", "15:01"}}, kept: failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(9010+n)
			others := 0
			if tc.packed {
				var runs []contracts.CIObservation
				for i := range 260 {
					run := appRunAt(h, "deploy", uint64(201+i), app, "success", "15:01")
					run.URL = "https://example.com/" + strings.Repeat("x", 1400)
					runs = append(runs, run)
				}
				recordAtOnce(t, r.store, h, runs)
				others = 1
			}
			observed := func(s step) contracts.CIObservation {
				run := appRunAt(h, "test", s.id, app, s.state, s.at)
				run.URL = fmt.Sprintf("https://example.com/runs/%d", s.id)
				if s.state == "queued" || s.state == "in_progress" {
					run.Status, run.Conclusion, run.CompletedAt = s.state, "", ""
				}
				return run
			}
			for _, s := range tc.first {
				r.record(observed(s))
			}
			before := RunCounts{Passed: 1 + others}
			if tc.first[len(tc.first)-1] == skipped {
				before = RunCounts{Passed: others, Skipped: 1}
			}
			r.wantSettled(h, 1, before, "the first steps")
			for _, s := range tc.then {
				r.record(observed(s))
			}
			told := r.wantSettled(h, 2, RunCounts{Passed: others, Skipped: 1}, "no result is left of the newer run")
			wantStoredPacked(t, r.store, h, tc.packed)
			if !slices.Equal(told.ConcludedRuns, tc.kept) {
				t.Errorf("the settlement keeps %+v as the older results, want %+v", told.ConcludedRuns, tc.kept)
			}
			repeat := observed(both[0])
			if tc.unlinked {
				repeat.URL = ""
			}
			r.record(repeat)
			r.wantSettled(h, 2, RunCounts{Passed: others, Skipped: 1}, "the older run's first result again")
		})
	}
}

func TestAnOlderResultOutlivesAStaleRowOfItsRun(t *testing.T) {
	t.Parallel()
	const app = "271000"
	r, h := newMissedRig(t), missedHead(9030)
	r.record(appRunAt(h, "test", 101, app, "success", "15:02"), appRunAt(h, "test", 102, app, "skipped", "15:06"))
	started := appRunAt(h, "test", 101, app, "", "15:01")
	started.Status, started.CompletedAt = "in_progress", ""
	r.put(h, func(st *State) {
		row := &st.Runs["test"][0]
		row.Status, row.Conclusion, row.CompletedAt, row.ObservedAt = "in_progress", "", "", started.ObservedAt
	})
	r.record(started)
	st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if kept := st.Checks["test"].Concluded; kept.CheckRunID != 101 || kept.Conclusion != "success" {
		t.Errorf("after the older run's start came again the check keeps %+v, want the pass of run 101", kept)
	}
	if row := st.Runs["test"][0]; row.CheckRunID != 101 || row.Conclusion != "success" {
		t.Errorf("the row of the older run is %+v, want the pass that the check kept", row)
	}
}

func TestALaterCopyOfAnEarlierBuildsOlderResultIsNoNews(t *testing.T) {
	t.Parallel()
	const app = "271000"
	for n, tc := range []struct {
		name string
		take func(*missedRig, head, []contracts.CIObservation)
	}{
		{name: "the older run's first result again", take: func(r *missedRig, _ head, runs []contracts.CIObservation) { r.record(runs[0]) }},
		{name: "the older run's later result again", take: func(r *missedRig, _ head, runs []contracts.CIObservation) { r.record(runs[2]) }},
		{name: "a listing of the commit", take: func(r *missedRig, h head, runs []contracts.CIObservation) {
			listing := HeadListing{Runs: []contracts.CIObservation{runs[2], runs[3]}}
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(r.t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, listing); err != nil {
				r.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(9040+n)
			runs := []contracts.CIObservation{
				appRunAt(h, "test", 101, app, "success", "15:01"), appRunAt(h, "test", 102, app, "success", "15:02"),
				appRunAt(h, "test", 101, app, "success", "15:03"), appRunAt(h, "test", 102, app, "skipped", "15:04"),
			}
			r.record(runs...)
			r.put(h, func(st *State) {
				check := st.Checks["test"]
				check.Concluded.ObservedAt = runs[0].ObservedAt
				st.Checks["test"] = check
			})
			told := r.wantSettled(h, 1, RunCounts{Skipped: 1}, "the earlier build's record")
			if want := []ConcludedRunRef{{Name: "test", ID: 101, Conclusion: "success", Group: "passed"}}; !slices.Equal(told.ConcludedRuns, want) {
				t.Fatalf("the settlement keeps %+v as the older results, want %+v", told.ConcludedRuns, want)
			}
			r.put(h, func(st *State) { st.SettledHash = st.Hash() })
			tc.take(r, h, runs)
			r.wantSettled(h, 1, RunCounts{Skipped: 1}, tc.name)
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if kept := st.Checks["test"].Concluded; kept.CheckRunID != 101 || kept.Conclusion != "success" || kept.ObservedAt != runs[2].ObservedAt {
				t.Errorf("the check keeps %+v, want the pass of run 101 at its later time", kept)
			}
			if !st.VerifiedSettlementStands() {
				t.Error("the record lost its verified settlement, want it kept")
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
		t.Fatalf("after run 100 is replayed with no App the record is held for suite gaps %+v, want it ready", heldGaps(st))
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
				t.Errorf("run %d's older copy names App %s and the record is still held for suite gaps %+v, want it ready", row.withNone, app, heldGaps(st))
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
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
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
