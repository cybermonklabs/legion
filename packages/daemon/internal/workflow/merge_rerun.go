package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A step of a task that stands at its merge runs again there when the task's work changes after
// its last step passed (R13, R24): each step whose pass the change made stale (staleStepPass, over
// the task's joined head moved to the new head) runs again at the new head while the task stays at
// its merge, the issue in merging. The merger keeps its run, is told not to merge, and is told it
// may once each such step passed again at that head (record.PullRequest.MergeRerun). The run again
// is a run of the step's own place, typed with why it runs again and the head it reads up to
// (record.Run.Rerun), in the session of the agent whose pass went stale, and its scope stands the
// task at that step for the run's own reads alone (mergeRerunScope). No second retro opens: the
// task that comes back to its merge after a failure finds its run's retro opened already
// (giveRetroBesideMerge).
//
// One entry point takes a change, its cause and its head (rerunBesideMerge), and the derive
// (settleMergeRerun) does the rest at every settle of the issue: it starts the earliest stale step
// once nothing holds its start, and releases the merger once none is stale and no run again is
// open. The first cause is a new head of the task's own pull request (record.RerunOwnHead).

// standsAtMerge says whether s's task stands running at its merge on a run that selects task
// attestation, read on the task's own scope, not on the scope of a run again beside it.
func standsAtMerge(s TaskScope) bool {
	return s.rerun == nil && s.plan != nil && s.plan.TaskAttestations && s.walk.Stored &&
		s.walk.State == record.TaskRunning && s.walk.Place.Kind == record.PlaceMerge
}

// besideMergeScopeOf is the scope of run (mergeRerunScope) where run runs a step of s's task again
// beside the task's merge (record.MergeRerunRun), and true; false for every other run.
func besideMergeScopeOf(s TaskScope, run record.Run) (TaskScope, bool) {
	if !standsAtMerge(s) {
		return TaskScope{}, false
	}
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok || !record.MergeRerunRun(run, s.issue, task) {
		return TaskScope{}, false
	}
	return mergeRerunScope(s, run.Ref.Place().TaskPlace(), *run.Rerun, run.Ref), true
}

// besideMergeScopeAgain is rs, the scope of a step that runs again beside its task's merge, read
// again from the record in tx: the task's scope at its merge on the issue as it stands now, standing
// at the same step for the same run (mergeRerunScope). scopeAgain refuses such a scope, since a
// writer that reads its task again reads it at its merge.
func (e *Engine) besideMergeScopeAgain(ctx context.Context, tx pgx.Tx, rs TaskScope) (TaskScope, error) {
	s, err := e.mergeScopeOf(ctx, tx, rs)
	if err != nil {
		return TaskScope{}, err
	}
	return mergeRerunScope(s, rs.walk.Place, *rs.rerun, rs.run), nil
}

// mergeScopeOf is the scope of rs's task at its merge, read again from the record in tx
// (scopeAgainOf), with its open run, the merger's.
func (e *Engine) mergeScopeOf(ctx context.Context, tx pgx.Tx, rs TaskScope) (TaskScope, error) {
	return e.scopeAgainOf(ctx, tx, rs.issue.Key, rs.walk.Task)
}

// openBesideMerge is the open run of a step of s's task that runs again beside the task's merge
// (record.MergeRerunRun) among runs, the issue's open runs as the caller read them, and true; false
// where none is open.
func openBesideMerge(s TaskScope, runs []record.Run) (record.Run, bool) {
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok {
		return record.Run{}, false
	}
	for _, run := range runs {
		if record.MergeRerunRun(run, s.issue, task) {
			return run, true
		}
	}
	return record.Run{}, false
}

