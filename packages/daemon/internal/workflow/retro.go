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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The retro of no phase (dispatch://INFRA-5602). An issue Legion started whose last run had no
// retro gets that retro after its close, and on the line of the retro beside the merge the pass of
// its task's last step opens it beside the merger: the close or move keeps the retro's agent and
// its session, starts its step row, and hands it a task with no phase, fenced on the run's record
// (record.RunRetro) rather than on the issue's phase. Every close of an
// issue runs through leave, which asks retroAtClose once and opens the retro with
// openRetroAfterClose. The retro ends by its report (retroReported), at its bound
// (retroBoundEnded), when its task leaves its merge (endRetroBesideMerge), or at the start of
// a new run of the issue, a todo's or a next change's (EndOpenRetro, with its cause), and every end
// takes one path (finishRetroAfterClose): what the retro kept of its issue stops there while the
// issue is still out of the workflow, and never at a todo, a next change or a return, whose claims
// and pod are the run's; and
// what the tree the retro ran in kept for its retros stops as that tree's own state says
// (stopTreeAfterRetro), the tree read from the ended row rather than from the issue. So a root's
// own todo, which takes its tree back into the workflow before it ends the root's retro (admit's
// readmit), stops nothing of that tree, while a child's todo under a tree that lingers or is past
// its linger, which re-admits the child into a tree of its own, stops the tree it left as a report
// would.

// RetroAfterCloseBound is how long the retro Legion runs after an issue's close may wait for its
// report: 24 hours from the start of the retro's step row, and never sooner. At the bound the
// retro ends as stopped with no rating, its claim is closed, and a later completion is refused
// with the reason (record.RetroEndBound). It is well past the longest retro measured when the
// bound was chosen. The tree's linger does not wait for it: the linger's end applies at its
// deadline and leaves the claims and the workspace of the retro's issue to the end of the tree's
// last open retro (lingerExpired, closeTreeAfterRetros).
const RetroAfterCloseBound = 24 * time.Hour

// retroBoundFrom is the bound of a retro of no phase that counts from at: RetroAfterCloseBound
// later, truncated to the microsecond the record keeps.
func retroBoundFrom(at time.Time) time.Time {
	return at.Add(RetroAfterCloseBound).Truncate(time.Microsecond)
}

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

// retroAgent keeps an existing retro's stored claim. Before its first run, the last implementation
// run of the retro's own task supplies the worker; a task with no implementation gives its retro to
// its owner.
func (e *Engine) retroAgent(ctx context.Context, tx pgx.Tx, s TaskScope) (claim.Role, claim.Token, error) {
	w := retroWalk(s.walk)
	if w.Stored {
		run, ran, err := e.store.LatestRun(ctx, tx, s.issue.Key, record.TaskPlace{Kind: record.PlaceRetro}.StepPlace(w.Task))
		if err != nil {
			return record.PlaceRoleAt(w.Steps, w.Place), "", err
		}
		if ran && run.Ref.Generation() == s.issue.Generation {
			role := run.Role
			if role == "" {
				role = record.PlaceRoleAt(w.Steps, w.Place)
			}
			agent, err := entryWorker(s, role, run)
			return role, agent, err
		}
	}
	step, planned := w.stepAt(w.Place)
	role := record.PlaceRole(record.PlaceRetro, step)
	if ownersRetro(w) {
		agent, err := record.OwnerClaim(s.issue)
		return role, agent, err
	}
	if !planned {
		agent, err := e.taskLastWorker(ctx, tx, s.issue, w.Task, role)
		return role, agent, err
	}
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return role, "", err
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}.StepPlace(w.Task)
	latest, ran, err := e.store.LatestRun(ctx, tx, s.issue.Key, place)
	if err != nil {
		return role, "", err
	}
	agent, err := latestStepWorker(project, s.issue, claim.Role(step.Role), step, latest, ran)
	return role, agent, err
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
	// retroCloseQueued: the issue stands in its retro whose start is queued and not delivered; the
	// task goes out with no phase on the step row the move into retro started.
	retroCloseQueued
)

// retroClosePlan is what a close does for the retro of the issue's run: kind, the run (its
// generation), the role and the claim token of the retro's agent (retroAgent), the phase
// entry of a retro running at the close (0 for every other kind), and when the retro's step row
// started, for a retro already running or queued (the bound counts from it). besideMerge marks the
// plan of a retro the move into merging opens beside the merge rather than a close's
// (giveRetroBesideMerge), whose task says so (retroBesideMergeTask). taken marks a retro beside the
// merge whose move into merging carries the workflow core's take of a merge GitHub already made
// (startMove's take, handMergeEntry), so no merger starts beside it (retroMergedTask). retroRun is
// the latest run of the retro's step, read
// once by retroAtClose, where it is of the plan's run: the run whose pull request a queued
// retro's task names (taskPullRequest), the zero ref for none.
type retroClosePlan struct {
	kind        retroCloseKind
	run         uint64
	task        string
	role        claim.Role
	agent       claim.Token
	entry       int64
	retroStart  time.Time
	retroRun    record.StepRef
	besideMerge bool
	taken       bool
}

// handsTask is whether the close hands the retro's agent the task of the retro plan names: a retro
// owed, or one whose start was queued and not delivered. A running retro's turn goes on.
func (p retroClosePlan) handsTask() bool {
	return p.kind == retroCloseOwed || p.kind == retroCloseQueued
}

func runningRetroAgents(plans []retroClosePlan) []claim.Token {
	var agents []claim.Token
	for _, p := range plans {
		if p.kind == retroCloseRunning {
			agents = spareClaim(agents, p.agent)
		}
	}
	return agents
}

