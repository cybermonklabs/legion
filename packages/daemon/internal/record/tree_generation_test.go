package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// runRoot and runMember are the gate root of the tests of the gate's run and a member at work under
// it.
const runRoot, runMember = "ACME-1", "ACME-2"

// runIssue is key at generation one, in the workflow, runMember under runRoot.
func runIssue(key string) Issue {
	issue := Issue{Key: key, Tree: runRoot, Project: "ACME", Title: key, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if key != runRoot {
		issue.Parent = ParentOf(runRoot)
	}
	return issue
}

// runGenerationOf is the tree_generation the record holds for key, read from its row.
func runGenerationOf(t *testing.T, st *store.Store, key string) uint64 {
	t.Helper()
	var generation int64
	if err := st.Pool().QueryRow(context.Background(), `select tree_generation from issues where key = $1`, key).Scan(&generation); err != nil {
		t.Fatalf("read the tree generation of %s: %v", key, err)
	}
	return uint64(generation)
}

// tree_generation is each issue's own gate run (option B of the ruling on dispatch://INFRA-4730,
// Issue.TreeGeneration): PutIssue writes it forwards from the record, so a write of a raised
// generation that leaves the record's gate run, a next change's (workflow's StartNextChange),
// leaves the column, and a new run, whose record raises the gate run with its generation
// (workflow's NewRun), raises it. A write of one issue moves no other issue's gate run: the member
// keeps its own while the root's next change and new run write the root. (Ported from main's
// TestAWholeTreeRerunRaisesTheTreeGeneration, whose clear of the whole tree and whose member's
// idle release fenced on the tree's run this release has not: a release is fenced on its issue's
// own generation, store.IssueReleased.)
//
// Negative control, run when this was written: with PutIssue writing tree_generation from the
// record's generation, the root's next change raised its gate run to 2.
func TestANewRunRaisesTheGateRunAndANextChangeLeavesIt(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	root := runIssue(runRoot)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, root))
		must(t, records.PutIssue(ctx, tx, runIssue(runMember)))
	})
	if got := runGenerationOf(t, st, runRoot); got != 1 {
		t.Fatalf("the root's gate run at its first write = %d, want its generation, 1", got)
	}

	// The root's next change: its generation goes to 2 and the record it is written from keeps the
	// gate run it read back, 1.
	root.Generation, root.TreeGeneration = 2, 1
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutIssue(ctx, tx, root)) })
	if got := runGenerationOf(t, st, runRoot); got != 1 {
		t.Fatalf("the root's gate run after its next change at generation 2 = %d, want 1: a next change leaves it", got)
	}

	// A new run raises the gate run with the generation.
	root.Generation, root.TreeGeneration = 3, 3
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutIssue(ctx, tx, root)) })
	if got := runGenerationOf(t, st, runRoot); got != 3 {
		t.Fatalf("the root's gate run after its new run at generation 3 = %d, want 3", got)
	}
	if got := runGenerationOf(t, st, runMember); got != 1 {
		t.Fatalf("the member's gate run after the root's writes = %d, want its own, 1", got)
	}
}
