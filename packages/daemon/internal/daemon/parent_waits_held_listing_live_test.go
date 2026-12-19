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

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldListingLine is the line admission logs for a listed summary it holds until the Dispatch
// consumer catches up (admit's reconcile).
const heldListingLine = "admission reconcile: the stream may still hold or redeliver an event for this issue; holding it for the consumer to catch up"

// retryCommittedLine is the line a pass of the retry after the boot logs once its listing has
// committed (retryListedWritesOnce).
const retryCommittedLine = "workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again"

func TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark, _ := closeWithVerifyingListingHeld(t, false, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 || mirror.Status != "testing" || mirror.Seq != 2 {
		t.Errorf("the original held boot listing prepared before the checks close replaced that close: child %+v, mirror %+v", child, mirror)
	}
	r.parentKeeps(before, mark, "the held boot listing interrupted the parent's confirmed work")
	r.releaseClose()
	testwait.Eventually(t, "the child's done write after the held boot listing", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the done echo after the held boot listing", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	r.parentKeeps(before, mark, "the done echo after the held boot listing interrupted the parent")
	// parentKeeps reads the parent's phase, which an admission pass never moves for a running
	// parent; its worker's completion is what reads the child. With the child closed, the next
	// start must run, so a listing that left the child falsely open would hold it instead.
	r.nextStartRuns("the parent's next start, implementing, running after the held boot listing and its done echo")
}

func TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark, historyReads := closeWithVerifyingListingHeld(t, true, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 || mirror.Status != "testing" || mirror.Seq != 2 {
		t.Errorf("the original retry listing prepared before the checks close replaced that close: child %+v, mirror %+v", child, mirror)
	}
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
	// With the child closed, the parent's next start must run (see the boot-listing test): a retry
	// listing that left the child falsely open would hold it in awaiting_children instead.
	r.nextStartRuns("the parent's next start, implementing, running after the held retry listing and its done echo")
}

func TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, _, _, _ := closeWithVerifyingListingHeld(t, false, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 || mirror.Status != "testing" || mirror.Seq != 4 {
		t.Fatalf("the held listing hid the person's fresh testing round trip behind the checks close: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.nextStartHeld(r.child, "the person's move from the original held listing holds the parent")
}

func TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, _, _ := closeBeforeTheFirstRetry(t, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "testing" || child.Generation != 1 || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 {
		t.Fatalf("the retry after the checks close did not apply the person's testing round trip the boot left out: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.nextStartHeld(r.child, "the person's move the retry applied after the checks close holds the parent")
}

func TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeBeforeTheFirstRetry(t, false)
	child, mirror := r.childAndMirror(r.child)
	// The applied sequence tells a kept obligation from a dropped one, whose child stays at retro at 1.
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 {
		t.Errorf("the retry after the checks close did not keep the close over the daemon's testing the boot left out: child %+v, mirror %+v", child, mirror)
	}
	r.parentKeeps(before, mark, "the retry after the checks close interrupted the parent's confirmed work")
	// The child's record is done (its DispatchStatus testing is the daemon's own echo), so the
	// parent's next start must run: a retry that read the daemon's echo as a reopen would hold it.
	r.nextStartRuns("the parent's next start, implementing, running after the retry kept the close over the daemon's echo")
}

// closeWithVerifyingListingHeld shares only the ordering setup. The close is real, and the
// listing is held by admission, not by a replacement handler. retry makes the boot's first
// history read answer HTTP 503 so the refresher prepares the held snapshot instead. The person
// counterpart retains actual user-authored moves after the daemon's testing, at the same endpoint.
func closeWithVerifyingListingHeld(t *testing.T, retry, personRoundTrip bool) (*parentWaitsCloseLive, parentWaitsWork, int64, int64) {
	t.Helper()
	r, before, mark := verifyingChildWithConfirmedParent(t)
	blocker := r.cfg.Project + "-3"
	deliveryBlocked, deliveryRelease := make(chan struct{}, 1), make(chan struct{})
	releaseDelivery := sync.OnceFunc(func() { close(deliveryRelease) })
	// Defers run before daemon/database cleanups even if restart or an assertion fails.
	defer releaseDelivery()
	var historyReads atomic.Int64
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
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+r.child+"/events" && req.URL.Query().Get("after") == "1" {
			if historyReads.Add(1) == 1 && retry {
				answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the boot's history read is unavailable")
				return
			}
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
		// Dispatch's issue event carries parent on every issue, null on a root, and the daemon
		// looks up the parent of an event that leaves it out (prepareIssueOn).
		subject := "notifications.dispatch.issue." + blocker + ".issue.updated"
		r.publishDispatch(subject, map[string]any{
			"issue_key": blocker, "project": r.cfg.Project, "seq": 1, "type": "issue.updated",
			"actor": map[string]string{"kind": "session", "id": "unrelated-session"}, "notify": true,
			"payload": map[string]any{"key": blocker, "status": "triage", "title": blocker, "rank": "Z", "parent": nil,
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
	r.holdReads.Store(false)
	testwait.Receive(t, "the real checks close to commit while the original listing remains held", r.closeBlocked)
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 || r.board.wrote(r.child, "done") {
		t.Fatalf("the real close did not outlive the original held listing before its done write: child %+v, writes %+v", child, r.board.writes())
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
	r.note("original listing testing at %d held across the real checks close: child done, generation %d, retro at 1; consumer ack floor %d below target %d",
		r.seq, child.Generation, info.AckFloor.Stream, target)
	releaseDelivery()
	testwait.Eventually(t, "the unrelated delivery to reach the measured target", func() bool {
		info, err := consumer.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream >= target
	})
	// Wait for observation, not for the correct status: a mutation of the read gate or of close
	// preservation must reach the caller's outcome assertion rather than hang on its wrong state.
	testwait.Eventually(t, "the original held listing's sequence to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	return r, before, mark, historyReads.Load()
}

// verifyingChildWithConfirmedParent is the start every ordering of this file shares: C's real
// merge has taken it to verifying, the daemon's real testing write of C has reached Dispatch at 2
// but its event never reaches NATS or the record, and R's tester works its confirmed returned
// task. It answers R's work then and the mark of the durable outbox history the parent checks read
// after.
func verifyingChildWithConfirmedParent(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergeChildToVerifying()
	// The real testing write reached Dispatch, but its event never reaches NATS or the record.
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "testing", Seq: 2})
	before, mark := r.workNextTask()
	return r, before, mark
}

// listVerifyingChild sets, while no daemon runs, what the restart of a verifying C boots on: C's
// record still verifying with testing and retro at 1, and the stopped Dispatch consumer caught up
// (dispatchCaughtUp); the daemon's testing at 2 in Dispatch's event log alone, and after it, where
// personRoundTrip is set, a person's in_progress at 3 and testing at 4; the listing of every issue
// the board holds, C at the last of those sequences; and the next daemon's Dispatch at dispatchURL.
func (r *parentWaitsCloseLive) listVerifyingChild(personRoundTrip bool, dispatchURL string) {
	r.t.Helper()
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.Status != "testing" || child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 {
		r.t.Fatalf("the listing must be prepared from verifying/testing with retro at 1: %+v", child)
	}
	r.dispatchCaughtUp()
	r.seq = 2
	r.board.retainStatusChange(r.child, 2, "testing", r.key, true)
	if personRoundTrip {
		r.board.retainStatusChange(r.child, 3, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, 4, "testing", r.key, false)
		r.seq = 4
	}
	r.board.listing()
	r.cfg.DispatchURL = dispatchURL
}

// closeBeforeTheFirstRetry restarts on a verifying C whose history read Dispatch answers with HTTP
// 503, so the boot leaves C out of admission and owes it the retry after the boot, and commits C's
// real checks close before that retry's first pass, which runs 30 s after the refresher starts
// (productionRepositoryReads). No unrelated delivery is held and the stopped consumer is caught
// up, so the retry's listing applies rather than waiting for the consumer. Once the close has
// committed, the read answers again, and the helper returns at the first retry pass's post-commit
// line, waiting for no outcome, so a retry that drops C reaches the caller's outcome assertion.
func closeBeforeTheFirstRetry(t *testing.T, personRoundTrip bool) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r, before, mark := verifyingChildWithConfirmedParent(t)
	var refusing atomic.Bool
	refusing.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if refusing.Load() && req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+r.child+"/events" && req.URL.Query().Get("after") == "1" {
			answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the child's history read is unavailable")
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
	r.holdReads.Store(false)
	testwait.Receive(t, "the real checks close to commit before the first retry pass", r.closeBlocked)
	if line := matchingLogLine(daemonLogged(t), retryCommittedLine); line != "" {
		t.Fatalf("the first retry pass committed before the real checks close: %s", line)
	}
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 || r.board.wrote(r.child, "done") {
		t.Fatalf("the real checks close did not commit before its done write while the boot left the child out: child %+v, writes %+v",
			child, r.board.writes())
	}
	r.note("the boot left %s out on HTTP 503, and its real checks close committed before the first retry pass: done, generation %d, retro at 1",
		r.child, child.Generation)
	refusing.Store(false)
	// The done write stays held until cleanup: landed before the retry's read, it would list the child done at r.seq.
	testwait.Eventually(t, "the first retry pass after the checks close to commit", func() bool {
		return matchingLogLine(daemonLogged(t), retryCommittedLine) != ""
	})
	return r, before, mark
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
