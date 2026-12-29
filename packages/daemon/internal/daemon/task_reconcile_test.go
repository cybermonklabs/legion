package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTaskIssueQueueOrdersAWhileTheSameReceiverRunsB(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		bypassA2 bool
	}{
		{name: "issue key orders A"},
		{name: "the observer catches a second A that bypasses the issue key", bypassA2: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			assertTaskIssueQueueOrder(t, row.bypassA2)
		})
	}
}

func assertTaskIssueQueueOrder(t *testing.T, bypassA2 bool) {
	t.Helper()
	r := newBusRig(t)
	a, b := r.key(1), r.key(2)
	a1, a2, b1 := r.issueUpdated(a, "in_progress", 2), r.issueUpdated(a, "in_progress", 3), r.issueUpdated(b, "in_progress", 2)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		for _, issue := range []string{a, b} {
			if cutoverSnapshot(req, issue) {
				writeCutoverSnapshot(t, w, r.cfg.Project, issue, 3)
				return true
			}
		}
		return false
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	aEntered := make(chan struct{})
	releaseA := make(chan struct{})
	a2Ran := make(chan bool, 1)
	bRan := make(chan struct{}, 1)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if snapshot.Issue != hint.Issue || snapshot.Revision != 3 {
			return fmt.Errorf("read workflow %+v for hint %+v", snapshot, hint)
		}
		switch hint.Event {
		case a1.ID:
			close(aEntered)
			select {
			case <-releaseA:
			case <-ctx.Done():
				return ctx.Err()
			}
		case a2.ID:
			select {
			case <-releaseA:
				a2Ran <- false
			default:
				a2Ran <- true
			}
		case b1.ID:
			bRan <- struct{}{}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, func(ctx context.Context, hint intake.IssueHint, done func(error)) bool {
		if bypassA2 && hint.Event == a2.ID {
			go func() { done(queue.reconcile(ctx, hint)) }()
			return true
		}
		return queue.offer(ctx, hint, done)
	})
	defer consumers.Close()
	r.publish(a1)
	testwait.ReceiveWithin(t, taskCutoverObservation, "A1's in-flight snapshot", "hold A until the probe exercises A2 and B", aEntered)
	r.publish(a2)
	through := r.publish(b1)
	testwait.ReceiveWithin(t, taskCutoverObservation, "B's applied snapshot", "B uses the same receiver while A1 remains held", bRan)
	if bypassA2 {
		if early := testwait.ReceiveWithin(t, taskCutoverObservation, "A2's deliberately unordered run", "the detector must report that A1 is still held", a2Ran); !early {
			t.Fatal("the planted order fault did not reach the detector")
		}
	} else {
		select {
		case <-a2Ran:
			t.Fatal("A2 ran before A1 released its issue key")
		default:
		}
	}
	close(releaseA)
	if !bypassA2 {
		if early := testwait.ReceiveWithin(t, taskCutoverObservation, "A2's ordered run", "A2 must resume after A1", a2Ran); early {
			t.Fatal("A2 observed A1 still in its issue worker")
		}
	}
	r.handled(through)
}

func TestTaskIssueQueueReadsAnArrivalDuringTheInitialRoster(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	arrival := r.issueUpdated(issue, "in_progress", 6)
	listed := make(chan struct{})
	releaseList := make(chan struct{})
	seen := make(chan intake.IssueHint, 1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues":
			close(listed)
			select {
			case <-releaseList:
			case <-req.Context().Done():
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
			return true
		case cutoverSnapshot(req, issue):
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, 6)
			return true
		}
		return false
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if snapshot.Issue != issue || snapshot.Revision != 6 {
			return fmt.Errorf("the arrival read a different snapshot: %+v", snapshot)
		}
		seen <- hint
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()
	rosterDone := make(chan error, 1)
	go func() { rosterDone <- queue.readRoster(ctx) }()
	testwait.ReceiveWithin(t, taskCutoverObservation, "the initial roster cut", "hold the listing empty until JetStream delivers the new issue", listed)
	through := r.publish(arrival)
	delivered := testwait.ReceiveWithin(t, taskCutoverObservation, "issue revision 6 during the initial listing", "the listing did not contain this issue", seen)
	if delivered.Event != arrival.ID || delivered.Revision != 6 {
		t.Fatalf("the worker reconciled %+v, want the exact arrival %+v", delivered, arrival)
	}
	close(releaseList)
	if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the initial roster return", "the list must finish after the new issue was read", rosterDone); err != nil {
		t.Fatal(err)
	}
	r.handled(through)
}

