package documentkit

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// roleDocumentFrom follows the columns of a select that finds, at the present, the document that
// plays role on an issue, in the artifacts table aliased alias with joins after it. A document with
// no role can stand under the role's slug beside the one that holds the role, so a query that takes
// one row ends in roleHolderFirst, after any condition of its own.
func RoleDocumentFrom(alias, joins, issue, role string) string {
	return ` from ` + refs.RoleDocumentCandidates(issue, role, model.RoleDocumentSlugs[role]) + ` ` + alias + joins + `
		where ` + alias + `.issue_key = ` + issue + ` and ` + inboxsql.DocumentRolePredicate(alias, role)
}

const RoleHolderFirst = ` order by role nulls last limit 1`

type IssuePlanDocument struct {
	ID       string
	RefKey   string
	Markdown string
	Blocks   []model.ArtifactBlock
}

// ReadIssuePlanDocument reads the newest version of the selected plan's document.
// If the selected plan names no document, it reads the issue's plan role instead.
// A nil result leaves the caller to use the selected plan's stored tasks.
func ReadIssuePlanDocument(ctx context.Context, q store.Queryer, codec doctext.Codec, issue, selectedArtifactID string) (*IssuePlanDocument, error) {
	const columns = `select artifacts.id::text, artifacts.ref_key`
	var row pgx.Row
	if selectedArtifactID != "" {
		row = q.QueryRow(ctx, columns+LiveIssueArtifactsWhere+` and artifacts.kind = 'doc' and artifacts.id = $2`, issue, selectedArtifactID)
	} else {
		row = q.QueryRow(ctx, columns+RoleDocumentFrom("artifacts", docs.ArtifactDeletionJoin, "$1", model.ArtifactRolePlan)+
			` and artifacts.kind = 'doc' and artifact_deletions.deleted_at is null
			and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)`+RoleHolderFirst, issue)
	}
	var doc IssuePlanDocument
	if err := row.Scan(&doc.ID, &doc.RefKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	_, stored, _, err := versions.Newest(ctx, q, doc.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	doc.Markdown, doc.Blocks, err = docs.VersionBlocks(ctx, codec, doc.ID, stored)
	if err != nil {
		return nil, err
	}
	return &doc, nil
}
