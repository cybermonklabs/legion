package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// carryReturn is the carry of a return (D7) of task: a role returns its task for a cause that
// stays, out of its retro or its merge, or a stopped task starts again at its first step
// (startAtFirstStep), and each open defect reported in this generation that no change carries yet
// is carried by this generation for task (record.Defect.CarriedTask), so the returned work takes it
// and its merge starts no second change for it. It answers what the start task of that work names:
// every defect the generation carries for task (carriedForTask), those an earlier return of the
// task carried among them.
func (e *Engine) carryReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) ([]record.Defect, error) {
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for i, defect := range open {
		if record.CarriedNow(defect, issue) || defect.Generation != issue.Generation || defect.Kind != record.DefectKindDefect {
			continue
		}
		ids = append(ids, defect.ID)
		open[i].CarriedBy, open[i].CarriedTask = issue.Generation, task
	}
	if len(ids) > 0 {
		if err := e.store.CarryDefects(ctx, tx, issue.Key, issue.Generation, task, ids); err != nil {
			return nil, err
		}
		e.logOnCommit(ctx, "workflow: a return carries the defects of its generation", "issue", issue.Key, "generation", issue.Generation,
			"task", task, "defects", ids)
	}
	return carriedForTask(open, issue, task), nil
}

// carriedForTask is each of open, the issue's open defects oldest first, that is a reported defect
// the issue's generation carries for task from a return (carryReturn). Every other carry names no
// task (record.Store.CarryDefects), so a start of another task, or of task in another generation,
// names none of what this generation's returns of task carried. A start of task's first step reads
// its list from the record (WriteReadyStart's readyReason), so a stop or a later version that
// clears the task's own start text loses none of it.
func carriedForTask(open []record.Defect, issue record.Issue, task string) []record.Defect {
	var carried []record.Defect
	for _, defect := range open {
		if defect.Open() && defect.Kind == record.DefectKindDefect && defect.CarriedBy == issue.Generation && defect.CarriedTask == task {
			carried = append(carried, defect)
		}
	}
	return carried
}

// withNamed is reason, the move's own words for the start task, followed by lead and a line for
// each of carried (reasonLines), or reason alone where carried is empty.
func withNamed(reason, lead string, carried []record.Defect) string {
	if len(carried) == 0 {
		return reason
	}
	named := lead + bulleted(reasonLines(carried))
	if reason == "" {
		return named
	}
	return sentence(reason) + " " + named
}

// withCarried is reason followed by what the start task says of the defects a return of its task
// carries (carryReturn, carriedForTask): each by id with what it says, which this generation's
// work takes. The words reach the task alone: the move posts reason on the issue as it was
// (moveReason), so no role's defect text is posted there.
func withCarried(reason string, carried []record.Defect) string {
	return withNamed(reason, "This return carries these defects of the change, which your work takes:", carried)
}

// carriedByChange is each open reason the next change of issue carries (Defect.CarriedBy is the
// change's generation), of every kind, where trigger is the gate's opening of that change: its first
// start task names them (withChangeReasons). Every other move names none, so it reads nothing.
func (e *Engine) carriedByChange(ctx context.Context, tx pgx.Tx, trigger TriggerKind, issue record.Issue) ([]record.Defect, error) {
	if trigger != TriggerGateOpened || !record.OnNextChange(issue) {
		return nil, nil
	}
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var carried []record.Defect
	for _, reason := range open {
		if reason.CarriedBy == issue.Generation {
			carried = append(carried, reason)
		}
	}
	return carried, nil
}

// withChangeReasons is reason followed by what the first start task of a next change says of the
// reasons the change carries (carriedByChange): each by id, kind and what it says, and a check's
// by its block id, which the change's work takes (D7).
func withChangeReasons(reason string, carried []record.Defect) string {
	return withNamed(reason, "This next change carries these reasons, which its work takes:", carried)
}
