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
	if previous := issue.WorkStart; previous != nil {
		if previous.Claim == owner && previous.Session == fact.Start.Session && previous.Summary == fact.Start.Summary && previous.Report == fact.Start.Report {
			return intake.Result{}, nil
		}
		return refuse(409, "HANDOFF_RETRY_CHANGED", "this issue's work already started with a different design report")
	}
	if issue.Phase != phase.Admitted || record.OutOfWorkflow(issue.Status) {
		return refuse(409, "DESIGN_COMPLETION_NOT_ADMITTED", "complete the design of an admitted issue before its work starts")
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
	issue.WorkStart = &fact.Start
	return intake.Result{}, e.designStarted(ctx, tx, *issue, fact.Approvals)
}

func (e *Engine) PrepareChildDesign(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	token, err := stepClaim(issue, issue.Key, claim.RoleArchitect)
	if err != nil {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
	if err != nil || childArchitectQueued(run, issue.Tree) {
		return err
	}
	if held := run.Claim; held != nil {
		switch held.State {
		case supervise.StateSuspended:
			if held.SuspendedBy != supervise.SuspendedByDaemon {
				return nil
			}
		default:
			if !supervise.SaidReady(held.State) || childArchitectServing(held, issue) {
				return nil
			}
		}
	}
	return e.queueIssueBranchAndArchitect(ctx, tx, issue, true)
}

func (e *Engine) startChildArchitectForFirstPhase(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	run, child, err := e.ownArchitectRun(ctx, tx, issue)
	if err != nil || !child || childArchitectQueued(run, issue.Tree) ||
		run.Claim != nil && supervise.SaidReady(run.Claim.State) && childArchitectServing(run.Claim, issue) {
		return err
	}
	return e.queueIssueBranchAndArchitect(ctx, tx, issue, false)
}

func childArchitectQueued(run record.RoleRun, tree string) bool {
	for _, queued := range run.Queued {
		if startActs(queued, 0, "") && queued.Request.Tree == tree {
			return true
		}
	}
	return false
}

func childArchitectServing(held *record.RoleClaim, issue record.Issue) bool {
	return held.Tree == issue.Tree && (held.ServingGeneration >= issue.Generation ||
		held.Pending != nil && held.Pending.StillWorked(issue.Generation, "", held.State))
}

func (e *Engine) queueIssueBranchAndArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue, prepareDesign bool) error {
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue)); err != nil {
		return err
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return err
	}
	if prepareDesign {
		if start.Task != "" {
			start.Task += "\n\n"
		}
		start.Task += fmt.Sprintf("Own the design of %s. Report the completed design with handoff_complete and design_complete: true.", issue.Key)
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}
