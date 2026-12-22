package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The steps a plan joins with `+` (record.PlanStep.Together, as in `tester+reviewer`) run
// together. A join stands at the place of its first step and at the phase that step runs as,
// tester+reviewer at testing, and its steps start there together, on the head
// the move into it names (Engine.start). Each of them that has not reported is a running step of
// the issue at that phase with its own role (pods.RunningColumn, record.RunningOf). Each report is
// kept where its role keeps it, on its phases row: the tester's completion, its verdict, its commit
// and its handoff record, and the reviewer's review, its decision at the head it read. The task
// keeps which of them the join has taken and the earliest step a failed one named
// (record.PlanTask.JoinReported, JoinReturnTo). When each step has reported, the join moves once
// (settleJoin): on to the step after it where each passed on one head, the pull request's, or back,
// once, to the earliest step the reports name, carrying every report. A step of the join sends the
// work back with its report alone: a move back from one of them is refused (backwardRefusal), since
// it would return the task before the others reported.

// joinAt is the place of each step that stands at place on w's task: the step at place and each
// step after it that the plan joins to it (record.PlanStep.Together), up to the place plan.JoinEnd
// names, in place order. It is place alone where none is joined to it, and none where place holds
// no step of the task (its retro, its merge, no act) or the run has no plan rows, which joins
// nothing. A move into the phase of a later step of a join stands at that step's own place, where
// it runs alone.
func (w Walk) joinAt(place record.TaskPlace) []int {
	if !w.Stored || place.Kind != record.PlaceStep || place.Position < 1 || place.Position > len(w.Steps) {
		return nil
	}
	steps := w.Steps
	last := plan.JoinEnd(len(steps), place.Position, func(at int) bool { return steps[at-1].Together })
	places := make([]int, 0, last-place.Position+1)
	for at := place.Position; at <= last; at++ {
		places = append(places, at)
	}
	return places
}

// joins says whether w's task stands at the first step of a join, where its steps run together.
func (w Walk) joins() bool {
	return w.Stored && w.Place.Kind == record.PlaceStep && w.Place.Position >= 1 &&
		w.Place.Position < len(w.Steps) && w.Steps[w.Place.Position].Together
}

// joinedPlace is the place of the step of the join w's task stands at whose phase role works, 0
// where the task stands at no join or the join holds no step of role.
func (w Walk) joinedPlace(role claim.Role) int {
	if !w.joins() {
		return 0
	}
	for _, at := range w.joinAt(w.Place) {
		if record.PlaceRoleAt(w.Steps, record.TaskPlace{Kind: record.PlaceStep, Position: at}) == role {
			return at
		}
	}
	return 0
}

// agentsAt is the agent of each step at the place of w's task (Walk.stepAt, and each step of the
// join there, joinAt), in place order, leaving out a step whose agent has no name of the plan's: a
// step of the key owner, a merge and a run with no plan rows.
func (w Walk) agentsAt() []claim.Agent {
	var agents []claim.Agent
	if places := w.joinAt(w.Place); len(places) > 1 {
		for _, at := range places {
			if agent := w.Steps[at-1].AgentName(); agent != "" {
				agents = append(agents, agent)
			}
		}
		return agents
	}
	if step, ok := w.stepAt(w.Place); ok && step.AgentName() != "" {
		agents = append(agents, step.AgentName())
	}
	return agents
}

// joinedTable is StoredTableOf(line) for a task on steps, by place: row for row StoredTableOf's
// where steps join none. A join reaches from its first step to its last, the place plan.JoinEnd
// names from the first, and the next join is looked for from the step after that last. For each
// join, the rows of the triggers of its steps (stepRows) are rows of the phase and the place of its
// first step too, where the join stands, beside the rows of each step's own phase and place, where
// a move into a later step of it runs that step alone; and each pass out of a step of the join
// moves to the step after its last (done at that last step where the join ends a line with no
// retro), while each fail returns as stepRows and StoredTableOf say. The report of one step of a
// join moves nothing by itself: the join moves once each of its steps has reported (settleJoin),
// on the trigger of what they came to.
func joinedTable(line []phase.Phase, steps []record.PlanStep) []Row {
	rows := StoredTableOf(line)
	together := func(at int) bool { return steps[at-1].Together }
	for first := 1; first <= len(steps); first++ {
		last := plan.JoinEnd(len(steps), first, together)
		if last > first {
			rows = joinRows(rows, line, first, last)
		}
		first = last
	}
	return rows
}

