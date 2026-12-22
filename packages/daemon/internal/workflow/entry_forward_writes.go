package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// WriteEntryForward applies the ordered writes selected by EntryApplied. In particular it reads
// the full PR by the effect's key, not by the task's branch or a new run lookup.
func (e *Engine) WriteEntryForward(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, ops []coreworkflow.MergeForwardOp) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	s, ok := entryScope(issue, stored, task)
	if !ok {
		return fmt.Errorf("carry the entry of %s/%s: its plan no longer holds the task", issue.Key, task)
	}
	var key coreworkflow.PullRequestKey
	var pr *record.PullRequest
	for _, op := range ops {
		if pr == nil || op.Row != key {
			key = op.Row
			pr, err = e.store.PullRequestByNumber(ctx, tx, key.Repo, int(key.Number))
			if err != nil {
				return err
			}
		}
		if pr == nil || pr.Issue != issue.Key || pr.HeadSHA != op.Head {
			return fmt.Errorf("carry entry operation %s of %s/%s: %s#%d no longer names head %s", op.Kind, issue.Key, task, key.Repo, key.Number, op.Head)
		}
		role, at := claim.Role(op.Role), phase.Phase(op.Phase)
		switch op.Kind {
		case coreworkflow.ForwardDrop:
			err = e.dropMergeForward(ctx, tx, pr)
		case coreworkflow.ForwardWithdraw:
			if pr.MergeForward == nil || pr.MergeForward.Asked() != role {
				return fmt.Errorf("withdraw %s#%d: the selected ask of %s is not recorded", key.Repo, key.Number, role)
			}
			err = e.withdraw(ctx, tx, s, pr, *pr.MergeForward)
		case coreworkflow.ForwardAsk:
			var runs []record.Run
			runs, err = e.store.Runs(ctx, tx, []string{issue.Key})
			if err == nil {
				err = e.writeForwardAsk(ctx, tx, s, pr, at, role, "", claim.Role(op.ReplacedRole), op.Own, record.ConflictWhy(op.Why), nil, runs)
			}
		case coreworkflow.ForwardHold:
			var token claim.Token
			token, err = e.mergeForwardAskedWorkerOf(ctx, tx, s, role)
			if err == nil {
				err = e.writeForwardHold(ctx, tx, s, pr, at, role, token)
			}
		case coreworkflow.ForwardReask:
			err = e.writeEntryReask(ctx, tx, s, *pr, role, claim.Token(op.Recipient))
		case coreworkflow.ForwardTell:
			err = e.writeConflictNotice(ctx, tx, s, pr)
		default:
			return fmt.Errorf("unknown merge-forward operation %q", op.Kind)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) writeEntryReask(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest, role claim.Role, token claim.Token) error {
	if pr.MergeForward == nil || pr.MergeForward.Asked() != role {
		return fmt.Errorf("ask again at %s#%d: the selected ask of %s is not recorded", pr.Repo, pr.Number, role)
	}
	if role == claim.RoleMerger && sharedMerger(s) {
		return e.writeScopedForwardAsk(ctx, tx, s, pr, token, true)
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return err
	}
	c := claims[token]
	if c == nil || supervise.FailedOrRetired(c.State) || c.Launch == 0 || c.Launch <= pr.MergeForward.SentLaunch {
		return nil
	}
	queued, err := queueAsk(ctx, e.store, tx, s, pr, *pr.MergeForward, token, c.Launch, e.now())
	if err == nil && queued {
		e.logEntryReask(ctx, s, pr, c.Launch)
	}
	return err
}

func (e *Engine) logEntryReask(ctx context.Context, s TaskScope, pr record.PullRequest, launch uint64) {
	e.logOnCommit(ctx, mergerAskedAtEntryLine, "issue", s.issue.Key, "tree", s.issue.Tree, "role", claim.RoleMerger,
		"launch", launch, "sentLaunch", pr.MergeForward.SentLaunch, "phase", s.standsAt(), "pullRequest", pr.Number,
		"head", pr.MergeForward.Head, "askedIn", pr.MergeForward.Phase)
}
