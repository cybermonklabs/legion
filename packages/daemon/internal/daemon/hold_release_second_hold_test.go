package daemon

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type positionReaderFunc func(context.Context) (intake.DispatchConsumerPosition, error)

func (f positionReaderFunc) DispatchPosition(ctx context.Context) (intake.DispatchConsumerPosition, error) {
	return f(ctx)
}

func secondHoldRig(t *testing.T) (w *workflowRuntime, hold func(seq, target int64)) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: "LEGION-EDGE", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "edge", Tree: "LEGION-EDGE", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	hold = func(seq, target int64) {
		t.Helper()
		reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
			{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: seq},
		}, target, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
		if !admission.Held() {
			t.Fatalf("Held() = false after a listing at sequence %d behind the stream, want it held", seq)
		}
	}
	w = &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 10 * time.Millisecond,
	}
	return w, hold
}

func TestPollHoldReleaseReleasesASecondHoldTheSamePositionReaches(t *testing.T) {
	t.Parallel()
	w, hold := secondHoldRig(t)
	pool, admission := w.pool, w.admission
	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 5, Idle: true}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	hold(2, 5)
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
	testwait.Eventually(t, "the first hold released", func() bool { return !admission.Held() })
	testwait.Eventually(t, "the poll's closing pass after the first release", func() bool {
		var closed bool
		if err := pool.QueryRow(context.Background(), `select exists(select 1 from processed_events
			where source = 'dispatch' and event_id like 'dispatch-position:CAPTURE:test-boot:closing:%')`).Scan(&closed); err != nil {
			t.Fatalf("read the poll's closing pass: %v", err)
		}
		return closed
	})

	release := reader.park()
	hold(3, 5)
	release()
	testwait.Eventually(t, "the second hold released by the same position", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}

func TestPollHoldReleaseKeepsAHoldThatBeganAfterTheIdleReading(t *testing.T) {
	t.Parallel()
	w, hold := secondHoldRig(t)
	var readings atomic.Int64
	var handled atomic.Bool
	idle, resume := make(chan struct{}), make(chan struct{})
	reader := positionReaderFunc(func(ctx context.Context) (intake.DispatchConsumerPosition, error) {
		if readings.Add(1) > 1 {
			return intake.DispatchConsumerPosition{Idle: handled.Load()}, nil
		}
		close(idle)
		select {
		case <-resume:
			return intake.DispatchConsumerPosition{Idle: true}, nil
		case <-ctx.Done():
			return intake.DispatchConsumerPosition{}, ctx.Err()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	hold(2, 5)
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
	testwait.Receive(t, "a reading that found the consumer idle", idle)
	hold(3, 9)
	close(resume)
	testwait.Eventually(t, "two readings that find a message of the second hold open", func() bool {
		return readings.Load() >= 3 || !w.admission.Held()
	})
	if !w.admission.Held() {
		t.Fatal("the idle reading from before the second hold released it, want it held while its message is open")
	}
	handled.Store(true)
	testwait.Eventually(t, "the second hold released by an idle reading that began after it", func() bool { return !w.admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}
