package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// listAt is one roster pass that lists writeChild under writeRoot at status and seq: the listing, the issue worker's
// reads it hands on, and the owed pass after it.
func (r listedProofRig) listAt(seq int64, status string, handed bool) error {
	r.t.Helper()
	r.snaps.mu.Lock()
	r.snaps.snapshot.Revision, r.snaps.snapshot.Status, r.snaps.snapshot.Open = seq, status, status != record.DoneStatus
	r.snaps.snapshot.Labeled = handed
	r.snaps.mu.Unlock()
	under := writeRoot
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: status, Rank: "B",
		Parent: &under, HandedOver: handed, LastSeq: seq}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the listing of %s at %d: %v", writeChild, seq, err)
	}
	testwait.Eventually(r.t, "the issue worker runs what the listing handed it", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
	_, err := r.w.applyOwedAdmissionPass(r.t.Context(), "done-child-todo-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()})
	return err
}

// TestADoneChildThatDispatchMovesBackToTodoIsAdmittedAgain: writeChild finished its run in writeRoot's tree, and
// Dispatch closed it at 2. A person moves it to backlog at 3 and to todo at 4. The roster pass that lists the todo
// queues the child for the retained pass, and the owed pass re-enters it in its tree on that move: one more generation,
// todo, re-admitted at 4 (INFRA-3570 R48 admits an eligible todo issue; R53 takes a status the daemon missed from
// current facts). Each owed pass succeeds.
func TestADoneChildThatDispatchMovesBackToTodoIsAdmittedAgain(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	done := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", TodoMoveSeq: 1, LastDispatchSeq: 2,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	log := []json.RawMessage{
		listedProofMove(1, listedProofPerson, "todo", false),
		listedProofMove(2, listedProofPerson, record.DoneStatus, false),
		listedProofMove(3, listedProofPerson, "backlog", false),
		listedProofMove(4, listedProofPerson, "todo", false),
	}
	for _, tc := range []struct {
		name string
		root record.Issue
	}{
		{name: "in its live tree", root: liveProofRoot()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newListedProofRig(t, log, done, tc.root)
			for _, step := range []struct {
				seq    int64
				status string
			}{{3, "backlog"}, {4, "todo"}} {
				err := r.listAt(step.seq, step.status, false)
				got := r.child()
				t.Logf("after the listing at %d (%s): err %v; tree %s, parent %v, generation %d, status %s, dispatch %s, phase %s, move %d, re-admitted %d, cursor %d, stopped by %q",
					step.seq, step.status, err, got.Tree, got.Parent, got.Generation, got.Status, got.DispatchStatus, got.Phase, got.TodoMoveSeq,
					got.ReadmittedSeq, got.LastDispatchSeq, got.StoppedBy)
				if err != nil {
					t.Fatalf("the owed pass after the listing at %d: %v\nlog:\n%s", step.seq, err, r.logs.String())
				}
			}
			got := r.child()
			if got.Generation != done.Generation+1 || got.Status != "todo" || got.TodoMoveSeq != 4 || got.ReadmittedSeq != 4 {
				t.Fatalf("%s after the listings at 3 and 4 = tree %s, generation %d, status %s, phase %s, move %d, re-admitted at %d; "+
					"want it admitted again at generation %d, todo, on the move at 4\nlog:\n%s", writeChild, got.Tree, got.Generation, got.Status,
					got.Phase, got.TodoMoveSeq, got.ReadmittedSeq, done.Generation+1, r.logs.String())
			}
		})
	}
}

// TestADoneRootThatDispatchMovesUnderALiveRootAndBackToTodoTakesTheMove: writeChild is a done root of its own tree,
// closed at 2. One change of Dispatch at 3 puts it under writeRoot, whose tree is live, and moves it to todo. The
// daemon missed the event, so the roster pass lists the move (INFRA-3570 R53: recovery takes current facts), and the
// listing waits for the owed pass as retained tree work. That pass applies the new parent: the engine notes a parent
// change only inside a fact (INFRA-9179: outside one, every owed pass failed on the same listing, 4,586 times in 90 s).
func TestADoneRootThatDispatchMovesUnderALiveRootAndBackToTodoTakesTheMove(t *testing.T) {
	t.Parallel()
	done := record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild, Phase: phase.Done, Generation: 2,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", HandedOver: true, TodoMoveSeq: 1, LastDispatchSeq: 2,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	own := map[string]any{"rank": "B", "changed": []string{"status"}}
	log := []json.RawMessage{
		nativeStatusMove(writeChild, 1, listedProofPerson, "todo", own),
		nativeStatusMove(writeChild, 2, listedProofPerson, record.DoneStatus, own),
		listedProofMove(3, listedProofPerson, "todo", true, "status", "parent"),
	}
	r := newListedProofRig(t, log, done, liveProofRoot())
	// Dispatch's row of writeRoot, which the listing's preparation reads to walk the moved issue's new ancestry.
	client := r.w.dispatch.(listedProofLog).eventLogDispatch
	client.issues = map[string]dispatch.Issue{writeRoot: {Key: writeRoot, Project: "CAPTURE", Title: writeRoot, Status: "in_progress",
		Rank: "A", Labels: []string{dispatch.LegionLabel}, HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/widgets"}}
	err := r.listAt(3, "todo", true)
	got := r.child()
	parent := "<none>"
	if got.Parent != nil {
		parent = *got.Parent
	}
	t.Logf("after the listing at 3: err %v; tree %s, parent %s, generation %d, status %s, dispatch %s, phase %s, move %d, re-admitted %d, cursor %d",
		err, got.Tree, parent, got.Generation, got.Status, got.DispatchStatus, got.Phase, got.TodoMoveSeq, got.ReadmittedSeq, got.LastDispatchSeq)
	if err != nil {
		t.Fatalf("the owed pass after the listing at 3: %v\nlog:\n%s", err, r.logs.String())
	}
	if parent != writeRoot || got.Status != "todo" || got.LastDispatchSeq != 3 {
		t.Fatalf("%s after the listing at 3 = parent %s, status %s, cursor %d; want the move at 3 taken: parent %s, todo, cursor 3\nlog:\n%s",
			writeChild, parent, got.Status, got.LastDispatchSeq, writeRoot, r.logs.String())
	}
}
