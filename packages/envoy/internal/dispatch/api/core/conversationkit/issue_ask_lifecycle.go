package conversationkit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