// retroAtClose is the one answer to whether the close of issue at status owes the retro of its
// newest run, read before the close writes the issue done, so an issue standing in its retro is
// still read there. Only a done owes one, so a move to backlog, icebox or triage starts nothing
// and the later done does. An issue whose key is no issue key records no steps, and one with no
// row in run_retros never started. The newest run that started owes its retro unless a retro row
// of it started before the close, of any result: one that passed, one that moved the work back,
// one stopped, and a retro of no phase of the same run, whether it ended or is still open. An
// issue in its retro, which only a run whose row of run_retros holds retro_beside_merge false
// enters, as migration 20261201090000 wrote it on every row it found (its last step moves it
// there, before its merge; the retro of a run whose row holds true is a task of no phase beside
// its merge, giveRetroBesideMerge), and not held for its children, whose retro has not started,
// has that retro, and the close keeps it rather than owing another: running, or queued and not yet
// delivered, as a start of the agent queued for the retro phase's work says (queuedStartActs: a
// start queued for news alone brings it none). Its bound counts from the start of the retro's row
// that runs, which, in a run whose work went back from an earlier retro, is later than the run's
// first retro start.
func (e *Engine) retroAtClose(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) ([]retroClosePlan, error) {
	if status != record.DoneStatus || !recordsSteps(issue) {
		return nil, nil
	}
	newest, err := e.store.NewestRunRetro(ctx, tx, issue.Key)
	if err != nil || newest == nil {
		return nil, err
	}
	stood := retroStood(issue, newest.Generation)
	stored, err := e.store.Plan(ctx, tx, issue.Key, newest.Generation)
	if err != nil {
		return nil, err
	}
	retros, err := e.store.RetrosOfRun(ctx, tx, issue.Key, newest.Generation)
	if err != nil {
		return nil, err
	}
	byTask := make(map[string]record.RunRetro, len(retros))
	for _, retro := range retros {
		if retro.Task == "" {
			// An unattributed legacy retro is not evidence that any particular task owes a new one.
			return nil, nil
		}
		byTask[retro.Task] = retro
	}
	var plans []retroClosePlan
	add := func(rs TaskScope) error {
		retro := byTask[retroKeyOf(rs).Task]
		if retro.RetroHad() && (retro.AfterClose() || newest.Generation != issue.Generation || rs.standsAt() != phase.Retro) {
			return nil
		}
		next, err := e.retroCloseOf(ctx, tx, rs, retro)
		if err == nil {
			plans = append(plans, next)
		}
		return err
	}
	if stored == nil {
		err := add(noPlanScope(stood))
		return plans, err
	}
	for _, task := range stored.Tasks {
		if stored.TaskMerges(task) && (len(stored.Tasks) == 1 || task.Place.Started()) {
			if err := add(scopeOfTask(stood, stored, task)); err != nil {
				return nil, err
			}
		}
	}
	return plans, nil
}

func (e *Engine) retroCloseOf(ctx context.Context, tx pgx.Tx, rs TaskScope, history record.RunRetro) (retroClosePlan, error) {
	issue := rs.issue
	role, agent, err := e.retroAgent(ctx, tx, rs)
	if err != nil {
		return retroClosePlan{}, err
	}
	plan := retroClosePlan{run: issue.Generation, task: retroKeyOf(rs).Task, role: role, agent: agent}
	if !history.RetroHad() {
		plan.kind = retroCloseOwed
		return plan, nil
	}
	w := rs.walk
	plan.retroStart = *history.RetroStartedAt
	if step, ok := retroStep(w, issue); ok {
		latest, ran, err := e.store.LatestRun(ctx, tx, issue.Key, step.place)
		if err != nil {
			return retroClosePlan{}, err
		}
		if ran && !latest.StartedAt.IsZero() {
			plan.retroStart = latest.StartedAt
		}
		if ran && latest.Ref.Generation() == plan.run {
			plan.retroRun = latest.Ref
		}
	}
	run, err := e.store.RoleRun(ctx, tx, agent, issue, role)
	if err != nil {
		return retroClosePlan{}, err
	}
	if queuedStartActs(run, 0, phase.Retro) {
		plan.kind = retroCloseQueued
		return plan, nil
	}
	entry, err := e.entryRunOn(ctx, tx, issue, w, role)
	if err != nil {
		return retroClosePlan{}, err
	}
	plan.kind, plan.entry = retroCloseRunning, entry.Entry.Entry
	return plan, nil
}

// openRetroAfterClose opens the retro plan names on issue's run, in the close's transaction and
// after the close wrote the issue out of the workflow (openRetroOn). The walk of the run is read
// for a retro handed its task alone, whose step row and task stand on it. A run that never started
// a step of its own, a parent whose child started the run, holds no plan rows at its generation,
// and a run's start takes a stored task (record.TaskID): its retro walks the project's default
// steps, as an issue with no plan rows walks today's line, so the default plan of one task is
// written at that generation first (takeFirstPlan, which tells nothing where nothing was passed
// over) and the walk read again on it.
func (e *Engine) openRetrosAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, plans []retroClosePlan) error {
	for _, plan := range plans {
		stood := retroStood(issue, plan.run)
		rs, err := e.retroScope(ctx, tx, stood, plan.task)
		if err != nil {
			return err
		}
		if plan.kind == retroCloseOwed && !rs.walk.Stored {
			if err := e.takeFirstPlan(ctx, tx, stood, nil, nil); err != nil {
				return err
			}
			if rs, err = e.retroScope(ctx, tx, stood, plan.task); err != nil {
				return err
			}
		}
		var pr *record.PullRequest
		if plan.kind == retroCloseQueued && plan.retroRun != (record.StepRef{}) {
			pr, err = e.store.PullRequestRowOfRun(ctx, tx, plan.retroRun)
			if err != nil {
				return err
			}
		}
		if err := e.openRetroOn(ctx, tx, issue, plan, rs, pr); err != nil {
			return err
		}
	}
	return nil
}

// openRetroOn opens the retro plan names on issue's run, on rs, the scope of that run's retro
// (retroScope: the issue as it stood in the retro, retroStood, on the walk of its task that
// merges), which a retro handed its task alone reads: the retro after the close, or the retro
// beside the merge (retroClosePlan.besideMerge), which the move into merging opens
// (giveRetroBesideMerge). A retro owed starts its step row under the agent's claim, at the run's
// retro (startStep, which marks the run's retro started); a retro running or queued at the close
// keeps the row it has. The run's record opens the retro with its bound, RetroAfterCloseBound
// after that row's start, the agent and the entry of a running retro, and a retro_bound row due at
// the bound ends it should nobody report it (retroBoundEnded). A retro owed or queued is handed its
// task (handRetroTask). A running retro gets no task: its turn goes on, and its completion is taken
// on its entry.
func (e *Engine) openRetroOn(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, rs TaskScope, pr *record.PullRequest) error {
	w := rs.walk
	key := record.TaskRetroKey{Issue: issue.Key, Generation: plan.run, Task: plan.task}
	retroStart := plan.retroStart
	if plan.kind == retroCloseOwed {
		step, ok := retroStep(w, rs.issue)
		if !ok {
			return fmt.Errorf("open the retro of %s run %d: the walk of its run holds no retro", issue.Key, plan.run)
		}
		// A beside-merge start shares the merger's decision. After a close, choose the new
		// retro's pull request rather than a row an ended step handed to the close.
		pull := decidedPull(pr)
		if !plan.besideMerge {
			var err error
			if pull, err = e.startPull(ctx, tx, rs, taskPull{}); err != nil {
				return err
			}
		}
		pr = pull.row
		if err := e.startStep(ctx, tx, &rs, step, plan.agent, record.RunEntry{}, pull); err != nil {
			return err
		}
		// The step's start marked the run's retro started at the moment the step row holds
		// (startStep), and the bound counts from that moment.
		run, err := e.store.RetroOfTask(ctx, tx, key)
		if err != nil {
			return err
		}
		if run == nil || run.RetroStartedAt == nil {
			return fmt.Errorf("open the retro of %s run %d: its start is not recorded on the run", issue.Key, plan.run)
		}
		retroStart = *run.RetroStartedAt
	}
	bound := retroBoundFrom(retroStart)
	if err := e.store.OpenTaskRetro(ctx, tx, key, issue.Tree, e.now().Truncate(time.Microsecond), bound, plan.agent, plan.entry); err != nil {
		return err
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.RetroBound{Generation: plan.run, Task: plan.task}, bound); err != nil {
		return err
	}
	opened := "workflow: the retro after the close opened"
	if plan.besideMerge {
		opened = "workflow: the retro beside the merge opened"
	}
	e.logOnCommit(ctx, opened, "issue", issue.Key, "run", plan.run, "agent", plan.agent,
		"bound", bound, "running", plan.kind == retroCloseRunning)
	if !plan.handsTask() {
		return nil
	}
	return e.handRetroTask(ctx, tx, issue, plan, rs, pr)
}

