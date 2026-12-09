package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The daemon's paths of the owner's retro after a close: such a retro is told only as an
// owner-step, with the retro's task id, its place and its
// run's count of starts, through every path that tells an owner's step, past each one's reading of
// an issue out of the workflow, and a start of the kept owner only launches its claim. Each rig
// runs the plan `tester`, whose retro is the owner's (record.PlaceWorker), a plan this release
// takes (api's TestEachPlanOfOneTaskTheOwnerWritesIsTaken). The rig seeds the run standing at its
// retro rather than walking it there from register_plan's give, so it writes, through the store's
// plan writer (record.Store.PutPlan), the plan rows of a run of that plan, which the issue's seed
// then places at its retro (seedIssueAt), as B7's acceptance rig seeds a plan before its issue
// (acceptanceRig.seedPlan).

// retroOwnerRetro is the run of the retro of every rig below: the retro of task a, place 0, run 1.
var retroOwnerRetro = record.NoticeStep{Task: "a", Kind: record.PlaceRetro, Place: 0, Starts: 1}

// newRetroOwnerRig is the owner's rig (acceptanceRig) of the issue whose retro the owner does: the
// child LEGION-209 under a root in implementing where child is true, else the root LEGION-208,
// standing in its retro on the plan `tester` at generation 1, its retro's run open since an hour
// before quiet under the owner's claim, and that retro's owner-step published to the owner's
// session ses-owner, which no turn heard, its notice ended at quiet (record.Store.MarkOwnerStepTold,
// MarkOwnerStepEnded, the writes of a publish and of its row's finish). The owner's claim is in
// state (suspended by by), its last step an hour before quiet.
func newRetroOwnerRig(t *testing.T, child bool, quiet time.Time, state supervise.ClaimState, by supervise.SuspendSource) *acceptanceRig {
	t.Helper()
	var issues []record.Issue
	issue := ownerRoot(phase.Retro, "in_progress")
	if child {
		issues = append(issues, ownerRoot(phase.Implementing, "in_progress"))
		issue = ownerChild()
		issue.Phase, issue.Status = phase.Retro, "in_progress"
	}
	issues = append(issues, issue)
	base := newOwnerBase(t)
	r := &acceptanceRig{ownerBase: base, issue: issue, token: mustClaimToken(t, issue.Key, claim.RoleArchitect), task: "a"}
	v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: r.token, GivenAt: quiet.Add(-3 * time.Hour)}
	task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Check the widget.", State: record.TaskWaiting}
	steps := []record.PlanStep{{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: "tester", Type: planwords.BuiltinRoles()["tester"].Type}}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
	for _, seeded := range issues {
		putOutboxIssue(t, r.pool, r.records, seeded)
	}
	r.st = outboxTreeStore(t, r.pool, "LEGION-208")
	retroStarted := quiet.Add(-time.Hour)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, issue.Key, 1, issue.Tree, quiet.Add(-3*time.Hour)); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, issue.Key, 1, issue.Tree, retroStarted); err != nil {
			return err
		}
		run, found, err := r.records.LatestRun(ctx, tx, issue.Key, retroOwnerRetro.StepPlace())
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen || run.Ref.Starts() != retroOwnerRetro.Starts || run.Claim != r.token {
			return fmt.Errorf("the seed left the retro's run %+v (found %t), want run 1 open under %s", run, found, r.token)
		}
		ref := run.Ref
		if _, err := tx.Exec(ctx, `update step_starts set started_at = $7, record = jsonb_set(record, '{started_at}', to_jsonb($7::timestamptz))
			where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
			ref.Issue(), int64(ref.Generation()), ref.Task().String(), ref.Kind(), ref.Position(), ref.Starts(), retroStarted); err != nil {
			return err
		}
		if err := r.records.MarkOwnerStepTold(ctx, tx, ref, record.OwnerTold{Launch: 1, Session: "ses-owner"}); err != nil {
			return err
		}
		return r.records.MarkOwnerStepEnded(ctx, tx, ref, quiet)
	}); err != nil {
		t.Fatalf("seed the run of %s: %v", issue.Key, err)
	}
	putOwnerClaim(t, r.st, r.token, issue.Tree, issue.Key, state, by, "ses-owner")
	r.exec(`update claims set step_at = $1 where token = $2`, quiet.Add(-time.Hour), string(r.token))
	r.issue = r.stored()
	return r
}

// stored is the rig's issue as the store reads it now, its running role among it.
func (r *acceptanceRig) stored() record.Issue {
	r.t.Helper()
	var issue *record.Issue
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, r.issue.Key)
		return err
	}); err != nil || issue == nil {
		r.t.Fatalf("read %s: %v", r.issue.Key, err)
	}
	return *issue
}

// closeInRetro is the close of the rig's issue at the moment at with its owner's retro told, as
// the engine's close leaves it (workflow's retroAtClose: a retro running, its owner-step told): the
// issue done, a root lingering, and the retro after the close open on run 1, its agent the owner's
// claim the close kept, bound a day after the retro's run started.
func (r *acceptanceRig) closeInRetro(at time.Time) {
	r.t.Helper()
	closed := r.stored()
	closed.Phase, closed.Status = phase.Done, "done"
	if claim.IsTreeRoot(closed.Key, closed.Tree) {
		until := at.Add(time.Hour)
		closed.LingerUntil = &until
	}
	var started time.Time
	if err := r.pool.QueryRow(r.ctx, `select started_at from step_starts where issue = $1 and kind = 'retro'`, closed.Key).Scan(&started); err != nil {
		r.t.Fatalf("read the start of %s's retro: %v", closed.Key, err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, closed); err != nil {
			return err
		}
		return r.records.OpenRetroAfterClose(ctx, tx, closed.Key, 1, closed.Tree, at, started.Add(workflow.RetroAfterCloseBound), r.token, 0)
	}); err != nil {
		r.t.Fatalf("close %s with its retro open: %v", closed.Key, err)
	}
	r.issue = r.stored()
}

// toldRetro fails unless the outbox holds exactly told owner-steps of the rig's issue, each of them
// of the retro's run (retroOwnerRetro), and answers them.
func (r *acceptanceRig) toldRetro(told int) []record.Notice {
	r.t.Helper()
	notices := noticesOfKind(r.t, r.pool, r.issue.Key, record.OwnerStepNotice)
	if len(notices) != told {
		r.t.Fatalf("the outbox holds %d owner-steps of %s, want %d: %+v", len(notices), r.issue.Key, told, notices)
	}
	for _, notice := range notices {
		if notice.OwnerStep == nil || *notice.OwnerStep != retroOwnerRetro || notice.Phase != phase.Retro {
			r.t.Fatalf("an owner-step of %s tells %+v in %s, want the retro's run %+v", r.issue.Key, notice.OwnerStep, notice.Phase, retroOwnerRetro)
		}
	}
	return notices
}

// reportFrom applies the owner's rated report of the retro after the close as the route
// complete_step builds it from the owner-step told (api's ownersRetroReport: step 0, the task and
// the run the notice names, on the run whose retro is open, OwnerRun) at the moment at, and fails
// unless it ends that retro passed by the report.
func (r *acceptanceRig) reportFrom(told record.Notice, at time.Time) {
	r.t.Helper()
	var open *record.RunRetro
	var run record.Run
	var found bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if open, err = r.records.OpenRetroOfIssue(ctx, tx, r.issue.Key); err != nil {
			return err
		}
		run, found, err = r.records.LatestRun(ctx, tx, r.issue.Key, told.OwnerStep.StepPlace())
		return err
	}); err != nil || open == nil {
		r.t.Fatalf("read the open retro of %s = %+v: %v", r.issue.Key, open, err)
	}
	if !found || run.Mark != record.RunOpen || run.Ref.Starts() != told.OwnerStep.Starts {
		r.t.Fatalf("the owner-step names run %d of %+v, and the latest run is %+v (found %t): the report built from it names no open run",
			told.OwnerStep.Starts, told.OwnerStep.StepPlace(), run, found)
	}
	if result, err := intake.ApplyFact(r.ctx, r.pool, "api", fmt.Sprintf("retro-after-close:%s:%d", r.issue.Key, open.Generation),
		intake.RetroReport{Issue: r.issue.Key, Claim: r.token, Generation: open.Generation, OwnerRun: run.Ref,
			PlanRating: record.PlanRating{Rating: 4, Reason: "The plan fit the work."}},
		ownerEngine(r.t, r.st, r.records, at)); err != nil || result.Refusal != nil {
		r.t.Fatalf("the owner's rated report of %s's retro after its close = %+v, %v; want it taken", r.issue.Key, result.Refusal, err)
	}
	var outcome, endedBy string
	if err := r.pool.QueryRow(r.ctx, `select coalesce(outcome, ''), coalesce(ended_by, '') from run_retros where issue = $1 and generation = $2`,
		r.issue.Key, int64(open.Generation)).Scan(&outcome, &endedBy); err != nil || outcome != string(record.RetroOutcomePassed) || endedBy != string(record.RetroEndReport) {
		r.t.Fatalf("the run_retros row of %s after the owner's report ended %q by %q (%v), want passed by the report", r.issue.Key, outcome, endedBy, err)
	}
}

// retroWakes fails unless the outbox holds exactly wakes starts of the owner's claim a backstop's
// wake queued, each of them the start of the retro after the close of run 1 with no task, which
// only launches the claim: the retro is told as an owner-step, never as a start's task.
func (r *acceptanceRig) retroWakes(wakes int) {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'architect' and payload->>'wakeKind' = 'backstop' order by id`, r.issue.Key)
	if err != nil {
		r.t.Fatalf("read the wakes of %s's owner: %v", r.issue.Key, err)
	}
	defer rows.Close()
	var got []record.SuperviseRequest
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			r.t.Fatalf("read a wake of %s's owner: %v", r.issue.Key, err)
		}
		var start record.SuperviseRequest
		if err := json.Unmarshal(payload, &start); err != nil {
			r.t.Fatalf("decode a wake of %s's owner: %v", r.issue.Key, err)
		}
		got = append(got, start)
	}
	if len(got) != wakes {
		r.t.Fatalf("the outbox holds %d wakes of %s's owner, want %d: %+v", len(got), r.issue.Key, wakes, got)
	}
	for _, start := range got {
		// A row of a role's own claim names none (record.SuperviseClaimNamed), so the claim it
		// wakes is read as its reader reads it.
		woken, err := start.ClaimOf("legion", r.issue.Key)
		if err != nil || start.RetroRun != 1 || start.Task != "" || woken != r.token {
			r.t.Fatalf("a wake of %s's owner = %+v (%v), want the start of the retro after the close of run 1 of the owner's claim, with no task", r.issue.Key, start, err)
		}
	}
}

