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
	mu         sync.Mutex
	snapshot   dispatch.WorkflowSnapshot
	descendant dispatch.WorkflowSnapshot
	reads      map[string]int
	applied    map[string]int
}

func (s *listedProofSnapshots) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reads == nil {
		s.reads = make(map[string]int)
	}
	s.reads[issue]++
	if issue == s.descendant.Issue {
		return s.descendant, nil
	}
	return s.snapshot, nil
}

func (s *listedProofSnapshots) apply(_ context.Context, snapshot dispatch.WorkflowSnapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applied == nil {
		s.applied = make(map[string]int)
	}
	s.applied[snapshot.Issue]++
	return nil
}

func (s *listedProofSnapshots) counts(issue string) (reads, applied int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[issue], s.applied[issue]
}

func (s *listedProofSnapshots) at(seq int64, handed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snapshot.Revision, s.snapshot.Labeled = seq, handed
}

type listedProofBoard struct {
	*eventLogDispatch
}

func (b listedProofBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	if err := b.logErrs[issue]; err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(issue, after, b.logs[issue])
}

type listedProofRig struct {
	t     *testing.T
	w     *workflowRuntime
	queue *taskIssueQueue
	snaps *listedProofSnapshots
}

func newListedProofRig(t *testing.T, log []json.RawMessage, child record.Issue, roots ...record.Issue) listedProofRig {
	t.Helper()
	w, _, _ := writeBoard(t, "todo", child.LastDispatchSeq, log, nil)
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

func (r listedProofRig) serveNumberedHistory() {
	r.w.dispatch = listedProofBoard{r.w.dispatch.(*eventLogDispatch)}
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
			r.serveNumberedHistory()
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

// TestASecondListingOfAHeldChildOffersTheIssueWorkerNoNoticeItTook checks that the worker takes
// the listed child's stored stop once. The first listing wakes its unheld descendant for its own
// read. The second listing offers neither the taken notice nor another descendant read.
func TestASecondListingOfAHeldChildOffersTheIssueWorkerNoNoticeItTook(t *testing.T) {
	t.Parallel()
	const descendant = "CAPTURE-872"
	recordedChild := func(key, parent, rank string) record.Issue {
		return record.Issue{Key: key, Tree: writeRoot, Project: "CAPTURE", Title: key, Parent: &parent, Phase: phase.Done,
			Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: rank, LastDispatchSeq: 2,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	log := []json.RawMessage{
		listedProofMove(2, listedProofPerson, "todo", false),
		listedProofNotice(3, 9),
		listedProofMove(4, listedProofPerson, "todo", true, "labels"),
	}
	r := newListedProofRig(t, log, recordedChild(writeChild, writeRoot, "B"), lingeringProofRoot(), recordedChild(descendant, writeChild, "C"))
	r.serveNumberedHistory()
	r.snaps.descendant = dispatch.WorkflowSnapshot{Issue: descendant, Project: "CAPTURE", Open: true, Status: "todo",
		Revision: 2, Parent: &dispatch.WorkflowTaskReference{Issue: writeChild, TaskKey: "default/child"}}
	r.mark(writeChild)
	notice := &countedIssueEventBoard{Client: r.w.dispatch, event: intake.IssueHint{Issue: writeChild, Event: 1003}}
	r.w.dispatch = notice

	r.listing(4, true)
	wakes, descendantApplied := r.snaps.counts(descendant)
	_, childApplied := r.snaps.counts(writeChild)
	if wakes == 0 || notice.reads != 1 || childApplied != 1 || descendantApplied != 1 {
		t.Fatalf("first listing at 4 read %s %d times, looked up the notice at 3 %d times, and applied %d child and %d descendant snapshots, want a wake, one notice read, and one application for each issue",
			descendant, wakes, notice.reads, childApplied, descendantApplied)
	}

	r.listing(4, true)
	again, moreDescendant := r.snaps.counts(descendant)
	_, moreChild := r.snaps.counts(writeChild)
	if again != wakes || notice.reads != 1 || moreChild != childApplied || moreDescendant != descendantApplied {
		t.Fatalf("second listing at 4 read %s %d times (%d before), looked up the notice at 3 %d times (1 before), and applied %d child and %d descendant snapshots (1 each before), want no extra work",
			descendant, again, wakes, notice.reads, moreChild, moreDescendant)
	}
	if got := r.child(); got.StoppedBy != listedProofSource || got.LastDispatchSeq != 2 || got.Generation != 2 {
		t.Fatalf("%s after the second listing at 4 = stopped by %q, cursor %d, generation %d; want it held by %s at generation 2 with its cursor at 2",
			writeChild, got.StoppedBy, got.LastDispatchSeq, got.Generation, listedProofSource)
	}
}

func TestAStopNoticeLeavesAnIndependentRootAbleToReopenFromItsListing(t *testing.T) {
	t.Parallel()
	log := []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, false),
		issueEvent(writeChild, 4, "message.created", listedProofPerson, map[string]any{"body": "a note"}),
		listedProofMove(5, listedProofPerson, "todo", false),
		listedProofNotice(6, 9),
		listedProofMove(7, listedProofPerson, "todo", false, "title"),
	}
	child := closedWriteChild()
	child.Tree, child.DispatchStatus, child.LastDispatchSeq = writeChild, record.DoneStatus, 3
	child.ReadmittedSeq, child.ReadmittedGeneration = 2, child.Generation
	r := newListedProofRig(t, log, child)
	r.serveNumberedHistory()

	r.listing(7, false)
	id := intake.DispatchEventID(1006)
	taken, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	r.listing(7, false)
	afterSecond := r.child()
	for range 3 {
		r.listing(7, false)
	}
	reads, _ := r.snaps.counts(writeChild)
	if !taken[id] || afterSecond.Phase == phase.Done || reads < 1 || reads > 3 {
		t.Fatalf("%s took the stop on the first listing: %t, phase after the second listing: %s, snapshot reads after five listings: %d; want the notice taken, the issue reopened, and one to three reads",
			writeChild, taken[id], afterSecond.Phase, reads)
	}
}

func TestAStopNoticeInACycleOfStoredParentsDoesNotRereadItsRecipient(t *testing.T) {
	t.Parallel()
	log := []json.RawMessage{
		listedProofMove(3, listedProofPerson, record.DoneStatus, false),
		issueEvent(writeChild, 4, "message.created", listedProofPerson, map[string]any{"body": "a note"}),
		listedProofMove(5, listedProofPerson, "in_progress", false),
		listedProofNotice(6, 9),
	}
	child := closedWriteChild()
	child.DispatchStatus, child.LastDispatchSeq = record.DoneStatus, 3
	r := newListedProofRig(t, log, child)
	r.serveNumberedHistory()
	tag, err := r.w.pool.Exec(t.Context(), `update issues set parent = $2 where key = $1`, writeRoot, writeChild)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the parent cycle: updated %d rows, error %v", tag.RowsAffected(), err)
	}
	r.snaps.snapshot.Revision, r.snaps.snapshot.Status = 6, "in_progress"
	r.snaps.descendant = dispatch.WorkflowSnapshot{
		Issue: writeRoot, Project: "CAPTURE", Open: true, Status: "in_progress", Labeled: true, Revision: 1,
	}

	done := make(chan error, 1)
	hint := intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6}
	if !r.queue.offer(t.Context(), hint, func(err error) { done <- err }) {
		t.Fatal("the issue worker refused the notice at 6")
	}
	if err := testwait.Receive(t, "the issue worker to handle the notice at 6", done); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the worker to finish the wake or read the recipient again", func() bool {
		reads, _ := r.snaps.counts(writeChild)
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return reads > 1 || len(r.queue.issues) == 0
	})
	reads, _ := r.snaps.counts(writeChild)
	otherReads, _ := r.snaps.counts(writeRoot)
	if reads != 1 || otherReads != 1 {
		t.Fatalf("one notice read its recipient %s %d times and the other issue %s %d times; want one read each",
			writeChild, reads, writeRoot, otherReads)
	}
}
