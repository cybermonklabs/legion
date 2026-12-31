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

func (w Walk) joins() bool {
	return w.Stored && w.Place.Kind == record.PlaceStep && w.Place.Position >= 1 &&
		w.Place.Position < len(w.Steps) && w.Steps[w.Place.Position].Together
}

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

func stepTrigger(trigger TriggerKind) bool {
	return trigger != TriggerGateOpened && trigger != TriggerPullRequestMerged && trigger != TriggerBackward
}

func (s TaskScope) stepView(place int) TaskScope {
	view := s
	view.join = s.at()
	view.walk.Place = record.TaskPlace{Kind: record.PlaceStep, Position: place}
	view.run = record.StepRef{}
	return view
}

func (s TaskScope) of(role claim.Role) TaskScope {
	if s.join != "" || s.at() != s.walk.placePhase() {
		return s
	}
	if at := s.walk.joinedPlace(role); at > s.walk.Place.Position {
		return s.stepView(at)
	}
	return s
}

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

type joinedStep struct {
	place       int
	row         record.PhaseRow
	told        string
	review      roundOutcome
	reason      string
	invalidated bool
	waiting     bool
	onItsWay    bool
	// standsAt is the pull request's head where the reviewer app's approval stands there by Dispatch's
	// answer, or waits for that answer; head reads the step there.
	standsAt string
}

func (j joinedStep) passed() bool {
	if j.row.Role == claim.RoleReviewer {
		return j.review == roundApproved || j.waiting
	}
	return j.row.Verdict == "pass"
}

func (j joinedStep) head() string {
	if j.row.Role == claim.RoleReviewer {
		if j.review == roundRejected && (j.row.Decision == nil || j.row.Decision.State != "changes_requested") {
			return j.told
		}
		if j.row.Decision == nil {
			return ""
		}
		if j.standsAt != "" && j.row.Decision.State == "approved" {
			return j.standsAt
		}
		return j.row.Decision.Head
	}
	return cmp.Or(j.row.HandoffCommit, j.told)
}

// reviewed gives the reviewer's step of a join its review round r on the pull request pr: the step
// waits while the round waits on GitHub's merge state or on Dispatch's answer and keeps the reviewer's
// report, and it reads at pr's head where its approval stands there or waits for that answer.
func (j joinedStep) reviewed(r round, pr *record.PullRequest) joinedStep {
	j.review, j.reason = r.outcome, r.body
	j.invalidated = r.invalidated
	j.waiting = (r.waitsOnMergeState || r.forwardPending) && !r.invalidated
	j.onItsWay = r.codeOnItsWay
	if pr != nil {
		j.told = pr.HeadSHA
		if r.carried || r.forwardPending {
			j.standsAt = pr.HeadSHA
		}
	}
	return j
}

// staleAt says that the step must run again on the pull request pr: it read another head, or its
// round set its report aside.
func (j joinedStep) staleAt(pr *record.PullRequest) bool {
	return pr != nil && (j.head() != pr.HeadSHA || j.invalidated)
}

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
			steps[i] = steps[i].reviewed(e.reviewRound(s.roundAt(), row, pulls), pr)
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
		if step.staleAt(pr) {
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
	return e.transitionReporting(ctx, tx, s, trigger, record.TaskPlace{}, handoff, pr, "", reports)
}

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

func moveReport(issue record.Issue, handoff record.PhaseRow, reports []record.PhaseRow, to priorReports) string {
	if reports == nil {
		return startReport(issue, handoff, to)
	}
	return joinedStartReport(issue, reports, to)
}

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
