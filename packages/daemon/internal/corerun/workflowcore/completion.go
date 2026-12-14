package workflowcore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// CompletionRunner is the workflow core's runner (Runner), which decides what a phase worker's
// completion advances.
type CompletionRunner interface {
	Apply(ctx context.Context, subject, key string, e workflow.Event) (corerun.Result[workflow.Effect], error)
}

// Completion is the handler a completion is applied through: the runner's apply of the core's
// report of it (ReportOf) under key, its event key. The completion route and every test that
// applies a completion run it inside the fact's own transaction (intake.ApplyFact), which holds the
// fact lock every writer of the workflow's tables takes, ahead of the other handlers, admission's
// among them, which read the move it makes.
func Completion(runner CompletionRunner, key string) intake.Handler {
	return completion{runner: runner, key: key}
}

type completion struct {
	runner CompletionRunner
	key    string
}

func (c completion) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	f, ok := fact.(intake.HandoffComplete)
	if !ok {
		return intake.Result{}, nil
	}
	result, err := c.runner.Apply(ctx, f.Issue, c.key, workflow.NewReport(0, ReportOf(c.key, f)))
	if err != nil {
		return intake.Result{}, err
	}
	return CompletionResult(result, f), nil
}

// CompletionResult is the intake result of result, the runner's apply of f: a repeat is already
// recorded, a refusal is answered with its status, code and words and leaves the fact's key
// unmarked where the core left its own unspent, and a taken completion names the role whose task
// on f's task it owes, the next worker the completion started.
func CompletionResult(result corerun.Result[workflow.Effect], f intake.HandoffComplete) intake.Result {
	answer := AnswerOf(result)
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
