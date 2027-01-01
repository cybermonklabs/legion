package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

const readLine = "checks asked Dispatch to read a held head from GitHub"

func readSuite(ctx context.Context, s *Store, suite contracts.CIObservation) (bool, error) {
	head := contracts.CIHead{Owner: suite.Owner, Repo: suite.Repo, Number: suite.Number, SHA: suite.SHA}
	return (&Writer{store: s}).RecordHeadRuns(ctx, head, HeadListing{Suites: []contracts.CIObservation{suite}})
}

func askedRead(head contracts.CIHead, entry jetstream.KeyValueEntry) contracts.CIReadRequest {
	return contracts.CIReadRequest{Head: head, Revision: entry.Revision(), Created: entry.Created()}
}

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
	answer("at the bound")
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
	if again, held := readRequestOf(t, r.store, h); !held || again.Revision() <= pending.Revision() {
		t.Fatalf("a request still pending at the fourth ask is at revision %v, want it written again after %d", again, pending.Revision())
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

func TestATerminalIncompleteRunCensusAsksDispatchOnTheHeldReadBackoff(t *testing.T) {
	t.Parallel()
	for _, emitted := range []bool{false, true} {
		t.Run("emitted="+strconv.FormatBool(emitted), func(t *testing.T) {
			r, fake := newHeldRigOnFake(t)
			h := head{"example-org", "example-repo", "62", "5e1d000000000000000000000000000000000062"}
			run := h.check("test", 101, "completed", "success", "2026-11-19T15:59:00Z")
			r.record(run)
			awaitRowAtStored(t, r.store, h)
			complete := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			r.pass(complete.LastEventAt)
			incomplete := complete
			incomplete.Runs, incomplete.RunsWhole, incomplete.SuiteFacts = nil, false, nil
			incomplete.SettledEmitted = emitted
			raw, err := json.Marshal(incomplete)
			if err != nil {
				t.Fatalf("encode the incomplete terminal record: %v", err)
			}
			if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
				t.Fatalf("rewrite the terminal record without its census: %v", err)
			}
			awaitRowAtStored(t, r.store, h)
			if incomplete.Hash() != complete.Hash() || !SettlementReady(incomplete) || waitsOnAnEnd(incomplete) {
				t.Fatalf("census loss changed canonical evidence or legacy terminal/waiting decisions: complete %+v, incomplete %+v", complete, incomplete)
			}
			writer := &Writer{store: r.store}
			head := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
			none := func(why string) {
				t.Helper()
				if entry, held := readRequestOf(t, r.store, h); held {
					t.Fatalf("%s: an unexpected read request remains at revision %d", why, entry.Revision())
				}
			}
			answer := func(why string) {
				t.Helper()
				entry, held := readRequestOf(t, r.store, h)
				if !held {
					t.Fatalf("%s: terminal incomplete census generated no read request; emitted=%t", why, emitted)
				}
				var request readRequest
				if err := json.Unmarshal(entry.Value(), &request); err != nil ||
					request != (readRequest{Kind: "read", Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}) {
					t.Fatalf("%s: unexpected read request %s (%v)", why, entry.Value(), err)
				}
				if err := writer.DoneReading(t.Context(), askedRead(head, entry)); err != nil {
					t.Fatalf("%s: answer the read request: %v", why, err)
				}
			}
			bound := incomplete.LastEventAt + heldBound.Milliseconds()
			r.pass(bound - 1)
			none("before the existing ten-minute hold")
			r.pass(bound)
			answer("at the existing ten-minute hold")
			r.pass(bound + (20 * time.Minute).Milliseconds() - 1)
			none("before the existing twenty-minute read backoff")
			r.pass(bound + (20 * time.Minute).Milliseconds())
			answer("at the existing twenty-minute read backoff")
			r.pass(bound + (60 * time.Minute).Milliseconds())
			pending, held := readRequestOf(t, r.store, h)
			if !held {
				t.Fatal("the next incomplete-census read was not requested after forty more minutes")
			}
			r.pass(bound + (140 * time.Minute).Milliseconds())
			if again, held := readRequestOf(t, r.store, h); !held || again.Revision() <= pending.Revision() {
				t.Fatalf("a pending incomplete-census read was not written again: got %v, want a revision after %d", again, pending.Revision())
			}
			answer("the still-pending read")
			published := 1
			if emitted {
				published = 0
			}
			if got := r.pub.count(); got != published {
				t.Fatalf("the incomplete census published %d settlements, want %d: %+v", got, published, r.pub.all())
			}
			if _, err := writer.RecordHeadRuns(t.Context(), head, HeadListing{Runs: []contracts.CIObservation{run}}); err != nil {
				t.Fatalf("restore the complete run census: %v", err)
			}
			awaitRowAtStored(t, r.store, h)
			recovered := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if !recovered.RunsWhole || recovered.Generation <= incomplete.Generation ||
				recovered.SettledEmitted || recovered.LastEventAt != fake.Now().UnixMilli() {
				t.Fatalf("full-head recovery did not rearm the census: before %+v, after %+v", incomplete, recovered)
			}
			r.pass(bound + (300 * time.Minute).Milliseconds())
			none("after full-head recovery")
			if got := r.pub.count(); got != published+1 {
				t.Fatalf("full-head recovery left %d settlements, want one more than %d", got, published)
			}
		})
	}
}

