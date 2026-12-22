package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const recoveryExternalAncestor = "OTHER-1"

// The override has a view of the parent above the recorded tree. Changing that
// parent's status changes the answer, without changing any local issue's status.
func partBRecoveryBacklog(root string, inBacklog *atomic.Bool) record.RecoveryStops {
	return record.RecoveryStops{Backlog: func(issue record.Issue) (bool, bool) {
		if issue.Key != root || issue.Parent == nil || *issue.Parent != recoveryExternalAncestor {
			return false, false
		}
		return inBacklog.Load(), true
	}}
}

func (r *ownRecoveryRig) putRecoveryParentAboveRoot(root record.Issue) {
	r.t.Helper()
	// Keep the external parent out of the local records. The stand-in supplies
	// its status only through the normal Part B inputs that the readers share.
	r.board.place(root.Key, root.DispatchStatus, recoveryExternalAncestor, true)
	tag, err := r.pool.Exec(r.ctx, `update issues set parent = $2 where key = $1 and tree = $1 and status = 'in_progress'`,
		root.Key, recoveryExternalAncestor)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("put %s above the open root %s: %v, rows %d", recoveryExternalAncestor, root.Key, err, tag.RowsAffected())
	}
}

// These cases need the daemon's Part B reader wiring and do not run in the base overlay.
func TestTheDaemonRunsItsOwnRecoveryPartBStops(t *testing.T) {
	t.Parallel()
	t.Run("an above-root ancestor is in backlog", func(t *testing.T) {
		t.Parallel()
		testLivePartBWorkerStop(t, false)
	})
	t.Run("a middle ancestor lost the legion label", func(t *testing.T) {
		t.Parallel()
		testLivePartBWorkerStop(t, true)
	})
	t.Run("admission skips a stall under a Part B stop", testPartBStoppedAdmission)
	t.Run("a Part B stop leaves only the provider notice receipt", testPartBStoppedProvider)
	t.Run("the executor spends a step blocked by a new Part B stop", testPartBStoppedExecutor)
}

