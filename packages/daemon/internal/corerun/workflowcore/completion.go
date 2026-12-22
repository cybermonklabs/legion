package workflowcore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// CompletionRunner is the workflow core's runner (Runner), which decides what a phase worker's
// completion advances, and loads the state it decides on (corerun.Runner.Load).
type CompletionRunner interface {
	Apply(ctx context.Context, subject, key string, e composed.WorkflowEvent) (corerun.Result[composed.WorkflowEffect], error)
	Load(ctx context.Context, tx pgx.Tx, subject string, e composed.WorkflowEvent) (composed.WorkflowState, error)
}

// JoinWaits says whether the workflow core's rule 9b condition holds of f, the completion runner
// applies under key (Completion), on the state runner loads in tx for the report of it ReportOf
// makes (workflow.JoinWaits): a completion it holds of is refused, by rule 9b or a rule before it,
// whatever it carries. Read in the fact's own transaction, under the fact lock, it is the state the
// completion's apply then steps. False where the loaded state holds no issue f names.
func JoinWaits(ctx context.Context, tx pgx.Tx, runner CompletionRunner, key string, f intake.HandoffComplete) (bool, error) {
	r := ReportOf(key, f)
	state, err := runner.Load(ctx, tx, f.Issue, Event(f.Issue, workflow.NewReport(TimeOf(f.Received), r)))
	if err != nil {
		return false, err
	}
	for _, issue := range state.Issues {
		if issue.Issue == f.Issue {
			return workflow.JoinWaits(issue, r), nil
		}
	}
	return false, nil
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

type completion struct {
	runner CompletionRunner
	key    string
}

func (c completion) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	f, ok := fact.(intake.HandoffComplete)
	if !ok {
		return intake.Result{}, nil
	}
	result, err := c.runner.Apply(ctx, f.Issue, c.key, Event(f.Issue, workflow.NewReport(TimeOf(f.Received), ReportOf(c.key, f))))
	if err != nil {
		return intake.Result{}, err
	}
	return CompletionResult(result, f), nil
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
