package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
)

type issueWritesKey struct{}

type issueWrites struct {
	order         []string
	seen          map[string]bool
	records       bool
	dispatchIssue string
	dispatchSeq   int64
	beforeMirror  int64
	stopsCleared  map[string]bool
}

func WithIssueWrites(ctx context.Context) context.Context {
	if _, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		return ctx
	}
	return context.WithValue(ctx, issueWritesKey{}, &issueWrites{seen: map[string]bool{}})
}

// NoteDispatchEvent records the cursor before the mirror advances it in this fact.
func NoteDispatchEvent(ctx context.Context, issue string, seq, before int64) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.dispatchIssue, writes.dispatchSeq, writes.beforeMirror = issue, seq, before
	}
}

func FirstDispatchEventAt(ctx context.Context, issue string, seq int64) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && seq > 0 && writes.dispatchIssue == issue && writes.dispatchSeq == seq && writes.beforeMirror < seq
}

// noteStopCleared records that this fact cleared the stop that held key (ResumeStopped,
// ResumeOwnStop).
func noteStopCleared(ctx context.Context, key string) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		if writes.stopsCleared == nil {
			writes.stopsCleared = map[string]bool{}
		}
		writes.stopsCleared[key] = true
	}
}

// StopClearedInFact says whether this fact cleared a stop that held key: on the task route the
// issue worker's custody write clears it ahead of the workflow, so the workflow reads key unstopped.
func StopClearedInFact(ctx context.Context, key string) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && writes.stopsCleared[key]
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
