package workflowcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

type CompletionRunner interface {
	Apply(ctx context.Context, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error)
	ApplyJudged(ctx context.Context, subject, key string, e composed.WorkflowEvent,
		keeps func(effects []composed.WorkflowEffect) bool) (corerun.Result[composed.WorkflowEffect], error)
}

func Completion(runner CompletionRunner, key string) intake.Handler {
	return completion{runner: runner, key: key}
}

func Judge(runner CompletionRunner, key string) intake.Handler {
	return completion{runner: runner, key: key, judge: true}
}

var ErrTakes = errors.New("the workflow core takes this completion; its judgment applied nothing")

type completion struct {
	runner CompletionRunner
	key    string
	judge  bool
}

func (c completion) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	f, ok := fact.(intake.HandoffComplete)
	if !ok {
		return intake.Result{}, nil
	}
	report := ReportOf(c.key, f)
	if f.AssignedReview {
		verdict, refusal, err := c.assignedReview(ctx, tx, f)
		if err != nil || refusal != nil {
			return intake.Result{Refusal: refusal, Unspent: true}, err
		}
		if c.judge {
			return intake.Result{}, ErrTakes
		}
		report.AssignedReview, report.Verdict = true, verdict
	}
	event := Event(f.Issue, workflow.NewReport(TimeOf(f.Received), report))
	var result corerun.Result[composed.WorkflowEffect]
	var err error
	if c.judge {
		result, err = c.runner.ApplyJudged(ctx, f.Issue, c.key, event, refuses)
	} else {
		result, err = c.runner.Apply(ctx, f.Issue, c.key, event)
	}
	if err != nil {
		return intake.Result{}, err
	}
	if result.Judged {
		return intake.Result{}, ErrTakes
	}
	return CompletionResult(result, f), nil
}

func refuses(effects []composed.WorkflowEffect) bool {
	return AnswerOf(corerun.Result[composed.WorkflowEffect]{Effects: effects}).Refusal != nil
}

func SpentOnRefusal(ctx context.Context, tx pgx.Tx, issue, key string) (bool, error) {
	var stored []byte
	err := tx.QueryRow(ctx, `select effects from core_events where core = $1 and subject = $2 and key = $3`, Name, issue, key).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the workflow core's result of %s: %w", key, err)
	}
	var effects []composed.WorkflowEffect
	if err := json.Unmarshal(stored, &effects); err != nil {
		return false, fmt.Errorf("decode the workflow core's result of %s: %w", key, err)
	}
	return refuses(effects), nil
}

const AlreadyRecordedCode = "HANDOFF_ALREADY_RECORDED"

func CompletionResult(result corerun.Result[composed.WorkflowEffect], f intake.HandoffComplete) intake.Result {
	answer := AnswerOf(result)
	if answer.Recorded {
		return intake.Result{Refusal: &intake.Refusal{Status: 409, Code: AlreadyRecordedCode,
			Message: "this completion was already received; this call changed nothing"}}
	}
	if answer.Refusal != nil {
		return intake.Result{Refusal: &intake.Refusal{Status: int(answer.Refusal.Status), Code: answer.Refusal.Code,
			Message: answer.Refusal.Words}, Unspent: !result.Spent}
	}
	var started []claim.Role
	for _, effect := range result.Effects {
		if effect.Part != composed.PartWorkflow {
			continue
		}
		work := effect.Workflow
		if work.Kind == workflow.EffectOweTask && work.Owe.Task == f.Task {
			started = append(started, claim.Role(work.Owe.Role))
		}
	}
	return intake.Result{Started: started}
}
