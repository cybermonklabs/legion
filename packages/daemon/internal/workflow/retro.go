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

// RetroAfterCloseBound is how long the retro Legion runs after an issue's close may wait for its
// report: 24 hours from the start of the retro's step row, and never sooner. At the bound the
// retro ends as stopped with no rating, its claim is closed, and a later completion is refused
// with the reason (record.RetroEndBound). It is well past the longest retro measured when the
// bound was chosen. The tree's linger does not wait for it: the linger's end applies at its
// deadline and leaves the claims and the workspace of the retro's issue to the end of the tree's
// last open retro (lingerExpired, closeTreeAfterRetros).
const RetroAfterCloseBound = 24 * time.Hour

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

func (e *Engine) retroAgent(ctx context.Context, tx pgx.Tx, s TaskScope) (claim.Role, claim.Token, error) {
	role := record.PlaceRole(record.PlaceRetro, record.PlanStep{})
	w := retroWalk(s.walk)
	if w.Stored {
		run, ran, err := e.store.LatestRun(ctx, tx, s.issue.Key, record.TaskPlace{Kind: record.PlaceRetro}.StepPlace(w.Task))
		if err != nil {
			return role, "", err
		}
		if ran && run.Ref.Generation() == s.issue.Generation {
			agent, err := entryWorker(s, role, run)
			return role, agent, err
		}
	}
	if ownersRetro(w) {
		agent, err := record.OwnerClaim(s.issue)
		return role, agent, err
	}
	step, planned := record.StepOfPlace(w.Steps, record.TaskPlace{Kind: record.PlaceRetro})
	if !w.Stored || !planned {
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

type retroCloseKind int

const (
	retroCloseNone retroCloseKind = iota
	retroCloseOwed
	retroCloseRunning
	retroCloseQueued
)

type retroClosePlan struct {
	kind        retroCloseKind
	run         uint64
	role        claim.Role
	agent       claim.Token
	entry       int64
	retroStart  time.Time
	retroRun    record.StepRef
	besideMerge bool
	mergeTaken  bool
}

func (p retroClosePlan) handsTask() bool {
	return p.kind == retroCloseOwed || p.kind == retroCloseQueued
}

func (p retroClosePlan) runningAgent() claim.Token {
	if p.kind == retroCloseRunning {
		return p.agent
	}
	return ""
}

func (e *Engine) retroAtClose(ctx context.Context, tx pgx.Tx, issue record.Issue, status string) (retroClosePlan, error) {
	if status != record.DoneStatus || !recordsSteps(issue) {
		return retroClosePlan{}, nil
	}
	newest, err := e.store.NewestRunRetro(ctx, tx, issue.Key)
	if err != nil || newest == nil {
		return retroClosePlan{}, err
	}
	if newest.RetroHad() && (newest.Generation != issue.Generation || issue.Phase != phase.Retro) {
		return retroClosePlan{}, nil
	}
	rs, err := e.retroScope(ctx, tx, retroStood(issue, newest.Generation))
	if err != nil {
		return retroClosePlan{}, err
	}
	role, agent, err := e.retroAgent(ctx, tx, rs)
	if err != nil {
		return retroClosePlan{}, err
	}
	plan := retroClosePlan{run: newest.Generation, role: role, agent: agent}
	if !newest.RetroHad() {
		plan.kind = retroCloseOwed
		return plan, nil
	}
	w := rs.walk
	plan.retroStart = *newest.RetroStartedAt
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

func (e *Engine) openRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, pr *record.PullRequest) error {
	if plan.kind == retroCloseNone {
		return nil
	}
	var rs TaskScope
	if plan.handsTask() {
		stood := retroStood(issue, plan.run)
		var err error
		if rs, err = e.retroScope(ctx, tx, stood); err != nil {
			return err
		}
		if plan.kind == retroCloseOwed && !rs.walk.Stored {
			if err := e.takeFirstPlan(ctx, tx, stood, nil, nil); err != nil {
				return err
			}
			if rs, err = e.retroScope(ctx, tx, stood); err != nil {
				return err
			}
		}
	}
	return e.openRetroOn(ctx, tx, issue, plan, rs, pr)
}

func (e *Engine) openRetroOn(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, rs TaskScope, pr *record.PullRequest) error {
	w := rs.walk
	retroStart := plan.retroStart
	if plan.kind == retroCloseOwed {
		step, ok := retroStep(w, rs.issue)
		if !ok {
			return fmt.Errorf("open the retro of %s run %d: the walk of its run holds no retro", issue.Key, plan.run)
		}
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
	return e.handRetroTask(ctx, tx, issue, plan, rs, pr)
}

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
	case plan.mergeTaken:
		text = retroMergedTask(stood, at, pr == nil)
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
	if plan.besideMerge && rs.walk.Stored {
		start.PlanTask = rs.pullRequestTask()
		if rs.walk.Branch != claim.IssueBranch(issue.Key) {
			start.Branch = rs.walk.Branch
		}
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}

func (e *Engine) giveRetroBesideMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, mergeTaken bool) error {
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
	role, agent, err := e.retroAgent(ctx, tx, s)
	if err != nil {
		return err
	}
	plan := retroClosePlan{kind: retroCloseOwed, run: issue.Generation, role: role, agent: agent, besideMerge: true, mergeTaken: mergeTaken}
	rs := s
	rs.issue = retroStood(issue, issue.Generation)
	return e.openRetroOn(ctx, tx, issue, plan, rs, pr)
}

func (e *Engine) taskPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan) (*record.PullRequest, error) {
	switch {
	case !plan.handsTask():
		return nil, nil
	case plan.kind == retroCloseQueued && plan.retroRun != (record.StepRef{}):
		return e.store.PullRequestRowOfRun(ctx, tx, plan.retroRun)
	}
	return e.store.MergePullRequestRow(ctx, tx, issue.Key)
}

func retroStood(issue record.Issue, run uint64) record.Issue {
	issue.Generation, issue.Awaiting = run, nil
	return issue
}

func retroStep(w Walk, issue record.Issue) (standing, bool) {
	return stepAt(w, issue, placeNamed(record.TaskPlace{Kind: record.PlaceRetro}, phase.Retro))
}

func retroWalk(w Walk) Walk {
	w.Place = record.TaskPlace{Kind: record.PlaceRetro}
	w.HoldOriginUnknown = false
	if w.State == record.TaskDone || w.State == record.TaskLeft {
		w.State = record.TaskRunning
	}
	return w
}

func (e *Engine) retroScope(ctx context.Context, tx pgx.Tx, stood record.Issue) (TaskScope, error) {
	s, err := e.mergingScope(ctx, tx, stood)
	s.issue = stood
	return s, err
}

func rootArchitectTopic(issue record.Issue) (string, error) {
	token, err := stepClaim(issue, issue.Tree, claim.RoleArchitect)
	if err != nil {
		return "", fmt.Errorf("the root architect's topic of %s: %w", issue.Key, err)
	}
	return notify.RoleTopicPrefix + string(token), nil
}

const pendingSiblingClause = " A requirement that another open child of the same parent carries is pending and goes to no one."

func findingsClause(topic string) string {
	return " A requirement this retro finds unmet goes to the tree's root architect: publish it to " + topic +
		", and that architect puts it to the person as one decision." + pendingSiblingClause
}

const openMergedFindingsClause = " Report an unmet requirement as a defect with the legion tool's report_defect to start this issue's next change." +
	pendingSiblingClause

func retroAfterCloseTask(stood record.Issue, at Standing, topic string) string {
	return retroTask(stood, at, findingsClause(topic), " This issue is closed: the retro moves it nowhere, and the retro skill's steps that move work back do not apply to it.")
}

func retroBesideMergeTask(stood record.Issue, at Standing) string {
	return retroTask(stood, at, openMergedFindingsClause, " This issue is not closed: the merger merges its pull request beside this retro. "+
		"The retro moves the issue nowhere and holds neither the merge nor the close.")
}

func retroMergedTask(stood record.Issue, at Standing, linked bool) string {
	pullRequest := "its pull request"
	if linked {
		pullRequest = "a linked pull request"
	}
	return retroTask(stood, at, openMergedFindingsClause, " This issue is not closed: "+pullRequest+" merged before the merge's start, so no merger runs, "+
		"and the issue waits in verifying until the terms of its close are met, its checks among them. The retro moves the issue nowhere and holds no close.")
}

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

func retroTask(stood record.Issue, at Standing, findings, stands string) string {
	text := taskOpening(stood, at) + at.lines + at.pull + stands + findings +
		" Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict."
	return text + at.owners
}

func (e *Engine) keptRetroAgents(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan) ([]claim.Token, error) {
	var kept []claim.Token
	if plan.kind != retroCloseNone {
		kept = spareClaim(kept, plan.agent)
	}
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	if open != nil {
		kept = spareClaim(kept, open.Agent)
	}
	return kept, nil
}

func spareClaim(spared []claim.Token, agent claim.Token) []claim.Token {
	if agent != "" && !slices.Contains(spared, agent) {
		spared = append(spared, agent)
	}
	return spared
}

func (e *Engine) retroHoldsCheck(ctx context.Context, tx pgx.Tx, issue record.Issue, check record.ProductionCheck) (bool, error) {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return false, err
	}
	worker, err := checkWorker(ctx, e.store, tx, issue, check)
	if err != nil {
		return false, err
	}
	return worker != "" && worker == open.Agent, nil
}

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
		task, err := record.RetroTaskOf(ctx, tx, fact.Issue, fact.Generation)
		if err != nil {
			return intake.Result{}, err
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
	if err := e.nameRetroEnd(ctx, tx, *issue, run.Generation, StepEnd{Result: ResultPassed}); err != nil {
		return intake.Result{}, err
	}
	ended, _, err := e.store.EndRetroAfterClose(ctx, tx, fact.Issue, fact.Generation, e.now(), record.RetroOutcomePassed, record.RetroEndReport)
	if err != nil {
		return intake.Result{}, err
	}
	rated := 0
	if fact.PlanRating != nil {
		if err := e.rateRetroRun(ctx, tx, *issue, run.Generation, *fact.PlanRating); err != nil {
			return intake.Result{}, err
		}
		rated = fact.PlanRating.Rating
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the "+name+" reported", "issue", issue.Key, "run", run.Generation, "agent", run.Agent,
		"rating", rated)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
}