// besideMergeRunStands says whether run, an open run at a step place of s's task that does not
// stand there, is the run of a step that runs again beside the task's merge (record.MergeRerunRun):
// its place on its task's walk does not end it, and the fact that ends it ends it at once
// (endBesideMergeRun), so the end rule reads it as over only where its issue stands in another
// generation or its tree's root lingers (runOverByStanding). It reads the run's row only where s's
// task stands at its merge.
func (e *Engine) besideMergeRunStands(ctx context.Context, tx pgx.Tx, s TaskScope, run runAt) (bool, error) {
	if run.place.Kind != record.PlaceStep || !standsAtMerge(s) {
		return false, nil
	}
	latest, found, err := e.store.LatestRun(ctx, tx, s.issue.Key, run.place)
	if err != nil || !found {
		return false, err
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	return record.MergeRerunRun(latest, s.issue, task), nil
}

// endBesideMergeRun names end as the end of the run of step, a step of issue's task that runs again
// beside the task's merge, and ends that run now (settleRuns, as a start's settle ends the run of its
// place), so every read of the task's runs later in this fact reads it ended: the derive that starts
// the next step or releases the merger reads it so. The name stays for the fact's settle, which so
// reads the issue (SettleFact, factRuns.named) and derives it (settleAttestations, settleMergeRerun);
// it ends no later run of the same step (runOverByStanding).
func (e *Engine) endBesideMergeRun(ctx context.Context, tx pgx.Tx, issue record.Issue, step standing, end StepEnd) error {
	if err := e.nameEnd(ctx, issue, step, end); err != nil {
		return err
	}
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	return e.settleRuns(ctx, tx, runs, []string{issue.Key}, &runAt{issue: issue.Key, place: step.place})
}

// besideMergeEndedKey is the mark, beside rerunEndedKey's, of a run again beside a merge that a new
// head of its task's work or the merge itself ended (endStaleBesideMerge), so its late report is
// told why (rerunEndedRefusal).
func besideMergeEndedKey(key string) string {
	return key + ":beside-merge"
}

// endedBesideMerge says whether ref is a run again beside a merge that a new head of its task's work
// or the merge itself ended (endStaleBesideMerge): the mark besideMergeEndedKey names. handoff reads
// it where the entry fence refuses the run's late report, which is refused RERUN_ENDED instead, and
// rerunEndedRefusal reads it to say why the run ended.
func (e *Engine) endedBesideMerge(ctx context.Context, tx pgx.Tx, ref record.StepRef) (bool, error) {
	return e.store.Processed(ctx, tx, rerunEndedSource, besideMergeEndedKey(rerunEndedKey(ref)))
}

// endStaleBesideMerge ends run, the open run of a step of s's task that runs again beside the
// task's merge, stopped, where why says the head it reads up to is no longer the head to merge: a
// new head of the task's work, or the merge of its pull request. Its agent is told once, on its own
// claim, and the mark of that tell (rerunEndedSource, besideMergeEndedKey) refuses the run's late
// report RERUN_ENDED (rerunEndedRefusal), as a return ends a run again (endStaleRerun).
func (e *Engine) endStaleBesideMerge(ctx context.Context, tx pgx.Tx, s TaskScope, run record.Run, why string) error {
	rs := mergeRerunScope(s, run.Ref.Place().TaskPlace(), *run.Rerun, run.Ref)
	step, ok := standingStep(rs)
	if !ok {
		return fmt.Errorf("end the run of step %d of task %s of %s beside its merge: no step stands there", run.Ref.Position(), s.walk.Task, s.issue.Key)
	}
	if err := e.endBesideMergeRun(ctx, tx, rs.issue, step, stepStopped); err != nil {
		return err
	}
	key := rerunEndedKey(run.Ref)
	fresh, err := e.store.MarkProcessed(ctx, tx, rerunEndedSource, key)
	if err != nil || !fresh {
		return err
	}
	if _, err := e.store.MarkProcessed(ctx, tx, rerunEndedSource, besideMergeEndedKey(key)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a run of a step again beside its merge ended", "issue", s.issue.Key, "task", s.walk.Task,
		"place", placeWords(rs.walk.Place), "head", run.Rerun.Head, "why", why)
	body := fmt.Sprintf("Legion ended your run of step %d of task %s of %s, which ran again beside its merge to read the work at head %s: %s. "+
		"Your session is unchanged. Stop the work of that run: Legion takes no report of it (RERUN_ENDED). "+
		"Where your step's pass is stale at the head the task's work stands at now, it runs again there in this session.",
		run.Ref.Position(), s.walk.Task, s.issue.Key, run.Rerun.Head, why)
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: run.Role, Claim: run.Claim, Body: body})
}

