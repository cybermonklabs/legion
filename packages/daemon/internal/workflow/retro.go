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
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The retro of no phase (dispatch://INFRA-5602). An issue Legion started whose last run had no
// retro gets that retro after its close, as a merged issue gets its production check after its
// merge, and on the line of the retro beside the merge the pass of its task's last step opens it
// beside the merger: the close or the move keeps the retro's agent and its session, starts its
// step row, and hands it a task with no phase, fenced on the run's record (record.RunRetro) rather
// than on the issue's phase. Every close of an issue runs through leave, which asks retroAtClose
// once and opens the retro with openRetroAfterClose. The retro ends by its report
// (retroReported), at its bound (retroBoundEnded), at the merger's return out of merging
// (endRetroAtReturn), or at a todo that takes the issue back into work or the start of a next
// change (EndOpenRetro, with its cause, from ReturnToWork, NewRun, rerun_child's among them, and
// StartNextChange), and every end takes one path (finishRetroAfterClose): what the retro kept of
// its issue — its agent's claim and its pod, the issue's own (R17 of dispatch://INFRA-3320) —
// stops there while the issue is still out of Legion's work, and never at a todo, a next change
// or a return, whose claims and pod are the run's that goes on.
//
// A requirement the retro finds unmet goes to the architect of the issue's gate root on its
// Dispatch chain (gateRootTopic), never to a stored tree's root (R15, R18). That architect takes a
// wake of the finding while a retro after the close of an issue it is gate root of is open, and for
// pods.RetroWakeWindow after the last one ended (TakesRetroWake, retroWake), and its issue's own
// cleanup and retention end wait as long, so the claim the wake brings back still has its
// lifecycle (the daemon's cleanupClosedIssue and retentionEnd).

// RetroAfterCloseBound is how long the retro Legion runs after an issue's close may wait for its
// report: 24 hours from the start of the retro's step row, and never sooner. At the bound the
// retro ends as stopped with no rating, its claim is closed, and a later completion is refused
// with the reason (record.RetroEndBound). It is well past the longest retro measured when the
// bound was chosen. No other issue waits for it: the retro holds the claims and the pod of its own
// issue alone.
const RetroAfterCloseBound = 24 * time.Hour

// retroBoundFrom is the bound of a retro of no phase that counts from at: RetroAfterCloseBound
// later, truncated to the microsecond the record keeps.
func retroBoundFrom(at time.Time) time.Time {
	return at.Add(RetroAfterCloseBound).Truncate(time.Microsecond)
}

// retroAgentRole is the role whose agent does issue's retro after its close: the one place that
// chooses it, so the close, the start and the claim the close keeps all name the same agent. It is
// the role that works the retro phase (phase.RoleFor), the implementer.
func (e *Engine) retroAgentRole(issue record.Issue) claim.Role {
	return phase.RoleFor(phase.Retro)
}

// retroAgent is the role (retroAgentRole) and the claim of the agent that does issue's retro of no
// phase, after its close or beside its merge: the one read of that agent, so the close
// (retroAtClose) and the move into merging (giveRetroBesideMerge) name the same agent on the
// retro's step start, on its run's record and in the claim the close spares. The claim is the
// claim of the worker on the role's step (Engine.workerClaim, record.ReadWorkerClaim), which may
// be another role's agent that the step names: the claim retroHoldsRole and stopIssueAfterRetro
// read of a role's worker and compare with the agent the run's record names.
func (e *Engine) retroAgent(ctx context.Context, tx pgx.Tx, issue record.Issue) (claim.Role, claim.Token, error) {
	role := e.retroAgentRole(issue)
	agent, err := e.workerClaim(ctx, tx, issue, role)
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
// (giveRetroBesideMerge), whose task says so (retroBesideMergeTask).
type retroClosePlan struct {
	kind        retroCloseKind
	run         uint64
	role        claim.Role
	agent       claim.Token
	entry       int64
	retroStart  time.Time
	besideMerge bool
}

// handsTask is whether the close hands the retro's agent the task of the retro plan names: a retro
// owed, or one whose start was queued and not delivered. A running retro's turn goes on.
func (p retroClosePlan) handsTask() bool {
	return p.kind == retroCloseOwed || p.kind == retroCloseQueued
}

// retroAtClose is the one answer to whether the close of issue at status owes the retro of its
// newest run, read before the leave stops the issue's task and its claims, so an issue standing in
// its retro is still read there. Only a done owes one, so a move to backlog, icebox or triage
// starts nothing and the later done does. An issue whose key is no issue key records no steps, and
// one with no row in run_retros never started. The newest run that started owes its retro unless a
// retro row of it started before the close, of any result: one that passed, one that moved the
// work back, one stopped, and a retro of no phase of the same run, whether it ended or is still
// open. An issue in its retro, which only a run whose row of run_retros holds retro_beside_merge
// false enters, as migration 20261201090000 wrote it on every row it found (its last step moves it
// there, before its merge; the retro of a run whose row holds true is a task of no phase beside
// its merge, giveRetroBesideMerge), and not held for its children, whose retro has not started,
// has that retro, and the close keeps it rather than owing another: running, or queued and not yet
// delivered, as a start of the agent queued for the retro phase's work says (queuedStartActs: a
// start queued for news alone brings it none). Its bound counts from the start of the retro's row
// that runs, which, in a run whose work went back from an earlier retro, is later than the run's
// first retro start.
//
// A stop keeps an issue's phase (R20 of dispatch://INFRA-3320), so an issue a stop took out of
// work while it stood in its retro still stands there at a later done, with its retro's step
// stopped and its agent suspended for the daemon (leave). That retro is not running: the run had
// it, and the close owes none, as for any run whose retro started.
func (e *Engine) retroAtClose(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) (retroClosePlan, error) {
	if status != record.DoneStatus || !recordsSteps(issue) {
		return retroClosePlan{}, nil
	}
	newest, err := e.store.NewestRunRetro(ctx, tx, issue.Key)
	if err != nil || newest == nil {
		return retroClosePlan{}, err
	}
	role, agent, err := e.retroAgent(ctx, tx, issue)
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
	if queuedStartActs(run, 0, phase.Retro) {
		plan.kind = retroCloseQueued
		return plan, nil
	}
	if run.Claim != nil && run.Claim.State == supervise.StateSuspended && run.Claim.SuspendedBy == supervise.SuspendedByDaemon {
		return retroClosePlan{}, nil
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return retroClosePlan{}, err
	}
	plan.kind, plan.entry = retroCloseRunning, row.Entry
	return plan, nil
}

// openRetroAfterClose opens the retro plan names on issue's run, in the close's transaction and
// after the close wrote the issue out of Legion's work (openRetroOn), on chains, the issue's
// Dispatch chain as the close read it. The walk of the run is read for a retro handed its task
// alone, whose step row and task stand on it.
func (e *Engine) openRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, pr *record.PullRequest, chains *record.Chains) error {
	if plan.kind == retroCloseNone {
		return nil
	}
	var rs TaskScope
	if plan.handsTask() {
		var err error
		if rs, err = e.retroScope(ctx, tx, retroStood(issue, plan.run)); err != nil {
			return err
		}
	}
	return e.openRetroOn(ctx, tx, issue, plan, rs, pr, chains)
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
// task (handRetroTask), on chains, the issue's Dispatch chain. A running retro gets no task: its
// turn goes on, and its completion is taken on its entry. The record writes the tree the issue's
// record stores, for the release before alone.
func (e *Engine) openRetroOn(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, rs TaskScope, pr *record.PullRequest, chains *record.Chains) error {
	stood, w := retroStood(issue, plan.run), rs.walk
	retroStart := plan.retroStart
	if plan.kind == retroCloseOwed {
		step, ok := retroStep(w, stood)
		if !ok {
			return fmt.Errorf("open the retro of %s run %d: the walk of its run holds no retro", issue.Key, plan.run)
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
			return fmt.Errorf("open the retro of %s run %d: its start is not recorded on the run", issue.Key, plan.run)
		}
		retroStart = *run.RetroStartedAt
	}
	bound := retroBoundFrom(retroStart)
	if err := e.store.OpenRetroAfterClose(ctx, tx, issue.Key, plan.run, issue.Tree, e.now().Truncate(time.Microsecond), bound, plan.agent, plan.entry); err != nil {
		return err
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.RetroBound{Generation: plan.run}, bound); err != nil {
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
	return e.handRetroTask(ctx, tx, issue, plan, rs, pr, chains)
}

// handRetroTask hands the agent of the retro plan names its task, on rs, the scope of the retro's
// run (openRetroOn): the task of the retro after the close (retroAfterCloseTask), of the retro
// beside the merge (retroBesideMergeTask), or of a pull request already merged into another
// issue's branch (retroStackedMergeTask), each naming pr, the pull request row its caller hands
// in, nil for none, and the role topic of the architect of the issue's gate root on chains, the
// issue's Dispatch chain (gateRootTopic). Beside the merge pr is the pull request of the task that
// merges, as the move into merging read it (startMove; StartHeldRetro reads it on that task's
// scope, scopePullRequestRow); after a close it is the pull request row the close read. The task
// is composed on rs's walk with its task standing at the retro (retroWalk): neither the close nor
// the move into merging moves the task to its retro, so a walk with plan rows still holds the
// place it stood at then, its merge's on the line of the retro beside the merge, where no step
// runs as retro. The task says what the move into merging does with a merge already made
// (mergeClosesAtMove): a pull request that merged before that move, into no other issue's branch,
// leaves no merger to start, and the move takes the merge at once (closeMerged), so the issue
// waits in verifying for its close while the retro goes on (retroMergedTask); one that merged into
// another issue's branch starts no merger and takes nothing, and the issue stays in merging until
// a person for a root, or a person or its architect for a child, writes done
// (retroStackedMergeTask). A start of the agent names the run and no phase, at the issue's
// generation, as a production check's look names its check: the outbox fences it on the run's
// open retro and on where the issue stands (retroHolds, record.RetroTaskHolds), resumes a
// suspended claim, relaunches a retired one in its kept session and creates one that never
// launched. The start of the retro beside the merge of a run with plan rows names, as the merger's
// start beside it does, the task that merges (record.SuperviseRequest.PlanTask), whose text the
// send reads by it (the daemon's taskText, SentTask), and that task's branch where it is not the
// issue's own (record.SuperviseRequest.Branch). The retro is a task of no phase, so its delivery
// adopts no working copy (supervise's adopts reads the delivery's phase): the start names the
// task's branch for what its delivery says of the branch it works on (supervise.Delivery.BranchOf),
// and the working copy line of the retro's text comes from rs.walk.Branch (taskWorkingCopy, through
// standingPart). A start of a phase names both through nameStartBranch, which reads the one rule
// this reads (record.PlanTask.BranchOf, Walk.Branch), and its delivery adopts that branch's working
// copy.
//
// Before the start of the retro after a close is queued, the issue's own lifecycle is opened under
// the workflow's authority, as admission opens it at the issue's own first start: the claim the
// start creates or resumes binds that lifecycle (R17 of dispatch://INFRA-3320), and an issue whose
// run was started by the first phase of an issue beneath it never started a phase of its own, so
// admission never opened it. A lifecycle that is open stays as it is, and one whose cleanup
// confirmed opens its next epoch. Where the open creates the issue's lifecycle row, the issue's
// tree-unit experiments are settled in the same transaction (TakeTreeDraw), over chains, as
// admission settles them where its start creates that row, so they are drawn once whichever
// creates it. An issue whose lifecycle the operator holds never comes here, since its leave stops
// before the retro (leaveWith). A cleanup reserved and not confirmed, or any other refusal, fails
// the close's fact. The retro beside the merge opens none: its issue is in Legion's work, whose
// own phases opened its lifecycle.
func (e *Engine) handRetroTask(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, rs TaskScope, pr *record.PullRequest, chains *record.Chains) error {
	if !plan.besideMerge {
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return fmt.Errorf("open the retro after the close of %s run %d: %w", issue.Key, plan.run, err)
		}
		lifecycle, err := e.store.OpenIssueLifecycle(ctx, tx, project, issue.Key, treelifecycle.AuthorityWorkflow)
		if err != nil {
			return fmt.Errorf("open the retro after the close of %s run %d: open the issue's own lifecycle: %w", issue.Key, plan.run, err)
		}
		if lifecycle.Created {
			if err := e.TakeTreeDraw(ctx, tx, issue.Key, chains); err != nil {
				return fmt.Errorf("open the retro after the close of %s run %d: settle its tree-unit experiments: %w", issue.Key, plan.run, err)
			}
		}
	}
	stood := rs.issue
	rs.walk = retroWalk(rs.walk)
	at, err := e.standingPart(ctx, tx, stood, rs.walk, standingInputs{})
	if err != nil {
		return err
	}
	topic, err := gateRootTopic(issue, chains)
	if err != nil {
		return err
	}
	var text string
	switch {
	case !plan.besideMerge:
		text = retroAfterCloseTask(stood, at, pr, topic)
	case mergeClosesAtMove(pr, phase.Merging):
		text = retroMergedTask(stood, at, pr, topic)
	// Past the case above, a merge made before merging is one mergeClosesAtMove does not take.
	case record.MergedInMerging(pr, phase.Merging):
		text = retroStackedMergeTask(stood, at, pr, topic, chains.IsRoot(issue.Key))
	default:
		text = retroBesideMergeTask(stood, at, pr, topic)
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: plan.role, Generation: issue.Generation, RetroRun: plan.run, Task: text}
	if plan.besideMerge && rs.walk.Stored {
		start.PlanTask = rs.pullRequestTask()
		if rs.walk.Branch != claim.IssueBranch(issue.Key) {
			start.Branch = rs.walk.Branch
		}
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}

// giveRetroBesideMerge gives the implementer the retro of the run of s's issue as a task of no
// phase, in the move that put s's task, the task that merges, into merging on a run of the retro
// beside the merge (Walk.RetroBesideMerge), where that move is the pass of its task's last step,
// after the merger's start, or the release of a parent held before its merge and its retro
// (StartHeldRetro). It runs as the retro after a close runs (openRetroOn), on the run's record
// (record.RunRetro), with the issue still in Legion's work, and moves no work back and holds
// neither the merge nor the close: the issue's close or stop keeps an open retro's agent and its
// session (retroAtClose, spareRetroAgent in leaveWith), and its report ends it (retroReported).
// The retro's findings go to the architect of the issue's gate root on its Dispatch chain, read
// here once with the issue named (record.ReadChains, gateRootTopic).
//
// A run has one retro (record.RunRetro): its first pass of the last step opens it, owed, with its
// step row and its bound. A retro that already opened on the run — ended by its report, its bound
// or the merger's return, or still open — gets nothing: the next pass of the last step starts the
// merger alone and opens no second retro.
func (e *Engine) giveRetroBesideMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	issue := s.issue
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if run == nil {
		return fmt.Errorf("give the retro beside the merge of %s run %d: the record holds no row of that run", issue.Key, issue.Generation)
	}
	if run.AfterClose() {
		e.logOnCommit(ctx, "workflow: the retro beside the merge of the run already opened; the move into merging gives it nothing", "issue", issue.Key,
			"run", run.Generation, "outcome", run.Outcome, "endedBy", run.EndedBy)
		return nil
	}
	role, agent, err := e.retroAgent(ctx, tx, issue)
	if err != nil {
		return err
	}
	plan := retroClosePlan{kind: retroCloseOwed, run: issue.Generation, role: role, agent: agent, besideMerge: true}
	// The retro's scope is s's, the task that merges, which the move put at its merge, read as the
	// issue stood in its retro (retroStood), whose place on the line of the retro beside the merge is
	// the task's retro place (Walk.PlaceOf), as retroScope reads it at a close.
	rs := s
	rs.issue = retroStood(issue, issue.Generation)
	chains, err := record.ReadChains(ctx, tx, e.store, issue.Project, []string{issue.Key})
	if err != nil {
		return err
	}
	return e.openRetroOn(ctx, tx, issue, plan, rs, pr, chains)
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

// retroWalk is w, the walk of a run whose issue closed before its retro, or whose task stands at
// its merge beside the retro (the retro beside the merge), with its task standing at the retro.
// Neither the close nor the move into merging moves the task to its retro, so a walk with plan
// rows still holds the place its task stood at then, and the retro's task, which standingPart
// composes from where the walk's task stands in the issue's phase (Walk.placeIn), would find no
// retro there. A walk with no plan rows finds the retro on today's line by its phase, and is left
// as it is.
func retroWalk(w Walk) Walk {
	if w.Stored {
		w.Place = record.TaskPlace{Kind: record.PlaceRetro}
	}
	return w
}

// retroScope is the scope of the retro of stood, the issue as it stood in the retro of its run
// (retroStood): the scope of its task that merges (mergingScope), whose retro it is on every line
// (Walk.PlaceOf), read on stood itself. A run with no plan rows is stood itself.
func (e *Engine) retroScope(ctx context.Context, tx pgx.Tx, stood record.Issue) (TaskScope, error) {
	s, err := e.mergingScope(ctx, tx, stood)
	s.issue = stood
	return s, err
}

// gateRootTopic is the Envoy role topic of the architect of issue's gate root on its Dispatch chain
// as chains hold it (record.Chains.StateTree: the issue's gate root while it is in Legion's work,
// and otherwise the nearest issue above it that the daemon records as holding its own gate,
// whatever the status of the issues between them, else the issue itself), the role topic prefix
// and that architect's claim token, as the daemon spells every role topic it publishes to. A
// retro's agent sends what it finds there (R2 of dispatch://INFRA-5602), whichever architect owns
// the issue; no stored tree is read (R15, R18).
func gateRootTopic(issue record.Issue, chains *record.Chains) (string, error) {
	token, err := stepClaim(issue, chains.StateTree(issue.Key), claim.RoleArchitect)
	if err != nil {
		return "", err
	}
	return notify.RoleTopicPrefix + string(token), nil
}

// findingsClause is what the task of a retro whose issue's pull request merged, open or closed,
// says of its findings (R2): one the retro finds unmet goes to the architect of the issue's gate
// root on its role topic, which puts it to the person as one decision, and one that another open
// child of the same parent carries is pending and goes to no one.
func findingsClause(topic string) string {
	return " A requirement this retro finds unmet goes to the architect of this issue's gate root: publish it to " + topic +
		", and that architect puts it to the person as one decision. A requirement that another open child of the same parent carries is pending and goes to no one."
}

// retroAfterCloseTask is the task of the retro after the close of stood's issue (retroTask): the
// issue is closed, the retro moves it nowhere and the retro skill's steps that move work back do
// not apply.
func retroAfterCloseTask(stood record.Issue, at Standing, pr *record.PullRequest, topic string) string {
	return retroTask(stood, at, pr, topic, " This issue is closed: the retro moves it nowhere, and the retro skill's steps that move work back do not apply to it.")
}

// retroBesideMergeTask is the task of the retro beside the merge of stood's issue (retroTask),
// which the pass of its task's last step gives beside the merger's start: the issue is not
// closed, the merger merges its pull request beside the retro, and the retro moves the issue
// nowhere and holds neither the merge nor the close.
func retroBesideMergeTask(stood record.Issue, at Standing, pr *record.PullRequest, topic string) string {
	return retroTask(stood, at, pr, topic, " This issue is not closed: the merger merges its pull request beside this retro. "+
		"The retro moves the issue nowhere and holds neither the merge nor the close.")
}

// retroMergedTask is the task of the retro beside the merge of stood's issue (retroTask) where its
// pull request already merged, into no other issue's branch, before the move into merging
// (mergeClosesAtMove): no merger starts, the move takes the merge (closeMerged), so the issue is
// not closed and waits in verifying until the terms of its close are met (record.CloseWait), and
// the retro moves the issue nowhere and holds no close.
func retroMergedTask(stood record.Issue, at Standing, pr *record.PullRequest, topic string) string {
	return retroTask(stood, at, pr, topic, " This issue is not closed: its pull request merged before the merge's start, so no merger runs, "+
		"and the issue waits in verifying until the terms of its close are met, its checks among them. The retro moves the issue nowhere and holds no close.")
}

// retroStackedMergeTask is the task of the retro beside the merge of stood's issue (retroTask)
// where its pull request already merged into another Legion issue's branch
// (record.MergedInMerging, record.PullRequest.MergedIntoIssueBase): no merger starts, the issue is
// not closed and stays in merging until a person writes done, for a root on its Dispatch chain
// (root, record.Chains.IsRoot), whose close `close_root` refuses once its phase has started, as
// otherIssueBaseReason tells its architect, or until a person or its architect writes done, for a
// child; and the retro moves it nowhere.
func retroStackedMergeTask(stood record.Issue, at Standing, pr *record.PullRequest, topic string, root bool) string {
	closer := "a person or its architect writes done."
	if root {
		closer = "a person writes done: `close_root` refuses it once its phase has started."
	}
	return retroTask(stood, at, pr, topic, " This issue is not closed: its pull request merged into another issue's branch, "+
		"and it stays in merging until "+closer+" The retro moves the issue nowhere.")
}

// retroTask is the task of a retro of no phase, after the close of stood's issue or beside its
// merge: it opens as every retro task does (taskOpening: the working copy line, which every send
// writes again for the process the task goes to, then the continue line), then the standing of its
// run's retro (for a run with plan rows its task and its `Steps:` line), the pull request where the
// issue has one, then what R2 says: where the issue stands and that the retro moves it nowhere
// (stands, its caller's sentences), and where a finding goes (findingsClause, the gate root
// architect's topic), then how the retro is reported. The start that carries it names no phase.
func retroTask(stood record.Issue, at Standing, pr *record.PullRequest, topic, stands string) string {
	text := taskOpening(stood, at) + at.lines
	if pr != nil && pr.Number != 0 {
		text += fmt.Sprintf(" %s: #%d.", pullRequestLabel, pr.Number)
	}
	text += stands + findingsClause(topic) +
		" Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict."
	return text + at.owners
}

// spareRetroAgent adds to spared the claim of the agent of issue's open retro of no phase, where it
// has one: a done issue moved to backlog, icebox or triage, or closed again, keeps its retro after
// the close's agent and its pod while the retro is open, and so does an issue whose stop or close
// finds its retro beside the merge open, which no stop or close holds (giveRetroBesideMerge).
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

// retroReported takes the report of a retro of no phase, after a close or beside the merge
// (intake.RetroReport, which the completion route applies for the claim that serves it): the
// retro's step row ends passed, the rating of the plan is written onto that run's record as a
// retro's completion writes it (rateRetro), the run's record ends passed by the report, and nothing
// writes a status, so the issue stays where it stands. A report of a retro that is not open is
// refused RETRO_NOT_OPEN, naming how it ended, and one from a claim other than the retro's agent
// RETRO_AGENT_MISMATCH; neither writes anything, and each leaves its event unspent. Each text
// names the retro by where the issue stood at the run the report names (record.RetroName), as the
// completion route's refusals do.
func (e *Engine) retroReported(ctx context.Context, tx pgx.Tx, fact intake.RetroReport) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	name := record.RetroName(*issue, fact.Generation)
	run, err := e.store.RunRetro(ctx, tx, fact.Issue, fact.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if run == nil || !run.Open() {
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
	e.logOnCommit(ctx, "workflow: the "+name+" reported", "issue", issue.Key, "run", run.Generation, "agent", run.Agent,
		"rating", fact.PlanRating.Rating)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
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
	run, err := e.store.RunRetro(ctx, tx, fact.Issue, fact.Generation)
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
	ended, _, err := e.stopRetro(ctx, tx, *issue, run.Generation, record.RetroEndBound)
	if err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: the "+name+" ended at its bound with no report", "issue", issue.Key, "run", run.Generation,
		"agent", run.Agent, "bound", *run.BoundAt)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
}

// EndOpenRetro ends issue's open retro of no phase, where it has one, as stopped by cause with no
// rating. A todo (record.RetroEndTodo) takes the issue back into Legion's work, as a return to work
// (ReturnToWork) and a new run (NewRun, rerun_child's among them) each do, and the retro ends
// there, as the task of an open production check's look does (RetireOpenLook). The start of a
// next change (record.RetroEndNextChange, StartNextChange) takes the issue into its next
// generation, which takes no task of the retro beside the merge that went on while the issue
// verified (record.RetroTaskHolds), and that retro ends there. Its step row ends stopped at the
// fact's settle. The end then takes the path every end of a retro of no phase takes
// (finishRetroAfterClose), which stops no claim of the issue and takes no pod of it at either
// cause: those are the work's that goes on. A return and a new run call it on the issue's record
// as it stood before they wrote anything of it, so the walk of the retro's run still holds its
// step; the start of a next change calls it with the record of the next change, written before
// the call. So it reads no generation of issue and ends whatever retro of no phase is open.
func (e *Engine) EndOpenRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, cause record.RetroEndCause) error {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return err
	}
	ended, ok, err := e.stopRetro(ctx, tx, issue, open.Generation, cause)
	if err != nil || !ok {
		return err
	}
	// issue is the record before the return or the new run (ReturnToWork, NewRun) or of the next
	// change (StartNextChange), none of which says where it stood in the retro's run, so the log
	// names the retro by its run and its cause, as record.RetroName names a retro of a run before
	// the issue's own.
	e.logOnCommit(ctx, "workflow: the issue's return to work, new run or next change ended its open retro of no phase", "issue", issue.Key,
		"run", open.Generation, "agent", open.Agent, "cause", cause)
	return e.finishRetroAfterClose(ctx, tx, issue, ended)
}

// endRetroAtReturn ends issue's open retro beside the merge of its current run as stopped by the
// merger's return (record.RetroEndReturn), with no rating, as a todo ends an open retro
// (EndOpenRetro, through stopRetro): any move of the issue out of merging back into its steps ends
// that retro then, its step row ends stopped at the fact's settle, and any queued retro_bound or
// retro start row of that run is dropped from the outbox. A run with no open retro on this
// generation changes nothing.
func (e *Engine) endRetroAtReturn(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil || open.Generation != issue.Generation {
		return err
	}
	ended, ok, err := e.stopRetro(ctx, tx, issue, open.Generation, record.RetroEndReturn)
	if err != nil || !ok {
		return err
	}
	if err := e.store.DropRetroQueued(ctx, tx, issue.Key, open.Generation); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the merger's return ended the open retro beside the merge", "issue", issue.Key, "run", open.Generation, "agent", open.Agent)
	return e.finishRetroAfterClose(ctx, tx, issue, ended)
}

// stopRetro ends the open retro of no phase of issue's run run stopped by cause, with no rating:
// its step row ends stopped at the fact's settle (nameRetroEnd), and the run's record ends stopped
// by cause, answering the row it ended and true, or the zero row and false where the retro is not
// open (record.Store.EndRetroAfterClose). It is the one end of each retro of no phase that no report
// ends: at its bound (retroBoundEnded), at a todo and at a next change's start (EndOpenRetro, with
// its cause), and at the merger's return (endRetroAtReturn). What each end does after it is its
// own, and the path every end takes after that is finishRetroAfterClose.
func (e *Engine) stopRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, run uint64, cause record.RetroEndCause) (record.RunRetro, bool, error) {
	if err := e.nameRetroEnd(ctx, tx, issue, run, stepStopped); err != nil {
		return record.RunRetro{}, false, err
	}
	return e.store.EndRetroAfterClose(ctx, tx, issue.Key, run, e.now(), record.RetroOutcomeStopped, cause)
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

// finishRetroAfterClose is the one path of every end of the retro of no phase of issue, after its
// close or beside its merge, ended the row as that end wrote it: the report (retroReported), the
// bound (retroBoundEnded), a todo and a next change's start (EndOpenRetro), and the merger's return
// (endRetroAtReturn). What the retro kept of the issue stops, for an issue still out of Legion's
// work at its report or its bound (stopIssueAfterRetro). A todo and a next change take the issue
// back into work or into a new run, read alike here, and a return or any end that finds the issue
// in Legion's work finds it so: its claims and its pod are that work's, so none of them stops any
// of them.
//
// Nothing of another issue stops: the retro held the claims and the pod of its own issue alone
// (R17 of dispatch://INFRA-3320). The architect of the issue's gate root, which a finding of the
// retro may wake, is its own issue's: the idle release takes it once its turn ends while that
// issue takes the wake of a retro's finding (pods.IdleView.RetroHolds), and once the hour after
// the last such retro has passed, a claim it still runs in a pod of an issue out of Legion's work
// is the left pod's close's (LeftPodClose), as any claim run after its issue's departure is.
func (e *Engine) finishRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, ended record.RunRetro) error {
	if ended.EndedBy == record.RetroEndTodo || ended.EndedBy == record.RetroEndNextChange || record.InLegionsWork(issue) {
		return nil
	}
	return e.stopIssueAfterRetro(ctx, tx, issue, ended)
}