// handRetroTask hands the agent of the retro plan names its task, on rs, the scope of the retro's
// run (openRetroOn): the task of the retro after the close (retroAfterCloseTask), of the retro
// beside the merge (retroBesideMergeTask), or of a pull request already merged into another
// issue's branch, with its own pull request in the standing (readPull). The scope's walk stands at
// the retro without changing the stored task or rewriting the issue's phase. The task says what the move
// into merging does with a merge already made: where the workflow core takes it at that move
// (plan.taken), no merger starts, and the take, early or the issue's last, is the core's, so the task
// says only that (retroMergedTask, or retroLinkedMergedTask where the merge taken is of a linked pull
// request the task merges by, having none of its own: linkedMergeOfTask); where the core takes
// nothing (a link of the issue's set, or this process's boot, holds its last take), the move starts
// the merger (retroBesideMergeTask); one that merged into another issue's
// branch starts no merger and takes nothing, and the issue stays in merging until a person for a
// root, or a person or its architect for a child, writes done, or, after a merge into a join
// branch, whose change is on no base, until a later merge of the task's branch
// (retroStackedMergeTask). A start
// names the run and no phase, at the issue's generation, as a production check's look names its
// check, the claim of the retro's agent where it is not the role's own token
// (record.SuperviseClaimNamed, record.SuperviseRequest.Claim), and the agent of the retro's place
// on the run's walk with its task at the retro (retroWalk, retroAgentID;
// record.SuperviseRequest.Agent), none where the owner does the retro: the retro, after the close
// or beside the merge, runs in the agent of the task's last step of the type implementation, and a
// claim that records another agent's session begins a session of its own for it. The outbox fences
// it on the run's open retro and on where the issue stands (retroHolds, record.RetroTaskHolds),
// resumes a suspended claim, relaunches a retired one in its kept session and creates one that
// never launched. The start of the retro beside the merge of a run with plan rows names, as the
// merger's start beside it does, the task that merges (record.SuperviseRequest.PlanTask), whose
// text the send reads by it (the daemon's taskText, SentTask), and that task's branch where it is
// not the issue's own (record.SuperviseRequest.Branch). The retro is a task of no phase: the start
// names the task's branch for what its delivery says of the branch it works on
// (supervise.Delivery.BranchOf), and the working copy line of the retro's text comes from
// rs.walk.Branch (taskWorkingCopy, through standingPart), with the offer of `legion working-copy`
// after it where that branch is the task's own (workingCopyOffer). A start of a phase names both
// through nameStartBranch, which reads the one rule this reads (record.PlanTask.BranchOf,
// Walk.Branch).
func (e *Engine) handRetroTask(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, rs TaskScope, pr *record.PullRequest) error {
	stood := rs.issue
	rs.walk = retroWalk(rs.walk)
	at, err := e.standingPart(ctx, tx, rs, nil, readPull(pr))
	if err != nil {
		return err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	agent, err := record.SuperviseClaimNamed(project, issue.Key, plan.role, plan.agent)
	if err != nil {
		return fmt.Errorf("the retro's agent %s of %s: %w", plan.agent, issue.Key, err)
	}
	var text string
	switch {
	case !plan.besideMerge:
		topic, err := rootArchitectTopic(issue)
		if err != nil {
			return err
		}
		text = retroAfterCloseTask(stood, at, topic)
	case plan.taken && rs.walk.Stored && pr != nil && pr.Linked && pr.Task == "":
		text = retroLinkedMergedTask(stood, at)
	case plan.taken:
		text = retroMergedTask(stood, at)
	case record.MergedIntoIssueBranch(pr):
		topic, err := rootArchitectTopic(issue)
		if err != nil {
			return err
		}
		text = retroStackedMergeTask(stood, at, topic, pr.Base)
	default:
		text = retroBesideMergeTask(stood, at)
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: plan.role, Claim: agent, Generation: issue.Generation, RetroRun: plan.run,
		Task: text, Agent: retroAgentID(rs.walk)}
	start.PlanTask = plan.task
	if rs.walk.Stored {
		if rs.walk.Branch != claim.IssueBranch(issue.Key) {
			start.Branch = rs.walk.Branch
		}
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}

// giveRetroBesideMerge gives the retro's agent the retro of the run of s's issue as a task of no
// phase, in the move that put s's task, the task that merges, into merging on a run of the retro
// beside the merge (Walk.RetroBesideMerge), where that move is the pass of its task's last step,
// after the merger's start, or the release of a parent held before its merge and its retro
// (StartHeldRetro). taken is that the move carries the workflow core's take of a merge GitHub
// already made, so no merger starts beside the retro (startMove). It runs as the retro after a close
// runs (openRetroOn), on the run's record (record.RunRetro), with the issue still in the workflow,
// and moves no work back and holds neither the merge nor the close: the close keeps an open
// retro's agent and its session (retroAtClose, keptRetroAgents, beginLinger), and its report ends
// it (retroReported).
//
// A run has one retro (record.RunRetro): its first pass of the last step opens it, owed, with its
// step row and its bound. A retro that already opened on the run — ended by its report, its bound
// or the merger's return, or still open — gets nothing: the next pass of the last step starts the
// merger alone and opens no second retro.
func (e *Engine) giveRetroBesideMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, taken bool) error {
	issue := s.issue
	key := retroKeyOf(s)
	run, err := e.store.RetroOfTask(ctx, tx, key)
	if err != nil {
		return err
	}
	if run != nil && run.AfterClose() {
		e.logOnCommit(ctx, "workflow: the retro beside the merge of the run already opened; the move into merging gives it nothing", "issue", issue.Key,
			"run", run.Generation, "outcome", run.Outcome, "endedBy", run.EndedBy)
		return nil
	}
	role, agent, err := e.retroAgent(ctx, tx, s)
	if err != nil {
		return err
	}
	plan := retroClosePlan{kind: retroCloseOwed, run: issue.Generation, task: key.Task, role: role, agent: agent, besideMerge: true, taken: taken}
	// The retro's scope is s's, the task that merges, which the move put at its merge, read as the
	// issue stood in its retro (retroStood), whose place on the line of the retro beside the merge is
	// the task's retro place (Walk.PlaceOf), as retroScope reads it at a close.
	rs := s
	rs.issue = retroStood(issue, issue.Generation)
	return e.openRetroOn(ctx, tx, issue, plan, rs, pr)
}

// retroStood is issue as it stood in the retro of run: at that generation, with no wait on a
// person. The retro's step row, its walk, its task and its rating are all of that run, whichever
// generation the issue has reached since (a todo). It names no phase: the phase the retro's task
// names is its walk's, standing at the retro (retroWalk, Walk.workPhase), and the retro's step is
// named by its place (retroStep).
func retroStood(issue record.Issue, run uint64) record.Issue {
	issue.Generation, issue.Awaiting = run, nil
	return issue
}

// retroStep is the retro's step on w, the walk of issue's run, and false where the walk holds no
// retro or the run's steps are not recorded (stepAt). The retro's place is named, not read from
// where the task stands: on a walk with plan rows the task's stored place is still the step it
// stood at when the issue closed — the implementer's, say, for a child an architect ended mid-run
// — where no step runs as retro. A walk with no plan rows finds the retro on today's line either
// way. The retro's rating is written at the same place (rateRetro).
func retroStep(w Walk, issue record.Issue) (standing, bool) {
	return stepAt(w, issue, placeNamed(record.TaskPlace{Kind: record.PlaceRetro}, phase.Retro))
}

// retroWalk is w, the walk of a run whose issue closed before its retro, or whose task stands at
// its merge beside the retro (the retro beside the merge), with its task standing at the retro.
// Neither the close nor the move into merging moves the task to its retro, so a walk with plan
// rows still holds the place its task stood at then, and the retro's task, which standingPart
// composes from where the walk's task stands (Walk.workPhase, Walk.placeIn), would find no retro
// there. A walk with no plan rows finds the retro on today's line by its phase, and takes the
// retro's place too, so the phase its task names is the retro's (Walk.workPhase). The close moved
// the task done (or left), which record.PhaseAt reads as done whatever its place, so the retro's
// walk stands its task running at the retro: the retro is the work its worker does there. A held
// or stopped task keeps its state, which PhaseAt reads at its place. The walk names the place its
// task stands at, the retro, so no unknown origin of a hold at no act (Walk.HoldOriginUnknown)
// stands beside it: a hold there is from the retro.
func retroWalk(w Walk) Walk {
	w.Place = record.TaskPlace{Kind: record.PlaceRetro}
	w.HoldOriginUnknown = false
	if w.State == record.TaskDone || w.State == record.TaskLeft {
		w.State = record.TaskRunning
	}
	return w
}

func (e *Engine) retroScope(ctx context.Context, tx pgx.Tx, stood record.Issue, task string) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, stood.Key, stood.Generation)
	if err != nil {
		return TaskScope{}, err
	}
	if stored == nil && task == plan.DefaultTask {
		return noPlanScope(stood), nil
	}
	row, ok := stored.TaskOf(task)
	if !ok {
		return TaskScope{}, fmt.Errorf("read retro scope of task %q of %s run %d: the plan holds no such task", task, stood.Key, stood.Generation)
	}
	// The retro is of a task that merged, so its walk ends with the retro and the merge even where
	// a later version made the task merge no more.
	s := scopeOfTask(stood, stored, row)
	if !s.walk.Merges {
		s.walk.Merges = true
		s.walk.walkLine(stored.RetroBesideMerge)
	}
	return s, nil
}

