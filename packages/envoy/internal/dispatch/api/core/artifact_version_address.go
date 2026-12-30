package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) ArtifactVersionAddress(ctx context.Context, q Queryer, r *http.Request, number int) (model.Artifact, error) {
	artifact, err := s.loadArtifactRowForRequest(ctx, q, r)
	if err == nil || !IsArtifactNotFound(err) || r.PathValue("key") != "" || number == 0 {
		return artifact, err
	}
	id, session := r.PathValue("id"), r.PathValue("session_id")
	if session != "" {
		if _, err := RequestSessionID(r); err != nil {
			return model.Artifact{}, err
		}
		if err := store.AsOwnerIn(ctx, q, store.OwnerReadsVersionAddress, func(addresses store.Queryer) error {
			return addresses.QueryRow(ctx, `select id::text from artifacts where session_id = $1 and slug = $2`,
				session, r.PathValue("slug")).Scan(&id)
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return model.Artifact{}, artifactNotFound()
			}
			return model.Artifact{}, err
		}
	}
	parsed, err := ParseArtifactID(id)
	if err != nil {
		return model.Artifact{}, err
	}
	shown, args := "", []any{parsed, number}
	if session != "" {
		if shown, args, err = ConversationFilesSQL(ctx, q, session, "artifact_versions.artifact_id", args...); err != nil {
			return model.Artifact{}, err
		}
	}
	var visible string
	versionErr := q.QueryRow(ctx, `select artifact_id::text from artifact_versions where artifact_id = $1 and number = $2`+shown, args...).Scan(&visible)
	if versionErr != nil && !errors.Is(versionErr, pgx.ErrNoRows) {
		return model.Artifact{}, versionErr
	}
	if versionErr != nil {
		return model.Artifact{}, artifactNotFound()
	}
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsVersionAddress, func(addresses store.Queryer) error {
		return addresses.QueryRow(ctx, `
			select id::text, session_id, ref_key, slug, name, kind
			from artifacts where id = $1 and session_id is not null
		`, visible).Scan(&artifact.ID, &artifact.SessionID, &artifact.RefKey, &artifact.Slug, &artifact.Name, &artifact.Kind)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, artifactNotFound()
	}
	return artifact, err
}

// VisibleArtifactVersionCount counts a document's versions: in a conversation those that the caller sees, else those kept.
const VisibleArtifactVersionCount = `case when artifacts.session_id is not null
	then (select count(*) from artifact_versions counted where counted.artifact_id = artifacts.id)
	else ` + model.KeptVersionCount + ` end`
