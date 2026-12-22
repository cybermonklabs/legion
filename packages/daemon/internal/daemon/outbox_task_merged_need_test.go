package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A task that needs a task that merged by itself starts from the default branch as it stands, which
// holds that merge, and joins each other need there, on the real repository behind the fake GitHub.
// A merges by itself; B and G do not; C needs A, D needs A and B, and E needs A and G. A's merge
// was taken: main holds A's work by a squash, a commit of main's own that is no descendant of A's
// head, and GitHub deleted A's branch with the merge, all before C, D and E start. B's and G's work
// started from main before that merge, and G's conflicts with it. C's branch starts at main's head.
// D's join starts at main's head and merges B: its join branch and its branch stand at the merge of
// main's head and B's head, in that order. E's join of G conflicts: it is recorded as G's, E's branch
// stands at main's head, and E's first step is told that it starts from main, which holds A's merge,
// and to repair the join of G by G's own branch. Both with the needs read at their branches' heads
// and under task attestations, where each is read at the head its record holds.
//
// The fault it catches is a task that starts from the branch of a need whose merge was taken: GitHub
// deleted that branch, so the join cannot end, or, at the head the need's record holds, its work
// lacks main's since (its control: the join reading a merged need as any other, under which C's row
// fails on A's missing branch, or C starts at A's head).
func TestATaskWhoseNeedMergedStartsFromMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		attested bool
	}{
		{name: "needs read at their branches' heads"},
		{name: "under task attestations", attested: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "a", merges: true}, plannedTask{id: "b"}, plannedTask{id: "g"},
				plannedTask{id: "c", needs: []string{"a"}}, plannedTask{id: "d", needs: []string{"a", "b"}},
				plannedTask{id: "e", needs: []string{"a", "g"}})
			aBranch, gBranch := rig.branch(t, "a"), rig.branch(t, "g")
			heads := map[string]string{
				"a": rig.github.Commit(t, aBranch, map[string]string{"a.txt": "a\n"}, "a"),
				"b": rig.github.Commit(t, rig.branch(t, "b"), map[string]string{"b.txt": "b\n"}, "b"),
				"g": rig.github.Commit(t, gBranch, map[string]string{"a.txt": "from g\n"}, "g"),
			}
			if tc.attested {
				// A passed task without a run at its step is unreadable and the settle sends it back.
				rig.run(t, "b")
				rig.run(t, "g")
				rig.attestNeeds(t, heads, "a", "b", "g")
			}
			main := rig.github.Commit(t, "main", map[string]string{"a.txt": "a\n"}, "LEGION-208: a (#1)")
			fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "-d", "refs/heads/"+aBranch)
			if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, 1, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone)
			}); err != nil {
				t.Fatalf("take a's merge: %v", err)
			}

			if err := rig.attempt("c"); err != nil {
				t.Fatalf("the join of c, which needs a, after a's merge: %v", err)
			}
			if head := rig.github.Head(t, rig.branch(t, "c")); head != main {
				t.Fatalf("c's branch stands at %s, want main's head %s, which holds a's merge (a's own head %s)", head, main, heads["a"])
			}

			rig.run(t, "d")
			d := rig.github.Head(t, rig.branch(t, "d"))
			if parents := rig.parents(t, d); !slices.Equal(parents, []string{main, heads["b"]}) {
				t.Fatalf("the parents of d's head %s = %v, want main's head %s and b's head %s", d, parents, main, heads["b"])
			}
			if join := rig.github.Head(t, rig.branch(t, "d")+".join"); join != d {
				t.Fatalf("d's join branch stands at %s, want d's head %s", join, d)
			}
			if conflicts := rig.task(t, "d").JoinConflicts; len(conflicts) != 0 {
				t.Fatalf("d's join conflicts = %v, want none", conflicts)
			}

			rig.run(t, "e")
			if conflicts := rig.task(t, "e").JoinConflicts; !slices.Equal(conflicts, []string{"g"}) {
				t.Fatalf("e's join conflicts = %v, want [g]", conflicts)
			}
			if head := rig.github.Head(t, rig.branch(t, "e")); head != main {
				t.Fatalf("e's branch stands at %s, want main's head %s", head, main)
			}
			var text string
			if err := rig.pool.QueryRow(context.Background(), `select payload->>'task' from outbox where kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'role' = 'implementer' and issue = $1 order by id desc limit 1`, taskBranchIssue.Key).Scan(&text); err != nil {
				t.Fatalf("read e's start: %v", err)
			}
			for _, want := range []string{
				"This task starts from main, which holds the merge of task a, joined with the work of task g on its branch " + gBranch + ".",
				"GitHub could not join the work of task g into the join branch " + rig.branch(t, "e") + ".join",
				`exact:"` + gBranch + `"`,
			} {
				if !strings.Contains(text, want) {
					t.Errorf("e's start = %q,\nwant it to hold %q", text, want)
				}
			}
			if strings.Contains(text, "the work of task a on its branch ") || strings.Contains(text, `exact:"`+aBranch+`"`) {
				t.Errorf("e's start = %q,\nwant it to name no branch of a, %s, which GitHub deleted", text, aBranch)
			}
		})
	}
}