func retroKeyOf(s TaskScope) record.TaskRetroKey {
	task := s.walk.Task
	if task == "" {
		task = plan.DefaultTask
	}
	return record.TaskRetroKey{Issue: s.issue.Key, Generation: s.issue.Generation, Task: task}
}

// rootArchitectTopic is the Envoy role topic of the architect of issue's tree root: the role topic
// prefix and that architect's claim token, as the daemon spells every role topic it publishes to.
// A retro sends its findings there (R2), whichever architect owns the issue, after the issue's
// close and where the issue's pull request merged into another issue's branch, since such an issue
// never reaches a next change (findingsClause).
func rootArchitectTopic(issue record.Issue) (string, error) {
	token, err := stepClaim(issue, issue.Tree, claim.RoleArchitect)
	if err != nil {
		return "", fmt.Errorf("the root architect's topic of %s: %w", issue.Key, err)
	}
	return notify.RoleTopicPrefix + string(token), nil
}

// pendingSiblingClause states the rule for both retro tasks: a requirement another open child of
// the same parent carries stays pending and goes to no one.
const pendingSiblingClause = " A requirement that another open child of the same parent carries is pending and goes to no one."

// findingsClause is what the task of a retro says of its findings (R2) after its issue's close, and
// where its issue's pull request merged into another issue's branch: an unmet requirement goes to
// the tree's root architect on its role topic, which puts it to the person as one decision. The
// task also includes pendingSiblingClause.
func findingsClause(topic string) string {
	return " A requirement this retro finds unmet goes to the tree's root architect: publish it to " + topic +
		", and that architect puts it to the person as one decision." + pendingSiblingClause
}

// openMergedFindingsClause tells the retro of an open issue how to report an unmet requirement and
// what is pending, including when the issue's own pull request has already merged.
const openMergedFindingsClause = " Report an unmet requirement as a defect with the legion tool's report_defect to start this issue's next change." +
	pendingSiblingClause

// retroAfterCloseTask is the task of the retro after the close of stood's issue (retroTask): the
// issue is closed, the retro moves it nowhere and the retro skill's steps that move work back do
// not apply.
func retroAfterCloseTask(stood record.Issue, at Standing, topic string) string {
	return retroTask(stood, at, findingsClause(topic), " This issue is closed: the retro moves it nowhere, and the retro skill's steps that move work back do not apply to it.")
}

