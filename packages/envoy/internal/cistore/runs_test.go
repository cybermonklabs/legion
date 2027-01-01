package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func runIDs(runs []Check) []uint64 {
	ids := make([]uint64, len(runs))
	for i, run := range runs {
		ids[i] = uint64(run.CheckRunID)
	}
	return ids
}

func rewriteAsEarlierBuild(t *testing.T, s *Store, edit func(st *State)) {
	t.Helper()
	rewriteHeadAsEarlierBuild(t, s, head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}, edit)
}

func rewriteHeadAsEarlierBuild(t *testing.T, s *Store, h head, edit func(st *State)) []byte {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	edit(&st)
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode the record: %v", err)
	}
	delete(wire, "runs")
	delete(wire, "runs_whole")
	delete(wire, "suite_facts")
	for _, check := range wire["checks"].(map[string]any) {
		for _, member := range []string{"suite_id", "started_at", "completed_at"} {
			delete(check.(map[string]any), member)
		}
	}
	if raw, err = json.Marshal(wire); err != nil {
		t.Fatalf("encode the earlier build's record: %v", err)
	}
	if _, err := s.watcher.KV().WatchHandle().Update(testnats.Context(t), h.key(), raw, entry.Revision()); err != nil {
		t.Fatalf("write the earlier build's record: %v", err)
	}
	return raw
}

func TestEachRunOfANameIsKeptWithItsSuite(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ctx := context.Background()
	dispatched := suiteRun("unit-tests-2 / test", 149586833002, contracts.GithubActionsAppID, "131569297724")
	pull := suiteRun("unit-tests-2 / test", 149587544943, contracts.GithubActionsAppID, "131569176232")
	other := suiteRun("unit-tests-2 / test", 149590000000, "57789", "131569999999")
	for _, run := range []contracts.CIObservation{pull, other} {
		if _, err := s.Record(ctx, run); err != nil {
			t.Fatalf("record run %d: %v", run.CheckRunID, err)
		}
	}
	before, _ := recordRunsStored(t, s)
	fake.Advance(time.Minute)
	queued := dispatched
	queued.Status, queued.Conclusion, queued.CompletedAt, queued.ObservedAt = "queued", "", "", "2026-12-10T23:05:01Z"
	if _, err := s.Record(ctx, queued); err != nil {
		t.Fatalf("record the older run queued: %v", err)
	}
	if _, err := s.Record(ctx, dispatched); err != nil {
		t.Fatalf("record the older run finished: %v", err)
	}
	if _, err := s.Record(ctx, queued); err != nil {
		t.Fatalf("record the older run queued again: %v", err)
	}
	st, _ := recordRunsStored(t, s)
	held := st.Checks["unit-tests-2 / test"]
	if held.CheckRunID != 149590000000 || held.SuiteID != "131569999999" || held.AppID != "57789" {
		t.Fatalf("Checks holds %+v, want run 149590000000 of suite 131569999999", held)
	}
	runs := st.Runs["unit-tests-2 / test"]
	if got := runIDs(runs); !reflect.DeepEqual(got, []uint64{149586833002, 149587544943}) {
		t.Fatalf("Runs holds %v, want the two other runs sorted by id", got)
	}
	want := Check{Name: dispatched.CheckName, CheckRunID: 149586833002, URL: dispatched.URL, Status: "completed", Conclusion: "success",
		ObservedAt: dispatched.ObservedAt, AppID: contracts.GithubActionsAppID, SuiteID: "131569297724",
		StartedAt: "2026-12-10T23:05:01Z", CompletedAt: "2026-12-10T23:09:44Z"}
	if runs[0] != want {
		t.Fatalf("the older run is kept as %+v, want %+v", runs[0], want)
	}
	if runs[1].SuiteID != "131569176232" || runs[1].Concluded != (ConcludedRun{}) {
		t.Fatalf("the run Checks held before is kept as %+v, want it with its suite and no concluded run", runs[1])
	}
	if st.Hash() == before.Hash() || st.Generation <= before.Generation || st.LastEventAt != fake.Now().UnixMilli() {
		t.Fatalf("a distinct retained current run did not move publication identity: before %+v, after %+v", before, st)
	}
}

