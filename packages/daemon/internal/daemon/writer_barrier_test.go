package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// barrierRig is one cloned database whose pool's transactions take testpg.Project's barrier, with
// the outbox and the workflow runtime the writer rows call, each built from that pool alone. A
// writer that takes the barrier waits on it before it runs a statement of its body, so the rows
// on this rig need no state beyond what each writer reads before its transaction.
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

// writerRow is one writer that takes the barrier: prepare builds what the writer reads before its
// transaction and answers a pool of the writer's database and the call of the writer, which the
// test makes once with the barrier held and once, on a fresh prepare, with none.
type writerRow struct {
	name    string
	prepare func(t *testing.T) (*store.Pool, func(context.Context) error)
}

// onBarrierRig is the row of write called on a fresh barrierRig, after setup where set.
func onBarrierRig(name string, setup func(*testing.T, *barrierRig), write func(context.Context, *barrierRig) error) writerRow {
	return writerRow{name: name, prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := newBarrierRig(t)
		if setup != nil {
			setup(t, rig)
		}
		return rig.pool, func(ctx context.Context) error { return write(ctx, rig) }
	}}
}

// withWorkflowEngine gives rig's workflow runtime an engine: recoverLateCounts opens no transaction
// without one, and waitHolds' body calls it once the barrier is taken.
func withWorkflowEngine(_ *testing.T, rig *barrierRig) {
	rig.w.engine = workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
}

// withWorkflowCore gives rig's workflow runtime an engine over the runtime's own workflow core
// (workflowCore), as openWorkflow builds the daemon's, so the runtime holds the core's runner on its
// pool, which the owed delivery and the core-point lane apply through.
func withWorkflowCore(_ *testing.T, rig *barrierRig) {
	rig.w.engine = workflow.New(rig.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), rig.w.workflowCore)
}

// onOwner is the row of an owner of success work (commit_outcome_owners_test.go), run once over
// its rig, whose pool no fault cuts holds the barrier.
func onOwner(name string, open func(*testing.T) *ownerRig) writerRow {
	return writerRow{name: name, prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := open(t)
		return rig.db, func(context.Context) error { return rig.run(t) }
	}}
}

// inRunnerStandIn runs write in a transaction of rig's pool that stands for one the runner opened
// (treelock.Held.MarkRunner) and has taken nothing yet: the shape of a *Tx helper's caller, whose
// take of the barrier (treelock.Ensure) is then the helper's own. A plain transaction is refused
// that take (treelock.ErrNotRunner); the helpers' production callers have their own rows.
func inRunnerStandIn(ctx context.Context, rig *barrierRig, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		treelock.HeldOf(ctx).MarkRunner()
		return write(ctx, tx)
	})
}

// inPlainTransaction runs write in a plain transaction of rig's pool, which takes no barrier.
func inPlainTransaction(ctx context.Context, rig *barrierRig, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), rig.pool, write)
}

var barrierClaim = supervise.Claim{Token: claim.Token("barrier-claim"), Project: testpg.Project, Tree: "TEST-1", Issue: "TEST-1",
	Role: claim.RoleImplementer, Generation: 1, TreeEpoch: 1}

// barrierConsumers opens this test's own durable consumers of an in-process stream over pool, for
// CAPTURE's issues and acme/widgets, and answers the stream's JetStream too.
func barrierConsumers(t *testing.T, pool *store.Pool) (jetstream.JetStream, *intake.Consumers) {
	t.Helper()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: time.Second, NakDelay: time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the writer rows"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the writer rows"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return js, consumers
}

// consumeUntil runs consumers with handlers until handled closes, the fact handled, or ctx ends,
// and answers the run's error, a run its own stop ended aside.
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