func TestIncompleteRunCensusReadsPreserveWebhookOverflowAndStopGuards(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		webhook   bool
		overflow  bool
		stopped   bool
		retryable bool
	}{
		{name: "standalone_unmarked"},
		{name: "overflowed", webhook: true, overflow: true},
		{name: "permanently_stopped", webhook: true, stopped: true},
		{name: "retry_deadline", webhook: true, stopped: true, retryable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := newHeldRigOnFake(t)
			h := head{"example-org", "example-repo", "63", "5e1d000000000000000000000000000000000063"}
			r.record(h.check("test", 102, "completed", "success", "2026-11-19T15:59:00Z"))
			awaitRowAtStored(t, r.store, h)
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			st.RunsWhole, st.SettledEmitted, st.Webhook, st.Overflowed = false, true, row.webhook, row.overflow
			bound := st.LastEventAt + heldBound.Milliseconds()
			if row.stopped {
				st.VerifyStopped, st.VerifyStops = st.Hash(), 1
			}
			if row.retryable {
				st.VerifyRetryAt = bound + time.Minute.Milliseconds()
			}
			raw, err := json.Marshal(st)
			if err != nil {
				t.Fatalf("encode the guarded incomplete record: %v", err)
			}
			if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
				t.Fatalf("store the guarded incomplete record: %v", err)
			}
			awaitRowAtStored(t, r.store, h)
			at := bound + time.Hour.Milliseconds()
			if row.retryable {
				at = st.VerifyRetryAt - 1
			}
			r.pass(at)
			if entry, held := readRequestOf(t, r.store, h); held {
				t.Fatalf("the %s guard allowed an incomplete-census read at revision %d", row.name, entry.Revision())
			}
			if row.retryable {
				r.pass(st.VerifyRetryAt)
				if _, held := readRequestOf(t, r.store, h); !held {
					t.Fatal("the incomplete census asked no read when its existing retry deadline expired")
				}
			}
			if r.pub.count() != 0 {
				t.Fatalf("a guarded incomplete census published settlements: %+v", r.pub.all())
			}
		})
	}
}

