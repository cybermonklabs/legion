package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The retro after a close (dispatch://INFRA-5602). An issue Legion started whose last run had no
// retro gets that retro after its close, as a merged issue gets its production check after its
// merge: the close keeps the retro's agent and its session, starts its step row, and hands it a
// task with no phase, fenced on the run's record (record.RunRetro) rather than on the issue's
// phase, since a closed issue stands in none. Every close of an issue runs through leave, which
// asks retroAtClose once and opens the retro with openRetroAfterClose. The retro ends by its
// report (retroReported), at its bound (retroBoundEnded) or at a todo that takes the issue into a
// new run (EndOpenRetro), and every one of the three ends takes one path (finishRetroAfterClose):
// what the retro kept of its issue stops there while the issue is still out of the workflow, and
// never at a todo, whose claims and pod are the new run's; and what the tree the retro ran in kept
// for its retros stops as that tree's own state says (stopTreeAfterRetro), the tree read from the
// ended row rather than from the issue. So a root's own todo, which takes its tree back into the
// workflow before it ends the root's retro (admit's readmit), stops nothing of that tree, while a
// child's todo under a tree that lingers or is past its linger, which re-admits the child into a
// tree of its own, stops the tree it left as a report would.

// RetroAfterCloseBound is how long the retro Legion runs after an issue's close may wait for its
// report: 24 hours from the start of the retro's step row, and never sooner. At the bound the
// retro ends as stopped with no rating, its claim is closed, and a later completion is refused
// with the reason (record.RetroEndBound). It is well past the longest retro measured when the
// bound was chosen. The tree's linger does not wait for it: the linger's end applies at its
// deadline and leaves the claims and the workspace of the retro's issue to the end of the tree's
// last open retro (lingerExpired, closeTreeAfterRetros).
const RetroAfterCloseBound = 24 * time.Hour

// LingerEventID is the event id a tree's linger expiry is applied under, with source "outbox"
// (intake.LingerExpired, the linger_close row of root at generation): applied once, it closes the
// tree, and the store keeps the id as processed. The end of the last retro after a close of a tree
// past its linger reads it (closeTreeAfterRetros): a tree whose expiry already applied is owed the
// close of what that expiry left, which a second linger_close row under the same id would never
// apply, so that close goes under an event of its own (LingerAfterRetrosEventID).
func LingerEventID(root string, generation uint64) string {
	return fmt.Sprintf("linger:%s:%d", root, generation)
}

// LingerAfterRetrosEventID is the event id of the hour after the end of a tree's last retro after a
// close, at ended, coming due (intake.LingerExpired with RetrosEnded): in a tree whose linger still
// runs, the stop of the root architect a retro's wake brought back (suspendAfterRetros), and in a
// tree past its linger, the close that tree owes (closeAfterRetros). It is one for each such end,
// so a tree that a later retro reopened is stopped or closed again by the next end. It is never the
// linger's own event (LingerEventID): a stop applied while the linger runs leaves the linger's end
// to apply at its deadline, and closeTreeAfterRetros still reads that end as still to come.
func LingerAfterRetrosEventID(root string, generation uint64, ended time.Time) string {
	return fmt.Sprintf("%s:retros-ended:%s", LingerEventID(root, generation), ended.UTC().Format(time.RFC3339Nano))
}

// retroAgentRole is the role whose agent does issue's retro after its close: the one place that
// chooses it, so the close, the start and the claim the close keeps all name the same agent. It is
// the role that works the retro phase (phase.RoleFor), the implementer.
func (e *Engine) retroAgentRole(issue record.Issue) claim.Role {
	return phase.RoleFor(phase.Retro)
}

// retroCloseKind is what a close owes the retro of the issue's newest run (retroAtClose).
type retroCloseKind int

const (
	// retroCloseNone: nothing. The issue never started, its newest run had a retro row before the
	// close, or the close is no done.
	retroCloseNone retroCloseKind = iota
	// retroCloseOwed: the newest run started and no retro of it ever started; the close starts
	// it.
	retroCloseOwed
	// retroCloseRunning: the issue stands in its retro, delivered to its agent, which keeps its
	// turn, its step row and its claim.
	retroCloseRunning
	// retroCloseQueued: the issue stands in its retro whose start is queued and not delivered, or
	// whose agent the work hold stopped (retroAgentHeld); the task goes out with no phase on the
	// step row the move into retro started.
	retroCloseQueued
)

// retroClosePlan is what a close does for the retro of the issue's run: kind, the run (its
// generation), the role and the claim token of the retro's agent (retroAgentRole), the phase
// entry of a retro running at the close (0 for every other kind), and when the retro's step row
// started, for a retro already running or queued (the bound counts from it).
type retroClosePlan struct {
	kind       retroCloseKind
	run        uint64
	role       claim.Role
	agent      claim.Token
	entry      int64
	retroStart time.Time
}

// handsTask is whether the close hands the retro's agent the task of the retro plan names: a retro
// owed, or one whose start was queued and not delivered. A running retro's turn goes on.
func (p retroClosePlan) handsTask() bool {
	return p.kind == retroCloseOwed || p.kind == retroCloseQueued
}

// retroAtClose is the one answer to whether the close of issue at status owes the retro of its
// newest run, read before the close writes the issue done, so an issue standing in its retro is
// still read there. Only a done owes one, so a move to backlog, icebox or triage starts nothing
// and the later done does. An issue whose key is no issue key records no steps, and one with no
// row in run_retros never started. The newest run that started owes its retro unless a retro row
// of it started before the close, of any result: one that passed, one that moved the work back,
// one stopped, and a retro after an earlier close of the same run, whether it ended or is still
// open. An issue in its retro (not held for its children, whose retro has not started) has that
// retro, and the close keeps it rather than owing another: running, or queued and not yet
// delivered, as a start of the agent queued for the retro phase's work says (queuedStartActs: a
// start queued for news alone brings it none). A retro whose agent the work hold stopped
// (retroAgentHeld) is read as queued: its turn does not go on, and the hold holds no work of an
// issue out of the workflow, so the close hands it its task, whose start ends the hold
// (internal/daemon's startOfAHeldClaim). Its bound counts from the start of the retro's row
// that runs now, which, in a run whose work went back from an earlier retro, is later than the
// run's first retro start.
func (e *Engine) retroAtClose(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) (retroClosePlan, error) {
	if status != record.DoneStatus || !recordsSteps(issue) {
		return retroClosePlan{}, nil
	}
	newest, err := e.store.NewestRunRetro(ctx, tx, issue.Key)
	if err != nil || newest == nil {
		return retroClosePlan{}, err
	}
	role := e.retroAgentRole(issue)
	// The retro's agent is the claim of the worker on its role's step (record.WorkerClaim), the
	// claim the close spares and the retro's row records, as retroHoldsRole reads it.
	agent, err := e.workerClaim(ctx, tx, issue, role)
	if err != nil {
		return retroClosePlan{}, err
	}
	plan := retroClosePlan{run: newest.Generation, role: role, agent: agent}
	switch {
	case !newest.RetroHad():
		plan.kind = retroCloseOwed
		return plan, nil
	case newest.Generation != issue.Generation || issue.Phase != phase.Retro:
		return retroClosePlan{}, nil
	}
	plan.retroStart = *newest.RetroStartedAt
	rs, err := e.mergingScope(ctx, tx, issue)
	if err != nil {
		return retroClosePlan{}, err
	}
	w := rs.walk
	if step, ok := retroStep(w, issue); ok {
		latest, err := e.store.StepStarts(ctx, tx, issue.Key, step.place)
		if err != nil {
			return retroClosePlan{}, err
		}
		if !latest.StartedAt.IsZero() {
			plan.retroStart = latest.StartedAt
		}
	}
	run, err := e.store.RoleRun(ctx, tx, agent, issue, role)
	if err != nil {
		return retroClosePlan{}, err
	}
	if queuedStartActs(run, 0, phase.Retro) || retroAgentHeld(run) {
		plan.kind = retroCloseQueued
		return plan, nil
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return retroClosePlan{}, err
	}
	plan.kind, plan.entry = retroCloseRunning, row.Entry
	return plan, nil
}

// retroAgentHeld is whether the work hold stopped the claim of the retro's agent, run being its
// queued rows and claim at the issue's generation: the stored claim stands suspended by the hold
// (supervise.HoldStopped). The close spares that claim for the retro (spareRole), and the hold's
// opening starts no claim of an issue out of the workflow (treeClaims), so the retro's turn, which
// the hold cut, would never go on. A stop the hold holds for the agent's turn lives in the
// machine alone, and the claim's decision makes it no more once the issue has left the workflow
// (supervise's readHoldForStop), so that turn goes on, and the retro reads as running. A stop
// that its decision made on a read of the issue still in the workflow, and that was written after
// the close, gets the retro's start from the daemon's report of that stop (workHoldStopAfterLeave).
func retroAgentHeld(run record.RoleRun) bool {
	return run.Claim != nil && supervise.HoldStopped(run.Claim.State, run.Claim.SuspendedBy)
}

// retroStartQueued is whether a start of the retro after the close of run, by the agent whose
// role's run this is, waits in the outbox (record.SuperviseRequest.RetroRun).
func retroStartQueued(queued record.RoleRun, run uint64) bool {
	return slices.ContainsFunc(queued.Queued, func(q record.QueuedSupervise) bool {
		return q.Request.Op == "start" && q.Request.RetroRun == run
	})
}

// workHoldStopAfterLeave is the work hold's stop of claim fact.Claim found written after its
// issue's work stopped running again (intake.WorkHoldStopAfterLeave, record.RunsAgain): the claim's
// decision read the issue running and made the stop, and a person's close, or the issue's entry
// into verifying, committed while the process stopped. The hold holds no work of such an issue, so
// no stop of the hold stands for that claim. An issue that runs again, or that the record does
// not hold, is left as it is. An issue waiting in verifying gets the start of its production
// check's current look where the stop cut that look (reissueLookAfterHoldStop), and each other
// claim of it the hold stopped is started as the opening starts it, where the tree's hold no
// longer stands (openStoppedClaimsIn): supervise reports the stop of a claim of such an issue here
// whatever the tree's record shows, never as a stop after the opening (workHoldOpened), and so
// nothing else starts a claim whose stop was written after the opening read it. For an issue out
// of the workflow: a close that read the claim working found the retro of the issue's run running
// (retroAtClose) and queued no start of it, and the hold's opening starts no claim of an issue out
// of the workflow (treeClaims), so the retro, its turn cut, would wait for its bound and lose its
// report. So the retro gets the start the close gives a retro whose agent the hold stopped
// (retroCloseQueued): where its retro after the close is open with this claim as its agent, the
// stored claim stands stopped by the hold (retroAgentHeld) and no start of that retro is queued
// (retroStartQueued), the start that hands the agent the retro's task is queued
// (startRetroAfterClose). That start ends the hold of the claim with the retro's task alone, after
// an operator's task the claim kept (internal/daemon's startOfAHeldClaim,
// supervise.Machine.EndHold). The retro keeps the record the close opened, its bound and its entry
// among them. Any other claim is left as it is.
//
// This is the one statement of what ends the work hold's stop of a claim whose issue's work does
// not run again, whether the stop was made before the issue stopped running or written after it:
//   - the agent of the issue's open retro: the retro's start ends it (internal/daemon's
//     startOfAHeldClaim, supervise.Machine.EndHold), the start the close queued, or for a stop
//     written after the leave the start this handler queues;
//   - the checking role of the issue's production check, whether the issue waits in verifying or
//     a child's close spared that role where its pull request merged (the roles leave spares): its
//     look's start ends it, as for the retro, the start the look queued, or for a stop written as
//     the issue entered verifying over the look's turn the start this handler queues again. In
//     verifying that holds while a look of the check holds, and the hold's opening gives the claim
//     no start then (openHeldClaims, lookEndsHold); with no look that holds, the claim is as every
//     other claim of an issue waiting in verifying;
//   - every other claim of an issue waiting in verifying: the hold's opening starts it with the
//     start of a claim that holds no phase (openHeldClaims), the gate's or the boot's, and for a
//     stop written after the gate's opening read the claims this handler starts it so, unless a
//     hold stands, when the next opening does. A next change of the issue before that start
//     runs leaves the start at the generation it ends, so the change writes it again
//     (StartNextChange);
//   - every other claim of an issue out of the workflow: the leave's own row takes the stop over
//     or retires the claim, a child's issue_close, a park's plain suspend, or a root's linger
//     suspend (beginLinger). A root's close spares only retro agents, so its linger suspend takes
//     over its checking role's stop too, and it runs before the look's start on the issue's one
//     lane.
func (e *Engine) workHoldStopAfterLeave(ctx context.Context, tx pgx.Tx, fact intake.WorkHoldStopAfterLeave) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || record.RunsAgain(*issue) {
		return intake.Result{}, err
	}
	if record.InWorkflow(*issue) {
		if err := e.reissueLookAfterHoldStop(ctx, tx, *issue, fact); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, e.openStoppedClaimsIn(ctx, tx, issue.Tree, fact.Version, issue.Key)
	}
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil || open.Agent != fact.Claim {
		return intake.Result{}, err
	}
	role := e.retroAgentRole(*issue)
	run, err := e.store.RoleRun(ctx, tx, open.Agent, *issue, role)
	if err != nil || !retroAgentHeld(run) || retroStartQueued(run, open.Generation) {
		return intake.Result{}, err
	}
	stood := retroStood(*issue, open.Generation)
	rs, err := e.retroScope(ctx, tx, stood)
	if err != nil {
		return intake.Result{}, err
	}
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.startRetroAfterClose(ctx, tx, *issue, rs, role, open.Generation, pr); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the work hold's stop of the retro's agent was written after the close; the retro's start ends that hold",
		"issue", issue.Key, "run", open.Generation, "agent", open.Agent, "version", fact.Version)
	return intake.Result{}, nil
}