// retroBesideMergeTask is the task of the retro beside the merge of stood's issue (retroTask),
// which the pass of its task's last step gives beside the merger's start: the issue is not
// closed, the merger merges its pull request beside the retro, and the retro moves the issue
// nowhere and holds neither the merge nor the close.
func retroBesideMergeTask(stood record.Issue, at Standing) string {
	return retroTask(stood, at, openMergedFindingsClause, " This issue is not closed: the merger merges its pull request beside this retro. "+
		"The retro moves the issue nowhere and holds neither the merge nor the close.")
}

// retroMergedTask is the task of the retro beside the merge of stood's issue (retroTask) where its
// task's pull request already merged, into no other issue's branch, before the move into merging,
// and the workflow core takes that merge at the move (giveRetroBesideMerge's taken): no merger
// starts, and the retro moves the issue nowhere and holds no close. The retro is given before the
// take, which may be early, leaving the issue with its other tasks, or the issue's last, which
// enters verifying, so the task says nothing of where the issue goes.
func retroMergedTask(stood record.Issue, at Standing) string {
	return retroTask(stood, at, openMergedFindingsClause, " The pull request of this retro's task merged before its merge started, so no merger runs. "+
		"The retro moves the issue nowhere and holds no close.")
}

// retroLinkedMergedTask is retroMergedTask where the merge the workflow core takes at the move is
// of a linked pull request of no task, which the task merges by since it has no pull request of its
// own (linkedMergeOfTask), so the task names that linked pull request's merge, not its own.
func retroLinkedMergedTask(stood record.Issue, at Standing) string {
	return retroTask(stood, at, openMergedFindingsClause, " A linked pull request merged before the merge of this retro's task started, and the task has "+
		"no pull request of its own, so no merger runs. The retro moves the issue nowhere and holds no close.")
}

// retroStackedMergeTask is the task of the retro beside the merge of stood's issue (retroTask)
// where its pull request already merged, into base, another Legion issue's branch or a join branch
// (record.MergedInMerging, record.PullRequest.MergedIntoIssueBase): no merger starts, the issue is
// not closed and stays in merging until a person writes done, for a root (claim.IsTreeRoot), whose
// close `close_root` refuses once its phase has started, as otherIssueBaseReason tells its
// architect, or until a person or its architect writes done, for a child; and the retro moves it
// nowhere. After a merge into a join branch the change is on no base, so the retro tells no one to
// write done and says so instead (joinMergeWords). The issue never reaches a next change, so the
// retro sends its findings to the tree's root architect on topic (findingsClause).
func retroStackedMergeTask(stood record.Issue, at Standing, topic, base string) string {
	if claim.JoinedBranch(base) != base {
		return retroTask(stood, at, findingsClause(topic), " This issue is not closed: its pull request merged into the join branch `"+base+"`. "+
			joinMergeWords+" The retro moves the issue nowhere.")
	}
	closer := "a person or its architect writes done."
	if claim.IsTreeRoot(stood.Key, stood.Tree) {
		closer = "a person writes done: `close_root` refuses it once its phase has started."
	}
	return retroTask(stood, at, findingsClause(topic), " This issue is not closed: its pull request merged into another issue's branch, "+
		"and it stays in merging until "+closer+" The retro moves the issue nowhere.")
}

// retroTask is the task of a retro of no phase, after the close of stood's issue or beside its
// merge: it opens as every retro task does (taskOpening: the working copy line, which every send
// writes again for the process the task goes to, then the continue line), then the standing of its
// run's retro (for a run with plan rows its task and its `Steps:` line), the pull requests of its
// task where it has any (Standing.pull: its own and, for the task that works the issue's links,
// each it links), then where the issue stands and that the retro moves it nowhere (stands), and
// where a finding goes (findings, selected by its caller: the root architect's for a closed issue
// or a pull request merged into another issue's branch, report_defect's otherwise), then the
// retro skill and how the retro is reported. The start names no phase.
func retroTask(stood record.Issue, at Standing, findings, stands string) string {
	text := taskOpening(stood, at) + at.lines + at.pull + stands + findings +
		" Follow skill://legion-retro." +
		" Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict."
	return text + at.owners
}

// keptRetroAgents lists each claim that already has, or is about to receive, an open retro.
func (e *Engine) keptRetroAgents(ctx context.Context, tx pgx.Tx, issue record.Issue, plans []retroClosePlan) ([]claim.Token, error) {
	var kept []claim.Token
	for _, plan := range plans {
		kept = spareClaim(kept, plan.agent)
	}
	open, err := e.store.OpenTaskRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	for _, retro := range open {
		kept = spareClaim(kept, retro.Agent)
	}
	return kept, nil
}

// spareClaim adds agent's claim token to spared, once.
func spareClaim(spared []claim.Token, agent claim.Token) []claim.Token {
	if agent != "" && !slices.Contains(spared, agent) {
		spared = append(spared, agent)
	}
	return spared
}

// retroHoldsCheck says whether the claim check's looks run on (checkWorker: the claim of the run of
// the check's role on the check's task at its generation, else the role's own) is the agent of the
// issue's open retro after a close. When both name the same claim, the close or end of the check —
// one whose role is the implementer, which only a check opened before its role was recorded holds,
// since `production_check` takes only `off` or `tester` — stops nothing of it, since the retro's
// end does (finishRetroAfterClose). A check with no worker, of an issue whose key names no claim,
// holds no retro.
func (e *Engine) retroHoldsCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck) (bool, error) {
	open, err := e.store.OpenTaskRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil || len(open) == 0 {
		return false, err
	}
	worker, err := checkWorker(ctx, e.store, tx, issue, check)
	if err != nil {
		return false, err
	}
	return worker != "" && slices.ContainsFunc(open, func(retro record.RunRetro) bool { return retro.Agent == worker }), nil
}

