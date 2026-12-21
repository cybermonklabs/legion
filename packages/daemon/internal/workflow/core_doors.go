package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The doors below are the engine's writes and reads the workflow core's adapter
// (internal/corerun/workflowcore) carries the core's effects through and loads its state with. They
// take and answer record types alone, since the adapter reaches the engine through an interface of
// its own and imports no internal/workflow: the engine's own tests build that adapter over their
// engine.

// StartStep starts role's step of task on issue, the step the task stands at as the record holds it
// once its move is written, as a move's start does (start): the task its worker is told is composed
// from where the work stands, the report of the step that ended, handoff, the row that report
// completed (startReport), and the move's reason; the entry is raised and the run opened (enter),
// and the start is queued (started), carrying the original owed identity and its opening
// generation. from is the phase the move left and movedBack whether it went back. agentWaitSince is
// the moment the core's await_agent holds the start from where owed is that await's start
// obligation, which the start keeps its wait from (keepStart), and zero otherwise. It answers
// whether it started the step: a step whose role or model the deployment no longer defines starts
// nothing (refuseLostStart), and its obligation stays open.
func (e *Engine) StartStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role, handoff record.PhaseRow,
	from phase.Phase, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return false, err
	}
	if why, named, lost := s.walk.lostWork(s.walk.Place, e.cfg.Deployment); lost {
		return false, e.refuseLostStart(ctx, tx, issue, task, s, why, named, owed, obligationGeneration)
	}
	marks := owedStartMarks(owed, obligationGeneration)
	return true, e.startWith(ctx, tx, s, role, record.WaitedStart{StartReport: startReport(issue, handoff, priorReportsOf(s.walk)), StartReason: reason, StepWaitFrom: from,
		StartMovedBack: movedBack, AgentWaitEffect: agentWaitEffectOf(owed), AgentWaitSince: agentWaitSince}, marks, taskPull{})
}

// refuseLostStart refuses the start of s's step at the place its task stands, whose role or model
// the deployment no longer defines, for why (Walk.lostWork over the engine's deployment, the lookup
// the engine's own lost-role stop reads, so the check and the start cannot disagree on which roles
// and models exist). The daemon still runs (design row 3: one dropped role must not
// stop a whole project): no start is queued and nothing is stopped or held, so the step's
// obligation stays open and the owner can give the step another role (row 2). The refusal, naming
// the role or the model and the deployment's setting, is recorded against the step's owed start
// (record.Store.RecordRefusedStart, the start error StartFailure reads), and the controller is told
// once, in a core obligation notice that names the obligation: a refusal already recorded for the
// owed start tells nothing again. A start that owes no step obligation records and tells nothing,
// and is logged.
func (e *Engine) refuseLostStart(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, s TaskScope, why, role string,
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	setting, again := "roles", "defines the role again"
	if s.walk.planRole(role) != nil {
		setting, again = "models", "lists the model again"
	}
	refusal := fmt.Sprintf("%s; no agent starts for it until the deployment's `%s` setting %s, or the owner gives the step another role", why, setting, again)
	e.logOnCommit(ctx, "workflow: a step's start is refused: the deployment no longer defines its role or model", "issue", issue.Key,
		"task", task, "role", role, "reason", refusal)
	if owed.Kind != obligationStepKind || owed.Episode == 0 {
		return nil
	}
	written, err := e.store.RecordRefusedStart(ctx, tx, issue.Project, issue.Key, obligationGeneration, owed.Episode, refusal)
	if err != nil || !written {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.ControllerNotice{Kind: record.CoreObligationControllerNotice, Reason: refusal, Obligation: &owed})
}

// obligationStepKind is the obligation kind of an owed task or entry (workflow.ObligationStep,
// which the adapter sets on the ref): the one obligation whose start carries an owed effect. A
// start obligation (an await for an agent) has another kind, "start".
const obligationStepKind = "step"