func retroNotOpen(issue string, generation uint64, run *record.RunRetro, name string) string {
	if run == nil || !run.AfterClose() {
		return fmt.Sprintf("%s run %d has no %s; this report changed nothing", issue, generation, name)
	}
	return fmt.Sprintf("the %s of %s run %d ended %s %s; this report changed nothing", name, issue, generation, run.Outcome, run.EndedHow())
}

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
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return err
	}
	ended, ok, err := e.stopRetro(ctx, tx, issue, open.Generation, cause)
	if err != nil || !ok {
		return err
	}
	e.logOnCommit(ctx, "workflow: the issue's new run ended the open retro of the run before it", "issue", issue.Key,
		"run", open.Generation, "agent", open.Agent, "cause", cause)
	return e.finishRetroAfterClose(ctx, tx, issue, ended)
}

func (e *Engine) endRetroBesideMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, cause record.RetroEndCause) error {
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil || open.Generation != issue.Generation {
		return err
	}
	ended, ok, err := e.stopRetro(ctx, tx, issue, open.Generation, cause)
	if err != nil || !ok {
		return err
	}
	if err := e.store.DropRetroQueued(ctx, tx, issue.Key, open.Generation); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: its task's leaving its merge ended the open retro beside the merge", "issue", issue.Key,
		"run", open.Generation, "agent", open.Agent, "cause", cause)
	return e.finishRetroAfterClose(ctx, tx, issue, ended)
}