// joinRows is rows, the table of line, with the join of the steps at places first to last moved as
// joinedTable says. It changes rows in place and appends to it, since joinedTable owns the table
// (StoredTableOf builds it afresh for each call).
func joinRows(rows []Row, line []phase.Phase, first, last int) []Row {
	lead, leadPlace := line[first-1], placeAt(line, first-1)
	to, toPlace, effects := phase.Done, placeAt(line, last-1), []EffectKind{EffectNotice}
	if last < len(line) {
		to, toPlace, effects = line[last], placeAt(line, last), effectsInto(line[last])
	}
	var leads []Row
	for i := range rows {
		row := &rows[i]
		at := row.FromPlace
		if at.Kind == record.PlaceStep && at.Position >= first && at.Position <= last && stepTrigger(row.Trigger) {
			if !returnsWork(row.Trigger) {
				row.To, row.ToPlace, row.Effects = to, toPlace, effects
			}
			if at.Position != first {
				moved := *row
				moved.From, moved.FromPlace = lead, leadPlace
				leads = append(leads, moved)
			}
		}
	}
	return append(rows, leads...)
}

// stepTrigger says whether trigger is a step's own report (stepRows): every trigger but the
// gate's opening, the merge and a backward move, which no step of a join makes (backwardRefusal).
func stepTrigger(trigger TriggerKind) bool {
	return trigger != TriggerGateOpened && trigger != TriggerPullRequestMerged && trigger != TriggerBackward
}

// stepView presents a later joined step at its own place without changing the stored issue. The
// task's row stays at the join's first step; the view itself writes no move.
func (s TaskScope) stepView(place int) TaskScope {
	view := s
	view.join = s.at()
	view.walk.Place = record.TaskPlace{Kind: record.PlaceStep, Position: place}
	view.run = record.StepRef{}
	return view
}

// of is the scope a task of role's step on s's task is composed on: s itself, and, where s's copy
// stands at a join and role works a later step of it, that step's view (stepView), so the resume
// task of the reviewer of tester+reviewer names the reviewer's step and its phase, and a start
// built on it still names the phase the issue stands in. A reader that weighs a worker against the
// phase its starts name reads s itself.
func (s TaskScope) of(role claim.Role) TaskScope {
	if s.join != "" || s.at() != s.walk.placePhase() {
		return s
	}
	if at := s.walk.joinedPlace(role); at > s.walk.Place.Position {
		return s.stepView(at)
	}
	return s
}

// stepsToStart is the scope each step at the place of s's task starts on: s alone where the task
// stands at no join, and at a join each step of it whose report the join has not taken
// (record.PlanTask.JoinReported), the first on s and each later one on its view (stepView).
func (s TaskScope) stepsToStart() []TaskScope {
	w := s.walk
	if !w.joins() {
		return []TaskScope{s}
	}
	row, _ := s.plan.TaskOf(w.Task)
	var starts []TaskScope
	for _, at := range w.joinAt(w.Place) {
		switch {
		case slices.Contains(row.JoinReported, at):
		case at == w.Place.Position:
			starts = append(starts, s)
		default:
			starts = append(starts, s.stepView(at))
		}
	}
	return starts
}

// joinedStep is one step of a join as it reported: its place, its role's phases row, whose Role is
// the step's role, run, its role's run where the task stands (entryRunOn), and told, the head its
// latest run started at (record.StepStart.StartCommit),
// else the commit the step the work came from reported (workFrom). For the reviewer, review and
// reason are its whole round's outcome and rejection body, including linked pull requests,
// invalidated says a head or decision needs another review, waiting says only GitHub's merge state
// holds the round, onItsWay says the review holds an approval while a push is on its way, and told
// is the task's current head. Where GitHub does not decide the reviewer's step (githubDecides
// false: the task's own work, or every input the step attests, is on main), byReport is set and
// none of review, reason, invalidated, waiting and onItsWay is read: the reviewer's report alone
// decides its step (INFRA-3570 spec v135, "A review round"), at reported (reportedReviewHead), and
// named holds the inputs the report failed at its run's entry and the task's join attempt
// (reportNamed).
type joinedStep struct {
	place       int
	row         record.PhaseRow
	run         record.Run
	told        string
	review      roundOutcome
	reason      string
	invalidated bool
	waiting     bool
	onItsWay    bool
	byReport    bool
	reported    string
	named       []string
}

// passed says whether the step's report is a pass: the tester's verdict pass, the reviewer's
// approval. An approval that stands on unchanged heads and waits only on GitHub's merge state
// (waiting) is a pass: GitHub's answer decides when the join may advance, not the review's verdict.
// A reviewer's step its report decides (byReport) fails as the workflow core's reportFails reads a
// report where GitHub does not decide: its verdict is a fail, or it names a failed input (named) and
// is not itself a pass; it passes otherwise.
func (j joinedStep) passed() bool {
	if j.row.Role == claim.RoleReviewer {
		if j.byReport {
			return j.row.Verdict != "fail" && (j.row.Verdict == "pass" || len(j.named) == 0)
		}
		return j.review == roundApproved || j.waiting
	}
	return j.row.Verdict == "pass"
}

