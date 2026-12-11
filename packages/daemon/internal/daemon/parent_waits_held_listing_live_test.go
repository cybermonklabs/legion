//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldListingLine is the line admission logs for a listed summary it holds until the Dispatch
// consumer catches up (admit's reconcile).
const heldListingLine = "admission reconcile: the stream may still hold or redeliver an event for this issue; holding it for the consumer to catch up"

// retryCommittedLine is the line a pass of the retry after the boot logs once its listing has
// committed (retryListedWritesOnce).
const retryCommittedLine = "workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again"

// closeSourceUnreadLine is the Warn line, naming the issue, that the workflow logs where it could
// not read the source of a prospective close before the closing fact (workflow's prepareCloses).
const closeSourceUnreadLine = "workflow: the source of a prospective close could not be read; its newer reading will hold its parent"

// closeSourceHoldLine is the Warn line, naming the issue, that the workflow logs on the commit of
// a member's close whose newer reading has no valid prepared source, so that reading holds the
// member's parent (workflow's unpreparedCloseLine).
const closeSourceHoldLine = "workflow: a closed member's newer reading has no valid prepared source; the reading holds its parent"

// phaseEchoReadingKeptLine is the line the workflow logs where a controller turn's source proves
// a closed member's newer reading the daemon's own phase echo, and the record keeps its close
// (workflow's keepClosedReading).
const phaseEchoReadingKeptLine = "workflow: a controller turn's reading of a closed member is the daemon's own phase echo. The record keeps its close"

// The mirror shows the daemon's own testing at 2, newer than C's record, and the boot's listing of
// it is held behind an unrelated delivery, when the real checks close commits. The close's own
// source read finds that testing in Dispatch's event log as the daemon's phase echo, so C keeps
// its close and R its work, through the held listing's release, the done write and its echo.
func TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark, _ := closeWithVerifyingListingHeld(t, false, false, false)
	r.closedOverTheDaemonsTesting("the checks close under the held boot listing did not keep its close over the daemon's testing")
	r.parentKeeps(before, mark, "the held boot listing interrupted the parent's confirmed work")
	r.releaseClose()
	testwait.Eventually(t, "the child's done write after the held boot listing", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the done echo after the held boot listing", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	r.parentKeeps(before, mark, "the done echo after the held boot listing interrupted the parent")
}

// The same close under a listing the actual retry after the boot prepared, once the boot's first
// read of C's history answered HTTP 503.
func TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark, historyReads := closeWithVerifyingListingHeld(t, true, false, false)
	r.closedOverTheDaemonsTesting("the checks close under the held retry listing did not keep its close over the daemon's testing")
	r.parentKeeps(before, mark, "the held retry listing interrupted the parent's confirmed work")
	if historyReads < 2 {
		t.Fatalf("the held snapshot did not come from the actual retry after HTTP 503: %d history reads", historyReads)
	}
	r.releaseClose()
	testwait.Eventually(t, "the child's done write after the held retry listing", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the done echo after the held retry listing", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	r.parentKeeps(before, mark, "the done echo after the held retry listing interrupted the parent")
}

func TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, _, _, _ := closeWithVerifyingListingHeld(t, false, true, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 || mirror.Status != "testing" || mirror.Seq != 4 {
		t.Fatalf("the held listing hid the person's fresh testing round trip behind the checks close: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's move from the original held listing holds the parent")
}

func TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, _, _ := closeBeforeTheFirstRetry(t, true, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "testing" || child.Generation != 1 || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 {
		t.Fatalf("the retry after the checks close did not apply the person's testing round trip the boot left out: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's move the retry applied after the checks close holds the parent")
}

// The boot left C out on its history read's HTTP 503, and the real checks close commits before the
// first retry pass with the mirror's testing at 2 newer than C's record. The close's own source
// read, from sequence 0, finds that testing the daemon's phase echo, so C keeps its close and R its
// work through the retry, which then owes C no read.
func TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeBeforeTheFirstRetry(t, false, false)
	r.closedOverTheDaemonsTesting("the retry after the checks close did not keep the close over the daemon's testing the boot left out")
	r.parentKeeps(before, mark, "the retry after the checks close interrupted the parent's confirmed work")
}

// The close's own read of C's history from sequence 0 fails, so the real checks close commits with
// no proven source, and the mirror's testing at 2 holds R, with the Warn naming C. The boot's
// listing, held behind the unrelated delivery since before the close, is the only source left:
// its release proves that testing the daemon's own echo, C keeps its close, and admission ends
// R's wait with a new start of its phase.
func TestAHeldBootListingReleasedAfterACloseSourceOutageEndsTheWaitLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, _, _ := closeWithVerifyingListingHeld(t, false, false, true)
	r.closedOverTheDaemonsTesting("the held boot listing's release did not keep the close over the daemon's testing after the close-source outage")
	r.returnsAfterTheHold(before, "the held boot listing's release ends the parent's wait")
}

