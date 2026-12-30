package core

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) SettleIssueBeforeClose(ctx context.Context, issueKey string) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	if _, open, err := IssueStatus(ctx, issueKey, PooledOwnerRead(s.Deps.Store.Pool)); err != nil || !open {
		return
	}
	if err := s.Deps.Docs.SettleIssueDocuments(store.WithoutBeforeCommit(ctx), issueKey); err != nil {
		slog.Warn("dispatch: close an issue whose documents did not all settle first", "issue", issueKey, "error", docs.LoggedError(err))
	}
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
