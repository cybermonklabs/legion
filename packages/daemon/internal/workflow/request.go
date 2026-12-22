package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// requestRefusal judges fact, where it is an architect's request on one issue
// (intake.ArchitectRequest), on the record as the fact reads it, under the fact lock and before
// the fact's own handler reads anything: the one place every such fact passes (Apply). Its route
// judged the request on a read of the record taken before that lock, and an adoption, a new run,
// a re-parent or a new run of accepting can commit between the two.
//
// A takeover can change authority without changing the generation or the open entry the route read.
// A session bound by the route must still be the current claim session. The architect must still
// own the issue by the rule its route judged: an architect of the issue's managing tree
// (record.ArchitectAuthority.OfTree, ISSUE_OUTSIDE_TREE otherwise), for OwnerAbove an eligible
// architect of or above the issue (record.ArchitectAuthority.Above, ISSUE_NOT_OWNED otherwise),
// and for close_root or register_gate on a root the managing root's architect
// (record.ArchitectAuthority.OfManagingRoot, ISSUE_NOT_OWNED otherwise).
// The issue must still be on the generation its route read (the request's StaleGeneration
// otherwise); a generation of 0 is a plan waiting for a first step, which planGiven judges.
// For a request about the run of accepting (intake.EnteredRequest), that run
// must still stand among the runs of its task at that generation (its StaleEntry otherwise): a run
// another task started since the route's read refuses nothing. A plan given at generation 0 for
// an issue the record holds in another tree (intake.Request.Adopting) is owned too, while the
// issue has no takeover management record, its architect is an architect of the tree Adopting
// names, and that tree's release would take the issue to a first step (ownsByItsRelease).
// Apply leaves each refusal unspent, so the request made again is judged on the record as it
// stands then. An issue the record does not hold is the handler's to answer, and nil is answered
// for every fact that is no architect's request.
func (e *Engine) requestRefusal(ctx context.Context, tx pgx.Tx, fact intake.Fact) (*intake.Refusal, error) {
	request, ok := fact.(intake.ArchitectRequest)
	if !ok {
		return nil, nil
	}
	call, ok := request.Request()
	if !ok {
		return nil, nil
	}
	if refusal, err := intake.ArchitectSessionRefusal(ctx, e.store, tx, call.By); err != nil || refusal != nil {
		return refusal, err
	}
	issue, err := e.store.Issue(ctx, tx, call.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	if given, ok := fact.(intake.PlanGiven); ok && given.Giver != "" {
		if call.Generation != issue.Generation {
			return request.StaleGeneration(issue.Generation), nil
		}
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return nil, err
		}
		if intake.SubOwnerGiver(*issue, stored, call.By) != given.Giver {
			return intake.IssueOutsideTree(issue.Key, call.By, call.Operation), nil
		}
		return nil, nil
	}
	if signOff, ok := fact.(intake.SignOff); ok {
		_, agent, _ := call.By.Cut()
		if claim.IsSubOwnerAgent(agent) {
			if call.Generation != issue.Generation {
				return request.StaleGeneration(issue.Generation), nil
			}
			stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return nil, err
			}
			task := signOff.Task
			if task == "" {
				task = signOff.Entry.Place.Task
			}
			owner, err := record.TaskOwnerClaim(issue.Project, *issue, stored, task)
			if err != nil || owner != call.By {
				return intake.SignOffNotTaskOwner(issue.Key, task), nil
			}
			return e.requestEntryRefusal(ctx, tx, fact, *issue)
		}
	}
	authority, err := record.ReadArchitectAuthority(ctx, e.store, tx, call.By, issue)
	if err != nil {
		return nil, err
	}
	owned, err := authority.OfTree(ctx, e.store, tx)
	if err == nil && !owned {
		owned, err = e.ownsByItsRelease(ctx, tx, call, *issue)
	}
	if err != nil {
		return nil, err
	}
	if !owned {
		return intake.IssueOutsideTree(issue.Key, call.By, call.Operation), nil
	}
	if call.Owners == record.OwnerAbove {
		above, err := authority.Above(ctx, e.store, tx, issue)
		if err != nil {
			return nil, err
		}
		if !above {
			return intake.IssueNotOwned(call.Operation, issue.Key, call.By), nil
		}
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) && (call.Operation == "close_root" || call.Operation == "register_gate") && !authority.OfManagingRoot() {
		return intake.IssueNotOwned(call.Operation, issue.Key, call.By), nil
	}
	if call.Generation != 0 && call.Generation != issue.Generation {
		return request.StaleGeneration(issue.Generation), nil
	}
	return e.requestEntryRefusal(ctx, tx, fact, *issue)
}

func (e *Engine) requestEntryRefusal(ctx context.Context, tx pgx.Tx, fact intake.Fact, issue record.Issue) (*intake.Refusal, error) {
	entered, ok := fact.(intake.EnteredRequest)
	if !ok {
		return nil, nil
	}
	read := entered.ReadEntry()
	task := read.Place.Task
	if move, ok := fact.(intake.BackwardMove); ok && move.Task != "" && read == (record.StepEntry{}) {
		// An ended acceptance leaves no entry, so only the request still names its task.
		task = move.Task
	}
	now, err := e.store.OpenStep(ctx, tx, issue.Key, issue.Generation, task)
	if err != nil {
		return nil, err
	}
	if now != read {
		return entered.StaleEntry(now), nil
	}
	return nil, nil
}

// ownsByItsRelease says whether call, a plan given at generation 0 by an architect of the tree
// call.Adopting names, is owned for issue, which the record holds in another tree. This route
// cannot bypass a takeover's management record. Two things must hold: call.By is an architect of
// call.Adopting, judged over that tree's records (record.ArchitectOfTree), and that tree's release
// would take issue to a first step that takes the newest plan its owner gave (releasedToFirstStep).
// The route read Dispatch's parent chain of the issue up to call.Adopting before the fact lock,
// which no transaction of the workflow reads. Once the release took the issue, call.By owns it
// by the record itself, and this is not asked.
func (e *Engine) ownsByItsRelease(ctx context.Context, tx pgx.Tx, call intake.Request, issue record.Issue) (bool, error) {
	if call.Generation != 0 || call.Adopting == "" || issue.Tree == call.Adopting {
		return false, nil
	}
	managers, err := e.store.IssueManagers(ctx, tx, []string{issue.Key})
	if err != nil || managers[issue.Key].Tree != "" {
		return false, err
	}
	architect, err := record.ArchitectOfTree(ctx, e.store, tx, call.By, record.Issue{Key: issue.Key, Tree: call.Adopting, Project: issue.Project})
	if err != nil || !architect {
		return false, err
	}
	return e.releasedToFirstStep(ctx, tx, issue, call.Adopting)
}