// reissueLookAfterHoldStop is workHoldStopAfterLeave for issue waiting in verifying, in the
// workflow with work that does not run again (record.RunsAgain): its production check's looks run
// there, and the hold holds none of its work. The stop of fact.Claim was decided while the issue
// ran, and the issue entered verifying before the read after the stop's write, so the stop can
// stand over the claim the check's current look started, its turn cut. The hold's opening gives
// that claim no start while the look holds (openHeldClaims, lookEndsHold), so that look would wait
// for its bound. Its start is queued again where:
//
//   - the check's current look holds (record.LookHolds over the check's own look and look id): an
//     open check, its look open, with an id of its own. A check that is closed, a look that ended
//     or a look with no id of its own leaves nothing to start, and the claim is started as every
//     other claim the hold stopped (workHoldStopAfterLeave, openHeldClaims);
//   - fact.Claim is the claim the look's start acts on: the check role's own token, since the
//     start names no claim (lookStart, record.SuperviseRequest.ClaimOf);
//   - the stored claim stands stopped by the hold (supervise.HoldStopped);
//   - and no start of that look that holds waits in the outbox (record.Store.QueuedLookStarts): such
//     a start ends the hold of the claim itself (internal/daemon's startOfAHeldClaim). A queued
//     start of a look that ended, of a check a later merge replaced or with another look id does
//     not hold, and finishes at the outbox's look fence (checkLookHolds) without ending the hold.
//
// The start is the look's own (lookStart): its number, its check instance, its look id and the
// task checkTask writes now, marked as the start of a look that is open already
// (record.SuperviseRequest.LookReissue), as the boot queues one (RepairOpenChecks): it opens no
// look, the look keeps its wake and its bound, and a hold of the operator's or the controller's
// makes it wait rather than end the look. It ends the hold of the claim with the look's task
// alone, in place of the task the claim kept, whatever look that task named
// (startOfAHeldClaim, supervise.Machine.EndHold). Each answer is one log line, which names the
// look by its number and never its id or its task.
func (e *Engine) reissueLookAfterHoldStop(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.WorkHoldStopAfterLeave) error {
	check, err := e.store.ProductionCheck(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var look supervise.CheckLook
	var id string
	if check != nil {
		look, id = supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}, check.CurrentLookID()
	}
	if why := record.WhyLookDoesNotHold(&issue, check, look, id); why != "" {
		e.logOnCommit(ctx, "workflow: the work hold's stop was written as its issue entered verifying, and no look of the issue's production check is open to start again; the claim is started as the hold's opening starts it",
			"issue", issue.Key, "claim", fact.Claim, "version", fact.Version, "why", why)
		return nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	token, err := claim.NewToken(project, issue.Key, check.Role)
	if err != nil || token != fact.Claim {
		return err
	}
	held, err := e.store.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return err
	}
	stored := held[token]
	if stored == nil || !supervise.HoldStopped(stored.State, stored.SuspendedBy) {
		return nil
	}
	queued, err := e.store.QueuedLookStarts(ctx, tx, issue.Key, check.Role)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(queued, func(start record.SuperviseRequest) bool {
		return record.LookHolds(&issue, check, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID)
	}) {
		e.logOnCommit(ctx, "workflow: the work hold's stop of the checking role was written as its issue entered verifying; the look's queued start ends that stop",
			"issue", issue.Key, "look", check.Looks, "role", check.Role, "version", fact.Version)
		return nil
	}
	checks, err := e.lookChecks(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	start := lookStart(issue, *check, checks)
	start.LookReissue = true
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	kept := "no task"
	if stored.Pending != nil {
		if kept = record.WhyLookDoesNotHold(&issue, check, stored.Pending.CheckLook, stored.Pending.LookID); kept == "" {
			kept = "the look's own task"
		}
	}
	e.logOnCommit(ctx, "workflow: the work hold's stop of the checking role was written as its issue entered verifying; the look's start is queued again, and it ends that stop",
		"issue", issue.Key, "look", check.Looks, "role", check.Role, "version", fact.Version, "kept", kept)
	return nil
}

// openRetroAfterClose opens the retro plan names on issue's run, in the close's transaction and
// after the close wrote the issue out of the workflow. A retro owed starts its step row under the
// agent's claim, at the run's retro (startStep, which marks the run's retro started); a retro
// running or queued at the close keeps the row it has. The run's record opens the retro with its
// bound, RetroAfterCloseBound after that row's start, the agent and the entry of a running retro,
// and a retro_bound row due at the bound ends it should nobody report it (retroBoundEnded). A
// retro owed or queued is handed its task (retroAfterCloseTask, which names pr, the issue's pull
// request row as the close read it, nil for none) by a start of its agent that names the run and
// no phase, at the issue's generation, as a production check's look names its check: the outbox
// fences it on the run's open retro, resumes a suspended claim, relaunches a retired one in its
// kept session and creates one that never launched. A running retro gets no task: its turn goes
// on, and its completion is taken on its entry. The walk of the run is read for a retro handed its
// task alone, whose step row and task stand on it.
func (e *Engine) openRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, pr *record.PullRequest) error {
	if plan.kind == retroCloseNone {
		return nil
	}
	stood := retroStood(issue, plan.run)
	var rs TaskScope
	if plan.handsTask() {
		var err error
		if rs, err = e.retroScope(ctx, tx, stood); err != nil {
			return err
		}
	}
	w := rs.walk
	retroStart := plan.retroStart
	if plan.kind == retroCloseOwed {
		step, ok := retroStep(w, stood)
		if !ok {
			return fmt.Errorf("open the retro after the close of %s run %d: the walk of its run holds no retro", issue.Key, plan.run)
		}
		if err := e.startStep(ctx, tx, stood, step, plan.agent); err != nil {
			return err
		}
		// The step's start marked the run's retro started at the moment the step row holds
		// (startStep), and the bound counts from that moment.
		run, err := e.store.RunRetro(ctx, tx, issue.Key, plan.run)
		if err != nil {
			return err
		}
		if run == nil || run.RetroStartedAt == nil {
			return fmt.Errorf("open the retro after the close of %s run %d: its start is not recorded on the run", issue.Key, plan.run)
		}
		retroStart = *run.RetroStartedAt
	}
	bound := retroStart.Add(RetroAfterCloseBound).Truncate(time.Microsecond)
	if err := e.store.OpenRetroAfterClose(ctx, tx, issue.Key, plan.run, issue.Tree, e.now().Truncate(time.Microsecond), bound, plan.agent, plan.entry); err != nil {
		return err
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.RetroBound{Generation: plan.run}, bound); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the retro after the close opened", "issue", issue.Key, "run", plan.run, "agent", plan.agent,
		"bound", bound, "running", plan.kind == retroCloseRunning)
	if !plan.handsTask() {
		return nil
	}
	return e.startRetroAfterClose(ctx, tx, issue, rs, plan.role, plan.run, pr)
}