func TestTaskIssueQueueAcknowledgesCoalescedHintsAfterApplication(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	first := r.issueUpdated(issue, "in_progress", 2)
	second := r.event(issue, "workflow.task.changed", 3, first.Actor, nil)
	last := r.event(issue, "workflow.task.changed", 4, first.Actor, nil)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if cutoverSnapshot(req, issue) {
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, 4)
			return true
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	lastOffered := make(chan bool, 1)
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if hint.Event == first.ID {
			close(firstEntered)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, func(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
		accepted := queue.offer(ctx, hint, complete)
		if hint.Event == last.ID {
			lastOffered <- accepted
		}
		return accepted
	})
	defer consumers.Close()
	r.publish(first)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the first issue read to enter application", "hold it before offering the next two changes", firstEntered)
	r.publish(second)
	through := r.publish(last)
	if !testwait.ReceiveWithin(t, taskCutoverObservation, "the final notification to reach the issue queue", "it can share the second notification's snapshot read", lastOffered) {
		t.Fatal("the queue refused a coalescible notification")
	}
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(ctx, "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	info := consumer.CachedInfo()
	if info.Delivered.Stream < through || info.NumAckPending != 3 {
		t.Fatalf("JetStream delivered through %d with %d unacknowledged messages while application is held, want through %d with all three unacknowledged",
			info.Delivered.Stream, info.NumAckPending, through)
	}
	close(releaseFirst)
	r.handled(through)
}

func TestTaskIssueQueueRetriesAStaleSnapshotWithoutReadingHistory(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	event := r.issueUpdated(issue, "in_progress", 9)
	staleRead := make(chan struct{}, 1)
	applied := make(chan int64, 1)
	var current atomic.Bool
	var historyReads atomic.Int64
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case cutoverSnapshot(req, issue):
			revision := int64(8)
			if current.Load() {
				revision = 9
			} else {
				select {
				case staleRead <- struct{}{}:
				default:
				}
			}
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, revision)
			return true
		case strings.HasSuffix(req.URL.Path, "/events") || req.URL.Path == "/api/v1/events/log":
			historyReads.Add(1)
			http.Error(w, "event history unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		select {
		case applied <- snapshot.Revision:
		default:
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer, func(spec *intake.ConsumerSpec) {
		spec.NakDelay = time.Millisecond
	})
	defer consumers.Close()
	through := r.publish(event)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the stale read of issue revision 8", "the published revision requires 9", staleRead)
	current.Store(true)
	if revision := testwait.ReceiveWithin(t, taskCutoverObservation, "application of revision 9", "the same notification must retry after Dispatch catches up", applied); revision != 9 {
		t.Fatalf("applied issue revision %d before revision 9 was available", revision)
	}
	r.handled(through)
	if reads := historyReads.Load(); reads != 0 {
		t.Fatalf("reconciling a live issue read its event history %d times", reads)
	}
}

