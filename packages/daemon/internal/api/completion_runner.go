package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// CompletionRunner is the workflow core's runner (workflowcore.Runner), which decides what a phase
// worker's completion advances.
type CompletionRunner interface {
	Apply(ctx context.Context, subject, key string, e workflow.Event) (corerun.Result[workflow.Effect], error)
}

// runnerCompletion is the handler the completion route applies its fact through: the runner's
// apply of the core's report of it under the fact's event key. It runs inside the fact's own
// transaction (intake.ApplyFact), which holds the fact lock every writer of the workflow's tables
// takes, beside the other handlers, admission's among them, which read the move it makes.
type runnerCompletion struct {
	runner CompletionRunner
	key    string
}

func (c runnerCompletion) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	f, ok := fact.(intake.HandoffComplete)
	if !ok {
		return intake.Result{}, nil
	}
	result, err := c.runner.Apply(ctx, f.Issue, c.key, workflow.NewReport(0, workflowcore.ReportOf(c.key, f)))
	if err != nil {
		return intake.Result{}, err
	}
	return completionResult(result, f), nil
}

// completionResult is the intake result the route answers for result, the runner's apply of f: a
// repeat is already recorded, a refusal is answered with its status, code and words and leaves the
// fact's key unmarked where the core left its own unspent, and a taken completion names the role
// whose task on f's task it owes, the next worker the completion started.
func completionResult(result corerun.Result[workflow.Effect], f intake.HandoffComplete) intake.Result {
	answer := workflowcore.AnswerOf(result)
	if answer.Recorded {
		return intake.Result{Duplicate: true}
	}
	if answer.Refusal != nil {
		return intake.Result{Refusal: &intake.Refusal{Status: int(answer.Refusal.Status), Code: answer.Refusal.Code,
			Message: answer.Refusal.Words}, Unspent: !result.Spent}
	}
	for _, effect := range result.Effects {
		if effect.Kind == workflow.EffectOweTask && effect.Owe.Task == f.Task {
			return intake.Result{Started: claim.Role(effect.Owe.Role)}
		}
	}
	return intake.Result{}
}
