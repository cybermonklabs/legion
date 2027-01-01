package core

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

// SettleIssueBeforeClose settles the documents of an open issue before a write closes it. A
// document that does not settle holds up no close. It returns FenceRefusal alone, with which the
// close ends.
func (s *Server) SettleIssueBeforeClose(ctx context.Context, issueKey string) error {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil
	}
	if _, open, err := IssueStatus(ctx, issueKey, PooledOwnerRead(s.Deps.Store.Pool)); err != nil || !open {
		return FenceRefusal(ctx)
	}
	if err := s.Deps.Docs.SettleIssueDocuments(store.AsideFromRequest(ctx), issueKey); err != nil {
		slog.Warn("dispatch: close an issue whose documents did not all settle first", "issue", issueKey, "error", docs.LoggedError(err))
	}
	return FenceRefusal(ctx)
}

func (s *Server) prepareWithdrawal(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, actor model.Actor) (*asking.Withdrawal, error) {
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issueKey))
	if err != nil {
		return nil, err
	}
	return s.AskUses().PrepareWithdrawal(ctx, ledger, lock, issueKey, actor)
}

func (s *Server) restoreAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, actor model.Actor) (asking.Restoration, error) {
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issueKey))
	if err != nil {
		return asking.Restoration{}, err
	}
	return s.AskUses().RestoreOfIssue(ctx, tx, ledger, lock, issueKey, actor)
}

func (s *Server) WithdrawDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, actor model.Actor) ([]*model.Event, error) {
	lock, err := store.HoldOwner(ctx, tx, *store.OwnerOf(artifact.IssueKey, &artifact.ID))
	if err != nil {
		return nil, err
	}
	return s.AskUses().WithdrawOfDocument(ctx, ledger, lock, artifact, actor)
}

func (s *Server) RestoreDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, open bool, actor model.Actor) ([]*model.Event, error) {
	lock, err := store.HoldOwner(ctx, tx, *store.OwnerOf(artifact.IssueKey, &artifact.ID))
	if err != nil {
		return nil, err
	}
	return s.AskUses().RestoreOfDocument(ctx, tx, ledger, lock, artifact, open, actor)
}

func (s *Server) SweepClosedIssueAsks(ctx context.Context, issueKey string, withdrawn []asks.Ask, actor model.Actor) {
	if err := s.AskUses().SweepClosed(ctx, asking.ClosedIssue{Key: issueKey, Withdrawn: withdrawn, Hold: holdClosedIssue(issueKey)}, actor); err != nil {
		s.Log().Error("dispatch: sweep the ask blocks of a closed issue", "issue", issueKey, "error", docs.LoggedError(err))
	}
}

func holdClosedIssue(issueKey string) func(context.Context, store.Tx) (bool, error) {
	return func(ctx context.Context, tx store.Tx) (bool, error) {
		var closed bool
		if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
			select closed_at is not null from issues where key = $1
		`, []any{issueKey}, &closed); err != nil {
			return false, fmt.Errorf("lock the closed issue: %w", err)
		}
		if !closed {
			return false, nil
		}
		return true, docs.ClaimIssueDocuments(ctx, tx, issueKey)
	}
}