func (e *Engine) stopRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, run uint64, cause record.RetroEndCause) (record.RunRetro, bool, error) {
	if err := e.nameRetroEnd(ctx, tx, issue, run, stepStopped); err != nil {
		return record.RunRetro{}, false, err
	}
	return e.store.EndRetroAfterClose(ctx, tx, issue.Key, run, e.now(), record.RetroOutcomeStopped, cause)
}

func (e *Engine) nameRetroEnd(ctx context.Context, tx pgx.Tx, issue record.Issue, run uint64, end StepEnd) error {
	stood := retroStood(issue, run)
	step, _, owned, err := e.retroRunStep(ctx, tx, issue.Key, run)
	if err != nil {
		return err
	}
	if !owned {
		rs, err := e.retroScope(ctx, tx, stood)
		if err != nil {
			return err
		}
		var recorded bool
		if step, recorded = retroStep(rs.walk, stood); !recorded {
			return nil
		}
	}
	return e.nameEnd(ctx, stood, step, end)
}

func (e *Engine) retroRunStep(ctx context.Context, tx pgx.Tx, issue string, run uint64) (standing, record.Run, bool, error) {
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue})
	if err != nil {
		return standing{}, record.Run{}, false, err
	}
	var own record.Run
	owned := false
	for _, open := range runs {
		if open.Ref.Kind() == record.PlaceRetro && open.Ref.Generation() == run && (!owned || open.Ref.Starts() > own.Ref.Starts()) {
			own, owned = open, true
		}
	}
	if !owned {
		return standing{}, record.Run{}, false, nil
	}
	return runStanding(own), own, true, nil
}