// rerunBesideMerge is the one entry point of a change of the work of s's task while it stands at
// its merge, of cause, at head: a new head of the task's own pull request pr (record.RerunOwnHead)
// is the one cause. The task's joined head moves to head (record.PlanTask.JoinedHead), which is the
// head the work stands at, so each pass that read another head is stale there (passStale), the
// clean merge of the base that cleanMainMerge will exempt aside. A run again of an earlier head
// ends (endStaleBesideMerge). Where a pass is stale at head, the merger is held at head with one
// message (holdMerger); where none is, a hold of an earlier head is released (releaseMerger). The
// fact's settle starts the run (settleMergeRerun). It does nothing for a task that does not stand
// at its merge, for a pull request that is not the task's own, and for a head the task stands at.
func (e *Engine) rerunBesideMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, cause record.RerunCause, head string) error {
	if !standsAtMerge(s) || pr == nil || head == "" {
		return nil
	}
	own, err := e.ownOfTask(ctx, tx, s, *pr)
	if err != nil || !own {
		return err
	}
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok || task.JoinedHead == head {
		return nil
	}
	if err := e.store.SetJoinedHeads(ctx, tx, s.issue.Key, s.issue.Generation, task.Task, head, task.JoinedInputs); err != nil {
		return err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return err
	}
	if run, open := openBesideMerge(s, runs); open && run.Rerun.Head != head {
		if err := e.endStaleBesideMerge(ctx, tx, s, run, rerunCauseWords(cause, task.Task, head)); err != nil {
			return err
		}
	}
	stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return err
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return err
	}
	moved, _ := stored.TaskOf(task.Task)
	stale, found := staleStepPass(stored, moved, evidence)
	if !found {
		if !pr.MergeRerun.Held() {
			return nil
		}
		pr.MergeRerun.Head, pr.MergeRerun.Cause = head, cause
		return e.releaseMerger(ctx, tx, s, pr)
	}
	return e.holdMerger(ctx, tx, s, pr, record.MergeRerun{Head: head, Cause: cause, Stage: record.MergeRerunHeld}, stale)
}

// rerunCauseWords is what a message says of cause, a change of task's work to head.
func rerunCauseWords(cause record.RerunCause, task, head string) string {
	switch cause {
	case record.RerunOwnHead:
		return fmt.Sprintf("a commit of task %s's own work moved its pull request's head to %s", task, head)
	}
	return fmt.Sprintf("task %s's work moved to head %s (%s)", task, head, cause)
}

// holdMerger writes hold, the hold of the merger of s's task at a head where stale is the earliest
// pass that went stale, on pr (record.PullRequest.MergeRerun), and tells the merger once, on its own
// claim, not to merge until each step whose pass the change made stale passed again at that head.
// One hold stands for one head: a hold of the same head written again tells nothing again, and a
// new head replaces it.
func (e *Engine) holdMerger(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, hold record.MergeRerun, stale record.Attestation) error {
	if pr.MergeRerun != nil && *pr.MergeRerun == hold {
		return nil
	}
	pr.MergeRerun = &hold
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the merger is held while steps run again beside its merge", "issue", s.issue.Key, "task", s.walk.Task,
		"head", hold.Head, "cause", hold.Cause, "firstStep", stale.Position)
	body := fmt.Sprintf("Do not merge pull request %s of %s now: %s after task %s's last step passed, which made the pass of step %d stale (it read %s). "+
		"Each step whose pass that change made stale runs again at %s beside this merge, and Legion tells you once each passed again there: merge only then. "+
		"Keep your session and your run; this message moves nothing.",
		prName(pr.Repo, pr.Number), s.issue.Key, rerunCauseWords(hold.Cause, s.walk.Task, hold.Head), s.walk.Task, stale.Position, stale.ReadHead, hold.Head)
	return e.tellMerger(ctx, tx, s, body)
}

