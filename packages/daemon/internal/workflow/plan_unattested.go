package workflow

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// unattestedEvent and unattestedRefusedEvent are the events of the lines warnUnattested and
// refusedUnattested log: a version the workflow took that a release refusing every task no step
// attests would refuse, and a version it refused for such a task, each the record that counts them.
const (
	unattestedEvent        = "plan_would_refuse"
	unattestedRefusedEvent = "plan_refused_unattested"
)

// refusedUnattested logs at Info, once the fact's transaction commits, the version of fact refused
// for found, each task no step attests that the refusal names (compareVersion), with nothing where
// found is empty (unattestedArgs).
func (e *Engine) refusedUnattested(ctx context.Context, fact intake.PlanGiven, found []plan.Refusal) {
	if len(found) > 0 {
		e.logOnCommit(ctx, "workflow: a plan in which no step attests the work of a task is refused", unattestedArgs(unattestedRefusedEvent, fact, found)...)
	}
}

// warnUnattested logs at Warn, once the fact's transaction commits, the version of fact the
// workflow took that holds found, each task no step attests that the plan in force held unchanged
// (compareVersion), with nothing where found is empty (unattestedArgs). A give again of the version
// logs it again, so a count reads each issue, generation and version once.
func (e *Engine) warnUnattested(ctx context.Context, fact intake.PlanGiven, found []plan.Refusal) {
	if len(found) > 0 {
		e.warnOnCommit(ctx, "workflow: a plan whose plan in force left the work of a task unattested as it leaves it is taken; a later release refuses such a plan",
			unattestedArgs(unattestedEvent, fact, found)...)
	}
}

// unattestedArgs is the attributes of a line of event over fact's version and found: the issue, its
// generation, the document, the version, and each task found names with its reason. found names the
// first plan.MostReasons such tasks and then counts the rest in a reason of no task, which the line
// gives as left_out, never as a task's reason.
func unattestedArgs(event string, fact intake.PlanGiven, found []plan.Refusal) []any {
	var tasks, reasons []string
	args := []any{"event", event, "issue", fact.Issue, "generation", fact.Generation, "document", fact.Plan.ArtifactID, "version", fact.Plan.Version}
	for _, refusal := range found {
		if refusal.Task == "" {
			args = append(args, "left_out", refusal.Reason)
			continue
		}
		tasks, reasons = append(tasks, refusal.Task), append(reasons, refusal.Reason)
	}
	return append(args, "tasks", tasks, "reasons", reasons)
}
