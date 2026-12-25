package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type barrierRig struct {
	st     *store.Store
	pool   *store.Pool
	runner *outbox
	w      *workflowRuntime
}

func newBarrierRig(t *testing.T) *barrierRig {
	t.Helper()
	st := testpg.CloneStore(t, "legion_writer_barrier")
	pool := st.Pool()
	records := record.NewStore()
	return &barrierRig{st: st, pool: pool,
		runner: &outbox{log: quietLogger(), pool: pool, records: records, trees: st, project: "legion", dispatchProject: "LEGION", now: time.Now},
		w:      &workflowRuntime{pool: pool, records: records, log: quietLogger(), dispatchProject: "LEGION", repositories: &repositories{}},
	}
}

type writerRow struct {
	name    string
	prepare func(t *testing.T) (*store.Pool, func(context.Context) error)
}

func onBarrierRig(name string, setup func(*testing.T, *barrierRig), write func(context.Context, *barrierRig) error) writerRow {
	return writerRow{name: name, prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := newBarrierRig(t)
		if setup != nil {
			setup(t, rig)
		}
		return rig.pool, func(ctx context.Context) error { return write(ctx, rig) }
	}}
}

func withWorkflowEngine(_ *testing.T, rig *barrierRig) {
	rig.w.engine = workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
}

func withWorkflowCore(_ *testing.T, rig *barrierRig) {
	rig.w.engine = workflow.New(rig.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), rig.w.workflowCore)
}

func onOwner(name string, open func(*testing.T) *ownerRig) writerRow {
	return writerRow{name: name, prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := open(t)
		return rig.db, func(context.Context) error { return rig.run(t) }
	}}
}

func inRunnerStandIn(ctx context.Context, rig *barrierRig, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		treelock.HeldOf(ctx).MarkRunner()
		return write(ctx, tx)
	})
}

func inPlainTransaction(ctx context.Context, rig *barrierRig, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), rig.pool, write)
}

var barrierClaim = supervise.Claim{Token: claim.Token("barrier-claim"), Project: testpg.Project, Tree: "TEST-1", Issue: "TEST-1",
	Role: claim.RoleImplementer, Generation: 1, TreeEpoch: 1}

func barrierConsumers(t *testing.T, pool *store.Pool) (jetstream.JetStream, *intake.Consumers) {
	t.Helper()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE",
		AckWait: time.Second, NakDelay: time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the writer rows"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the writer rows"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return js, consumers
}

func consumeUntil(ctx context.Context, consumers *intake.Consumers, handled <-chan struct{}, handlers ...intake.Handler) error {
	run, stop := context.WithCancel(ctx)
	defer stop()
	ran := make(chan error, 1)
	go func() { ran <- consumers.Run(run, handlers...) }()
	ended := func() error {
		stop()
		if err := <-ran; err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return ctx.Err()
	}
	select {
	case <-handled:
		return ended()
	case err := <-ran:
		return err
	case <-ctx.Done():
		return ended()
	}
}

func duplicateThroughTheConsumer(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	pool := testpg.CloneStore(t, "legion_writer_barrier").Pool()
	js, consumers := barrierConsumers(t, pool)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().MarkProcessed(ctx, tx, "dispatch", "dispatch-7")
		return err
	}); err != nil {
		t.Fatalf("mark the event applied: %v", err)
	}
	repo := "acme/widgets"
	ack, err := js.Publish(context.Background(), "notifications.dispatch.issue.CAPTURE-1.issue.updated",
		retainedIssueEnvelope(t, "CAPTURE-1", 7, 1, "todo", map[string]string{"kind": "user", "id": "a-person"}, &repo))
	if err != nil {
		t.Fatalf("publish the event again: %v", err)
	}
	none := applyFunc(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) { return intake.Result{}, nil })
	return pool, func(ctx context.Context) error {
		handled := make(chan struct{})
		go func() {
			if testwait.Holds(testpg.BarrierWaitBound, testwait.Poll, func() bool {
				position, err := consumers.DispatchPosition(ctx)
				return err == nil && position.AckFloorStream >= int64(ack.Sequence)
			}) {
				close(handled)
			}
		}()
		return consumeUntil(ctx, consumers, handled, none)
	}
}