// reportNamed is each input the report on row, the report of the step at place of task, named
// failed: the tasks the report itself named, where the row keeps them under the stamp of the report
// it holds now (record.PhaseRow.NamedFailedTasks), none for a report that named none; and where the
// row keeps no such record (a row with no report, one a release before 20261222010428 wrote, or one
// whose list a release-before binary left behind a report of its own), the failure evidence of its
// run's entry (run) and
// task's join attempt (failedInputs), as that release read it. Fail evidence a report that keeps its
// list did not name is GitHub's: the workflow core writes it where a request for changes made the
// report fail (core/workflow/attest.go:757-794), and it names no failure of the report.
func (e *Engine) reportNamed(ctx context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask, place int, run record.Run, row record.PhaseRow) ([]string, error) {
	if len(s.plan.AttestedInputs(task.Task, place)) == 0 {
		return nil, nil
	}
	if named, keeps := row.NamedFailedTasks(); keeps {
		return slices.Clone(named), nil
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return nil, err
	}
	return failedInputs(s.plan, task, place, run.Entry.Entry, evidence), nil
}

// head is the commit the step's report is of: the head the reviewer's decision read, or, where its
// report decides its step (byReport), the head that report decides at (reported); and the commit
// every other role's completion reported, or, for a completion that named none (a handoff record
// whose body names no readable head), the head its run started at (told).
func (j joinedStep) head() string {
	if j.row.Role == claim.RoleReviewer {
		if j.byReport {
			return j.reported
		}
		if j.review == roundRejected && (j.row.Decision == nil || j.row.Decision.State != "changes_requested") {
			return j.told
		}
		if j.row.Decision == nil {
			return ""
		}
		return j.row.Decision.Head
	}
	return cmp.Or(j.row.HandoffCommit, j.told)
}

// reportedReviewHead is the head the report of the reviewer's step of s's task decides that step
// at where GitHub does not decide it (githubDecides false), own the round's own pull request and
// row the reviewer's phases row: the workflow core's passedReviewHead there. An attester whose inputs
// are on main and whose own work is not passes at its joined head, the head its review read; a task
// whose own work is on main at the head its completion reported, or, where it reported none, at
// the head of an approval its row holds; told where none of these names a head.
func reportedReviewHead(s TaskScope, own *record.PullRequest, task record.PlanTask, row record.PhaseRow, told string) string {
	switch {
	case !ownWorkOnMain(s, own) && task.JoinedHead != "":
		return task.JoinedHead
	case row.HandoffCommit == "" && row.Decision != nil && row.Decision.State == "approved":
		return cmp.Or(row.Decision.Head, told)
	}
	return cmp.Or(row.HandoffCommit, told)
}

// workFrom is the step of w's task whose work the steps standing at from read: the first step
// before from's place whose recorded type is implementation, the step a failed step returns the
// work to when its report names none (returnTarget), whose completion reported the commit the
// start of the step at from named (`Handoff commit:`). ok is false where no step before it has
// that type.
func (w Walk) workFrom(from phase.Phase) (record.PlanStep, bool) {
	at, _ := w.PlaceOf(from)
	if w.Stored && w.Place.Kind == record.PlaceStep && w.placePhase() == from {
		at = w.Place
	}
	back, ok := w.returnTarget(at)
	if !ok {
		return record.PlanStep{}, false
	}
	return w.Steps[back.Position-1], true
}

// reportJoined takes the report of the step at place, a step of the join s's task stands at, as
// the join's (record.Store.ReportJoinedStep), with returnTo, the step a failed tester's report
// named as the one its task returns to (0 for none), and settles the join on the record as that
// write leaves it (settleJoin). The tester's completion of its verdict reports its step, and the
// end of the reviewer's round, an approval or a request for changes, reports the reviewer's
// (settleReview).
func (e *Engine) reportJoined(ctx context.Context, tx pgx.Tx, s TaskScope, place, returnTo int, pr *record.PullRequest) error {
	issue, w := s.issue, s.walk
	if err := e.store.ReportJoinedStep(ctx, tx, issue.Key, issue.Generation, w.Task, place, returnTo); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a step of a join reported", "issue", issue.Key, "tree", issue.Tree, "task", w.Task,
		"place", placeWords(record.TaskPlace{Kind: record.PlaceStep, Position: place}), "returnTo", returnTo)
	reported, err := e.scopeAgain(ctx, tx, s)
	if err != nil {
		return err
	}
	return e.settleJoin(ctx, tx, reported, pr)
}

