package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) designCompleted(ctx context.Context, tx pgx.Tx, fact intake.DesignCompleted) (intake.Result, error) {
	refuse := func(status int, code, message string) (intake.Result, error) {
		return intake.Result{Unspent: true, Refusal: &intake.Refusal{Status: status, Code: code, Message: message}}, nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || issue.Generation != fact.Generation {
		return refuse(409, "DESIGN_COMPLETION_STALE", "the design completion is for an earlier run of the issue")
	}
	owner, err := stepClaim(*issue, issue.Key, claim.RoleArchitect)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Start.Claim != owner {
		return refuse(403, "DESIGN_OWNER_REQUIRED", "only this issue's architect can complete its design")
	}
	if issue.WorkStart.ReportedByArchitect() {
		previous, err := e.store.WorkStartOf(ctx, tx, issue.Key)
		if err != nil {
			return intake.Result{}, err
		}
		if previous != nil && previous.Claim == owner && previous.Generation == fact.Generation &&
			previous.Summary == fact.Start.Summary && previous.Report == fact.Start.Report {
			return intake.Result{}, nil
		}
		return refuse(409, "HANDOFF_RETRY_CHANGED", "this issue's work already started with a different design report")
	}
	if (issue.Phase != phase.Admitted && !issue.AwaitingPerson()) || record.OutOfWorkflow(issue.Status) {
		return refuse(409, "DESIGN_COMPLETION_NOT_ADMITTED", "complete the design before the first worker starts, while the issue is in the workflow")
	}
	lingers := issue.Lingers()
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		lingers, err = record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return intake.Result{}, err
		}
	}
	if lingers {
		return refuse(409, "DESIGN_COMPLETION_LINGERING", "this issue's tree is closing and starts no work")
	}
	if err := e.planFirstStep(ctx, tx, *issue); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.RecordWorkStart(ctx, tx, issue.Key, issue.Generation, fact.Start); err != nil {
		return intake.Result{}, err
	}
	issue.WorkStart = &record.WorkStartMark{At: fact.Start.At, Generation: fact.Start.Generation, Claim: fact.Start.Claim}
	return intake.Result{}, e.designStarted(ctx, tx, *issue, fact.Approvals)
}
