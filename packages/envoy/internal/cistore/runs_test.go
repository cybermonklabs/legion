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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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
	st, revision := recordRunsStored(t, s)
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
	if _, err := s.watcher.KV().WatchHandle().Update(testnats.Context(t), Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA), raw, revision); err != nil {
		t.Fatalf("write the earlier build's record: %v", err)
	}
}

func TestEachRunOfANameIsKeptWithItsSuite(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ctx := context.Background()
	dispatched := suiteRun("unit-tests-2 / test", 149586833002, contracts.GithubActionsAppID, "131569297724")
	pull := suiteRun("unit-tests-2 / test", 149587544943, contracts.GithubActionsAppID, "131569176232")
	other := suiteRun("unit-tests-2 / test", 149590000000, "57789", "131569999999")
	for _, run := range []contracts.CIObservation{pull, other} {
		if err := s.Record(ctx, run); err != nil {
			t.Fatalf("record run %d: %v", run.CheckRunID, err)
		}
	}
	before, _ := recordRunsStored(t, s)
	fake.Advance(time.Minute)
	queued := dispatched
	queued.Status, queued.Conclusion, queued.CompletedAt, queued.ObservedAt = "queued", "", "", "2026-12-10T23:05:01Z"
	if err := s.Record(ctx, queued); err != nil {
		t.Fatalf("record the older run queued: %v", err)
	}
	if err := s.Record(ctx, dispatched); err != nil {
		t.Fatalf("record the older run finished: %v", err)
	}
	if err := s.Record(ctx, queued); err != nil {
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
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	if err := s.Record(context.Background(), suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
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
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	if err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	rewriteAsEarlierBuild(t, s, func(*State) {})
	if st, _ := recordRunsStored(t, s); st.RunsWhole {
		t.Fatalf("the rewritten record = %+v, want it not whole", st)
	}
	if err := s.Record(ctx, suiteRun("lint", 8, contracts.GithubActionsAppID, "100")); err != nil {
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
		if err := s.Record(ctx, run); err != nil {
			t.Fatalf("record run %d: %v", run.CheckRunID, err)
		}
	}
	rewriteAsEarlierBuild(t, s, func(st *State) {
		st.Checks["test"] = Check{Name: "test", CheckRunID: 9, URL: third.URL, Status: third.Status, Conclusion: third.Conclusion, ObservedAt: third.ObservedAt}
	})
	if err := s.Record(ctx, fourth); err != nil {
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
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	ctx := context.Background()
	if err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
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

func putRunCensusAlias(t *testing.T, s *Store, edit func(*State)) (State, uint64) {
	t.Helper()
	alias, _ := recordRunsStored(t, s)
	alias.Owner, alias.Repo, alias.RunsWhole = "Example-Org", "Example-Repo", false
	key := Key(alias.Owner, alias.Repo, alias.Number, alias.SHA)
	if edit != nil {
		edit(&alias)
	}
	raw, err := json.Marshal(alias)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), key, raw)
	if err != nil {
		t.Fatal(err)
	}
	return alias, revision
}

func TestHeadRunListingRecoversOnlyIncompleteCaseAliases(t *testing.T) {
	for _, requestedAlias := range []bool{false, true} {
		name := "incomplete_other_spelling"
		if requestedAlias {
			name = "incomplete_requested_spelling"
		}
		t.Run(name, func(t *testing.T) {
			r := newMissedRig(t)
			run := recordRunsCheck("build", 7, "completed", "success", "2026-11-19T15:35:00Z")
			r.record(run)
			whole, _ := recordRunsStored(t, r.store)
			alias, aliasRevision := putRunCensusAlias(t, r.store, func(st *State) {
				st.SettledHash, st.VerifyStopped, st.VerifyStops = st.Hash(), st.Hash(), 1
			})
			requested := whole.head()
			if requestedAlias {
				requested = alias.head()
				run.Owner, run.Repo = alias.Owner, alias.Repo
			}
			writer := &Writer{store: r.store}
			r.fake.Advance(time.Second)
			if changed, err := writer.RecordHeadRuns(t.Context(), requested, HeadListing{Runs: []contracts.CIObservation{run}}); err != nil || !changed {
				t.Fatalf("recover aliases = %t, %v", changed, err)
			}
			recovered := getState(t, r.store, alias.Owner, alias.Repo, alias.Number, alias.SHA)
			if !recovered.RunsWhole || recovered.Generation <= alias.Generation || recovered.Hash() != alias.Hash() ||
				recovered.SettledEmitted || recovered.SettledHash != alias.SettledHash || recovered.LastEventAt != r.fake.Now().UnixMilli() ||
				recovered.Owner != alias.Owner || recovered.Repo != alias.Repo ||
				recovered.VerifyStopped != alias.VerifyStopped || recovered.VerifyStops != alias.VerifyStops || recovered.VerifyRetryAt != alias.VerifyRetryAt {
				t.Fatalf("recovery changed identity, verified evidence or stop fields: before %+v after %+v", alias, recovered)
			}
			aliasKey := Key(alias.Owner, alias.Repo, alias.Number, alias.SHA)
			entry, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), aliasKey)
			if err != nil || entry.Revision() <= aliasRevision {
				t.Fatalf("alias recovery revision = %v, %v, want past %d", entry, err, aliasRevision)
			}
			recoveredRevision := entry.Revision()
			if after, _ := recordRunsStored(t, r.store); !reflect.DeepEqual(after, whole) {
				t.Fatalf("the listing changed the whole record it adds nothing to: before %+v after %+v", whole, after)
			}
			if changed, err := writer.RecordHeadRuns(t.Context(), requested, HeadListing{Runs: []contracts.CIObservation{run}}); err != nil || changed {
				t.Fatalf("repeat recovered listing = %t, %v, want unchanged", changed, err)
			}
			entry, err = r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), aliasKey)
			if err != nil || entry.Revision() != recoveredRevision {
				t.Fatalf("unchanged complete alias was rewritten: %v, %v", entry, err)
			}
		})
	}
	t.Run("overflowed_alias", func(t *testing.T) {
		r := newMissedRig(t)
		run := recordRunsCheck("build", 7, "completed", "success", "2026-11-19T15:35:00Z")
		r.record(run)
		whole, _ := recordRunsStored(t, r.store)
		alias, revision := putRunCensusAlias(t, r.store, func(st *State) { st.Overflowed = true })
		writer := &Writer{store: r.store}
		if changed, err := writer.RecordHeadRuns(t.Context(), whole.head(), HeadListing{Runs: []contracts.CIObservation{run}}); err != nil || changed {
			t.Fatalf("listing beside an overflowed alias = %t, %v, want unchanged", changed, err)
		}
		entry, err := r.store.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(alias.Owner, alias.Repo, alias.Number, alias.SHA))
		if err != nil || entry.Revision() != revision {
			t.Fatalf("overflowed alias was rewritten: %v, %v", entry, err)
		}
		if carriage, err := writer.CarriesHead(whole.Owner, whole.Repo, whole.Number, whole.SHA); err != nil || !carriage.Carried || !carriage.Overflowed {
			t.Fatalf("overflowed alias stopped carrying the head: %+v, %v", carriage, err)
		}
	})
}

