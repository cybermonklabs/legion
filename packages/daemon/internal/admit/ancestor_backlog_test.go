package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A person's later action wins over Dispatch backlog (R36 of dispatch://INFRA-3570/spec). A child a
// person took out of the workflow — here into icebox — runs nothing of the workflow's, so its root's
// backlog stops nothing of it. When a person moves it to todo while the root still stands in
// backlog, the todo re-enters it in the root's live tree at its next generation, as any todo on such
// a child does (workflow's ReenterChild), and queues no backlog stop. The root's backlog, which the
// child's record holds as its ancestor bit, keeps the new run from its agents (record.WantsAgents):
// no slot and no start, until Dispatch shows the root out of backlog. Taken as a backlog stop
// instead, the todo left the child out of the workflow in Legion while Dispatch showed it in todo,
// and once the root came back the record already held that todo, so the child's next event read as
// an edit and the child stayed out for good. Dispatch can show the bit on its own event of the child
// before the todo, or on the todo's event itself, which the engine reads before any handler can
// consume the event (workflow's observeAncestorInBacklog); both are proved.
func TestAPersonsTodoOfAChildOutOfTheWorkflowUnderARootInBacklogReentersIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// bitFirst is whether Dispatch's event of the root's backlog reaches the child before the
		// person's todo; otherwise the todo's event carries the bit.
		bitFirst bool
	}{
		{name: "the ancestor bit before the todo", bitFirst: true},
		{name: "the todo carrying the ancestor bit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, child = "LEGION-1", "LEGION-2"
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedSlotted(t, pool, root, "A")
			parent := root
			putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: testProject, Title: "child", Parent: &parent, Phase: phase.Done, Generation: 1, Status: "icebox", DispatchStatus: "icebox",
				Rank: "B", LastDispatchSeq: 2})
			// The child left with no merge in its record: a person confirmed that its work never
			// merged (D17), so its todo re-enters it as today.
			confirmNeverMerged(t, pool, child)
			inBacklog, outOfBacklog := true, false
			childFact := func(seq int64, status string, ancestor *bool) intake.DispatchIssue {
				return intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
					Title: "child", Parent: root, Rank: "B", AncestorInBacklog: ancestor}
			}
			rootFact := func(seq int64, status string) intake.DispatchIssue {
				return intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status,
					Title: root, Rank: "A", HandedOver: true}
			}

			apply(t, pool, admission, "root-backlog", rootFact(2, "backlog"), admission.engine)
			finishBacklogStop(t, pool, admission, admission.engine, root)
			if got := issue(t, pool, root); got.BacklogAt == nil || !got.BacklogStopped || got.Phase != phase.Admitted {
				t.Fatalf("fixture: the root after its backlog and its stop = %#v, want it stopped at admitted in the workflow", got)
			}
			todo := childFact(4, "todo", nil)
			if tc.bitFirst {
				apply(t, pool, admission, "child-ancestor-backlog", childFact(3, "icebox", &inBacklog), admission.engine)
				if got := issue(t, pool, child); !got.AncestorInBacklog || got.Phase != phase.Done || got.BacklogAt != nil {
					t.Fatalf("fixture: the iceboxed child after its root's backlog = %#v, want the ancestor bit recorded, at done, with no stop", got)
				}
			} else {
				todo.AncestorInBacklog = &inBacklog
			}

			apply(t, pool, admission, "child-todo", todo, admission.engine)
			got := issue(t, pool, child)
			if got.Generation != 2 || got.Phase != phase.Admitted || got.DispatchStatus != "todo" || got.BacklogAt != nil || !got.AncestorInBacklog {
				t.Fatalf("the child after a person's todo under its root in backlog = %#v, want it re-entered at generation 2, at admitted, Dispatch showing todo, the ancestor bit kept and no backlog stop under way",
					got)
			}
			for _, effect := range effects(t, pool) {
				if stop, ok := effect.payload.(record.BacklogStop); ok && effect.issue == child {
					t.Fatalf("queued the backlog stop %#v for %s, want none: nothing of the workflow's ran in it", stop, child)
				}
			}
			if holdsSlot(t, pool, child) || architectStarts(t, pool, child) != 0 {
				t.Fatalf("the re-entered child holds a slot = %t with %d architect starts, want neither while its root stands in backlog",
					holdsSlot(t, pool, child), architectStarts(t, pool, child))
			}

			apply(t, pool, admission, "root-todo", rootFact(3, "todo"), admission.engine)
			apply(t, pool, admission, "child-ancestor-back", childFact(5, "todo", &outOfBacklog), admission.engine)
			if got := issue(t, pool, child); got.Generation != 2 || !record.WantsAgents(got) || got.BacklogAt != nil {
				t.Fatalf("the child once its root came back from backlog = %#v, want it in the workflow at generation 2, free to take agents", got)
			}
		})
	}
}