func (e *Engine) rateRetroRun(ctx context.Context, tx pgx.Tx, issue record.Issue, run uint64, rating record.PlanRating) error {
	stood := retroStood(issue, run)
	step, own, owned, err := e.retroRunStep(ctx, tx, issue.Key, run)
	if err != nil {
		return err
	}
	if owned {
		return e.rateRunOf(ctx, tx, stood, step, own, rating)
	}
	rs, err := e.retroScope(ctx, tx, stood)
	if err != nil {
		return err
	}
	return e.rateRetro(ctx, tx, rs, rating)
}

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
	reason := fmt.Sprintf("the retro after %s's close ended %s", issue.Key, ended.Outcome)
	if slot, ok := ended.Agent.Slot(); ok && !checks {
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: claim.Role(slot),
			Generation: issue.Generation, Reason: reason}); err != nil {
			return err
		}
	}
	if len(open) > 0 {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.IssueSuspend{Tree: issue.Tree, Generation: issue.Generation, TreeGeneration: root.TreeRun()})
}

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

func (e *Engine) suspendArchitectAfterRetros(ctx context.Context, tx pgx.Tx, root record.Issue, ended time.Time) error {
	if !record.Lingering(root, e.now()) {
		return nil
	}
	due := ended.Add(pods.RetroWakeWindow)
	e.logOnCommit(ctx, "workflow: the last open retro after a close of a lingering tree ended; the root architect is stopped once the hour Envoy keeps a finding's message has passed",
		"tree", root.Key, "generation", root.Generation, "due", due)
	return e.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation, RetrosEnded: &ended}, due)
}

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

func (e *Engine) architectBack(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	run, err := e.architectRun(ctx, tx, root)
	if err != nil {
		return false, err
	}
	return run.Claim != nil && run.Claim.State != supervise.StateRetired, nil
}

func (e *Engine) architectRun(ctx context.Context, tx pgx.Tx, root record.Issue) (record.RoleRun, error) {
	token, err := stepClaim(root, root.Key, claim.RoleArchitect)
	if err != nil {
		return record.RoleRun{}, err
	}
	return e.store.RoleRun(ctx, tx, token, root, claim.RoleArchitect)
}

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

func (e *Engine) retroWakeOwed(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	run, err := e.architectRun(ctx, tx, root)
	if err != nil {
		return false, err
	}
	return retroWakeQueued(run) || retroWakeHeld(run), nil
}

func retroWakeQueued(run record.RoleRun) bool {
	return slices.ContainsFunc(run.Queued, retroWakeStart)
}

func retroWakeHeld(run record.RoleRun) bool {
	return run.Claim != nil && run.Claim.Pending != nil && run.Claim.Pending.RetroWake()
}

func retroArchitectWakeTask(token string) string {
	return "Your tree left the workflow, and the daemon stopped your session with it. A retro Legion runs after the close of an issue ran in your tree within the last hour, " +
		"and somebody published a message to your role topic (" + token + ") while your session was stopped: this wake is for that message. " +
		"Envoy keeps a role message for one hour: a message kept for your role reaches this session as an Envoy card that shows kept_at, " +
		"possibly before this task. A requirement a retro finds unmet is yours to put to the person as one decision; " +
		"one that another open child of the same parent carries is pending and goes to no one."
}
