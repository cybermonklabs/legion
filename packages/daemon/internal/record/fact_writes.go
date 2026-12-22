package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
)

// issueWritesKey is the context key of the issues one transaction's writes touched.
type issueWritesKey struct{}

type issueWriteFlags uint8

const (
	settleIssueWrite issueWriteFlags = 1 << iota
	closeWaitsInputWrite
	settleAndRefresh = settleIssueWrite | closeWaitsInputWrite
)

// issueWrites coalesces a transaction's writes by issue. The core settles issues in the order
// of their first settlement write, regardless of when a close-only input was written.
type issueWrites struct {
	byIssue map[string]issueWriteFlags
	settle  []string
	records bool // A record write that need not name an issue for the core to settle.
}

// WithIssueWrites keeps the writes of one fact. IssuesWritten gives the issues the core must
// settle; CloseWaitsInputsWritten gives the issues whose close decisions must be refreshed.
// RecordsWritten tells whether admission needs a pass. If ctx already tracks writes, it is reused.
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

// CloseWaitsInputsWritten gives each issue whose close decision may have changed, in key order.
func CloseWaitsInputsWritten(ctx context.Context) []string {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return nil
	}
	var keys []string
	for key, change := range writes.byIssue {
		if change&closeWaitsInputWrite != 0 {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func noteCloseWaitsInput(ctx context.Context, key string) {
	noteIssueChanges(ctx, key, closeWaitsInputWrite)
}

// RecordsWritten says whether admission needs a pass (admit's Admission.Apply). Its inputs
// include standing, phase, slot, pull request, hand-over and run-wait rows, the rows a clear
// of a generation empties, the Dispatch issue and claim copies, root asks, gates, plans and
// delivery rank. Writers that check the row count do not mark a refused or unmatched statement.
// A statement that matches a row and writes its existing value still keeps the mark.
//
// Close-only writes do not cause admission or settlement. The starts owed in the outbox,
// supervisor claims and tree lifecycles also keep no mark: the tick reads them whether or
// not its transaction wrote anything.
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

// noteIssueWrite names an issue for the core to settle, without marking a close input.
func noteIssueWrite(ctx context.Context, key string) {
	noteIssueChanges(ctx, key, settleIssueWrite)
}

func noteIssueChanges(ctx context.Context, key string, change issueWriteFlags) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return
	}
	prior := writes.byIssue[key]
	if prior&change == change {
		return
	}
	if change&settleIssueWrite != 0 && prior&settleIssueWrite == 0 {
		writes.settle = append(writes.settle, key)
	}
	if writes.byIssue == nil {
		writes.byIssue = make(map[string]issueWriteFlags)
	}
	writes.byIssue[key] = prior | change
}