// The same outage under a listing the actual retry after the boot prepared, once the boot's first
// read of C's history after its record answered HTTP 503.
func TestAHeldRetryListingReleasedAfterACloseSourceOutageEndsTheWaitLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, _, historyReads := closeWithVerifyingListingHeld(t, true, false, true)
	r.closedOverTheDaemonsTesting("the held retry listing's release did not keep the close over the daemon's testing after the close-source outage")
	r.returnsAfterTheHold(before, "the held retry listing's release ends the parent's wait")
	if historyReads < 2 {
		t.Fatalf("the held snapshot did not come from the actual retry after HTTP 503: %d history reads", historyReads)
	}
}

// The boot left C out on its history read's HTTP 503, and the close's own read of that history
// from sequence 0 fails too, so the real checks close commits before the first retry pass with no
// proven source, and the mirror's testing at 2 holds R, with the Warn naming C. The retry's own
// listing, once the read after C's record answers again, proves that testing the daemon's echo:
// C keeps its close, and admission ends R's wait with a new start of its phase.
func TestARetryAfterACloseSourceOutageKeepsTheCloseAndEndsTheWaitLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, _ := closeBeforeTheFirstRetry(t, false, true)
	r.closedOverTheDaemonsTesting("the retry after the close-source outage did not keep the close over the daemon's testing")
	r.returnsAfterTheHold(before, "the retry after the close-source outage ends the parent's wait")
}

// The close's own read of C's history from sequence 0 fails, so the real checks close commits with
// no proven source, and the mirror's testing at 2 holds R, with the Warn naming C: R's work does
// not go on through the outage. No listing, retry or event of C follows. Once the read answers
// again, the next actual controller reading of C proves that testing the daemon's own phase echo,
// C keeps its close, and admission ends R's wait with a new start of its phase.
func TestAFailedCloseSourceReadHoldsUntilTheNextControllerReadingProvesTheEchoLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, _ := verifyingChildWithConfirmedParent(t)
	var refusing atomic.Bool
	refusing.Store(true)
	var fromZero atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if refusing.Load() && historyReadOf(req, r.child, "0") {
			fromZero.Add(1)
			answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the close's history read is unavailable")
			return
		}
		r.board.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	// Only the Dispatch address changes: the board still lists nothing, so the boot applies no
	// listing of C, and the stream holds no event of it.
	r.restart(func() { r.cfg.DispatchURL = server.URL })
	// This cleanup precedes the restarted daemon's stop, even on an assertion failure.
	t.Cleanup(r.releaseClose)
	offset, refusedBefore := len(daemonLogged(t)), fromZero.Load()
	r.checksCloseCommitted(true, "the real checks close under the failed source read")
	r.closeSourceOutageHolds(offset, &fromZero, refusedBefore)
	refusing.Store(false)
	r.board.listing()
	r.readControllerTurn()
	r.closedOverTheDaemonsTesting("the next controller reading after the failed close-source read did not keep the close over the daemon's testing")
	if line := logLineWithFields(daemonLogged(t)[offset:], phaseEchoReadingKeptLine, "issue="+r.child); line == "" {
		t.Fatalf("the controller reading that kept %s's close logged no phase-echo source decision", r.child)
	}
	r.returnsAfterTheHold(before, "the next controller reading ends the parent's wait")
}

