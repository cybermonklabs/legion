package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r listedProofRig) edit(seq int64) {
	r.t.Helper()
	r.snaps.at(seq, false)
	if !r.queue.offer(r.t.Context(), intake.IssueHint{Issue: writeChild, Kind: "issue.updated", Event: 1000 + seq, Revision: seq}, nil) {
		r.t.Fatalf("the issue worker took no hint of the edit of %s at %d", writeChild, seq)
	}
	testwait.Eventually(r.t, "the issue worker runs the edit", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r listedProofRig) starts() int {
	r.t.Helper()
	var n int
	if err := r.w.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		writeChild).Scan(&n); err != nil {
		r.t.Fatalf("count the start rows of %s: %v", writeChild, err)
	}
	return n
}

// TestAListingLeavesAStopAfterTheMoveItProvesToTheIssueWorker: writeChild is a child of writeRoot
// the record holds done at its own 3. Off the bus, a person moves it back to todo at 5, the stop of
// CAPTURE-860 writes its notice on it at 6, and the person edits its title at 7. Whichever takes 7
// first, the listing or the issue worker, the listing's read of the log that proves the move at 5
// also finds the notice at 6: the move and the notice apply at their own events, so the child ends
// held by CAPTURE-860 with no start, and the notice delivered again changes nothing. With the notice
// at 4, before the move, the listing re-admits the child at 5 and the notice holds nothing.
func TestAListingLeavesAStopAfterTheMoveItProvesToTheIssueWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		notice      int64
		workerFirst bool
	}{
		{name: "the listing takes the edit at 7 first, the notice at 6", notice: 6},
		{name: "the issue worker takes the edit at 7 first, the notice at 6", notice: 6, workerFirst: true},
		{name: "the listing takes the edit at 7 first, the notice at 4 before the move", notice: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			log := []json.RawMessage{
				listedProofMove(3, listedProofPerson, record.DoneStatus, false),
				listedProofMove(5, listedProofPerson, "todo", false),
				listedProofMove(7, listedProofPerson, "todo", false, "title"),
			}
			at := 2
			if tc.notice < 5 {
				at = 1
			}
			log = slices.Insert(log, at, listedProofNotice(tc.notice, 9))
			r := newListedProofRig(t, log, child)

			if tc.workerFirst {
				r.edit(7)
			}
			r.listing(7, false)
			if tc.notice > 5 {
				testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the issue worker takes the notice at 6 the listing found after the move at 5", func() bool {
					return r.child().StoppedBy == listedProofSource
				})
				got := r.child()
				if got.ReadmittedSeq != 5 || got.Generation <= child.Generation || r.starts() != 0 {
					t.Fatalf("%s after the listing at 7 = generation %d, re-admitted at sequence %d, %d start rows, stopped by %q; want the run the move at 5 opened, held by %s with no start",
						writeChild, got.Generation, got.ReadmittedSeq, r.starts(), got.StoppedBy, listedProofSource)
				}
				ends := endSessionRows(t, r.w, writeChild)
				r.notice(6)
				if again := r.child(); again.StoppedBy != listedProofSource || again.Generation != got.Generation || endSessionRows(t, r.w, writeChild) != ends {
					t.Fatalf("%s after its notice at 6 again = stopped by %q, generation %d, %d end_session rows (%d before); want it as it stood",
						writeChild, again.StoppedBy, again.Generation, endSessionRows(t, r.w, writeChild), ends)
				}
				return
			}
			got := r.child()
			if got.StoppedBy != "" || got.ReadmittedSeq != 5 || got.Generation <= child.Generation {
				t.Fatalf("%s after the listing at 7 = generation %d, re-admitted at sequence %d, stopped by %q; want a new run re-admitted at the move at 5",
					writeChild, got.Generation, got.ReadmittedSeq, got.StoppedBy)
			}
			ends := endSessionRows(t, r.w, writeChild)
			r.notice(4)
			if again := r.child(); again.StoppedBy != "" || again.Generation != got.Generation || endSessionRows(t, r.w, writeChild) != ends {
				t.Fatalf("%s after its notice at 4 = stopped by %q, generation %d, %d end_session rows (%d before); want the run the move at 5 opened left as it stood",
					writeChild, again.StoppedBy, again.Generation, endSessionRows(t, r.w, writeChild), ends)
			}
		})
	}
}
