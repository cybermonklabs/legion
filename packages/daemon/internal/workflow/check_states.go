package workflow

import (
	"context"
	"fmt"
	"slices"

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
// and is held nowhere. An approved version change is raised to the core only for its current head.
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
		var prior record.HeldCheckState
		if fact.CheckVersion > 0 && fact.State == "no" && fact.Reason == "no_result" &&
			fact.CICase == "" && len(fact.PullRequests) > 0 {
			heads, err := e.store.HeadStates(ctx, tx, fact.Key, fact.Repo, fact.Head)
			if err != nil {
				return intake.Result{}, err
			}
			prior = heads.States[fact.Check]
		}
		state := record.HeldCheckState{Issue: fact.Key, Repo: fact.Repo, Head: fact.Head, Check: fact.Check,
			State: fact.State, Reason: fact.Reason, CICase: fact.CICase, Roles: fact.Roles, Seq: fact.Mark.Seq,
			CheckVersion: fact.CheckVersion}
		stateChanged, err := e.store.PutCheckState(ctx, tx, state)
		if err != nil {
			return intake.Result{}, err
		}
		changed = changed || stateChanged
		if stateChanged && prior.State == "yes" && prior.CICase == "" && prior.CheckVersion > 0 && fact.CheckVersion > prior.CheckVersion {
			if err := e.checkVersionChanged(ctx, tx, *issue, fact); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if changed {
		e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
			"state", fact.State, "reason", fact.Reason)
	}
	return intake.Result{}, nil
}

func (e *Engine) checkVersionChanged(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchCheckState) error {
	plan, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || plan == nil {
		return err
	}
	for _, task := range plan.Tasks {
		switch task.State {
		case record.TaskRunning, record.TaskHeld, record.TaskPassed:
		default:
			continue
		}
		own, err := e.store.PullRequestRowOfTask(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		if own == nil || own.State != record.PullRequestOpen || !e.sameRepository(own.Repo, fact.Repo) ||
			own.HeadSHA != fact.Head || !slices.Contains(fact.PullRequests, own.Number) {
			continue
		}
		key := fmt.Sprintf("check-version:%s:%d:%s", issue.Key, fact.Mark.Seq, task.Task)
		if err := e.coreEvents.StaleCheck(ctx, tx, issue.Key, key, task.Task, fact.Check); err != nil {
			return err
		}
	}
	return nil
}