// closeWithVerifyingListingHeld shares only the ordering setup. The close is real, and the
// listing is held by admission, not by a replacement handler. retry makes the boot's first
// history read after C's record answer HTTP 503 so the refresher prepares the held snapshot
// instead. The person counterpart retains actual user-authored moves after the daemon's testing,
// at the same endpoint. outage makes every read of C's history from sequence 0, the close's own
// source read, answer HTTP 503, holds the done write unrun rather than at its barrier, and requires
// the close to hold R with the Warn naming C (closeSourceOutageHolds) before the release. The
// helper returns once the release has committed, waiting for no outcome of it, so a mutation of
// what the release does reaches the caller's outcome assertion.
func closeWithVerifyingListingHeld(t *testing.T, retry, personRoundTrip, outage bool) (*parentWaitsCloseLive, parentWaitsWork, int64, int64) {
	t.Helper()
	r, before, mark := verifyingChildWithConfirmedParent(t)
	blocker := r.cfg.Project + "-3"
	deliveryBlocked, deliveryRelease := make(chan struct{}, 1), make(chan struct{})
	releaseDelivery := sync.OnceFunc(func() { close(deliveryRelease) })
	// Defers run before daemon/database cleanups even if restart or an assertion fails.
	defer releaseDelivery()
	var historyReads, fromZero atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+blocker+"/events" && !req.URL.Query().Has("ids") {
			// The unrecorded labelled triage root's label-setter read is in preparation,
			// outside ApplyFact and its advisory lock. It cannot prevent the independent close.
			// The intake's read-back of the event by its id comes before it and passes.
			select {
			case deliveryBlocked <- struct{}{}:
			default:
			}
			select {
			case <-deliveryRelease:
			case <-req.Context().Done():
				return
			}
		}
		if historyReadOf(req, r.child, "1") {
			if historyReads.Add(1) == 1 && retry {
				answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the boot's history read is unavailable")
				return
			}
		}
		if outage && historyReadOf(req, r.child, "0") {
			fromZero.Add(1)
			answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the close's history read is unavailable")
			return
		}
		r.board.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	consumerName := "legion-go-" + r.cfg.Project + "-dispatch"
	var target uint64
	r.restart(func() {
		r.listVerifyingChild(personRoundTrip, server.URL)
		// This is a different root, absent from the project listing. Its real envelope keeps
		// the consumer behind the target without delivering the child's history-only change.
		subject := "notifications.dispatch.issue." + blocker + ".issue.updated"
		r.publishDispatch(subject, map[string]any{
			"issue_key": blocker, "project": r.cfg.Project, "seq": 1, "type": "issue.updated",
			"actor": map[string]string{"kind": "session", "id": "unrelated-session"}, "notify": true,
			"payload": map[string]any{"key": blocker, "status": "triage", "title": blocker, "rank": "Z",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "changed": []string{"labels"}},
		})
		stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatal(err)
		}
		message, err := stream.GetLastMsgForSubject(t.Context(), subject)
		if err != nil {
			t.Fatal(err)
		}
		target = message.Sequence
	})
	// This cleanup precedes the restarted daemon's stop, even on an assertion failure.
	t.Cleanup(r.releaseClose)
	testwait.Receive(t, "the unrelated event's preparation to hold delivery outside the fact transaction", deliveryBlocked)
	held := []string{"issue=" + r.child, "status=testing", fmt.Sprintf("dispatch=%d", r.seq)}
	testwait.Eventually(t, "admission to retain the original prepared listing behind the consumer", func() bool {
		logged := daemonLogged(t)
		// A gate that skips the history read must still reach the outcome assertion. Once the
		// boot really fails that read, the retry's post-commit line proves its hold committed.
		if retry && historyReads.Load() > 0 && matchingLogLine(logged, retryCommittedLine) == "" {
			return false
		}
		return logLineWithFields(logged, heldListingLine, held...) != ""
	})
	offset, refusedBefore := len(daemonLogged(t)), fromZero.Load()
	child := r.checksCloseCommitted(outage, "the real checks close while the original listing remains held")
	if outage {
		r.closeSourceOutageHolds(offset, &fromZero, refusedBefore)
	}
	consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", consumerName)
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumer.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= target || info.NumPending+uint64(info.NumAckPending) == 0 {
		t.Fatalf("delivery ceased to hold the original snapshot before the checks close: target %d, consumer %+v", target, info)
	}
	r.note("original listing testing at %d held across the real checks close: child done, generation %d, Dispatch status %s at %d; consumer ack floor %d below target %d",
		r.seq, child.Generation, child.DispatchStatus, child.LastDispatchSeq, info.AckFloor.Stream, target)
	closings := r.closingPasses()
	releaseDelivery()
	testwait.Eventually(t, "the unrelated delivery to reach the measured target", func() bool {
		info, err := consumer.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream >= target
	})
	// The consumer's progress alone does not show the release committed. Wait for the hold's
	// closing pass, which follows the committed release whatever it did with C, not for C's state.
	testwait.Eventually(t, "the release of the held listing to commit", func() bool { return r.closingPasses() > closings })
	return r, before, mark, historyReads.Load()
}