func TestHeadRunListingDoesNotRecreateADisappearedAlias(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	first := recordRunsCheck("build", 7, "completed", "success", "2026-11-19T15:35:00Z")
	if err := s.Record(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	alias, _ := putRunCensusAlias(t, s, nil)
	aliasKey := Key(alias.Owner, alias.Repo, alias.Number, alias.SHA)
	writer := dispatchWriter(t, conn)
	deleted := false
	writer.store.casHook = func(key string) {
		if key == aliasKey && !deleted {
			deleted = true
			if err := s.watcher.KV().WatchHandle().Delete(testnats.Context(t), key); err != nil {
				t.Error(err)
			}
		}
	}
	second := recordRunsCheck("lint", 8, "completed", "success", "2026-11-19T15:36:00Z")
	head := contracts.CIHead{Owner: first.Owner, Repo: first.Repo, Number: first.Number, SHA: first.SHA}
	if changed, err := writer.RecordHeadRuns(t.Context(), head, HeadListing{Runs: []contracts.CIObservation{first, second}}); err != nil || !changed || !deleted {
		t.Fatalf("listing while an alias disappears = %t, %v, deleted=%t", changed, err, deleted)
	}
	if _, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), aliasKey); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("disappeared alias was recreated: %v", err)
	}
	if current, _ := recordRunsStored(t, s); !current.RunsWhole || current.Checks["lint"].CheckRunID != 8 {
		t.Fatalf("the requested write was lost with the alias: %+v", current)
	}
}

