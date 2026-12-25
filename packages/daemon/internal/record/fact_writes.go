package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
)

type issueWritesKey struct{}

type issueWrites struct {
	order           []string
	seen            map[string]bool
	records         bool
	flowOpportunity bool
	flowEntries     []FlowEntry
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

func RecordsWritten(ctx context.Context) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && (len(writes.order) > 0 || writes.records)
}

func noteRecordWrite(ctx context.Context) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.records = true
	}
}

func noteFlowOpportunity(ctx context.Context) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.records, writes.flowOpportunity = true, true
	}
}

func TakeFlowOpportunity(ctx context.Context) bool {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok && writes.flowOpportunity {
		writes.flowOpportunity = false
		return true
	}
	return false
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
