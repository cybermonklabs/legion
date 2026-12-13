package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A backlog spans many issue transactions; it must not share one ordinary transaction's boot budget.
const historicalRecoveryBound = 5 * time.Minute

func (r *outbox) recoverHistoricalReleases(ctx context.Context) error {
	if r.supervisor == nil || r.supervisor.store == nil {
		return errors.New("historical release recovery needs the claim store")
	}
	st := r.supervisor.store
	marks, err := st.StandingReleaseMarks(ctx, r.project)
	if err != nil {
		return err
	}
	for _, mark := range marks {
		if mark.Committed || mark.Recorded {
			continue
		}
		cancelled, err := r.trees.CancelIssueRelease(ctx, r.project, mark.Issue, r.releaseResume(mark.Issue, mark.Tree), record.OutOfWorkflow, r.pausedCancel())
		if err != nil {
			return err
		}
		r.log.Info("historical release recovery: cancelled an uncommitted release", "issue", mark.Issue,
			"resumed", cancelled.Resumed, "stopped", cancelled.Stopped, "pause", cancelled.Pause)
	}
	issues, err := st.IssuesWithReleasedClaims(ctx, r.project)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		// recoverHistoricalIssue logs its starts on the commit (store.OnCommit), which needs the
		// transaction its store write joins.
		if err := store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, _ pgx.Tx) error {
			return r.recoverHistoricalIssue(ctx, issue, false)
		}); err != nil {
			return err
		}
	}
	return nil
}

// The mark is the last provenance for a release whose record gave up. Recovery and its removal
// must commit together; a failed clear or settle must leave neither a partial recovery nor a mark
// whose suspended set has already disappeared.
func (r *outbox) finishHistoricalRelease(ctx context.Context, issue string, release int64, unrecorded error) error {
	return store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.recoverHistoricalIssue(ctx, issue, true); err != nil {
			return err
		}
		return r.clearOrSettleRelease(ctx, issue, release, unrecorded)
	})
}

func (r *outbox) recoverHistoricalIssue(ctx context.Context, issue string, finishing bool) error {
	queued, err := r.supervisor.store.RecoverIssueRelease(ctx, r.project, issue, finishing, r.now(),
		func(ctx context.Context, tx pgx.Tx, c supervise.Claim, run store.IssueRun, pause int64) (store.IdleReleaseRow, bool, error) {
			read, err := r.records.Issue(ctx, tx, issue)
			if err != nil || read == nil {
				return store.IdleReleaseRow{}, false, err
			}
			root, err := r.records.Issue(ctx, tx, read.Tree)
			if err != nil || root == nil {
				return store.IdleReleaseRow{}, false, err
			}
			keys := []record.RoleRunKey{record.RunKey(c.Token, *read, c.Role)}
			runs, err := r.records.RoleRuns(ctx, tx, keys)
			if err != nil {
				return store.IdleReleaseRow{}, false, err
			}
			start, owed, err := workflow.HistoricalRecoveryStart(*read, *root, c, runs[c.Token], pause)
			if err != nil || !owed {
				return store.IdleReleaseRow{}, false, err
			}
			row, err := record.NewOutboxRow(issue, start, r.now())
			if err != nil {
				return store.IdleReleaseRow{}, false, fmt.Errorf("encode the recovery of %s's claim %s: %w", issue, c.Token, err)
			}
			return store.IdleReleaseRow{Kind: string(row.Kind), Payload: row.Payload}, true, nil
		})
	if err != nil {
		return err
	}
	if queued != 0 {
		store.OnCommit(ctx, func() {
			r.log.Info("historical release recovery: persisted claim starts", "issue", issue, "count", queued)
		})
	}
	return nil
}
