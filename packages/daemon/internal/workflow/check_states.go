package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// checkState holds one of Dispatch's check.state_changed events of an issue the workflow records,
// in the fact's own transaction, so the state, the head's set and the serial commit together with
// the event's record as processed, and never apart from it: the head's set of checks every event
// carries (record.Store.PutCheckSet), the state of the check a check event names
// (PutCheckState), each behind the store's guard that a lower Dispatch sequence changes nothing,
// and the event's serial (PutCheckStateSerial). An event of an issue the workflow does not record
// is no state of its work and is held nowhere. It moves no phase: no phase reads the states yet.
//
// An event at the head the issue's pull request stands at asks, on the commit, for the write of
// legion-verdict there (askVerdictWrite), in every phase: a testing step passes at a head when
// each check reads yes there, and a check that reads no there refuses the head (spec R4), so a
// state can be the last pass of that head's steps or its refusal. An event at another head asks for
// nothing: that head merges nothing.
func (e *Engine) checkState(ctx context.Context, tx pgx.Tx, fact intake.DispatchCheckState) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if _, err := e.store.PutCheckSet(ctx, tx, fact.Key, fact.Repo, fact.Head, fact.Checks, fact.Mark.Seq); err != nil {
		return intake.Result{}, err
	}
	if fact.Check != "" {
		state := record.CheckState{Issue: fact.Key, Repo: fact.Repo, Head: fact.Head, Check: fact.Check,
			State: fact.State, Reason: fact.Reason, CICase: fact.CICase, Roles: fact.Roles, Seq: fact.Mark.Seq}
		if _, err := e.store.PutCheckState(ctx, tx, state); err != nil {
			return intake.Result{}, err
		}
	}
	if err := e.store.PutCheckStateSerial(ctx, tx, fact.Key, fact.Serial); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
		"state", fact.State, "reason", fact.Reason)
	pr, err := e.store.PullRequestRow(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if pr != nil && pr.HeadSHA == fact.Head {
		if err := e.askVerdictWrite(ctx, tx, pr, fact.Head); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}
