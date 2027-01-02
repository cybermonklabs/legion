package daemon

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestReadbackARetryingNoticeHoldsNoLaterUnrelatedAdmission(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	js, err := jetstream.New(testnats.Connect(t, workflowNATS(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	const forgedKey, forgedID, forgedSeq = "CAPTURE-1", int64(7001), int64(50)
	var handed, lagging atomic.Int64
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", AckWait: time.Second, NakDelay: time.Second, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the retrying notice's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the retrying notice's consumers"),
		HandoffIssue: func(_ context.Context, hint intake.IssueHint, complete func(error)) bool {
			handed.Add(1)
			if hint.Issue != forgedKey || hint.Event != forgedID || hint.Revision != forgedSeq {
				t.Errorf("the issue worker was handed %+v, want the notice of absent event %d of %s at sequence %d", hint, forgedID, forgedKey, forgedSeq)
				go complete(nil)
				return true
			}
			lagging.Add(1)
			go complete(&intake.DispatchEventUnconfirmedError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision})
			return true
		},
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{
			Key: "LEGION-HELD", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "held", Tree: "LEGION-HELD",
			Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})
	}); err != nil {
		t.Fatalf("seed the held root: %v", err)
	}
	forged, err := js.Publish(testwait.Context(t), "notifications.dispatch.issue."+forgedKey+".issue.updated",
		retainedIssueEnvelope(t, forgedKey, forgedID, forgedSeq, "in_progress", map[string]string{"kind": "user", "id": "a-person"}, nil))
	if err != nil {
		t.Fatalf("publish the notice of absent event %d: %v", forgedID, err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-HELD", ResolvedRepo: "sjawhar/legion", Title: "held", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, barrierThrough(t, consumers, forged.Sequence), intake.DispatchConsumerPosition{})
	if !admission.Held() {
		t.Fatalf("Held() = false after a listing of LEGION-HELD behind the unread notice at stream message %d, want it held", forged.Sequence)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- consumers.Run(ctx, engine, admission) }()
	testwait.WithinPolling(t, taskCutoverObservation, testwait.Poll, "the notice of the absent event to be handed to the issue worker and answered as ahead of its workflow", func() bool {
		return lagging.Load() >= 1
	})
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		holdPollInterval: 20 * time.Millisecond, consumers: consumers,
	}
	polled := make(chan struct{})
	go func() { w.pollHoldRelease(ctx); close(polled) }()
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return !admission.Held() }) {
		position, err := consumers.DispatchPosition(ctx, barrierThrough(t, consumers, forged.Sequence))
		t.Fatalf("the admission hold of LEGION-HELD did not release while the notice of absent event %d at stream message %d retried after %d answers: position %+v (%v)",
			forgedID, forged.Sequence, lagging.Load(), position, err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(ctx, "legion-go-CAPTURE-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	info := consumer.CachedInfo()
	if info.AckFloor.Stream >= forged.Sequence || info.NumAckPending < 1 {
		t.Errorf("the notice of absent event %d at stream message %d was acknowledged (ack floor %d, %d awaiting acknowledgment); want it still retrying when the hold released",
			forgedID, forged.Sequence, info.AckFloor.Stream, info.NumAckPending)
	}
	if slotted := tickSlotted(t, pool); len(slotted) != 1 || slotted[0] != "LEGION-HELD" {
		t.Errorf("slots after the release = %v, want LEGION-HELD admitted while the notice of absent event %d retried", slotted, forgedID)
	}
	t.Logf("held behind stream message %d; released after %d handoffs of the notice, %d answered as ahead of the workflow; ack floor %d, %d awaiting acknowledgment",
		forged.Sequence, handed.Load(), lagging.Load(), info.AckFloor.Stream, info.NumAckPending)
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", polled)
	testwait.Receive(t, "the consumers to return after their cancel", ran)
}
