package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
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
// kept where its role keeps it, on its phases row: the tester's completion, its commit, its handoff
// record and its test record's check states serial, and the reviewer's review, its decision at the
// head it read. A tester whose test record carries a serial gives no verdict: the check states at
// the head it tested decide its step. One whose record carries none gives its verdict, which
// decides its step instead (verdictMove). Either decision is its report (decideTesting). The task
// keeps which of them the join has taken and the earliest step a failed one named
// (record.PlanTask.JoinReported, JoinReturnTo). When each step has reported, the join moves once
// (settleJoin): on to the step after it where each passed on one head, the pull request's, or
// back, once, to the earliest step
// the reports name, carrying every report. A step of the join sends the work back with its report
// alone: a move back from one of them is refused (backwardRefusal), since it would return the task
// before the others reported.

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
// the step's role, and told, the head its latest run started at (record.StepStart.StartCommit),
// else the commit the step the work came from reported (workFrom). For the reviewer, review and
// reason are its whole round's outcome and rejection body, including linked pull requests,
// invalidated says a head or decision needs another review, waiting says only GitHub's merge state
// holds the round, onItsWay says the review holds an approval while a push is on its way, and told
// is the task's current head. For the tester, failing is the testing move back the held states at
// its tested head decide (judgeTested), nil for a pass, and testWaits says those states decide
// nothing yet; a tester whose test record carries no serial is judged by its verdict instead
// (decideTesting), so failing and testWaits are both unset and passed reads that verdict.
type joinedStep struct {
	place       int
	row         record.PhaseRow
	told        string
	review      roundOutcome
	reason      string
	invalidated bool
	waiting     bool
	onItsWay    bool
	failing     *testingMove
	testWaits   bool
}

// passed says whether the step's report is a pass: the reviewer's approval, the tester's check
// states with no check that fails at its tested head, or, where its record carries no serial, its
// own verdict, and another role's verdict pass. An approval
// that stands on unchanged heads and waits only on GitHub's merge state (waiting) is a pass:
// GitHub's answer decides when the join may advance, not the review's verdict.
func (j joinedStep) passed() bool {
	switch {
	case j.row.Role == claim.RoleReviewer:
		return j.review == roundApproved || j.waiting
	case j.row.Role == claim.RoleTester && j.row.StatesSerial != nil:
		return j.failing == nil
	}
	return j.row.Verdict == "pass"
}