// stopIssueAfterRetro stops what the retro after issue's close kept of issue, once ended ended it
// by its report or its bound. It closes the retro's agent unless that claim works the role of an
// open production check. The check's close writes the pod suspension if the check is still open.
// Cleanup waits while the issue still takes the wake of a retro's finding.
func (e *Engine) stopIssueAfterRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, ended record.RunRetro) error {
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
	return e.suspendPod(ctx, tx, issue)
}

// TakesRetroWake says whether the architect of issue takes the wake of a retro's finding at now,
// and until when: issue is the gate root, on the Dispatch chain as the copy holds it now
// (record.Chains.StateTree), of an issue whose retro after a close is open, or ended no earlier
// than pods.RetroWakeWindow before now (record.Store.RetroWakes), and the moment answered is the
// latest at which such a retro's hold ends (record.RetroWake.Until). For a retro's issue out of
// Legion's work that gate root is the nearest issue above it that the daemon records as holding
// its own gate, whatever the status of the issues between them: a closed issue between the two
// that never held a gate of its own is never it, whether or not the root is still in Legion's
// work, so the architect the retro's task named at the close is the one that takes the wake. The
// retros are the record's and the gate root each answers to is the chain's, never a stored tree
// (R15). It is the one rule of that wake, which the wake of a released claim (RetroWakeOf), the
// wake of a gate root's architect a role message names (retroWake), the outbox's fence of that
// wake's start and the send of its task (RetroWakeStands), and the issue's own cleanup and
// retention end each read, and the store's pod gate reads its same retros (pods.RetroWakeSQL).
func TakesRetroWake(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, now time.Time) (bool, time.Time, error) {
	wakes, err := records.RetroWakes(ctx, tx, issue.Project, now)
	if err != nil || len(wakes) == 0 {
		return false, time.Time{}, err
	}
	keys := make([]string, len(wakes))
	for i, wake := range wakes {
		keys[i] = wake.Issue
	}
	trees, err := record.StateTreesOf(ctx, tx, records, issue.Project, keys)
	if err != nil {
		return false, time.Time{}, err
	}
	var until time.Time
	for _, wake := range wakes {
		if trees[wake.Issue] == issue.Key && wake.Until.After(until) {
			until = wake.Until
		}
	}
	return !until.IsZero(), until, nil
}

