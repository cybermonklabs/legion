package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// checkState holds one of Dispatch's check.state_changed events of an issue the workflow records,
// in the fact's own transaction, so the state and the head's set commit together with the event's
// record as processed, and never apart from it: the head's set of checks every event carries
// (record.Store.PutCheckSet), and the state of the check a check event names (PutCheckState), each
// behind the store's guard that a lower Dispatch sequence changes nothing. It logs only an event
// that changed a row. An event of an issue the workflow does not record is no state of its work
// and is held nowhere. It moves nothing: no phase reads the states.
func (e *Engine) checkState(ctx context.Context, tx pgx.Tx, fact intake.DispatchCheckState) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	changed, err := e.store.PutCheckSet(ctx, tx, fact.Key, fact.Repo, fact.Head, fact.Checks, fact.Mark.Seq)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Check != "" {
		state := record.HeldCheckState{Issue: fact.Key, Repo: fact.Repo, Head: fact.Head, Check: fact.Check,
			State: fact.State, Reason: fact.Reason, CICase: fact.CICase, Roles: fact.Roles, Seq: fact.Mark.Seq}
		stateChanged, err := e.store.PutCheckState(ctx, tx, state)
		if err != nil {
			return intake.Result{}, err
		}
		changed = changed || stateChanged
	}
	if changed {
		e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
			"state", fact.State, "reason", fact.Reason)
		if checksJudged(*issue) {
			return intake.Result{}, e.askCloseRead(ctx, tx, *issue)
		}
	}
	return intake.Result{}, nil
}
