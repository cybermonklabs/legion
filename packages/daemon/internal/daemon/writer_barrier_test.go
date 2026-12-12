package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// barrierRig is one cloned database whose pool's transactions take testpg.Project's barrier, with
// the outbox and the workflow runtime the writer rows call, each built from that pool alone. A
// writer that takes the barrier waits on it before it runs a statement of its body, so the rows
// need no state beyond what each writer reads before its transaction.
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

// running runs write on a goroutine of its own and answers its result, a panic answered as an
// error: a writer whose body reads state the rig lacks may panic once it runs, after the barrier.
func running(ctx context.Context, rig *barrierRig, write func(context.Context, *barrierRig) error) <-chan error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("panic: %v", p)
			}
		}()
		done <- write(ctx, rig)
	}()
	return done
}

// waitsBehindTheBarrier holds testpg.Project's barrier exclusive in a transaction of its own, runs
// write, and answers whether write's transaction waited behind that transaction's backend
// (pg_blocking_pids). Once it saw the wait it ends write's context, so write's transaction ends at
// its wait and runs nothing of its body, and then lets the barrier go.
func waitsBehindTheBarrier(t *testing.T, rig *barrierRig, write func(context.Context, *barrierRig) error) bool {
	t.Helper()
	ctx := context.Background()
	holder, err := rig.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select legion_take_exclusive($1)`, testpg.Project); err != nil {
		t.Fatalf("hold the barrier exclusive: %v", err)
	}
	var pid int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	writing, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	done := running(writing, rig, write)
	waited := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !waited; time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-done:
			t.Logf("the writer returned while the barrier was held: %v", err)
			return false
		default:
		}
		if err := rig.pool.QueryRow(ctx, `select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&waited); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the writer did not return once its context ended")
	}
	return waited
}

// returnsUnheld runs write with no barrier held and answers whether it returned within the bound,
// whatever it answered: the control that the wait waitsBehindTheBarrier saw was the barrier's.
func returnsUnheld(t *testing.T, rig *barrierRig, write func(context.Context, *barrierRig) error) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	select {
	case <-running(ctx, rig, write):
		return true
	case <-time.After(10 * time.Second):
		return false
	}
}

// inPlainTransaction runs write in a plain transaction of rig's pool: the shape of a *Tx helper's
// caller, whose take of the barrier (treelock.Ensure) is the helper's own.
func inPlainTransaction(ctx context.Context, rig *barrierRig, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), rig.pool, write)
}

var barrierClaim = supervise.Claim{Token: claim.Token("barrier-claim"), Project: testpg.Project, Tree: "TEST-1", Issue: "TEST-1",
	Role: claim.RoleImplementer, Generation: 1, TreeEpoch: 1}

