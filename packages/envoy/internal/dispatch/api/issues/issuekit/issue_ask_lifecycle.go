package issuekit

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// SettleIssueBeforeClose settles the documents of an open issue before a write closes it. A
// document that does not settle holds up no close. It returns FenceRefusal or a refused wait for a
// database connection alone, with which the close ends.
func (s *Server) SettleIssueBeforeClose(ctx context.Context, issueKey string) error {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil
	}
	_, open, err := core.IssueStatus(ctx, issueKey, core.PooledOwnerRead(s.Deps.Store.Pool))
	if _, refused := connwait.Refused(err); refused {
		return err
	}
	if err != nil || !open {
		return core.FenceRefusal(ctx)
	}
	err = s.Deps.Docs.SettleIssueDocuments(store.AsideFromRequest(ctx), issueKey)
	if _, refused := connwait.Refused(err); refused {
		return err
	}
	if err != nil {
		slog.Warn("dispatch: close an issue whose documents did not all settle first", "issue", issueKey, "error", docs.LoggedError(err))
	}
	return core.FenceRefusal(ctx)
}

func (s *Server) prepareWithdrawal(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, actor model.Actor) (*asking.Withdrawal, error) {
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issueKey))
	if err != nil {
		return nil, err
	}
	return conversationkit.Of(s.Server).AskUses().PrepareWithdrawal(ctx, ledger, lock, issueKey, actor)
}

func (s *Server) restoreAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, actor model.Actor) (asking.Restoration, error) {
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issueKey))
	if err != nil {
		return asking.Restoration{}, err
	}
	return conversationkit.Of(s.Server).AskUses().RestoreOfIssue(ctx, tx, ledger, lock, issueKey, actor)
}

func (s *Server) SweepClosedIssueAsks(ctx context.Context, issueKey string, withdrawn []asks.Ask, actor model.Actor) {
	if err := conversationkit.Of(s.Server).AskUses().SweepClosed(ctx, asking.ClosedIssue{Key: issueKey, Withdrawn: withdrawn, Hold: holdClosedIssue(issueKey)}, actor); err != nil {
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
