package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldInMergingByALink is the owner tree with no issue under its child LEGION-2, which stands in
// merging: its own #42 merged, and its link of #43, open, holds its close.
func heldInMergingByALink(t *testing.T) *ownerRig {
	t.Helper()
	rig := seedOwnerTree(t, func(issues map[string]*record.Issue) {
		child := issues[ownerChild]
		child.Phase, child.Status, child.DispatchStatus = phase.Merging, "retro", "retro"
		delete(issues, ownerGrandchild)
	})
	rig.pullRequest(ownerChild, 42, record.PullRequestOpen)
	inTx(t, rig.pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.PutPullRequest(t.Context(), tx, record.PullRequest{State: record.PullRequestOpen, Issue: ownerChild, Repo: "acme/widgets",
			Number: 43, Branch: "fix/other", HeadSHA: "head-43", Failing: []string{}}); err != nil {
			t.Fatalf("put #43: %v", err)
		}
		if err := records.ReplacePullRequestLinks(t.Context(), tx, ownerChild,
			[]record.PullRequestLink{{Issue: ownerChild, Repo: "acme/widgets", Number: 43}}); err != nil {
			t.Fatalf("link #43 to %s: %v", ownerChild, err)
		}
	})
	rig.merge(ownerChild, 42)
	if got := issue(t, rig.pool, ownerChild); got.Phase != phase.Merging {
		t.Fatalf("premise: %s after the merge of #42 stands in %s, want merging while #43 holds its close", ownerChild, got.Phase)
	}
	return rig
}

// A session's todo on a child that Dispatch did not mark authorized starts nothing, and is told
// once to the architect of the child's parent, also where the same write takes away the link that
// held the child's merge, so the merge moves the child on to verifying: the workflow keeps the
// child's status over the todo after that move, and admission, which runs after it, drops such a
// todo by the same rule (intake.DispatchIssue.UnprovenChildTodo) where one reaches it. The
// workflow alone, admission alone and the two as the daemon applies a fact each leave the child
// at generation 1 with its status kept, the todo observed, and the one notice.
//
// The faults it catches: a workflow that returns on the merge's move before it judges the todo
// (no notice, the todo's sequence not taken, and admission then records the todo), and an
// admission that records the todo on a recorded child where no workflow kept the status first.
func TestAnUnprovenTodoThatMovesTheMergeIsDroppedAndTold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		workflow, admitted bool
	}{
		{name: "the workflow alone", workflow: true},
		{name: "admission alone", admitted: true},
		{name: "the workflow then admission, as the daemon applies it", workflow: true, admitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := heldInMergingByALink(t)
			before := issue(t, rig.pool, ownerChild)
			todo := intake.DispatchIssue{Key: ownerChild, ResolvedRepo: before.Repo, Seq: before.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo",
				Title: before.Title, Rank: before.Rank, Parent: ownerRoot, ActorSession: "ses-elsewhere", StatusChanged: true,
				Links: []intake.PullRequestLink{}, LinksKnown: true}
			var handlers []intake.Handler
			if tc.workflow {
				handlers = append(handlers, rig.engine)
			}
			if tc.admitted {
				handlers = append(handlers, rig.admission)
			}
			if result, err := applyRankedFact(t, t.Context(), rig.pool, "dispatch", "unproven-todo-unlinks-43", todo, handlers...); err != nil || result.Refusal != nil {
				t.Fatalf("apply the unproven todo: %+v, %v", result.Refusal, err)
			}

			got := issue(t, rig.pool, ownerChild)
			want := phase.Merging
			if tc.workflow {
				want = phase.Verifying
			}
			if got.Phase != want {
				t.Fatalf("premise: %s after the todo that took away #43 stands in %s, want %s", ownerChild, got.Phase, want)
			}
			if got.Status == "todo" || got.Generation != before.Generation || got.DispatchStatus != "todo" || got.LastDispatchSeq != todo.Seq {
				t.Fatalf("%s after the unproven todo = status %s, generation %d, Dispatch's %s at %d; want its own status kept at generation %d, "+
					"with Dispatch's todo observed at %d: the todo starts nothing", ownerChild, got.Status, got.Generation, got.DispatchStatus,
					got.LastDispatchSeq, before.Generation, todo.Seq)
			}
			if !tc.workflow && got.Status != before.Status {
				t.Fatalf("%s after the unproven todo stands at %s, want %s, the status it held", ownerChild, got.Status, before.Status)
			}
			architect, controller := unprovenTold(t, rig.pool)
			if len(architect[ownerRoot]) != 1 || len(architect) != 1 || len(controller) != 0 {
				t.Fatalf("the notices of the todo that started nothing = %q to architects and %q to the controller, want one on %s",
					architect, controller, ownerRoot)
			}
		})
	}
}