func TestAReadRequestThatWasNotWrittenIsAskedForAgainAfterAMinute(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
		quiet time.Duration
	}{
		{"a commit that waits on an end", false, heldAfter},
		{"a re-run that ended short", true, heldDebounce},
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
			r.record(actionsRun(h, "deploy", 9611, "701", "2026-11-30T01:01:00Z", end))
			if row.ended {
				r.record(completedSuite(h, "701", 2, "2026-11-30T01:03:00Z"))
			}
			due := cachedAsStored(t, r.store, h).LastEventAt + row.quiet.Milliseconds()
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
		`"suites":{},"last_event_at":` + strconv.FormatInt(lastEventAt, 10) + `,"generation":1,"emitted_count":0,"settled_emitted":false,"schema":1,"runs_whole":true}`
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
	if st := getState(t, s, h.owner, h.repo, h.number, h.sha); !settlesInTheReleaseBefore(st) {
		t.Fatalf("the record a writer of the release before left is not ready, want it ready as the older rule reads it: %+v", st)
	}

	waiting := forkSuiteWaiting(h, suiteID)
	if changed, err := readSuite(ctx, s, waiting); err != nil || !changed {
		t.Fatalf("Dispatch's read of the suite waiting for approval changed the record %t (%v), want a change", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if suite := st.Suites[suiteID]; suite.Status != approvalWaitStatus || suite.Conclusion != "action_required" || !suite.NoPullRequest {
		t.Fatalf("the suite waiting for approval is written %+v, want status %s, conclusion action_required, no pull request listed", suite, approvalWaitStatus)
	}
	if st.LastEventAt == lastEventAt {
		t.Fatalf("the write of the suite waiting for approval left the record's last event at %d, want it moved", lastEventAt)
	}
	if older := asTheOlderListenerReads(t, s, h); settlesInTheReleaseBefore(older) {
		t.Fatalf("the record as the listener of the release before reads it is ready, want it held: %+v", older.Suites)
	}

	if changed, err := readSuite(ctx, s, waiting); err != nil || changed {
		t.Fatalf("the same observation again changed the record %t (%v), want no change", changed, err)
	}
	running := suiteObservation(h, suiteID, fixtureActionsAppID, "in_progress", "", waiting.ObservedAt)
	running.SuiteListsNoPullRequest = true
	if changed, err := readSuite(ctx, s, running); err != nil || changed {
		t.Fatalf("GitHub's report of the suite in progress at the same updated_at changed the record %t (%v), want no change", changed, err)
	}

	approved := suiteObservation(h, suiteID, fixtureActionsAppID, "completed", "failure", "2026-11-30T06:10:00Z")
	approved.SuiteListsNoPullRequest = true
	if changed, err := readSuite(ctx, s, approved); err != nil || !changed {
		t.Fatalf("GitHub's approved suite changed the record %t (%v), want a change", changed, err)
	}
	if suite := getState(t, s, h.owner, h.repo, h.number, h.sha).Suites[suiteID]; suite.Status != "completed" || suite.Conclusion != "failure" {
		t.Fatalf("the approved suite is written %+v, want status completed, conclusion failure", suite)
	}
}

func suiteGaps(st State) []suiteGap {
	return gapsOf(st, suiteRuns(st, ""))
}

func settlesInTheReleaseBefore(st State) bool {
	runs := make([]projectedRun, 0, len(st.Checks))
	for _, check := range st.Checks {
		runs = append(runs, projectedRun{Check: &check})
	}
	return readyWithRuns(st, runs) && len(suiteGaps(st)) == 0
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
		if err := r.store.markOverflowed(h.key(), nil); err != nil {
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

func TestACommitThatLacksASuitesFactIsMendedByOneRead(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	first := actionsRun(h, "test", 100, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
	passed, failed := actionsRun(h, "test", 200, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), actionsRun(h, "lint", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:06:00Z")
	failed.Conclusion = "failure"
	ended := completedSuite(h, "501", 2, "2026-11-19T16:07:00Z")
	rerun := func(r *missedRig) {
		r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
		r.record(first, completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
		r.attempt(h, "501", 2, "2026-11-19T16:00:00Z")
		r.job(h, 200, 2)
		r.job(h, 201, 2)
	}
	for _, tc := range []struct {
		name    string
		deliver func(r *missedRig)
		early   bool
	}{
		{"a run whose suite's end is lost", func(r *missedRig) { r.record(passed, failed) }, false},
		{"a rerun whose suite's end is lost", func(r *missedRig) {
			rerun(r)
			r.record(passed, failed)
		}, false},
		{"a finished rerun whose own end is not on record", func(r *missedRig) {
			rerun(r)
			r.record(passed, failed, ended)
		}, false},
		{"a finished rerun that only its jobs name", func(r *missedRig) {
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(first, completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
			r.job(h, 200, 2)
			r.job(h, 201, 2)
			r.record(passed, failed, ended)
		}, false},
		{"a rerun short of a lost run", func(r *missedRig) {
			rerun(r)
			r.record(passed, ended)
		}, true},
		{"a suite's end without a count, no attempt known", func(r *missedRig) {
			r.record(passed, failed, completedSuite(h, "501", 0, ended.ObservedAt))
		}, false},
		{"a suite's end that counts none of its runs", func(r *missedRig) {
			r.record(passed, failed, suiteObservation(h, "501", contracts.GithubActionsAppID, "completed", "failure", ended.ObservedAt))
		}, false},
		{"a workflow known by its start alone", func(r *missedRig) {
			r.attempt(h, "501", 1, "2026-11-19T16:00:00Z")
			r.record(actionsRun(h, "docs", 300, "502", "2026-11-19T16:01:00Z", "2026-11-19T16:02:00Z"), completedSuite(h, "502", 1, "2026-11-19T16:03:00Z"))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			tc.deliver(r)
			held := r.settle(h)
			ask := func(after time.Duration) bool {
				r.fake.Advance(after)
				runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
				_, asked := readRequestOf(t, r.store, h)
				return asked
			}
			if early, asked := ask(0), ask(heldBound); held != 0 || early != tc.early || !asked {
				t.Fatalf("the head published %d settlements, and asked for a read at once: %t, and at the held-head bound: %t; want none, %t and true", held, early, asked, tc.early)
			}
			listed, writer := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, &Writer{store: r.store}
			r.readAttemptEnd(h, "501", ended.ObservedAt)
			if _, err := writer.RecordHeadRuns(t.Context(), listed, HeadListing{Runs: []contracts.CIObservation{passed, failed}, Suites: []contracts.CIObservation{ended}}); err != nil {
				t.Fatal(err)
			}
			request, _ := readRequestOf(t, r.store, h)
			if err := writer.DoneReading(t.Context(), askedRead(listed, request)); err != nil {
				t.Fatal(err)
			}
			if got := r.settle(h); got != 1 || listedRuns(r.settled())[201].Conclusion != "failure" {
				t.Fatalf("after the read the head published %d settlements, the last with runs %+v; want one that lists failed run 201", got, r.settled().CheckRunDetails)
			}
			if ask(readAskMax) {
				t.Fatal("the settled head asked for another read")
			}
		})
	}
}

// A webhook and GitHub's REST answer write one instant in more than one form. A listing that names
// the completion the record holds, in any form, never replaces its count, a count of zero included;
// a delivery of the suite itself and a later completion do.
func TestAListingKeepsTheCountOfTheCompletionItRepeats(t *testing.T) {
	t.Parallel()
	const plain, millis, offset = "2026-11-19T15:36:00Z", "2026-11-19T15:36:00.000Z", "2026-11-19T17:36:00+02:00"
	for i, tc := range []struct {
		name, held, listed string
		count, want        int
	}{
		{"the same form", plain, plain, 2, 2},
		{"a webhook's milliseconds", millis, plain, 2, 2},
		{"another offset", plain, offset, 2, 2},
		{"a count of zero", millis, plain, countedNoRuns, countedNoRuns},
		{"a later completion", plain, "2026-11-19T15:36:00.001Z", 2, 1},
		{"two forms that name no instant", "15:36", "15:36:00", 2, 1},
	} {
		for route, list := range map[string]func(*missedRig, contracts.CIHead, HeadListing) error{
			"a head's listing": func(r *missedRig, at contracts.CIHead, listing HeadListing) error {
				_, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), at, listing)
				return err
			},
			"a head's suites alone": func(r *missedRig, at contracts.CIHead, listing HeadListing) error {
				_, err := (&Writer{store: r.store}).RecordHeadEvidence(t.Context(), at, listing.Suites, nil)
				return err
			},
			"a commit's listing": func(r *missedRig, _ contracts.CIHead, listing HeadListing) error {
				_, err := r.store.RecordListedSuiteHeld(t.Context(), listing.Suites[0])
				return err
			},
		} {
			t.Run(route+", "+tc.name, func(t *testing.T) {
				r, h := newMissedRig(t), missedHead(650+i)
				run := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
				held := completedSuite(h, "501", tc.count, tc.held)
				if tc.count == countedNoRuns {
					held.SuiteLatestRuns, held.SuiteNoRuns = 0, true
				}
				r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
				r.record(run, held)
				suite := func() Suite { return getState(t, r.store, h.owner, h.repo, h.number, h.sha).Suites["501"] }
				awaitRowAtStored(t, r.store, h)
				if err := list(r, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
					HeadListing{Runs: []contracts.CIObservation{run}, Suites: []contracts.CIObservation{completedSuite(h, "501", 1, tc.listed)}}); err != nil {
					t.Fatal(err)
				}
				at := tc.held
				if tc.want == 1 {
					at = tc.listed
				}
				if got := suite(); got.LatestRuns != tc.want || got.ObservedAt != at {
					t.Fatalf("after a listing that counts 1 run at %s, the suite of %s counts %d at %s, want %d at %s", tc.listed, tc.held, got.LatestRuns, got.ObservedAt, tc.want, at)
				}
				r.record(completedSuite(h, "501", 3, tc.listed))
				if got := suite(); got.LatestRuns != 3 {
					t.Fatalf("after a delivery of the suite that counts 3 runs it counts %d", got.LatestRuns)
				}
			})
		}
	}
}

func TestASuitesEndWithoutACountMakesItsRunCountUnknown(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	runs := []contracts.CIObservation{actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), actionsRun(h, "lint", 102, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")}
	ended, uncounted := completedSuite(h, "501", 2, "2026-11-19T15:36:00Z"), completedSuite(h, "501", 0, "2026-11-19T15:36:01Z")
	reruns := []contracts.CIObservation{actionsRun(h, "test", 201, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), actionsRun(h, "lint", 202, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")}
	third := actionsRun(h, "deploy", 203, "501", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
	third.Conclusion = "failure"
	rerunEnd := completedSuite(h, "501", 0, "2026-11-19T16:06:00Z")
	start := func(r *missedRig) {
		r.attempt(h, "501", 2, "2026-11-19T16:00:00Z")
		for id := uint64(201); id <= 203; id++ {
			r.job(h, id, 2)
		}
	}
	for _, tc := range []struct {
		name    string
		deliver func(r *missedRig) (settled int)
		answer  HeadListing
		want    RunCounts
	}{
		{"its attempt recorded", func(r *missedRig) int {
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(append(runs, ended, uncounted)...)
			return 0
		}, HeadListing{Runs: runs, Suites: []contracts.CIObservation{completedSuite(h, "501", 2, uncounted.ObservedAt)}}, RunCounts{Passed: 2}},
		{"no attempt recorded", func(r *missedRig) int {
			r.record(append(runs, ended, uncounted)...)
			return 0
		}, HeadListing{Runs: runs, Suites: []contracts.CIObservation{completedSuite(h, "501", 2, uncounted.ObservedAt)}}, RunCounts{Passed: 2}},
		{"a rerun's end, before its start", func(r *missedRig) int {
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(append(runs, ended)...)
			first := r.settle(h)
			r.record(rerunEnd)
			start(r)
			r.record(reruns...)
			return first
		}, HeadListing{Runs: append(reruns, third), Suites: []contracts.CIObservation{completedSuite(h, "501", 3, rerunEnd.ObservedAt)}}, RunCounts{Passed: 2, Failed: 1}},
		{"a rerun's end, after its start", func(r *missedRig) int {
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(append(runs, ended)...)
			first := r.settle(h)
			start(r)
			r.record(append(reruns, rerunEnd)...)
			return first
		}, HeadListing{Runs: append(reruns, third), Suites: []contracts.CIObservation{completedSuite(h, "501", 3, rerunEnd.ObservedAt)}}, RunCounts{Passed: 2, Failed: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			settled := tc.deliver(r)
			got := r.settle(h)
			r.fake.Advance(heldBound)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			request, asked := readRequestOf(t, r.store, h)
			if got != settled || !asked {
				t.Fatalf("with its run count unknown the head went from %d to %d settlements, and asked for a read: %t; want no more and a read", settled, got, asked)
			}
			listed, writer := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, &Writer{store: r.store}
			r.readAttemptEnd(h, "501", tc.answer.Suites[0].ObservedAt)
			if _, err := writer.RecordHeadRuns(t.Context(), listed, tc.answer); err != nil {
				t.Fatal(err)
			}
			if err := writer.DoneReading(t.Context(), askedRead(listed, request)); err != nil {
				t.Fatal(err)
			}
			if got := r.settle(h); got != settled+1 || *r.settled().RunCounts != tc.want {
				t.Fatalf("after the read the head went from %d to %d settlements, the last counting %+v; want one more counting %+v", settled, got, r.settled().RunCounts, tc.want)
			}
		})
	}
}

func TestAWorkflowWithNoJobYetHoldsTheCommitUntilItEnds(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	failed := actionsRun(h, "lint", 201, "502", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z")
	failed.Conclusion = "failure"
	none := func(conclusion string) contracts.CIObservation {
		return suiteObservation(h, "502", contracts.GithubActionsAppID, "completed", conclusion, "2026-11-19T15:46:00Z")
	}
	first := []contracts.CIObservation{actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:36:00Z")}
	for _, tc := range []struct {
		name  string
		ended string
		end   []contracts.CIObservation
		want  RunCounts
	}{
		{"its job fails", "", []contracts.CIObservation{failed, completedSuite(h, "502", 1, "2026-11-19T15:46:00Z")}, RunCounts{Passed: 1, Failed: 1}},
		{"it is cancelled before its first job", "", []contracts.CIObservation{none("cancelled")}, RunCounts{Passed: 1}},
		{"it fails at its start", "", []contracts.CIObservation{none("startup_failure")}, RunCounts{Passed: 1}},
		{"it is cancelled before its first job, and its suite's completion is lost", "2026-11-19T15:46:00Z", nil, RunCounts{Passed: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
			r.record(first...)
			if got := r.settle(h); got != 0 {
				t.Fatalf("beside a workflow with no job the head published %d settlements, want none", got)
			}
			r.record(tc.end...)
			if tc.ended != "" {
				r.attemptEnds(h, "502", 1, tc.ended)
			}
			r.wantSettled(h, 1, tc.want, "once the workflow ended")
			r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
			if got := r.settle(h); got != 1 {
				t.Fatalf("the ended workflow's start came late and the head published %d settlements, want no more", got)
			}
		})
	}
	t.Run("a rerun of it has no end", func(t *testing.T) {
		r := newMissedRig(t)
		r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
		r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
		r.attemptEnds(h, "502", 1, "2026-11-19T15:30:00Z")
		r.attempt(h, "502", 2, "2026-11-19T15:31:00Z")
		r.record(first...)
		if got := r.settle(h); got != 0 {
			t.Fatalf("beside a rerun with no job and no end the head published %d settlements, want none", got)
		}
		r.attemptEnds(h, "502", 2, "2026-11-19T15:46:00Z")
		r.wantSettled(h, 1, RunCounts{Passed: 1}, "once the rerun ended")
	})
	t.Run("its event names no attempt", func(t *testing.T) {
		r := newMissedRig(t)
		r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
		r.attempt(h, "502", 0, "")
		r.record(first...)
		if got := r.settle(h); got != 1 {
			t.Fatalf("beside a workflow event that names no attempt the head published %d settlements, want 1", got)
		}
	})
	t.Run("it starts once the commit settled", func(t *testing.T) {
		r := newMissedRig(t)
		r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
		r.record(first...)
		settled := r.settle(h)
		r.attempt(h, "502", 1, "2026-11-19T15:39:00Z")
		started := r.settle(h)
		r.record(failed, completedSuite(h, "502", 1, "2026-11-19T15:46:00Z"))
		if ended := r.settle(h); settled != 1 || started != 1 || ended != 2 || r.settled().RunCounts.Failed != 1 {
			t.Fatalf("the settlements went from %d to %d at its start and %d at its end, the last counting %+v; want 1, 1 and 2 with its failure", settled, started, ended, r.settled().RunCounts)
		}
	})
	t.Run("it asks for a read at the growing waits alone", func(t *testing.T) {
		r := newMissedRig(t)
		r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
		r.record(first...)
		r.settle(h)
		asks := 0
		for range 12 * 6 {
			r.fake.Advance(10 * time.Minute)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			request, asked := readRequestOf(t, r.store, h)
			if !asked {
				continue
			}
			asks++
			if err := (&Writer{store: r.store}).DoneReading(t.Context(), askedRead(contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, request)); err != nil {
				t.Fatal(err)
			}
		}
		if asks != 6 || r.pub.count() != 0 {
			t.Fatalf("in 12 hours the head asked for %d reads and published %d settlements, want 6 and none", asks, r.pub.count())
		}
	})
}

func TestAJoblessWorkflowTellsAFailureThatOnlyAnAppRowHoldsOnce(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	hidden, passed := actionsRun(h, "test", 101, "", "", "2026-11-19T15:35:00Z"), actionsRun(h, "test", 102, "", "", "2026-11-19T15:36:00Z")
	hidden.AppID, hidden.Conclusion, passed.AppID = "57789", "failure", "271000"
	r.record(hidden, passed)
	rewriteAsEarlierBuild(t, r.store, func(*State) {})
	r.wantSettled(h, 1, RunCounts{Unresolved: 2}, "a failure that only its App's row holds")
	r.attempt(h, "501", 1, "2026-11-19T15:50:00Z")
	if got := r.settle(h); got != 1 {
		t.Fatalf("a workflow that started with no job brought %d settlements, the last under %q; want no repeat of the first", got, r.pub.last().PayloadSummary)
	}
}

func TestAWorkflowWithNoJobYetHoldsBackNoKnownFailure(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	for _, tc := range []struct {
		conclusion string
		want       RunCounts
	}{{"failure", RunCounts{Failed: 1}}, {"cancelled", RunCounts{Cancelled: 1}}} {
		t.Run(tc.conclusion, func(t *testing.T) {
			r := newMissedRig(t)
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
			ended := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z")
			ended.Conclusion = tc.conclusion
			r.record(ended, completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
			r.wantSettled(h, 1, tc.want, "beside a workflow with no job")
			r.attempt(h, "501", 2, "2026-11-19T15:40:00Z")
			r.attemptEnds(h, "501", 2, "2026-11-19T15:46:00Z")
			r.job(h, 102, 2)
			r.record(actionsRun(h, "test", 102, "501", "2026-11-19T15:40:10Z", "2026-11-19T15:45:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:46:00Z"))
			if got := r.settle(h); got != 1 {
				t.Fatalf("the rerun passed while the workflow has no job, and the head published %d settlements, the last counting %+v; want no pass before that workflow ends", got, r.settled().RunCounts)
			}
			r.record(actionsRun(h, "lint", 201, "502", "2026-11-19T15:50:00Z", "2026-11-19T15:55:00Z"), completedSuite(h, "502", 1, "2026-11-19T15:56:00Z"))
			r.wantSettled(h, 2, RunCounts{Passed: 2}, "once the workflow ended")
		})
	}
	t.Run("a failed commit status", func(t *testing.T) {
		r := newMissedRig(t)
		r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
		r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
		r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("while nothing failed the head published %d settlements beside a workflow with no job, want none", got)
		}
		if _, err := (&Writer{store: r.store}).RecordHeadEvidence(t.Context(), evidenceHead(h), nil, []contracts.StatusObservation{h.status("ci/external", "failure", "2026-11-19T15:37:00Z")}); err != nil {
			t.Fatal(err)
		}
		r.wantSettled(h, 1, RunCounts{Passed: 1}, "once a commit status failed")
	})
	t.Run("the merge window's own failure is none", func(t *testing.T) {
		r := newMissedRig(t, WithMergeWindowApp(windowApp))
		r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
		r.attempt(h, "502", 1, "2026-11-19T15:29:00Z")
		r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 1, "2026-11-19T15:36:00Z"),
			windowRun(301, "failure", "2026-11-19T15:37:00Z", windowApp))
		if got := r.settle(h); got != 0 {
			t.Fatalf("every job on record passed, only the merge window failed, and the head published %d settlements beside a workflow with no job, the last counting %+v; want none", got, r.settled().RunCounts)
		}
	})
}

func TestASuitesLateLastRunAsksForNoRead(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
	r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 2, "2026-11-19T15:37:00Z"))
	if got := r.settle(h); got != 0 {
		t.Fatalf("a suite one run short published %d settlements, want none", got)
	}
	r.record(actionsRun(h, "lint", 102, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z"))
	got := r.settle(h)
	r.fake.Advance(readAskMax)
	runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
	if _, asked := readRequestOf(t, r.store, h); got != 1 || asked {
		t.Fatalf("after its last run came late the head published %d settlements and asked for a read: %t; want one and no read", got, asked)
	}
}

func TestAHeldRecordThatNoWebhookMarkedAsksForARead(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	other := head{strings.ToUpper(h.owner), h.repo, h.number, h.sha}
	listed := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	flow := func(suite, number string) contracts.SuiteEventObservation {
		return contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: number, SHA: h.sha, SuiteID: suite, Event: "pull_request",
			Path: ".github/workflows/" + suite + ".yaml", RunID: "9" + suite, Attempt: 1, RunStartedAt: "2026-11-19T15:29:00Z"}
	}
	ended := func(suite string, count int) contracts.CIObservation {
		return completedSuite(h, suite, count, "2026-11-19T15:46:00Z")
	}
	lost := func(suite string) contracts.CIObservation {
		run := actionsRun(h, "lint", 201, suite, "2026-11-19T15:30:00Z", "2026-11-19T15:37:00Z")
		run.Conclusion = "failure"
		return run
	}
	jobless := suiteObservation(h, "502", contracts.GithubActionsAppID, "completed", "cancelled", "2026-11-19T15:46:00Z")
	passed, scan := actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), appRun(h, "scan", 301, "failure")
	list := func(suites []contracts.CIObservation, runs ...contracts.CIObservation) HeadListing {
		return HeadListing{Runs: runs, Suites: suites}
	}
	one, both := []contracts.SuiteEventObservation{flow("501", h.number)}, []contracts.SuiteEventObservation{flow("501", h.number), flow("502", h.number)}
	whole := []contracts.CIObservation{ended("501", 1)}
	for _, tc := range []struct {
		name    string
		flows   []contracts.SuiteEventObservation
		first   HeadListing
		then    func(t *testing.T, r *missedRig)
		settled int
		answer  *HeadListing
	}{
		{"a complete record", one, list(whole, passed), nil, 1, nil},
		{"a second workflow has started", both, list(whole, passed), nil, 0, new(list([]contracts.CIObservation{ended("501", 1), ended("502", 1)}, passed, lost("502")))},
		{"its suite counts a run that the list lacks", one, list([]contracts.CIObservation{ended("501", 2)}, passed), nil, 0, new(list([]contracts.CIObservation{ended("501", 2)}, passed, lost("501")))},
		{"a finished run whose suite has no end", one, list(nil, passed), nil, 0, new(list([]contracts.CIObservation{ended("501", 2)}, passed, lost("501")))},
		{"a workflow starts once it settled", one, list(whole, passed), func(t *testing.T, r *missedRig) {
			if got := r.settle(h); got != 1 {
				t.Fatalf("the whole record published %d settlements, want one", got)
			}
			if _, err := r.store.RecordSuiteEventHeld(t.Context(), flow("502", "")); err != nil {
				t.Fatal(err)
			}
			unnamed := appRun(h, "docs", 302, "success")
			unnamed.Number = ""
			if _, err := r.store.RecordHeld(t.Context(), unnamed); err != nil {
				t.Fatal(err)
			}
		}, 1, new(list([]contracts.CIObservation{ended("501", 1), jobless}, passed, scan))},
		{"a record under another spelling settles", both, list(whole, passed), func(t *testing.T, r *missedRig) {
			r.record(actionsRun(other, "docs", 401, "503", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(other, "503", 1, "2026-11-19T15:36:00Z"))
			awaitRowAtStored(t, r.store, other)
		}, 1, new(list([]contracts.CIObservation{ended("501", 1), ended("502", 1)}, passed, lost("502")))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			writer := &Writer{store: r.store}
			if _, err := writer.RecordWorkflowRuns(t.Context(), listed, tc.flows, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.RecordHeadRuns(t.Context(), listed, tc.first); err != nil {
				t.Fatal(err)
			}
			if tc.then != nil {
				tc.then(t, r)
			}
			held := r.settle(h)
			r.fake.Advance(heldBound)
			runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			request, asked := readRequestOf(t, r.store, h)
			if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); held != tc.settled || asked != (tc.answer != nil) || st.Webhook {
				t.Fatalf("the head published %d settlements, asked for a read: %t, webhook mark %t; want %d, %t and no mark", held, asked, st.Webhook, tc.settled, tc.answer != nil)
			}
			if held > 0 && r.settled().RunCounts.Failed != 0 {
				t.Fatalf("before the read a settlement counts %+v, want no failure: the row tests one that is still to come", r.settled().RunCounts)
			}
			if tc.answer == nil {
				return
			}
			if _, err := writer.RecordHeadRuns(t.Context(), listed, *tc.answer); err != nil {
				t.Fatal(err)
			}
			if err := writer.DoneReading(t.Context(), askedRead(listed, request)); err != nil {
				t.Fatal(err)
			}
			r.settle(h)
			if !slices.ContainsFunc(r.pub.items[held:], func(item contracts.Envelope) bool {
				var sum Summary
				return json.Unmarshal([]byte(item.Payload), &sum) == nil && sum.Repo == h.owner+"/"+h.repo && sum.RunCounts != nil && sum.RunCounts.Failed == 1
			}) {
				t.Fatalf("after the read no settlement of %s/%s counts the failure: %+v", h.owner, h.repo, r.pub.items[held:])
			}
		})
	}
}

func TestAHeadHeldForASuitesMembershipAsksForItOnTheHeldReadBackoff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*State)
		asks bool
	}{
		{"a suite with a recorded attempt and no count", nil, true},
		{"a count past its runs", func(st *State) {
			suite := st.Suites["501"]
			suite.LatestRuns = 2
			st.Suites["501"] = suite
		}, true},
		{"no recorded attempt", func(st *State) { st.SuiteFacts = nil }, true},
		{"a count of zero beside its run", func(st *State) {
			suite := st.Suites["501"]
			suite.LatestRuns = countedNoRuns
			st.Suites["501"] = suite
		}, true},
		{"a count", func(st *State) {
			suite := st.Suites["501"]
			suite.LatestRuns = 1
			st.Suites["501"] = suite
			facts := st.SuiteFacts["501"]
			facts.Path, facts.Event = "", ""
			st.SuiteFacts["501"] = facts
		}, false},
		{"a head already settled", func(st *State) { st.SettledEmitted = true }, false},
		{"a head no webhook wrote", func(st *State) { st.Webhook, st.WebhookAt = false, 0 }, true},
		{"an overflowed record", func(st *State) { st.Overflowed = true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMissedRig(t)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", 0, "2026-11-19T15:37:00Z"))
			if tc.edit != nil {
				st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
				tc.edit(&st)
				raw, err := json.Marshal(st)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.store.watcher.KV().WatchHandle().Put(testnats.Context(t), h.key(), raw); err != nil {
					t.Fatal(err)
				}
			}
			awaitRowAtStored(t, r.store, h)
			tick := func() bool {
				runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
				_, asked := readRequestOf(t, r.store, h)
				return asked
			}
			if tick() {
				t.Fatal("the head asked for a read before the held-head bound")
			}
			r.fake.Advance(heldBound)
			if asked := tick(); asked != tc.asks {
				t.Fatalf("at the held-head bound the head asked for a read: %t, want %t", asked, tc.asks)
			}
			if !tc.asks {
				return
			}
			listed, writer := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, &Writer{store: r.store}
			lost := actionsRun(h, "lint", 102, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:36:00Z")
			lost.Conclusion = "failure"
			r.readAttemptEnd(h, "501", "2026-11-19T15:37:00Z")
			if changed, err := writer.RecordHeadRuns(t.Context(), listed, HeadListing{
				Runs:   []contracts.CIObservation{actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), lost},
				Suites: []contracts.CIObservation{completedSuite(h, "501", 2, "2026-11-19T15:37:00Z")},
			}); err != nil || !changed {
				t.Fatalf("the listing that brings the suite's lost run changed the record: %t, %v", changed, err)
			}
			if got := r.settle(h); got != 1 || !reflect.DeepEqual(r.settled().RunCounts, &RunCounts{Passed: 1, Failed: 1}) {
				t.Fatalf("once the suite is whole the head published %d settlements, the last with %+v; want 1 with its lost run failed", got, r.settled().RunCounts)
			}
			cachedAsStored(t, r.store, h)
			if tick() {
				t.Fatal("the read request of a settled head stays")
			}
			r.fake.Advance(readAskMax)
			if tick() || r.pub.count() != 1 {
				t.Fatalf("a settled head asked for another read or published %d settlements, want neither", r.pub.count())
			}
		})
	}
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
	first, pending, err := s.requestRead(ctx, ciHead, 0)
	if err != nil || pending {
		t.Fatalf("write the read request: pending %t, %v", pending, err)
	}
	if second, pending, err := s.requestRead(ctx, ciHead, 0); err != nil || !pending || second <= first {
		t.Fatalf("a second request while the first is pending wrote revision %d, pending %t (%v), want one after %d", second, pending, err, first)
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