// startRetroAfterClose queues the start that hands the agent of the retro after issue's close, of
// role, the task of the retro of run (retroAfterCloseTask): rs is the scope of the issue as it
// stood in that retro (retroScope, on retroStood), whose walk is of its run, and pr the issue's
// pull request row, nil for none. The task is composed with the walk's task standing at the retro
// (retroWalk). The start names the run and no phase, at the issue's generation,
// as a production check's look names its check, and the outbox fences it on the run's open retro.
// It is the one writer of that start: the close's (openRetroAfterClose), and the stop of the
// retro's agent written after the close (workHoldStopAfterLeave).
func (e *Engine) startRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, rs TaskScope, role claim.Role, run uint64,
	pr *record.PullRequest) error {
	rs.walk = retroWalk(rs.walk)
	at, err := e.standingPart(ctx, tx, rs, nil)
	if err != nil {
		return err
	}
	topic, err := rootArchitectTopic(issue)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.Generation,
		RetroRun: run, Task: retroAfterCloseTask(rs.issue, at, pr, topic)})
}

// taskPullRequest is issue's pull request row, nil for none, where plan hands the retro's agent its
// task, which names it, and nil otherwise: what a root's leave, which reads no pull request of its
// own, hands openRetroAfterClose.
func (e *Engine) taskPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan) (*record.PullRequest, error) {
	if !plan.handsTask() {
		return nil, nil
	}
	return e.store.PullRequestRow(ctx, tx, issue.Key)
}

