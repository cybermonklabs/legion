package issuekit

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

// SettleIssueBeforeClose settles the documents of an open issue before a write closes it. A
// document that does not settle holds up no close. It returns FenceRefusal alone, with which the
// close ends.
func (s *Server) SettleIssueBeforeClose(ctx context.Context, issueKey string) error {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil
	}
	if _, open, err := core.IssueStatus(ctx, issueKey, core.PooledOwnerRead(s.Deps.Store.Pool)); err != nil || !open {
		return core.FenceRefusal(ctx)
	}
	if err := s.Deps.Docs.SettleIssueDocuments(store.AsideFromRequest(ctx), issueKey); err != nil {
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