// owedStartMarks is the start's marks of an owed obligation. Only a step obligation's start carries
// an owed effect and its ref: its episode is the owe_task effect the outbox reads back as the task
// that reached its claim (record.SuperviseRequest validate, which requires a start's obligation to
// match its owed effect and its generation). A start obligation (an await for an agent) names no
// owed task; its start carries neither, and the core tracks that obligation in its own table. A
// zero ref carries nothing.
func owedStartMarks(owed record.ObligationRef, obligationGeneration uint64) startMarks {
	if owed.Kind != obligationStepKind || owed.Episode == 0 {
		return startMarks{}
	}
	return startMarks{owedEffect: owed.Episode, obligation: &owed, obligationGeneration: obligationGeneration}
}

// obligationStartKind is the obligation kind of an await for an agent (agent_wait.go opens it): its
// start keeps the effect's id on the task's row, the mark by which the loader reads the wait as the
// core's (workflowcore's agentWaiters).
const obligationStartKind = "start"

// agentWaitEffectOf is the id a start writes to plan_tasks.agent_wait_effect: the episode of a start
// obligation (an await for an agent), 0 for a step obligation or none. KeepWaitedStart writes it
// when the step keeps its wait, and SetStepWait clears it when the wait ends.
func agentWaitEffectOf(owed record.ObligationRef) int64 {
	if owed.Kind == obligationStartKind {
		return owed.Episode
	}
	return 0
}

// StartWaitedStep starts role's step of task id of issue, which waited for its agent, as the start
// the wait kept on the task's row, whole (record.PlanTask.WaitedStart: its report, reason, mark,
// task, pull selection and re-admission), with the marks of owed, the owe_task the workflow core
// made of that wait once the agent was free (its agent_available), and its opening generation. Only
// a step waits for its agent, so the role is the role of a step place.
func (e *Engine) StartWaitedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role, owed record.ObligationRef,
	obligationGeneration uint64,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	row, ok := s.plan.TaskOf(id)
	if !ok {
		return fmt.Errorf("start the waited step of task %s of %s: its plan holds no such task", id, issue.Key)
	}
	agents, _ := stepAgentsAt(s.walk)
	e.logOnCommit(ctx, "workflow: a freed agent starts the step that waited for it", "issue", issue.Key, "tree", issue.Tree, "task", id,
		"place", placeWords(s.walk.Place), "role", role, "agent", agents.name())
	return e.startWaited(ctx, tx, s, role, row.WaitedStart, owedStartMarks(owed, obligationGeneration))
}

// StartHandedStep starts role's step of task id of issue that the engine handed the workflow core
// (CoreEvents.Start) and the core owed at once because the step's agent was free, with the marks of
// owed, that owe_task, and its opening generation: the start whole, as the engine made it in the
// fact this settle ends (handOff: its begun, its caller's marks and the pull request it selected,
// which the start reads no second time), the hand-off giveStarts gives the core on ctx.
func (e *Engine) StartHandedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, role claim.Role,
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	h, ok := ctx.Value(givenStartKey{}).(handOff)
	if !ok || h.issue != issue.Key || h.task != id {
		return fmt.Errorf("start the step of task %s of %s the workflow core owed at once: no start of it is handed to the core", id, issue.Key)
	}
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	owedMarks := owedStartMarks(owed, obligationGeneration)
	marks := h.marks
	marks.owedEffect, marks.obligation, marks.obligationGeneration = owedMarks.owedEffect, owedMarks.obligation, owedMarks.obligationGeneration
	return e.startWith(ctx, tx, s, role, h.begun, marks, h.pull)
}

// TreeWaits says whether issue's tree runs nothing yet for a cause other than its linger, as its
// root stands now: its root waits in the line for the promotion that opens its tree, or another
// rule of the tree's run holds it (record.TreeRunning), or the record holds no root. A root that
// lingers is the linger's (record.TreeLingers), no wait of this.
func (e *Engine) TreeWaits(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil {
		return root == nil, err
	}
	if root.Lingers() {
		return false, nil
	}
	running, err := record.TreeRunning(ctx, e.store, tx, *root, e.cfg.Steps)
	return !running, err
}

