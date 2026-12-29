package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r listedProofRig) retainedWork() admit.RetainedAdmissionWork {
	r.t.Helper()
	work, err := store.ReadOnly(r.t.Context(), r.w.pool, "read retained tree work", r.w.admission.RetainedWork)
	if err != nil {
		r.t.Fatalf("read the retained tree work: %v", err)
	}
	return work
}

func (r listedProofRig) listOnly(seq int64, handed bool, title string) {
	r.t.Helper()
	r.snaps.at(seq, handed)
	under := writeRoot
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: title, Status: "todo", Rank: "B",
		Parent: &under, HandedOver: handed, LastSeq: seq}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the listing of %s at %d: %v", writeChild, seq, err)
	}
}

func (r listedProofRig) settle() {
	r.t.Helper()
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "retained-same-status-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the owed admission pass: %v", err)
	}
}

func liveProofRoot() record.Issue {
	return record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

// TestASameStatusListingThatMovesAChildWaitsForTheExclusiveTreePass: writeChild stands at todo in
// writeRoot's tree; its log holds a person's done at 3 and todo at 5. A listing at 7 that proves the
// move at 5 and would re-enter the child, whose record proves no move, in its live tree, or re-admit
// it as an orphan of its lingering tree once newly handed over, its record holding the move at 2 of
// an earlier todo period, changes the child's tree or generation, so the listing queues it for the
// retained pass under the exclusive tree barrier and leaves the child as it stood; that pass makes
// the one transition at 5. A title-only listing changes neither and applies on the admission path at once.
func TestASameStatusListingThatMovesAChildWaitsForTheExclusiveTreePass(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	for _, tc := range []struct {
		name   string
		root   record.Issue
		child  record.Issue
		handed bool
		tree   string
	}{
		{name: "a stranded child of a live tree re-enters it on the move at 5", root: liveProofRoot(),
			child: record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 6,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
			tree: writeRoot},
		{name: "a newly handed child of a lingering tree is re-admitted as an orphan on the move at 5", root: lingeringProofRoot(),
			child: record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", TodoMoveSeq: 2, LastDispatchSeq: 2,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
			handed: true, tree: writeChild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := []json.RawMessage{
				listedProofMove(2, listedProofPerson, "todo", false),
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofMove(5, listedProofPerson, "todo", false),
				listedProofMove(7, listedProofPerson, "todo", tc.handed, "labels"),
			}
			r := newListedProofRig(t, log, tc.child, tc.root)
			r.listOnly(7, tc.handed, writeChild)
			got := r.child()
			if !r.retainedWork().Settle || got.Tree != writeRoot || got.Generation != tc.child.Generation || got.ReadmittedSeq != 0 ||
				got.LastDispatchSeq != tc.child.LastDispatchSeq || r.starts() != 0 || endSessionRows(t, r.w, writeChild) != 0 {
				t.Fatalf("%s after the listing at 7, the retained pass pending = retained work owed %t, tree %s, generation %d, re-admitted at %d, cursor %d, %d start rows, %d end_session rows; "+
					"want the listing queued for the retained pass and the child as it stood", writeChild, r.retainedWork().Settle, got.Tree, got.Generation,
					got.ReadmittedSeq, got.LastDispatchSeq, r.starts(), endSessionRows(t, r.w, writeChild))
			}
			r.settle()
			got = r.child()
			if got.Tree != tc.tree || got.Generation != tc.child.Generation+1 || got.ReadmittedSeq != 5 || got.TodoMoveSeq != 5 {
				t.Fatalf("%s after the retained pass = tree %s, generation %d, re-admitted at %d, move %d; want one transition into tree %s at generation %d on the move at 5",
					writeChild, got.Tree, got.Generation, got.ReadmittedSeq, got.TodoMoveSeq, tc.tree, tc.child.Generation+1)
			}
		})
	}
	t.Run("a title-only listing of a child in its live tree applies on the admission path", func(t *testing.T) {
		t.Parallel()
		child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Planning,
			Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", TodoMoveSeq: 2, LastDispatchSeq: 6,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		log := []json.RawMessage{listedProofMove(2, listedProofPerson, "todo", false), listedProofMove(7, listedProofPerson, "todo", false, "title")}
		r := newListedProofRig(t, log, child, liveProofRoot())
		r.listOnly(7, false, "a new title")
		got := r.child()
		if got.Title != "a new title" || got.LastDispatchSeq != 7 || got.Generation != child.Generation {
			t.Fatalf("%s after a title-only listing at 7 = title %q, cursor %d, generation %d; want the title and cursor applied at once at generation %d",
				writeChild, got.Title, got.LastDispatchSeq, got.Generation, child.Generation)
		}
	})
}

func TestAParentOnlyListingOfAQueuedRootOwesAnAdmissionPass(t *testing.T) {
	t.Parallel()
	queued := record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild, Phase: phase.Admitted,
		Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	log := []json.RawMessage{
		issueEvent(writeChild, 1, "issue.created", listedProofPerson, map[string]any{"key": writeChild, "title": writeChild,
			"status": "todo", "rank": "B", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets"}),
		listedProofMove(2, listedProofPerson, "todo", true, "parent"),
	}
	r := newListedProofRig(t, log, queued)
	parent := writeRoot
	r.w.dispatch.(*eventLogDispatch).issues = map[string]dispatch.Issue{
		writeRoot:  {Key: writeRoot, Title: writeRoot, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"},
		writeChild: {Key: writeChild, Title: writeChild, Status: "todo", Rank: "B", Parent: &parent, HandedOver: true, LastSeq: 2, ResolvedRepo: "acme/widgets"},
	}

	before, _, _ := r.w.admission.OwedPasses()
	r.listOnly(2, true, writeChild)
	owed, paid, _ := r.w.admission.OwedPasses()
	if owed <= before || owed <= paid {
		t.Fatalf("parent-only listing: owed %d -> %d, paid %d; want a new outstanding admission pass", before, owed, paid)
	}
	if got := r.child(); got.Tree != writeChild {
		t.Fatalf("tree before the owed pass = %s, want %s", got.Tree, writeChild)
	}

	r.settle()
	if got := r.child(); got.Tree != writeRoot || intake.ParentKey(got.Parent) != writeRoot {
		t.Fatalf("after the owed pass: tree %s, parent %s; want both %s", got.Tree, intake.ParentKey(got.Parent), writeRoot)
	}
}
