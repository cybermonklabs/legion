package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
)

type issueWritesKey struct{}

type issueWrites struct {
	order   []string
	seen    map[string]bool
	records bool
	dropped []string
}

func WithIssueWrites(ctx context.Context) context.Context {
	if _, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		return ctx
	}
	return context.WithValue(ctx, issueWritesKey{}, &issueWrites{seen: map[string]bool{}})
}

func IssuesWritten(ctx context.Context) []string {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return nil
	}
	return slices.Clone(writes.order)
}

func HandoverDropped(ctx context.Context, issue string) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && slices.Contains(writes.dropped, issue)
}

func noteHandoverDropped(ctx context.Context, issue string) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok || slices.Contains(writes.dropped, issue) {
		return
	}
	writes.dropped = append(writes.dropped, issue)
}

func RecordsWritten(ctx context.Context) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && (len(writes.order) > 0 || writes.records)
}

func noteRecordWrite(ctx context.Context) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.records = true
	}
}

func noteRowsWritten(ctx context.Context, tag pgconn.CommandTag) {
	if tag.RowsAffected() > 0 {
		noteRecordWrite(ctx)
	}
}

func noteIssueWrite(ctx context.Context, key string) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok || writes.seen[key] {
		return
	}
	writes.seen[key] = true
	writes.order = append(writes.order, key)
}
