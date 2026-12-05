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

// The retro after a close (dispatch://INFRA-5602). An issue Legion started whose last run had no
// retro gets that retro after its close, as a merged issue gets its production check after its
// merge: the close keeps the retro's agent and its session, starts its step row, and hands it a
// task with no phase, fenced on the run's record (record.RunRetro) rather than on the issue's
// phase, since a closed issue is out of Legion's work. Every close of an issue runs through leave,
// which asks retroAtClose once and opens the retro with openRetroAfterClose. The retro ends by its
// report (retroReported), at its bound (retroBoundEnded) or at a todo that takes the issue back
// into work (EndOpenRetro, from ReturnToWork and NewRun, rerun_child's among them), and every one
// of the three ends takes one path (finishRetroAfterClose): what the retro kept of its issue — its
// agent's claim and its pod, the issue's own (R17 of dispatch://INFRA-3320) — stops there while
// the issue is still out of Legion's work, and never at a todo, whose claims and pod are the run's
// that goes on.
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
	// retroCloseQueued: the issue stands in its retro whose start is queued and not delivered; the
	// task goes out with no phase on the step row the move into retro started.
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
// newest run, read before the leave stops the issue's task and its claims, so an issue standing in
// its retro is still read there. Only a done owes one, so a move to backlog, icebox or triage
// starts nothing and the later done does. An issue whose key is no issue key records no steps, and
// one with no row in run_retros never started. The newest run that started owes its retro unless a
// retro row of it started before the close, of any result: one that passed, one that moved the
// work back, one stopped, and a retro after an earlier close of the same run, whether it ended or
// is still open. An issue in its retro (not held for its children, whose retro has not started)
// has that retro, and the close keeps it rather than owing another: running, or queued and not yet
// delivered, as a start of the agent queued for the retro phase's work says (queuedStartActs: a
// start queued for news alone brings it none). Its bound counts from the start of the retro's row
// that runs now, which, in a run whose work went back from an earlier retro, is later than the
// run's first retro start.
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
	run, err := e.store.RoleRun(ctx, tx, agent, issue.Key, role, issue.Generation)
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
// after the close wrote the issue out of Legion's work. A retro owed starts its step row under the
// agent's claim, at the run's retro (startStep, which marks the run's retro started); a retro
// running or queued at the close keeps the row it has. The run's record opens the retro with its
// bound, RetroAfterCloseBound after that row's start, the agent and the entry of a running retro,
// and a retro_bound row due at the bound ends it should nobody report it (retroBoundEnded). A
// retro owed or queued is handed its task (retroAfterCloseTask, which names pr, the issue's pull
// request row as the close read it, nil for none, and the role topic of the architect of the
// issue's gate root on chains, the issue's Dispatch chain as the close read it) by a start of its
// agent that names the run and no phase, at the issue's generation, as a production check's look
// names its check: the outbox fences it on the run's open retro, resumes a suspended claim,
// relaunches a retired one in its kept session and creates one that never launched. A running
// retro gets no task: its turn goes on, and its completion is taken on its entry. The walk of the
// run is read for a retro handed its task alone, whose step row and task stand on it. The record
// writes the tree the issue's record stores, for the release before alone.
//
// Before that start is queued, the issue's own lifecycle is opened under the workflow's authority,
// as admission opens it at the issue's own first start: the claim the start creates or resumes
// binds that lifecycle (R17 of dispatch://INFRA-3320), and an issue whose run was started by the
// first phase of an issue beneath it never started a phase of its own, so admission never opened
// it. A lifecycle that is open stays as it is, and one whose cleanup confirmed opens its next
// epoch. Where the open creates the issue's lifecycle row, the issue's tree-unit experiments are
// settled in the same transaction (TakeTreeDraw), over chains, as admission settles them where its
// start creates that row, so they are drawn once whichever creates it. An issue whose lifecycle
// the operator holds never comes here, since its leave stops before the retro (leaveWith). A
// cleanup reserved and not confirmed, or any other refusal, fails the close's fact.
func (e *Engine) openRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, pr *record.PullRequest, chains *record.Chains) error {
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
	at, err := e.standingPart(ctx, tx, stood, retroWalk(w), standingInputs{})
	if err != nil {
		return err
	}
	topic, err := gateRootTopic(issue, chains)
	if err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: plan.role, Generation: issue.Generation,
		RetroRun: plan.run, Task: retroAfterCloseTask(stood, at, pr, topic)})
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

// retroAfterCloseTask is the task of the retro after the close of stood's issue: it opens as every
// retro task does (taskOpening: the working copy line, which every send writes again for the
// process the task goes to, then the continue line), then the standing of its run's retro (for a
// run with plan rows its task and its `Steps:` line), the pull request where the issue has one,
// then what R2 says: the issue is closed, the retro moves it nowhere and the retro skill's steps
// that move work back do not apply, and where a finding goes (findingsClause, the gate root
// architect's topic), then how the retro is reported. The start that carries it names no phase.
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
// issue stays as its close left it. A report of a retro that is not open is refused
// RETRO_NOT_OPEN, naming how it ended, and one from a claim other than the retro's agent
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
// no rating: the status in work takes the issue back into Legion's work, as a return to work
// (ReturnToWork) and a new run (NewRun, rerun_child's among them) each do, and the closed run's
// retro ends there, as the task of an open production check's look does (RetireOpenLook). Its step
// row ends stopped at the fact's settle. The end then takes the path every end of a retro after a
// close takes (finishRetroAfterClose), which stops no claim of the issue and takes no pod of it at
// a todo: those are the work's that goes on. Each caller calls it on the issue's record as it stood
// before the return or the new run wrote anything of it, so the walk of the retro's run still
// holds its step.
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
// (EndOpenRetro). What the retro kept of the issue stops, for an issue still out of Legion's work
// at its report or its bound (stopIssueAfterRetro). A todo takes the issue back into work, and an
// end that finds the issue back in work finds it so: its claims and its pod are that work's, so
// neither stops any of them.
//
// Nothing of another issue stops: the retro held the claims and the pod of its own issue alone
// (R17 of dispatch://INFRA-3320). The architect of the issue's gate root, which a finding of the
// retro may wake, is its own issue's: the idle release takes it once its turn ends while that
// issue takes the wake of a retro's finding (pods.IdleView.RetroHolds), and once the hour after
// the last such retro has passed, a claim it still runs in a pod of an issue out of Legion's work
// is the left pod's close's (LeftPodClose), as any claim run after its issue's departure is.
func (e *Engine) finishRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, ended record.RunRetro) error {
	if ended.EndedBy == record.RetroEndTodo || record.InLegionsWork(issue) {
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
	run, err := e.store.RoleRun(ctx, tx, token, issue.Key, claim.RoleArchitect, issue.Generation)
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
