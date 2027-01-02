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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func LingerEventID(root string, generation uint64) string {
	return fmt.Sprintf("linger:%s:%d", root, generation)
}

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
	stands := ran && latest.Role == record.PlaceRole(record.PlaceStep, step)
	agent, err := latestStepWorker(project, s.issue, claim.Role(step.Role), step, latest, stands)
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
	// agentGone says that the running agent's claim already failed, with no start queued to launch it again: it runs
	// no retro, and no later failure of its claim ends one.
	agentGone bool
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
	rs, available, err := e.retroScope(ctx, tx, retroStood(issue, newest.Generation))
	if err != nil {
		return retroClosePlan{}, err
	}
	if !available {
		return retroClosePlan{}, nil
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
	plan.agentGone = run.Claim != nil && supervise.IsGone(run.Claim.State) && !run.StartQueued()
	return plan, nil
}

func (e *Engine) openRetroAfterClose(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, pr *record.PullRequest) error {
	if plan.kind == retroCloseNone {
		return nil
	}
	var rs TaskScope
	if plan.handsTask() {
		stood := retroStood(issue, plan.run)
		var available bool
		var err error
		if rs, available, err = e.retroScope(ctx, tx, stood); err != nil || !available {
			return err
		}
		if plan.kind == retroCloseOwed && !rs.walk.Stored {
			if err := e.takeFirstPlan(ctx, tx, stood, nil, nil); err != nil {
				return err
			}
			if rs, available, err = e.retroScope(ctx, tx, stood); err != nil || !available {
				return err
			}
		}
	}
	return e.openRetroOn(ctx, tx, issue, plan, rs, pr)
}

