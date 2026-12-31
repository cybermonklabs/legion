package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const listedProofSource = "CAPTURE-860"

var listedProofPerson = dispatch.Actor{Kind: "user", ID: "a-person"}

type listedProofSnapshots struct {
	dispatch.TaskIssueClient
	mu       sync.Mutex
	snapshot dispatch.WorkflowSnapshot
	reads    map[string]int
	applied  map[string]int
}

func (s *listedProofSnapshots) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reads == nil {
		s.reads = make(map[string]int)
	}
	s.reads[issue]++
	return s.snapshot, nil
}

func (s *listedProofSnapshots) apply(_ context.Context, _ dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applied == nil {
		s.applied = make(map[string]int)
	}
	s.applied[hint.Issue+" "+hint.Kind]++
	return nil
}

func (s *listedProofSnapshots) counts(read, applied string) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[read], s.applied[applied]
}

func (s *listedProofSnapshots) at(seq int64, handed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.Revision, s.snapshot.Labeled = seq, handed
}

// listedProofLog is the rig's Dispatch, which also pages each issue's stored events: the issue worker
// reads the history between a record and the revision it takes.
type listedProofLog struct{ *eventLogDispatch }

func (d listedProofLog) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, d.logs[issue])
}

type listedProofRig struct {
	t     *testing.T
	w     *workflowRuntime
	queue *taskIssueQueue
	snaps *listedProofSnapshots
}

func newListedProofRig(t *testing.T, log []json.RawMessage, child record.Issue, roots ...record.Issue) listedProofRig {
	t.Helper()
	w, client, _ := writeBoard(t, "todo", child.LastDispatchSeq, log, nil)
	w.dispatch = listedProofLog{client}
	for _, root := range roots {
		putOutboxIssue(t, w.pool, w.records, root)
	}
	putOutboxIssue(t, w.pool, w.records, child)
	snaps := &listedProofSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: writeChild, Project: "CAPTURE", Open: true, Status: "todo",
		Revision: child.LastDispatchSeq, Labeled: child.HandedOver, Parent: &dispatch.WorkflowTaskReference{Issue: writeRoot, TaskKey: "default/child"}}}
	queue, err := newTaskIssueQueue(w, snaps, snaps.apply)
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ready := make(chan struct{})
	close(ready)
	queue.life, queue.ready, queue.lifecycleHandlers = life, ready, admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.taskIssues, w.life = queue, life
	return listedProofRig{t: t, w: w, queue: queue, snaps: snaps}
}

func lingeringProofRoot() record.Issue {
	until := time.Now().Add(time.Hour)
	return record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Done, Generation: 1,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "A", HandedOver: true, LastDispatchSeq: 1, LingerUntil: &until,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func listedProofMove(seq int64, actor dispatch.Actor, status string, handed bool, changed ...string) json.RawMessage {
	labels := []string{}
	if handed {
		labels = []string{dispatch.LegionLabel}
	}
	if len(changed) == 0 {
		changed = []string{"status"}
	}
	return nativeStatusMove(writeChild, seq, actor, status, map[string]any{"parent": writeRoot, "rank": "B", "labels": labels, "changed": changed})
}

func listedProofNotice(seq, bySeq int64) json.RawMessage {
	return issueEvent(writeChild, seq, intake.StopReachedEventType, listedProofPerson,
		map[string]any{"by": listedProofSource, "by_seq": bySeq, "cause": "backlog"})
}

func (r listedProofRig) notice(seq int64) {
	r.t.Helper()
	hint := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq}
	if err := r.queue.applyStopReached(r.t.Context(), hint, r.queue.work.dispatch.IssueEvent); err != nil {
		r.t.Fatalf("the notice at %d of the stop of %s that reached %s: %v", seq, listedProofSource, writeChild, err)
	}
}

func (r listedProofRig) listing(seq int64, handed bool) {
	r.t.Helper()
	r.snaps.at(seq, handed)
	under := writeRoot
	summary := dispatch.IssueSummary{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: "todo", Rank: "B",
		Parent: &under, HandedOver: handed, LastSeq: seq}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the listing of %s at %d: %v", writeChild, seq, err)
	}
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), "listed-proof-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the admission pass after the listing of %s at %d: %v", writeChild, seq, err)
	}
	testwait.Eventually(r.t, "the issue worker runs what the listing handed it", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r listedProofRig) child() record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, writeChild)
	if got == nil {
		r.t.Fatalf("%s has no record", writeChild)
	}
	return *got
}

