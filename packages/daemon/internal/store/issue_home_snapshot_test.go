package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// ReadIssueHome answers from one snapshot of the store: a write that commits after it read the issue's home, and
// before its other reads, shows in none of its answer. Here the root of the tree that is the child's home starts to
// wait for its slot (a person moved it to todo) right after the read of the home: the answer still says the root
// does not wait, and the next read says it does. The runtime decides each act on a Sandbox on this one answer
// (moved_child_sandbox_test.go's TestAMoveAndATreeEndBetweenTheHomeReadsDeleteNoSandbox, on a fake store that reads
// under one lock); this test holds the real store to it.
func TestTheReadOfAnIssuesHomeIsOneSnapshot(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, st)
	putRunIssue(t, st, record.Issue{Key: childIssue, Tree: rootIssue, Project: "LEGION", Title: "child",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1})
	before, err := st.ReadIssueHome(ctx, "legion", childIssue)
	if err != nil || before.Tree != rootIssue || before.TreeWaits {
		t.Fatalf("the home of %s before the write = %+v, %v; want tree %s whose root does not wait", childIssue, before, err, rootIssue)
	}
	wrote := false
	after := func() {
		if wrote {
			return
		}
		wrote = true
		tag, err := st.Pool().Exec(ctx, `update issues set status = 'todo', handed_over = true where key = $1`, rootIssue)
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("move the root %s to todo between the reads: %v (%d rows)", rootIssue, err, tag.RowsAffected())
		}
	}
	st.afterIssueHomeRead.Store(&after)
	during, err := st.ReadIssueHome(ctx, "legion", childIssue)
	st.afterIssueHomeRead.Store(nil)
	if err != nil || !wrote {
		t.Fatalf("the read with a write after its home read: %v (write made %t)", err, wrote)
	}
	next, err := st.ReadIssueHome(ctx, "legion", childIssue)
	if err != nil || next.Tree != rootIssue || !next.TreeWaits {
		t.Fatalf("the read after the write = %+v, %v; want tree %s whose root waits for its slot: the write did not land", next, err, rootIssue)
	}
	if during.Tree != rootIssue || during.TreeWaits {
		t.Fatalf("the read during which the root %s moved to todo = %+v; want tree %s whose root does not wait, as at the read of its home: one snapshot",
			rootIssue, during, rootIssue)
	}
}
