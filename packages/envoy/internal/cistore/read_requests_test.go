package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// readLine is the summary loop's line for a read request it wrote.
const readLine = "checks asked Dispatch to read a held head from GitHub"

// readRequestOf is the read request the bucket holds for h, and false where it holds none. It reads
// through the bucket's jetstream handle, whose Get takes the test's deadline (testnats.Context).
func readRequestOf(t *testing.T, s *Store, h head) (jetstream.KeyValueEntry, bool) {
	t.Helper()
	entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), readKey(h.owner, h.repo, h.number, h.sha))
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read the read request of %s: %v", h.key(), err)
	}
	return entry, true
}

// A record the summary loop holds on a check run that has not finished, quiet for ten minutes, asks
// Dispatch to read the head from GitHub: one read request, written at the bound and not a
// millisecond before. Dispatch reads it and deletes it; a read of a head GitHub still runs writes
// the same observations again, which leave the record's snapshot as it was, so the same snapshot
// asks again only after a wait that doubles, 20 minutes and then 40, and a request still pending
// when the next falls due is left as it is rather than written again. A new observation moves the
// snapshot and starts the count again, at its own bound.
func TestAHeldHeadWaitingOnAnEndAsksDispatchToReadItOnABackoff(t *testing.T) {
	r := newHeldRig(t)
	h := head{"example-org", "example-repo", "51", "5e1d000000000000000000000000000000000051"}
	r.record(h.check("build", 9501, "completed", "success", "2026-11-30T01:00:00Z"))
	r.record(h.check("deploy", 9502, "in_progress", "", "2026-11-30T01:01:00Z"))
	st := cachedAsStored(t, r.store, h)
	bound := st.LastEventAt + heldBound.Milliseconds()
	writer := &Writer{store: r.store}
	ctx := context.Background()
	answer := func(what string) {
		t.Helper()
		entry, held := readRequestOf(t, r.store, h)
		if !held {
			t.Fatalf("%s: no read request of %s", what, h.key())
		}
		var request readRequest
		if err := json.Unmarshal(entry.Value(), &request); err != nil || request != (readRequest{Kind: "read", Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}) {
			t.Fatalf("%s: the read request holds %s (%v), want one naming %s", what, entry.Value(), err, h.key())
		}
		if err := writer.DoneReading(ctx, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, entry.Revision()); err != nil {
			t.Fatalf("%s: delete the read request: %v", what, err)
		}
	}
	none := func(what string) {
		t.Helper()
		if entry, held := readRequestOf(t, r.store, h); held {
			t.Fatalf("%s: a read request of %s at revision %d, want none", what, h.key(), entry.Revision())
		}
	}

	r.pass(bound - 1)
	none("a millisecond before the bound")
	r.pass(bound)
	answer("at the bound")
	// Dispatch's read finds the run still going and writes what it read, the record's own runs.
	changed, err := writer.RecordRuns(ctx, []contracts.CIObservation{
		h.check("build", 9501, "completed", "success", "2026-11-30T01:00:00Z"),
		h.check("deploy", 9502, "in_progress", "", "2026-11-30T01:01:00Z"),
	})
	if err != nil || changed {
		t.Fatalf("a read of a head GitHub still runs changed the record (%t, %v), want no change", changed, err)
	}
	if again := cachedAsStored(t, r.store, h); again.LastEventAt != st.LastEventAt {
		t.Fatalf("a read of a head GitHub still runs moved its last event from %d to %d", st.LastEventAt, again.LastEventAt)
	}
	minute := time.Minute.Milliseconds()
	r.pass(bound + 20*minute - 1)
	none("a millisecond before the second ask")
	r.pass(bound + 20*minute)
	answer("twenty minutes after the first ask")
	r.pass(bound + 60*minute - 1)
	none("a millisecond before the third ask")
	r.pass(bound + 60*minute)
	pending, held := readRequestOf(t, r.store, h)
	if !held {
		t.Fatal("forty minutes after the second ask: no read request")
	}
	r.pass(bound + 140*minute)
	if still, held := readRequestOf(t, r.store, h); !held || still.Revision() != pending.Revision() {
		t.Fatalf("a request still pending at the fourth ask is at revision %v, want it left at %d", still, pending.Revision())
	}
	if lines := warnings(r.logs, readLine); len(lines) != 4 || lines[3]["pending"] != true || lines[0]["asks"] != float64(1) || lines[3]["asks"] != float64(4) {
		t.Fatalf("the loop logged %d read lines, want four, the last pending:\n%s", len(lines), r.logs.String())
	}
	answer("the pending request")

	r.record(h.check("lint", 9503, "queued", "", "2026-11-30T03:30:00Z"))
	moved := cachedAsStored(t, r.store, h)
	next := moved.LastEventAt + heldBound.Milliseconds()
	r.pass(next - 1)
	none("a millisecond before the new snapshot's bound")
	r.pass(next)
	answer("at the new snapshot's bound")
	if lines := warnings(r.logs, readLine); len(lines) != 5 || lines[4]["asks"] != float64(1) {
		t.Fatalf("the new snapshot's first read line is %v, want asks 1:\n%s", lines, r.logs.String())
	}
}