func (r listedProofRig) mark(key string) {
	r.t.Helper()
	if _, err := r.w.pool.Exec(r.t.Context(), `update issues set stopped_by = $2 where key = $1`, key, listedProofSource); err != nil {
		r.t.Fatalf("seed the walk's mark of %s: %v", key, err)
	}
	if _, err := r.w.pool.Exec(r.t.Context(), `insert into issue_stops_seen (issue, by_key, by_seq, seen_at) values ($1, $2, 9, now())`,
		key, listedProofSource); err != nil {
		r.t.Fatalf("seed the receipt of the walk's mark of %s: %v", key, err)
	}
}

// TestALabelOnlyListingLeavesAHeldChildOfALingeringTreeAsItStood: writeChild is an unhanded child at
// todo of writeRoot's lingering tree, its run done, held by the stop of CAPTURE-860: from its own
// notice at 3, or by the custody walk's mark with that notice only in Dispatch's log. A listing at
// 4, where only the Legion label was added, must not re-admit it as an orphan: it keeps its tree,
// its generation, its hold, starts nothing, and leaves its record at 2, so the issue worker takes
// the notice at 3, and an edit at 3 stays for the issue worker to read. A person's todo at 5 clears
// the hold, and the next listing re-admits it as an orphan at that todo.
func TestALabelOnlyListingLeavesAHeldChildOfALingeringTreeAsItStood(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		walked bool
		third  json.RawMessage
		notice bool
		heldAt int64
	}{
		{name: "its notice at 3 delivered before the listing", third: listedProofNotice(3, 9), notice: true},
		{name: "the walk's mark, its notice at 3 only in Dispatch's log", walked: true, third: listedProofNotice(3, 9), notice: true},
		{name: "the walk's mark, a title edit at 3", walked: true, third: listedProofMove(3, listedProofPerson, "todo", false, "title"), heldAt: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := writeRoot
			child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
				Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", TodoMoveSeq: 2, LastDispatchSeq: 2,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
			if tc.walked {
				child.TodoMoveSeq = 0
			}
			log := []json.RawMessage{
				listedProofMove(2, listedProofPerson, "todo", false),
				tc.third,
				listedProofMove(4, listedProofPerson, "todo", true, "labels"),
				listedProofMove(5, listedProofPerson, "todo", true),
			}
			r := newListedProofRig(t, log, child, lingeringProofRoot())
			if tc.walked {
				r.mark(writeChild)
				if tc.heldAt > 0 {
					seedCatchUp(t, r.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
						_, err := records.HoldStopSeq(ctx, tx, writeChild, listedProofSource, tc.heldAt)
						return err
					})
				}
			} else {
				r.notice(3)
			}
			before := r.child()
			if before.StoppedBy != listedProofSource {
				t.Fatalf("%s before the listing = stopped by %q, want held by %s", writeChild, before.StoppedBy, listedProofSource)
			}

			r.listing(4, true)
			got := r.child()
			if got.Tree != writeRoot || got.Generation != before.Generation || got.StoppedBy != listedProofSource ||
				got.ReadmittedGeneration != before.ReadmittedGeneration || got.ReadmittedSeq != before.ReadmittedSeq ||
				got.HandoutSeq != before.HandoutSeq || got.MembersOwed || got.LastDispatchSeq != 2 {
				t.Fatalf("%s after a label-only listing at 4 = tree %s, generation %d, stopped by %q, re-admitted at generation %d, sequence %d, handout %d, members owed %t, cursor %d; "+
					"want it in tree %s at generation %d, held by %s, with no re-admission, no start, and its cursor at 2",
					writeChild, got.Tree, got.Generation, got.StoppedBy, got.ReadmittedGeneration, got.ReadmittedSeq, got.HandoutSeq, got.MembersOwed,
					got.LastDispatchSeq, writeRoot, before.Generation, listedProofSource)
			}
			if tc.notice {
				var taken bool
				if err := r.w.pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
					intake.DispatchEventID(1003)).Scan(&taken); err != nil {
					t.Fatalf("read whether the issue worker took the notice at 3 of %s: %v", writeChild, err)
				}
				if !taken {
					t.Fatalf("the notice at 3 of %s after the listing at 4 is not taken; want the issue worker to settle it under the same hold", writeChild)
				}
			}

			r.listing(5, true)
			got = r.child()
			if got.StoppedBy != "" || got.Tree != writeChild || got.Generation <= before.Generation || got.ReadmittedGeneration != got.Generation ||
				got.ReadmittedSeq != 5 {
				t.Fatalf("%s after the person's todo at 5 = tree %s, generation %d, stopped by %q, re-admitted at generation %d, sequence %d; "+
					"want the hold cleared and it re-admitted as an orphan at its todo at 5", writeChild, got.Tree, got.Generation, got.StoppedBy,
					got.ReadmittedGeneration, got.ReadmittedSeq)
			}
		})
	}
}