func TestTaskIssueQueueRecoversTheLastUnacknowledgedNotification(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	last := r.issueUpdated(issue, "in_progress", 7)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if cutoverSnapshot(req, issue) {
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, 7)
			return true
		}
		return false
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	read := make(chan struct{}, 1)
	ctx, cut := context.WithCancel(t.Context())
	defer cut()
	first, err := newTaskIssueQueue(w, client, func(ctx context.Context, _ dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		select {
		case read <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	ackWait := func(spec *intake.ConsumerSpec) { spec.AckWait = time.Second }
	consumer := startTaskQueueReceiver(t, ctx, r, client, first.offer, ackWait)
	defer consumer.Close()
	through := r.publish(last)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the last notification at the first issue worker", "stop the receiver before it durably applies the notification", read)
	cut()
	consumer.Close()

	applied := make(chan intake.IssueHint, 1)
	replacement, err := newTaskIssueQueue(w, client, func(_ context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		select {
		case applied <- hint:
		default:
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	restarted := startTaskQueueReceiver(t, t.Context(), r, client, replacement.offer, ackWait)
	defer restarted.Close()
	hint := testwait.ReceiveWithin(t, taskCutoverObservation, "the last notification at the replacement issue worker", "JetStream already holds it and no other message is published", applied)
	if hint.Event != last.ID || hint.Revision != last.Seq || hint.Issue != issue {
		t.Fatalf("redelivery applied %+v, want %s revision %d from event %d", hint, issue, last.Seq, last.ID)
	}
	r.handled(through)
}

func TestTaskIssueQueueRecoversAStreamGapFromTheCurrentRoster(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	missing := r.issueUpdated(issue, "in_progress", 7)
	initialRoster := make(chan struct{}, 1)
	applied := make(chan intake.IssueHint, 1)
	var visible atomic.Bool
	var historyReads atomic.Int64
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues" && !visible.Load():
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
			select {
			case initialRoster <- struct{}{}:
			default:
			}
			return true
		case cutoverSnapshot(req, issue):
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, 7)
			return true
		case strings.HasSuffix(req.URL.Path, "/events") || req.URL.Path == "/api/v1/events/log":
			historyReads.Add(1)
			http.Error(w, "event history unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	upstream, err := url.Parse(r.js.Conn().ConnectedUrl())
	if err != nil {
		t.Fatal(err)
	}
	proxy := testnats.NewCutProxy(t, upstream.Host)
	conn := testnats.Connect(t, "nats://"+proxy.Addr)
	states := conn.StatusChanged(nats.RECONNECTING)
	defer conn.RemoveStatusListener(states)
	receiving, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		select {
		case applied <- hint:
		default:
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers, err := intake.OpenConsumers(ctx, receiving, r.st.Pool(), intake.ConsumerSpec{
		Project: r.cfg.Project, Names: r.cfg.ConsumerNames, AckWait: time.Minute, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
		HandoffIssue: queue.offer, DispatchGap: queue.requestRoster,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer consumers.Close()
	if err := consumers.StartDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	go consumers.WatchTaskDispatchConnection(ctx)
	go queue.runRoster(ctx)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the empty initial roster", "the issue is not eligible until the connection drops", initialRoster)
	proxy.Cut()
	testwait.ReceiveWithin(t, taskCutoverObservation, "the issue receiver disconnected", "the next notification must not reach it", states)
	r.board.show(issue, "in_progress")
	r.board.listing()
	visible.Store(true)
	seq := r.publish(missing)
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(ctx, seq); err != nil {
		t.Fatal(err)
	}
	proxy.Restore()
	hint := testwait.ReceiveWithin(t, taskCutoverObservation, "the current issue after the stream gap", "only relisting on reconnect can find the suppressed change", applied)
	if hint.Issue != issue || hint.Event != 0 {
		t.Fatalf("gap recovery read %+v, want %s from the roster", hint, issue)
	}
	if reads := historyReads.Load(); reads != 0 {
		t.Fatalf("recovering the current issue read event history %d times", reads)
	}
}

func TestTaskReceiverDetectsADeletedStreamSequenceWhileConnected(t *testing.T) {
	t.Parallel()
	t.Run("between deliveries", func(t *testing.T) {
		t.Parallel()
		testConnectedTaskStreamGap(t, false)
	})
	t.Run("before the first delivery", func(t *testing.T) {
		t.Parallel()
		testConnectedTaskStreamGap(t, true)
	})
}

func testConnectedTaskStreamGap(t *testing.T, firstMissing bool) {
	t.Helper()
	r := newBusRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	issue := r.key(1)
	gap := make(chan struct{}, 1)
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	consumers, err := intake.OpenConsumers(ctx, r.js, r.st.Pool(), intake.ConsumerSpec{
		Project: r.cfg.Project, Names: r.cfg.ConsumerNames, AckWait: time.Minute, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
		HandoffIssue: func(_ context.Context, _ intake.IssueHint, applied func(error)) bool {
			applied(nil)
			return true
		},
		DispatchGap: func() {
			select {
			case gap <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer consumers.Close()
	first := r.publish(r.issueUpdated(issue, "in_progress", 1))
	missing := r.publish(r.issueUpdated(issue, "in_progress", 2))
	last := r.publish(r.issueUpdated(issue, "in_progress", 3))
	if missing != first+1 || last != missing+1 {
		t.Fatalf("fixture messages have stream sequences %d, %d, %d, want consecutive sequences", first, missing, last)
	}
	if firstMissing {
		missing = first
	}
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMsg(ctx, missing); err != nil {
		t.Fatal(err)
	}
	if err := consumers.StartDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	r.handled(last)
	testwait.ReceiveWithin(t, taskCutoverObservation, "recovery of the missing JetStream sequence", "the broker delivered consecutive consumer sequences on the same connection", gap)
}

func TestTaskIssueQueueAcceptsOnlyTheCanonicalDependencySubject(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	project := r.cfg.Project
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if cutoverSnapshot(req, issue) {
			writeCutoverSnapshot(t, w, project, issue, 4)
			return true
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: project, log: quietLogger(), now: time.Now}
	applied := make(chan intake.IssueHint, 2)
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		applied <- hint
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()
	publish := func(projectInSubject string) (int64, uint64) {
		event := report.TaskDependencyWake{
			ID: r.freshID(), IssueKey: issue, Project: project, Type: report.TaskDependencyChangedEvent,
		}
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		subject := fmt.Sprintf("notifications.dispatch.issue.%s.%s.workflow.task.dependency_changed", projectInSubject, issue)
		return event.ID, r.publishEnvelope(subject, dispatchEnvelope(subject, event.ID, raw))
	}
	_, forged := publish("OTHER")
	r.handled(forged)
	select {
	case hint := <-applied:
		t.Fatalf("a dependency sent to another project's subject applied %+v", hint)
	default:
	}
	id, through := publish(project)
	hint := testwait.ReceiveWithin(t, taskCutoverObservation, "the canonical dependency cue", "the affected issue must read again even without a new issue revision", applied)
	if hint.Issue != issue || hint.Event != id || hint.Revision != 0 || !hint.Reload {
		t.Fatalf("dependency handoff = %+v, want a fresh read of %s for event %d", hint, issue, id)
	}
	r.handled(through)
}

func TestTaskDependencyWakesCloseDeliveredAncestorsInOrder(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	project, root, middle := r.cfg.Project, r.key(1), r.key(2)
	revisions := map[string]int64{root: 31, middle: 21}
	type closeCall struct {
		issue string
		input dispatch.CloseRequest
	}
	requests := make(chan closeCall, 3)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		for issue, revision := range revisions {
			switch {
			case cutoverSnapshot(req, issue):
				snapshot := dispatch.WorkflowSnapshot{
					Issue: issue, Project: project, Revision: revision, Status: "in_progress", Open: true, Labeled: true,
					Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{
						{ID: "implement", Role: "implementer", Merges: new(true)},
					}},
					Tasks: []dispatch.WorkflowTaskSlot{
						{ID: "implement", Key: "implementation", Role: "implementer", Attempt: "delivered-implementation"},
					},
					Attempts: []dispatch.WorkflowAttempt{
						{ID: "delivered-implementation", Task: "implement", TaskKey: "implementation",
							Current: true, Decision: "pass", PassStands: true, Delivered: true,
							Report: &report.Receipt{ID: "implementation-result", Status: report.Applied}},
					},
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(snapshot); err != nil {
					t.Errorf("write workflow for %s: %v", issue, err)
				}
				return true
			case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+issue+"/close":
				var input dispatch.CloseRequest
				if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
					t.Errorf("read verified close for %s: %v", issue, err)
					w.WriteHeader(http.StatusBadRequest)
					return true
				}
				select {
				case requests <- closeCall{issue, input}:
				default:
					t.Errorf("unexpected extra verified close for %s", issue)
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(dispatch.CloseRecord{
					Issue: issue, RequestID: input.RequestID, ExpectedRevision: input.ExpectedRevision,
					Outcome: "closed", Revision: revision + 1,
				}); err != nil {
					t.Errorf("write verified close for %s: %v", issue, err)
				}
				return true
			}
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	work := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, records: record.NewStore(), dispatch: client,
		dispatchProject: project, log: quietLogger(), now: time.Now, requestClose: client.RequestClose}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return work.applyTaskSnapshot(ctx, current, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()

	requireCloseAfterWake := func(issue string) string {
		t.Helper()
		event := report.TaskDependencyWake{ID: r.freshID(), IssueKey: issue, Project: project, Type: report.TaskDependencyChangedEvent}
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		subject := fmt.Sprintf("notifications.dispatch.issue.%s.%s.workflow.task.dependency_changed", project, issue)
		r.handled(r.publishEnvelope(subject, dispatchEnvelope(subject, event.ID, raw)))
		select {
		case call := <-requests:
			if call.issue != issue || call.input.ExpectedRevision != revisions[issue] || call.input.RequestID == "" {
				t.Fatalf("dependency wake for %s requested close %+v, want this issue at revision %d with a request ID", issue, call, revisions[issue])
			}
			return call.input.RequestID
		default:
			t.Fatalf("dependency wake for %s was handled without a verified close request", issue)
			return ""
		}
	}
	middleRequest := requireCloseAfterWake(middle)
	if len(requests) != 0 {
		t.Fatalf("after the leaf's wake the daemon made %d extra close requests before the middle issue's wake", len(requests))
	}
	rootRequest := requireCloseAfterWake(root)
	if rootRequest == middleRequest || len(requests) != 0 {
		t.Fatalf("two dependency wakes produced close request IDs %q and %q, with %d extra requests", middleRequest, rootRequest, len(requests))
	}
}

func TestTaskIssueQueueReloadsTheIssueOfAFinalizedPullRequest(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if cutoverSnapshot(req, issue) {
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, 5)
			return true
		}
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	applied := make(chan intake.IssueHint, 1)
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		applied <- hint
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()
	finalized := r.event(issue, "pull_request.finalized", 5, map[string]any{"kind": "system", "id": "pull-request-finalized"}, map[string]any{
		"repository": liveRepo, "number": 7, "head": strings.Repeat("a", 40), "merge": strings.Repeat("b", 40),
		"state": "merged", "base": "main", "protected": true,
	})
	through := r.publish(finalized)
	hint := testwait.ReceiveWithin(t, taskCutoverObservation, "the finalized pull request's cue", "a pull request's delivery reaches the daemon only as this event", applied)
	if hint.Issue != issue || hint.Event != finalized.ID || hint.Revision != 5 || !hint.Reload {
		t.Fatalf("finalized handoff = %+v, want a fresh read of %s at revision 5 for event %d", hint, issue, finalized.ID)
	}
	r.handled(through)
}

func TestTaskReadinessNotificationRetriesAfterSnapshotFailure(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	var failedFirstRead atomic.Bool
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		if !failedFirstRead.Swap(true) {
			http.Error(w, "workflow snapshot unavailable", http.StatusServiceUnavailable)
			return true
		}
		writeCutoverSnapshot(t, w, r.cfg.Project, issue, 5)
		return true
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project,
		log: quietLogger(), now: time.Now, records: record.NewStore()}
	applying := make(chan intake.IssueHint, 1)
	release := make(chan struct{})
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		select {
		case applying <- hint:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer, func(spec *intake.ConsumerSpec) {
		spec.NakDelay = time.Millisecond
	})
	defer consumers.Close()
	readiness := r.event(issue, report.TaskGitHubReadinessChangedEvent, 5,
		map[string]any{"kind": "system", "id": "github-readiness"},
		map[string]any{"repository": liveRepo, "number": 7, "head": strings.Repeat("a", 40)})
	through := r.publish(readiness)
	hint := testwait.ReceiveWithin(t, taskCutoverObservation, "the readiness cue after a failed snapshot",
		"JetStream must redeliver the same notification", applying)
	if hint.Issue != issue || hint.Event != readiness.ID || hint.Revision != 5 || !hint.Reload {
		t.Fatalf("readiness handoff = %+v, want a fresh read of %s at revision 5 for event %d", hint, issue, readiness.ID)
	}
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(ctx, "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= through || info.NumAckPending == 0 {
		t.Fatalf("JetStream reports ack floor %d and %d pending acknowledgements while application of %d is held",
			info.AckFloor.Stream, info.NumAckPending, through)
	}
	if info.Delivered.Stream != through || info.NumRedelivered == 0 {
		t.Fatalf("JetStream reports delivery %+v and %d redelivered messages, want a redelivery of stream sequence %d",
			info.Delivered, info.NumRedelivered, through)
	}
	close(release)
	r.handled(through)
}

func startTaskQueueReceiver(t *testing.T, ctx context.Context, r *busRig, client *dispatch.HTTPClient, handoff func(context.Context, intake.IssueHint, func(error)) bool, tune ...func(*intake.ConsumerSpec)) *intake.Consumers {
	t.Helper()
	spec := intake.ConsumerSpec{
		Project: r.cfg.Project, Names: r.cfg.ConsumerNames, AckWait: time.Minute, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent, HandoffIssue: handoff,
	}
	for _, change := range tune {
		change(&spec)
	}
	consumers, err := intake.OpenConsumers(ctx, r.js, r.st.Pool(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := consumers.StartDispatch(ctx); err != nil {
		consumers.Close()
		t.Fatal(err)
	}
	return consumers
}

func TestTaskCustodyResumesOnlyTheIssueExplicitlyResumed(t *testing.T) {
	t.Parallel()
	const project, task = "LEGION", "check"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Stop-source proof"}, nil, asPerson)
	create := func(title, parent string) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "labels": []string{"legion"}}
		if parent != "" {
			body["parent"] = parent
		}
		var issue scratchIssue
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", body, &issue, asPerson)
		dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]string{"status": "in_progress"}, nil, asPerson)
		return issue.Key
	}
	root := create("Root", "")
	ancestor := create("Non-root stop source", root)
	nested := create("Stopped by non-root ancestor", ancestor)
	sibling := create("Stopped by root", root)

	cfg := config.Config{Project: project, DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "", quietLogger())
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Root', 'admitted', 1, 'in_progress', 'A', 1)`, root)
	for i, child := range []struct{ issue, parent string }{{nested, ancestor}, {sibling, root}} {
		issue := child.issue
		exec(`insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $2, $3, 'LEGION', 'Retained work', 'testing', 1, 'in_progress', 'A', 1)`,
			issue, root, child.parent)
		exec(`insert into slots (issue, index, admitted_at) values ($1, $2, now())`, issue, i)
		plan, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
				{ID: task, Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)},
			},
		})
		if err != nil || len(plan.Tasks) != 1 {
			t.Fatalf("select the checking task for %s: %+v, %v", issue, plan, err)
		}
	}
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: client, dispatchProject: project, projectID: "legion",
		log: quietLogger(), now: time.Now, records: record.NewStore()}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = queue
	read := func(issue string) (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
		t.Helper()
		snapshot, err := client.WorkflowSnapshot(ctx, issue)
		if err != nil {
			t.Fatal(err)
		}
		if !snapshot.Open || !snapshot.Labeled || snapshot.Status != "in_progress" {
			t.Fatalf("fixture issue %s must stay open, labeled, and active while its ancestor changes: %+v", issue, snapshot)
		}
		for _, slot := range snapshot.Tasks {
			if slot.ID == task {
				return snapshot, slot
			}
		}
		t.Fatalf("%s has no slot for %s: %+v", issue, task, snapshot.Tasks)
		return snapshot, dispatch.WorkflowTaskSlot{}
	}
	reconcile := func(issue string) {
		t.Helper()
		snapshot, _ := read(issue)
		if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
			t.Fatalf("reconcile %s: %v", issue, err)
		}
	}
	custody := func(issue string) (attempt, team string) {
		t.Helper()
		snapshot, slot := read(issue)
		var current dispatch.WorkflowAttempt
		for _, a := range snapshot.Attempts {
			if a.TaskKey == slot.Key && a.Current {
				if current.ID != "" {
					t.Fatalf("%s has two current attempts for %s", issue, slot.Key)
				}
				current = a
			}
		}
		if slot.ClosedAt != nil {
			if current.ID != "" {
				t.Fatalf("%s closed slot still has current attempt %s", issue, current.ID)
			}
			if slot.Attempt != "" && !slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
				return a.ID == slot.Attempt && a.TeamRun == slot.TeamRun && !a.Current
			}) {
				t.Fatalf("%s closed slot lost its retained attempt %s for team %s", issue, slot.Attempt, slot.TeamRun)
			}
			return "", ""
		}
		if slot.Attempt != current.ID || slot.TeamRun != current.TeamRun {
			t.Fatalf("%s slot and current attempt disagree: slot %+v, attempt %+v", issue, slot, current)
		}
		return current.ID, current.TeamRun
	}
	reconcile(nested)
	oldNested, nestedTeam := custody(nested)
	reconcile(sibling)
	oldSibling, siblingTeam := custody(sibling)
	if oldNested == "" || nestedTeam == "" || oldSibling == "" || siblingTeam == "" {
		t.Fatalf("both tasks must start with known custody: nested %s/%s, sibling %s/%s", oldNested, nestedTeam, oldSibling, siblingTeam)
	}
	write := func(issue string, fields map[string]any, kind string) intake.IssueHint {
		t.Helper()
		before, err := client.IssueRow(ctx, issue)
		if err != nil {
			t.Fatal(err)
		}
		dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue, fields, nil, asPerson)
		events, err := client.EventsAfter(ctx, issue, before.LastSeq)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range events {
			var event struct {
				ID   int64  `json:"id"`
				Seq  int64  `json:"seq"`
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == kind {
				return intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq, Kind: event.Type, Lifecycle: event.Type == "issue.updated"}
			}
		}
		t.Fatalf("Dispatch did not record a %s for %s", kind, issue)
		return intake.IssueHint{}
	}
	receive := func(hint intake.IssueHint) {
		t.Helper()
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatalf("apply the committed %s of %s: %v", hint.Kind, hint.Issue, err)
		}
	}
	source := func(issue, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `select stopped_by from issues where key = $1`, issue).Scan(&got); err != nil || got != want {
			t.Errorf("stop source of %s = %q, want %q: %v", issue, got, want, err)
		}
	}
	receive(write(ancestor, map[string]any{"status": "backlog"}, "issue.updated"))
	source(nested, ancestor)
	source(sibling, "")
	rootStop := write(root, map[string]any{"labels": []string{}}, "issue.updated")
	receive(rootStop)
	source(nested, ancestor)
	source(sibling, root)
	source(root, root)
	rootResume := write(root, map[string]any{"status": "todo", "labels": []string{"legion"}}, "issue.updated")
	if err := queue.reconcile(ctx, rootResume); err != nil {
		t.Errorf("the root resume waited for custody of a separately stopped descendant: %v", err)
	}
	source(root, "")
	source(sibling, root)
	w.releaseMark = new(projectRelease)
	w.releaseMark.mark()
	reconcile(nested)
	reconcile(sibling)
	w.releaseMark.unmark()
	nestedAfterStop, _ := custody(nested)
	siblingAfterStop, _ := custody(sibling)
	if nestedAfterStop != "" || siblingAfterStop != "" {
		t.Fatalf("local custody after stored stop: nested %q and sibling %q, want both attempts released (originals %q and %q)",
			nestedAfterStop, siblingAfterStop, oldNested, oldSibling)
	}

	receive(rootResume)
	if err := queue.reconcile(ctx, rootStop); err != nil {
		t.Fatalf("redeliver the previously applied root stop: %v", err)
	}
	source(nested, ancestor)
	source(sibling, root)
	reconcile(nested)
	reconcile(sibling)
	newNested, newNestedTeam := custody(nested)
	newSibling, newSiblingTeam := custody(sibling)
	if newNested != "" || newNestedTeam != "" || newSibling != "" || newSiblingTeam != "" {
		t.Fatalf("after root resume: nested %q/%q; root-stopped sibling %q/%q, want neither child to start a new attempt",
			newNested, newNestedTeam, newSibling, newSiblingTeam)
	}
	receive(write(sibling, map[string]any{"status": "backlog"}, "issue.updated"))
	source(sibling, root)
	receive(write(sibling, map[string]any{"status": "todo"}, "issue.updated"))
	source(sibling, "")
	write(sibling, map[string]any{"status": "in_progress"}, "issue.updated")
	reconcile(sibling)
	_, closed := read(sibling)
	if closed.ClosedAt == nil || closed.ReleaseID == "" || closed.Attempt != oldSibling || closed.TeamRun != siblingTeam {
		t.Fatalf("the separately resumed child did not retain its closed task grant: %+v", closed)
	}
	if _, err := client.OpenTaskRelease(ctx, sibling, closed.Key, dispatch.TaskReleaseOpen{
		ReleaseID: closed.ReleaseID, TeamRun: closed.TeamRun, Ended: []dispatch.TaskLaunchEnd{},
	}); err != nil {
		t.Fatalf("authorize Open of the separately resumed child's exact grant: %v", err)
	}
	reconcile(sibling)
	newSibling, newSiblingTeam = custody(sibling)
	if newSibling == "" || newSibling == oldSibling || newSiblingTeam != siblingTeam {
		t.Fatalf("the sibling's own resume left %q/%q, want a new attempt under team %q", newSibling, newSiblingTeam, siblingTeam)
	}
	source(nested, ancestor)
	receive(write(root, map[string]any{"status": "done"}, "issue.closed"))
	source(nested, ancestor)
	reconcile(nested)
	if attempt, team := custody(nested); attempt != "" || team != "" {
		t.Fatalf("root close reopened the nested task under %q/%q", attempt, team)
	}
	snapshot, _ := read(nested)
	var originalRetained bool
	for _, a := range snapshot.Attempts {
		if a.ID == oldNested && a.TeamRun == nestedTeam && !a.Current {
			originalRetained = true
		}
	}
	if !originalRetained {
		t.Fatalf("root close lost the original attempt %s and its team %s", oldNested, nestedTeam)
	}
	t.Logf("the sibling’s own resume replaced attempt %s with %s for team %s. Nested attempt %s stayed non-current through root close.",
		oldSibling, newSibling, siblingTeam, oldNested)
}

