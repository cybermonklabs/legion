package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// issueWritesKey is the context key of the issues one transaction's writes touched.
type issueWritesKey struct{}

// issueWrites keeps the issues the core must settle, in the order of their first settlement write.
type issueWrites struct {
	seen    map[string]struct{}
	settle  []string
	records bool // A record write that need not name an issue for the core to settle.
}

// WithIssueWrites keeps the writes of one fact. IssuesWritten gives the issues the core must
// settle, and RecordsWritten says whether admission needs a pass. If ctx already tracks writes,
// it is reused.
func WithIssueWrites(ctx context.Context) context.Context {
	if _, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		return ctx
	}
	return context.WithValue(ctx, issueWritesKey{}, &issueWrites{})
}

// IssuesWritten gives the issues the core must settle, in the order of their first settlement write.
func IssuesWritten(ctx context.Context) []string {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return nil
	}
	return slices.Clone(writes.settle)
}

// RecordsWritten says whether admission needs a pass (admit's Admission.Apply). Its inputs
// include standing, phase, slot, pull request, hand-over and run-wait rows, the rows a clear
// of a generation empties, the Dispatch issue and claim copies, root asks, gates, plans and
// delivery rank. Writers that check the row count do not mark a refused or unmatched statement.
// A statement that matches a row and writes its existing value still keeps the mark.
//
// The starts owed in the outbox, supervisor claims and tree lifecycles also keep no mark:
// the tick reads them whether or not its transaction wrote anything.
func RecordsWritten(ctx context.Context) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && (len(writes.settle) > 0 || writes.records)
}

// noteRecordWrite keeps that a write in ctx matched a row of a record admission reads
// (RecordsWritten). A ctx that keeps no writes keeps nothing.
func noteRecordWrite(ctx context.Context) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.records = true
	}
}

// noteRowsWritten is noteRecordWrite for a statement that matched rows (PostgreSQL's count of the
// rows a statement touched, a row set to the value it held among them), and nothing for one that
// matched none.
func noteRowsWritten(ctx context.Context, tag pgconn.CommandTag) {
	if tag.RowsAffected() > 0 {
		noteRecordWrite(ctx)
	}
}

// noteIssueWrite names an issue for observation and, if the fact keeps writes, for settlement.
func noteIssueWrite(ctx context.Context, key string) {
	pg.TouchIssue(ctx, key)
	noteIssueSettlement(ctx, key)
}

// noteIssueSettlement keeps an issue for settlement without asking the observer to read it.
func noteIssueSettlement(ctx context.Context, key string) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return
	}
	if _, seen := writes.seen[key]; seen {
		return
	}
	if writes.seen == nil {
		writes.seen = make(map[string]struct{})
	}
	writes.seen[key] = struct{}{}
	writes.settle = append(writes.settle, key)
}