// retroStood is issue as it stood in the retro of run: at that generation, in phase.Retro, with no
// hold and no wait on a person. The retro's step row, its walk, its task and its rating are all
// of that run, whichever generation the issue has reached since (a todo).
func retroStood(issue record.Issue, run uint64) record.Issue {
	issue.Generation, issue.Phase, issue.Hold, issue.Awaiting = run, phase.Retro, nil, nil
	return issue
}

// retroStep is the retro's step on w, the walk of issue's run, and false where the walk holds no
// retro or the run's steps are not recorded (stepAt). The retro's place is named, not read from
// where the task stands: retroStood moves only the phase, and on a walk with plan rows the task's
// stored place is still the step it stood at when the issue closed — the implementer's, say, for a
// child an architect ended mid-run — where no step runs as retro. A walk with no plan rows finds
// the retro on today's line either way. The retro's rating is written at the same place
// (rateRetro).
func retroStep(w Walk, issue record.Issue) (standing, bool) {
	return stepAt(w, issue, placeNamed(record.TaskPlace{Kind: record.PlaceRetro}, phase.Retro))
}

// retroWalk is w, the walk of a run whose issue closed before its retro, with its task standing at
// the retro. The close moves no task to its retro, so a walk with plan rows still holds the place
// its task stood at when the issue closed, and the retro's task, which standingPart composes from
// where the walk's task stands in the issue's phase (Walk.placeIn), would find no retro there. A
// walk with no plan rows finds the retro on today's line by its phase, and is left as it is.
func retroWalk(w Walk) Walk {
	if w.Stored {
		w.Place = record.TaskPlace{Kind: record.PlaceRetro}
	}
	return w
}

// retroScope is the scope of the retro of stood, the issue as it stood in the retro of its run
// (retroStood): the scope of its task that merges (mergingScope), whose line holds the retro, read
// on stood itself. A run with no plan rows is stood itself.
func (e *Engine) retroScope(ctx context.Context, tx pgx.Tx, stood record.Issue) (TaskScope, error) {
	s, err := e.mergingScope(ctx, tx, stood)
	s.issue = stood
	return s, err
}

// rootArchitectTopic is the Envoy role topic of the architect of issue's tree root: the role topic
// prefix and that architect's claim token, as the daemon spells every role topic it publishes to.
// A retro's agent sends what it finds there (R2), whichever architect owns the issue.
func rootArchitectTopic(issue record.Issue) (string, error) {
	token, err := stepClaim(issue, issue.Tree, claim.RoleArchitect)
	if err != nil {
		return "", err
	}
	return notify.RoleTopicPrefix + string(token), nil
}

// findingsClause is what the task of a retro whose issue's pull request merged, open or closed,
// says of its findings (R2): one the retro finds unmet goes to the tree's root architect on its
// role topic, which puts it to the person as one decision, and one that another open child of the
// same parent carries is pending and goes to no one.
func findingsClause(topic string) string {
	return " A requirement this retro finds unmet goes to the tree's root architect: publish it to " + topic +
		", and that architect puts it to the person as one decision. A requirement that another open child of the same parent carries is pending and goes to no one."
}

// retroAfterCloseTask is the task of the retro after the close of stood's issue: it opens as every
// retro task does (taskOpening: the working copy line, which every send writes again for the
// process the task goes to, then the continue line), then the standing of its run's retro (for a
// run with plan rows its task and its `Steps:` line), the pull request where the issue has one,
// then what R2 says: the issue is closed, the retro moves it nowhere and the retro skill's steps
// that move work back do not apply, and where a finding goes (findingsClause, the root architect's
// topic), then how the retro is reported. The start that carries it names no phase.
func retroAfterCloseTask(stood record.Issue, at Standing, pr *record.PullRequest, topic string) string {
	text := taskOpening(stood, at) + at.lines
	if pr != nil && pr.Number != 0 {
		text += fmt.Sprintf(" %s: #%d.", pullRequestLabel, pr.Number)
	}
	text += " This issue is closed: the retro moves it nowhere, and the retro skill's steps that move work back do not apply to it." +
		findingsClause(topic) +
		" Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict."
	return text + at.owners
}

// spareRetroAgent adds to spared the claim of the agent of issue's open retro after a close, where
// it has one: a done issue moved to backlog, icebox or triage, or closed again, keeps that retro's
// agent and its pod while the retro is open.
func (e *Engine) spareRetroAgent(ctx context.Context, tx pgx.Tx, issue record.Issue, spared []claim.Token) ([]claim.Token, error) {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return spared, err
	}
	return spareClaim(spared, open.Agent), nil
}

// spareClaim adds agent's claim token to spared, once.
func spareClaim(spared []claim.Token, agent claim.Token) []claim.Token {
	if agent != "" && !slices.Contains(spared, agent) {
		spared = append(spared, agent)
	}
	return spared
}

// retroHoldsRole says whether the claim a row of role on issue reaches, the claim of the worker on
// role's step (Engine.workerClaim), is the agent of the issue's open retro after a close: the close
// or end of another work of the same role, a production check under `production_check:
// implementer`, then stops nothing of it, since the retro's end does (finishRetroAfterClose).
func (e *Engine) retroHoldsRole(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return false, err
	}
	worker, err := e.workerClaim(ctx, tx, issue, role)
	if err != nil {
		return false, err
	}
	return worker == open.Agent, nil
}

// retroReported takes the report of a retro after a close (intake.RetroReport, which the
// completion route applies for the claim that serves it): the retro's step row ends passed, the
// rating of the plan is written onto that run's record as a retro's completion writes it
// (rateRetro), the run's record ends passed by the report, and nothing writes a status, so the
// issue stays as its close left it. It is taken whatever the tree's linger, since the retro runs
// after the close (refusedLingering is a running issue's). A report of a retro that is not open is
// refused RETRO_NOT_OPEN, naming how it ended, and one from a claim other than the retro's agent
// RETRO_AGENT_MISMATCH; neither writes anything, and each leaves its event unspent.
func (e *Engine) retroReported(ctx context.Context, tx pgx.Tx, fact intake.RetroReport) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	run, err := e.store.RunRetro(ctx, tx, fact.Issue, fact.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if run == nil || !run.Open() {
		result := refused("RETRO_NOT_OPEN", retroNotOpen(fact.Issue, fact.Generation, run))
		result.Unspent = true
		return result, nil
	}
	if run.Agent != fact.Claim {
		result := refused("RETRO_AGENT_MISMATCH", fmt.Sprintf("the retro after the close of %s run %d is %s's, not %s's; this report changed nothing",
			fact.Issue, fact.Generation, run.Agent, fact.Claim))
		result.Unspent = true
		return result, nil
	}
	if err := e.nameRetroEnd(ctx, tx, *issue, run.Generation, StepEnd{Result: ResultPassed}); err != nil {
		return intake.Result{}, err
	}
	ended, _, err := e.store.EndRetroAfterClose(ctx, tx, fact.Issue, fact.Generation, e.now(), record.RetroOutcomePassed, record.RetroEndReport)
	if err != nil {
		return intake.Result{}, err
	}
	rs, err := e.retroScope(ctx, tx, retroStood(*issue, run.Generation))
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.rateRetro(ctx, tx, rs, fact.PlanRating); err != nil {
		return intake.Result{}, err
	}
	// The report is a completion, which marks the issue moved as handoff's does.
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the retro after the close reported", "issue", issue.Key, "run", run.Generation, "agent", run.Agent,
		"rating", fact.PlanRating.Rating)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
}