// releaseMerger ends the hold pr records (record.MergeRerunReleased) and tells the merger of s's
// task once, on its own claim, that it may merge at the hold's head: each step whose pass the change
// made stale passed again there. Its caller releases a hold that stands, once.
func (e *Engine) releaseMerger(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	pr.MergeRerun.Stage = record.MergeRerunReleased
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	head := pr.MergeRerun.Head
	e.logOnCommit(ctx, "workflow: the merger is released: every step that ran again beside its merge passed", "issue", s.issue.Key,
		"task", s.walk.Task, "head", head)
	body := fmt.Sprintf("Pull request %s of %s may merge at head %s now: each step of task %s whose pass went stale at that head passed again there. "+
		"Merge it as your task says.", prName(pr.Repo, pr.Number), s.issue.Key, head, s.walk.Task)
	return e.tellMerger(ctx, tx, s, body)
}

// tellMerger tells body to the merger of s's task on its own claim, the claim of its open run
// (taskWorkerOf), as a message to one role (record.CapPrompt).
func (e *Engine) tellMerger(ctx context.Context, tx pgx.Tx, s TaskScope, body string) error {
	merger, err := e.taskWorkerOf(ctx, tx, s, claim.RoleMerger)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleMerger, Claim: merger, Body: body})
}

// mergeRerunHeldRefusal is the 409 MERGE_RERUN_HELD refusal of the merger's completion of task of
// issue while hold, the hold of its merger beside a run again, stands (record.MergeRerunHolds).
func mergeRerunHeldRefusal(issue record.Issue, task string, hold record.MergeRerun) *intake.Refusal {
	return refused("MERGE_RERUN_HELD", fmt.Sprintf("the merger's completion of merging of %s changed nothing: steps of task %s run again at head %s beside this merge, "+
		"since %s. Legion tells you once each passed again there; merge and complete only then.",
		issue.Key, task, hold.Head, rerunCauseWords(hold.Cause, task, hold.Head))).Refusal
}

// settleMergeRerunOf is settleMergeRerun on task of the issue keyed key, each read again in tx: the
// derive after the authorship read of a start of a run again (besideMergeAuthorRead), which wrote
// the task's decision.
func (e *Engine) settleMergeRerunOf(ctx context.Context, tx pgx.Tx, key, task string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	row, ok := stored.TaskOf(task)
	if !ok {
		return nil
	}
	evidence, err := e.store.Attestations(ctx, tx, key, issue.Generation)
	if err != nil {
		return err
	}
	return e.settleMergeRerun(ctx, tx, *issue, stored, row, evidence)
}