func TestHeadRunListingKeepsPartialAliasFailureVisible(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	first := recordRunsCheck("build", 7, "completed", "success", "2026-11-19T15:35:00Z")
	if err := s.Record(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	alias, revision := putRunCensusAlias(t, s, nil)
	aliasKey := Key(alias.Owner, alias.Repo, alias.Number, alias.SHA)
	writer := dispatchWriter(t, conn)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer.store.casHook = func(key string) {
		if key == aliasKey {
			cancel()
		}
	}
	second := recordRunsCheck("lint", 8, "completed", "success", "2026-11-19T15:36:00Z")
	head := contracts.CIHead{Owner: first.Owner, Repo: first.Repo, Number: first.Number, SHA: first.SHA}
	if changed, err := writer.RecordHeadRuns(ctx, head, HeadListing{Runs: []contracts.CIObservation{first, second}}); !changed || !errors.Is(err, context.Canceled) {
		t.Fatalf("failed alias write hid partial recovery: changed=%t err=%v", changed, err)
	}
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), aliasKey)
	if err != nil || entry.Revision() != revision {
		t.Fatalf("failed alias write changed its durable record: %v, %v", entry, err)
	}
	if carriage, err := writer.CarriesHead(head.Owner, head.Repo, head.Number, head.SHA); err != nil || carriage.Carried {
		t.Fatalf("partial recovery claimed the effective head was carried: %+v, %v", carriage, err)
	}
	writer.store.casHook = nil
	if changed, err := writer.RecordHeadRuns(t.Context(), head, HeadListing{Runs: []contracts.CIObservation{first, second}}); err != nil || !changed {
		t.Fatalf("later listing did not recover the failed alias: %t, %v", changed, err)
	}
	if carriage, err := writer.CarriesHead(head.Owner, head.Repo, head.Number, head.SHA); err != nil || !carriage.Carried {
		t.Fatalf("recovered aliases remained uncarried: %+v, %v", carriage, err)
	}
}

func TestAFailedCompleteAliasWriteLeavesIncompleteAliasesOwed(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	first := recordRunsCheck("build", 7, "completed", "success", "2026-11-19T15:35:00Z")
	if err := s.Record(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	requested, _ := recordRunsStored(t, s)
	partial, partialRevision := putRunCensusAlias(t, s, nil)
	complete := requested
	complete.Owner, complete.Repo = "EXAMPLE-ORG", "EXAMPLE-REPO"
	raw, err := json.Marshal(complete)
	if err != nil {
		t.Fatal(err)
	}
	completeKey := Key(complete.Owner, complete.Repo, complete.Number, complete.SHA)
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), completeKey, raw); err != nil {
		t.Fatal(err)
	}
	rewriteAsEarlierBuild(t, s, func(*State) {})
	writer := dispatchWriter(t, conn)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attempted := false
	writer.store.casHook = func(key string) {
		if key == completeKey {
			attempted = true
			cancel()
		}
	}
	added := recordRunsCheck("lint", 8, "completed", "failure", "2026-11-19T15:36:00Z")
	if changed, err := writer.RecordHeadRuns(ctx, requested.head(), HeadListing{Runs: []contracts.CIObservation{first, added}}); changed || !errors.Is(err, context.Canceled) || !attempted {
		t.Fatalf("a failed complete-record write answered changed=%t, err=%v, attempted=%t; incomplete records must remain owed", changed, err, attempted)
	}
	if after := getState(t, s, requested.Owner, requested.Repo, requested.Number, requested.SHA); after.RunsWhole {
		t.Fatal("the requested incomplete record became whole before the complete alias accepted its listing")
	}
	if after := getState(t, s, partial.Owner, partial.Repo, partial.Number, partial.SHA); after.RunsWhole {
		t.Fatal("an incomplete alias became whole before the complete alias accepted its listing")
	}
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), Key(partial.Owner, partial.Repo, partial.Number, partial.SHA))
	if err != nil || entry.Revision() != partialRevision {
		t.Fatalf("the failed complete-record write changed an incomplete alias: %v, %v", entry, err)
	}
}