// retroNotOpen is why a report of the retro after the close of issue's run is refused: no such
// retro was opened, or it ended, by what and how (run, nil for no row of the run).
func retroNotOpen(issue string, generation uint64, run *record.RunRetro) string {
	if run == nil || !run.AfterClose() {
		return fmt.Sprintf("%s run %d has no retro after its close; this report changed nothing", issue, generation)
	}
	return fmt.Sprintf("the retro after the close of %s run %d ended %s %s; this report changed nothing", issue, generation, run.Outcome, run.EndedHow())
}

// retroBoundEnded is the bound of the retro after a close coming due (intake.RetroBoundEnded, the
// retro_bound row openRetroAfterClose queued): the retro of the run the fact names, still open,
// ends stopped with no rating, its run's record ends stopped by the bound, and what it kept stops
// (finishRetroAfterClose). Never sooner than the bound: a fact applied before it is a wait until
// then. A retro already ended, or a run with none, changes nothing.
func (e *Engine) retroBoundEnded(ctx context.Context, tx pgx.Tx, fact intake.RetroBoundEnded) (intake.Result, error) {
	run, err := e.store.RunRetro(ctx, tx, fact.Issue, fact.Generation)
	if err != nil || run == nil || !run.Open() {
		return intake.Result{}, err
	}
	if e.now().Before(*run.BoundAt) {
		return intake.Result{}, wait.Until(*run.BoundAt, fmt.Sprintf("the retro after the close of %s run %d is bound at %s", fact.Issue, fact.Generation, run.BoundAt.Format(time.RFC3339)))
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if err := e.nameRetroEnd(ctx, tx, *issue, run.Generation, stepStopped); err != nil {
		return intake.Result{}, err
	}
	ended, _, err := e.store.EndRetroAfterClose(ctx, tx, fact.Issue, fact.Generation, e.now(), record.RetroOutcomeStopped, record.RetroEndBound)
	if err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: the retro after the close ended at its bound with no report", "issue", issue.Key, "run", run.Generation,
		"agent", run.Agent, "bound", *run.BoundAt)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
}

// EndOpenRetro ends issue's open retro after a close, where it has one, as stopped by a todo with
// no rating: the todo takes the issue into a new run, as a child's re-entry
// (ReenterChild) and admission's re-admission (admit's readmit) each do, and the closed run's
// retro ends there, as the task of an open production check's look does (RetireOpenLook). Its step
// row ends stopped at the fact's settle. The end then takes the path every end of a retro after a
// close takes (finishRetroAfterClose), which stops no claim of the issue and takes no pod of it at
// a todo: those are the new run's.
//
// What the tree the ended row names kept for its retros is decided there by that tree's own state,
// whatever issue's record says now (stopTreeAfterRetro). A child of a tree that lingers or is past
// its linger is not re-entered (its tree is not live) but re-admitted into a tree of its own, as an
// orphan or a hand-over, so its todo can end the last open retro of the tree it left: the woken
// root architect, the root's pod and the tree's close are then owed as at a report. A root's own
// todo takes its whole tree into the new run, and readmit calls this once it has written the
// re-admitted root, so the tree reads as running and nothing of it stops; a child's re-entry ends
// its retro only under a tree that is live, whose root is in the workflow and does not linger, so
// nothing of that tree stops either.
func (e *Engine) EndOpenRetro(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return err
	}
	if err := e.nameRetroEnd(ctx, tx, issue, open.Generation, stepStopped); err != nil {
		return err
	}
	ended, ok, err := e.store.EndRetroAfterClose(ctx, tx, issue.Key, open.Generation, e.now(), record.RetroOutcomeStopped, record.RetroEndTodo)
	if err != nil || !ok {
		return err
	}
	e.logOnCommit(ctx, "workflow: a todo ended the open retro after the close", "issue", issue.Key, "run", open.Generation, "agent", open.Agent)
	return e.finishRetroAfterClose(ctx, tx, issue, ended)
}

// nameRetroEnd names end as the end of the retro step row of issue's run (nameEnd), which the
// fact's settle writes once the run's record no longer holds the row open (runOver).
func (e *Engine) nameRetroEnd(ctx context.Context, tx pgx.Tx, issue record.Issue, run uint64, end StepEnd) error {
	stood := retroStood(issue, run)
	rs, err := e.retroScope(ctx, tx, stood)
	w := rs.walk
	if err != nil {
		return err
	}
	step, ok := retroStep(w, stood)
	if !ok {
		return nil
	}
	return e.nameEnd(ctx, stood, step, end)
}

// finishRetroAfterClose is the one path of every end of the retro after issue's close, ended the
// row as that end wrote it: the report (retroReported), the bound (retroBoundEnded) and a todo
// (EndOpenRetro). What the retro kept of the issue stops first, for an issue still out of the
// workflow at its report or its bound (stopIssueAfterRetro). A todo takes the issue into a new run,
// and an end that finds the issue back in the workflow finds it in one: its claims and its pod are
// that run's, so neither stops any of them.
//
// What the tree the retro ran in kept for its retros then stops (stopTreeAfterRetro). That tree is
// the one the ended row names (ended.Tree), never the issue's: a re-admission moves a child into a
// tree of its own, and the tree it left still owes the stop and the close its retros kept. What
// stops follows from that tree's own state alone, whatever ended the retro and wherever its issue
// now stands.
func (e *Engine) finishRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, ended record.RunRetro) error {
	root, err := e.store.Issue(ctx, tx, ended.Tree)
	if err != nil {
		return err
	}
	if root == nil {
		return fmt.Errorf("finish the retro after the close of %s run %d: its tree root %s is not recorded", issue.Key, ended.Generation, ended.Tree)
	}
	if ended.EndedBy != record.RetroEndTodo && !InWorkflow(issue) {
		if err := e.stopIssueAfterRetro(ctx, tx, issue, *root, ended); err != nil {
			return err
		}
	}
	return e.stopTreeAfterRetro(ctx, tx, *root, ended)
}

// stopIssueAfterRetro stops what the retro after issue's close kept of issue, once ended ended it
// by its report or its bound, root being the tree's root. The retro's agent is done with the
// issue, so its claim is closed (retired, its session kept), by a row naming its role, unless it
// is the claim of the worker on the step of the role of the issue's open production check
// (Engine.workerClaim), the claim the check's close stops (closeCheck). The pod goes with an
// IssueSuspend, unless the check is still open: its close writes the suspension.
func (e *Engine) stopIssueAfterRetro(ctx context.Context, tx pgx.Tx, issue, root record.Issue, ended record.RunRetro) error {
	check, err := e.store.ProductionCheck(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	checking := check != nil && check.Open()
	checks := false
	if checking {
		worker, err := e.workerClaim(ctx, tx, issue, check.Role)
		if err != nil {
			return err
		}
		checks = worker == ended.Agent
	}
	reason := fmt.Sprintf("the retro after %s's close ended %s", issue.Key, ended.Outcome)
	if slot, ok := ended.Agent.Slot(); ok && !checks {
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: claim.Role(slot),
			Generation: issue.Generation, Reason: reason}); err != nil {
			return err
		}
	}
	if checking {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun()})
}

