package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A retained ask can hold the merger without changing the pull request. Replaying the same
// observation must therefore be fenced by the runner, not by an already changed ask.
func TestAnEntryObservationSpendsOnlyTheNamedFactOccurrence(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", record.PullRequest{
		MergeForward: &record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer,
			Phase: phase.Retro, Why: record.ConflictRulesUnread},
	})
	engine := returnEngine()
	const issue = "LEGION-208"
	apply := func(keys ...string) {
		onStored(t, pool, engine, issue, func(ctx context.Context, tx pgx.Tx, read record.Issue) error {
			s, err := engine.mergingScope(ctx, tx, read)
			if err != nil {
				return err
			}
			entry := coreworkflow.EntryApplied{Generation: int64(read.Generation), Task: s.walk.Task,
				Place: int64(len(record.TodaysSteps) + 2), Kind: coreworkflow.EntryMove}
			for _, key := range keys {
				if err := engine.coreEvents.Entry(ctx, tx, issue, key, entry); err != nil {
					return err
				}
			}
			return nil
		})
	}
	apply("entry:fact-1:1", "entry:fact-1:1")
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardHold); len(got) != 1 || got[0].Role != claim.RoleMerger {
		t.Fatalf("the first occurrence and its replay produced holds %+v; want one hold of the merger", got)
	}
	apply("entry:fact-2:1")
	if got := mergeForwardMessagesOf(t, pool, record.MergeForwardHold); len(got) != 2 {
		t.Fatalf("a later fact at the same place produced holds %+v; want both distinct occurrences", got)
	}
}