// A record Dispatch's read made carries no webhook mark, carries nothing (CarriesHead), and the
// listener asks no read of it while it waits on a run: Dispatch's pass reads it on its own wait.
// The listener's first webhook record of the head marks it; the record then carries the head,
// and, held on the same run, it asks for a read. The controls are a read that sets the mark, under
// which the record carries the head at once, and a listener that asks for any held record, under
// which the read-made record asks too.
func TestARecordOnlyDispatchsReadWroteCarriesNothingAndAsksNoRead(t *testing.T) {
	r := newHeldRig(t)
	h := head{"example-org", "example-repo", "59", "5e1d000000000000000000000000000000000059"}
	writer := &Writer{store: r.store}
	ctx := context.Background()
	running := h.check("deploy", 9592, "in_progress", "", "2026-11-30T01:01:00Z")
	if changed, err := writer.RecordRuns(ctx, []contracts.CIObservation{running}); err != nil || !changed {
		t.Fatalf("Dispatch's read of the head wrote %t (%v), want a new record", changed, err)
	}
	st := cachedAsStored(t, r.store, h)
	if st.Webhook {
		t.Fatalf("the record Dispatch's read made is %+v, want it without the webhook mark", st)
	}
	if carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha); err != nil || carriage.Carried {
		t.Fatalf("a record no webhook wrote answers %+v (%v), want it carrying nothing", carriage, err)
	}
	bound := st.LastEventAt + heldBound.Milliseconds()
	r.pass(bound)
	if entry, held := readRequestOf(t, r.store, h); held {
		t.Fatalf("the listener asked a read of a record no webhook wrote, at revision %d", entry.Revision())
	}

	r.record(running)
	r.wantMarkedAndAsked(h, bound+time.Minute.Milliseconds())
}

// wantMarkedAndAsked fails unless h's record holds the webhook mark and carries its head, and the
// rig's pass at now, once the store's copy holds the marked record, asks a read of it.
func (r *heldRig) wantMarkedAndAsked(h head, now int64) {
	r.t.Helper()
	writer := &Writer{store: r.store}
	if webhooked := getState(r.t, r.store, h.owner, h.repo, h.number, h.sha); !webhooked.Webhook {
		r.t.Fatal("the listener's webhook record of the head left the record without the webhook mark")
	}
	if carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha); err != nil || !carriage.Carried {
		r.t.Fatalf("a record a webhook wrote, holding a run, answers %+v (%v), want it carrying its head", carriage, err)
	}
	waitCached(r.t, r.store, h.key(), func(st State) bool { return st.Webhook })
	r.pass(now)
	if _, held := readRequestOf(r.t, r.store, h); !held {
		r.t.Fatalf("a held record a webhook wrote asked no read:\n%s", r.logs.String())
	}
}