// head is the commit the step's report is of: the head the reviewer's decision read, and the
// commit every other role's completion reported, or, for a completion that named none (a handoff
// record whose body names no readable head), the head its run started at (told).
func (j joinedStep) head() string {
	if j.row.Role == claim.RoleReviewer {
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
// write leaves it (settleJoin). The testing move's decision on the tester's completion reports the
// tester's step (decideTesting), and the end of the reviewer's round, an approval or a request for
// changes, reports the reviewer's (settleReview).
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
//     where the review failed, which counts one review round (recordRound), and the tester's fail
//     where only the tester failed, which counts none. The task of the step it returns to carries
//     every report of the join, each step's Handoff line and the review's reason, and, where the
//     tester failed, the testing move naming each check that does not pass at its tested head.
//   - Each step passed on one head, the pull request's: the task moves on to the step after the
//     join, the owner's acceptance on the default steps, whose task names that head with every
//     report of the join.
//   - A push is on its way while a review of the join holds an approval: every report stays, and
//     the join waits for the head the push brings, where it judges each other case here as if that
//     head's synchronize had come first. Nothing restarts or returns on the head the push leaves.
//   - A report is of another head: each stale step starts again on the pull request's head,
//     and the join waits for its report before returning or advancing.
//   - The states held at the tester's tested head decide nothing now, though they decided its
//     report (a later state event of that head): the join waits, as for a step that has not
//     reported, and the event that decides the states again reports the tester's step again.
//   - Each step passed on the current heads, but GitHub has not given a merge state the round ends
//     on: keep every report and decision, and wait for GitHub's later answer. A failed step does
//     not wait for that answer: it returns the task at once, as above, with the waiting approval
//     reported as the approval it is.
//
// The tester's step is judged on the states the daemon holds at its tested head, as the testing
// move judges it (judgeTested), or, where its test record carries no serial, on its verdict
// (joinedStep.passed). Each step of the join ends its run with its own report (nameJoinEnds),
// passed or failed, the failed ones returning to the step the task returns to.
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
		steps[i] = joinedStep{place: at, row: row, told: cmp.Or(run.StartCommit, from)}
		if role == claim.RoleReviewer {
			review = i
			pulls, err := e.roundPullsOn(ctx, tx, s, pr)
			if err != nil {
				return err
			}
			r := e.reviewRound(s.roundAt(), row, pulls)
			steps[i].review, steps[i].reason = r.outcome, r.body
			steps[i].invalidated = r.invalidated
			steps[i].waiting = r.waitsOnMergeState && !r.invalidated
			steps[i].onItsWay = r.codeOnItsWay
			if pr != nil {
				steps[i].told = pr.HeadSHA
			}
		}
		if role == claim.RoleTester && row.StatesSerial != nil {
			judged, err := e.judgeTested(ctx, tx, issue, row, pr)
			if err != nil {
				return err
			}
			steps[i].failing, steps[i].testWaits = judged.back, judged.wait != nil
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
	for _, step := range steps {
		if step.testWaits {
			return nil
		}
	}
	// The tester's inputs are attested here, once the states decide its step on the head the join
	// settles on, as a lone testing step attests them when its move is decided (decideTesting). A
	// tester whose record carries no serial attested them at its completion, from its verdict.
	for _, step := range steps {
		if step.row.Role != claim.RoleTester || step.row.StatesSerial == nil {
			continue
		}
		if s, err = e.testerAttestations(ctx, tx, s, step.row, step.failing != nil); err != nil {
			return err
		}
	}
	reports := make([]record.PhaseRow, len(steps))
	for i, step := range steps {
		reports[i] = step.row
	}
	if len(failed) > 0 {
		return e.returnJoin(ctx, tx, s, steps, failed, task.JoinReturnTo, review, reports, pr)
	}
	for _, step := range steps {
		if step.waiting {
			return nil
		}
	}
	trigger, handoff := TriggerTesterPassed, steps[0].row
	if review >= 0 {
		trigger, handoff = TriggerReviewApproved, steps[review].row
	}
	if err := e.nameJoinEnds(ctx, s, steps, 0); err != nil {
		return err
	}
	return e.transitionReporting(ctx, tx, s, trigger, record.TaskPlace{}, handoff, pr, moveWhy{}, reports)
}

// returnJoin is settleJoin's return of s's task for the failed steps of the join steps, kept being
// the earliest step a failed tester's report named (record.PlanTask.JoinReturnTo) and review the
// index of the review among steps, -1 for none: one move back to the earliest step the failed
// reports name, as settleJoin says, carrying reports, the review's reason where it failed and the
// tester's testing move where the tester failed.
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
	trigger, handoff := TriggerTesterFailed, failed[0].row
	var why moveWhy
	for _, step := range failed {
		if step.row.Role == claim.RoleTester && step.failing != nil {
			why.Testing = step.failing
		}
	}
	if review >= 0 && !steps[review].passed() {
		trigger, handoff = TriggerReviewRejected, steps[review].row
		why.Reason = steps[review].reason
	}
	var to record.TaskPlace
	if earliest > 0 {
		to = record.TaskPlace{Kind: record.PlaceStep, Position: earliest}
	}
	if err := e.nameJoinEnds(ctx, s, steps, earliest); err != nil {
		return err
	}
	return e.transitionReporting(ctx, tx, s, trigger, to, handoff, pr, why, reports)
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
			fmt.Fprintf(&text, " %s: %s at head %s.", reviewerVerdictLabel, row.Decision.State, row.Decision.Head)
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
// place, with that step's role, the phase its role runs as, its worker's summary and, from a step
// of a role the deployment defines, its verdict (StepVerdict). No tester's verdict is told: where
// the move carries the tester's testing move (testing, the move back the held states decide), the
// tester's notice is that move's notice, naming the tested head and each check that does not pass
// there (testingMove.notice). The last notice keeps the move's reason, including the pull requests
// named at acceptance. noticeFor tells a phase-finished or nothing, so the kind of each is that
// constant, which the walk of the senders of a person's decision reads
// (TestDecisionSendersAskWhetherTheReviewIsStillThePersonsWord).
func endNotices(one record.Notice, w Walk, from phase.Phase, reports []record.PhaseRow, testing *testingMove) []record.Notice {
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
		notices[i] = record.Notice{Kind: "phase-finished", Role: row.Role, Phase: ran, Summary: row.Summary}
		switch {
		case row.Role == claim.RoleTester && ran == phase.Testing && testing != nil:
			notices[i] = testing.notice(row)
		case ran == phase.Step:
			notices[i].StepVerdict = row.Verdict
		}
		if i == len(reports)-1 && one.Reason != "" {
			notices[i].Reason = one.Reason
		}
	}
	return notices
}
