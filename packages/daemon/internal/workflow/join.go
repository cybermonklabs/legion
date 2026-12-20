package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
// (record.PlanTask.JoinReported, JoinReturnTo). Main's engine moved the join once each step had
// reported (settleJoin, from its review round): on to the step after it where each passed on one
// head, the pull request's, or back, once, to the earliest step the reports name, carrying every
// report. S3 deletes that round, and the workflow core models no join, so at S3's head a join does
// not move and a review at a join decides nothing but the failure on main (joinedRejectionOnMain).
// Production refuses every join (plan.Supported) until JoinsSmall moves the join into the core. A
// step of the join sends the work back with its report alone: a move back from one of them is
// refused (backwardRefusal), since it would return the task before the others reported.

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
// join moves nothing by itself: the join moved once each of its steps had reported (main's
// settleJoin; at S3's head no join moves, see above), on the trigger of what they came to.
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

// joinedRejectionOnMain is the one outcome of a review of a task at a join that S3 keeps of main's
// engine: settleReview's joined path and its rejectedAttestation chain (2b8147d7
// workflow/review.go:1737-1766, workflow/attestation.go:478-575). The workflow core models no join,
// and production refuses every join (plan.Supported, plan/validate.go:249; pinned by
// TestAJoinIsRefusedUntilJoinsAreEnabled). So at S3's head a review of a task that stands at a join
// holding its reviewer's step (joined, that step's place) decides nothing, with one exception. A
// request for changes on the task's own pull request, from a person with write access or from the
// review App for the reviewer's claim at the head the record holds, whose failure names only work on
// main tells the reviewer once that the failure is main's, as main's rejectionReturnsWork did, and
// records nothing. The failure names the task itself where it implements; otherwise the inputs its
// failed evidence names at the review's head, or its one attested input where the review read that
// input's passed head. JoinsSmall's join work moves the join's round into the core and deletes this.
func (e *Engine) joinedRejectionOnMain(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest, fact intake.PullRequestReview, joined int) error {
	if !strings.EqualFold(fact.State, "changes_requested") || s.plan == nil || !s.plan.TaskAttestations {
		return nil
	}
	if own, err := e.scopePullRequestRow(ctx, tx, s); err != nil || own == nil || own.Repo != pr.Repo || own.Number != pr.Number {
		return err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return err
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	token, err := entryWorker(s, claim.RoleReviewer, entry)
	if err != nil {
		return err
	}
	head := e.reviewHead(fact)
	if e.byReviewApp(fact.Author) {
		if submission(fact).Claim != token || head != pr.HeadSHA {
			return nil
		}
	} else if !fact.AuthorCanWrite {
		return nil
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	failed := []string{task.Task}
	if !s.plan.Implements(task.Task) {
		evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
		if err != nil {
			return err
		}
		inputs := s.plan.AttestedInputs(task.Task, joined)
		failed = failedInputs(s.plan, task, joined, entry.Entry.Entry, evidence)
		for _, id := range failed {
			a, _ := evidenceOf(evidence, id, task.Task, joined)
			input, _ := s.plan.TaskOf(id)
			if a.ReadHead != head || a.SourceHead != input.PassedHead {
				return nil
			}
		}
		if len(failed) == 0 {
			if len(inputs) != 1 {
				return nil
			}
			input, _ := s.plan.TaskOf(inputs[0])
			if input.PassedHead == "" || !(head == input.PassedHead || task.JoinedHead == head && task.JoinedInputs[input.Task] == input.PassedHead) {
				return nil
			}
			failed = inputs
		}
	}
	for _, id := range failed {
		input, _ := s.plan.TaskOf(id)
		if merged, err := e.ownPullRequestMerged(ctx, tx, s.issue, s.plan, input); err != nil || !merged {
			return err
		}
	}
	key := fmt.Sprintf("%s:%d:%s:%d:%d:%s", s.issue.Key, s.issue.Generation, s.walk.Task, entry.Entry.Entry, s.walk.JoinAttempt, head)
	if fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-failure-on-main", key); err != nil || !fresh {
		return err
	}
	sorted := slices.Sorted(slices.Values(failed))
	body := fmt.Sprintf("A review of task %s's pull request at head %s requested changes in task %s's step, and every implementation task that step fails, %s, "+
		"is merged as that task's own work, so no return can take that work back: the failure is main's. Nothing was sent back. "+
		"Approve the pull request, then pass this step, and tell the architect what fails on main.", s.walk.Task, head, s.walk.Task, strings.Join(sorted, ", "))
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: body})
}
