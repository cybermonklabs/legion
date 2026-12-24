package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *outbox) checksRedFence(ctx context.Context, tx pgx.Tx, run *noticeRun, row record.OutboxRow, id string, basis record.ChecksRedBasis, raise bool) (stale, retired bool, err error) {
	pr, err := r.records.PullRequestRowByNumber(ctx, tx, basis.Repo, basis.Number)
	if err != nil {
		return false, false, fmt.Errorf("read checks-red basis %s#%d for %s: %w", basis.Repo, basis.Number, row.Issue, err)
	}
	if pr != nil && pr.Issue == row.Issue && pr.HeadSHA == basis.Head {
		if ask, open := record.OpenMergeForward(*pr); open && !ask.Withdrawn {
			return false, false, nil
		}
	}
	if raise {
		return true, true, nil
	}
	if !run.Attempts[id].RetryUnsent {
		return true, false, nil
	}
	if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
		return true, false, err
	}
	return true, true, nil
}

func (r *outbox) beginChecksRedPublish(ctx context.Context, row record.OutboxRow, effect notice.Effect) (knownUnsent, currentEffect bool, err error) {
	_, err = r.stepNotice(ctx, func(ctx context.Context, tx pgx.Tx, run *noticeRun, _ core.Time) ([]notice.Event, error) {
		if !current(run.State, effect) || !slices.Contains(run.Owed, effect) {
			return nil, nil
		}
		if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where id = $1 and lease_token = $2)`,
			row.ID, row.LeaseToken).Scan(&currentEffect); err != nil || !currentEffect {
			return nil, err
		}
		attempt := run.Attempts[effect.ID]
		knownUnsent = attempt.RetryUnsent
		if knownUnsent {
			attempt.RetryUnsent = false
			run.keepAttempt(effect.ID, attempt)
		}
		return nil, nil
	})
	return knownUnsent, currentEffect, err
}