// retroReported takes the report of a retro of no phase, after a close or beside the merge
// (intake.RetroReport, which the completion route applies for the claim that serves it): the
// retro's step row ends passed, the rating of the plan, where the report gives one, is written onto
// that run's own record (rateReportedRetro), the run's record ends passed by the report, and nothing
// writes a status, so the issue stays where it stands. It is taken whatever the tree's linger,
// since the retro runs beside the merge or after the close (refusedLingering is a running issue's).
// A report of a retro that is not open is refused RETRO_NOT_OPEN, naming how it ended, and one from
// a claim other than the retro's agent RETRO_AGENT_MISMATCH; neither writes anything, and each
// leaves its event unspent. A RETRO_NOT_OPEN refusal logs one line naming the issue, the retro's
// task (the report's, else, for a report that names none, the task of the run's newest retro run,
// record.RetroTaskOf) and the run, so its count after a release is read from the log. Each text
// names the retro by where the issue stood at the run the report names
// (record.RetroName), as the completion route's refusals do.
func (e *Engine) retroReported(ctx context.Context, tx pgx.Tx, fact intake.RetroReport) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	name := record.RetroName(*issue, fact.Generation)
	var run *record.RunRetro
	if fact.Task == "" {
		// A report that names no task, from a plugin of the release before, is of its claim's retro
		// on the run, else of the run's newest retro, so a claim that is not that retro's agent is
		// refused as such (RETRO_AGENT_MISMATCH) rather than as no retro open.
		if run, err = e.store.RetroOfAgent(ctx, tx, fact.Issue, fact.Generation, fact.Claim); err == nil && run == nil {
			var task string
			if task, err = record.RetroTaskOf(ctx, tx, fact.Issue, fact.Generation); err == nil && task != "" {
				run, err = e.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: fact.Issue, Generation: fact.Generation, Task: task})
			}
		}
	} else {
		run, err = e.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: fact.Issue, Generation: fact.Generation, Task: fact.Task})
	}
	if err != nil {
		return intake.Result{}, err
	}
	if run == nil || !run.Open() {
		task := fact.Task
		if task == "" {
			if task, err = record.RetroTaskOf(ctx, tx, fact.Issue, fact.Generation); err != nil {
				return intake.Result{}, err
			}
		}
		endedBy := record.RetroEndCause("")
		if run != nil {
			endedBy = run.EndedBy
		}
		e.logOnCommit(ctx, "workflow: a report of a retro that is not open is refused", "issue", fact.Issue, "task", task,
			"run", fact.Generation, "ended_by", endedBy, "claim", fact.Claim, "code", "RETRO_NOT_OPEN")
		result := refused("RETRO_NOT_OPEN", retroNotOpen(fact.Issue, fact.Generation, run, name))
		result.Unspent = true
		return result, nil
	}
	if run.Agent != fact.Claim {
		result := refused("RETRO_AGENT_MISMATCH", fmt.Sprintf("the %s of %s run %d is %s's, not %s's; this report changed nothing",
			name, fact.Issue, fact.Generation, run.Agent, fact.Claim))
		result.Unspent = true
		return result, nil
	}
	if err := e.nameRetroEnd(ctx, *issue, run.Key(), StepEnd{Result: ResultPassed}); err != nil {
		return intake.Result{}, err
	}
	ended, _, err := e.store.EndTaskRetro(ctx, tx, run.Key(), e.now(), record.RetroOutcomePassed, record.RetroEndReport)
	if err != nil {
		return intake.Result{}, err
	}
	rated := 0
	if fact.PlanRating != nil {
		if err := e.rateReportedRetro(ctx, tx, *issue, *run, *fact.PlanRating); err != nil {
			return intake.Result{}, err
		}
		rated = fact.PlanRating.Rating
	}
	// The report is a completion, which marks the issue moved as handoff's does.
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the "+name+" reported", "issue", issue.Key, "run", run.Generation, "agent", run.Agent,
		"rating", rated)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
}

// rateReportedRetro writes rating onto the record of retro, the retro of its task on its run: the
// newest run of that task's retro place on the run (record.Store.LatestRun) carries it, from the
// run's own record, so a later plan that removed the task still rates the run the recorded claim
// served. Where no run of the retro is recorded on its run, the rating goes onto the retro step of
// the task's walk on that run (rateRetro), whose record the write makes where neither its start nor
// its end has landed yet. A task the run's plan no longer holds has no walk: the rating goes onto
// that task's retro place, as the walk would name it, under the role of the retro's own claim's
// newest run of that task on that run (record.Store.RunOfClaim), or the implementer's where that
// run names none, and with no type, as every retro's record (stepOfWalk). A record key that is no
// issue key writes nothing.
func (e *Engine) rateReportedRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, retro record.RunRetro, rating record.PlanRating) error {
	if retro.Task == "" || !recordsSteps(issue) {
		return nil
	}
	stood := retroStood(issue, retro.Generation)
	place := record.TaskPlace{Kind: record.PlaceRetro}.StepPlace(retro.Task)
	run, found, err := e.store.LatestRun(ctx, tx, issue.Key, place)
	if err != nil {
		return err
	}
	if !found || run.Ref.Generation() != retro.Generation {
		stored, err := e.store.Plan(ctx, tx, stood.Key, stood.Generation)
		if err != nil {
			return err
		}
		if _, held := stored.TaskOf(retro.Task); !held && (stored != nil || retro.Task != plan.DefaultTask) {
			own, ran, err := e.store.RunOfClaim(ctx, tx, issue.Key, retro.Generation, retro.Agent)
			if err != nil || !ran || own.Ref.Place().Task != retro.Task {
				return err
			}
			role := stepRole(own.Kept.Role)
			if role == "" {
				role = stepRole(claim.RoleImplementer)
			}
			write := stepWrite(stood, own.Kept.StepExperiment, place, role, "", string(retro.Agent), 0)
			write.PlanRating = &rating
			return e.enqueue(ctx, tx, issue.Key, write)
		}
		s, err := e.retroScope(ctx, tx, stood, retro.Task)
		if err != nil {
			return err
		}
		return e.rateRetro(ctx, tx, s, rating)
	}
	write := stepWrite(stood, run.Kept.StepExperiment, place, stepRole(run.Kept.Role), plan.Type(run.Kept.Type), string(run.Claim),
		run.Ref.Starts())
	write.PlanRating = &rating
	return e.enqueue(ctx, tx, issue.Key, write)
}

// retroNotOpen is why a report of the retro of no phase of issue's run, called name
// (record.RetroName), is refused: no such retro was opened, or it ended, by what and how (run, nil
// for no row of the run).
func retroNotOpen(issue string, generation uint64, run *record.RunRetro, name string) string {
	if run == nil || !run.AfterClose() {
		return fmt.Sprintf("%s run %d has no %s; this report changed nothing", issue, generation, name)
	}
	return fmt.Sprintf("the %s of %s run %d ended %s %s; this report changed nothing", name, issue, generation, run.Outcome, run.EndedHow())
}