// checksThroughTheConsumer is the row of a GitHub checks settlement published to the stream, as
// Envoy relays GitHub's check report (intake/testdata/github/checks.json), which the consumer
// decodes and applies (intake.ApplyFact) before its handler sees it. The settlement names
// CAPTURE-1's recorded pull request acme/widgets#7: one of a pull request the daemon does not
// record is acknowledged with no transaction.
func checksThroughTheConsumer(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	pool := testpg.CloneStore(t, "legion_writer_barrier").Pool()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Tree: "CAPTURE-1", Project: "CAPTURE", Title: "widgets",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets"}, phase.Implementing); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 7, Branch: "legion/CAPTURE-1",
			HeadSHA: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", State: record.PullRequestOpen, Generation: 1})
	}); err != nil {
		t.Fatalf("record CAPTURE-1's pull request acme/widgets#7: %v", err)
	}
	js, consumers := barrierConsumers(t, pool)
	group := func(names ...string) map[string]any { return map[string]any{"count": len(names), "checks": names} }
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": "acme/widgets", "number": "7", "sha": "f2f134541b30dfa5160a5d1ce5e17b76c967c661",
		"check_runs": []map[string]any{{"name": "unit", "id": 73}}, "generation": 1, "snapshot": "barrier-checks",
		"settled_at": time.Now().UnixMilli(), "failed": group(), "passed": group("unit"), "running": group(), "queued": group(),
		"cancelled": group(), "skipped": group(), "failing_checks": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]any{"event_id": "barrier-checks", "source": "github", "source_event_id": "barrier-checks",
		"topic": "checks", "dedupe_key": "barrier-checks", "issued_at": time.Now().UnixMilli(), "payload_summary": "checks settled",
		"payload": string(payload), "trace_id": "barrier-checks"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(context.Background(), "notifications.github.acme.widgets.pr.7.checks", envelope); err != nil {
		t.Fatalf("publish the checks settlement: %v", err)
	}
	handled := make(chan struct{})
	var once bool
	handler := applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if _, ok := fact.(intake.PullRequestChecks); ok && !once {
			once = true
			close(handled)
		}
		return intake.Result{}, nil
	})
	return pool, func(ctx context.Context) error { return consumeUntil(ctx, consumers, handled, handler) }
}

// duplicateThroughTheConsumer is the row of a Dispatch event delivered again after its fact
// applied: its id is already in processed_events, so the consumer keeps the duplicate's bookkeeping
// (intake's recordDuplicate) and runs no handler. The fact is handled once the Dispatch consumer's
// acknowledged floor passes the event.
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

// listenerOK is a publisher that takes every publish, as the listener's 200 does.
func listenerOK() outboxNotices { return &outboxPublisher{} }

// refusedNoReaderNotice is the row of the architect's notice of a pod no path can read whose
// message the listener refused for the message itself: its run ends it as the local end of its
// telling, with the end of the store's record of that read in the same transaction (endNotice).
func refusedNoReaderNotice(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	runner, id, _ := queueNoReaderNotice(t, newListenerStandIn(t, 413, listenerTooLarge))
	queued, ok := outboxRowOf(t, runner.pool, id)
	if !ok {
		t.Fatalf("UNKNOWN: the outbox holds no row %d", id)
	}
	return runner.pool, func(ctx context.Context) error { return runner.runRow(ctx, queued) }
}

// deliveredConflictNotice is the row of the merge-conflict notice to LEGION-208's tester, taken by
// the listener, whose finish runs once its publish is answered (conflictRoleMessage's end).
func deliveredConflictNotice(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	runner, id, _ := queueConflictNoticeOn(t, listenerOK())
	queued, ok := outboxRowOf(t, runner.pool, id)
	if !ok {
		t.Fatalf("UNKNOWN: the outbox holds no row %d", id)
	}
	return runner.pool, func(ctx context.Context) error { return runner.runRow(ctx, queued) }
}

// closeWaitWithWithdrawal is the row of close-wait.md's upload for LEGION-208 whose stored wait
// holds a withdrawal, which the row takes out once the upload succeeds (closeWaitPublish).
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

// noReaderRecord is the rig of LEGION-1's pod no path can read with its two notices queued
// (newNoReaderReholdRig), whose architect claim works on ses_arch.
func noReaderRecord(t *testing.T, write func(context.Context, *testing.T, *noReaderReholdRig) error) (*store.Pool, func(context.Context) error) {
	t.Helper()
	rig := newNoReaderReholdRig(t, false, nil)
	return rig.pool, func(ctx context.Context) error { return write(ctx, t, rig) }
}