func TestARecordWithNoRoomKeepsNoListingFromTheHeadsOthers(t *testing.T) {
	r := newMissedRig(t)
	first := recordRunsCheck("build", 7, "completed", "success", "2026-11-19T15:35:00Z")
	second := recordRunsCheck("lint", 8, "completed", "failure", "2026-11-19T15:36:00Z")
	r.record(first)
	full, _ := putRunCensusAlias(t, r.store, func(st *State) {
		st.RunsWhole = true
		st.Checks["deploy"] = Check{Name: "deploy", CheckRunID: 9, Status: "completed", Conclusion: "success", ObservedAt: first.ObservedAt, URL: "x"}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		deploy := st.Checks["deploy"]
		deploy.URL = strings.Repeat("x", maxEvidenceBytes-len(raw)-20)
		st.Checks["deploy"] = deploy
	})
	rewriteAsEarlierBuild(t, r.store, func(*State) {})
	head := contracts.CIHead{Owner: first.Owner, Repo: first.Repo, Number: first.Number, SHA: first.SHA}
	writer := &Writer{store: r.store}
	if changed, err := writer.RecordHeadRuns(t.Context(), head, HeadListing{Runs: []contracts.CIObservation{first, second}}); !changed || !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("a listing one record has no room for answered %t, %v; want the others written and the refusal told", changed, err)
	}
	if st := getState(t, r.store, head.Owner, head.Repo, head.Number, head.SHA); !st.RunsWhole || st.Checks["lint"].Conclusion != "failure" {
		t.Fatalf("the requested record stayed incomplete beside the full one: %+v", st)
	}
	if st := getState(t, r.store, full.Owner, full.Repo, full.Number, full.SHA); len(st.Checks) != 2 {
		t.Fatalf("the full record took part of a listing it has no room for: %d checks", len(st.Checks))
	}
}

func TestAListingRechecksTheIdentityOfAnotherSpelling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		racing  bool
		refused bool
		edit    func(*State)
	}{
		{"different_owner", false, false, func(st *State) { st.Owner = "another-org" }},
		{"different_repository", false, false, func(st *State) { st.Repo = "another-repo" }},
		{"different_pull_request", false, false, func(st *State) { st.Number = "43" }},
		{"different_commit", false, false, func(st *State) { st.SHA = "another-sha" }},
		{"stored_spelling_does_not_match_key", false, false, func(st *State) { st.Owner = recordRunsOwner }},
		{"identity_changes_before_write", true, true, func(st *State) { st.SHA = "another-sha" }},
		{"alias_becomes_complete_before_write", true, false, func(st *State) { st.RunsWhole = true }},
		{"alias_overflows_before_write", true, false, func(st *State) { st.Overflowed = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			run := recordRunsCheck("build", 7, "completed", "success", "2026-11-19T15:35:00Z")
			if err := s.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			var edit func(*State)
			if !tc.racing {
				edit = tc.edit
			}
			alias, revision := putRunCensusAlias(t, s, edit)
			aliasKey := Key("Example-Org", "Example-Repo", recordRunsNumber, recordRunsSHA)
			writer := dispatchWriter(t, conn)
			raced := false
			writer.store.casHook = func(key string) {
				if key != aliasKey || !tc.racing || raced {
					return
				}
				raced = true
				tc.edit(&alias)
				raw, err := json.Marshal(alias)
				if err != nil {
					t.Error(err)
					return
				}
				revision, err = s.watcher.KV().WatchHandle().Put(testnats.Context(t), key, raw)
				if err != nil {
					t.Error(err)
				}
			}
			head := contracts.CIHead{Owner: run.Owner, Repo: run.Repo, Number: run.Number, SHA: run.SHA}
			added := recordRunsCheck("unit", 8, "completed", "success", "2026-11-19T15:36:00Z")
			if changed, err := writer.RecordHeadRuns(t.Context(), head, HeadListing{Runs: []contracts.CIObservation{run, added}}); !changed || (err != nil) != tc.refused || raced != tc.racing {
				t.Fatalf("alias identity/completeness guard: changed=%t err=%v raced=%t, want the requested record written whatever its other spelling holds", changed, err, raced)
			}
			if st := getState(t, s, run.Owner, run.Repo, run.Number, run.SHA); st.Checks["unit"].CheckRunID != 8 {
				t.Fatalf("the requested record holds %+v, want the listing's run 8", st.Checks)
			}
			entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), aliasKey)
			if err != nil {
				t.Fatal(err)
			}
			var after State
			if err := json.Unmarshal(entry.Value(), &after); err != nil {
				t.Fatal(err)
			}
			if alias.RunsWhole {
				if entry.Revision() <= revision || !after.RunsWhole || after.Checks["unit"].CheckRunID != 8 {
					t.Fatalf("another spelling that became complete holds %+v, want the listing's run 8 beside its own", after.Checks)
				}
				return
			}
			if entry.Revision() != revision || !reflect.DeepEqual(after, alias) {
				t.Fatalf("the listing wrote a record of another head or one that overflowed: before %+v after %+v", alias, after)
			}
		})
	}
}

