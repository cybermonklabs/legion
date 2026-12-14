package record_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// The read of the waiting runs of some trees (WaitingRunsOfTrees) is WaitingRuns' read kept to the
// runs of the issues of those trees, in its order: a child's wait comes with its root's tree, and
// another tree's does not. Both trees together read every wait of the project, and no tree reads
// none. The control is that the one tree's read holds some of the project's waits and not all, so
// a read that ignored its trees could not pass.
func TestTheWaitingRunsOfSomeTreesAreTheProjectsWaitsOfThoseTreesAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const rootA, childA, rootB = "LEGION-601", "LEGION-602", "LEGION-603"
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{
			chainIssue(rootA, rootA, "", phase.Testing, "in_progress"),
			chainIssue(childA, rootA, rootA, phase.Testing, "in_progress"),
			chainIssue(rootB, rootB, "", phase.Testing, "in_progress"),
		} {
			seedAt(t, tx, issue, phase.Testing)
			run := seedEntry(t, tx, issue.Key, claim.RoleTester, RunEntry{Entry: 1}, at)
			must(t, records.PutRunWait(ctx, tx, run.Ref, run.Claim, RunWait{ID: "wait-" + issue.Key, WaitingOn: "the remote check",
				WakeAt: at.Add(time.Hour), DeclaredAt: at, Session: "ses", TakenEntry: 1}))
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		all, err := records.WaitingRuns(ctx, tx, "LEGION")
		must(t, err)
		ofA := slices.DeleteFunc(slices.Clone(all), func(run Run) bool { return run.Ref.Issue() == rootB })
		if len(ofA) == 0 || len(ofA) == len(all) {
			t.Fatalf("the project's waits %v hold %d of tree %s: the seed cannot tell one tree's waits from the project's", all, len(ofA), rootA)
		}
		got, err := records.WaitingRunsOfTrees(ctx, tx, []string{rootA})
		must(t, err)
		if !reflect.DeepEqual(got, ofA) {
			t.Fatalf("the waits of tree %s = %v, want the project's waits of its issues, in their order: %v", rootA, got, ofA)
		}
		both, err := records.WaitingRunsOfTrees(ctx, tx, []string{rootB, rootA})
		must(t, err)
		if !reflect.DeepEqual(both, all) {
			t.Fatalf("the waits of trees %s and %s = %v, want every wait of the project: %v", rootA, rootB, both, all)
		}
		none, err := records.WaitingRunsOfTrees(ctx, tx, nil)
		must(t, err)
		if len(none) != 0 {
			t.Fatalf("the waits of no tree = %v, want none", none)
		}
	})
}
