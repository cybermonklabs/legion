package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

const readLine = "checks asked Dispatch to read a held head from GitHub"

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

// If this test fails because it is brittle, delete it.
func TestAHeldHeadWaitingOnAnEndAsksDispatchToReadItOnABackoff(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	h := head{"example-org", "example-repo", "51", "5e1d000000000000000000000000000000000051"}
	r.record(h.check("build", 9501, "completed", "success", "2026-11-30T01:00:00Z"))
	r.record(h.check("deploy", 9502, "in_progress", "", "2026-11-30T01:01:00Z"))
	st := cachedAsStored(t, r.store, h)
	bound := st.LastEventAt + heldBound.Milliseconds()
	writer := &Writer{store: r.store}
	ctx := context.Background()
	answer := func(what string, askedAt int64) {
		t.Helper()
		entry, held := readRequestOf(t, r.store, h)
		if !held {
			t.Fatalf("%s: no read request of %s", what, h.key())
		}
		var request readRequest
		if err := json.Unmarshal(entry.Value(), &request); err != nil || request != (readRequest{Kind: "read", Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, AskedAt: askedAt}) {
			t.Fatalf("%s: the read request holds %s (%v), want one naming %s asked at %d", what, entry.Value(), err, h.key(), askedAt)
		}
		if err := writer.DoneReading(ctx, contracts.CIReadRequest{
			Head:     contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
			Revision: entry.Revision(), Created: entry.Created(),
		}); err != nil {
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
	answer("at the bound", bound)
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
	answer("twenty minutes after the first ask", bound+20*minute)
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
	answer("the pending request", bound+60*minute)

	r.record(h.check("lint", 9503, "queued", "", "2026-11-30T03:30:00Z"))
	moved := cachedAsStored(t, r.store, h)
	next := moved.LastEventAt + heldBound.Milliseconds()
	r.pass(next - 1)
	none("a millisecond before the new snapshot's bound")
	r.pass(next)
	answer("at the new snapshot's bound", next)
	if lines := warnings(r.logs, readLine); len(lines) != 5 || lines[4]["asks"] != float64(1) {
		t.Fatalf("the new snapshot's first read line is %v, want asks 1:\n%s", lines, r.logs.String())
	}
}

func TestAReadRequestThatWasNotWrittenIsAskedForAgainAfterAMinute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		suite    string
		ended    bool
		quiet    time.Duration
		backstop bool
	}{
		{"a commit that waits on an end of a run the record knows no facts of", "711", false, heldAfter, false},
		{"a commit that waits on an end of a run the record knows the start of", "701", false, 0, true},
		{"a re-run that ended short", "701", true, heldDebounce, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldRig(t)
			kv := &writeKV{KeyValue: r.store.watcher.KV().Legacy(), written: map[string][]writtenState{}}
			useKV(t, r.store, kv)
			h := head{"example-org", "example-repo", "61", "5e1d000000000000000000000000000000000061"}
			started := func(suite string, attempt int) {
				t.Helper()
				if _, err := r.store.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{
					Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
					SuiteID: suite, Event: "pull_request", RunID: "9" + suite, Attempt: attempt, RunStartedAt: "2026-11-30T01:00:00Z",
				}); err != nil {
					t.Fatalf("record attempt %d of suite %s: %v", attempt, suite, err)
				}
			}
			started("701", 2)
			end := ""
			if row.ended {
				end = "2026-11-30T01:02:00Z"
			}
			r.record(actionsRun(h, "deploy", 9611, row.suite, "2026-11-30T01:01:00Z", end))
			if row.ended {
				r.record(completedSuite(h, row.suite, 2, "2026-11-30T01:03:00Z"))
			}
			due := cachedAsStored(t, r.store, h).LastEventAt + row.quiet.Milliseconds()
			if row.backstop {
				// The plan's one due: 2 hours after the attempt the running check belongs to started.
				due = time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC).Add(readBackstop).UnixMilli()
			}
			none := func(what string) {
				t.Helper()
				if entry, held := readRequestOf(t, r.store, h); held {
					t.Fatalf("%s: a read request at revision %d, want none", what, entry.Revision())
				}
			}
			r.pass(due - 1)
			none("a millisecond before the ask")
			kv.onWrite(func(call int) error {
				if call == 1 {
					return errors.New("the write is refused")
				}
				return nil
			})
			r.pass(due)
			none("at the refused ask")
			if err := loggedError(r.logs, "checks read request not written"); err == nil {
				t.Fatalf("the refused ask is not logged:\n%s", r.logs.String())
			}
			started("702", 1)
			waitCached(t, r.store, h.key(), func(st State) bool { return st.SuiteFacts["702"].Known() })
			r.pass(due + time.Second.Milliseconds())
			none("a second after the refused ask")
			r.pass(due + readAskRetry.Milliseconds() - 1)
			none("a millisecond before the retry")
			r.pass(due + readAskRetry.Milliseconds())
			if _, held := readRequestOf(t, r.store, h); !held {
				t.Fatal("a minute after the refused ask: no read request")
			}
			if lines := warnings(r.logs, readLine); len(lines) != 1 || lines[0]["asks"] != float64(1) {
				t.Fatalf("the loop logged %d read lines, want the first ask's alone:\n%s", len(lines), r.logs.String())
			}
		})
	}
}