func listenerOK() outboxNotices { return &outboxPublisher{} }

func refusedNoReaderNotice(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	runner, id, _ := queueNoReaderNotice(t, newListenerStandIn(t, 413, listenerTooLarge))
	queued, ok := outboxRowOf(t, runner.pool, id)
	if !ok {
		t.Fatalf("UNKNOWN: the outbox holds no row %d", id)
	}
	return runner.pool, func(ctx context.Context) error { return runner.runRow(ctx, queued) }
}

func closeWaitWithWithdrawal(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	entered := since.Add(time.Minute)
	putOutboxIssue(t, pool, records, waitingIssue(t, since, record.StoredWait{Entered: entered,
		Withdrawn: []record.WaitWithdrawal{{ID: 3, Text: "the retry never stops", Reason: "same as defect 5", At: entered.Add(time.Hour)}},
		Defects:   []record.WaitReason{{ID: 5, Kind: record.DefectKindDefect, Text: "the cache never expires", Since: entered}}}))
	runner := &outbox{log: slog.New(slog.NewTextHandler(io.Discard, nil)), pool: pool, records: records,
		dispatch: &closeWaitBoard{outboxDispatch: &outboxDispatch{}}}
	row := mustOutboxRow(t, "LEGION-208", record.CloseWaitPublish{Generation: 3}, time.Now())
	row.ID = 81
	return pool, func(ctx context.Context) error { return runner.execute(ctx, row) }
}

func noReaderRecord(t *testing.T, write func(context.Context, *testing.T, *noReaderReholdRig) error) (*store.Pool, func(context.Context) error) {
	t.Helper()
	rig := newNoReaderReholdRig(t, false, nil)
	return rig.pool, func(ctx context.Context) error { return write(ctx, t, rig) }
}

func pauseThroughTheService(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	r := newPauseRig(t, claim.RoleArchitect)
	capable := config.Config{Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{IdleRelease: config.DefaultIdleRelease()}}}
	service, err := pause.New(pause.Options{Store: r.st, Records: record.NewStore(), Project: "LEGION", Config: capable, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	return r.pool, func(ctx context.Context) error {
		_, err := service.Pause(ctx, pauseOperator, "a barrier row")
		return err
	}
}

func declinedRelease(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	r := newPauseRig(t, claim.RoleImplementer)
	runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, supervisor: &supervisor{}, project: "legion",
		backstop: r.pauses.backstop, now: time.Now, log: quietLogger()}
	check := record.IssueWorkspaceCheck{Tree: pauseIssue, Role: claim.RoleImplementer}
	return r.pool, func(ctx context.Context) error {
		return runner.declineRelease(ctx, pauseIssue, 0, check, true, runner.checkRead(pauseIssue, check, time.Now(), idleRigUnpushed, nil))
	}
}

func followedResolution(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	r, w, branches := newRuntimeCorrectionRig(t)
	w.consumers = correctionConsumers(t, r.pool)
	w.engine, w.admission = r.engine, r.admission
	if _, err := branches.Named(context.Background(), ghrepo.MustParse("acme/widgets")); err != nil {
		t.Fatalf("read the default branch of the recorded repository: %v", err)
	}
	w.dispatch.(*repositoryDispatch).listed = []dispatch.IssueSummary{{Key: correctionKey, Title: "root", Status: "in_progress",
		Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/tools"}}
	return r.pool, func(ctx context.Context) error {
		_, err := w.followListing(ctx, nil)
		return err
	}
}

func reconciled(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	rig := newReconcileRig(t)
	return rig.direct, rig.reconcile
}