// A record written without the webhook mark -- every record in the bucket when this release is
// deployed, and one a listener or Dispatch of the release before writes again -- held on a check
// run that has not finished, asks no read and carries nothing, as a record Dispatch's read made:
// no webhook of this release has said that webhooks keep it, so Dispatch's pass reads its head on
// its own wait. A webhook of the head that changes no check marks it, which is a write of its own,
// and the record then carries the head and asks for a read at the next pass. The control is the
// rule that a record carries its head unless a read made it, under which the record asks at the
// bound and carries its head before any webhook.
func TestARecordWrittenWithoutTheWebhookMarkAsksNoReadUntilAWebhookMarksIt(t *testing.T) {
	r, fake := newHeldRigOnFake(t)
	h := head{"example-org", "example-repo", "60", "5e1d000000000000000000000000000000000060"}
	// The record's last event is a minute before the store's clock, which stands until the row
	// moves it, so a write that stamped the record would stamp another moment than this one.
	lastEventAt := fake.Now().Add(-time.Minute).UnixMilli()
	raw := `{"owner":"` + h.owner + `","repo":"` + h.repo + `","number":"` + h.number + `","sha":"` + h.sha + `",` +
		`"checks":{"deploy":{"name":"deploy","check_run_id":9602,"url":"https://example-host/runs/9602","status":"in_progress","conclusion":"","observed_at":"2026-11-30T01:01:00Z"}},` +
		`"suites":{},"last_event_at":` + strconv.FormatInt(lastEventAt, 10) + `,"generation":1,"emitted_count":0,"settled_emitted":false,"schema":1}`
	if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), []byte(raw)); err != nil {
		t.Fatalf("store the record written without the mark: %v", err)
	}
	waitCached(t, r.store, h.key(), func(st State) bool { return st.LastEventAt == lastEventAt })
	writer := &Writer{store: r.store}
	if carriage, err := writer.CarriesHead(h.owner, h.repo, h.number, h.sha); err != nil || carriage.Carried {
		t.Fatalf("a record written without the webhook mark answers %+v (%v), want it carrying nothing", carriage, err)
	}
	bound := lastEventAt + heldBound.Milliseconds()
	r.pass(bound)
	if entry, held := readRequestOf(t, r.store, h); held {
		t.Fatalf("the listener asked a read of a record written without the webhook mark, at revision %d", entry.Revision())
	}
	r.wantHeldLines(1, "at the bound")

	r.record(h.check("deploy", 9602, "in_progress", "", "2026-11-30T01:01:00Z"))
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.LastEventAt != lastEventAt {
		t.Fatalf("the webhook that changed no check moved the record's last event from %d to %d", lastEventAt, st.LastEventAt)
	}
	r.wantMarkedAndAsked(h, bound+time.Minute.Milliseconds())
}

const fixtureActionsAppID = "15368"

// forkSuiteWaiting is GitHub Actions' suite of a workflow run waiting for a person to approve it,
// on a fork's pull request: completed, action_required, no run, and no pull request listed on it.
func forkSuiteWaiting(h head, id string) contracts.CIObservation {
	suite := suiteObservation(h, id, fixtureActionsAppID, "completed", "action_required", "2026-11-30T05:32:05Z")
	suite.SuiteListsNoPullRequest = true
	return suite
}

// A record a webhook marked whose head waits for a person to approve a workflow run -- GitHub
// Actions' suite completed with the conclusion action_required, no run and no pull request listed,
// as GitHub answers a fork's pull request from a first-time contributor, beside a workflow that ran
// at once and passed -- is held, not settled green: it publishes nothing at any pass, its held line
// names the suite as it is written, with the status waiting and its conclusion, and at the bound it
// asks Dispatch to read the head, so the read after the approval writes the runs GitHub then runs.
// A fork head's own record carries no mark, since its webhooks name no pull request, and is held
// the same way while Dispatch's pass reads it on its own wait. The controls are a write of the
// suite completed, as GitHub reports it, under a hold rule that holds no completed suite, under
// which the record settles green before the approval, and a held line that names the conclusion of
// a completed suite alone, under which the line reads status=waiting with no conclusion.
func TestAForkHeadWaitingForApprovalOfAWorkflowRunIsHeldAndAsksForARead(t *testing.T) {
	r := newHeldRig(t)
	h := head{"example-org", "example-repo", "56", "5e1d000000000000000000000000000000000056"}
	r.record(h.check("lint", 9561, "completed", "success", "2026-11-30T05:32:00Z"))
	r.record(forkSuiteWaiting(h, "125398687191"))
	st := cachedAsStored(t, r.store, h)
	bound := st.LastEventAt + heldBound.Milliseconds()

	for _, at := range []int64{st.LastEventAt + time.Second.Milliseconds(), bound - 1, bound} {
		r.pass(at)
	}
	if published := r.pub.count(); published != 0 {
		t.Fatalf("a head waiting for approval of a workflow run published %d settlements, want none: %v", published, r.pub.all())
	}
	if _, held := readRequestOf(t, r.store, h); !held {
		t.Fatalf("a head waiting for approval asked no read at the bound:\n%s", r.logs.String())
	}
	line := r.wantHeldLines(1, "at the bound")[0]
	if suites, _ := line["suites"].([]any); len(suites) != 1 || suites[0] != "125398687191 app="+fixtureActionsAppID+" status=waiting conclusion=action_required" {
		t.Fatalf("the held line names the suites %v, want the suite waiting for approval with its conclusion", line["suites"])
	}
}