func (e *Engine) openRetroOn(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan, rs TaskScope, pr *record.PullRequest) error {
	w := rs.walk
	retroStart := plan.retroStart
	var task string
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
		run, found, err := e.store.Run(ctx, tx, rs.run)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("open the retro of %s run %d: its start is not recorded", issue.Key, plan.run)
		}
		retroStart = run.StartedAt
		if plan.besideMerge {
			task = run.Ref.Place().Task
		}
	}
	openedAt := e.now().Truncate(time.Microsecond)
	var err error
	if task != "" {
		key := record.TaskRetroKey{Issue: issue.Key, Generation: plan.run, Task: task}
		err = e.store.OpenTaskRetro(ctx, tx, key, issue.Tree, retroStart, openedAt, plan.agent, plan.entry)
	} else {
		err = e.store.OpenRetroAfterClose(ctx, tx, issue.Key, plan.run, issue.Tree, openedAt, plan.agent, plan.entry)
	}
	if err != nil {
		return err
	}
	opened := "workflow: the retro after the close opened"
	if plan.besideMerge {
		opened = "workflow: the retro beside the merge opened"
	}
	e.logOnCommit(ctx, opened, "issue", issue.Key, "run", plan.run, "agent", plan.agent,
		"task", task, "running", plan.kind == retroCloseRunning)
	if plan.agentGone {
		// The retro ends as its agent's failure would have ended it, had the failure come after the retro opened.
		return e.endRetrosOfGoneAgent(ctx, tx, issue, plan.agent, plan.role, time.Time{})
	}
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
		text = retroMergedTask(stood, at, pr == nil, len(rs.plan.MergingTasks()) > 1)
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
	key := record.TaskRetroKey{Issue: issue.Key, Generation: issue.Generation, Task: s.pullRequestTask()}
	run, err := e.store.RetroOfTask(ctx, tx, key)
	if err != nil {
		return err
	}
	if run != nil {
		e.logOnCommit(ctx, "workflow: the task's retro beside the merge already opened", "issue", issue.Key,
			"run", run.Generation, "task", run.Task, "outcome", run.Outcome, "endedBy", run.EndedBy)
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

func (e *Engine) retroScope(ctx context.Context, tx pgx.Tx, stood record.Issue) (TaskScope, bool, error) {
	stored, err := e.store.Plan(ctx, tx, stood.Key, stood.Generation)
	if err != nil || stored == nil {
		return noPlanScope(stood), err == nil, err
	}
	tasks := stored.MergingTasks()
	if len(tasks) != 1 {
		return TaskScope{}, false, nil
	}
	s, ok := scopeOn(stood, stored, tasks[0])
	if !ok {
		return TaskScope{}, false, nil
	}
	s, err = scopeWithRun(ctx, e.store, tx, s)
	return s, err == nil, err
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

func retroMergedTask(stood record.Issue, at Standing, linked, several bool) string {
	pullRequest := "its pull request"
	if linked {
		pullRequest = "a linked pull request"
	}
	if several {
		return retroTask(stood, at, openMergedFindingsClause, " This issue is not closed: "+pullRequest+" merged before the merge's start, so no merger runs for this task. "+
			"The retro moves the issue nowhere and holds no close.")
	}
	return retroTask(stood, at, openMergedFindingsClause, " This issue is not closed: "+pullRequest+" merged before the merge's start, so no merger runs, "+
		"and the issue waits in verifying until the terms of its close are met, its checks among them. The retro moves the issue nowhere and holds no close.")
}

const retroReportClause = " Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict."

func retroTask(stood record.Issue, at Standing, findings, stands string) string {
	text := taskOpening(stood, at) + at.lines + at.pull + stands + findings + retroReportClause
	return text + at.owners
}

func (e *Engine) keptRetroAgents(ctx context.Context, tx pgx.Tx, issue record.Issue, plan retroClosePlan) ([]claim.Token, error) {
	var kept []claim.Token
	if plan.kind != retroCloseNone {
		kept = spareClaim(kept, plan.agent)
	}
	open, err := e.store.OpenRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	for _, retro := range open {
		kept = spareClaim(kept, retro.Agent)
	}
	return kept, nil
}

func spareClaim(spared []claim.Token, agent claim.Token) []claim.Token {
	if agent != "" && !slices.Contains(spared, agent) {
		spared = append(spared, agent)
	}
	return spared
}

func (e *Engine) retroReported(ctx context.Context, tx pgx.Tx, fact intake.RetroReport) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	name := record.RetroName(*issue, fact.Generation)
	run, err := e.retroReportRun(ctx, tx, fact)
	if err != nil {
		return intake.Result{}, err
	}
	if run == nil || !run.Open() {
		task := fact.Task
		endedBy := record.RetroEndCause("")
		if run != nil {
			endedBy = run.EndedBy
			task = run.Task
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
	own, found, err := e.retroRunStep(ctx, tx, *run)
	if err != nil {
		return intake.Result{}, err
	}
	stood := retroStood(*issue, run.Generation)
	var step standing
	if found {
		step = runStanding(own)
		if err := e.nameEnd(ctx, stood, step, StepEnd{Result: ResultPassed}); err != nil {
			return intake.Result{}, err
		}
	}
	ended, _, err := e.endRetro(ctx, tx, *run, record.RetroOutcomePassed, record.RetroEndReport)
	if err != nil {
		return intake.Result{}, err
	}
	rated := 0
	if fact.PlanRating != nil && found {
		if err := e.rateRunOf(ctx, tx, stood, step, own, *fact.PlanRating); err != nil {
			return intake.Result{}, err
		}
		rated = fact.PlanRating.Rating
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the "+name+" reported", "issue", issue.Key, "run", run.Generation, "task", run.Task,
		"agent", run.Agent, "rating", rated)
	return intake.Result{}, e.finishRetroAfterClose(ctx, tx, *issue, ended)
}

func (e *Engine) retroReportRun(ctx context.Context, tx pgx.Tx, fact intake.RetroReport) (*record.RunRetro, error) {
	if fact.Task != "" {
		return e.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: fact.Issue, Generation: fact.Generation, Task: fact.Task})
	}
	seen, err := e.store.RetroOfAgent(ctx, tx, fact.Issue, fact.Generation, fact.Claim)
	if err != nil || seen != nil {
		return seen, err
	}
	return e.onlyRetroOfRun(ctx, tx, fact.Issue, fact.Generation)
}

func (e *Engine) onlyRetroOfRun(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*record.RunRetro, error) {
	retros, err := e.store.RetrosOfRun(ctx, tx, issue, generation)
	if err != nil || len(retros) != 1 {
		return nil, err
	}
	return &retros[0], nil
}

func retroNotOpen(issue string, generation uint64, run *record.RunRetro, name string) string {
	if run == nil || !run.AfterClose() {
		return fmt.Sprintf("%s run %d has no %s; this report changed nothing", issue, generation, name)
	}
	return fmt.Sprintf("the %s of %s run %d ended %s %s; this report changed nothing", name, issue, generation, run.Outcome, run.EndedHow())
}

func (e *Engine) endRetroOfFailedClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed) error {
	// A failed claim names its role's own claim "" (intake.NamedClaim), and a retro names its agent in full.
	worker := fact.Claim
	if worker == "" {
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return err
		}
		if worker, err = claim.NewToken(project, issue.Key, fact.Role); err != nil {
			return err
		}
	}
	return e.endRetrosOfGoneAgent(ctx, tx, issue, worker, fact.Role, fact.FailedAt)
}