// settleJoin moves s's task, which stands at a join, once each step of the join has reported
// (record.PlanTask.JoinReported), and does nothing before that. Each report is read from its
// role's phases row (joinedStep).
//
//   - A step failed on the current head: the task returns once, to the earliest step the failed reports name: a
//     tester's returnTo (record.PlanTask.JoinReturnTo), else the step returnTarget reads, the first
//     of the type implementation before the join. Its trigger is a review's request for changes
//     where the review failed, and the tester's fail where only the tester failed. The task of the
//     step it returns to carries every report of the join, each step's Handoff line, its verdict
//     and the review's reason. A fail of work already on main is no such step (joinedFailures).
//   - Each failed step's report decides it (a tester's, or a reviewer's GitHub does not decide) and
//     fails only work already on main: no return can take that work back (R7), so each fail
//     stands, records a defect of the issue for each task it fails under the core's failure key
//     (recordJoinedFailures), its agent is told once, and the join goes on as after a pass.
//   - Each step passed on one head, the pull request's: the task moves on to the step after the
//     join, the owner's acceptance on the default steps, whose task names that head with every
//     report of the join.
//   - A push is on its way while a review of the join holds an approval: every report stays, and
//     the join waits for the head the push brings, where it judges each other case here as if that
//     head's synchronize had come first. Nothing restarts or returns on the head the push leaves.
//   - A report is of another head: each stale step starts again on the pull request's head,
//     and the join waits for its report before returning or advancing.
//   - Each step passed on the current heads, but GitHub has not given a merge state the round ends
//     on: keep every report and decision, and wait for GitHub's later answer. A failed step does
//     not wait for that answer: it returns the task at once, as above, with the waiting approval
//     reported as the approval it is.
//   - Where GitHub does not decide the reviewer's step (githubDecides false: the task's own work,
//     or every input the step attests, is on main), its report alone decides it (byReport): it
//     passes on its completion's verdict at the head its report decides at (reportedReviewHead),
//     no approval, merge-state wait or set-aside decision of GitHub's passes, holds or starts it
//     again, and a step that has not completed holds the join (INFRA-3570 spec v135, "A review
//     round").
//
// Each step of the join ends its run with its own report (nameJoinEnds), passed or failed, the
// failed ones returning to the step the task returns to.
func (e *Engine) settleJoin(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) error {
	issue, w := s.issue, s.walk
	if !w.joins() {
		return nil
	}
	task, ok := s.plan.TaskOf(w.Task)
	if !ok {
		return fmt.Errorf("settle the join of task %s of %s: its plan holds no such task", w.Task, issue.Key)
	}
	places := w.joinAt(w.Place)
	for _, at := range places {
		if !slices.Contains(task.JoinReported, at) {
			return nil
		}
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	// A completion that names no commit is of the head its run started at, the task's head then
	// (record.StepStart.StartCommit, written by the run's start, startStep): the head the move into
	// the join started it on, or the one startJoinedAgain started it on again, so a report of a run
	// started again on a head a push brought is of that head and not of the head the push left. A
	// start that named no commit (taskHead names none where the issue's pull request is neither
	// open nor merged by the issue's own merge) and a step whose start the record does not hold
	// leave the commit the step the work came from reported (workFrom), the implementer's handoff
	// commit on the default steps.
	from := ""
	if work, ok := w.workFrom(s.at()); ok {
		row, _ := record.StepRowOf(rows, claim.Role(work.Role), w.Task, work.Position)
		from = row.HandoffCommit
	}
	steps := make([]joinedStep, len(places))
	var failed []joinedStep
	review := -1
	for i, at := range places {
		place := record.TaskPlace{Kind: record.PlaceStep, Position: at}
		role := record.PlaceRoleAt(w.Steps, place)
		row, _ := record.StepRowOf(rows, role, w.Task, at)
		row.Issue, row.Role = issue.Key, role
		run, err := e.entryRunOn(ctx, tx, issue, w, role)
		if err != nil {
			return err
		}
		steps[i] = joinedStep{place: at, row: row, told: cmp.Or(run.StartCommit, from), run: run}
		if role == claim.RoleReviewer {
			review = i
			pulls, err := e.roundPullsOn(ctx, tx, s, pr)
			if err != nil {
				return err
			}
			decides, err := e.githubDecides(ctx, tx, s, pulls.own)
			if err != nil {
				return err
			}
			switch {
			case !decides && !row.Completed():
				// Where GitHub does not decide the reviewer's step (githubDecides false: the task's
				// own work, or every input the step attests, is on main), its report alone decides it
				// (INFRA-3570 spec v135, "A review round"): no approval on GitHub passes it and no
				// round of GitHub's starts it again, so a step that reported nothing yet holds the
				// join until its completion.
				return nil
			case !decides:
				steps[i].byReport, steps[i].reported = true, reportedReviewHead(s, pulls.own, task, row, steps[i].told)
				if steps[i].named, err = e.reportNamed(ctx, tx, s, task, at, run, row); err != nil {
					return err
				}
			default:
				r := e.reviewRound(s.roundAt(), row, pulls)
				steps[i].review, steps[i].reason = r.outcome, r.body
				steps[i].invalidated = r.invalidated
				steps[i].waiting = r.waitsOnMergeState && !r.invalidated
				steps[i].onItsWay = r.codeOnItsWay
				if pr != nil {
					steps[i].told = pr.HeadSHA
				}
			}
		}
		if !steps[i].passed() {
			failed = append(failed, steps[i])
		}
	}
	for _, step := range steps {
		if step.onItsWay {
			return nil
		}
	}
	var stale []joinedStep
	for _, step := range steps {
		if pr != nil && (step.head() != pr.HeadSHA || step.invalidated) {
			stale = append(stale, step)
		}
	}
	if len(stale) > 0 {
		return e.startJoinedAgain(ctx, tx, s, steps, stale, task.JoinReturnTo, pr)
	}
	reports := make([]record.PhaseRow, len(steps))
	for i, step := range steps {
		reports[i] = step.row
	}
	// A failed step whose report decides it and fails only work already on main returns nothing: the
	// fail stands, records its defects, and the join goes on as after a pass (joinedFailures; the
	// workflow core's recordMergedDefects and goesOnFailed; LEGION's ruling of 2026-12-21 11:46:41Z).
	fails, goesOn, err := e.joinedFailures(ctx, tx, s, task, failed)
	if err != nil {
		return err
	}
	if !goesOn {
		if err := e.recordJoinedFailures(ctx, tx, s, task, fails); err != nil {
			return err
		}
		return e.returnJoin(ctx, tx, s, steps, failed, task.JoinReturnTo, review, reports, pr)
	}
	for _, step := range steps {
		if step.waiting {
			return nil
		}
	}
	if err := e.recordJoinedFailures(ctx, tx, s, task, fails); err != nil {
		return err
	}
	trigger, handoff := TriggerTesterPassed, steps[0].row
	if review >= 0 {
		trigger, handoff = TriggerReviewApproved, steps[review].row
	}
	if err := e.nameJoinEnds(ctx, s, steps, 0); err != nil {
		return err
	}
	return e.transitionReporting(ctx, tx, s, trigger, record.TaskPlace{}, handoff, pr, "", reports)
}

// returnJoin is settleJoin's return of s's task for the failed steps of the join steps, kept being
// the earliest step a failed tester's report named (record.PlanTask.JoinReturnTo) and review the
// index of the review among steps, -1 for none: one move back to the earliest step the failed
// reports name, as settleJoin says, carrying reports.
func (e *Engine) returnJoin(ctx context.Context, tx pgx.Tx, s TaskScope, steps, failed []joinedStep, kept, review int,
	reports []record.PhaseRow, pr *record.PullRequest) error {
	w := s.walk
	target := 0
	if back, ok := w.returnTarget(w.Place); ok {
		target = back.Position
	}
	earliest := 0
	for _, step := range failed {
		named := target
		if step.row.Role == claim.RoleTester && kept > 0 {
			named = kept
		}
		if named > 0 && (earliest == 0 || named < earliest) {
			earliest = named
		}
	}
	trigger, handoff, reason := TriggerTesterFailed, failed[0].row, ""
	if review >= 0 && !steps[review].passed() {
		trigger, handoff = TriggerReviewRejected, steps[review].row
		reason = steps[review].reason
	}
	var to record.TaskPlace
	if earliest > 0 {
		to = record.TaskPlace{Kind: record.PlaceStep, Position: earliest}
	}
	if err := e.nameJoinEnds(ctx, s, steps, earliest); err != nil {
		return err
	}
	return e.transitionReporting(ctx, tx, s, trigger, to, handoff, pr, reason, reports)
}

// joinedFailure is a failed step of a join whose report decides it, as the workflow core reads a
// report's fail (recordMergedDefects): the tasks its report fails (named, namedFailures), those of
// them whose work is already on main (onMain), and whether every one is (allOnMain, the core's
// onMainFailure).
type joinedFailure struct {
	step      joinedStep
	named     []string
	onMain    []string
	allOnMain bool
}

// joinedFailures is each step of failed, the failed steps of the join s's task (task) stands at,
// whose report decides it, a tester's, or a reviewer's GitHub does not decide (byReport), read as a
// joinedFailure; and whether the join goes on as after a pass: every failed step's report decides it
// and fails only work already on main, which no return can take back (R7; spec v135, "Work on
// main"; LEGION's ruling of 2026-12-21 11:46:41Z: a step that attests and fails work on main, a
// tester's included, stands and records its defect). A reviewer's step GitHub decides fails nothing
// its report decides: the join returns as it would.
func (e *Engine) joinedFailures(ctx context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask, failed []joinedStep) ([]joinedFailure, bool, error) {
	var fails []joinedFailure
	goesOn := true
	for _, step := range failed {
		if step.row.Role == claim.RoleReviewer && !step.byReport {
			goesOn = false
			continue
		}
		named, err := e.namedFailures(ctx, tx, s, task, step)
		if err != nil {
			return nil, false, err
		}
		fail := joinedFailure{step: step, named: named}
		for _, id := range named {
			input, _ := s.plan.TaskOf(id)
			on, err := e.onMain(ctx, tx, s.issue, s.plan, input)
			if err != nil {
				return nil, false, err
			}
			if on {
				fail.onMain = append(fail.onMain, id)
			}
		}
		fail.allOnMain = len(named) > 0 && len(fail.onMain) == len(named)
		goesOn = goesOn && fail.allOnMain
		fails = append(fails, fail)
	}
	return fails, goesOn, nil
}

// namedFailures is each task the failed report of step, a step of the join task stands at, fails,
// as the workflow core names them (namedFailed): at a step that attests no input, task itself; at one
// that attests inputs, the inputs its report named (reportNamed: the report's own list where its row
// keeps it, else the failure evidence of its run and task's join attempt), else the step's one input
// where it attests one; none otherwise.
func (e *Engine) namedFailures(ctx context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask, step joinedStep) ([]string, error) {
	inputs := s.plan.AttestedInputs(task.Task, step.place)
	if len(inputs) == 0 {
		return []string{task.Task}, nil
	}
	failed, err := e.reportNamed(ctx, tx, s, task, step.place, step.run, step.row)
	if err != nil || len(failed) > 0 {
		return failed, err
	}
	if len(inputs) == 1 {
		return inputs, nil
	}
	return nil, nil
}

// recordJoinedFailures records each of fails as the workflow core's recordMergedDefects records a
// report's fail: a defect of the issue for each task it fails whose work is on main, in the core's
// words (mergedDefectWords) for the step's role at the head its report names, under the core's key
// of the failure of that task's work (failureKey), through the door the core's carrier writes it with
// (RecordDefect). Where every task it fails is on main, each defect is tied to the step's report
// (record.MainFailureSource, where the step's row keeps the report's key) and the step's agent is
// told once that its fail stands (tellFailStands).
func (e *Engine) recordJoinedFailures(ctx context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask, fails []joinedFailure) error {
	for _, fail := range fails {
		step, row := fail.step, fail.step.row
		noRun := step.run.Entry.Entry == 0
		var source *record.MainFailureSource
		if fail.allOnMain && row.HandoffKey != "" {
			source = &record.MainFailureSource{Task: task.Task, Place: int64(step.place), StepTask: row.StepTask, StepPlace: row.StepPlace,
				ReportKey: row.HandoffKey, NoRun: noRun, Entry: step.run.Entry.Entry, Attempt: int64(task.JoinAttempt)}
		}
		for _, id := range fail.onMain {
			failed, _ := s.plan.TaskOf(id)
			key, err := e.failureKey(ctx, tx, s.issue, failed)
			if err != nil {
				return err
			}
			text := mergedDefectWords(s.issue.Key, task.Task, step.place, string(row.Role), id, row.Summary, row.HandoffRecord, noRun)
			if err := e.RecordDefect(ctx, tx, s.issue, row.Role, row.HandoffCommit, text, key, source); err != nil {
				return err
			}
		}
		if fail.allOnMain {
			if err := e.tellFailStands(ctx, tx, s, task, step, fail.named); err != nil {
				return err
			}
		}
	}
	return nil
}

// failureKey is the workflow core's failureKey (core/workflow/attest.go) over the record: the key
// of a fail of x's work on main, the issue, its generation, x, x's own pull request (repo#number,
// none where it has none) and x's head on main (the core's mainHead: its own pull request's head
// where that merged to main, else its passed head). Every fail of that work at that head in that
// generation, from any step, is one defect of the issue (RecordDefect).
func (e *Engine) failureKey(ctx context.Context, tx pgx.Tx, issue record.Issue, x record.PlanTask) (string, error) {
	pr, err := e.store.PullRequestRowOfTask(ctx, tx, x.ID)
	if err != nil {
		return "", err
	}
	pull, head := "", x.PassedHead
	if pr != nil {
		pull = prName(pr.Repo, pr.Number)
		if record.IssueMerged(pr) {
			head = pr.HeadSHA
		}
	}
	return fmt.Sprintf("%s:%d:%s:%s:%s", issue.Key, issue.Generation, x.Task, pull, head), nil
}

// tellFailStands tells the agent of step, a step of the join task stands at, once that its fail at
// the head its report names stands, every task it fails, failed, being already on main, as the
// workflow core tells it (tellFailStands, tellOnce): under the core's told record of kind
// attestation-failure-on-main, keyed on the issue, its generation, the task, the step's run entry
// (after its role where the role is not the reviewer), the task's join attempt, the task's own pull
// request and that head, so a request for changes on GitHub at that head and the fail tell once
// between them. It goes to the claim the report came from (the step's row), else to the worker of
// the step's run (entryWorker), as the engine's other tells of work on main go.
func (e *Engine) tellFailStands(ctx context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask, step joinedStep, failed []string) error {
	row := step.row
	run := strconv.FormatInt(step.run.Entry.Entry, 10)
	if row.Role != claim.RoleReviewer {
		run = string(row.Role) + ":" + run
	}
	key := fmt.Sprintf("%s:%d:%s:%s:%d:task %s's pull request:%s", s.issue.Key, s.issue.Generation, task.Task, run, task.JoinAttempt,
		task.Task, row.HandoffCommit)
	fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-failure-on-main", key)
	if err != nil || !fresh {
		return err
	}
	token := row.Claim
	if token == "" {
		if token, err = entryWorker(s, row.Role, step.run); err != nil {
			return err
		}
	}
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: row.Role, Claim: token,
		Body: failStandsOnMainWords(task.Task, row.HandoffCommit, failed)})
}