// verifyingChildWithConfirmedParent is the start every ordering of this file shares: C's real
// merge has taken it to verifying, the daemon's real testing write of C has reached Dispatch at 2,
// which keeps it in C's event log (mergeChildToVerifying), but its event never reaches NATS or the
// record, a controller listing puts it in the mirror, and R works its confirmed returned task. It
// answers R's work then and the mark of the durable outbox history the parent checks read after.
func verifyingChildWithConfirmedParent(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergeChildToVerifying()
	// The real testing write reached Dispatch, but its event never reaches NATS or the record.
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "testing", Seq: 2})
	returned := r.imp.takeTask("")
	before := r.parentWork()
	if before.phase != phase.Implementing || before.slot < 0 || before.deliveryID != returned.DeliveryID ||
		before.deliveryEntry != before.entry || before.confirmed == 0 {
		t.Fatalf("the parent has no confirmed returned task to preserve: %+v", before)
	}
	var mark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		t.Fatal(err)
	}
	return r, before, mark
}

// listVerifyingChild sets, while no daemon runs, what the restart of a verifying C boots on: C's
// record still verifying with testing and retro at 1, and the stopped Dispatch consumer caught up
// (dispatchCaughtUp); the daemon's testing at 2 in Dispatch's event log alone, as its write left it
// (mergeChildToVerifying), and after it, where personRoundTrip is set, a person's in_progress at 3
// and testing at 4; the listing of every issue the board holds, C at the last of those sequences;
// and the next daemon's Dispatch at dispatchURL.
func (r *parentWaitsCloseLive) listVerifyingChild(personRoundTrip bool, dispatchURL string) {
	r.t.Helper()
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.Status != "testing" || child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 {
		r.t.Fatalf("the listing must be prepared from verifying/testing with retro at 1: %+v", child)
	}
	r.dispatchCaughtUp()
	r.seq = 2
	if personRoundTrip {
		r.board.retainStatusChange(r.child, 3, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, 4, "testing", r.key, false)
		r.seq = 4
	}
	r.board.listing()
	r.cfg.DispatchURL = dispatchURL
}

