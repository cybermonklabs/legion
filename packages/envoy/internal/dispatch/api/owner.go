package api

import (
	"context"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) documentOwnerFromRequest(ctx context.Context, q core.Queryer, r *http.Request, deleted core.DeletedDocument) (model.Artifact, core.Owner, error) {
	artifact, err := s.LoadArtifact(ctx, q, r.PathValue("id"))
	if err == nil && deleted == core.RefusesDeleted {
		err = core.ArtifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, core.Owner{}, err
	}
	if err := refuseNoProjectDocument(r, artifact); err != nil {
		return model.Artifact{}, core.Owner{}, err
	}
	return artifact, core.DocumentOwner(artifact.ID), nil
}

// refuseNoProjectDocument answers the refusal of an artifact that is no project document, and nil
func refuseNoProjectDocument(r *http.Request, artifact model.Artifact) error {
	if artifact.IssueKey != nil {
		return core.Errorf(
			apicode.ArtifactLinked,
			"artifact belongs to issue %s; use %s/issues/%s/...",
			*artifact.IssueKey,
			core.VersionPrefix(core.RequestAPIVersion(r)),
			*artifact.IssueKey,
		)
	}
	if artifact.SessionID != nil {
		return core.Errorf(
			apicode.ArtifactAgentOwned,
			"artifact belongs to agent %s's conversation, which holds files and images only: it has no comments, asks, events or subscribers, which belong to an issue's or a project's documents",
			*artifact.SessionID,
		)
	}
	return nil
}

func lockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key, read string, dest ...any) error {
	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return err
	}
	return store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), read, []any{key}, dest...)
}
