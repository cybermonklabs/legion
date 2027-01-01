package documentkit

import (
	"context"

	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var documentsStillSeenStatement = `
	with document_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
	select a.id::text from document_visibility, artifacts a
	where a.id = any($1::uuid[]) and (` + access.SeesEveryRowClause("document_visibility.arg") + ` or ` + access.DocumentClause("a", "document_visibility.arg") + `)`

// DocumentsStillSeen answers those of the documents ids that the caller of the request may see.
func DocumentsStillSeen(ctx context.Context, q core.Queryer, ids []string) ([]string, error) {
	defer core.AuthTimeOf(ctx).Span()()
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(asof.WithoutCut(ctx), documentsStillSeenStatement, ids, credential)
	if err != nil {
		return nil, fmt.Errorf("read which documents the caller sees: %w", err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which documents the caller sees: %w", err)
	}
	return seen, nil
}

func seenDescendants(ctx context.Context, q store.Queryer, root string, descendants []string) ([]string, error) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) || len(descendants) == 0 {
		return descendants, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, `
		with recursive seen as (
			select c.key, 1 as depth from issues c where c.parent_key = $1 and `+access.IssueProjectClause("c.key", "$3")+`
			union
			select c.key, s.depth + 1 from issues c join seen s on c.parent_key = s.key
			where s.depth < $4 and `+access.IssueProjectClause("c.key", "$3")+`
		)
		select key from seen where key = any($2)`, root, descendants, access.VisibilityArgument(viewer), refs.IssueDepthCap)
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	reached, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	seen := make(map[string]bool, len(reached))
	for _, key := range reached {
		seen[key] = true
	}
	return slices.DeleteFunc(slices.Clone(descendants), func(key string) bool { return !seen[key] }), nil
}
