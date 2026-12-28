package api

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *server) settleIssueBeforeClose(ctx context.Context, issueKey string) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	if _, open, err := issueStatus(ctx, issueKey, pooledOwnerRead(s.deps.Store.Pool)); err != nil || !open {
		return
	}
	if err := s.deps.Docs.SettleIssueDocuments(store.WithoutBeforeCommit(ctx), issueKey); err != nil {
		slog.Warn("dispatch: close an issue whose documents did not all settle first", "issue", issueKey, "error", docs.LoggedError(err))
	}
}

func (s *server) prepareWithdrawal(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, actor model.Actor) (*asking.Withdrawal, error) {
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issueKey))
	if err != nil {
		return nil, err
	}
	withdrawal, err := s.askUses().PrepareWithdrawal(ctx, ledger, lock, issueKey, actor)
	if err != nil {
		return nil, err
	}
	_, err = s.deps.Docs.WriteIssueAskStates(ctx, issueKey, withdrawal.Closing(), actor, false)
	return withdrawal, err
}

func (s *server) restoreAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, actor model.Actor) (asking.Restoration, error) {
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issueKey))
	if err != nil {
		return asking.Restoration{}, err
	}
	return s.askUses().RestoreOfIssue(ctx, tx, ledger, lock, issueKey, actor)
}

func (s *server) sweepClosedIssueAsks(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) {
	if err := s.sweepClosedIssueAsksTx(ctx, issueKey, withdrawn, actor); err != nil {
		s.log().Error("dispatch: sweep the ask blocks of a closed issue", "issue", issueKey, "error", docs.LoggedError(err))
	}
}

func (s *server) sweepClosedIssueAsksTx(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var closed bool
	if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
		select closed_at is not null from issues where key = $1
	`, []any{issueKey}, &closed); err != nil {
		return fmt.Errorf("lock the closed issue: %w", err)
	}
	if !closed {
		return nil
	}
	ids := make([]string, len(withdrawn))
	for index, ask := range withdrawn {
		ids[index] = ask.ID
	}
	if _, err := s.sweepIssueAskBlocksTx(documentCtx, tx, issueKey, ids, nil, actor); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

func (s *server) sweepIssueAskBlocksTx(ctx context.Context, tx pgx.Tx, issueKey string, withdrawnIDs []string, withdrawing []model.Ask, actor model.Actor) ([]docs.BlockRef, error) {
	current, err := s.readIssueAsks(ctx, tx, `
		where a.issue_key = $1 and (a.id = any($2::uuid[]) or (a.state in ('resolved', 'answered') and a.block_id is not null))
		order by a.id
	`, issueKey, withdrawnIDs)
	if err != nil {
		return nil, err
	}
	marked, err := s.deps.Docs.WriteIssueAskStates(ctx, issueKey, append(current, withdrawing...), actor, true)
	if err != nil {
		return nil, err
	}
	// kept for one release: roll-window-attributes
	return marked, nil
}

func (s *server) readIssueAsks(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]model.Ask, error) {
	rows, err := tx.Query(ctx, `select `+asks.RowColumns+` `+asks.RowFrom+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	asks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Ask, error) {
		return asks.ScanRow(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	pointers := make([]*model.Ask, len(asks))
	for index := range asks {
		pointers[index] = &asks[index]
	}
	if err := s.attachOpenedEventIDs(ctx, tx, pointers); err != nil {
		return nil, err
	}
	return asks, nil
}