// stopTreeAfterRetro stops what root's tree kept for its retros after a close, once one of them
// ended (ended, its row), whatever ended it (finishRetroAfterClose): root is the tree the ended row
// names, and what stops follows from that tree's state alone. Of the issue whose retro ended it
// stops only what is the tree's. Where that issue is the root, the report or the bound of the
// root's own retro still gets the stop of the root architect, a claim of the root, and the root's
// linger_close row for the hour after the end, as the end of any retro of the tree does;
// only the root's pod is left out, since that end's own IssueSuspend of the root takes it
// (stopIssueAfterRetro). A root's own todo takes the tree back into the workflow before it ends
// the retro (admit's readmit), so the tree runs and gets none of it. The claim of the retro's
// agent, and the pod of a child whose retro ended, are stopIssueAfterRetro's.
//
// The tree's root architect, which a message to its role topic woke while a retro after a close
// of the tree was open, is the daemon's to suspend again once no such retro is open and the
// root has left the workflow or lingers, and the root's pod goes with it where no check of
// the root is open (suspendRootPod), unless the retro that ended is the root's own, whose end
// took the root's pod itself. One that a retro's wake is queued for, or whose claim holds the task
// of one (retroWakeOwed), is not suspended: the retro's agent publishes its finding and then
// reports, so that wake can stand behind the very report that ends the tree's last open retro, and
// a suspension written now would stand above its start and stop the architect before it took the
// task. While the tree takes a retro's wake, its idle release stops it once its turn on the finding
// ends (pods.IdleView.RetroHolds); the root's IssueSuspend still goes, and waits while the
// architect's process runs (store.IssueSuspension). That hold ends an hour after this end, and a
// wake within that hour can bring an architect suspended here back too, so in a tree inside its
// linger the end, whichever of the two it took, also queues the stop of the root architect for the
// end of that hour (suspendArchitectAfterRetros). A tree past its linger closes again once the hour
// after its last retro's end has passed (closeTreeAfterRetros). A tree that runs, its root in the
// workflow and not lingering, gets none of it.
func (e *Engine) stopTreeAfterRetro(ctx context.Context, tx pgx.Tx, root record.Issue, ended record.RunRetro) error {
	if ended.EndedAt == nil {
		return fmt.Errorf("stop the tree of %s after the retro after the close of %s run %d: the record names no end", root.Key, ended.Issue, ended.Generation)
	}
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil {
		return err
	}
	if len(open) == 0 && record.Stopped(root) {
		owed, err := e.retroWakeOwed(ctx, tx, root)
		if err != nil {
			return err
		}
		if owed {
			e.logOnCommit(ctx, "workflow: the tree's last open retro after a close ended while a retro's wake of its root architect waits; the architect is left to that wake",
				"tree", root.Key, "issue", ended.Issue)
		} else if err := e.suspend(ctx, tx, root, claim.RoleArchitect, fmt.Sprintf("no retro after a close of the tree of %s is open", root.Key)); err != nil {
			return err
		}
		if root.Key != ended.Issue {
			if err := e.suspendRootPod(ctx, tx, root); err != nil {
				return err
			}
		}
		if err := e.suspendArchitectAfterRetros(ctx, tx, root, *ended.EndedAt); err != nil {
			return err
		}
	}
	return e.closeTreeAfterRetros(ctx, tx, root, open, *ended.EndedAt)
}

// suspendRootPod queues the IssueSuspend of root's pod, unless a production check of root is
// open: that check's close writes the suspension.
func (e *Engine) suspendRootPod(ctx context.Context, tx pgx.Tx, root record.Issue) error {
	check, err := e.store.ProductionCheck(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	if check != nil && check.Open() {
		return nil
	}
	return e.enqueue(ctx, tx, root.Key, record.IssueSuspend{Tree: root.Tree, Generation: root.Generation, TreeGeneration: root.TreeRun()})
}

// suspendArchitectAfterRetros leaves the stop of root's architect, in a tree inside its linger, to
// the hour after the end of its last open retro after a close, at ended, as the record holds it.
// For that hour the tree takes a retro's wake (RetroWakeStands), and the root's pod is the
// architect's (pods.IdleView.RetroHolds): a wake can bring the architect back, and its idle release
// stops it once its turn ends. After that hour the idle rule keeps the root's pod for the linger's
// close (LeftPodClose), and an architect whose turn ended after the hour would keep its pod until
// the linger's end. So the end queues a linger_close row that names it (record.LingerClose with
// RetrosEnded), due once the hour has passed, which suspends the architect then (suspendAfterRetros).
// A tree whose linger has already ended is closeTreeAfterRetros's, and a root that left the
// workflow without a linger has no linger row to run.
func (e *Engine) suspendArchitectAfterRetros(ctx context.Context, tx pgx.Tx, root record.Issue, ended time.Time) error {
	if !record.Lingering(root, e.now()) {
		return nil
	}
	due := ended.Add(pods.RetroWakeWindow)
	e.logOnCommit(ctx, "workflow: the last open retro after a close of a lingering tree ended; the root architect is stopped once the hour Envoy keeps a finding's message has passed",
		"tree", root.Key, "generation", root.Generation, "due", due)
	return e.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation, RetrosEnded: &ended}, due)
}

// suspendAfterRetros is the stop of root's architect coming due, in a tree inside its linger, the
// hour after its last retro after a close ended, at ended (suspendArchitectAfterRetros). P7 holds
// after that hour as at the end: the architect is suspended for the daemon, its session kept, and
// the root's pod goes with it where no production check of the root is open (suspendRootPod).
// Nothing is stopped while a retro of the tree is open again, since its end decides again, nor
// for an end that a later one followed, since the later end queued its own stop. The stop waits
// while its hour has not passed, as the engine's clock reads it, and while the architect still
// takes a retro's wake: the wake's start is queued (the outbox drops it once the hour has passed:
// RetroWakeStands), or a claim that runs holds the wake's task, which the send drops after the
// hour unless a turn took it, and the claim then holds it until that turn ends. An architect whose
// claim runs nothing (suspended, retired or failed, or with no claim at all) has nothing to stop,
// and its pod went with the act that stopped it. A turn that runs another task is not cut either:
// the machine holds the daemon's suspension until the turn ends (supervise's holdSuspension), and
// the IssueSuspend waits for the process (store.IssueSuspension).
func (e *Engine) suspendAfterRetros(ctx context.Context, tx pgx.Tx, root record.Issue, ended time.Time) (intake.Result, error) {
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil || len(open) > 0 {
		return intake.Result{}, err
	}
	since, err := e.store.RetrosOfTreeEndedSince(ctx, tx, root.Tree, ended)
	if err != nil {
		return intake.Result{}, err
	}
	if len(since) > 0 && since[len(since)-1].EndedAt.After(ended) {
		return intake.Result{}, nil
	}
	if due := ended.Add(pods.RetroWakeWindow); e.now().Before(due) {
		return intake.Result{}, wait.Until(due, fmt.Sprintf("the stop of the root architect of tree %s waits for the hour after its last retro after a close ended, at %s",
			root.Key, ended.UTC().Format(time.RFC3339)))
	}
	run, err := e.architectRun(ctx, tx, root)
	if err != nil {
		return intake.Result{}, err
	}
	switch {
	case retroWakeQueued(run):
		return intake.Result{}, wait.Errorf("the stop of the root architect of tree %s waits for the start of a retro's wake of it, still queued", root.Key)
	case run.Claim == nil || supervise.IsGone(run.Claim.State):
		return intake.Result{}, nil
	case retroWakeHeld(run):
		return intake.Result{}, wait.Errorf("the stop of the root architect of tree %s waits for the task of a retro's wake its claim holds", root.Key)
	}
	if err := e.suspend(ctx, tx, root, claim.RoleArchitect, fmt.Sprintf("the hour after the last retro after a close of the tree of %s ended has passed", root.Key)); err != nil {
		return intake.Result{}, err
	}
	if err := e.suspendRootPod(ctx, tx, root); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the hour after the last retro after a close of a lingering tree ended has passed; its root architect is suspended",
		"tree", root.Key, "generation", root.Generation, "state", run.Claim.State)
	return intake.Result{}, nil
}