// A record this build's listener creates starts whole, as one the reconcile's writer creates does.
func TestARecordTheListenerCreatesStartsWhole(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	if _, err := s.Record(context.Background(), suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	if st, _ := recordRunsStored(t, s); !st.RunsWhole {
		t.Fatalf("the record the listener created = %+v, want its runs whole", st)
	}
	other := suiteRun("test", 7, contracts.GithubActionsAppID, "100")
	other.Number = "43"
	if _, err := dispatchWriter(t, conn).RecordRuns(context.Background(), []contracts.CIObservation{other}); err != nil {
		t.Fatalf("write the run through the reconcile's writer: %v", err)
	}
	if st := getState(t, s, recordRunsOwner, recordRunsRepo, "43", recordRunsSHA); !st.RunsWhole {
		t.Fatalf("the record the reconcile's writer created = %+v, want its runs whole", st)
	}
}

// A record that a writer of the build before rewrote, which drops the runs and their mark, reads
// as not whole, and this build's next write keeps it so, since the runs it adds are only the runs
// written since.
func TestARecordAnEarlierWriterRewroteIsNotWhole(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	if _, err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	rewriteAsEarlierBuild(t, s, func(*State) {})
	if st, _ := recordRunsStored(t, s); st.RunsWhole {
		t.Fatalf("the rewritten record = %+v, want it not whole", st)
	}
	if _, err := s.Record(ctx, suiteRun("lint", 8, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record a run after the rewrite: %v", err)
	}
	if st, _ := recordRunsStored(t, s); st.RunsWhole {
		t.Fatalf("this build's write after the rewrite left %+v, want it not whole", st)
	}
}

// Runs that a writer of the build before dropped stay out of the record: that writer drops Runs
// and writes a newer run of the name into Checks, and this build's next run of the name keeps
// only the run Checks held, so the record reads as not whole. A whole listing of the head's check
// runs (Writer.RecordHeadRuns) puts each run back and marks the runs whole.
func TestRunsThatAnEarlierWriterDroppedAreNotWhole(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	ctx := context.Background()
	first := suiteRun("test", 7, contracts.GithubActionsAppID, "100")
	second := suiteRun("test", 8, contracts.GithubActionsAppID, "200")
	third := suiteRun("test", 9, contracts.GithubActionsAppID, "300")
	fourth := suiteRun("test", 10, contracts.GithubActionsAppID, "400")
	for _, run := range []contracts.CIObservation{first, second} {
		if _, err := s.Record(ctx, run); err != nil {
			t.Fatalf("record run %d: %v", run.CheckRunID, err)
		}
	}
	rewriteAsEarlierBuild(t, s, func(st *State) {
		st.Checks["test"] = Check{Name: "test", CheckRunID: 9, URL: third.URL, Status: third.Status, Conclusion: third.Conclusion, ObservedAt: third.ObservedAt}
	})
	if _, err := s.Record(ctx, fourth); err != nil {
		t.Fatalf("record run 10: %v", err)
	}
	st, _ := recordRunsStored(t, s)
	if got := runIDs(st.Runs["test"]); st.RunsWhole || !reflect.DeepEqual(got, []uint64{9}) {
		t.Fatalf("after the earlier writer's write the record holds runs %v, whole %v; want only run 9, not whole", got, st.RunsWhole)
	}
	h := contracts.CIHead{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA}
	if changed, err := writer.RecordHeadRuns(ctx, h, HeadListing{Runs: []contracts.CIObservation{first, second, third, fourth}}); err != nil || !changed {
		t.Fatalf("RecordHeadRuns = %v, %v; want a change", changed, err)
	}
	st, _ = recordRunsStored(t, s)
	if got := runIDs(st.Runs["test"]); !st.RunsWhole || !reflect.DeepEqual(got, []uint64{7, 8, 9}) || st.Checks["test"].CheckRunID != 10 {
		t.Fatalf("after the whole listing the record holds runs %v beside %d, whole %v; want 7, 8 and 9 beside 10, whole", got, st.Checks["test"].CheckRunID, st.RunsWhole)
	}
	if got := st.Runs["test"][2].SuiteID; got != "300" {
		t.Fatalf("the listing left run 9 with suite %q, want 300", got)
	}
}

// A whole listing of a head's check runs marks a record whose runs are not whole as whole also
// where it lists no run, and refuses a run of another head before it writes anything.
func TestAWholeListingOfAHeadsRunsMakesTheRunsWhole(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	ctx := context.Background()
	if _, err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	rewriteAsEarlierBuild(t, s, func(*State) {})
	h := contracts.CIHead{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA}
	other := suiteRun("test", 8, contracts.GithubActionsAppID, "100")
	other.SHA = "0123456789abcdef0123456789abcdef01234567"
	if _, err := writer.RecordHeadRuns(ctx, h, HeadListing{Runs: []contracts.CIObservation{other}}); err == nil {
		t.Fatal("RecordHeadRuns took a run of another head")
	}
	if st, _ := recordRunsStored(t, s); st.RunsWhole {
		t.Fatalf("a refused listing wrote %+v", st)
	}
	if changed, err := writer.RecordHeadRuns(ctx, h, HeadListing{}); err != nil || !changed {
		t.Fatalf("RecordHeadRuns of no run = %v, %v; want the mark written", changed, err)
	}
	if st, _ := recordRunsStored(t, s); !st.RunsWhole {
		t.Fatalf("an empty whole listing left %+v, want its runs whole", st)
	}
}

// A whole listing written under GitHub's spelling of the repository's name goes into the head's
// record under another spelling too (recordOtherSpellings): the record that a build before
// RunsWhole wrote there, which lacks the listing's newer run, then holds that run and reads whole,
// alone as when its alias has expired and folded with it (MergeStates), as the settler reads the
// head. The listing makes no record under a spelling the bucket did not hold.
func TestAWholeListingFoldsIntoTheHeadsOtherSpellings(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	ctx := context.Background()
	if _, err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	rewriteAsEarlierBuild(t, s, func(*State) {})
	upper := contracts.CIHead{Owner: strings.ToUpper(recordRunsOwner), Repo: strings.ToUpper(recordRunsRepo), Number: recordRunsNumber, SHA: recordRunsSHA}
	listing := []contracts.CIObservation{suiteRun("test", 7, contracts.GithubActionsAppID, "100"), suiteRun("test", 9, contracts.GithubActionsAppID, "100")}
	for i := range listing {
		listing[i].Owner, listing[i].Repo = upper.Owner, upper.Repo
	}
	h := head{upper.Owner, upper.Repo, upper.Number, upper.SHA}
	leftOut := actionsRun(h, "tester", 11, "100", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	if _, err := writer.RecordHeadRuns(ctx, upper, HeadListing{Runs: listing, Dropped: []contracts.CIObservation{leftOut},
		Suites: []contracts.CIObservation{completedSuite(h, "100", 3, "2026-11-19T15:40:00Z")}}); err != nil {
		t.Fatalf("RecordHeadRuns under %s/%s: %v", upper.Owner, upper.Repo, err)
	}
	earlier, _ := recordRunsStored(t, s)
	whole := getState(t, s, upper.Owner, upper.Repo, upper.Number, upper.SHA)
	if !earlier.RunsWhole || earlier.Checks["test"].CheckRunID != 9 || !slices.Equal(runIDs(earlier.Runs["test"]), []uint64{7}) {
		t.Fatalf("after one whole listing under %s/%s the earlier build's record holds %+v and other runs %v, whole %v; want the listing's newer run 9, run 7 beside it, and whole",
			upper.Owner, upper.Repo, earlier.Checks["test"], runIDs(earlier.Runs["test"]), earlier.RunsWhole)
	}
	for spelling, record := range map[string]State{"the asked spelling": whole, "the other spelling": earlier} {
		if suite := record.Suites["100"]; suite.Status != "completed" || suite.LatestRuns != 3 || !slices.Equal(record.DroppedRuns["100"], []checkRunID{11}) {
			t.Errorf("the record under %s holds suite %+v with left-out runs %v, want the listing's completed suite of 3 runs and its left-out run 11, or it waits for them for ever", spelling, suite, record.DroppedRuns)
		}
	}
	if folded := MergeStates(earlier, whole); !folded.RunsWhole || folded.Checks["test"].CheckRunID != 9 {
		t.Fatalf("the fold of both records reads whole %v with run %d; want whole with run 9", folded.RunsWhole, folded.Checks["test"].CheckRunID)
	}
	mixed := Key("Example-Org", recordRunsRepo, recordRunsNumber, recordRunsSHA)
	if _, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), mixed); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("the bucket holds %s after the listing (%v), want no record made under a spelling it did not hold", mixed, err)
	}
}

func suiteRun(name string, id uint64, appID, suite string) contracts.CIObservation {
	run := recordRunsCheck(name, id, "completed", "success", "2026-12-10T23:09:44Z")
	run.AppID, run.SuiteID = appID, suite
	run.StartedAt, run.CompletedAt = "2026-12-10T23:05:01Z", "2026-12-10T23:09:44Z"
	return run
}
