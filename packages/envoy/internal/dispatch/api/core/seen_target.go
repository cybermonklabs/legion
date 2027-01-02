package core

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ReadAskSeen(ctx context.Context, q Queryer, id string, viewer model.Viewer) (bool, bool, error) {
	defer AuthTimeOf(ctx).Span()()
	return ScanSeen(q.QueryRow(ctx, seenAskStatement, id, access.VisibilityArgument(viewer)), "the ask "+id)
}

// NoThreadText is what a mark's route says of a thread that is not there for its caller.
func NoThreadText(id string) string {
	return "no ask, root comment or root message has the id " + id
}

var seenThreadsStatement = `
	select a.id::text from ` + askrows.Sight("$2") + ` a where a.id = any($1::uuid[]) and a.sees
	union all
	select c.id::text from comments c where c.id = any($1::uuid[]) and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2")

// SeenThreads says which of ids, the ids of asks and of comments, viewer may read.
func SeenThreads(ctx context.Context, q Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	defer AuthTimeOf(ctx).Span()()
	seen := make(map[string]bool, len(ids))
	rows, err := q.Query(ctx, seenThreadsStatement, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which questions and comments the caller sees: %w", err)
	}
	var id string
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
		seen[id] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which questions and comments the caller sees: %w", err)
	}
	return seen, nil
}