// closeTreeAfterRetros leaves the close of root's tree, past its linger, to the hour after the end
// of its last open retro after a close: ended is when the retro that just ended did, as the record
// holds it, and open the tree's retros still open. The linger's end applied at its deadline and left
// the claims and the workspace of each issue whose retro after its close was open (lingerExpired),
// and a retro owed in the tree since then reopened its lifecycle for its agent (P8): nothing else
// closes either. The close is not written now. The retro's agent publishes its finding to the root
// architect's role topic and reports a moment later, and the wake the listener reports for that
// finding, within the hour it keeps the message, brings the root architect back in the lifecycle the
// retro ran in (retroWake, P6): a close written at the report would retire the architect and
// reserve the lifecycle's cleanup before that wake came, and the wake would then reopen the
// lifecycle with nothing left to close it. So the end queues that close due once the hour has passed
// (closeAfterRetros), which writes it then unless a retro of the tree is open again. A tree with a
// retro or a production check the linger's close waits on still open (checksTheLingerWaitsOn), or
// whose linger still runs, is left as it is, and so is one whose linger's end has not applied yet:
// its own row closes the whole tree when it does.
func (e *Engine) closeTreeAfterRetros(ctx context.Context, tx pgx.Tx, root record.Issue, open []record.RunRetro, ended time.Time) error {
	if len(open) > 0 || root.LingerUntil == nil || e.now().Before(*root.LingerUntil) {
		return nil
	}
	checks, err := e.checksTheLingerWaitsOn(ctx, tx, root.Tree)
	if err != nil || len(checks) > 0 {
		return err
	}
	expired, err := e.store.Processed(ctx, tx, "outbox", LingerEventID(root.Key, root.Generation))
	if err != nil || !expired {
		return err
	}
	due := ended.Add(pods.RetroWakeWindow)
	e.logOnCommit(ctx, "workflow: the last open retro after a close of a tree past its linger ended; the tree closes again once the hour Envoy keeps a finding's message has passed",
		"tree", root.Key, "generation", root.Generation, "due", due)
	return e.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation, RetrosEnded: &ended}, due)
}

// closeAfterRetros is the close of root's tree, past its linger, coming due the hour after its last
// retro after a close ended, at ended (closeTreeAfterRetros): the close of what the linger's end
// left to the tree's retros, and of what they brought back since. That is each member a retro after
// a close of which ended at the linger's deadline or later — the claims and the workspace of an
// issue whose retro was open at the deadline, which the linger's end did not close, and those of an
// issue whose retro, owed after the deadline, relaunched its agent and provisioned its workspace
// again in the lifecycle it reopened — and the root, where a retro's wake brought its architect back
// since the linger's end retired it, or where the tree's cleanup is not reserved yet
// (rootCloseOwed): a tree_close of each role of each of them, which retires those claims and
// reserves the lifecycle's cleanup (store's ReserveWorkflowTreeCleanup), and the removal of each
// one's workspace (closeTreeRows). A retro of the tree open again is left to close the tree
// itself when it ends, and a close queued for an end that a later one followed is left to the
// later one's, so each end of the tree's last open retro closes the tree once. A close that comes
// before its hour has passed, as the engine's clock reads it, waits for it. The stop of the root
// architect that an end inside the linger queued (suspendArchitectAfterRetros) comes here once the
// linger has ended before that stop's hour did; while the linger's own end has not applied, it
// changes nothing, since that end closes the whole tree when it does, as closeTreeAfterRetros
// leaves such a tree to it.
func (e *Engine) closeAfterRetros(ctx context.Context, tx pgx.Tx, root record.Issue, ended time.Time) (intake.Result, error) {
	expired, err := e.store.Processed(ctx, tx, "outbox", LingerEventID(root.Key, root.Generation))
	if err != nil || !expired {
		return intake.Result{}, err
	}
	open, err := e.store.OpenRetrosOfTree(ctx, tx, root.Tree)
	if err != nil || len(open) > 0 {
		return intake.Result{}, err
	}
	since, err := e.store.RetrosOfTreeEndedSince(ctx, tx, root.Tree, *root.LingerUntil)
	if err != nil {
		return intake.Result{}, err
	}
	if len(since) > 0 && since[len(since)-1].EndedAt.After(ended) {
		return intake.Result{}, nil
	}
	if due := ended.Add(pods.RetroWakeWindow); e.now().Before(due) {
		return intake.Result{}, wait.Until(due, fmt.Sprintf("the close of tree %s waits for the hour after its last retro after a close ended, at %s",
			root.Key, ended.UTC().Format(time.RFC3339)))
	}
	left := make(map[string]bool, len(since)+1)
	for _, retro := range since {
		left[retro.Issue] = true
	}
	if !left[root.Key] {
		owed, err := e.rootCloseOwed(ctx, tx, root)
		if err != nil {
			return intake.Result{}, err
		}
		left[root.Key] = owed
	}
	members, err := e.treeMembers(ctx, tx, root)
	if err != nil {
		return intake.Result{}, err
	}
	var closing []record.Issue
	var keys []string
	for _, member := range members {
		if left[member.Key] {
			closing, keys = append(closing, member), append(keys, member.Key)
		}
	}
	if err := e.closeTreeRows(ctx, tx, root, closing); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the hour after the last retro after a close of a tree past its linger ended has passed; the tree closes again",
		"tree", root.Key, "generation", root.Generation, "issues", keys)
	return intake.Result{}, e.closeLinger(ctx, root.Tree)
}

