package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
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
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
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

func startTaskQueueReceiver(t *testing.T, ctx context.Context, r *busRig, client *dispatch.HTTPClient, handoff func(context.Context, intake.IssueHint, func(error)) bool) *intake.Consumers {
	t.Helper()
	consumers, err := intake.OpenConsumers(ctx, r.js, r.st.Pool(), intake.ConsumerSpec{
		Project: r.cfg.Project, Names: r.cfg.ConsumerNames, AckWait: time.Minute, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent, HandoffIssue: handoff,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := consumers.StartDispatch(ctx); err != nil {
		consumers.Close()
		t.Fatal(err)
	}
	return consumers
}