// An owner's retro whose owner-step was published to session ses-owner, and heard by no turn,
// before its issue's close is told again after the close, past each path's reading of an issue out
// of the workflow, as one owner-step of the retro's task id, its place and its run's count of
// starts, and the owner's rated report built from its fields is taken on the done issue. Each row
// runs for a child and for a root on the plan `tester`:
//
//  1. the owner's claim launches session B, and its ready queues exactly one owner-step past
//     claimReady's early return;
//  2. the owner stays idle in session ses-owner: the real sweep before the bound queues nothing,
//     and the first pass after it queues exactly one;
//  3. the owner's pod is released after the close: the release arms the owner's backstop, a fire
//     before the bound tells nothing, and the first fire after it wakes the kept claim, by a start
//     of the retro that carries no task, and queues exactly one;
//  4. the owner's pod is released before the close, the issue closes and another role's
//     issue_close is processed, and the backstop stays: its first fire past the bound wakes the
//     kept claim and queues exactly one.
//
// The controls: owedOwnersStep answering nothing for an issue out of the workflow (every row
// fails); claimReady that returns for an issue out of the workflow before it (row 1); armBackstops
// arming nothing for an issue whose phase no role works (row 3); and forgetIdleRelease dropping
// every backstop of the issue (row 4).
func TestAnOwnersRetroToldBeforeTheCloseIsToldAgainAfterIt(t *testing.T) {
	t.Parallel()
	quiet := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	before, after := quiet.Add(ownerBound/2), quiet.Add(ownerBound+time.Minute)
	for _, child := range []bool{true, false} {
		tree := "a root"
		if child {
			tree = "a child"
		}
		t.Run("1 a new session of the owner, "+tree, func(t *testing.T) {
			t.Parallel()
			r := newRetroOwnerRig(t, child, quiet, supervise.StateIdle, "")
			r.closeInRetro(quiet.Add(time.Minute))
			r.toldRetro(0)
			r.exec(`update claims set session = 'ses-B' where token = $1`, string(r.token))
			if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", "ready-2", intake.ClaimReady{Issue: r.issue.Key, Role: claim.RoleArchitect, Launch: 2},
				ownerEngine(t, r.st, r.records, before)); err != nil {
				t.Fatalf("apply the owner's ready: %v", err)
			}
			r.reportFrom(r.toldRetro(1)[0], before)
		})
		t.Run("2 a silent owner, "+tree, func(t *testing.T) {
			t.Parallel()
			r := newRetroOwnerRig(t, child, quiet, supervise.StateIdle, "")
			r.closeInRetro(quiet.Add(time.Minute))
			r.sweep(before, quiet.Add(-time.Hour))
			r.toldRetro(0)
			r.sweep(after, quiet.Add(-time.Hour))
			r.reportFrom(r.toldRetro(1)[0], after)
		})
		t.Run("3 a pod released after the close, "+tree, func(t *testing.T) {
			t.Parallel()
			r := newRetroOwnerRig(t, child, quiet, supervise.StateSuspended, supervise.SuspendedByReleased)
			r.closeInRetro(quiet.Add(time.Minute))
			r.release()
			if open := r.backstops(); len(open) != 1 {
				t.Fatalf("the release after the close armed the owner's backstops %v, want one", open)
			}
			r.fire(before)
			r.toldRetro(0)
			r.retroWakes(0)
			r.fire(after)
			r.retroWakes(1)
			r.reportFrom(r.toldRetro(1)[0], after)
		})
		t.Run("4 a pod released before the close, "+tree, func(t *testing.T) {
			t.Parallel()
			r := newRetroOwnerRig(t, child, quiet, supervise.StateSuspended, supervise.SuspendedByReleased)
			r.release()
			if open := r.backstops(); len(open) != 1 {
				t.Fatalf("the release in the retro armed the owner's backstops %v, want one", open)
			}
			r.closeInRetro(quiet.Add(time.Minute))
			runner := &outbox{pool: r.pool, records: r.records, project: "legion", dispatchProject: "LEGION", trees: r.st, log: quietLogger(), now: time.Now}
			runner.forgetIdleRelease(r.ctx, r.issue.Key)
			if open := r.backstops(); len(open) != 1 {
				t.Fatalf("another role's issue_close left the owner's backstops %v, want the one the release armed", open)
			}
			r.fire(after)
			r.retroWakes(1)
			r.reportFrom(r.toldRetro(1)[0], after)
		})
	}
}