// closeBeforeTheFirstRetry restarts on a verifying C whose history read after its record Dispatch
// answers with HTTP 503, so the boot leaves C out of admission and owes it the retry after the
// boot, and commits C's real checks close before that retry's first pass, which runs 30 s after
// the refresher starts (productionRepositoryReads). No unrelated delivery is held and the stopped
// consumer is caught up, so the retry's listing applies rather than waiting for the consumer.
// outage makes every read of C's history from sequence 0, the close's own source read, answer HTTP
// 503 too, holds the done write unrun rather than at its barrier, and requires the close to hold R
// with the Warn naming C (closeSourceOutageHolds) before the retry. Once the close has committed,
// the read after C's record answers again, and the helper returns at the first retry pass's
// post-commit line, waiting for no outcome, so a retry that drops C reaches the caller's outcome
// assertion.
func closeBeforeTheFirstRetry(t *testing.T, personRoundTrip, outage bool) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r, before, mark := verifyingChildWithConfirmedParent(t)
	var refusing atomic.Bool
	refusing.Store(true)
	var fromZero atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if refusing.Load() && historyReadOf(req, r.child, "1") {
			answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the child's history read is unavailable")
			return
		}
		if outage && historyReadOf(req, r.child, "0") {
			fromZero.Add(1)
			answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the close's history read is unavailable")
			return
		}
		r.board.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	r.restart(func() { r.listVerifyingChild(personRoundTrip, server.URL) })
	// This cleanup precedes the restarted daemon's stop, even on an assertion failure.
	t.Cleanup(r.releaseClose)
	testwait.Eventually(t, "the boot to leave the child out of admission on its history read's HTTP 503", func() bool {
		return logLineWithFields(daemonLogged(t), serverErrorLine, "issue="+r.child) != ""
	})
	offset, refusedBefore := len(daemonLogged(t)), fromZero.Load()
	child := r.checksCloseCommitted(outage, "the real checks close before the first retry pass")
	if line := matchingLogLine(daemonLogged(t), retryCommittedLine); line != "" {
		t.Fatalf("the first retry pass committed before the real checks close: %s", line)
	}
	r.note("the boot left %s out on HTTP 503, and its real checks close committed before the first retry pass: done, generation %d, Dispatch status %s at %d",
		r.child, child.Generation, child.DispatchStatus, child.LastDispatchSeq)
	if outage {
		r.closeSourceOutageHolds(offset, &fromZero, refusedBefore)
		if line := matchingLogLine(daemonLogged(t), retryCommittedLine); line != "" {
			t.Fatalf("the first retry pass committed before the close-source outage's hold was observed: %s", line)
		}
	}
	refusing.Store(false)
	// The done write stays held until cleanup: landed before the retry's read, it would list the child done at r.seq.
	testwait.Eventually(t, "the first retry pass after the checks close to commit", func() bool {
		return matchingLogLine(daemonLogged(t), retryCommittedLine) != ""
	})
	return r, before, mark
}

// checksCloseCommitted releases C's held close read and waits for its real checks close to commit:
// at the done write's outbox barrier (closeBlocked), or, where held is set, with that write held
// unrun in the outbox (holdDone), so no outbox lane waits at the barrier while R's return later
// runs. It fails with what unless C is then done on its checks at generation 1 and Dispatch has
// taken no done of it, and answers C's record.
func (r *parentWaitsCloseLive) checksCloseCommitted(held bool, what string) *record.Issue {
	r.t.Helper()
	r.holdDone.Store(held)
	r.holdReads.Store(false)
	if held {
		testwait.Eventually(r.t, what+" to commit with its done write held unrun", func() bool {
			child, _ := r.childAndMirror(r.child)
			return child != nil && child.Phase == phase.Done && child.Status == record.DoneStatus && child.ClosedOnChecksAt != nil
		})
	} else {
		testwait.Receive(r.t, what+" to commit before its done write", r.closeBlocked)
	}
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		r.board.wrote(r.child, "done") {
		r.t.Fatalf("%s did not commit before its done write: child %+v, writes %+v", what, child, r.board.writes())
	}
	return child
}

// closeSourceOutageHolds fails unless the real checks close that committed after offset bytes of
// the daemon's log was refused its own source: a read of C's history from sequence 0 was refused
// since refused counted refusedBefore, the close's preparation and its commit each logged the Warn
// naming C, and R waits on C alone with no slot. It then ends R's implementer's turn, as a worker
// does once its phase has ended, so a return to the phase is a new start.
func (r *parentWaitsCloseLive) closeSourceOutageHolds(offset int, refused *atomic.Int64, refusedBefore int64) {
	r.t.Helper()
	testwait.Eventually(r.t, "the close's unproved source to log its Warn naming the child", func() bool {
		return logLineWithFields(daemonLogged(r.t)[offset:], closeSourceHoldLine, "level=WARN", "issue="+r.child) != ""
	})
	logged := daemonLogged(r.t)[offset:]
	if logLineWithFields(logged, closeSourceUnreadLine, "level=WARN", "issue="+r.child) == "" || refused.Load() <= refusedBefore {
		r.t.Fatalf("the close's own history read from sequence 0 was not what failed: %d such reads refused since the close read was released, preparation Warn %q",
			refused.Load()-refusedBefore, logLineWithFields(logged, closeSourceUnreadLine, "issue="+r.child))
	}
	r.heldOn(r.child, "the close-source outage holds the parent on the closed child")
	r.note("the close's history read from sequence 0 was refused; the close stands, the Warn names %s, and the parent waits on it", r.child)
	r.imp.endTurn()
}