// retroBoundEnded is the bound of a retro of no phase coming due (intake.RetroBoundEnded, the
// retro_bound row openRetroOn queued): the retro of the run the fact names, still open, ends
// stopped with no rating, its run's record ends stopped by the bound, and what it kept stops
// (finishRetroAfterClose). Never sooner than the bound: a fact applied before it is a wait until
// then. A retro already ended, or a run with none, changes nothing. Each text names the retro by
// where the issue stood at the run the fact names (record.RetroName).
func (e *Engine) retroBoundEnded(ctx context.Context, tx pgx.Tx, fact intake.RetroBoundEnded) (intake.Result, error) {
	run, err := e.boundRetro(ctx, tx, fact)
	if err != nil || run == nil || !run.Open() {
		return intake.Result{}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	name := record.RetroName(*issue, fact.Generation)
	if e.now().Before(*run.BoundAt) {
		return intake.Result{}, wait.Until(*run.BoundAt, fmt.Sprintf("the %s of %s run %d is bound at %s", name, fact.Issue, fact.Generation, run.BoundAt.Format(time.RFC3339)))
	}
	ended, _, err := e.stopRetro(ctx, tx, *issue, run.Key(), record.RetroEndBound)
	if err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: the "+name+" ended at its bound with no report", "issue", issue.Key, "run", run.Generation,
		"agent", run.Agent, "bound", *run.BoundAt)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
}

func (e *Engine) boundRetro(ctx context.Context, tx pgx.Tx, fact intake.RetroBoundEnded) (*record.RunRetro, error) {
	if fact.Task != "" {
		return e.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: fact.Issue, Generation: fact.Generation, Task: fact.Task})
	}
	retros, err := e.store.RetrosOfRun(ctx, tx, fact.Issue, fact.Generation)
	if err != nil || len(retros) != 1 {
		return nil, err
	}
	return &retros[0], nil
}

// EndOpenRetro ends issue's open retro of no phase, where it has one, as stopped by cause with no
// rating, at the start of a new run of the issue. Admission's re-admission (admit's readmit) and
// the start of a next change (StartNextChange) call it with the record of the new run, written
// before the call; a child's re-entry (ReenterChild) calls it before it writes the new generation,
// with the child's record at the generation it leaves. So it reads no generation of issue and
// ends whatever retro of no phase is open. A todo (record.RetroEndTodo) takes the issue into a new
// run, as a child's re-entry (ReenterChild) and admission's re-admission (admit's readmit) each
// do, and the closed run's retro ends there. So does the task of an open production check's look,
// by one of two paths: a re-entry and a re-admission end it with the check left open
// (RetireOpenLook), and a next change closes the check as not run, which ends it
// (StartNextChange, markCheckClosed, retireLook). The start of a next change
// (record.RetroEndNextChange, StartNextChange) takes the issue into its next generation, which
// takes no task of an earlier run's retro (record.RetroTaskHolds): the retro beside the merge that
// went on while the issue verified, or the retro after the close when a request starts the change
// at done, and that retro ends there. A change the judge of the close starts waits until no run of
// the issue is open (startChangeIfDue), and a retro this release opens keeps its
// step's run open while it is open, so that change's end serves one case alone: a run_retros row
// open with no open run of its step. Where the step's run is open, as at a todo, it ends stopped at
// the fact's settle. The end then takes the path every end of a retro of no phase takes
// (finishRetroAfterClose), which stops no claim of the issue and takes no pod of it at either
// cause: those are the new run's.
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
func (e *Engine) EndOpenRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, cause record.RetroEndCause) error {
	open, err := e.store.OpenTaskRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, retro := range open {
		ended, ok, err := e.stopRetro(ctx, tx, issue, retro.Key(), cause)
		if err != nil {
			return err
		}
		if ok {
			e.logOnCommit(ctx, "workflow: the issue's new run ended an open retro of the run before it",
				"issue", issue.Key, "run", retro.Generation, "task", retro.Task, "agent", retro.Agent, "cause", cause)
			if err := e.finishRetroAfterClose(ctx, tx, issue, ended); err != nil {
				return err
			}
		}
	}
	return nil
}

// endRetroBesideMerge stops issue's open retro beside the merge of key's task on its current run,
// with no rating. Restarting the stopped merge task ends the retro whether the task starts or waits
// for a need. A new plan version also ends the retro if it removes the task or moves the merge
// away from it. The engine's own move out of merging into the task's steps (transition),
// including one that stops the task at a step of a lost role, ends the retro as a return
// (record.RetroEndReturn). A merger's move back through the core (request_backward_move) keeps
// the retro open for its report. When this function stops a retro, its step ends at the fact's
// settle and its queued retro start and bound rows are dropped. A task with no open retro on this
// generation changes nothing, and another task's retro is not touched.
func (e *Engine) endRetroBesideMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, key record.TaskRetroKey, cause record.RetroEndCause) error {
	open, err := e.store.RetroOfTask(ctx, tx, key)
	if err != nil || open == nil || !open.Open() {
		return err
	}
	ended, ok, err := e.stopRetro(ctx, tx, issue, key, cause)
	if err != nil || !ok {
		return err
	}
	if err := e.store.DropTaskRetroQueued(ctx, tx, key); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: its task's leaving its merge ended the open retro beside the merge", "issue", issue.Key,
		"run", open.Generation, "task", key.Task, "agent", open.Agent, "cause", cause)
	return e.finishRetroAfterClose(ctx, tx, issue, ended)
}

// stopRetro ends the open retro of no phase of issue's run run stopped by cause, with no rating:
// its step row ends stopped at the fact's settle (nameRetroEnd), and the run's record ends stopped
// by cause, answering the row it ended and true, or the zero row and false where the retro is not
// open (record.Store.EndRetroAfterClose). It is the one end of each retro of no phase that no report
// ends: at its bound (retroBoundEnded), at a todo and at a next change's start (EndOpenRetro, with
// its cause), and when its task leaves its merge (endRetroBesideMerge). What each end does after
// it is its own, and the path every end takes after that is finishRetroAfterClose.
func (e *Engine) stopRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, key record.TaskRetroKey, cause record.RetroEndCause) (record.RunRetro, bool, error) {
	if err := e.nameRetroEnd(ctx, issue, key, stepStopped); err != nil {
		return record.RunRetro{}, false, err
	}
	return e.store.EndTaskRetro(ctx, tx, key, e.now(), record.RetroOutcomeStopped, cause)
}

// nameRetroEnd names end as the end of the retro step row of issue's run (nameEnd), which the
// fact's settle writes once the run's record no longer holds the row open (runOver).
func (e *Engine) nameRetroEnd(ctx context.Context, issue record.Issue, key record.TaskRetroKey, end StepEnd) error {
	if key.Task == "" || !recordsSteps(issue) {
		return nil
	}
	place := record.TaskPlace{Kind: record.PlaceRetro}.StepPlace(key.Task)
	return e.nameEnd(ctx, retroStood(issue, key.Generation), standing{place: place}, end)
}