// MergeCannotLand says whether issue's own merge can no longer land in its tree's linger (the
// engine's mergeCanLand false), read from the fact the settle follows (factRuns, its closed
// lingers; none where ctx carries no fact). The core reads it only for a merge run while the tree
// lingers, so a tree with no root or a root that does not linger answers true and reads nothing
// more.
func (e *Engine) MergeCannotLand(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil || root == nil || !root.Lingers() {
		return true, err
	}
	runs, ok := ctx.Value(factRunsKey{}).(*factRuns)
	if !ok {
		runs = &factRuns{}
	}
	canLand, err := e.mergeCanLand(ctx, tx, runs, issue, *root)
	return !canLand, err
}

// CloseHeld says whether a merge of issue GitHub already made waits in merging rather than closing
// at the move into merging, as startMove reads it: a link of the issue's set holds its close
// (setHolds), or this process's boot has not yet taken the links of the running issues (awaitsBoot).
func (e *Engine) CloseHeld(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil || len(holds) > 0 {
		return len(holds) > 0, err
	}
	return e.awaitsBoot(ctx, tx)
}

// TellCloseHolds tells issue's architect of each link of its set that holds the close of a merge
// already made and that no notice named yet (setHolds, tellHolds), as the take of that merge at the
// move into merging does; nothing where no link holds, the boot's wait among them.
func (e *Engine) TellCloseHolds(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return err
	}
	return e.tellHolds(ctx, tx, issue, holds)
}

// EnterStep moves task id of issue into place, the place the workflow core chose, whose phase is
// to, through the engine's own move (arrive, then startMove), which every mover shares: the task's
// move, the Dispatch status, the issue's write and its marks; the waits the move ends, the clear of
// the starting role's handoff, the start of the step with the sign-off mark and owed, the core's
// owe_task effect it carries out; the retro beside the merge, the news, the merge forward and the
// take of a merge already made. It enters place and no other: the move's own place is the core's.
// The end of the run the task left is the core's too (its end_step): arrive's naming of that end
// is put back as the core left it. handoff is the report of the step that ended, movedBack whether
// the move went back and reason its reason; agentWaitSince is StartStep's. The core tells the move's
// notices itself, so the move tells none. It answers whether it started the step: where the
// deployment no longer defines the role or model of the step at place, the move stands and nothing
// of the step's start runs (refuseLostStart), so its obligation stays open.
func (e *Engine) EnterStep(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, place record.TaskPlace, to phase.Phase,
	handoff record.PhaseRow, movedBack bool, reason string, owed record.ObligationRef, obligationGeneration uint64, agentWaitSince time.Time,
) (bool, error) {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return false, err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	pull := startPullFrom(s, pr)
	runs, err := factRunsOf(ctx)
	if err != nil {
		return false, err
	}
	left, standing := standingStep(s)
	at := runAt{issue: issue.Key, generation: issue.Generation, place: left.place}
	named, wasNamed := runs.ends[at]
	from, _, err := e.arrive(ctx, tx, &s, coreTrigger(handoff, movedBack), to, place, nil, handoff, pr, reason)
	if err != nil {
		return false, err
	}
	switch {
	case standing && wasNamed:
		runs.ends[at] = named
	case standing:
		delete(runs.ends, at)
	}
	if s.walk.Place != place {
		return false, fmt.Errorf("enter task %s of %s at %v: the engine's move left it at %v", id, issue.Key, place, s.walk.Place)
	}
	if why, lost, refused := s.walk.lostWork(place, e.cfg.Deployment); refused {
		return false, e.refuseLostStart(ctx, tx, issue, id, s, why, lost, owed, obligationGeneration)
	}
	m := owedStartMarks(owed, obligationGeneration)
	move := moveStart{into: to, role: s.walk.endingRole(to), pull: pull, owedEffect: m.owedEffect, obligation: m.obligation,
		obligationGeneration: m.obligationGeneration,
		start: record.WaitedStart{StartReport: startReport(issue, handoff, priorReportsOf(s.walk)), StartReason: reason, StepWaitFrom: from, StartMovedBack: movedBack,
			AgentWaitEffect: agentWaitEffectOf(owed), AgentWaitSince: agentWaitSince}}
	return true, e.startMove(ctx, tx, s, pr, move)
}

