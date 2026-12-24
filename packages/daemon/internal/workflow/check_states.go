package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
	if err := e.store.RaiseCheckStatesSerial(ctx, tx, fact.Key, fact.Mark.Seq, fact.Serial); err != nil {
		return intake.Result{}, err
	}
	if changed {
		e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
			"state", fact.State, "reason", fact.Reason)
	}
	return intake.Result{}, nil
}