// settleMergeRerunsOf is the derive of each task of the issue keyed key that stands at its merge
// (settleMergeRerun), read in tx, for a fact that ends what held such a start and writes no record
// of the issue, so the settle of the fact would not read it (settleAttestations): the close or the
// move of one of its Dispatch children (dispatchIssue, childrenHoldingTaskStart) and a role's agent
// taking a start the daemon gave it (intake.TaskConfirmed, mergerStartQueued). A key of no recorded
// issue, an issue out of the workflow, a run that selects no task attestation, a plan with no task
// at its merge and a tree that lingers derive nothing. The issue, its plan and its evidence are each
// read once, the evidence only where a task stands at its merge, as settleAttestations reads them.
func (e *Engine) settleMergeRerunsOf(ctx context.Context, tx pgx.Tx, key string) error {
	if key == "" {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil || !stored.TaskAttestations || !slices.ContainsFunc(stored.Tasks, record.PlanTask.RunsAtMerge) {
		return err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	evidence, err := e.store.Attestations(ctx, tx, key, issue.Generation)
	if err != nil {
		return err
	}
	for _, task := range stored.Tasks {
		if task.RunsAtMerge() {
			if err := e.settleMergeRerun(ctx, tx, *issue, stored, task, evidence); err != nil {
				return err
			}
		}
	}
	return nil
}

// heldBesideMerge reads task, a task of stored, the plan of issue's run, as the derive beside its
// merge reads it: the scope of the task with its open run, the merger's (scopeOn, attachRun); the
// own pull request of the task (scopePullRequest); the issue's open runs, read once, which the
// caller reads the open run again beside the merge from (openBesideMerge); and whether the hold of
// the merger beside a run again stands on that pull request (record.MergeRerun.Held) at the head
// the task's work stands at (record.PlanTask.JoinedHead). A task that does not stand at its merge
// (standsAtMerge) reads nothing and holds nothing. settleMergeRerun and besideMergeAuthorRead read
// it.
func (e *Engine) heldBesideMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan,
	task record.PlanTask) (s TaskScope, pr *record.PullRequest, open []record.Run, held bool, err error) {
	s, ok := scopeOn(issue, stored, task.Task)
	if !ok || !standsAtMerge(s) {
		return s, nil, nil, false, nil
	}
	if open, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
		return s, nil, nil, false, err
	}
	s.attachRun(open)
	if pr, err = e.scopePullRequest(ctx, tx, s); err != nil || pr == nil {
		return s, pr, open, false, err
	}
	return s, pr, open, pr.MergeRerun.Held() && pr.MergeRerun.Head == task.JoinedHead, nil
}

// settleMergeRerun is the derive of task, a task of stored, the plan of issue's run, while it
// stands at its merge with its merger held (record.MergeRerunHeld) at the head the task's work
// stands at (heldBesideMerge): a run again of that head that is open waits for its report; one of
// an earlier head ends (endStaleBesideMerge); else the earliest step whose pass is stale at that
// head (staleStepPass, over evidence) starts (startMergeRerun), and with none stale the merger is
// released (releaseMerger). It writes nothing of a task's wait (plan_tasks.step_wait): every
// condition that holds the start — an open Dispatch child, the authorship read, the step's agent
// at another step — is read again at each settle of the issue (settleAttestations), so the settle
// after the fact that ends it starts the run, once, since the run it opens is open at the next.
func (e *Engine) settleMergeRerun(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask,
	evidence []record.Attestation) error {
	s, pr, open, held, err := e.heldBesideMerge(ctx, tx, issue, stored, task)
	if err != nil || !held {
		return err
	}
	hold := *pr.MergeRerun
	if run, ok := openBesideMerge(s, open); ok {
		if run.Rerun.Head == hold.Head {
			return nil
		}
		if err := e.endStaleBesideMerge(ctx, tx, s, run, rerunCauseWords(hold.Cause, task.Task, hold.Head)); err != nil {
			return err
		}
	}
	stale, found := staleStepPass(stored, task, evidence)
	if !found {
		return e.releaseMerger(ctx, tx, s, pr)
	}
	return e.startMergeRerun(ctx, tx, s, stale, record.RunRerun{Cause: hold.Cause, Head: hold.Head})
}

