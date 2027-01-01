package daemon

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (r listedProofRig) rereadOwed() int64 {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	return r.queue.retryReads[writeChild]
}

// TestAListingOfAnUnprovenTodoChildTakesOnlyATodoThatMayOutdateTheNoticeBeforeIt: writeChild is an
// unhanded child at todo of writeRoot's lingering tree, its record proving no move back to todo and
// holding no stop. Off the bus, a person moves it to done at its own 3, the stop of CAPTURE-860
// writes its notice at 5, a move back to todo comes at 6, and the Legion label at 7. The listing at
// 7 reads the log: the daemon's own todo at 6, with no person on the write, cannot outdate the notice
// at 5, so the listing re-admits nothing, keeps the cursor before the notice, and reads the issue
// again; the notice then holds the child. A person's todo at 6 may outdate it: the listing
// re-admits the child as an orphan at 6 and the notice at 5 holds nothing.
func TestAListingOfAnUnprovenTodoChildTakesOnlyATodoThatMayOutdateTheNoticeBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mover    dispatch.Actor
		readmits bool
	}{
		{name: "the daemon's todo at 6 with no person on the write", mover: dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}},
		{name: "a person's todo at 6", mover: listedProofPerson, readmits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 2,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			log := []json.RawMessage{
				listedProofMove(2, listedProofPerson, "todo", false),
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofNotice(5, 9),
				listedProofMove(6, tc.mover, "todo", false),
				listedProofMove(7, listedProofPerson, "todo", true, "labels"),
			}
			r := newListedProofRig(t, log, child, lingeringProofRoot())

			r.listing(7, true)
			got := r.child()
			if !tc.readmits {
				if got.Tree != writeRoot || got.Generation != child.Generation || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 ||
					got.TodoMoveSeq != 0 || got.LastDispatchSeq != child.LastDispatchSeq || got.MembersOwed || r.rereadOwed() != 7 {
					t.Fatalf("%s after the listing at 7 = tree %s, generation %d, re-admitted at generation %d, sequence %d, move %d, cursor %d, members owed %t, read again at %d; "+
						"want it left in tree %s at generation %d with no re-admission, its cursor at %d, and a read again at 7",
						writeChild, got.Tree, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.TodoMoveSeq, got.LastDispatchSeq, got.MembersOwed,
						r.rereadOwed(), writeRoot, child.Generation, child.LastDispatchSeq)
				}
				r.notice(5)
				if got := r.child(); got.StoppedBy != listedProofSource || got.Generation != child.Generation || got.ReadmittedSeq != 0 {
					t.Fatalf("%s after its notice at 5 = stopped by %q, generation %d, re-admitted at sequence %d; want held by %s at generation %d",
						writeChild, got.StoppedBy, got.Generation, got.ReadmittedSeq, listedProofSource, child.Generation)
				}
				return
			}
			if got.Tree != writeChild || got.Generation <= child.Generation || got.ReadmittedGeneration != got.Generation || got.ReadmittedSeq != 6 {
				t.Fatalf("%s after the listing at 7 = tree %s, generation %d, re-admitted at generation %d, sequence %d; want it re-admitted as an orphan at the person's todo at 6",
					writeChild, got.Tree, got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq)
			}
			readmitted := got
			r.notice(5)
			if got := r.child(); got.StoppedBy != "" || got.Generation != readmitted.Generation || got.ReadmittedSeq != 6 {
				t.Fatalf("%s after its notice at 5 = stopped by %q, generation %d, re-admitted at sequence %d; want the run the todo at 6 opened left as it stood",
					writeChild, got.StoppedBy, got.Generation, got.ReadmittedSeq)
			}
		})
	}
}
