package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// owesWork answers supervise's Deps.OwesWork from the record, in one read-only transaction: whether
// c owes work, so that its agent is started again once its pod went (supervise's relaunchIfOwed).
// It owes work where it is the project controller's, which always has an agent; where it holds a
// task its agent has not confirmed (supervise.HoldsTask), the task a gone turn was in among them,
// which that turn's take-back left unconfirmed; where it is the architect of an issue in the
// workflow whose tree runs (record.TreeRunning), since its acceptance and its notices come to it as
// notices, which start no stopped agent; and where it runs an open run of its issue's current
// generation whose step still wants it (record.StepEndCause), a wait it declared there included,
// since only its own session reports the news that ends that wait. A claim of an issue the record
// does not hold owes nothing.
func (w *workflowRuntime) owesWork(ctx context.Context, c supervise.Claim) (bool, error) {
	if claim.IsController(c.Role, c.Issue, c.Tree) || supervise.HoldsTask(c.Pending) && c.Pending.ConfirmedAt.IsZero() {
		return true, nil
	}
	owes := false
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		if c.Role == claim.RoleArchitect {
			if !record.InWorkflow(*issue) {
				return nil
			}
			root := issue
			if issue.Tree != issue.Key {
				if root, err = w.records.Issue(ctx, tx, issue.Tree); err != nil || root == nil {
					return err
				}
			}
			owes, err = record.TreeRunning(ctx, w.records, tx, *root, w.gatedSteps)
			return err
		}
		run, found, err := w.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, c.Token)
		if err != nil || !found {
			return err
		}
		cause, err := record.StepEndCause(ctx, w.records, tx, *issue, run)
		owes = cause == ""
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether %s owes work: %w", c.Token, err)
	}
	return owes, nil
}

// noPriorityBand is the band of an issue Dispatch resolves no priority for: after P3, whose band is
// 3 (record.Priority.Level).
const noPriorityBand = 4

// issueRank answers supervise's Deps.IssueRank from the record, in one read-only transaction: the
// rank of the issue keyed key (wakepace.Rank), its band in the waiting line and then its own board
// rank (record.Issue.Rank). The bands are those of the setting the project's stored decision names
// (record.RankDecision.Setting): under board rank alone every issue is of one band, and otherwise
// its band is the priority Dispatch resolves for it (record.Issue.AdmissionPriority), P0 first and
// an issue of none after P3, which is also the rank of a project whose decision has not been read
// yet. It is not the order of Dispatch's decision: that decision ranks only the issues that wait for
// a slot, so it holds no band a running issue would inherit from an issue it blocks and no delivery
// rank. An issue the record does not hold is unranked.
func (w *workflowRuntime) issueRank(ctx context.Context, key string) (wakepace.Rank, error) {
	var rank wakepace.Rank
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		state, err := w.records.RankState(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		rank = wakepace.Rank{Ranked: true, Board: issue.Rank}
		if state.Decision != nil && state.Decision.Setting == record.BoardRankAlone {
			return nil
		}
		rank.Band = noPriorityBand
		if level := issue.AdmissionPriority().Level(); level != nil {
			rank.Band = *level
		}
		return nil
	}); err != nil {
		return wakepace.Rank{}, fmt.Errorf("read the rank of %s: %w", key, err)
	}
	return rank, nil
}
