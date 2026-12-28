package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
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

type listedProofGate struct {
	dispatch.Client
	event   int64
	once    sync.Once
	reached chan struct{}
	release chan struct{}
	failed  chan struct{}
}

func (g *listedProofGate) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	first := false
	if key == writeChild && id == g.event {
		g.once.Do(func() { first = true })
	}
	if !first {
		return g.Client.IssueEvent(ctx, key, id)
	}
	close(g.reached)
	defer close(g.failed)
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	return nil, false, errors.New("dispatch: the read of the event timed out")
}

func (g *listedProofGate) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := g.Client.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	page := dispatch.EventPage{Last: after}
	for _, raw := range events {
		var head struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return dispatch.EventPage{}, err
		}
		if head.Seq > after {
			page.Events, page.Last = append(page.Events, raw), head.Seq
		}
	}
	return page, nil
}

func requireNoticeRetriedByEvent(t *testing.T, r listedProofRig, child record.Issue, second bool) {
	t.Helper()
	gate := &listedProofGate{Client: r.w.dispatch, event: 1006, reached: make(chan struct{}), release: make(chan struct{}), failed: make(chan struct{})}
	r.w.dispatch = gate
	r.listOnly(7, false, writeChild)
	r.settle()
	select {
	case <-gate.reached:
	case <-time.After(30 * time.Second):
		t.Fatalf("the issue worker read no notice at 6 within 30s of the listing at 7 that proved the move at 5")
	}
	moved := r.child()
	if moved.ReadmittedSeq != 5 || moved.LastDispatchSeq != 5 || moved.StoppedBy != "" || moved.Generation <= child.Generation {
		t.Fatalf("%s while its notice at 6 is read = generation %d, re-admitted at %d, cursor %d, stopped by %q; want the run the move at 5 opened, at cursor 5",
			writeChild, moved.Generation, moved.ReadmittedSeq, moved.LastDispatchSeq, moved.StoppedBy)
	}
	if second {
		r.listOnly(7, false, writeChild)
		r.settle()
		select {
		case <-gate.failed:
			t.Fatalf("the second listing of %s at 7 waited for the issue worker's read of its notice at 6", writeChild)
		default:
		}
		if got := r.child(); got.LastDispatchSeq != 7 || got.StoppedBy != "" {
			t.Fatalf("%s after the second listing at 7 = cursor %d, stopped by %q; want the listing to write cursor 7 past the notice at 6 the issue worker still reads",
				writeChild, got.LastDispatchSeq, got.StoppedBy)
		}
	}
	close(gate.release)
	idle := func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	}
	testwait.Eventually(t, "the failed read of the notice at 6 owes the issue worker a retry", func() bool {
		return idle() && r.queue.owesRetry()
	})
	r.queue.retry(t.Context())
	testwait.Eventually(t, "the issue worker runs the retry", idle)
	got := r.child()
	var bySeq int64
	var taken bool
	if err := r.w.pool.QueryRow(t.Context(), `select coalesce((select by_seq from issue_stops_seen where issue = $1 and by_key = $2), 0),
		exists (select 1 from processed_events where source = 'dispatch' and event_id = $3)`,
		writeChild, listedProofSource, intake.DispatchEventID(1006)).Scan(&bySeq, &taken); err != nil {
		t.Fatalf("read the receipt and the fence of the notice at 6 of %s: %v", writeChild, err)
	}
	if got.StoppedBy != listedProofSource || bySeq != 9 || !taken || got.Generation != moved.Generation {
		t.Fatalf("%s after the retry = stopped by %q, receipt of %s at %d, notice at 6 taken %t, generation %d (%d after the move at 5); want the notice at 6 settled at its own event: held by %s, its receipt at 9, in the run the move at 5 opened",
			writeChild, got.StoppedBy, listedProofSource, bySeq, taken, got.Generation, moved.Generation, listedProofSource)
	}
	ends := endSessionRows(t, r.w, writeChild)
	r.notice(6)
	r.queue.retry(t.Context())
	testwait.Eventually(t, "the issue worker runs what the retry owes", idle)
	if again := r.child(); again.StoppedBy != listedProofSource || again.Generation != got.Generation || endSessionRows(t, r.w, writeChild) != ends || r.queue.owesRetry() {
		t.Fatalf("%s after its notice at 6 again and a retry = stopped by %q, generation %d, %d end_session rows (%d before), a retry owed %t; want it as it stood",
			writeChild, again.StoppedBy, again.Generation, endSessionRows(t, r.w, writeChild), ends, r.queue.owesRetry())
	}
}

// TestAListingLeavesAStopAfterTheMoveItProvesToTheIssueWorker: writeChild is a child of writeRoot
// the record holds done at its own 3. Off the bus, a person moves it back to todo at 5, the stop of
// CAPTURE-860 writes its notice on it at 6, and the person edits its title at 7. Whichever takes 7
// first, the listing or the issue worker, the listing's read of the log that proves the move at 5
// also finds the notice at 6: the move and the notice apply at their own events, so the child ends
// held by CAPTURE-860 with no start, and the notice delivered again changes nothing. With the notice
// at 4, before the move, the listing re-admits the child at 5 and the notice holds nothing. When the
// child re-enters its live tree at 5 and the issue worker's first read of the notice at 6 fails, the
// retry reads that notice again at its own event, also after a second listing at 7 has written the
// record's cursor past it: the child ends held by CAPTURE-860 with the notice's receipt, and the
// notice delivered again releases nothing.
func TestAListingLeavesAStopAfterTheMoveItProvesToTheIssueWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		notice        int64
		workerFirst   bool
		failRead      bool
		secondListing bool
	}{
		{name: "the listing takes the edit at 7 first, the notice at 6", notice: 6},
		{name: "the issue worker takes the edit at 7 first, the notice at 6", notice: 6, workerFirst: true},
		{name: "the listing takes the edit at 7 first, the notice at 4 before the move", notice: 4},
		{name: "the first read of the notice at 6 fails, a second listing at 7 meanwhile", notice: 6, failRead: true, secondListing: true},
		{name: "the first read of the notice at 6 fails, no second listing", notice: 6, failRead: true},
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
			var roots []record.Issue
			if tc.failRead {
				roots = append(roots, liveProofRoot())
			}
			r := newListedProofRig(t, log, child, roots...)
			if tc.failRead {
				requireNoticeRetriedByEvent(t, r, child, tc.secondListing)
				return
			}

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
