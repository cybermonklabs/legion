package workflow

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

const (
	unattestedEvent        = "plan_would_refuse"
	unattestedRefusedEvent = "plan_refused_unattested"
)

func (e *Engine) refusedUnattested(ctx context.Context, fact intake.PlanGiven, found []plan.Refusal) {
	if len(found) > 0 {
		e.logOnCommit(ctx, "workflow: a plan in which no step attests the work of a task is refused", unattestedArgs(unattestedRefusedEvent, fact, found)...)
	}
}

func (e *Engine) warnUnattested(ctx context.Context, fact intake.PlanGiven, found []plan.Refusal) {
	if len(found) > 0 {
		e.warnOnCommit(ctx, "workflow: a plan whose plan in force left the work of a task unattested as it leaves it is taken; a later release refuses such a plan",
			unattestedArgs(unattestedEvent, fact, found)...)
	}
}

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