// pauseThroughTheService is the row of the project's pause as the operator's route makes it, through
// the pause service (pause.Service.Pause), built with runtime: kubernetes, the idle release on and
// a wake pacing, which a pause needs (pause.Unavailable).
func pauseThroughTheService(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	r := newPauseRig(t, claim.RoleArchitect)
	capable := config.Config{Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{IdleRelease: config.DefaultIdleRelease()}},
		WorkerWakesPerMinute: 8}
	service, err := pause.New(pause.Options{Store: r.st, Records: record.NewStore(), Project: "LEGION", Config: capable, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	return r.pool, func(ctx context.Context) error {
		_, err := service.Pause(ctx, pauseOperator, "a barrier row")
		return err
	}
}

// declinedRelease is the row of the outbox's decline of LEGION-208's release, a workspace check
// that found a commit origin does not hold (declineRelease).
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

// followedResolution is the row of the follow of Dispatch's resolution that moves LEGION-400 onto
// acme/tools (followListing), as the boot's listing asks for it.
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

// reconciled is the row of the reconcile of the listing of CAPTURE-1 (newReconcileRig).
func reconciled(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	rig := newReconcileRig(t)
	return rig.direct, rig.reconcile
}

// writerRows is one row per writer that takes the barrier, by the categories of R3: each writer
// through its production caller where it has one, and each *Tx helper in a transaction that stands
// for its caller's. The two writers an API route calls (the handoff completion and the pod
// release confirmation) are rows of internal/api's TestEveryRouteWriterTakesTheSharedBarrier,
// whose server and harness are that package's.
var writerRows = []writerRow{
	{name: "intake handler: a GitHub checks fact published to the consumer", prepare: checksThroughTheConsumer},
	{name: "intake handler: a redelivered applied fact (recordDuplicate)", prepare: duplicateThroughTheConsumer},
	onBarrierRig("supervise loop: a ClaimFailed", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "supervise", "barrier-failed", intake.ClaimFailed{})
		return err
	}),
	onBarrierRig("supervise loop: AdmitClaim", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.AdmitClaim(ctx, barrierClaim)
		return err
	}),
	onBarrierRig("supervise loop: the start authorization", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.st.CheckLaunch(ctx, barrierClaim)
	}),
	onBarrierRig("supervise loop: the end of a declared wait at a send (waitHolds)", withWorkflowEngine, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.w.waitHolds(ctx, barrierClaim, supervise.Delivery{})
		return err
	}),
	onBarrierRig("timer: the backstop pass's PodBackstopDue", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "backstop", "barrier-backstop", intake.PodBackstopDue{})
		return err
	}),
	onBarrierRig("timer: the owed-pass timer's OwedPass", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "owed-pass", "barrier-owed", intake.OwedPass{})
		return err
	}),
	onBarrierRig("outbox lane: the workflow core told an owed start reached its claim (owedTaskDelivered, the core's runner)", withWorkflowCore, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.owedTaskDelivered(ctx, barrierClaim.Issue, 1, time.Now())
	}),
	onBarrierRig("outbox lane: a workflow core point at its time (deliverCorePoint, the core's runner)", withWorkflowCore, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.deliverCorePoint(ctx, barrierClaim.Issue, record.CorePoint{Core: workflowcore.Name, Project: "LEGION", ID: 1,
			Obligation: record.ObligationRef{Kind: "work", Subject: barrierClaim.Issue, Episode: 1}, Point: "due"})
	}),
	{name: "outbox lane: conflictRoleMessage", prepare: deliveredConflictNotice},
	onBarrierRig("outbox lane: endMergeForwardAsk", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.endMergeForwardAsk(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, record.MergeForwardMessage{}, "barrier-token", false, 0, nil)
	}),
	onBarrierRig("outbox lane: dropHandover", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.dropHandover(ctx, "TEST-1", record.StatusWrite{})
	}),
	{name: "outbox lane: closeWaitPublish", prepare: closeWaitWithWithdrawal},
	onBarrierRig("outbox lane: writeSettlement", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.writeSettlement(ctx, "TEST-1", 1, func(context.Context, pgx.Tx) error { return nil })
	}),
	onBarrierRig("outbox lane: settleNews", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.settleNews(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, "TEST-1")
	}),
	onBarrierRig("outbox lane: noReaderNoticeDelivered", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.noReaderNoticeDelivered(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, record.Notice{Kind: record.WorkspaceNoReaderNotice}, "barrier-mark")
	}),
	{name: "outbox lane: the end of a no-reader notice (noReaderRecordEnded)", prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		return noReaderRecord(t, func(ctx context.Context, _ *testing.T, rig *noReaderReholdRig) error {
			return rig.runner.noReaderRecordEnded(ctx, "LEGION-1", rig.row, rig.notice, store.NoReaderArchitect, "", "not delivered")
		})
	}},
	{name: "outbox lane: the re-hold of a no-reader notice (reholdNotice)", prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := newNoReaderReholdRig(t, false, nil)
		report := rig.report(t, "evt-failed", 0)
		return rig.pool, func(ctx context.Context) error { return rig.runner.rehold(ctx, report) }
	}},
	{name: "outbox lane: the end of a refused no-reader notice (endNotice)", prepare: refusedNoReaderNotice},
	onOwner("outbox lane: checkLeftPodWorkspace", leftPodCloseOwner),
	{name: "outbox lane: declineRelease", prepare: declinedRelease},
	onOwner("outbox lane: cancelRelease", releaseCancelOwner),
	onBarrierRig("repository cache: refreshLive", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.refreshLive(ctx)
	}),
	onOwner("store: ReleaseIdleIssue, through the idle pass", idleReleaseOwner),
	onBarrierRig("store: ReleaseIdleIssueTx in its caller's transaction", nil, func(ctx context.Context, rig *barrierRig) error {
		return inRunnerStandIn(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := rig.st.ReleaseIdleIssueTx(ctx, tx, testpg.Project, "TEST-1", func(pods.IdleView) (store.IdleReleaseMark, error) {
				return store.IdleReleaseMark{}, nil
			})
			return err
		})
	}),
	onBarrierRig("store: declinePodDelete", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.DeclinePodReplacement(ctx, testpg.Project, "TEST-1", store.IdleReleaseDecline{At: time.Now(), Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork})
		return err
	}),
	onBarrierRig("store: the issue release", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.IssueRelease(ctx, testpg.Project, store.IssueReleased{Issue: "TEST-1", Tree: "TEST-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1},
			func(string) bool { return false })
		return err
	}),
	onBarrierRig("store: the suspend", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.IssueSuspension(ctx, testpg.Project, store.IssueClose{Issue: "TEST-1", Tree: "TEST-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1},
			func(string) bool { return false })
		return err
	}),
	{name: "store: Pause, through the pause service", prepare: pauseThroughTheService},
	onBarrierRig("store: cancelIssueRelease", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.CancelIssueRelease(ctx, testpg.Project, "TEST-1",
			func(claim.Token, claim.Role, store.IssueRun, store.DroppedWake) (store.IdleReleaseRow, error) {
				return store.IdleReleaseRow{}, nil
			},
			func(string) bool { return false }, store.ReleaseCancelPause{At: time.Now()})
		return err
	}),
	onBarrierRig("store: ReopenTreeForRetro", func(t *testing.T, rig *barrierRig) {
		t.Helper()
		if _, err := rig.st.OpenTreeLifecycle(context.Background(), testpg.Project, "TEST-1", treelifecycle.AuthorityOperator); err != nil {
			t.Fatal(err)
		}
		if _, _, err := rig.st.ReserveOperatorTreeCleanup(context.Background(), testpg.Project, "TEST-1"); err != nil {
			t.Fatal(err)
		}
	}, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReopenTreeForRetro(ctx, testpg.Project, "TEST-1")
		return err
	}),
	onBarrierRig("store: ReserveWorkflowTreeCleanup", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReserveWorkflowTreeCleanup(ctx, testpg.Project, "TEST-1", 1)
		return err
	}),
	onBarrierRig("store: PodReleaseConfirmationNow", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.PodReleaseConfirmationNow(ctx, testpg.Project, "TEST-1", "pod-1")
		return err
	}),
	onBarrierRig("store: UsePodReleaseConfirmation", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.UsePodReleaseConfirmation(ctx, testpg.Project, "TEST-1", "pod-1", 1, store.PodReleaseIdleRelease, time.Now())
		return err
	}),
	onBarrierRig("store: EndNoReaderNoticeTx in its caller's transaction", nil, func(ctx context.Context, rig *barrierRig) error {
		return inRunnerStandIn(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderArchitect, 1, store.NoReaderDelivered, time.Now())
			return err
		})
	}),
	onBarrierRig("store: ReopenNoReaderNoticeTx in its caller's transaction", nil, func(ctx context.Context, rig *barrierRig) error {
		return inRunnerStandIn(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.ReopenNoReaderNoticeTx(ctx, tx, 1)
			return err
		})
	}),
	onBarrierRig("store: NoteConfirmedIssueReleaseTx in its caller's transaction", nil, func(ctx context.Context, rig *barrierRig) error {
		return inRunnerStandIn(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.NoteConfirmedIssueReleaseTx(ctx, tx, testpg.Project, "TEST-1", 1, store.PauseStopFence{Pod: "pod-1"})
			return err
		})
	}),
	onBarrierRig("store: the operator's tree open", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.OpenTreeLifecycle(ctx, testpg.Project, "TEST-1", treelifecycle.AuthorityOperator)
		return err
	}),
	onBarrierRig("store: ReserveOperatorTreeCleanup", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReserveOperatorTreeCleanup(ctx, testpg.Project, "TEST-1")
		return err
	}),
	onBarrierRig("store: CleanupReservedTree", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.st.CleanupReservedTree(ctx, testpg.Project, "TEST-1", 1, nil)
	}),
	{name: "daemon: the follow of Dispatch's resolution", prepare: followedResolution},
	onBarrierRig("daemon: the design-news queue", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.queueDesignNews(ctx, []string{"TEST-1"})
	}),
	onBarrierRig("daemon: the root narrowing", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, _, err := rig.w.rootTask(ctx, barrierClaim, supervise.Delivery{Kept: []byte(`{}`)})
		return err
	}),
	onOwner("daemon: the rename pass", renameWriteOwner),
	onOwner("daemon: the backfill's fill of the records' repositories", backfillOwner("fill")),
	onOwner("daemon: the backfill's naming of the records' repositories", backfillOwner("name")),
	onBarrierRig("boot: OpenUncountedRuns", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.openUncountedRuns(ctx)
	}),
	onBarrierRig("boot: RepairOpenChecks", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.repairOpenChecks(ctx)
	}),
	onBarrierRig("boot: the recovery of the late counts (recoverLateCounts)", withWorkflowEngine, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.recoverLateCounts(ctx, time.Minute)
	}),
	{name: "boot: the reconcile", prepare: reconciled},
}