// mergedDefectWords is the workflow core's mergedDefectWords (core/workflow/words_attest.go): the
// text of the defect a fail of failed's work on main records, step place (role) of task having
// failed it, holding the step's report, its record and summary.
func mergedDefectWords(issue, task string, place int, role, failed, summary, handoff string, noRun bool) string {
	source := "record " + handoff
	if noRun {
		source += ", no run of the step was open"
	}
	return fmt.Sprintf("Step %d (%s) of task %s of %s failed task %s, whose work is already on main, so no return can take it back. Its report (%s): %s",
		place, role, task, issue, failed, source, summary)
}

// failStandsOnMainWords is the workflow core's failStandsOnMainWords (core/workflow/words_attest.go):
// the words told the agent of task's step at head once its fail stands because every task it fails,
// failed, is already on main.
func failStandsOnMainWords(task, head string, failed []string) string {
	if len(failed) == 1 && failed[0] == task {
		return fmt.Sprintf("The fail of task %s's step at head %s stands, and task %s's own work is already on main, so no return can take that work back. "+
			"Legion recorded a defect of the issue for it, which the issue's next change carries.", task, head, task)
	}
	return fmt.Sprintf("The fail of task %s's step at head %s stands, and the work of the tasks it fails, %v, is already on main, so no return can take that work back. "+
		"Legion recorded a defect of the issue for each, which the issue's next change carries.", task, head, failed)
}

