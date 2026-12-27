//go:build e2e

package daemon

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const heldListingLine = "admission reconcile: the stream may still hold or redeliver an event for this issue; holding it for the consumer to catch up"

const retryCommittedLine = "workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again"

<<<<<<< HEAD
||||||| merged common ancestors
//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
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

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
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

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive(t *testing.T) {
	r, _, _, _ := closeWithVerifyingListingHeld(t, false, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 || mirror.Status != "testing" || mirror.Seq != 4 {
		t.Fatalf("the held listing hid the person's fresh testing round trip behind the checks close: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's move from the original held listing holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive(t *testing.T) {
	r, _, _ := closeBeforeTheFirstRetry(t, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "testing" || child.Generation != 1 || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 {
		t.Fatalf("the retry after the checks close did not apply the person's testing round trip the boot left out: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's move the retry applied after the checks close holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive(t *testing.T) {
	r, before, mark := closeBeforeTheFirstRetry(t, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 {
		t.Errorf("the retry after the checks close did not keep the close over the daemon's testing the boot left out: child %+v, mirror %+v", child, mirror)
	}
	r.parentKeeps(before, mark, "the retry after the checks close interrupted the parent's confirmed work")
}

func closeWithVerifyingListingHeld(t *testing.T, retry, personRoundTrip bool) (*parentWaitsCloseLive, parentWaitsWork, int64, int64) {
	t.Helper()
	r, before, mark := verifyingChildWithConfirmedParent(t)
	blocker := r.cfg.Project + "-3"
	deliveryBlocked, deliveryRelease := make(chan struct{}, 1), make(chan struct{})
	releaseDelivery := sync.OnceFunc(func() { close(deliveryRelease) })
	defer releaseDelivery()
	var historyReads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+blocker+"/events" && !req.URL.Query().Has("ids") {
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
	var releaseRetry func()
	if retry {
		releaseRetry = r.holdFirstListingRetry()
	}
	consumerName := "legion-go-" + r.cfg.Project + "-dispatch"
	var target uint64
	r.restart(func() {
		r.listVerifyingChild(personRoundTrip, server.URL)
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
	t.Cleanup(r.releaseClose)
	testwait.Receive(t, "the unrelated event's preparation to hold delivery outside the fact transaction", deliveryBlocked)
	if releaseRetry != nil && historyReads.Load() > 0 {
		releaseRetry()
	}
	held := []string{"issue=" + r.child, "status=testing", fmt.Sprintf("dispatch=%d", r.seq)}
	testwait.Eventually(t, "admission to retain the original prepared listing behind the consumer", func() bool {
		logged := daemonLogged(t)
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
	testwait.Eventually(t, "the original held listing's sequence to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	return r, before, mark, historyReads.Load()
}

func verifyingChildWithConfirmedParent(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergeChildToVerifying()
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

=======
//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
	r, before, mark, _ := closeWithVerifyingListingHeld(t, false, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status == record.DoneStatus || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 || mirror.Status != "testing" || mirror.Seq != 2 {
		t.Errorf("the original held boot listing prepared before the checks close replaced that close: child %+v, mirror %+v", child, mirror)
	}
	r.parentKeeps(before, mark, "the held boot listing interrupted the parent's confirmed work")
	r.releaseClose()
	testwait.Eventually(t, "the child's close after the held boot listing", func() bool { return r.board.askedClose(r.child) })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the done echo after the held boot listing", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	r.parentKeeps(before, mark, "the done echo after the held boot listing interrupted the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive(t *testing.T) {
	r, before, mark, historyReads := closeWithVerifyingListingHeld(t, true, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status == record.DoneStatus || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 || mirror.Status != "testing" || mirror.Seq != 2 {
		t.Errorf("the original retry listing prepared before the checks close replaced that close: child %+v, mirror %+v", child, mirror)
	}
	r.parentKeeps(before, mark, "the held retry listing interrupted the parent's confirmed work")
	if historyReads < 2 {
		t.Fatalf("the held snapshot did not come from the actual retry after HTTP 503: %d history reads", historyReads)
	}
	r.releaseClose()
	testwait.Eventually(t, "the child's close after the held retry listing", func() bool { return r.board.askedClose(r.child) })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the done echo after the held retry listing", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	r.parentKeeps(before, mark, "the done echo after the held retry listing interrupted the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive(t *testing.T) {
	r, _, _, _ := closeWithVerifyingListingHeld(t, false, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 || mirror.Status != "testing" || mirror.Seq != 4 {
		t.Fatalf("the held listing hid the person's fresh testing round trip behind the checks close: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's move from the original held listing holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive(t *testing.T) {
	r, _, _ := closeBeforeTheFirstRetry(t, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "testing" || child.Generation != 1 || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 {
		t.Fatalf("the retry after the checks close did not apply the person's testing round trip the boot left out: child %+v, mirror %+v", child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's move the retry applied after the checks close holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive(t *testing.T) {
	r, before, mark := closeBeforeTheFirstRetry(t, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status == record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 {
		t.Errorf("the retry after the checks close did not keep the close over the daemon's testing the boot left out: child %+v, mirror %+v", child, mirror)
	}
	r.parentKeeps(before, mark, "the retry after the checks close interrupted the parent's confirmed work")
}

func closeWithVerifyingListingHeld(t *testing.T, retry, personRoundTrip bool) (*parentWaitsCloseLive, parentWaitsWork, int64, int64) {
	t.Helper()
	r, before, mark := verifyingChildWithConfirmedParent(t)
	blocker := r.cfg.Project + "-3"
	deliveryBlocked, deliveryRelease := make(chan struct{}, 1), make(chan struct{})
	releaseDelivery := sync.OnceFunc(func() { close(deliveryRelease) })
	defer releaseDelivery()
	var historyReads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+blocker+"/events" && !req.URL.Query().Has("ids") {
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
	var releaseRetry func()
	if retry {
		releaseRetry = r.holdFirstListingRetry()
	}
	consumerName := "legion-go-" + r.cfg.Project + "-dispatch"
	var target uint64
	r.restart(func() {
		r.listVerifyingChild(personRoundTrip, server.URL)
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
	t.Cleanup(r.releaseClose)
	testwait.Receive(t, "the unrelated event's preparation to hold delivery outside the fact transaction", deliveryBlocked)
	if releaseRetry != nil && historyReads.Load() > 0 {
		releaseRetry()
	}
	held := []string{"issue=" + r.child, "status=testing", fmt.Sprintf("dispatch=%d", r.seq)}
	testwait.Eventually(t, "admission to retain the original prepared listing behind the consumer", func() bool {
		logged := daemonLogged(t)
		if retry && historyReads.Load() > 0 && matchingLogLine(logged, retryCommittedLine) == "" {
			return false
		}
		return logLineWithFields(logged, heldListingLine, held...) != ""
	})
	r.holdReads.Store(false)
	testwait.Receive(t, "the real checks close to commit while the original listing remains held", r.closeBlocked)
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status == record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 || r.board.askedClose(r.child) {
		t.Fatalf("the real close did not outlive the original held listing before its close request: child %+v, close requests %+v",
			child, r.board.closeRequestsOf(r.child))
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
	testwait.Eventually(t, "the original held listing's sequence to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	return r, before, mark, historyReads.Load()
}

func verifyingChildWithConfirmedParent(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergeChildToVerifying()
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

>>>>>>> d4c493a1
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

<<<<<<< HEAD
||||||| merged common ancestors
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
	releaseRetry := r.holdFirstListingRetry()
	r.restart(func() { r.listVerifyingChild(personRoundTrip, server.URL) })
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
	releaseRetry()
	testwait.Eventually(t, "the first retry pass after the checks close to commit", func() bool {
		return matchingLogLine(daemonLogged(t), retryCommittedLine) != ""
	})
	return r, before, mark
}

=======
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
	releaseRetry := r.holdFirstListingRetry()
	r.restart(func() { r.listVerifyingChild(personRoundTrip, server.URL) })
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
	if child == nil || child.Phase != phase.Done || child.Status == record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 || r.board.askedClose(r.child) {
		t.Fatalf("the real checks close did not commit before its close request while the boot left the child out: child %+v, close requests %+v",
			child, r.board.closeRequestsOf(r.child))
	}
	r.note("the boot left %s out on HTTP 503, and its real checks close committed before the first retry pass: done, generation %d, retro at 1",
		r.child, child.Generation)
	refusing.Store(false)
	releaseRetry()
	testwait.Eventually(t, "the first retry pass after the checks close to commit", func() bool {
		return matchingLogLine(daemonLogged(t), retryCommittedLine) != ""
	})
	return r, before, mark
}

>>>>>>> d4c493a1
func (r *parentWaitsCloseLive) holdFirstListingRetry() func() {
	clock := clocktest.New(time.Now())
	tune := r.tune
	r.tune = func(o *overrides) {
		tune(o)
		o.refreshClock = clock
	}
	delay := productionRepositoryReads().retry.Initial
	due := clock.Now().Add(delay)
	return func() {
		r.t.Helper()
		clock.AwaitArmedAt(r.t, "the repository refresher to arm its first listing retry", due)
		r.note("the repository refresher armed its first listing retry; advancing its clock by %s", delay)
		clock.Set(due)
	}
}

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