// startMergeRerun starts the step at stale's place of s's task, which stands at its merge, again
// at the head rerun names, beside the merge, through the start of every step (enter, startStep,
// started): the step's entry raised on its own row, a run of its place typed with rerun
// (record.Run.Rerun), Dispatch's step record, and a start in the session of the agent the step's
// place names, the agent whose pass went stale. The task stays at its merge, and the merger keeps
// its run. A role the deployment no longer defines stops the task, as a rerun before the merge
// does (rerunStale). It starts nothing, and writes no wait, where the merger's own start is still
// queued (mergerStartQueued: a start of the task's step written now would take that row's place,
// record.Store.EnqueueStart), where an open Dispatch child holds the start
// (childrenHoldingTaskStart), where the step's authorship waits for its read (waitForAuthor, which
// queues that read once), and where the step's agent does a step of another task or another step
// waited for it first (besideMergeAgentBusy): the derive reads each again at the next settle.
func (e *Engine) startMergeRerun(ctx context.Context, tx pgx.Tx, s TaskScope, stale record.Attestation, rerun record.RunRerun) error {
	place := record.TaskPlace{Kind: record.PlaceStep, Position: stale.Position}
	if lost, ok := s.walk.lostAt(place, e.cfg.Deployment); ok {
		return e.stopLostRole(ctx, tx, s, lost, stepStopped)
	}
	if queued, err := e.mergerStartQueued(ctx, tx, s); err != nil || queued {
		return err
	}
	rs := mergeRerunScope(s, place, rerun, record.StepRef{})
	at := rs.workPhase()
	role := rs.walk.endingRole(at)
	open, _, err := e.childrenHoldingTaskStart(ctx, tx, rs, at)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		e.logOnCommit(ctx, "workflow: a step that runs again beside its merge waits for the issue's open children", "issue", s.issue.Key,
			"task", s.walk.Task, "place", placeWords(place), "children", openChildNames(open))
		return nil
	}
	if waits, err := e.waitForAuthor(ctx, tx, &rs, record.WaitedStart{}); err != nil || waits {
		return err
	}
	if busy, err := e.besideMergeAgentBusy(ctx, tx, rs); err != nil || busy {
		return err
	}
	if err := e.clearHandoff(ctx, tx, rs.issue, rs.walk, role); err != nil {
		return err
	}
	pull, err := e.readTaskPull(ctx, tx, rs, taskPull{})
	if err != nil {
		return err
	}
	standing, err := e.standingPart(ctx, tx, rs, nil, pull)
	if err != nil {
		return err
	}
	entry, sent, err := e.enter(ctx, tx, &rs, role, taskReported(rs.issue, standing, "", mergeRerunReason(rs.walk.Task, stale, rerun)), "", false, nil, pull)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a step runs again beside its merge", "issue", s.issue.Key, "task", s.walk.Task,
		"place", placeWords(place), "role", role, "head", rerun.Head, "cause", rerun.Cause)
	return e.started(ctx, tx, rs, role, sent, entry, startMarks{roundNamed: true})
}

// mergerStartQueued says whether a start of the merger of s's task is still queued, its claim not
// yet handed it (record.Store.RoleRun's queued rows of that claim).
func (e *Engine) mergerStartQueued(ctx context.Context, tx pgx.Tx, s TaskScope) (bool, error) {
	merger, err := e.taskWorkerOf(ctx, tx, s, claim.RoleMerger)
	if err != nil || merger == "" {
		return false, err
	}
	run, err := e.store.RoleRun(ctx, tx, merger, s.issue, claim.RoleMerger)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
		return queued.Request.Op == "start" && queued.Request.Task != ""
	}), nil
}

// mergeRerunReason tells a step of task that runs again beside its merge, whose pass stale read
// another head, why it runs again, what to read, where it reports and what a failure does.
func mergeRerunReason(task string, stale record.Attestation, rerun record.RunRerun) string {
	return fmt.Sprintf("Step %d of task %s runs again beside its merge: its pass read head %s, and %s, "+
		"so read what changed from %s to %s, the head the task's work stands at now. The task stays at its merge, and its merger waits for this run. "+
		"A run that only reads what changed pushes no commit, and Legion refuses a pass of this run at any head but %s; "+
		"where what changed needs a change of the work, report a failure, which sends the task back from its merge",
		stale.Position, task, stale.ReadHead, rerunCauseWords(rerun.Cause, task, rerun.Head), stale.ReadHead, rerun.Head, rerun.Head)
}

