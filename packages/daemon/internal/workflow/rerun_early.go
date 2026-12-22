package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// R24 on the engine's own transition (transitionReporting), as the workflow core's returnWork and
// rerunEarly decide it on a report: "The failed step keeps no pass on the task. It runs again once
// the last step of the task passed. Each failure of that step in such a run again counts as one
// return." The step is one that attests its own task before the task's last step of the type
// implementation (Walk.earlyAttesting). Its fail writes the verdict fail on its row
// (writeEarlyFail); the pass of the task's last step enters the first such step owed (rerunOwed),
// not moved back and with no return counted; a pass of a run again (rerunning) enters the next one
// owed, or takes the task past its last step as that step's pass did; and a fail of a run again
// returns the work to the task's last implementation step, one return of the task.

// lastImplementation is the place of the last step of the type implementation of w's task
// (record.StepOfPlace of the retro), 0 where it has none or the run has no plan rows: the workflow
// core's lastImplementation.
func (w Walk) lastImplementation() int {
	if !w.Stored {
		return 0
	}
	step, ok := record.StepOfPlace(w.Steps, record.TaskPlace{Kind: record.PlaceRetro})
	if !ok {
		return 0
	}
	return step.Position
}

// earlyAttesting says whether the step at place p of w's task attests the task's own work before
// last, the place of its last step of the type implementation (R24): in a run whose completion
// rules are task attestations, a step of the task that attests (record.AttestingStep) standing
// before that step. It is the workflow core's earlyAttesting, with last read once by its caller.
func (w Walk) earlyAttesting(p, last int) bool {
	return w.TaskAttestations && p >= 1 && p < last && record.AttestingStep(w.Steps[p-1])
}

// earlyRun is what R24 reads on the record for the move of a task (readEarlyRun): the place of its
// last step of the type implementation, whether a step of it attests its own work before that step
// (early), the issue's phases rows, and whether the task stands at a run again of such a step
// (again, the workflow core's rerunning).
type earlyRun struct {
	last  int
	early bool
	rows  []record.PhaseRow
	again bool
}

// stands says whether w's task stands at a step that attests its own work before its last
// implementation step.
func (r earlyRun) stands(w Walk) bool {
	return w.Place.Kind == record.PlaceStep && w.earlyAttesting(w.Place.Position, r.last)
}

// readEarlyRun reads earlyRun for the task of s in tx. Where no step of the task attests its own
// work before its last implementation step, R24 moves nothing, and it reads nothing.
func (e *Engine) readEarlyRun(ctx context.Context, tx pgx.Tx, s TaskScope) (earlyRun, error) {
	w := s.walk
	r := earlyRun{last: w.lastImplementation()}
	for p := 1; p < r.last && !r.early; p++ {
		r.early = w.earlyAttesting(p, r.last)
	}
	if !r.early {
		return r, nil
	}
	rows, err := e.store.Phases(ctx, tx, s.issue.Key)
	if err != nil {
		return earlyRun{}, err
	}
	runs, err := e.store.EntryRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return earlyRun{}, err
	}
	r.rows, r.again = rows, rerunning(s.issue, w, r.last, rows, runs)
	return r, nil
}

// rerunning is the workflow core's rerunning on the record: w's task, of issue, stands at a step
// that attests its own work before its last implementation step, last; the row of its last step
// holds a completion; and the run of its place whose start raised its latest entry at the issue's
// generation was entered with no move back (record.RunEntry.MovedBack), as only a run again enters
// such a step once the last step completed.
func rerunning(issue record.Issue, w Walk, last int, rows []record.PhaseRow, runs []record.Run) bool {
	if w.Place.Kind != record.PlaceStep || !w.earlyAttesting(w.Place.Position, last) {
		return false
	}
	n := len(w.Steps)
	if row, _ := record.StepRowOf(rows, claim.Role(w.Steps[n-1].Role), w.Task, n); row.CompletedAt.IsZero() {
		return false
	}
	place := w.Place.StepPlace(w.Task)
	var latest record.Run
	for _, run := range runs {
		if run.Ref.Issue() == issue.Key && run.Ref.Generation() == issue.Generation && run.Ref.Place() == place && run.Entry.Entry > latest.Entry.Entry {
			latest = run
		}
	}
	return latest.Entry.Entry > 0 && !latest.Entry.MovedBack
}

// failedEarly is the workflow core's failedEarly on rows: the row of the step at place p of w's
// task holds a completion with the verdict fail, which a fail of that step writes on it
// (writeEarlyFail).
func failedEarly(rows []record.PhaseRow, w Walk, p int) bool {
	row, _ := record.StepRowOf(rows, claim.Role(w.Steps[p-1].Role), w.Task, p)
	return !row.CompletedAt.IsZero() && row.Verdict == "fail"
}

// rerunOwed is the workflow core's rerunOwed on the record: the first step of w's task that attests
// its own work before its last implementation step, last, and owes a run again at the task's passed
// head, head: its row holds a failed completion (failedEarly), or its evidence of the task is no
// pass at head; 0 where none does.
func rerunOwed(w Walk, last int, rows []record.PhaseRow, evidence []record.Attestation, head string) int {
	for p := 1; p < last; p++ {
		if !w.earlyAttesting(p, last) {
			continue
		}
		if failedEarly(rows, w, p) {
			return p
		}
		if a, ok := evidenceOf(evidence, w.Task, w.Task, p); ok && (a.SourceHead != head || a.Verdict != "pass") {
			return p
		}
	}
	return 0
}

// writeEarlyFail writes the verdict fail on the row of the step s's task stands at, a step that
// attests its own work before its last implementation step, whatever its role reported, so the
// pass of the task's last step runs it again (rerunOwed): the workflow core's returnWork. rows are
// the issue's phases rows as readEarlyRun read them.
func (e *Engine) writeEarlyFail(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow) error {
	w := s.walk
	p := w.Place.Position
	role := claim.Role(w.Steps[p-1].Role)
	row, _ := record.StepRowOf(rows, role, w.Task, p)
	if row.Verdict == "fail" {
		return nil
	}
	row.Issue, row.Role, row.StepTask, row.StepPlace, row.Verdict = s.issue.Key, role, w.Task, p, "fail"
	return e.store.PutPhase(ctx, tx, row)
}

// lastStepPass is w's task standing at its last step, and the row of that step's pass there
// (passTrigger), whose guard reads pr: the move a run again that passes with no run again owed
// after it takes, as the workflow core's rerunEarly puts the task back at its last step and moveOn
// moves it on from there.
func (w Walk) lastStepPass(pr *record.PullRequest) (Walk, Row, bool) {
	last := w
	last.Place = record.TaskPlace{Kind: record.PlaceStep, Position: len(w.Steps)}
	at := last.placePhase()
	row, ok := last.row(at, passTrigger(last), record.TaskPlace{}, transitionSnapshot(at, pr))
	return last, row, ok
}

// passesStep says whether trigger is the pass of the step a task stands at, one passTrigger names:
// the moves the workflow core's moveOn makes on a report.
func passesStep(trigger TriggerKind) bool {
	switch trigger {
	case TriggerPlannerCompleted, TriggerImplementationReady, TriggerTesterPassed, TriggerReviewApproved, TriggerStepPassed, TriggerSignOff:
		return true
	}
	return false
}