// endRetrosOfFailedAgents ends, at each boot, the open retros whose agent's claim failed with no start queued to launch
// it again, under its claim's role or the retro's, stopped by its agent's going. No fact ends such a retro any more: an earlier release applied the claim's
// failure before it ended the retro, or opened the retro on a claim that had already failed. The boot runs after the
// daemon's replay of the claims' terminal facts, and a second boot finds no such retro open.
func (e *Engine) endRetrosOfFailedAgents(ctx context.Context, tx pgx.Tx) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	agents, err := e.store.FailedRetroAgents(ctx, tx, project)
	if err != nil {
		return err
	}
	for _, agent := range agents {
		issue, err := e.store.Issue(ctx, tx, agent.Issue)
		if err != nil {
			return err
		}
		if issue == nil {
			continue
		}
		run, err := e.store.RoleRun(ctx, tx, agent.Agent, *issue, agent.Role)
		if err != nil {
			return err
		}
		if run.Claim == nil || !supervise.IsGone(run.Claim.State) {
			continue
		}
		queued, err := e.agentStartQueued(ctx, tx, *issue, agent.Agent, agent.Role)
		if err != nil {
			return err
		}
		if queued {
			continue
		}
		if err := e.endRetrosOfGoneAgent(ctx, tx, *issue, agent.Agent, agent.Role, time.Time{}); err != nil {
			return err
		}
	}
	return nil
}

// agentStartQueued reads whether a start is queued that launches worker, a claim of role, again: under its claim's role,
// or under the retro's role, since a retro start names its agent in full under the retro's role (handRetroTask) and an
// owner's claim is an architect's.
func (e *Engine) agentStartQueued(ctx context.Context, tx pgx.Tx, issue record.Issue, worker claim.Token, role claim.Role) (bool, error) {
	roles := []claim.Role{role}
	if retroRole := record.PlaceRole(record.PlaceRetro, record.PlanStep{}); retroRole != role {
		roles = append(roles, retroRole)
	}
	for _, r := range roles {
		run, err := e.store.RoleRun(ctx, tx, worker, issue, r)
		if err != nil {
			return false, err
		}
		if run.StartQueued() {
			return true, nil
		}
	}
	return false, nil
}

