package record

import (
	"context"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
)

// issueWritesKey is the context key of the issues one transaction's writes touched.
type issueWritesKey struct{}

// issueWrites is each issue one transaction's writes touched, in the order of the first write of
// each, and whether a write matched a row of a record admission reads (RecordsWritten).
type issueWrites struct {
	order []string
	seen  map[string]bool
	// records is whether a write matched a row of a record admission reads that IssuesWritten
	// does not name (RecordsWritten).
	records bool
	// opened is each issue whose generation a write of its record raised, by key, at the
	// generation written last (GenerationsOpened).
	opened map[string]uint64
}

// WithIssueWrites answers ctx in which the store keeps each issue a write touches — its record
// (PutStanding), its pull request (PutPullRequest) or its hand-over fence (PutHandover,
// DeleteHandover, DeleteHandoverAt), the inputs of the end of a step's run the store writes —
// which IssuesWritten answers, and whether a write changed any record of the project, which
// RecordsWritten answers. A ctx that keeps them already is answered as it is, so the writes of
// one transaction are kept once whoever asks for them.
func WithIssueWrites(ctx context.Context) context.Context {
	if _, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		return ctx
	}
	return context.WithValue(ctx, issueWritesKey{}, &issueWrites{seen: map[string]bool{}})
}

// IssuesWritten is the key of each issue a write in ctx touched, in the order of the first write of
// each: nothing for a ctx that keeps no writes (WithIssueWrites).
func IssuesWritten(ctx context.Context) []string {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return nil
	}
	return slices.Clone(writes.order)
}

// GenerationsOpened is each issue whose record a write in ctx put at another generation than the
// one it held (PutStanding: a re-admission, a next change, a child's re-entry, an adoption), by key,
// at the generation it now stands in: nothing for a ctx that keeps no writes (WithIssueWrites). The
// engine's settle of the fact opens each such generation in the workflow core (its readmitted).
func GenerationsOpened(ctx context.Context) map[string]uint64 {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok || len(writes.opened) == 0 {
		return nil
	}
	return maps.Clone(writes.opened)
}

// RecordsWritten says whether a write in ctx matched a row of a record of the project that
// admission reads, which is what a fact runs the admission pass for (admit's Admission.Apply).
// That record is an issue's own rows — its issues row in any column, its phase rows, its slot,
// its pull request, its hand-over fence, the declared wait on a run of it, and what a clear of its
// generation empties — the copy of what Dispatch says of an issue and of its claim, a root's asks,
// a design gate, a plan's rows, and the delivery rank state. Every writer of those rows keeps the
// mark when its statement matches a row (noteRowsWritten). A statement that matches no row, one a
// row's own fence refuses among them, keeps nothing. A statement that matches a row and sets a
// value the row already holds keeps the mark all the same, which costs a pass and decides nothing
// new. The
// writers of an issue's repository columns that run outside any fact (the one-time backfill and
// rename passes) keep nothing either. Only the writes of an issue's record, pull request and
// hand-over fence name the issue among IssuesWritten, which the end of a step's run reads.
// The pass reads other rows that change outside this set — the starts a project owes in the
// outbox, the claims the supervisor writes, the tree lifecycles — and their writers keep no mark:
// the tick's pass, which runs whatever it wrote, reads them. False for a ctx that keeps no writes
// (WithIssueWrites).
func RecordsWritten(ctx context.Context) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && (len(writes.order) > 0 || writes.records)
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

// noteIssueWrite keeps key among the issues the writes of ctx touched, once per key, in the order
// of the transaction's first write of each. A ctx that keeps no writes keeps nothing.
func noteIssueWrite(ctx context.Context, key string) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok || writes.seen[key] {
		return
	}
	writes.seen[key] = true
	writes.order = append(writes.order, key)
}

// noteGenerationOpened keeps that a write in ctx put key's record at generation, another than the
// one it held (GenerationsOpened). A ctx that keeps no writes keeps nothing.
func noteGenerationOpened(ctx context.Context, key string, generation uint64) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return
	}
	if writes.opened == nil {
		writes.opened = map[string]uint64{}
	}
	writes.opened[key] = generation
}