func testLivePartBWorkerStop(t *testing.T, removedLabel bool) {
	t.Helper()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(940), phase.Admitted)
	middle := r.root(r.issue(941), phase.Admitted)
	middle.Tree, middle.Parent = root.Key, &root.Key
	child := r.root(r.issue(942), phase.Implementing)
	child.Tree, child.Parent = root.Key, &middle.Key
	architect := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	worker := r.running(child.Key, claim.RoleImplementer, supervise.StateIdle)
	const entry = 11
	worker.Tree, worker.GivenEntry, worker.ServedEntry = root.Key, entry, entry
	var stopped atomic.Bool
	if removedLabel {
		r.o.recoveryStops.Label = func(issue record.Issue) (bool, bool) {
			if issue.Key != middle.Key {
				return false, false
			}
			return stopped.Load() && !issue.HandedOver, true
		}
	} else {
		r.o.recoveryStops = partBRecoveryBacklog(root.Key, &stopped)
	}
	r.seed(root, architect)
	r.envoy.hold(architect.Token)
	putOutboxIssue(t, r.pool, r.records, middle)
	r.board.place(middle.Key, middle.DispatchStatus, root.Key, true)
	r.seed(child, worker)
	r.board.place(child.Key, child.DispatchStatus, middle.Key, true)
	active := seedEntryRun(t, r.pool, child.Key, worker.Role, record.RunEntry{Entry: entry, Task: "Work the implementation."}, r.clock.Now())
	r.boot()
	r.dialShim(pauseRigBootToken(worker.Token))
	if removedLabel {
		// Model the observed label removal without applying other effects of a
		// Dispatch edit that could end the run before the worker reports failure.
		r.board.place(middle.Key, middle.DispatchStatus, root.Key, false)
		tag, err := r.pool.Exec(r.ctx, `update issues set handed_over = false where key = $1 and handed_over`, middle.Key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove the middle issue's legion label: %v, rows %d", err, tag.RowsAffected())
		}
	} else {
		r.putRecoveryParentAboveRoot(root)
	}
	stopped.Store(true)
	before := r.stored(worker.Token)
	if before.Tree != root.Key || before.ServingGeneration != child.Generation || before.GivenEntry != entry || before.ServedEntry != entry ||
		before.TreeEpoch == 0 || before.Session != worker.Session || before.Generation != worker.Generation {
		t.Fatalf("original bound claim = %+v, want launch %d in %q serving %s generation %d entry %d",
			before, worker.Generation, worker.Session, root.Key, child.Generation, entry)
	}
	if n := r.count(`select count(*) from issues where tree = $1 and key in ($1, $2, $3) and status = 'in_progress'`, root.Key, middle.Key, child.Key); n != 3 {
		t.Fatalf("the local tree has %d open fixture issues, want the root, middle and child all open", n)
	}
	last := r.count(`select coalesce(max(id), 0) from outbox_written`)
	launches := len(r.rt.launchesOf(worker.Token))
	r.providerError(worker.Token, before.Generation, 1, 400)
	r.awaitEffect(child.Key, "fresh_session", "worker-died")
	rows := r.effects(child.Key)
	rows.want(t, "the stopped worker's failure", nil, []string{"notice/worker-died"})
	failed := r.stored(worker.Token)
	fact := intake.ClaimFailedOf(failed, r.supervisor().deps.Limits)
	if failed.State != supervise.StateFailed || failed.FailureCause != supervise.CauseProviderError ||
		fact.Run != child.Generation || fact.Entry != entry || fact.Launch != before.Generation {
		t.Fatalf("the persisted failed claim produced %+v in state %s; want provider_error at the original launch, run and entry", fact, failed.State)
	}
	notice := rows.notices[0]
	if notice.phase != string(phase.Implementing) || notice.cause != string(failed.FailureCause) || notice.detail != failed.Failure {
		t.Fatalf("worker-died = %+v, want the failed implementation's cause and detail", notice)
	}
	r.applyFact("supervise", "replay-worker-failure-under-part-b-stop", fact)
	r.effects(child.Key).want(t, "after replaying the same failed launch", nil, []string{"notice/worker-died"})
	r.noRecoveryMarks(worker.Token, "a failed worker under a Part B stop")
	r.sameSessionAndLaunches(before, launches, "a failed worker under a Part B stop")

	delivered := func() int {
		n := 0
		for _, p := range r.envoy.publishedTo(architect.Token) {
			if p.message == noticeSummary("worker-died", child.Key) {
				n++
			}
		}
		return n
	}
	r.awaitFinished(notice)
	r.eventually("the owning architect's worker-died notice", func() bool { return delivered() > 0 })
	if n := delivered(); n != 1 {
		t.Fatalf("owning architect received %d worker-died notices, want one", n)
	}
	wantPartBStoppedWorker(t, r, child, failed, active, last)
}