// startJoinedAgain starts again each step of stale, steps of the join s's task stands at whose
// reports are of another head than pr's or whose review round no longer ends on its pull requests.
// steps is every step of the join. Their reports are taken back (record.Store.RetractJoinedReport)
// with kept, the return target a failed tester's report named, kept where the tester's report is
// of the current head and cleared where it is stale. Their handoffs are cleared (clearHandoff),
// and each starts on pr's head, told why.
func (e *Engine) startJoinedAgain(ctx context.Context, tx pgx.Tx, s TaskScope, steps, stale []joinedStep, kept int, pr *record.PullRequest) error {
	issue, w := s.issue, s.walk
	said := make([]string, len(steps))
	for i, step := range steps {
		said[i] = fmt.Sprintf("step %d (%s) on %s", step.place, step.row.Role, step.head())
	}
	for _, step := range stale {
		if step.row.Role == claim.RoleTester {
			kept = 0
		}
	}
	for _, step := range stale {
		if err := e.store.RetractJoinedReport(ctx, tx, issue.Key, issue.Generation, w.Task, step.place, kept); err != nil {
			return err
		}
		if err := e.clearHandoff(ctx, tx, issue, w, step.row.Role); err != nil {
			return err
		}
	}
	again, err := e.scopeAgain(ctx, tx, s)
	if err != nil {
		return err
	}
	reports := strings.Join(said, ", ")
	reason := fmt.Sprintf("the steps that run together reported on different heads: %s, and the pull request's head is %s, so each step whose report is of another head runs again on %s; a report counts for the head its handoff record names",
		reports, pr.HeadSHA, pr.HeadSHA)
	for _, step := range stale {
		if step.invalidated {
			reason = fmt.Sprintf("the review round no longer ends on the current pull requests, so the reviewer runs again on %s; each step's report must still decide the work it reads", pr.HeadSHA)
			break
		}
	}
	e.logOnCommit(ctx, "workflow: the steps of a join need current reports again", "issue", issue.Key, "tree", issue.Tree, "task", w.Task,
		"reports", reports, "head", pr.HeadSHA)
	report := startReport(again.issue, record.PhaseRow{}, priorReportsOf(again.walk))
	return e.start(ctx, tx, again, again.walk.endingRole(again.workPhase()),
		record.WaitedStart{StartReport: report, StartReason: reason}, decidedPull(pr))
}

