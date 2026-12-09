//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
	r.heldOn(r.child, "the person's move from the original held listing holds the parent")
}

// closeWithVerifyingListingHeld shares only the ordering setup. The close is real, and the
// listing is held by admission, not by a replacement handler. retry makes the boot's first
// history read answer HTTP 503 so the refresher prepares the held snapshot instead. The person
// counterpart retains actual user-authored moves after the daemon's testing, at the same endpoint.
func closeWithVerifyingListingHeld(t *testing.T, retry, personRoundTrip bool) (*parentWaitsCloseLive, parentWaitsWork, int64, int64) {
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
	blocker := r.cfg.Project + "-3"
	deliveryBlocked, deliveryRelease := make(chan struct{}, 1), make(chan struct{})
	releaseDelivery := sync.OnceFunc(func() { close(deliveryRelease) })
	// Defers run before daemon/database cleanups even if restart or an assertion fails.
	defer releaseDelivery()
	var historyReads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+blocker+"/events" {
			// The unrecorded labelled triage root's label-setter read is in preparation,
			// outside ApplyFact and its advisory lock. It cannot prevent the independent close.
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
		child, _ := r.childAndMirror(r.child)
		if child == nil || child.Phase != phase.Verifying || child.Status != "testing" || child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 {
			t.Fatalf("the listing must be prepared from verifying/testing with retro at 1: %+v", child)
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
		r.cfg.DispatchURL = server.URL
		// This is a different root, absent from the project listing. Its real envelope keeps
		// the consumer behind the target without delivering the child's history-only change.
		subject := "notifications.dispatch.issue." + blocker + ".issue.updated"
		raw, err := json.Marshal(map[string]any{
			"id": 1, "issue_key": blocker, "project": r.cfg.Project, "seq": 1, "type": "issue.updated",
			"actor": map[string]string{"kind": "session", "id": "unrelated-session"}, "notify": true,
			"payload": map[string]any{"key": blocker, "status": "triage", "title": blocker, "rank": "Z",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "changed": []string{"labels"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		r.publish(subject, "dispatch", "held-listing-delivery", string(raw))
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
	logPath := os.Getenv(liveDaemonLogEnv)
	if logPath == "" {
		t.Fatal("the held-listing proof needs its runner's daemon log")
	}
	heldLine := fmt.Sprintf("issue=%s status=testing dispatch=%d", r.child, r.seq)
	testwait.Eventually(t, "admission to retain the original prepared listing behind the consumer", func() bool {
		logged, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		text := string(logged)
		// A gate that skips the history read must still reach the outcome assertion. Once the
		// boot really fails that read, the retry's post-commit line proves its hold committed.
		if retry && historyReads.Load() > 0 && !strings.Contains(text, "workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again") {
			return false
		}
		for line := range strings.SplitSeq(text, "\n") {
			if strings.Contains(line, "admission reconcile: the stream may still hold or redeliver an event for this issue; holding it for the consumer to catch up") && strings.Contains(line, heldLine) {
				return true
			}
		}
		return false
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
	// Wait for observation, not for the correct status: the old source and preservation mutants
	// must reach the caller's outcome assertion rather than hang waiting for their wrong state.
	testwait.Eventually(t, "the original held listing's sequence to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	return r, before, mark, historyReads.Load()
}
