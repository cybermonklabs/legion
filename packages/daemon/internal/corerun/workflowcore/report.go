package workflowcore

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// ReportOf is the core's report of fact, the completion the route applies under key, its event key;
// fact.Issue is the subject the runner applies it to. A fact naming a handoff record is one whose
// record Dispatch took. The commit is the one the store keeps (storetext.Text), since the core
// compares it with kept receipts and rows.
func ReportOf(key string, fact intake.HandoffComplete) workflow.Report {
	r := workflow.Report{Key: key, Claim: string(fact.Claim), Role: string(fact.Role), Task: fact.Task,
		Generation: int64(fact.Generation), Serving: int64(fact.Serving), ClaimHolds: fact.ClaimHolds, Entry: fact.Entry,
		Commit: storetext.Text(fact.Commit), Verdict: fact.Verdict, Summary: fact.Summary, ReturnTo: int64(fact.ReturnTo),
		FailedTasks: fact.FailedTasks, Body: fact.Report, Record: fact.HandoffRecord, Version: int64(fact.HandoffVersion),
		Session: fact.Session, GitHubUnread: fact.GitHubUnread, MustRate: fact.MustRate, OwnClaim: fact.OwnClaim}
	if fact.PlanRating != nil {
		r.Rating, r.Reason = int64(fact.PlanRating.Rating), fact.PlanRating.Reason
	}
	if read := fact.AttestationRead; read != nil {
		r.Read = workflow.AttestationRead{Task: read.Task, Position: int64(read.Position), Entry: read.Entry,
			Attempt: int64(read.Attempt), Head: read.Head, Inputs: inputsOf(read.Inputs)}
	}
	return r
}

// inputsOf is heads, a map of task to head, as the core's list of inputs in key order; nil for none.
func inputsOf(heads map[string]string) []workflow.Input {
	var inputs []workflow.Input
	for key, head := range heads {
		inputs = append(inputs, workflow.Input{Key: key, Head: head})
	}
	slices.SortFunc(inputs, func(x, y workflow.Input) int { return cmp.Compare(x.Key, y.Key) })
	return inputs
}

// groupTakenOf is each report the join at l's task's place has taken, as the core reads it
// (workflow.Task.GroupTaken): the core's place of each step the record keeps as taken
// (record.PlanTask.JoinReported) and the step its report named to return to, at the same index of
// JoinReturnTargets, 0 where the record keeps none for it (a report a release before took), in place
// order; nil for none.
func groupTakenOf(l line) []workflow.TakenReport {
	var taken []workflow.TakenReport
	for i, at := range l.task.JoinReported {
		r := workflow.TakenReport{Place: l.place(record.TaskPlace{Kind: record.PlaceStep, Position: at})}
		if i < len(l.task.JoinReturnTargets) {
			r.ReturnTo = int64(l.task.JoinReturnTargets[i])
		}
		taken = append(taken, r)
	}
	slices.SortFunc(taken, func(x, y workflow.TakenReport) int { return cmp.Compare(x.Place, y.Place) })
	return taken
}