// RetroWakeStands is why the wake of the architect of issue for a retro's finding
// (record.SuperviseRequest.RetroWake) stands no more at now, and "" while it stands: issue is out
// of Legion's work, and it takes such a wake (TakesRetroWake: it is the gate root, on the Dispatch
// chain, of an issue whose retro after a close is open, or ended within the hour Envoy keeps the
// finding's message). An issue back in work starts and wakes its architect itself, and one past
// that hour has nothing more for it to hear. It is the one rule both ends of that wake read: the
// outbox's start of it (internal/daemon's retroWakeHolds) and the send of its task
// (internal/daemon's workflowRuntime.retroWakeHolds, supervise.Deps.RetroWakeHolds), which drops a
// task the issue's return to work, or that hour's end, left on the architect's claim.
func RetroWakeStands(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, now time.Time) (string, error) {
	if record.InLegionsWork(issue) {
		return fmt.Sprintf("the issue runs again (%s, %s)", issue.Phase, issue.Status), nil
	}
	takes, _, err := TakesRetroWake(ctx, records, tx, issue, now)
	if err != nil || takes {
		return "", err
	}
	return "no retro after the close of an issue it is gate root of is open, and the last one ended over an hour ago", nil
}

// retroWake wakes the architect of an issue out of Legion's work whose claim its stop suspended or
// its close retired, on a message somebody published to its role topic while no live session held
// it (a listener's role_message report naming held, a claim that is not released, as the
// listener's report read it: Pods.ClaimByToken): the agent of a retro after a close publishes its
// findings to the architect of its issue's gate root (the nearest issue above it that the daemon
// records as holding its own gate, whatever the status of the issues between them), and the woken
// architect gets the message Envoy kept. It wakes nothing for a claim that is not its issue's own
// architect while that issue takes such a wake (RetroWakeOf: it is the gate root, on the Dispatch
// chain, of an issue whose retro after a close is open, or ended within the hour Envoy keeps the
// message), for a claim in any other state (a release's is wakeReleased's, a live one hears the
// message itself), for an issue back in Legion's work, whose own starts bring its architect back,
// and where such a wake is already queued. The wake is a start of the architect with the wake's
// kind, no phase and no run, marked as a retro's wake (record.SuperviseRequest.RetroWake), which the
// outbox lets past the guard that drops a wake of a claim the daemon suspended.
func (e *Engine) retroWake(ctx context.Context, tx pgx.Tx, held supervise.Claim) error {
	if held.Role != claim.RoleArchitect ||
		!(held.State == supervise.StateSuspended && held.SuspendedBy == supervise.SuspendedByDaemon || held.State == supervise.StateRetired) {
		return nil
	}
	token := held.Token
	issue, err := e.store.Issue(ctx, tx, held.Issue)
	if err != nil || issue == nil || record.InLegionsWork(*issue) {
		return err
	}
	if _, architect, err := RetroWakeOf(ctx, e.store, tx, *issue, token, e.now()); err != nil || !architect {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, token, *issue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	if retroWakeQueued(run) {
		return nil
	}
	wake := wakeRow(*issue, claim.RoleArchitect, pods.WakeRoleMessage, string(token), 0, retroArchitectWakeTask(string(token)))
	wake.RetroWake = true
	e.logOnCommit(ctx, "wake: a message to the architect of a gate root out of Legion's work wakes it while it takes a retro's wake",
		"issue", issue.Key, "architect", token, "state", held.State)
	return e.enqueue(ctx, tx, issue.Key, wake)
}

// retroWakeStart is whether queued is the start of a retro's wake of a gate root's architect
// (retroWake).
func retroWakeStart(queued record.QueuedSupervise) bool {
	return queued.Request.Op == "start" && queued.Request.RetroWake
}

// retroWakeQueued is whether a start of a retro's wake of the architect whose run this is waits in
// the outbox (retroWakeStart).
func retroWakeQueued(run record.RoleRun) bool {
	return slices.ContainsFunc(run.Queued, retroWakeStart)
}

// retroArchitectWakeTask is the task of a gate root's architect woken for a message to its role
// topic token while its issue takes a retro's wake (retroWake): what stopped its session, that a
// retro after the close of an issue it is gate root of ran within the last hour and somebody
// published the message the wake is for, and what a retro's finding asks of it. Its issue is out
// of Legion's work: closed, or moved to backlog, icebox or triage, so the task says it left
// Legion's work and never that it closed. The listener's report names the role and nothing of who
// sent the message, so neither does the task.
func retroArchitectWakeTask(token string) string {
	return "Your issue left Legion's work, and the daemon stopped your session with it. A retro Legion runs after the close of an issue whose gate root is yours ran within the last hour, " +
		"and somebody published a message to your role topic (" + token + ") while your session was stopped: this wake is for that message. " +
		"Envoy keeps a role message for one hour: a message kept for your role reaches this session as an Envoy card that shows kept_at, " +
		"possibly before this task. A requirement a retro finds unmet is yours to put to the person as one decision; " +
		"one that another open child of the same parent carries is pending and goes to no one."
}