// writerRows is one row per writer that takes the barrier, by the categories of R3, each called on
// a tree no other transaction holds.
var writerRows = []struct {
	name  string
	setup func(t *testing.T, rig *barrierRig)
	write func(ctx context.Context, rig *barrierRig) error
}{
	{name: "intake handler: a GitHub checks fact", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "github", "barrier-checks", intake.PullRequestChecks{})
		return err
	}},
	{name: "API route: a handoff completion", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "api", "barrier-handoff", intake.HandoffComplete{})
		return err
	}},
	{name: "supervise loop: a ClaimFailed", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "supervise", "barrier-failed", intake.ClaimFailed{})
		return err
	}},
	{name: "supervise loop: AdmitClaim", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.AdmitClaim(ctx, barrierClaim)
		return err
	}},
	{name: "supervise loop: the start authorization", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.st.CheckLaunch(ctx, barrierClaim)
	}},
	{name: "timer: the backstop pass's PodBackstopDue", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "backstop", "barrier-backstop", intake.PodBackstopDue{})
		return err
	}},
	{name: "timer: the owed-pass timer's OwedPass", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "owed-pass", "barrier-owed", intake.OwedPass{})
		return err
	}},
	{name: "outbox lane: endMergeForwardAsk", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.endMergeForwardAsk(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, record.MergeForwardMessage{}, "barrier-token", false, 0, nil)
	}},
	{name: "outbox lane: dropHandover", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.dropHandover(ctx, "TEST-1", record.StatusWrite{})
	}},
	{name: "outbox lane: writeSettlement", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.writeSettlement(ctx, "TEST-1", 1, func(context.Context, pgx.Tx) error { return nil })
	}},
	{name: "outbox lane: settleNews", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.settleNews(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, "TEST-1")
	}},
	{name: "outbox lane: noReaderNoticeDelivered", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.noReaderNoticeDelivered(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, record.Notice{Kind: record.WorkspaceNoReaderNotice}, "barrier-mark")
	}},
	{name: "outbox lane: writeJoinConflicts", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.writeJoinConflicts(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, record.PlanTask{Issue: "TEST-1"}, nil)
	}},
	{name: "repository cache: refreshLive", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.w.refreshLive(ctx)
	}},
	{name: "store: ReleaseIdleIssue's write", write: func(ctx context.Context, rig *barrierRig) error {
		return inPlainTransaction(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := rig.st.ReleaseIdleIssueTx(ctx, tx, testpg.Project, "TEST-1", func(pods.IdleView) (store.IdleReleaseMark, error) {
				return store.IdleReleaseMark{}, nil
			})
			return err
		})
	}},
	{name: "store: declinePodDelete", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.DeclinePodReplacement(ctx, testpg.Project, "TEST-1", store.IdleReleaseDecline{At: time.Now(), Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork})
		return err
	}},
	{name: "store: the issue release", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.IssueRelease(ctx, testpg.Project, store.IssueReleased{Issue: "TEST-1", Tree: "TEST-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1},
			func(string) bool { return false })
		return err
	}},
	{name: "store: the suspend", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.IssueSuspension(ctx, testpg.Project, store.IssueClose{Issue: "TEST-1", Tree: "TEST-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1},
			func(string) bool { return false })
		return err
	}},
	{name: "store: Pause", write: func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.Pause(ctx, store.PauseRequest{Project: testpg.Project, By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "barrier row",
			At: time.Now(), StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) { return store.PauseRow{}, nil }})
		return err
	}},
	{name: "store: cancelIssueRelease", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.CancelIssueRelease(ctx, testpg.Project, "TEST-1",
			func(claim.Token, claim.Role, store.IssueRun, store.DroppedWake) (store.IdleReleaseRow, error) {
				return store.IdleReleaseRow{}, nil
			},
			func(string) bool { return false }, store.ReleaseCancelPause{At: time.Now()})
		return err
	}},
	{name: "store: ReopenTreeForRetro", setup: func(t *testing.T, rig *barrierRig) {
		t.Helper()
		if _, err := rig.st.OpenTreeLifecycle(context.Background(), testpg.Project, "TEST-1", treelifecycle.AuthorityOperator); err != nil {
			t.Fatal(err)
		}
		if _, _, err := rig.st.ReserveOperatorTreeCleanup(context.Background(), testpg.Project, "TEST-1"); err != nil {
			t.Fatal(err)
		}
	}, write: func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReopenTreeForRetro(ctx, testpg.Project, "TEST-1")
		return err
	}},
	{name: "store: ReserveWorkflowTreeCleanup", write: func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReserveWorkflowTreeCleanup(ctx, testpg.Project, "TEST-1", 1)
		return err
	}},
	{name: "store: ConfirmPodRelease", write: func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ConfirmPodRelease(ctx, testpg.Project, store.PodReleaseRequest{Issue: "TEST-1", PodUID: "pod-1",
			By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "barrier row"})
		return err
	}},
	{name: "store: PodReleaseConfirmationNow", write: func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.PodReleaseConfirmationNow(ctx, testpg.Project, "TEST-1", "pod-1")
		return err
	}},
	{name: "store: UsePodReleaseConfirmation", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.UsePodReleaseConfirmation(ctx, testpg.Project, "TEST-1", "pod-1", 1, store.PodReleaseIdleRelease, time.Now())
		return err
	}},
	{name: "store: EndNoReaderNoticeTx", write: func(ctx context.Context, rig *barrierRig) error {
		return inPlainTransaction(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderArchitect, 1, store.NoReaderDelivered, time.Now())
			return err
		})
	}},
	{name: "store: ReopenNoReaderNoticeTx", write: func(ctx context.Context, rig *barrierRig) error {
		return inPlainTransaction(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.ReopenNoReaderNoticeTx(ctx, tx, 1)
			return err
		})
	}},
	{name: "store: the operator's tree open", write: func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.OpenTreeLifecycle(ctx, testpg.Project, "TEST-1", treelifecycle.AuthorityOperator)
		return err
	}},
	{name: "store: ReserveOperatorTreeCleanup", write: func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReserveOperatorTreeCleanup(ctx, testpg.Project, "TEST-1")
		return err
	}},
	{name: "store: CleanupReservedTree", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.st.CleanupReservedTree(ctx, testpg.Project, "TEST-1", 1, nil)
	}},
	{name: "daemon: the design-news queue", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.w.queueDesignNews(ctx, []string{"TEST-1"})
	}},
	{name: "daemon: the root narrowing", write: func(ctx context.Context, rig *barrierRig) error {
		_, _, _, err := rig.w.rootTask(ctx, barrierClaim, supervise.Delivery{Kept: []byte(`{}`)})
		return err
	}},
	{name: "boot: OpenUncountedRuns", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.w.openUncountedRuns(ctx)
	}},
	{name: "boot: RepairOpenChecks", write: func(ctx context.Context, rig *barrierRig) error {
		return rig.w.repairOpenChecks(ctx)
	}},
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
		plain := func(ctx context.Context, rig *barrierRig) error {
			return inPlainTransaction(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1`)
				return err
			})
		}
		if waitsBehindTheBarrier(t, rig, plain) {
			t.Fatal("a plain transaction waited behind the barrier, so the check cannot tell a writer that skips it")
		}
	})
	for _, row := range writerRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newBarrierRig(t)
			if row.setup != nil {
				row.setup(t, rig)
			}
			if !waitsBehindTheBarrier(t, rig, row.write) {
				t.Errorf("%s did not wait behind the exclusive barrier", row.name)
			}
			control := newBarrierRig(t)
			if row.setup != nil {
				row.setup(t, control)
			}
			if !returnsUnheld(t, control, row.write) {
				t.Errorf("control: %s did not return with no barrier held", row.name)
			}
		})
	}
}
