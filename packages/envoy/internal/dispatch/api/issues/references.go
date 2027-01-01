package issues

import (
	"context"
	"crypto/sha256"
	"encoding/json"

	"fmt"
	"io"

	"slices"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

func (s *Server) referencesETag(answer []byte, latestOnly, trees bool) string {
	hash := sha256.New()
	if latestOnly {
		_, _ = io.WriteString(hash, "versions=latest\n")
	}
	_, _ = hash.Write(answer)
	return s.ListETag(hash, trees)
}

func artifactsByRefKeyStatement(columns, join string) string {
	return `
		select a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.ref_key, a.slug, a.name, a.kind, a.is_primary,
		       a.created_by, a.created_at, ad.deleted_at, ad.deleted_by,
		       ` + columns + `
		from artifacts a
		` + join + `
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.ref_key = any($1)
		order by a.ref_key, v.number
	`
}

var (
	artifactsByRefKeyQuery       = artifactsByRefKeyStatement(core.VersionColumns, `join artifact_versions v on v.artifact_id = a.id`)
	latestArtifactsByRefKeyQuery = artifactsByRefKeyStatement(
		`v.number, v.named, v.summary, v.authors, v.created_at, v.size, v.mime, v.sha256`,
		`join lateral (
			select v.number, v.named, v.summary, v.authors, v.created_at, `+versions.SizeOf("v")+` as size, v.mime, v.sha256
			from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1
		) v on true`)
)

func (s *Server) loadArtifactsByRefKey(ctx context.Context, q core.Queryer, refKeys []string, latestOnly bool) (map[string]*model.Artifact, error) {
	artifacts := make(map[string]*model.Artifact, len(refKeys))
	if len(refKeys) == 0 {
		return artifacts, nil
	}
	query := artifactsByRefKeyQuery
	if latestOnly {
		query = latestArtifactsByRefKeyQuery
	}
	rows, err := q.Query(ctx, query, refKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	authorsByJSON := map[string][]model.Actor{}
	for rows.Next() {
		var artifact model.Artifact
		var createdBy, authors, deletedBy []byte
		var deletedAt *time.Time
		var version model.Version
		if err := rows.Scan(
			&artifact.ID,
			&artifact.IssueKey,
			&artifact.Project,
			&artifact.SessionID,
			&artifact.RefKey,
			&artifact.Slug,
			&artifact.Name,
			&artifact.Kind,
			&artifact.Primary,
			&createdBy,
			&artifact.CreatedAt,
			&deletedAt,
			&deletedBy,
			&version.Number,
			&version.Named,
			&version.Summary,
			&authors,
			&version.CreatedAt,
			&version.Size,
			&version.MIME,
			&version.SHA256,
		); err != nil {
			return nil, err
		}
		current, found := artifacts[artifact.RefKey]
		if !found {
			if err := json.Unmarshal(createdBy, &artifact.CreatedBy); err != nil {
				return nil, fmt.Errorf("decode artifact author: %w", err)
			}
			var err error
			if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
				return nil, fmt.Errorf("decode the deleted mark of document %s: %w", artifact.ID, err)
			}
			current = &artifact
			artifacts[artifact.RefKey] = current
		}
		decoded, ok := authorsByJSON[string(authors)]
		if !ok {
			if err := json.Unmarshal(authors, &decoded); err != nil {
				return nil, fmt.Errorf("decode artifact version authors: %w", err)
			}
			decoded = slices.Clip(decoded)
			authorsByJSON[string(authors)] = decoded
		}
		version.Authors = decoded
		current.Versions = append(current.Versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, artifact := range artifacts {
		model.StateFileTokens(artifact.Kind, artifact.Versions)
	}
	return artifacts, nil
}