func TestTaskStopRequiresPersonTodoForARoot(t *testing.T) {
	const root = "LEGION-896"
	for _, tc := range []struct {
		name, actorKind, actor, statusRole string
		child, clears                      bool
	}{
		{name: "controller cannot resume the root", actorKind: "session", actor: "bound-controller", statusRole: "controller"},
		{name: "person can resume the root", actorKind: "user", actor: "a-person", clears: true},
		{name: "controller can resume the child", actorKind: "session", actor: "bound-controller", statusRole: "controller", child: true, clears: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			// Each issue holds itself through its own backlog at its own 14, the event stop_seq records.
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by, stop_seq)
				values ($1, $1, 'LEGION', 'Root', 'implementing', 1, 'backlog', 'B', 14, $1, 14)`, root); err != nil {
				t.Fatal(err)
			}
			key := root
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: 15}
			payload := map[string]any{"key": key, "title": "Ready", "status": "todo", "rank": "B",
				"labels": []string{"legion"}, "status_role": tc.statusRole, "changed": []string{"status"}}
			if tc.child {
				key = "LEGION-897"
				if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by, stop_seq)
					values ($1, $2, $2, 'LEGION', 'Child', 'implementing', 1, 'backlog', 'B', 14, $1, 14)`, key, root); err != nil {
					t.Fatal(err)
				}
				snapshot.Issue = key
				snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}
				payload["key"], payload["parent"] = key, root
			}
			raw, err := json.Marshal(map[string]any{
				"id": 301, "issue_key": key, "seq": 15, "type": "issue.updated", "notify": true,
				"created_at": time.Now().UTC(), "actor": map[string]string{"kind": tc.actorKind, "id": tc.actor}, "payload": payload,
			})
			if err != nil {
				t.Fatal(err)
			}
			client := &stoppedTaskEvent{issue: key, raw: raw}
			work := &workflowRuntime{pool: st.Pool(), dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				records: record.NewStore(), log: quietLogger()}
			queue := &taskIssueQueue{work: work}
			hint := intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 301, Revision: 15, Lifecycle: true}
			if _, err := queue.applyLifecycle(ctx, snapshot, hint); err != nil {
				t.Fatal(err)
			}
			want := key
			if tc.clears {
				want = ""
			}
			if got, err := st.IssueStopSource(ctx, key); err != nil || got != want {
				t.Fatalf("%s left %s stopped by %q, want %q: %v", tc.actor, key, got, want, err)
			}
			if tc.child {
				if got, err := st.IssueStopSource(ctx, root); err != nil || got != root {
					t.Fatalf("resuming the child changed the root stop to %q: %v", got, err)
				}
			}
		})
	}
}

type stoppedTaskEvent struct {
	dispatch.Client
	issue string
	raw   json.RawMessage
}

func (e *stoppedTaskEvent) IssueEvent(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	if issue != e.issue || id != 301 {
		return nil, false, fmt.Errorf("unexpected Dispatch event %d for %s", id, issue)
	}
	return e.raw, true, nil
}