// A fork head's record as a writer that knows no waiting status left it -- a finished run, and
// GitHub Actions' suite completed with the conclusion action_required, with no no_pull_request and
// no webhook field, since that writer's Suite and State have neither -- is ready to settle: the
// older rule holds no completed suite, so it settles the head green on CI GitHub has not run.
// Dispatch's read of the same suite at the same updated_at, listing no pull request, writes it in
// the form of a workflow run waiting for approval -- the status waiting, its conclusion
// action_required and NoPullRequest kept -- and reports a change, which moves the record's last
// event. The record so written, with the webhook field and every no_pull_request taken out, as the
// listener of the release before reads it, is not ready: that listener keeps the status and holds
// GitHub Actions' suite that has not completed. The same observation again changes nothing, and
// neither does GitHub's report of the suite in progress at the same updated_at, which ranks below
// the completed suite the form stands for. GitHub's approved suite, completed with the conclusion
// failure at a newer updated_at, replaces the form with the status completed. The controls are the
// earlier rule, which writes the hold only as no_pull_request, under which the record the older
// listener reads is ready; an ordering by the status a suite is written with rather than the one
// GitHub reported, under which the waiting write ranks below the stored completed suite and is
// refused at the same updated_at, and the report in progress replaces the form.
func TestASuiteWaitingForApprovalIsWrittenInAFormTheListenerOfTheReleaseBeforeHolds(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	h := head{"example-org", "example-repo", "61", "5e1d000000000000000000000000000000000061"}
	const suiteID, lastEventAt = "900", int64(1764480780000)
	raw := `{"owner":"` + h.owner + `","repo":"` + h.repo + `","number":"` + h.number + `","sha":"` + h.sha + `",` +
		`"checks":{"lint":{"name":"lint","check_run_id":9611,"url":"https://example-host/runs/9611","status":"completed","conclusion":"success","observed_at":"2026-11-30T05:33:00Z"}},` +
		`"suites":{"` + suiteID + `":{"id":"` + suiteID + `","app_id":"` + fixtureActionsAppID + `","status":"completed","conclusion":"action_required","observed_at":"2026-11-30T05:32:05Z"}},` +
		`"last_event_at":` + strconv.FormatInt(lastEventAt, 10) + `,"generation":1,"emitted_count":0,"settled_emitted":false,"schema":1}`
	if _, err := s.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), []byte(raw)); err != nil {
		t.Fatalf("store the record a writer of the release before left: %v", err)
	}
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !settlementReady(st) {
		t.Fatalf("the record a writer of the release before left is not ready, want it ready as the older rule reads it: %+v", st)
	}

	waiting := forkSuiteWaiting(h, suiteID)
	if changed, err := s.recordSuite(ctx, waiting, byRead); err != nil || !changed {
		t.Fatalf("Dispatch's read of the suite waiting for approval changed the record %t (%v), want a change", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if suite := st.Suites[suiteID]; suite.Status != approvalWaitStatus || suite.Conclusion != "action_required" || !suite.NoPullRequest {
		t.Fatalf("the suite waiting for approval is written %+v, want status %s, conclusion action_required, no pull request listed", suite, approvalWaitStatus)
	}
	if st.LastEventAt == lastEventAt {
		t.Fatalf("the write of the suite waiting for approval left the record's last event at %d, want it moved", lastEventAt)
	}
	if older := asTheOlderListenerReads(t, s, h); settlementReady(older) {
		t.Fatalf("the record as the listener of the release before reads it is ready, want it held: %+v", older.Suites)
	}

	if changed, err := s.recordSuite(ctx, waiting, byRead); err != nil || changed {
		t.Fatalf("the same observation again changed the record %t (%v), want no change", changed, err)
	}
	running := suiteObservation(h, suiteID, fixtureActionsAppID, "in_progress", "", waiting.ObservedAt)
	running.SuiteListsNoPullRequest = true
	if changed, err := s.recordSuite(ctx, running, byRead); err != nil || changed {
		t.Fatalf("GitHub's report of the suite in progress at the same updated_at changed the record %t (%v), want no change", changed, err)
	}

	approved := suiteObservation(h, suiteID, fixtureActionsAppID, "completed", "failure", "2026-11-30T06:10:00Z")
	approved.SuiteListsNoPullRequest = true
	if changed, err := s.recordSuite(ctx, approved, byRead); err != nil || !changed {
		t.Fatalf("GitHub's approved suite changed the record %t (%v), want a change", changed, err)
	}
	if suite := getState(t, s, h.owner, h.repo, h.number, h.sha).Suites[suiteID]; suite.Status != "completed" || suite.Conclusion != "failure" {
		t.Fatalf("the approved suite is written %+v, want status completed, conclusion failure", suite)
	}
}

// asTheOlderListenerReads is h's record in the bucket as a listener that writes no mark
// reads it: with no webhook mark and no no_pull_request on any suite, since that listener's State
// and Suite have neither field, and neither decode of this release reads them for another field.
func asTheOlderListenerReads(t *testing.T, s *Store, h head) State {
	t.Helper()
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	st.Webhook = false
	for id, suite := range st.Suites {
		suite.NoPullRequest = false
		st.Suites[id] = suite
	}
	return st
}

// Two shapes of an action_required suite that hold nothing, and settle. GitHub Actions' suite
// that lists its pull request, as on a head in the pull request's own repository where a bot's
// review started a workflow that waits for approval nobody gives: holding it would leave the head
// unsettled for good. And another App's action_required suite, whose run concluding so is in the
// record and already counts as failing. The controls are a hold that ignores the pull request
// GitHub listed, which holds the first, and a hold of any App's suite, which holds the second.
func TestAnActionRequiredSuiteThatListsItsPullRequestOrIsAnotherAppsHoldsNothing(t *testing.T) {
	r := newHeldRig(t)
	own := head{"example-org", "example-repo", "4209", "7f035bfa41000000000000000000000000000000"}
	r.record(own.check("lint", 9581, "completed", "success", "2026-11-30T05:32:00Z"))
	r.record(suiteObservation(own, "125398687400", fixtureActionsAppID, "completed", "action_required", "2026-11-30T05:32:05Z"))
	if st := cachedAsStored(t, r.store, own); !settlementReady(st) {
		t.Fatal("GitHub Actions' action_required suite that lists its pull request held the head: a bot's review wait nobody approves would hold it for good")
	}

	other := head{"example-org", "example-repo", "57", "5e1d000000000000000000000000000000000057"}
	r.record(other.check("scan", 9571, "completed", "action_required", "2026-11-30T05:32:00Z"))
	theirs := suiteObservation(other, "125398687300", "777", "completed", "action_required", "2026-11-30T05:32:05Z")
	theirs.SuiteListsNoPullRequest = true
	r.record(theirs)
	if st := cachedAsStored(t, r.store, other); !settlementReady(st) {
		t.Fatal("another App's action_required suite held its head: its run concluding so already counts as failing")
	}
}

// A suite written again with only GitHub's listing of a pull request changed is written, and
// settles nothing again: the settled record keeps its generation, its last event and its one
// published settlement, as a newer commit status in the same state does. A Dispatch writes that
// fact back after a listener that does not keep it dropped it, and a re-arm there would void that
// listener's claim at every verify read. The control is a comparison that re-arms on the listing
// alone, which publishes the record a second time.
func TestASuiteWrittenAgainWithOnlyItsPullRequestListingChangedSettlesNothingAgain(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "58", "5e1d000000000000000000000000000000000058"}
	if err := record(s, h.check("lint", 9591, "completed", "success", "2026-11-30T05:33:00Z")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	const suiteID = "125398687600"
	suite := suiteObservation(h, suiteID, fixtureActionsAppID, "completed", "success", "2026-11-30T05:33:05Z")
	if err := record(s, suite); err != nil {
		t.Fatalf("record the suite: %v", err)
	}
	cachedAsStored(t, s, h)
	pub := &recPub{}
	logger := logging.New("test")
	runSummaryTick(s, pub, 0, logger)
	if published := pub.count(); published != 1 {
		t.Fatalf("the ready record published %d settlements, want one", published)
	}
	settled := cachedAsStored(t, s, h)

	suite.SuiteListsNoPullRequest = true
	if err := record(s, suite); err != nil {
		t.Fatalf("record the suite again with its listing: %v", err)
	}
	again := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !again.Suites[suiteID].NoPullRequest {
		t.Fatalf("the suite written again holds %+v, want its listing recorded", again.Suites[suiteID])
	}
	if again.Generation != settled.Generation || again.LastEventAt != settled.LastEventAt || !again.SettledEmitted {
		t.Fatalf("a write of the listing alone moved the record from generation %d, last event %d to %d, %d (settled %t)",
			settled.Generation, settled.LastEventAt, again.Generation, again.LastEventAt, again.SettledEmitted)
	}
	waitCached(t, s, h.key(), func(st State) bool { return st.Suites[suiteID].NoPullRequest })
	runSummaryTick(s, pub, 0, logger)
	if published := pub.count(); published != 1 {
		t.Fatalf("a write of the listing alone published %d settlements in all, want the one before it", published)
	}
}

// A record held for a reason a read of GitHub does not mend asks nothing: one that overflowed,
// which never settles, and one that holds no check run at all (a commit status alone). Each still
// gets its held line.
func TestAHeldHeadThatWaitsOnNoEndAsksNoRead(t *testing.T) {
	t.Run("an overflowed record", func(t *testing.T) {
		r := newHeldRig(t)
		h := head{"example-org", "example-repo", "52", "5e1d000000000000000000000000000000000052"}
		r.record(h.check("deploy", 9601, "in_progress", "", "2026-11-30T01:01:00Z"))
		cachedAsStored(t, r.store, h)
		if err := r.store.markOverflowed(h.key()); err != nil {
			t.Fatalf("mark the record overflowed: %v", err)
		}
		st := cachedAsStored(t, r.store, h)
		r.pass(st.LastEventAt + heldBound.Milliseconds() + time.Hour.Milliseconds())
		r.wantHeldLines(1, "an overflowed record")
		if entry, held := readRequestOf(t, r.store, h); held {
			t.Fatalf("an overflowed record asked a read at revision %d", entry.Revision())
		}
	})
	t.Run("a record of a commit status alone", func(t *testing.T) {
		r := newHeldRig(t)
		h := head{"example-org", "example-repo", "53", "5e1d000000000000000000000000000000000053"}
		if _, err := r.store.recordStatus(context.Background(), h.status("local/test", "success", "2026-11-30T01:00:00Z")); err != nil {
			t.Fatalf("record the status: %v", err)
		}
		st := cachedAsStored(t, r.store, h)
		r.pass(st.LastEventAt + heldBound.Milliseconds() + time.Hour.Milliseconds())
		r.wantHeldLines(1, "a record of a commit status alone")
		if entry, held := readRequestOf(t, r.store, h); held {
			t.Fatalf("a record with no check asked a read at revision %d", entry.Revision())
		}
	})
}

// A read request is Dispatch's, never a record. Dispatch's ReadRequests lists it with the revision
// DoneReading deletes it at, and a delete at another revision leaves it. A Dispatch of the release
// before read requests lists the verify requests alone (VerifyRequests) and so never sees it, and a
// listener of that release decodes it as a record stored under another key than its own and keeps
// none of it (decodeState); this listener's copy keeps no entry of it either (isRequestKey).
func TestAReadRequestIsListedByDispatchAloneAndIsNoRecord(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "54", "5e1d000000000000000000000000000000000054"}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	ctx := context.Background()
	if written, err := s.requestRead(ctx, ciHead); err != nil || !written {
		t.Fatalf("write the read request: %t, %v", written, err)
	}
	if written, err := s.requestRead(ctx, ciHead); err != nil || written {
		t.Fatalf("a second request while the first is pending wrote %t (%v), want nothing written", written, err)
	}
	// The writer lists the verify requests from one watch of them, as every writer of a Dispatch
	// process does (VerifyWatch), ended at the test's end (newVerifyWatch).
	requests := newVerifyWatch(t)
	writer := &Writer{store: s, requests: requests}
	verify, err := writer.VerifyRequests(ctx)
	if err != nil || len(verify) != 0 {
		t.Fatalf("the verify listing answered %+v (%v), want no request: the release before read requests would read this one", verify, err)
	}
	reads, err := writer.ReadRequests(ctx)
	if err != nil || len(reads) != 1 || reads[0].Head != ciHead {
		t.Fatalf("the read listing answered %+v (%v), want the one request of %s", reads, err, h.key())
	}
	entry, held := readRequestOf(t, s, h)
	if !held || entry.Revision() != reads[0].Revision {
		t.Fatalf("the listing names revision %d, the bucket holds %v", reads[0].Revision, entry)
	}
	if _, keep, err := decodeState(kvwatch.Entry{Key: entry.Key(), Value: entry.Value(), Revision: entry.Revision()}); keep || err != nil {
		t.Fatalf("an earlier listener's decode keeps the read request (%t, %v), want nothing kept", keep, err)
	}
	// The watcher delivers the bucket in order, so once the copy holds a record written after the
	// request, the watcher has delivered the request too.
	marker := head{"example-org", "example-repo", "55", "5e1d000000000000000000000000000000000055"}
	if err := record(s, marker.check("build", 9701, "completed", "success", "2026-11-30T01:00:00Z")); err != nil {
		t.Fatalf("record the marker: %v", err)
	}
	cachedAsStored(t, s, marker)
	s.mu.RLock()
	_, cached := s.cache.Get(entry.Key())
	s.mu.RUnlock()
	if cached {
		t.Fatal("the listener's copy keeps an entry of a read request")
	}

	if err := writer.DoneReading(ctx, ciHead, entry.Revision()+1); err != nil {
		t.Fatalf("a delete at another revision: %v", err)
	}
	if _, held := readRequestOf(t, s, h); !held {
		t.Fatal("a delete at another revision took the request away")
	}
	if err := writer.DoneReading(ctx, ciHead, entry.Revision()); err != nil {
		t.Fatalf("the delete at the listed revision: %v", err)
	}
	if _, held := readRequestOf(t, s, h); held {
		t.Fatal("the delete at the listed revision left the request")
	}
	if reads, err := writer.ReadRequests(ctx); err != nil || len(reads) != 0 {
		t.Fatalf("the read listing after the delete answered %+v (%v), want none", reads, err)
	}
}

// A read of the CI bucket asks the stream's leader about no verify request and no read request: the
// copy keeps no row of either (ciCache.Apply, isRequestKey), so a leader read of one would answer a
// request the copy then drops, for every request the bucket holds at every read. Of the keys the
// stream lists, a record's, a verify request's and a read request's, none of which the copy holds,
// Unmarked names the record's alone.
func TestAReadOfTheCIBucketAsksTheLeaderAboutNoRequest(t *testing.T) {
	s := &Store{}
	s.cache = newCICopy(s)
	cache := ciCache{s}
	cache.BeginRead(kvwatch.Read{Epoch: 1})
	h := head{"example-org", "example-repo", "56", "5e1d000000000000000000000000000000000056"}
	record := Key(h.owner, h.repo, h.number, h.sha)
	got := cache.Unmarked([]string{record, verifyKey(h.owner, h.repo, h.number, h.sha), readKey(h.owner, h.repo, h.number, h.sha)})
	if want := []string{record}; !slices.Equal(got, want) {
		t.Fatalf("Unmarked = %v, want %v: the record the copy lacks, and no request, which the copy keeps no row of", got, want)
	}
}