// closedOverTheDaemonsTesting fails with what unless C keeps the real checks close at generation 1
// and the daemon's own testing at 2 is its recorded Dispatch observation, as the mirror shows it.
func (r *parentWaitsCloseLive) closedOverTheDaemonsTesting(what string) {
	r.t.Helper()
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 || mirror.Status != "testing" || mirror.Seq != 2 {
		r.t.Fatalf("%s: child %+v, mirror %+v", what, child, mirror)
	}
}

// returnsAfterTheHold waits for admission to end R's wait itself: R back in implementing with a
// slot, in admission's active set and blocked on nothing, at a phase entry newer than before's,
// which the daemon has given its implementer. The implementer's shim, reconnected after the
// restart, acknowledges that start (reconnect), and its agent then starts the turn that takes it
// (startTurn). It fails with what unless the store holds that start as the confirmed delivery of
// the new entry, a delivery other than before's, with the claim working it.
func (r *parentWaitsCloseLive) returnsAfterTheHold(before parentWaitsWork, what string) {
	r.t.Helper()
	r.waitForState(what, func(state api.State) bool {
		root := state.Issues[r.key]
		return root.Phase == phase.Implementing && root.Slot != nil && root.PhaseEntry > before.entry && root.PhaseEntry == root.GivenEntry &&
			slices.Contains(state.Admission.Active, r.key) && len(blockedBy(state, r.key)) == 0
	})
	entry := r.parentWork().entry
	testwait.Eventually(r.t, "the implementer's shim to acknowledge the start of the returned phase", func() bool {
		worker, found, err := r.st.ReadClaim(r.t.Context(), r.imp.token)
		if err != nil {
			r.t.Fatalf("read the parent's implementer: %v", err)
		}
		return found && worker.Pending != nil && worker.Pending.Entry == entry && !worker.Pending.DeliveredAt.IsZero()
	})
	r.imp.startTurn("")
	returned := r.parentWork()
	if returned.phase != phase.Implementing || returned.slot < 0 || returned.entry != entry || returned.given != entry ||
		returned.deliveryEntry != entry || returned.deliveryID == "" || returned.deliveryID == before.deliveryID || returned.confirmed == 0 ||
		returned.claimState != supervise.StateWorking {
		r.t.Fatalf("%s: the parent's return is not a confirmed new start of its phase: before %+v, after %+v", what, before, returned)
	}
	r.note("%s: the parent works the confirmed start of entry %d, delivery %s", what, returned.entry, returned.deliveryID)
}

// closingPasses counts the closing passes of the hold-release poll (promoteAfterHoldClears) the
// store holds as processed. Each commits only once a committed release has cleared admission's
// hold, whatever that release did with the summaries it held.
func (r *parentWaitsCloseLive) closingPasses() int {
	r.t.Helper()
	var passes int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from processed_events
		where source = 'dispatch' and event_id like 'dispatch-position:%:closing:%'`).Scan(&passes); err != nil {
		r.t.Fatalf("read the hold-release poll's closing passes: %v", err)
	}
	return passes
}

// historyReadOf says whether req is a read of key's event log after the sequence after, as
// dispatch.Client's EventsAfter makes it, and not the intake's read-back of one event by its id.
func historyReadOf(req *http.Request, key, after string) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+key+"/events" && !req.URL.Query().Has("ids") &&
		req.URL.Query().Get("after") == after
}

// daemonLogged is what the run's daemons have logged so far, in the file liveDaemonLogEnv names.
func daemonLogged(t *testing.T) string {
	t.Helper()
	path := os.Getenv(liveDaemonLogEnv)
	if path == "" {
		t.Fatal("the held-listing proof needs its runner's daemon log")
	}
	logged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(logged)
}

// logLineWithFields is the first line of text that contains message and has each of fields as
// one of its whitespace-separated fields, or "" where no line does.
func logLineWithFields(text, message string, fields ...string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.Contains(line, message) {
			continue
		}
		words := strings.Fields(line)
		if !slices.ContainsFunc(fields, func(field string) bool { return !slices.Contains(words, field) }) {
			return line
		}
	}
	return ""
}