// besideMergeAgentBusy says whether the agent of rs's step, a step that runs again beside its
// task's merge, works a step of another task (agentBusyIn over the issue's running steps, each run
// again among them) or is the agent a step of the issue waited for first (firstAgentWaiter over
// AgentWaiters, as waitForAgent reads them), so the start waits. It writes no wait: the derive asks
// again at the settle of the fact that frees the agent.
func (e *Engine) besideMergeAgentBusy(ctx context.Context, tx pgx.Tx, rs TaskScope) (bool, error) {
	agents, ok := stepAgentsAt(rs.walk)
	if !ok {
		return false, nil
	}
	running, err := e.running(ctx, tx, rs)
	if err != nil {
		return false, err
	}
	holder, busy := agentBusyIn(running, rs.issue, rs.plan, agents, rs.walk.Task)
	if !busy {
		waiters, err := e.store.AgentWaiters(ctx, tx, rs.issue.Key, rs.issue.Generation)
		if err != nil {
			return false, err
		}
		holder, busy = firstAgentWaiter(waiters, rs.issue, rs.plan, agents)
	}
	if busy {
		e.logOnCommit(ctx, "workflow: a step that runs again beside its merge waits for its agent", "issue", rs.issue.Key, "task", rs.walk.Task,
			"place", placeWords(rs.walk.Place), "agent", agents.name(), "runs", fmt.Sprintf("%s %s", holder.Task, placeWords(holder.Place)))
	}
	return busy, nil
}

// mergeRerunPassed is the pass of rs's step, a step that runs again beside its task's merge, on
// trigger, with handoff, the row of its report (transition): its run ends passed with that report
// now (endBesideMergeRun), and no task moves and no return is counted. The fact's settle, which
// reads the issue for the end this names, runs the next step whose pass is stale at the head, or
// releases the merger (settleAttestations, settleMergeRerun), once the pass's attestation is written.
func (e *Engine) mergeRerunPassed(ctx context.Context, tx pgx.Tx, rs TaskScope, trigger TriggerKind, handoff record.PhaseRow) error {
	step, ok := standingStep(rs)
	if !ok {
		return fmt.Errorf("pass step %d of task %s of %s beside its merge: no step stands there", rs.walk.Place.Position, rs.walk.Task, rs.issue.Key)
	}
	if err := e.endBesideMergeRun(ctx, tx, rs.issue, step, endOfTransition(rs.walk, trigger, step.at, stepSite{}, handoff)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a step that ran again beside its merge passed", "issue", rs.issue.Key, "task", rs.walk.Task,
		"place", placeWords(rs.walk.Place), "head", rs.rerun.Head)
	return nil
}

// returnBesideMerge is the failure of rs's step, a step that runs again beside its task's merge, on
// trigger, which returns the task's work by row, or returns nothing where stops: its run ends failed
// with its report now (endBesideMergeRun), naming the step the work returns to, and the answer is
// the task's scope at its merge, which the failure's move then takes from there as the merger's
// return takes it (transition): the return is counted and the retro beside the merge ends.
func (e *Engine) returnBesideMerge(ctx context.Context, tx pgx.Tx, rs TaskScope, trigger TriggerKind, row Row, stops bool,
	handoff record.PhaseRow) (TaskScope, error) {
	step, ok := standingStep(rs)
	if !ok {
		return TaskScope{}, fmt.Errorf("fail step %d of task %s of %s beside its merge: no step stands there", rs.walk.Place.Position, rs.walk.Task, rs.issue.Key)
	}
	to := stepSite{}
	if !stops {
		to = placeNamed(row.ToPlace, row.To)
	}
	if err := e.endBesideMergeRun(ctx, tx, rs.issue, step, endOfTransition(rs.walk, trigger, step.at, to, handoff)); err != nil {
		return TaskScope{}, err
	}
	e.logOnCommit(ctx, "workflow: a step that ran again beside its merge failed", "issue", rs.issue.Key, "task", rs.walk.Task,
		"place", placeWords(rs.walk.Place), "head", rs.rerun.Head, "returnsTo", placeWords(row.ToPlace))
	s, err := e.mergeScopeOf(ctx, tx, rs)
	if err != nil {
		return TaskScope{}, err
	}
	// The task leaves its merge, so the hold of its merger ends with it: a later merge of the task
	// is judged at its own head, from its own last step's pass.
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil || pr == nil || pr.MergeRerun == nil {
		return s, err
	}
	pr.MergeRerun = nil
	return s, e.putPullRequest(ctx, tx, *pr)
}