func TestARecordOnlyDispatchsReadWroteCarriesNothingAndAsksNoRead(t *testing.T) {
	t.Parallel()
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

// If this test fails because it is brittle, delete it.
func TestARecordWrittenWithoutTheWebhookMarkAsksNoReadUntilAWebhookMarksIt(t *testing.T) {
	t.Parallel()
	r, fake := newHeldRigOnFake(t)
	h := head{"example-org", "example-repo", "60", "5e1d000000000000000000000000000000000060"}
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

func forkSuiteWaiting(h head, id string) contracts.CIObservation {
	suite := suiteObservation(h, id, fixtureActionsAppID, "completed", "action_required", "2026-11-30T05:32:05Z")
	suite.SuiteListsNoPullRequest = true
	return suite
}

// If this test fails because it is brittle, delete it.
func TestAForkHeadWaitingForApprovalOfAWorkflowRunIsHeldAndAsksForARead(t *testing.T) {
	t.Parallel()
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

// If this test fails because it is brittle, delete it.
func TestASuiteWaitingForApprovalIsWrittenInAFormTheListenerOfTheReleaseBeforeHolds(t *testing.T) {
	t.Parallel()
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
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !SettlementReady(st) {
		t.Fatalf("the record a writer of the release before left is not ready, want it ready as the older rule reads it: %+v", st)
	}

	waiting := forkSuiteWaiting(h, suiteID)
	if changed, _, err := s.recordSuite(ctx, waiting, byRead); err != nil || !changed {
		t.Fatalf("Dispatch's read of the suite waiting for approval changed the record %t (%v), want a change", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if suite := st.Suites[suiteID]; suite.Status != approvalWaitStatus || suite.Conclusion != "action_required" || !suite.NoPullRequest {
		t.Fatalf("the suite waiting for approval is written %+v, want status %s, conclusion action_required, no pull request listed", suite, approvalWaitStatus)
	}
	if st.LastEventAt == lastEventAt {
		t.Fatalf("the write of the suite waiting for approval left the record's last event at %d, want it moved", lastEventAt)
	}
	if older := asTheOlderListenerReads(t, s, h); SettlementReady(older) {
		t.Fatalf("the record as the listener of the release before reads it is ready, want it held: %+v", older.Suites)
	}

	if changed, _, err := s.recordSuite(ctx, waiting, byRead); err != nil || changed {
		t.Fatalf("the same observation again changed the record %t (%v), want no change", changed, err)
	}
	running := suiteObservation(h, suiteID, fixtureActionsAppID, "in_progress", "", waiting.ObservedAt)
	running.SuiteListsNoPullRequest = true
	if changed, _, err := s.recordSuite(ctx, running, byRead); err != nil || changed {
		t.Fatalf("GitHub's report of the suite in progress at the same updated_at changed the record %t (%v), want no change", changed, err)
	}

	approved := suiteObservation(h, suiteID, fixtureActionsAppID, "completed", "failure", "2026-11-30T06:10:00Z")
	approved.SuiteListsNoPullRequest = true
	if changed, _, err := s.recordSuite(ctx, approved, byRead); err != nil || !changed {
		t.Fatalf("GitHub's approved suite changed the record %t (%v), want a change", changed, err)
	}
	if suite := getState(t, s, h.owner, h.repo, h.number, h.sha).Suites[suiteID]; suite.Status != "completed" || suite.Conclusion != "failure" {
		t.Fatalf("the approved suite is written %+v, want status completed, conclusion failure", suite)
	}
}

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

// If this test fails because it is brittle, delete it.
func TestAnActionRequiredSuiteThatListsItsPullRequestOrIsAnotherAppsHoldsNothing(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	own := head{"example-org", "example-repo", "4209", "7f035bfa41000000000000000000000000000000"}
	r.record(own.check("lint", 9581, "completed", "success", "2026-11-30T05:32:00Z"))
	r.record(suiteObservation(own, "125398687400", fixtureActionsAppID, "completed", "action_required", "2026-11-30T05:32:05Z"))
	if st := cachedAsStored(t, r.store, own); !SettlementReady(st) {
		t.Fatal("GitHub Actions' action_required suite that lists its pull request held the head: a bot's review wait nobody approves would hold it for good")
	}

	other := head{"example-org", "example-repo", "57", "5e1d000000000000000000000000000000000057"}
	r.record(other.check("scan", 9571, "completed", "action_required", "2026-11-30T05:32:00Z"))
	theirs := suiteObservation(other, "125398687300", "777", "completed", "action_required", "2026-11-30T05:32:05Z")
	theirs.SuiteListsNoPullRequest = true
	r.record(theirs)
	if st := cachedAsStored(t, r.store, other); !SettlementReady(st) {
		t.Fatal("another App's action_required suite held its head: its run concluding so already counts as failing")
	}
}

func TestASuiteWrittenAgainWithOnlyItsPullRequestListingChangedSettlesNothingAgain(t *testing.T) {
	t.Parallel()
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

// If this test fails because it is brittle, delete it.
func TestAHeldHeadThatWaitsOnNoEndAsksNoRead(t *testing.T) {
	t.Parallel()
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

// If this test fails because it is brittle, delete it.
func TestAReadRequestIsListedByDispatchAloneAndIsNoRecord(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "54", "5e1d000000000000000000000000000000000054"}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	ctx := context.Background()
	if written, _, err := s.requestRead(ctx, ciHead, 0, 0); err != nil || !written {
		t.Fatalf("write the read request: %t, %v", written, err)
	}
	if written, _, err := s.requestRead(ctx, ciHead, 0, 0); err != nil || written {
		t.Fatalf("a second request while the first is pending wrote %t (%v), want nothing written", written, err)
	}
	writer := &Writer{store: s, requests: newVerifyWatch(t)}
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
	if _, keep, err := DecodeState(kvwatch.Entry{Key: entry.Key(), Value: entry.Value(), Revision: entry.Revision()}); keep || err != nil {
		t.Fatalf("an earlier listener's decode keeps the read request (%t, %v), want nothing kept", keep, err)
	}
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

	wrong := reads[0]
	wrong.Revision++
	if err := writer.DoneReading(ctx, wrong); err != nil {
		t.Fatalf("a delete at another revision: %v", err)
	}
	if _, held := readRequestOf(t, s, h); !held {
		t.Fatal("a delete at another revision took the request away")
	}
	if err := writer.DoneReading(ctx, reads[0]); err != nil {
		t.Fatalf("the delete at the listed revision: %v", err)
	}
	if _, held := readRequestOf(t, s, h); held {
		t.Fatal("the delete at the listed revision left the request")
	}
	if reads, err := writer.ReadRequests(ctx); err != nil || len(reads) != 0 {
		t.Fatalf("the read listing after the delete answered %+v (%v), want none", reads, err)
	}
}

func TestAnAnsweredReadRequestIsDeletedThoughItsAskCarriesTheTimeItWasAskedAt(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	h := head{"example-org", "example-repo", "56", "5e1d000000000000000000000000000000000056"}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	ctx := context.Background()
	askedAt := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC).UnixMilli()
	if written, at, err := s.requestRead(ctx, ciHead, 0, askedAt); err != nil || !written || at != askedAt {
		t.Fatalf("write the read request asked at %d: %t, %d, %v", askedAt, written, at, err)
	}
	entry, held := readRequestOf(t, s, h)
	if !held {
		t.Fatal("the bucket holds no read request after the ask")
	}
	var asked readRequest
	if err := json.Unmarshal(entry.Value(), &asked); err != nil || asked.AskedAt != askedAt {
		t.Fatalf("the stored request is %+v (%v), want asked_at %d: this test is about a value that carries it", asked, err, askedAt)
	}
	writer := &Writer{store: s, requests: newVerifyWatch(t)}
	reads, err := writer.ReadRequests(ctx)
	if err != nil || len(reads) != 1 {
		t.Fatalf("the read listing answered %+v (%v), want the one request of %s", reads, err, h.key())
	}
	if err := writer.DoneReading(ctx, reads[0]); err != nil {
		t.Fatalf("answer the read request: %v", err)
	}
	if _, held := readRequestOf(t, s, h); held {
		t.Fatalf("the answered request of %s is still in the bucket; a reader that answers it again reads the head for ever", h.key())
	}
}