// coreTrigger is the trigger of the engine's table a completion of handoff's role would be, which a
// move the core chose names in the engine's journal: the planner's, the implementer's, the tester's
// and the reviewer's own, the architect's sign-off of the owner's acceptance it moved on (the core's
// settle of attestations), and a step's pass or fail for any other role.
func coreTrigger(handoff record.PhaseRow, movedBack bool) TriggerKind {
	switch handoff.Role {
	case claim.RolePlanner:
		return TriggerPlannerCompleted
	case claim.RoleImplementer:
		return TriggerImplementationReady
	case claim.RoleTester:
		if movedBack {
			return TriggerTesterFailed
		}
		return TriggerTesterPassed
	case claim.RoleReviewer:
		if movedBack {
			return TriggerReviewRejected
		}
		return TriggerReviewApproved
	case claim.RoleArchitect:
		if !movedBack {
			return TriggerSignOff
		}
	}
	if movedBack {
		return TriggerStepFailed
	}
	return TriggerStepPassed
}

// SendOwedEntryOfStep sends run's original entry with the exact obligation
// identity and opening generation, then applies the engine's sent-worker hold.
func (e *Engine) SendOwedEntryOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep, run record.Run,
	owed record.ObligationRef, obligationGeneration uint64,
) error {
	s, err := e.ScopeOfStep(ctx, tx, issue, step)
	if err != nil {
		return err
	}
	marks := owedStartMarks(owed, obligationGeneration)
	if err := e.sendOwedEntry(ctx, tx, s, step.Role, run, nil, marks); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s, step.Role, run.Claim, nil)
}

// JudgeClose is the judge of issue's close (judgeClose), which the merger's completion in verifying
// asks again once the record no longer owes it.
func (e *Engine) JudgeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	return e.judgeClose(ctx, tx, issue)
}

// FactOpen says whether ctx carries one of the engine's facts already (OpenFact): the fact of a
// handler whose event the core applies inside it, which that fact settles.
func (e *Engine) FactOpen(ctx context.Context) bool {
	_, ok := ctx.Value(factRunsKey{}).(*factRuns)
	return ok
}

// PutTaskStanding writes issue where its tasks put it once the core moved task, or held it for a
// verifying or released it (putScope): the copy of its phase and hold, and, where that phase is
// another than the copy names, the phase's Dispatch status, its write queued, and the run's mark, as
// a move's write of the issue does.
func (e *Engine) PutTaskStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	_, err = e.putScope(ctx, tx, &s)
	return err
}

// StartReady starts each task of issue's plan that waits and whose needs are done (startReady),
// once the workflow core moved task past its last step, a step of role: the start the engine's own
// move of a task past its last step makes after it (transition), on the trigger a completion of
// role's would be (coreTrigger), naming task as what made the tasks ready. An issue the move put in
// done starts nothing, since that move leaves the workflow instead.
func (e *Engine) StartReady(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) error {
	if issue.Phase == phase.Done {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	return e.startReady(ctx, tx, issue, stored, coreTrigger(record.PhaseRow{Role: role}, false), fmt.Sprintf("task %s passed its last step", task))
}

// NameStepEnd names how the run of the step at place of issue ended, which the fact's settle, or
// the start of the next step before it (settleStart), writes (nameEnd): result, the step place the
// work returns to (nil for none), the handoff record of the completion that ended it, and the commit
// it ended at ("" for the head of the run's pull request).
func (e *Engine) NameStepEnd(ctx context.Context, issue record.Issue, place record.StepPlace, result string, returnedTo *int, report, commit string) error {
	return e.nameEnd(ctx, issue, standing{place: place}, StepEnd{Result: StepResult(result), ReturnedTo: returnedTo, Report: report, Commit: commit})
}

// ReportEndedStep adds report, a completion's handoff record, to the record of ref, a run of task's
// step that a move already ended (reportEndedStep).
func (e *Engine) ReportEndedStep(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ref record.StepRef, report string) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.reportEndedStep(ctx, tx, s, ref, report)
}

// RateRetro writes the retro's rating of the plan onto the record of task's retro (rateRetro).
func (e *Engine) RateRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rating record.PlanRating) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.rateRetro(ctx, tx, s, rating)
}