// nameJoinEnds names the end of the run of each step of the join s's task stands at, steps, by its
// own report, before the move that ends them: passed for a pass, and failed, returning to the step
// at place returnTo where it is above 0, for a fail, each with its role's handoff record. The move's
// own naming of its ends (nameMoveEnd) then leaves them as they are.
func (e *Engine) nameJoinEnds(ctx context.Context, s TaskScope, steps []joinedStep, returnTo int) error {
	stood := standingSteps(s)
	for _, step := range steps {
		end := StepEnd{Result: ResultPassed, Report: step.row.HandoffRecord}
		if !step.passed() {
			end.Result = ResultFailed
			if returnTo > 0 {
				end.ReturnedTo = new(returnTo)
			}
		}
		at := slices.IndexFunc(stood, func(one standing) bool { return one.place.Place == step.place })
		if at < 0 {
			continue
		}
		if err := e.nameEnd(ctx, s.issue, stood[at], end); err != nil {
			return err
		}
	}
	return nil
}

// joinedStartReport renders each joined step's report and review verdict. The standing supplies
// the selected pull request separately, as for an ordinary start.
func joinedStartReport(issue record.Issue, reports []record.PhaseRow, to priorReports) string {
	var text strings.Builder
	for _, row := range reports {
		text.WriteString(startReport(issue, row, to))
		if row.Role == claim.RoleReviewer && row.Decision != nil && row.Decision.State != "" {
			fmt.Fprintf(&text, " %s: %s at head %s.", githubDecisionLabel, row.Decision.State, row.Decision.Head)
		}
	}
	return text.String()
}

