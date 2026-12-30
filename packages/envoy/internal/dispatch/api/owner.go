package api

import (
	"context"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) documentOwnerFromRequest(ctx context.Context, q core.Queryer, r *http.Request, deleted core.DeletedDocument) (model.Artifact, core.Owner, error) {
	return s.DocumentOwnerOf(ctx, q, r.PathValue("id"), core.RequestAPIVersion(r), deleted)
}

func lockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key, read string, dest ...any) error {
	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return err
	}
	return store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), read, []any{key}, dest...)
}
