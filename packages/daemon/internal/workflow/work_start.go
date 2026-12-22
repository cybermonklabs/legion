package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	return intake.Result{}, e.store.RecordWorkStart(ctx, tx, issue.Key, issue.Generation, fact.Start)
}

func (e *Engine) PrepareChildDesign(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, err := e.prepareChildDesign(ctx, tx, issue)
	return err
}

func (e *Engine) prepareChildDesign(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownerRestart, error) {
	token, err := stepClaim(issue, issue.Key, claim.RoleArchitect)
	if err != nil {
		return ownerLeft, err
	}
	run, err := e.store.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
	if err != nil {
		return ownerLeft, err
	}
	if queuedStart(run) {
		return ownerStartQueued, nil
	}
	if childArchitectLive(issue, run.Claim) {
		return ownerElsewhere, nil
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return ownerLeft, err
	}
	start.ChildDesign, start.Task = true, ""
	if held := run.Claim; held == nil || held.Tree != issue.Tree || !held.Pending.ChildDesignOf(start.Generation) {
		start.Task = fmt.Sprintf("Design report: Own the design of %s. Report the completed design with handoff_complete and design_complete: true.", issue.Key)
	}
	if err := e.queueIssueBranchAndArchitect(ctx, tx, issue, start); err != nil {
		return ownerLeft, err
	}
	return ownerRestarted, nil
}

func childArchitectLive(issue record.Issue, c *record.RoleClaim) bool {
	if c == nil || c.Tree != issue.Tree {
		return false
	}
	suspension := supervise.Claim{State: c.State, SuspendedBy: c.SuspendedBy}
	if !supervise.HoldsRole(c.State, c.SuspendedBy) && !suspension.ExitSuspended() {
		return false
	}
	generation := issue.ArchitectGeneration()
	return c.ServingGeneration == generation || (supervise.HoldsWork(c.Pending) && c.Pending.Generation == generation)
}

func (e *Engine) queueIssueBranchAndArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue, start record.SuperviseRequest) error {
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue)); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}