// stopFailedBesideMerge stops s's task at its merge where rerun, the run of its step that ran again
// beside that merge, failed with no earlier step of the type implementation to take the work, as an
// ordinary failed step with none stops its task (stopUnreturned), and tells the step's role once.
func (e *Engine) stopFailedBesideMerge(ctx context.Context, tx pgx.Tx, s, rerun TaskScope, trigger TriggerKind, handoff record.PhaseRow) error {
	position := rerun.walk.Place.Position
	role := claim.Role(rerun.walk.Steps[position-1].Role)
	why := fmt.Sprintf("step %d (%s) ran again beside the merge at head %s and failed, and no earlier step of the type implementation can take the work",
		position, role, rerun.rerun.Head)
	said := fmt.Sprintf("task %s of %s was stopped: %s", s.walk.Task, s.issue.Key, why)
	refusal, err := e.stopTask(ctx, tx, s, why, said, endOfTransition(s.walk, trigger, phase.Merging, stepSite{}, handoff), false)
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("stop task %s of %s after its step failed beside its merge: %s", s.walk.Task, s.issue.Key, refusal.Message)
	}
	return e.notice(ctx, tx, s.issue.Key, record.Notice{Kind: "task-stopped", Role: role, Phase: phase.Merging, Reason: said})
}

// mergedWhileRerunHeld is the merge on GitHub of pr, the own pull request of s's task that stands
// at its merge, while the hold of its merger beside a run again stands (record.MergeRerunHeld):
// the daemon submits no merge, and the merger may still merge. Nothing is undone and the merge is
// taken as every merge is (closeMerged); the hold ends unproven (record.MergeRerunMergedUnproven),
// the open run again ends stopped (endStaleBesideMerge), and the issue's architect is told once
// which step never passed again at which head. A merge with no hold standing does nothing here.
func (e *Engine) mergedWhileRerunHeld(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	if !pr.MergeRerun.Held() {
		return nil
	}
	hold := *pr.MergeRerun
	pr.MergeRerun.Stage = record.MergeRerunMergedUnproven
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return err
	}
	position := 0
	if standsAtMerge(s) {
		runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
		if err != nil {
			return err
		}
		if run, open := openBesideMerge(s, runs); open {
			position = run.Ref.Position()
			if err := e.endStaleBesideMerge(ctx, tx, s, run, fmt.Sprintf("its pull request %s merged", prName(pr.Repo, pr.Number))); err != nil {
				return err
			}
		}
	}
	if position == 0 && s.plan != nil {
		evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
		if err != nil {
			return err
		}
		task, _ := s.plan.TaskOf(s.walk.Task)
		if stale, found := staleStepPass(s.plan, task, evidence); found {
			position = stale.Position
		}
	}
	e.warnOnCommit(ctx, "workflow: a pull request merged while its merger was held beside a run again", "issue", s.issue.Key,
		"task", s.walk.Task, "pullRequest", prName(pr.Repo, pr.Number), "head", hold.Head, "step", position)
	return e.notice(ctx, tx, s.issue.Key, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect, Phase: phase.Merging,
		Reason: fmt.Sprintf("pull request %s of %s merged while its merger was held: step %d of task %s, whose pass %s made stale, never passed again at head %s. "+
			"The merge stands and Legion undoes nothing of it.", prName(pr.Repo, pr.Number), s.issue.Key, position, s.walk.Task,
			rerunCauseWords(hold.Cause, s.walk.Task, hold.Head), hold.Head)})
}

// besideMergeScopeOfRole is the scope of the open run of role's step of s's task that runs again
// beside the task's merge (mergeRerunScope), and s itself where none is: a fact of that role's
// step, a review of a reviewer's run again among them, is read on the run's own scope.
func (e *Engine) besideMergeScopeOfRole(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) (TaskScope, error) {
	if !standsAtMerge(s) {
		return s, nil
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return s, err
	}
	run, open := openBesideMerge(s, runs)
	if !open || run.Role != role {
		return s, nil
	}
	return mergeRerunScope(s, run.Ref.Place().TaskPlace(), *run.Rerun, run.Ref), nil
}