func wantPartBStoppedWorker(t *testing.T, r *ownRecoveryRig, child record.Issue, failed supervise.Claim, active record.Run, after int) {
	t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.RunOfEntry(ctx, tx, child.Key, child.Generation, failed.Token, failed.Role, active.Entry.Entry)
		if err != nil || !found || run.Ref != active.Ref || run.Mark != record.RunEnded {
			return fmt.Errorf("the exact failed run = %+v (found %t, %v), want ended run %v", run, found, err, active.Ref)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("worker-failed:%s:%d", failed.Token, failed.Generation)
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' = 'end_step' and fx #>> '{Workflow,Step,Claim}' = $3
		and fx #>> '{Workflow,Step,Task}' = $4 and (fx #>> '{Workflow,Step,Entry}')::bigint = $5
		and (fx #>> '{Workflow,Step,Generation}')::bigint = $6 and fx #>> '{Workflow,Step,Result}' = 'failed'
		and (fx #>> '{Workflow,Step,Place}')::bigint = $7
		and coalesce((fx #>> '{Workflow,Step,ReturnedTo}')::bigint, 0) = 0`,
		child.Key, key, string(failed.Token), active.Ref.Task().String(), active.Entry.Entry, child.Generation,
		active.Ref.Place().TaskPlace().Position); n != 1 {
		t.Fatalf("the workflow core recorded %d stopped ends for the exact failed run, want one", n)
	}
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2 and fx #>> '{Workflow,Kind}' in ('owe_task', 'owe_entry')`, child.Key, key); n != 0 {
		t.Fatalf("the workflow core queued %d retries for stopped work, want none", n)
	}
	if n := r.count(`select count(*) from outbox_written where issue in ($1, $2) and id > $3 and
		((kind = 'notice' and payload->>'kind' = 'held') or kind in ('issue_suspend', 'issue_release') or
		 (kind = 'supervise' and payload->>'op' in ('start', 'wake', 'suspend', 'idle_release', 'release', 'end_session')))`,
		child.Key, child.Tree, after); n != 0 {
		t.Fatalf("stopped work wrote %d start, wake, hold, suspension or release effects, want none", n)
	}
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and
		(state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')`, child.Key); n != 0 {
		t.Fatalf("stopped work wrote %d held or stopped tasks, want none", n)
	}
	if got := r.recordOf(child.Key); got == nil || got.Phase != phase.Implementing || got.Hold != nil {
		t.Fatalf("stopped work left issue %+v, want the open implementation with no hold", got)
	}
}

func testPartBStoppedAdmission(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(943), phase.Admitted)
	architect := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	const entry = 2
	architect.GivenEntry, architect.ServedEntry = entry, entry
	var stopped atomic.Bool
	r.o.recoveryStops = partBRecoveryBacklog(root.Key, &stopped)
	r.seed(root, architect)
	// The architect already took its current entry. Without the entry, boot
	// queues an ordinary start that can still reach the claim after it fails.
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: architect.Role, Claim: architect.Token,
			Entry: entry, EntryTask: "Take the tree up.", EntryRaisedAt: r.clock.Now()})
	}); err != nil {
		t.Fatalf("seed the work of the architect's entry: %v", err)
	}
	r.boot()
	r.dialShim(pauseRigBootToken(architect.Token))
	// The failure itself can run admission. Install the stop first so the
	// audit cannot see an eligible recovery from before the test's stop.
	r.putRecoveryParentAboveRoot(root)
	stopped.Store(true)
	r.effects(root.Key).want(t, "before the stopped architect fails", nil, nil)
	r.providerError(architect.Token, architect.Generation, 1, 400)
	r.awaitState(architect.Token, supervise.StateFailed, "the architect cannot be reached")
	r.arm(root.Key, record.ArchitectClaimUnreachable, "the stopped architect has a live stall")
	r.pass("architect-stall-under-part-b-stop")
	if steps := r.effects(root.Key).steps; len(steps) != 0 {
		t.Fatalf("admission queued recovery %+v under a Part B stop, want none", steps)
	}
	r.noRecoveryMarks(architect.Token, "admission under a Part B stop")
	stopped.Store(false)
	r.pass("architect-stall-after-part-b-stop-lifts")
	r.effects(root.Key).wantStep(t, "the same architect stall after the stop lifts", "fresh_session", "claim-unreachable", 1)
}