// TestEveryTreeWriterTakesTheSharedBarrier holds the project barrier exclusive and calls each
// writer on a tree no other transaction holds: the writer's transaction waits behind the holder,
// so it takes part in the barrier whatever its tree key does. Its control, for each row, is the
// same writer with no barrier held, which returns at once; and a plain transaction, which takes
// no barrier, is answered as one that does not wait, so the check can fail.
func TestEveryTreeWriterTakesTheSharedBarrier(t *testing.T) {
	t.Parallel()
	t.Run("control: a plain transaction does not wait", func(t *testing.T) {
		t.Parallel()
		rig := newBarrierRig(t)
		plain := func(ctx context.Context) error {
			return inPlainTransaction(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1`)
				return err
			})
		}
		if testpg.WaitsBehindTheBarrier(t, rig.pool, plain) {
			t.Fatal("a plain transaction waited behind the barrier, so the check cannot tell a writer that skips it")
		}
	})
	for _, row := range writerRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			t.Run("with the barrier held", func(t *testing.T) {
				t.Parallel()
				pool, write := row.prepare(t)
				if !testpg.WaitsBehindTheBarrier(t, pool, write) {
					t.Errorf("%s did not wait behind the exclusive barrier", row.name)
				}
			})
			t.Run("control: with no barrier held", func(t *testing.T) {
				t.Parallel()
				_, control := row.prepare(t)
				if !testpg.ReturnsUnheld(t, control) {
					t.Errorf("%s did not return with no barrier held", row.name)
				}
			})
		})
	}
}