// endRetrosOfGoneAgent ends each open retro of issue whose agent is worker, a claim of role, stopped by its agent's
// going. With failedAt set, it leaves a retro that opened after that failure while a start that launches the agent
// again is queued: a close opened the retro on the already failed agent and queued its retro start. With no start
// queued it ends such a retro too, as one a close opened while the claim was failing, before its failure was written.
func (e *Engine) endRetrosOfGoneAgent(ctx context.Context, tx pgx.Tx, issue record.Issue, worker claim.Token, role claim.Role, failedAt time.Time) error {
	open, err := e.store.OpenRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil || len(open) == 0 {
		return err
	}
	for _, retro := range open {
		if retro.Agent != worker {
			continue
		}
		if !failedAt.IsZero() && retro.OpenedAt != nil && retro.OpenedAt.After(failedAt) {
			queued, err := e.agentStartQueued(ctx, tx, issue, worker, role)
			if err != nil {
				return err
			}
			if queued {
				continue
			}
		}
		ended, ok, err := e.stopRetro(ctx, tx, issue, retro, record.RetroEndAgentGone)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		e.warnOnCommit(ctx, "workflow: the "+record.RetroName(issue, retro.Generation)+" ended when its agent's claim failed, with no report",
			"issue", issue.Key, "run", retro.Generation, "task", retro.Task, "agent", retro.Agent)
		if err := e.finishRetroAfterClose(ctx, tx, issue, ended); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) EndOpenRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, cause record.RetroEndCause) error {
	open, err := e.store.OpenRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, retro := range open {
		ended, ok, err := e.stopRetro(ctx, tx, issue, retro, cause)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		e.logOnCommit(ctx, "workflow: the issue's new run ended the open retro of the run before it", "issue", issue.Key,
			"run", retro.Generation, "task", retro.Task, "agent", retro.Agent, "cause", cause)
		if err := e.finishRetroAfterClose(ctx, tx, issue, ended); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) endRetroBesideMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, cause record.RetroEndCause) error {
	open, err := e.store.RetroOfTask(ctx, tx, record.TaskRetroKey{Issue: issue.Key, Generation: issue.Generation, Task: task})
	if err != nil || open == nil || !open.Open() {
		return err
	}
	ended, ok, err := e.stopRetro(ctx, tx, issue, *open, cause)
	if err != nil || !ok {
		return err
	}
	if err := e.store.DropTaskRetroQueued(ctx, tx, open.Key()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: its task's leaving its merge ended the open retro beside the merge", "issue", issue.Key,
		"run", open.Generation, "task", open.Task, "agent", open.Agent, "cause", cause)
	return e.finishRetroAfterClose(ctx, tx, issue, ended)
}

func (e *Engine) stopRetro(ctx context.Context, tx pgx.Tx, issue record.Issue, retro record.RunRetro, cause record.RetroEndCause) (record.RunRetro, bool, error) {
	own, found, err := e.retroRunStep(ctx, tx, retro)
	if err != nil {
		return record.RunRetro{}, false, err
	}
	if found {
		if err := e.nameEnd(ctx, retroStood(issue, retro.Generation), runStanding(own), stepStopped); err != nil {
			return record.RunRetro{}, false, err
		}
	}
	return e.endRetro(ctx, tx, retro, record.RetroOutcomeStopped, cause)
}

func (e *Engine) endRetro(ctx context.Context, tx pgx.Tx, retro record.RunRetro, outcome record.RetroOutcome, cause record.RetroEndCause) (record.RunRetro, bool, error) {
	if retro.Legacy {
		ended, ok, err := e.store.EndRetroAfterClose(ctx, tx, retro.Issue, retro.Generation, e.now(), outcome, cause)
		ended.Task = retro.Task
		return ended, ok, err
	}
	return e.store.EndTaskRetro(ctx, tx, retro.Key(), e.now(), outcome, cause)
}