// RunPullRequest gives run, the open run of the merger of a task of issue, the work of repo#number,
// the task's own pull request that opened while the run works the task's merge (the workflow core's
// run_pull_request, which it emits only where it tells that run's merger of it): the run's task
// names that pull request in place of the one its start named, keeping the rest of what its start
// told (renamedTask), and its selection names repo#number (record.Store.RewriteRunTask). So a claim
// behind the run's entry, sent that entry's task again (sendOwedEntry), and the admission pass's hold
// of it (entryWork) carry the pull request the merger is now to merge. A run whose selection names
// repo#number has its work already. A run whose start named no pull request, or kept no selection
// (record.PullRequestSnapshot.Known), holds no line of one to replace: its task stays as it is,
// logged, and the core's role message tells its merger.
func (e *Engine) RunPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.Run, repo string, number int) error {
	pr, err := e.store.PullRequestRowByNumber(ctx, tx, repo, number)
	if err != nil {
		return err
	}
	if pr == nil {
		return fmt.Errorf("give the merger's run of task %s of %s the work of %s: the record holds no such pull request", run.Ref.Task(), issue.Key, prName(repo, number))
	}
	given := run.Entry.GivenPull
	if given.Known && e.samePullRequest(record.PullRequest{Repo: given.Repo, Number: given.Number}, *pr) {
		return nil
	}
	left := func(why string) error {
		e.logOnCommit(ctx, "workflow: a merger's run is given its task's new pull request's work and its task stays as it is", "issue", issue.Key,
			"task", run.Ref.Task().String(), "entry", run.Entry.Entry, "pullRequest", prName(pr.Repo, pr.Number), "why", why)
		return nil
	}
	if !given.Known || given.Number == 0 {
		return left("its start named no pull request it kept")
	}
	old, err := e.store.PullRequestRowByNumber(ctx, tx, given.Repo, given.Number)
	if err != nil {
		return err
	}
	if old == nil {
		old = &record.PullRequest{Repo: given.Repo, Number: given.Number}
	}
	oldNotes, err := pullRequestNotes(issue, phase.Merging, old)
	if err != nil {
		return err
	}
	notes, err := pullRequestNotes(issue, phase.Merging, pr)
	if err != nil {
		return err
	}
	task, ok := renamedTask(run.Entry.Task, pullRequestPart(phase.Merging, old, scopedPulls{}), oldNotes,
		pullRequestPart(phase.Merging, pr, scopedPulls{}), notes, run.StartCommit)
	if !ok {
		return left("its task holds no line of the pull request its start named, " + prName(old.Repo, old.Number))
	}
	return e.store.RewriteRunTask(ctx, tx, run.Ref, task, record.PullRequestSnapshot{Known: true, Repo: pr.Repo, Number: pr.Number})
}

// ReadMergeStateOnCommit asks GitHub's merge state of the pull request repo#number once the
// transaction on ctx commits, as a reviewer's completion whose read is owed asks it; nothing where
// the deployment reads none.
func (e *Engine) ReadMergeStateOnCommit(ctx context.Context, repo string, number int) {
	if e.cfg.ReadMergeState == nil {
		return
	}
	read := PullRequestKey{Repo: repo, Number: number}
	pg.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
}

// LinkedPullRequests is each open linked pull request issue's roles work beside own, its own pull
// request (nil for none), as the review round reads them (issuePullRequests).
func (e *Engine) LinkedPullRequests(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) ([]record.PullRequest, error) {
	pulls, err := e.issuePullRequests(ctx, tx, issue, own)
	return pulls.scoped, err
}

// LinkedClosed says whether a pull request issue links, other than own (nil for none), ended
// without merging as the issue's: closed without merging, or merged into another issue's branch
// (MergedIntoIssueBase), whose change reaches main only through that branch's merge. Its link is
// not refused and its row is the issue's (setHolds counts a merged or a closed one as holding
// nothing of the close). The merge of a task with no pull request of its own does not finish while
// one is (the workflow core's mergeFinishes): its merger was told to merge it, and the architect is
// told and decides (lastClosed, or the merge's pr-merged-into-base notice).
func (e *Engine) LinkedClosed(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) (bool, error) {
	return e.linkedRowOf(ctx, tx, issue, own, func(row record.PullRequest) bool {
		return row.State == record.PullRequestClosed || row.State == record.PullRequestMerged && row.MergedIntoIssueBase
	})
}

