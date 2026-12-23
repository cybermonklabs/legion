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
	"github.com/sjawhar/legion/daemon/internal/record"
)

// CompletionRunner is the workflow core's runner (Runner), which decides what a phase worker's
// completion advances: Apply applies it, and ApplyJudged applies it under a judge of what its step
// emits (corerun.Runner.ApplyJudged).
type CompletionRunner interface {
	Apply(ctx context.Context, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error)
	ApplyJudged(ctx context.Context, subject, key string, e composed.WorkflowEvent,
		keeps func(effects []composed.WorkflowEffect) bool) (corerun.Result[composed.WorkflowEffect], error)
}

// Completion is the handler a completion is applied through: the runner's apply of the core's
// report of it (ReportOf) under key, its event key, carrying the moment the route received it
// (intake.HandoffComplete.Received) as its source time. The completion route and every test that
// applies a completion run it inside the fact's own transaction (intake.ApplyFact), which holds the
// fact lock every writer of the workflow's tables takes, ahead of the other handlers, admission's
// among them, which read the move it makes.
func Completion(runner CompletionRunner, key string) intake.Handler {
	return completion{runner: runner, key: key}
}

// Judge is Completion that keeps only a refusal: the runner applies it under a judge
// (CompletionRunner.ApplyJudged) that keeps a step whose answer is a refusal (AnswerOf), so a
// refusal is applied, saved, carried and answered as Completion's is, its key spent or left unspent
// as the step says. A completion the
// step takes is not applied: the handler answers ErrTakes, which fails the fact's transaction, so
// the fact's processed mark and every other handler's write roll back with it, nothing is saved and
// no key is spent. The completion route judges a completion that carries a handoff record this way
// before it writes that record to Dispatch, then applies it with the record through Completion under
// the same key. The core judges a completion from nothing of its record: it reads the record's id,
// version and session only once it takes the completion.
func Judge(runner CompletionRunner, key string) intake.Handler {
	return completion{runner: runner, key: key, judge: true}
}

// ErrTakes is Judge's answer for a completion the workflow core takes.
var ErrTakes = errors.New("the workflow core takes this completion; its judgment applied nothing")

type completion struct {
	runner CompletionRunner
	key    string
	judge  bool
}

func (c completion) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	f, ok := fact.(intake.HandoffComplete)
	if !ok {
		return intake.Result{}, nil
	}
	event := Event(f.Issue, workflow.NewReport(TimeOf(f.Received), ReportOf(c.key, f)))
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

// refuses says whether effects, what a step of a report emitted, answer a refusal (AnswerOf).
func refuses(effects []composed.WorkflowEffect) bool {
	return AnswerOf(corerun.Result[composed.WorkflowEffect]{Effects: effects}).Refusal != nil
}

// SpentOnRefusal says, in tx, whether the workflow core spent key, the event key of a completion of
// issue, on its refusal of that completion: the result it stored under key answers a refusal. It is
// false where the core stored a take under key, and where it stored nothing there.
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

// AlreadyRecordedCode is the code of a completion the workflow core holds as recorded already: its
// key spent by an earlier apply (Answer.Recorded), or a merger's completion sent again that the
// merger's receipt says the core took, which the step refuses with this code itself, unspent. The
// completion route answers either in its own words.
const AlreadyRecordedCode = "HANDOFF_ALREADY_RECORDED"

// CompletionResult is the intake result of result, the runner's apply of f. A completion already
// recorded, its key spent before, is a 409 AlreadyRecordedCode refusal, since intake.ApplyHandlers
// carries a handler's refusal and no handler's Duplicate. A completion of an issue the core holds
// for its plan's unrecorded needs (corerun.Result.Held) is a 409 record.PlanSinksHeldCode
// refusal, unspent, so the same completion is judged again once the version its architect registers
// ends the hold: the hold's words, then what its worker does (record.PlanSinksHeldInstruction). A
// refusal of the step is answered with its status, code and words, and leaves the fact's key
// unmarked where the runner left its own unspent, so the same completion is judged again. A taken
// completion names each role whose task on f's task it owes, in the order the core owes them
// (intake.Result.Started): the next workers the completion started, one where the core owes one.
func CompletionResult(result corerun.Result[composed.WorkflowEffect], f intake.HandoffComplete) intake.Result {
	answer := AnswerOf(result)
	if answer.Recorded {
		return intake.Result{Refusal: &intake.Refusal{Status: 409, Code: AlreadyRecordedCode,
			Message: "this completion was already received; this call changed nothing"}}
	}
	if result.Held != "" {
		return intake.Result{Refusal: &intake.Refusal{Status: 409, Code: record.PlanSinksHeldCode,
			Message: result.Held + " Nothing of this completion was recorded; " + record.PlanSinksHeldInstruction}, Unspent: true}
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