func (e *Engine) retroRunStep(ctx context.Context, tx pgx.Tx, retro record.RunRetro) (record.Run, bool, error) {
	match := func(run record.Run) bool {
		return run.Ref.Kind() == record.PlaceRetro && run.Ref.Generation() == retro.Generation &&
			(run.Claim == "" || run.Claim == retro.Agent) && (retro.Entry == 0 || run.Entry.Entry == retro.Entry)
	}
	if retro.Task != "" {
		place := record.TaskPlace{Kind: record.PlaceRetro}.StepPlace(retro.Task)
		run, found, err := e.store.LatestRun(ctx, tx, retro.Issue, place)
		return run, found && match(run), err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{retro.Issue})
	if err != nil {
		return record.Run{}, false, err
	}
	var own record.Run
	found := false
	for _, run := range runs {
		if !match(run) {
			continue
		}
		if found {
			return record.Run{}, false, nil
		}
		own, found = run, true
	}
	return own, found, nil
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
	if !stops && (ended.EndedBy == record.RetroEndReport || ended.EndedBy == record.RetroEndAgentGone) && !claim.IsTreeRoot(issue.Key, issue.Tree) {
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
	retros, err := e.store.OpenRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	claimStillRuns := slices.ContainsFunc(retros, func(retro record.RunRetro) bool { return retro.Agent == ended.Agent })
	if slot, ok := ended.Agent.Slot(); ok && !checks && !claimStillRuns {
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
		} else if err := e.endSessions(ctx, tx, root, claim.RoleArchitect, fmt.Sprintf("no retro after a close of the tree of %s is open", root.Key)); err != nil {
			return err
		}
		if root.Key != ended.Issue {
			if err := e.suspendRootPod(ctx, tx, root); err != nil {
				return err
			}
		}
		if err := e.endArchitectAfterRetrosLater(ctx, tx, root, *ended.EndedAt); err != nil {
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

func (e *Engine) endArchitectAfterRetrosLater(ctx context.Context, tx pgx.Tx, root record.Issue, ended time.Time) error {
	if !record.Lingering(root, e.now()) {
		return nil
	}
	due := ended.Add(pods.RetroWakeWindow)
	e.logOnCommit(ctx, "workflow: the last open retro after a close of a lingering tree ended; the root architect is stopped once the hour Envoy keeps a finding's message has passed",
		"tree", root.Key, "generation", root.Generation, "due", due)
	return e.enqueueAt(ctx, tx, root.Key, record.LingerClose{Generation: root.Generation, RetrosEnded: &ended}, due)
}

func (e *Engine) endArchitectAfterRetros(ctx context.Context, tx pgx.Tx, root record.Issue, ended time.Time) (intake.Result, error) {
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
	case run.Claim == nil || supervise.RunsNothingState(run.Claim.State):
		return intake.Result{}, nil
	case retroWakeHeld(run):
		return intake.Result{}, wait.Errorf("the stop of the root architect of tree %s waits for the task of a retro's wake its claim holds", root.Key)
	}
	if err := e.endSessions(ctx, tx, root, claim.RoleArchitect, fmt.Sprintf("the hour after the last retro after a close of the tree of %s ended has passed", root.Key)); err != nil {
		return intake.Result{}, err
	}
	if err := e.suspendRootPod(ctx, tx, root); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the hour after the last retro after a close of a lingering tree ended has passed; its root architect's session is ended",
		"tree", root.Key, "generation", root.Generation, "state", run.Claim.State)
	return intake.Result{}, nil
}

func (e *Engine) closeTreeAfterRetros(ctx context.Context, tx pgx.Tx, root record.Issue, open []record.RunRetro, ended time.Time) error {
	if len(open) > 0 || root.LingerUntil == nil || e.now().Before(*root.LingerUntil) {
		return nil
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
	spared, err := e.store.SparedThroughLinger(ctx, tx, root)
	if err != nil {
		return intake.Result{}, err
	}
	var closing []record.Issue
	var keys []string
	for _, member := range members {
		if left[member.Key] && !leftRunning(spared, member) {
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
	return run.Claim != nil && !run.Claim.RunsNothing(), nil
}

func (e *Engine) architectRun(ctx context.Context, tx pgx.Tx, root record.Issue) (record.RoleRun, error) {
	token, err := stepClaim(root, root.Key, claim.RoleArchitect)
	if err != nil {
		return record.RoleRun{}, err
	}
	return e.store.RoleRun(ctx, tx, token, root, claim.RoleArchitect)
}

func (e *Engine) keepNativeRetrosAtClose(ctx context.Context, tx pgx.Tx, root record.Issue, retros []record.NativeClosedRetro) error {
	token, err := stepClaim(root, root.Key, claim.RoleArchitect)
	if err != nil {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, token, root, claim.RoleArchitect)
	if err != nil || run.Claim == nil || run.Claim.Session == "" {
		return err
	}
	return record.KeepNativeRetrosAtClose(ctx, tx, root, token, run.Claim.Session, retros)
}

func (e *Engine) endArchitectAfterNativeRetros(ctx context.Context, tx pgx.Tx, root record.Issue, closedAt, due time.Time) (intake.Result, error) {
	now := e.now()
	if now.Before(due) {
		return intake.Result{}, wait.Until(due, "the generated retro's finding window has not ended")
	}
	if stands, err := NativeRetroExpiryStands(ctx, tx, root, now, closedAt); err != nil || !stands {
		return intake.Result{}, err
	}
	token, err := stepClaim(root, root.Key, claim.RoleArchitect)
	if err != nil {
		return intake.Result{}, err
	}
	run, err := e.store.RoleRun(ctx, tx, token, root, claim.RoleArchitect)
	if err != nil {
		return intake.Result{}, err
	}
	if run.Claim == nil || supervise.RunsNothingState(run.Claim.State) {
		return intake.Result{}, nil
	}
	if retroWakeQueued(run) || retroWakeHeld(run) {
		return intake.Result{}, wait.Errorf("the root architect of %s still has a retro wake", root.Key)
	}
	return intake.Result{}, e.enqueue(ctx, tx, root.Key, record.SuperviseRequest{
		Op: "end_session", Tree: root.Tree, Role: claim.RoleArchitect, Claim: token,
		Generation: root.Generation, RetroCloseAt: &closedAt,
		Reason: "the generated retrospective's finding window has ended",
	})
}

func NativeRetroExpiryStands(ctx context.Context, tx pgx.Tx, root record.Issue, now, closedAt time.Time) (bool, error) {
	if !root.VerifiedClosedRoot() || !closedAt.Equal(*root.ClosedOnChecksAt) {
		return false, nil
	}
	var expired, awaitingExit bool
	err := tx.QueryRow(ctx, `select count(*) > 0 and not bool_or(active or pending or coalesce(expires > $2::timestamptz, false))
		and not `+pods.LegacyRetroWakeHoldsSQL("$1", "$2::timestamptz")+`, coalesce(bool_or(active or pending), false)
		from (`+pods.NativeRetroLaunchesSQL("$1")+`) launches where closed and closed_at = $3`,
		root.Key, now, closedAt).Scan(&expired, &awaitingExit)
	if err != nil {
		return false, err
	}
	if awaitingExit {
		return false, wait.Errorf("retrospective expiry still waits for a retained process of %s to end", root.Key)
	}
	return expired, nil
}

func (e *Engine) retroWake(ctx context.Context, tx pgx.Tx, held supervise.Claim, fact intake.ListenerWake) error {
	if held.Role != claim.RoleArchitect || held.StopHolds() ||
		held.State != supervise.StateQueued && fact.Publication == nil {
		return nil
	}
	token := held.Token
	root, err := e.store.Issue(ctx, tx, held.Tree)
	if err != nil || root == nil {
		return err
	}
	if !claim.IsTreeRoot(root.Key, root.Tree) || !record.Stopped(*root) {
		return nil
	}
	if held.ProjectReleased() && record.InWorkflow(*root) {
		return nil
	}
	own, err := stepClaim(*root, root.Key, claim.RoleArchitect)
	if err != nil || own != token {
		return err
	}
	now := e.now()
	var receipt record.NativeRetroPublication
	var copyUntil time.Time
	if publication := fact.Publication; publication != nil {
		if !fact.Kept || publication.ID == "" || publication.Session == "" || publication.At <= 0 || publication.Until <= publication.At {
			return nil
		}
		receipt.Session, receipt.At = publication.Session, time.UnixMilli(publication.At)
		copyUntil = receipt.At.Add(pods.RetroWakeWindow)
		if retained := time.UnixMilli(publication.Until); retained.Before(copyUntil) {
			copyUntil = retained
		}
		if now.Before(receipt.At) || !now.Before(copyUntil) {
			return nil
		}
	}
	why, err := RetroWakeStands(ctx, tx, *root, now, nil, "", time.Time{})
	if err != nil {
		return err
	}
	var closedAt *time.Time
	var binding string
	if why != "" {
		if !fact.Kept || !root.VerifiedClosedRoot() {
			return nil
		}
		closedAt = root.ClosedOnChecksAt
		if !copyUntil.IsZero() {
			receipt.Retained, err = store.KeepNativeRetroPublication(ctx, tx, root.Key, receipt.Session, *closedAt, receipt.At, copyUntil)
			if err != nil {
				return err
			}
		}
		launch, _, err := record.NativeRetroWakeStatus(ctx, tx, root.Tree, now, *closedAt, "", receipt)
		if err != nil {
			return err
		}
		if launch == "" {
			e.logOnCommit(ctx, "wake: verified Close has no generated retro in its wake window or authenticated retained finding",
				"issue", root.Key, "wake", fact.Report)
			return nil
		}
		binding = launch
	} else {
		copyUntil = time.Time{}
	}
	if held.State != supervise.StateQueued {
		return nil
	}
	run, err := e.store.RoleRun(ctx, tx, token, *root, claim.RoleArchitect)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
		if !retroWakeStart(queued) || queued.Request.RetroWakeBinding != binding {
			return false
		}
		until := queued.Request.RetroWakeCopyUntil
		if until.IsZero() != copyUntil.IsZero() {
			return false
		}
		at := queued.Request.RetroCloseAt
		return at == closedAt || at != nil && closedAt != nil && at.Equal(*closedAt)
	}) {
		return nil
	}
	wake := wakeRow(*root, claim.RoleArchitect, pods.WakeRoleMessage, string(token), retroArchitectWakeTask(string(token)))
	wake.RetroWake = true
	wake.RetroCloseAt, wake.RetroWakeBinding = closedAt, binding
	wake.RetroWakeCopyUntil = copyUntil
	e.logOnCommit(ctx, "wake: a message to the root architect of a closed tree wakes it while the tree takes a retro's wake",
		"tree", root.Key, "architect", token, "state", held.State)
	return e.enqueue(ctx, tx, root.Key, wake)
}

func retroWakeStart(queued record.QueuedSupervise) bool {
	return queued.Request.Op == "start" && queued.Request.RetroWake
}

func RetroWakeStands(ctx context.Context, tx pgx.Tx, root record.Issue, now time.Time, closedAt *time.Time, binding string, copyUntil time.Time) (string, error) {
	switch {
	case !claim.IsTreeRoot(root.Key, root.Tree):
		return "the issue is no tree's root", nil
	case !record.Stopped(root):
		return fmt.Sprintf("the tree runs again (%s, %s)", root.Phase, root.Status), nil
	}
	var takes bool
	var err error
	if closedAt != nil {
		if root.ClosedOnChecksAt == nil || !closedAt.Equal(*root.ClosedOnChecksAt) {
			return "the verified close that authorized this wake no longer holds", nil
		}
		if binding == "" {
			return "the verified close wake names no retrospective launch", nil
		}
		var publication record.NativeRetroPublication
		if !copyUntil.IsZero() {
			publication.Retained, publication.Until = true, &copyUntil
		}
		launch, pending, err := record.NativeRetroWakeStatus(ctx, tx, root.Tree, now, *closedAt, binding, publication)
		if err != nil {
			return "", err
		}
		if pending {
			return "", wait.Errorf("waiting for the bound retrospective's execution end in %s", root.Tree)
		}
		takes = launch != ""
	} else {
		takes, err = record.TreeTakesLegacyRetroWake(ctx, tx, root.Tree, now)
	}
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