// LinkedMerged says whether a pull request issue links, other than own (nil for none), merged to
// main as the issue's (record.IssueMerged: merged, not into another issue's branch). Its link is
// not refused and its row is the issue's. Where no link holds the close and none ended without
// merging (CloseHeld and LinkedClosed false), every pull request the issue links then merged as the
// issue's merge, which finishes the merge of a task with no pull request of its own at a settle as
// a linked merge's event does (the workflow core's mergeTrigger).
func (e *Engine) LinkedMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest) (bool, error) {
	return e.linkedRowOf(ctx, tx, issue, own, func(row record.PullRequest) bool { return record.IssueMerged(&row) })
}

// linkedRowOf says whether a pull request issue links, its link not refused, whose row is the
// issue's and is not own (nil for none), has a row that holds.
func (e *Engine) linkedRowOf(ctx context.Context, tx pgx.Tx, issue record.Issue, own *record.PullRequest, holds func(record.PullRequest) bool) (bool, error) {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	for _, link := range links {
		if link.Refused != "" {
			continue
		}
		row, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, link.Repo, link.Number)
		if err != nil {
			return false, err
		}
		if row == nil || !holds(*row) || row.Issue != issue.Key || own != nil && e.samePullRequest(*row, *own) {
			continue
		}
		return true, nil
	}
	return false, nil
}

// FinishMerge finishes the merge of task, which stands at its merge with nothing left to merge (the
// workflow core's finish_merge), as the merge of a task's own pull request is taken (takeMerge): the
// task done at its merge and the issue in verifying, or done where its close waits for nothing. The
// merge the move happens at, which the merge snapshot names and the checks read, is repo#number,
// the linked pull request whose merge finished it, where it is a merge of the issue; else the newest
// merge of the run (newestMergeOfRun); else the newest merge of the issue's set by GitHub's merge
// time (newestMergeOfSet), such as a needed task's merge, since the run's reader drops every other
// task's merge where the task that merges holds no pull request of its own; none where nothing of
// the set merged, and then the close records every check not run (record.CloseFacts.NothingMerged).
// A run with no plan rows awaits no merge here (its scope stands at admitted), as for the take of
// its own pull request's merge: the step runs migration leaves no such run in a working phase, and
// the finish is logged and moves nothing.
func (e *Engine) FinishMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, task, repo string, number int) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	if !s.awaitsMerge() {
		e.logOnCommit(ctx, "workflow: the finish of a merge moves nothing: the task's scope awaits no merge", "issue", issue.Key,
			"task", task, "standsAt", s.standsAt())
		return nil
	}
	var pr *record.PullRequest
	if number > 0 {
		if pr, err = e.store.PullRequestRowByNumber(ctx, tx, repo, number); err != nil {
			return err
		}
	}
	if !record.IssueMerged(pr) {
		if pr, err = e.newestMergeOfRun(ctx, tx, s.issue, nil); err != nil {
			return err
		}
	}
	if pr == nil {
		if pr, err = e.newestMergeOfSet(ctx, tx, s.issue.Key); err != nil {
			return err
		}
	}
	holds, err := e.closeMerged(ctx, tx, s, pr, pr)
	if err != nil {
		return err
	}
	if len(holds) > 0 {
		return fmt.Errorf("finish the merge of task %s of %s: %d links of its set hold its close, which the workflow core read as free", task, issue.Key, len(holds))
	}
	return nil
}