// rootCloseOwed is whether the close of root's tree past its linger (closeAfterRetros) writes the
// root's own close rows where no retro of the root ended since the linger's deadline: the root
// architect holds a claim a retro's wake brought back (architectBack), or the tree's cleanup is not
// reserved yet, its lifecycle still open under the workflow. The linger's end reserves none while
// a retro of the tree is open (store's ReserveWorkflowTreeCleanup), and only a tree_close row of
// the tree reserves it (internal/daemon's reservedTreeClose), while each issue whose retro ended
// since the deadline may have left the tree by now: a child's todo re-admits it into a tree of its
// own, and the tree's members no longer name it. The root's rows are the ones the tree holds for
// certain, and a tree_close of a claim the linger's end already retired changes nothing of it.
func (e *Engine) rootCloseOwed(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	back, err := e.architectBack(ctx, tx, root)
	if err != nil || back {
		return back, err
	}
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		return false, err
	}
	lifecycle, found, err := e.store.TreeLifecycle(ctx, tx, project, root.Tree)
	if err != nil {
		return false, err
	}
	return found && lifecycle.OpenUnderWorkflow(), nil
}

// architectBack is whether the architect of root holds a claim that has not retired: one a retro's
// wake relaunched in the tree's lifecycle after the linger's end retired it (retroWake).
func (e *Engine) architectBack(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	run, err := e.architectRun(ctx, tx, root)
	if err != nil {
		return false, err
	}
	return run.Claim != nil && run.Claim.State != supervise.StateRetired, nil
}

// architectRun is the queued rows and the claim of root's own architect, read as root's record
// stands (record.RunKey): its starts at the run they serve, its other rows at root's generation.
func (e *Engine) architectRun(ctx context.Context, tx pgx.Tx, root record.Issue) (record.RoleRun, error) {
	token, err := stepClaim(root, root.Key, claim.RoleArchitect)
	if err != nil {
		return record.RoleRun{}, err
	}
	return e.store.RoleRun(ctx, tx, token, root, claim.RoleArchitect)
}

// retroWake wakes the architect of a tree root whose claim the tree's close suspended, or the
// linger's end retired, on a message somebody published to its role topic while no live session
// held it (a listener's role_message report naming held, a claim that is not released, as the
// listener's report read it: Pods.ClaimByToken): the agent of a retro after a close of the tree
// publishes its findings there, and the woken architect gets the message Envoy kept. It wakes
// nothing for a claim that is no tree root's own architect while its tree takes such a wake
// (RetroWakeOf: a retro after a close of the tree open, or the last one ended within the hour
// Envoy keeps the message), for a claim in any other state (a release's is wakeReleased's, a live
// one hears the message itself), and where such a wake is already queued. The wake is a start of
// the architect with the wake's kind, no phase and no run, marked as a retro's wake
// (record.SuperviseRequest.RetroWake), which the outbox lets past the guard that drops a wake of a
// claim the daemon suspended.
func (e *Engine) retroWake(ctx context.Context, tx pgx.Tx, held supervise.Claim) error {
	if held.Role != claim.RoleArchitect ||
		!(held.State == supervise.StateSuspended && held.SuspendedBy == supervise.SuspendedByDaemon || held.State == supervise.StateRetired) {
		return nil
	}
	token := held.Token
	root, err := e.store.Issue(ctx, tx, held.Tree)
	if err != nil || root == nil {
		return err
	}
	if _, architect, err := RetroWakeOf(ctx, e.store, tx, *root, token, e.now()); err != nil || !architect {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, token, *root, claim.RoleArchitect)
	if err != nil {
		return err
	}
	if retroWakeQueued(run) {
		return nil
	}
	wake := wakeRow(*root, claim.RoleArchitect, pods.WakeRoleMessage, string(token), 0, retroArchitectWakeTask(string(token)))
	wake.RetroWake = true
	e.logOnCommit(ctx, "wake: a message to the root architect of a closed tree wakes it while the tree takes a retro's wake",
		"tree", root.Key, "architect", token, "state", held.State)
	return e.enqueue(ctx, tx, root.Key, wake)
}

// retroWakeStart is whether queued is the start of a retro's wake of a root architect (retroWake).
func retroWakeStart(queued record.QueuedSupervise) bool {
	return queued.Request.Op == "start" && queued.Request.RetroWake
}

// RetroWakeStands is why the wake of root's architect for a retro's finding
// (record.SuperviseRequest.RetroWake) stands no more at now, and "" while it stands: root is its
// tree's root, the tree has left the workflow or lingers (record.Stopped), and it takes such a wake
// (record.Store.TreeTakesRetroWake: a retro after the close of an issue of the tree is open, or the
// last one ended within the hour Envoy keeps the finding's message, whatever the tree's linger,
// since the close of a tree past its linger waits that hour out: closeTreeAfterRetros). A tree that
// runs again starts its architect itself, and a tree past that hour has nothing more for it to hear.
// It is the one rule both ends of that wake read: the outbox's start of it (internal/daemon's
// retroWakeHolds) and the send of its task (internal/daemon's workflowRuntime.retroWakeHolds,
// supervise.Deps.RetroWakeHolds), which drops a task the tree's readmission, or that hour's end,
// left on the architect's claim.
func RetroWakeStands(ctx context.Context, records record.Store, tx pgx.Tx, root record.Issue, now time.Time) (string, error) {
	switch {
	case !claim.IsTreeRoot(root.Key, root.Tree):
		return "the issue is no tree's root", nil
	case !record.Stopped(root):
		return fmt.Sprintf("the tree runs again (%s, %s)", root.Phase, root.Status), nil
	}
	takes, err := records.TreeTakesRetroWake(ctx, tx, root.Tree, now)
	if err != nil || takes {
		return "", err
	}
	return "no retro after a close of the tree is open, and the last one ended over an hour ago", nil
}

// retroWakeOwed is whether root's architect has a retro's wake still to take: its start queued
// (retroWakeQueued), or its task held by the architect's claim, taken by a turn or not
// (retroWakeHeld).
func (e *Engine) retroWakeOwed(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	run, err := e.architectRun(ctx, tx, root)
	if err != nil {
		return false, err
	}
	return retroWakeQueued(run) || retroWakeHeld(run), nil
}

// retroWakeQueued is whether a start of a retro's wake of the architect whose run this is waits in
// the outbox (retroWakeStart).
func retroWakeQueued(run record.RoleRun) bool {
	return slices.ContainsFunc(run.Queued, retroWakeStart)
}

// retroWakeHeld is whether the claim of run holds the task of a retro's wake
// (supervise.Delivery.RetroWake), which it holds until the turn that took it ends.
func retroWakeHeld(run record.RoleRun) bool {
	return run.Claim != nil && run.Claim.Pending != nil && run.Claim.Pending.RetroWake()
}

// retroArchitectWakeTask is the task of a root architect woken for a message to its role topic
// token while its tree takes a retro's wake (retroWake): what stopped its session, that a retro
// after a close ran in its tree within the last hour and somebody published the message the wake is
// for, and what a retro's finding asks of it. Its tree is stopped (record.Stopped): closed, or a
// root moved to backlog, icebox or triage, so the task says the tree left the workflow and never
// that it closed. The listener's report names the role and nothing of who sent the message, so
// neither does the task.
func retroArchitectWakeTask(token string) string {
	return "Your tree left the workflow, and the daemon stopped your session with it. A retro Legion runs after the close of an issue ran in your tree within the last hour, " +
		"and somebody published a message to your role topic (" + token + ") while your session was stopped: this wake is for that message. " +
		"Envoy keeps a role message for one hour: a message kept for your role reaches this session as an Envoy card that shows kept_at, " +
		"possibly before this task. A requirement a retro finds unmet is yours to put to the person as one decision; " +
		"one that another open child of the same parent carries is pending and goes to no one."
}