// A whole listing written under GitHub's spelling of the repository's name goes into the head's
// record under another spelling too (recordOtherSpellings): the record that a build before
// RunsWhole wrote there, which lacks the listing's newer run, then holds that run and reads whole,
// alone as when its alias has expired and folded with it (MergeStates), as the settler reads the
// head. The listing makes no record under a spelling the bucket did not hold.
func TestAWholeListingFoldsIntoTheHeadsOtherSpellings(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	ctx := context.Background()
	if err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	rewriteAsEarlierBuild(t, s, func(*State) {})
	upper := contracts.CIHead{Owner: strings.ToUpper(recordRunsOwner), Repo: strings.ToUpper(recordRunsRepo), Number: recordRunsNumber, SHA: recordRunsSHA}
	listing := []contracts.CIObservation{suiteRun("test", 7, contracts.GithubActionsAppID, "100"), suiteRun("test", 9, contracts.GithubActionsAppID, "100")}
	for i := range listing {
		listing[i].Owner, listing[i].Repo = upper.Owner, upper.Repo
	}
	if _, err := writer.RecordHeadRuns(ctx, upper, HeadListing{Runs: listing}); err != nil {
		t.Fatalf("RecordHeadRuns under %s/%s: %v", upper.Owner, upper.Repo, err)
	}
	earlier, _ := recordRunsStored(t, s)
	whole := getState(t, s, upper.Owner, upper.Repo, upper.Number, upper.SHA)
	if !earlier.RunsWhole || earlier.Checks["test"].CheckRunID != 9 || !slices.Equal(runIDs(earlier.Runs["test"]), []uint64{7}) {
		t.Fatalf("after one whole listing under %s/%s the earlier build's record holds %+v and other runs %v, whole %v; want the listing's newer run 9, run 7 beside it, and whole",
			upper.Owner, upper.Repo, earlier.Checks["test"], runIDs(earlier.Runs["test"]), earlier.RunsWhole)
	}
	if folded := MergeStates(earlier, whole); !folded.RunsWhole || folded.Checks["test"].CheckRunID != 9 {
		t.Fatalf("the fold of both records reads whole %v with run %d; want whole with run 9", folded.RunsWhole, folded.Checks["test"].CheckRunID)
	}
	mixed := Key("Example-Org", recordRunsRepo, recordRunsNumber, recordRunsSHA)
	if _, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), mixed); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("the bucket holds %s after the listing (%v), want no record made under a spelling it did not hold", mixed, err)
	}
}