// finishRetroAfterClose is the one path of every end of the retro of no phase of issue, after its
// close or beside its merge, ended the row as that end wrote it: the report (retroReported), the
// bound (retroBoundEnded), a todo and a next change's start (EndOpenRetro), and its task's leaving
// its merge (endRetroBesideMerge). What the retro kept of the issue stops first, for an issue still
// out of the workflow at its report or its bound (stopIssueAfterRetro), and for a member of a
// lingering tree at its report or its bound wherever it stands: the linger spared that agent and
// left the pod's suspension to this end (beginLinger), and no idle rule stops a claim of a tree
// that lingers (LeftPodClose), so the claim would stand idle in its pod until the linger ends. A
// todo and a next change take the issue into a new run, and a later version that moves the merge
// of a closed issue takes it back into its work in the same fact (afterVersion's startReady), read
// alike here, and any other end that finds the issue in the workflow finds it in one: its claims
// and its pod are that run's, so none of them stops any of them.
//
// What the tree the retro ran in kept for its retros then stops (stopTreeAfterRetro). That tree is
// the one the ended row names (ended.Tree), never the issue's: a re-admission moves a child into a
// tree of its own, and the tree it left still owes the stop and the close its retros kept. What
// stops follows from that tree's own state alone, whatever ended the retro and wherever its issue
// stands.
func (e *Engine) finishRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, ended record.RunRetro) error {
	root, err := e.store.Issue(ctx, tx, ended.Tree)
	if err != nil {
		return err
	}
	if root == nil {
		return fmt.Errorf("finish the %s of %s run %d: its tree root %s is not recorded", record.RetroName(issue, ended.Generation), issue.Key, ended.Generation, ended.Tree)
	}
	stops := ended.EndedBy != record.RetroEndTodo && ended.EndedBy != record.RetroEndNextChange &&
		ended.EndedBy != record.RetroEndMergeMoved && !InWorkflow(issue)
	if !stops && (ended.EndedBy == record.RetroEndReport || ended.EndedBy == record.RetroEndBound) && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		if stops, err = record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil {
			return err
		}
	}
	if stops {
		if err := e.stopIssueAfterRetro(ctx, tx, issue, *root, ended); err != nil {
			return err
		}
	}
	return e.stopTreeAfterRetro(ctx, tx, *root, ended)
}

// stopIssueAfterRetro stops what the retro after issue's close kept of issue, once ended ended it
// by its report or its bound, root being the tree's root. The retro's agent is done with the
// issue, so its claim is closed (retired, its session kept), by a row naming its role, unless it
// is the claim one of the issue's open production checks runs its looks on (checkWorker: the claim
// of the run of the check's role on the check's task at its generation, else the role's own), the
// claim the check's close stops (closeCheck). A check with no worker spares no claim. The pod goes
// with an IssueSuspend, unless the check is still open: its close writes the suspension.
func (e *Engine) stopIssueAfterRetro(ctx context.Context, tx pgx.Tx, issue, root record.Issue, ended record.RunRetro) error {
	open, err := e.store.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	checks := false
	for _, check := range open {
		worker, err := checkWorker(ctx, e.store, tx, issue, check)
		if err != nil {
			return err
		}
		if checks = worker != "" && worker == ended.Agent; checks {
			break
		}
	}
	retros, err := e.store.OpenTaskRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	agentNeeded := slices.ContainsFunc(retros, func(retro record.RunRetro) bool { return retro.Agent == ended.Agent })
	reason := fmt.Sprintf("the retro after %s's close ended %s", issue.Key, ended.Outcome)
	if slot, ok := ended.Agent.Slot(); ok && !checks && !agentNeeded {
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: claim.Role(slot),
			Generation: issue.Generation, Reason: reason}); err != nil {
			return err
		}
	}
	if len(open) > 0 || len(retros) > 0 {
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
		return fmt.Errorf("stop the tree of %s after the retro of no phase of %s run %d: the record names no end", root.Key, ended.Issue, ended.Generation)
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
	open, err := e.store.OpenProductionChecksOfIssue(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	if len(open) > 0 {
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

// retroWake wakes the architect of a tree root whose claim the tree's close suspended, its own
// exit suspended (listenerWakeExited, for a tree that left the workflow), the linger's end
// retired, or the project release stopped, on a message somebody published to its role topic
// while no live session held it (a listener's role_message report naming held, a claim that is
// not released, as the listener's report read it: Pods.ClaimByToken): the agent of a retro after
// a close of the tree publishes its findings there, and the woken architect gets the message Envoy
// kept. It wakes nothing for a claim that is no tree root's own architect while its tree takes
// such a wake (RetroWakeOf: a retro after a close of the tree open, or the last one ended within
// the hour Envoy keeps the message), for a claim in any other state (an idle release's `released`
// is wakeReleased's, a live one hears the message itself), and where such a wake is already
// queued. The wake is a start of the architect with the wake's kind, no phase and no run, marked
// as a retro's wake (record.SuperviseRequest.RetroWake), which the outbox lets past the guard that
// drops a wake of a claim the daemon suspended.
//
// An architect the project release stopped is woken only while its root is out of the workflow
// (not record.InWorkflow), the test by which the daemon's boot picks the start it gives such a
// claim (startReleaseStopped). There this wake and the boot's start of it (startStoppedRetroWake)
// are one start: whichever is queued first, the other finds it queued and writes none, and a
// release still running holds it until the daemon's next boot. A root still in the workflow, whose
// tree runs while a retro after the close of one of its children is open, takes no such wake: its
// architect is the boot's to start (startStoppedClaim), which counts a queued wake as the claim's
// start (StartFor) and writes none, while the outbox finishes that wake without acting because the
// tree runs (RetroWakeStands), so the architect would stay stopped.
func (e *Engine) retroWake(ctx context.Context, tx pgx.Tx, held supervise.Claim) error {
	suspended := held.State == supervise.StateSuspended && held.SuspendedBy.ByRule()
	if held.Role != claim.RoleArchitect || !suspended && !held.ProjectReleased() && held.State != supervise.StateRetired {
		return nil
	}
	token := held.Token
	root, err := e.store.Issue(ctx, tx, held.Tree)
	if err != nil || root == nil {
		return err
	}
	if held.ProjectReleased() && record.InWorkflow(*root) {
		return nil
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
