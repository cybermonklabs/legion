package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAHeldChildOfALingeringTreeReentersOnItsOwnLaterTodo(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 2,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	log := []json.RawMessage{
		listedProofMove(2, listedProofPerson, "todo", false),
		listedProofMove(3, listedProofPerson, "todo", true),
		listedProofNotice(4, 9),
		listedProofMove(5, listedProofPerson, "todo", true, "title"),
		listedProofMove(6, listedProofPerson, "todo", true),
	}
	r := newListedProofRig(t, log, child, lingeringProofRoot())
	under := writeRoot
	r.w.dispatch.(listedProofLog).issues = map[string]dispatch.Issue{
		writeRoot: {Key: writeRoot, Project: "CAPTURE", ResolvedRepo: "acme/widgets", Title: writeRoot, Status: record.DoneStatus, Rank: "A",
			HandedOver: true, LastSeq: 1},
		writeChild: {Key: writeChild, Project: "CAPTURE", ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
			Parent: &under, HandedOver: true, LastSeq: 6},
	}
	r.mark(writeChild)
	before := r.child()
	if before.StoppedBy != listedProofSource {
		t.Fatalf("%s before the listing = stopped by %q, want held by %s", writeChild, before.StoppedBy, listedProofSource)
	}

	taken := func(seq int64) bool {
		var done bool
		if err := r.w.pool.QueryRow(t.Context(), `select exists (select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
			intake.DispatchEventID(1000+seq)).Scan(&done); err != nil {
			t.Fatalf("read the fence of the event at %d of %s: %v", seq, writeChild, err)
		}
		return done
	}
	r.listing(5, true)
	got := r.child()
	if got.StoppedBy != listedProofSource || got.StopSeq != 4 || got.Tree != writeRoot || got.Generation != before.Generation ||
		got.ReadmittedSeq != before.ReadmittedSeq || !taken(3) || !taken(4) {
		t.Fatalf("%s after one listing at 5 over its todo at 3 and its notice at 4 = tree %s, generation %d, stopped by %q at its own %d, re-admitted at %d, todo taken %t, notice taken %t; "+
			"want both taken in that order and it held by %s at its own 4, in tree %s at generation %d",
			writeChild, got.Tree, got.Generation, got.StoppedBy, got.StopSeq, got.ReadmittedSeq, taken(3), taken(4),
			listedProofSource, writeRoot, before.Generation)
	}

	r.listing(6, true)
	r.w.wakeIssueReconcile(writeChild)
	r.w.reconcileOwed(t.Context())
	if _, err := r.w.applyOwedAdmissionPass(t.Context(), "lingering-todo-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("the admission pass after the owed read of %s: %v", writeChild, err)
	}
	testwait.Eventually(t, "the issue worker runs what the owed read handed it", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
	got = r.child()
	if got.StoppedBy != "" || got.StopSeq != 0 || got.Tree != writeChild || got.Generation != before.Generation+1 || got.ReadmittedSeq != 6 {
		t.Fatalf("%s after the person's todo at 6 and the admission read it owes = tree %s, generation %d, stopped by %q at its own %d, re-admitted at %d, phase %q, todo move %d, cursor %d; "+
			"want the hold cleared and it re-admitted once, as an orphan, at its todo at 6",
			writeChild, got.Tree, got.Generation, got.StoppedBy, got.StopSeq, got.ReadmittedSeq, got.Phase, got.TodoMoveSeq, got.LastDispatchSeq)
	}
}