func testPartBStoppedProvider(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(944), phase.Implementing)
	worker := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
	var stopped atomic.Bool
	r.o.recoveryStops = partBRecoveryBacklog(root.Key, &stopped)
	r.seed(root, worker)
	r.boot()
	sh := r.dialShim(pauseRigBootToken(worker.Token))
	registerProjectController(t, r.pool, r.cfg.Project)
	r.putRecoveryParentAboveRoot(root)
	stopped.Store(true)
	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(worker.Token, worker.Generation, seq, 529)
	}
	r.awaitEffect(root.Key, "compact", "provider-errors")
	notices := []string{"notice/provider-errors", "controller_notice/provider-errors"}
	r.effects(root.Key).want(t, "provider errors under a Part B stop", nil, notices)
	told := r.wantProviderReceipt(worker.Token)

	stopped.Store(false)
	r.providerError(worker.Token, worker.Generation, 7, 529)
	r.eventually("the provider compaction after the Part B stop lifts", func() bool { return len(r.effects(root.Key).steps) != 0 })
	rows := r.effects(root.Key)
	rows.want(t, "provider errors after the Part B stop lifts", []string{"compact"}, notices)
	step := rows.steps[0]
	step.wantRef(t, "the step after the Part B stop lifts", "provider-errors", 1)
	r.answerCompaction(sh, step, true)
	r.wantMark(worker.Token, "provider-errors", 1, "compact", "ran")
	var kept time.Time
	if err := r.pool.QueryRow(r.ctx, `select told_at from recoveries where claim = $1 and recovery = 'provider-errors'`,
		string(worker.Token)).Scan(&kept); err != nil || !kept.Equal(told) {
		t.Fatalf("receipt after compaction = %v (%v), want the old receipt %v", kept, err, told)
	}
}

func testPartBStoppedExecutor(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(945), phase.Implementing)
	worker := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
	const entry = 11
	worker.GivenEntry, worker.ServedEntry = entry, entry
	var stopped atomic.Bool
	var refusals ownRecoveryRefusals
	r.o.recoveryStops = partBRecoveryBacklog(root.Key, &stopped)
	r.o.outboxAttached = refusals.attach
	r.seed(root, worker)
	active := seedEntryRun(t, r.pool, root.Key, worker.Role, record.RunEntry{Entry: entry, Task: "Work the implementation."}, r.clock.Now())
	r.boot()
	r.dialShim(pauseRigBootToken(worker.Token))
	registerProjectController(t, r.pool, r.cfg.Project)
	r.putRecoveryParentAboveRoot(root)
	r.providerError(worker.Token, worker.Generation, 1, 400)
	r.awaitEffect(root.Key, "fresh_session", "worker-died")
	row := r.effects(root.Key).wantStep(t, "before the executor's Part B stop", "fresh_session", "failed-worker", 1)
	failed := r.stored(worker.Token)
	launches := len(r.rt.launchesOf(worker.Token))
	stopped.Store(true)
	r.makeRecoveryDue(row)
	r.eventually("the executor to finish the stopped row without acting", func() bool {
		return r.count(`select count(*) from outbox where id = $1`, row.id) == 0 ||
			r.count(`select count(*) from recoveries where claim = $1 and recovery = 'failed-worker' and acting_launch <> 0`,
				string(worker.Token)) != 0
	})
	if n := r.count(`select count(*) from outbox where id = $1`, row.id); n != 0 {
		t.Fatalf("the executor acted on a stopped step instead of settling row %d", row.id)
	}
	mark := r.wantMark(worker.Token, "failed-worker", 1, "fresh_session", "spent")
	if !strings.Contains(mark.refusal, "stopped by backlog") || refusals.seen.Load() != 0 {
		t.Fatalf("executor settlement: refusal %q and %d RecoveryRefused facts; want a guard refusal and no fact", mark.refusal, refusals.seen.Load())
	}
	r.effects(root.Key).want(t, "the executor's guard spend", []string{"fresh_session"}, nil)
	r.sameSessionAndLaunches(failed, launches, "the executor's guard spend")
	if n := r.count(`select count(*) from recoveries where claim = $1 and recovery = 'failed-worker' and acting_launch = 0 and told_at is null`,
		string(worker.Token)); n != 1 {
		t.Fatal("the executor's guard spend recorded an act or a sent notice")
	}
	if n := r.count(`select count(*) from core_events where core = 'workflow' and subject = $1 and key = $2`,
		root.Key, fmt.Sprintf("worker-failed:%s:%d", worker.Token, failed.Generation)); n != 0 {
		t.Fatalf("the executor's guard wrote %d worker failure decisions, want none", n)
	}
	if got := roleEntryRun(t, r.pool, root.Key, worker.Role); got.Ref != active.Ref || got.Mark != record.RunOpen {
		t.Fatalf("the executor's guard changed the failed worker's open run: %+v", got)
	}
}
