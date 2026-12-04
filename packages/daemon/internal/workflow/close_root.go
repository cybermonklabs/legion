package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closeRoot ends an architect's root before its first phase. The API writes done to Dispatch
// first and carries its sequence in the fact. The workflow then finishes the root's own run.
//
// It is refused, as the sign-off is and with the same code, while any issue beneath the root is
// still in the workflow (OpenBeneath): the close would close their parent under those issues
// mid-turn, and the order a tree keeps is that its children
// finish first. A root at admitted with children running is exactly the shape children-first
// creates, so this is the common case rather than a corner of it. Past that, it is refused as the
// sign-off is, in the same order (acceptanceHeld, dispatch://INFRA-3320 R8), while a root whose
// step rests on the root's approval is still in the workflow (SIGNOFF_RESTING_ROOT_IN_WORKFLOW),
// and then while a Dispatch child of the root is open (SIGNOFF_CHILD_OPEN). The branch's
// CHILDREN_NOT_DONE check follows those refusals for children in the root's own project.
//
// A root waiting on a person (phase.AwaitingPerson) closes the same way, because it has started
// no phase either: a root reaches that phase only from admitted, and it is where the answer
// "close this" arrives (dispatch://INFRA-545, whose architect could not end its tree and whose
// controller's own Dispatch close the daemon set back, as a session's write on a waiting root).
// It keeps its slot while it waits (blockers.waitsOf), and leave frees that slot once.
//
// The event of the route's own done write can reach the record before this fact. It is no
// departure while the record holds the root in the workflow (closeRootWriteAhead, which
// dispatchIssue asks before it leaves the tree on a done), so this fact alone decides the close,
// with every refusal below: one refused, a first phase started since the route's judgement among
// them, has the route write back the status Dispatch showed before its write. A close that is
// taken drops every status row queued for the root before its own (as dispatchIssue does before
// every leave): the set-back the route queued before its write (the API's queueSetBack) among
// them, which the close leaves nothing to undo.
func (e *Engine) closeRoot(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (intake.Result, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return intake.Result{}, err
	}
	if fact.Written > 0 && root.LastDispatchSeq > fact.Written && root.DispatchStatus != record.DoneStatus {
		return refused("ISSUE_CHANGED", fmt.Sprintf("%s moved to %s after Dispatch wrote done; nothing was closed", root.Key, root.DispatchStatus)), nil
	}
	if refusal, err := e.closeRootRefusal(ctx, tx, *root, fact.By == ""); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	if fact.Written == 0 {
		return intake.Result{}, e.writeClose(ctx, tx, *root, closeKindRoot, fact.Message())
	}
	// This close is already in Dispatch. Use the same departure and status-owner settlement
	// as an outbox close, but post only the reason: no second status write may cross the close.
	err = e.dropStatusWrites(ctx, tx, root.Key, func() error {
		root.PendingClose = &record.PendingClose{Kind: closeKindRoot}
		root.DispatchStatus = record.DoneStatus
		if err := e.endPendingOn(ctx, tx, root.Key, ancestorLeft(root.Key, "", record.DoneStatus, root.HandedOver)); err != nil {
			return err
		}
		if err := e.closeLanded(ctx, tx, *root); err != nil {
			return err
		}
		return e.enqueue(ctx, tx, root.Key, record.MessagePost{Body: fact.Message()})
	})
	return intake.Result{}, err
}

// CloseRootRefusal is the read-only judgment the API uses before it sends the write.
func (e *Engine) CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	root, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || root == nil {
		return nil, err
	}
	if refusal, err := e.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return refusal, err
	}
	return e.closeRootRefusal(ctx, tx, *root, fact.By == "")
}

func (e *Engine) closeRootRefusal(ctx context.Context, tx pgx.Tx, root record.Issue, internal bool) (*intake.Refusal, error) {
	if internal {
		if refusal, err := e.architectCallRefusal(ctx, tx, "", root, intake.CloseCall); err != nil || refusal != nil {
			return refusal, err
		}
	}
	if !closableAtPhase(root.Phase) || !record.InLegionsWork(root) {
		return refused("CLOSE_AFTER_PHASE_STARTED", fmt.Sprintf("%s is in phase %s with status %s; close_root ends a root only while it has started no phase", root.Key, root.Phase, root.Status)).Refusal, nil
	}
	held, err := e.acceptanceHeld(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	if refusal, refuses := held.refusal(actCloseRoot, root.Key, ""); refuses {
		return refusal.Refusal, nil
	}
	open, err := e.childrenNotDoneOf(ctx, tx, root)
	if err != nil {
		return nil, err
	}
	if len(open) > 0 {
		return childrenNotDoneRefusal("close_root", root.Key, open).Refusal, nil
	}
	return nil, nil
}

// A queued close may finish from its own echo. A route's done without a queued close waits
// for the close fact, which may still refuse the close.
func closeRootWriteAhead(recorded *record.Issue, fact intake.DispatchIssue) bool {
	return fact.DaemonActor && fact.Status == record.DoneStatus &&
		recorded != nil && recorded.PendingClose == nil && record.InLegionsWork(*recorded)
}

// closableAtPhase says whether a root at this phase has started no phase of its tree, which is
// what close_root ends. Both are states a root sits in with its design gate unanswered.
func closableAtPhase(p phase.Phase) bool {
	return p == phase.Admitted || p == phase.AwaitingPerson
}