// newestMergeOfSet is the merge of the issue keyed key's set (pullRequestSet) with the latest
// GitHub merge time among those that merged as the issue's (record.IssueMerged), nil for none.
func (e *Engine) newestMergeOfSet(ctx context.Context, tx pgx.Tx, key string) (*record.PullRequest, error) {
	set, err := e.pullRequestSet(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	var newest *record.PullRequest
	for i := range set {
		if record.IssueMerged(&set[i]) && (newest == nil || set[i].MergedAt.After(newest.MergedAt)) {
			newest = &set[i]
		}
	}
	return newest, nil
}

// PutLinkedDecision writes decision, nil for none, as the review decision the linked pull request
// repo#number holds of its own, as the reviewer's start clears it (clearLinkedDecisions) and a stuck
// round's told mark writes it.
func (e *Engine) PutLinkedDecision(ctx context.Context, tx pgx.Tx, repo string, number int, decision *record.ReviewDecision) error {
	pr, err := e.pullRequest(ctx, tx, repo, number)
	if err != nil || pr == nil {
		return err
	}
	pr.ReviewDecision = decision
	return e.putPullRequest(ctx, tx, *pr)
}

// HeadChecks is the line of each check run GitHub reported on pr's head (headChecks).
func (e *Engine) HeadChecks(pr record.PullRequest) string { return headChecks(pr) }

// ProvenReview is the head run proves a review read (provenReview), "" for none: the head
// reviewHistoryRow credits from before the review history to such a run.
func (e *Engine) ProvenReview(run record.Run) string { return provenReview(run) }

// TaskWorker is the claim of the worker on role's step of task on issue (taskWorkerOf): the claim of
// the task's open run of role where it is the project's, else the role's own claim.
func (e *Engine) TaskWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return "", err
	}
	return e.taskWorkerOf(ctx, tx, s, role)
}

// ChildrenOpen is each open Dispatch child under issue that holds a phase's start (childrenOpen).
func (e *Engine) ChildrenOpen(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]record.OpenChild, error) {
	return e.childrenOpen(ctx, tx, issue, nil)
}

// AwaitChildren holds the start of start, the phase of the place the workflow core moved task id
// to, on issue's wait on its open children, as holdForChildren does after its move: the wait keeps
// the task that start would have given, built on the report of the step that ended, handoff, at
// the standing of the work there, with the start's pull request and the fact's re-admission; the
// issue is written where its tasks put it, the pod's backstops cancelled and the merge forward
// dropped as awaitChildren does (holdChildrenWait). from is the phase the move left and movedBack
// whether it went back. The core tells the awaiting-children notice itself, so this tells none.
func (e *Engine) AwaitChildren(ctx context.Context, tx pgx.Tx, issue record.Issue, id string, start, from phase.Phase, handoff record.PhaseRow,
	movedBack bool,
) error {
	s, err := e.scopeOf(ctx, tx, issue, id)
	if err != nil {
		return err
	}
	open, err := e.childrenOpen(ctx, tx, issue, nil)
	if err != nil {
		return err
	}
	pull, err := e.startPull(ctx, tx, s, startPullFrom(s, nil))
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, nil, pull)
	if err != nil {
		return err
	}
	var trigger TriggerKind
	if from == phase.Reviewing {
		trigger = TriggerReviewApproved
		if movedBack {
			trigger = TriggerReviewRejected
		}
	}
	return e.holdChildrenWait(ctx, tx, s, from, childrenHold{Start: start, Task: task(s.issue, at, handoff, ""), TaskPull: pull.snapshot(),
		Cause: heldCause(trigger, from, handoff.Role, record.Notice{}, ""), Open: open, Summary: handoff.Summary, Verdict: handoff.Verdict,
		Readmission: readmissionIn(ctx, issue.Key)}, false)
}

// RecordPass counts the core's move of task back from from to to as a move back does (recordPass):
// the task's pass and the move's pair, unless an open merge forward of the head excuses it, and
// each deployment hook that counts it fires, unless waiting, the move's start held by an open
// child.
func (e *Engine) RecordPass(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, from, to phase.Phase, waiting bool) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	return e.recordPass(ctx, tx, s, from, to, pr, waiting)
}

// AttestationReport is the report of row, an attesting step's completion, as a return of its failed
// input and the late report of a rejected review tell it (attestationReport).
func (e *Engine) AttestationReport(issue record.Issue, row record.PhaseRow) string {
	return attestationReport(issue, row)
}

// Enqueue queues payload for issue now, as the engine queues each of its own rows (enqueue).
func (e *Engine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	return e.enqueue(ctx, tx, issue, payload)
}