// moveReport renders the ordinary handoff or every report of a joined move.
func moveReport(issue record.Issue, handoff record.PhaseRow, reports []record.PhaseRow, to priorReports) string {
	if reports == nil {
		return startReport(issue, handoff, to)
	}
	return joinedStartReport(issue, reports, to)
}

// endNotices is what a move of w's task out of from tells the architect of the step it ends: one,
// the notice of that step's end (noticeFor), and, for the move of a join that tells one, reports
// being its steps' phases rows in place order, a phase-finished for each step of the join in its
// place, with that step's role, the phase its role runs as, its worker's summary and, from the
// tester, its verdict. The last notice keeps the move's reason, including the pull requests named
// at acceptance. noticeFor tells a phase-finished or nothing, so the kind of each is that constant,
// which the walk of the senders of a person's decision reads
// (TestDecisionSendersAskWhetherTheReviewIsStillThePersonsWord).
func endNotices(one record.Notice, w Walk, from phase.Phase, reports []record.PhaseRow) []record.Notice {
	if reports == nil || one.Kind == "" {
		return []record.Notice{one}
	}
	place, _ := w.PlaceOf(from)
	if len(reports) > 0 && reports[0].StepTask == w.Task && reports[0].StepPlace > 0 {
		place = record.TaskPlace{Kind: record.PlaceStep, Position: reports[0].StepPlace}
	}
	places := w.joinAt(place)
	notices := make([]record.Notice, len(reports))
	for i, row := range reports {
		ran := from
		if i < len(places) {
			ran = w.steps()[places[i]-1]
		}
		notices[i] = record.Notice{Kind: "phase-finished", Role: row.Role, Phase: ran, Summary: row.Summary, Verdict: row.Verdict}
		if i == len(reports)-1 {
			notices[i].Reason = one.Reason
		}
	}
	return notices
}