// TestASecondListingOfAHeldChildOffersTheIssueWorkerNoNoticeItTook: writeChild and its sibling
// CAPTURE-872 are held by the walk's mark of the stop of CAPTURE-860, and writeChild's notice at 3
// is only in Dispatch's log. The first listing at 4 hands that notice to the issue worker, which
// takes it. A received notice stops only its recipient, so the sibling, which takes the stop from its
// own notice, is not read. The second listing at 4 finds the notice taken: it offers the issue worker
// no notice and reads no other issue the stop holds.
func TestASecondListingOfAHeldChildOffersTheIssueWorkerNoNoticeItTook(t *testing.T) {
	t.Parallel()
	const sibling = "CAPTURE-872"
	parent := writeRoot
	held := func(key, rank string) record.Issue {
		return record.Issue{Key: key, Tree: writeRoot, Project: "CAPTURE", Title: key, Parent: &parent, Phase: phase.Done,
			Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: rank, LastDispatchSeq: 2,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	log := []json.RawMessage{
		listedProofMove(2, listedProofPerson, "todo", false),
		listedProofNotice(3, 9),
		listedProofMove(4, listedProofPerson, "todo", true, "labels"),
	}
	r := newListedProofRig(t, log, held(writeChild, "B"), lingeringProofRoot(), held(sibling, "C"))
	for _, key := range []string{writeChild, sibling} {
		r.mark(key)
	}
	notice := writeChild + " " + intake.StopReachedEventType

	r.listing(4, true)
	reads, offers := r.snaps.counts(sibling, notice)
	var taken bool
	if err := r.w.pool.QueryRow(t.Context(), `select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)`,
		intake.DispatchEventID(1003)).Scan(&taken); err != nil {
		t.Fatalf("read whether the issue worker took the notice at 3 of %s: %v", writeChild, err)
	}
	if offers == 0 || !taken || reads != 0 {
		t.Fatalf("after the first listing at 4, the issue worker ran %d notices of %s, took the notice at 3: %t, and read %s %d times; want the notice at 3 run and taken, and the sibling the stop holds not read",
			offers, writeChild, taken, sibling, reads)
	}

	r.listing(4, true)
	if again, more := r.snaps.counts(sibling, notice); again != 0 || more != offers {
		t.Fatalf("after the second listing at 4, the issue worker read %s %d times and ran %d notices of %s (%d before); want no notice offered again and the sibling the stop holds not read",
			sibling, again, more, writeChild, offers)
	}
	if got := r.child(); got.StoppedBy != listedProofSource || got.LastDispatchSeq != 2 || got.Generation != 2 {
		t.Fatalf("%s after the second listing at 4 = stopped by %q, cursor %d, generation %d; want it held by %s at generation 2 with its cursor at 2",
			writeChild, got.StoppedBy, got.LastDispatchSeq, got.Generation, listedProofSource)
	}
}

func TestAnOwedAdmissionPassReturnsTheParentOfAChildHeldInItsReadmittedRun(t *testing.T) {
	t.Parallel()
	parent := writeRoot
	done := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", LastDispatchSeq: 3,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	r := newListedProofRig(t, []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, false),
		issueEvent(writeChild, 4, "message.created", listedProofPerson, map[string]any{"body": "a note"}),
		listedProofMove(5, listedProofPerson, "todo", false),
		listedProofNotice(6, 9),
	}, done)
	r.listing(5, false)
	r.notice(6)
	held := r.child()
	if held.StoppedBy != listedProofSource || held.Generation != done.Generation+1 || held.ReadmittedSeq != 5 {
		t.Fatalf("%s after the listing at 5 and its notice at 6 = stopped by %q, generation %d, re-admitted at %d; want the run the move at 5 opened (generation %d) held by %s",
			writeChild, held.StoppedBy, held.Generation, held.ReadmittedSeq, done.Generation+1, listedProofSource)
	}
	if _, err := r.w.applyOwedAdmissionPass(t.Context(), "held-child-pass-"+time.Now().Format(time.RFC3339Nano), intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("the owed admission pass while %s is held in its readmitted run under %s: %v; want the pass to settle", writeChild, writeRoot, err)
	}
	if got := r.child(); got.StoppedBy != listedProofSource || got.Generation != held.Generation {
		t.Fatalf("%s after the owed admission pass = stopped by %q, generation %d; want it as it stood: held by %s at generation %d",
			writeChild, got.StoppedBy, got.Generation, listedProofSource, held.Generation)
	}
}
