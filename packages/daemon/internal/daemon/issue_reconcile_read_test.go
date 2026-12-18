package daemon

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// These are the reads the issue reconcile makes of a record the reading has run past: what the
// record takes from the row it read, and what it then fences. Each case keeps the events the read
// passed and hands them to the daemon afterwards, by a delivery or by the operator's replay of
// their give-up, and holds the record to the state Dispatch shows. Each has a control that runs
// the same event with no read before it, which moves the record, so a passing case is not a case
// that could not fail. The rig is the issue reconcile's own (issueReconcileRig).

// reconcileMerged is a third issue of the stand-in Dispatch, used by the merge-read case alone: a
// root at done, out of the workflow, whose request for new work waits for its merge read.
const reconcileMerged = "CAPTURE-962"

// mergedLink is the pull request a person links on reconcileMerged to end that wait.
const mergedLink = "https://github.com/acme/widgets/pull/7"

// giveUp records the give-up of event, a Dispatch event of the stand-in's log, at stream sequence
// seq on the Dispatch durable, as the intake records a message it gave up at its bound
// (record.Store.NoteFailure, then GiveUpIntakeMessage): the envelope Dispatch published, whole.
func (r *issueReconcileRig) giveUp(t *testing.T, event intake.DispatchIssue, seq uint64) record.IntakeFailure {
	t.Helper()
	id := 1000 + event.Seq
	r.client.mu.Lock()
	raw, found, err := storedEvent(r.client.logs[event.Key], event.Key, id)
	r.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the stand-in Dispatch stores no event %d of %s (%v), so there is nothing to give up", id, event.Key, err)
	}
	eventID := intake.DispatchEventID(id)
	envelope, err := json.Marshal(map[string]any{"event_id": eventID, "source": "dispatch", "source_event_id": strconv.FormatInt(id, 10), "topic": "issue",
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": event.Key + " issue updated", "payload": string(raw), "trace_id": eventID})
	if err != nil {
		t.Fatal(err)
	}
	message := record.IntakeMessage{Project: "CAPTURE", Consumer: "legion-go-CAPTURE-dispatch", Subject: "notifications.dispatch.issue." + event.Key + ".issue.updated",
		StreamSeq: seq, StoredAt: time.Now().Add(-3 * time.Hour).UTC(), Payload: envelope, EventSource: "dispatch", EventID: eventID}
	var given record.IntakeFailure
	records := record.NewStore()
	if err := store.Transact(t.Context(), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		noted, err := records.NoteFailure(ctx, tx, message, 21, "the handler failed", time.Now().Add(-2*time.Hour))
		if err != nil {
			return err
		}
		given, _, err = records.GiveUpIntakeMessage(ctx, tx, "CAPTURE", noted.ID, record.GiveUpBound, "the handler failed", time.Now().Add(-time.Hour))
		return err
	}); err != nil {
		t.Fatalf("give up event %d of %s: %v", id, event.Key, err)
	}
	return given
}

// replay replays the give-up given as `legion intake replay --give-up` does (intake.GiveUps.Replay,
// the daemon's own replay in daemon_api.go): the event read back from the stand-in Dispatch,
// prepared as the daemon prepares a delivered one, and applied with the rig's handler chain. A
// replay reports a message it could not apply inside its answer and not as an error
// (intake.ReplayFailed and ReplayNoFact, intake/replay.go:147-212), so this holds the answer to the
// one record applied: without that, a case after it would read a record the replay never touched.
func (r *issueReconcileRig) replay(t *testing.T, given record.IntakeFailure) intake.ReplayAnswer {
	t.Helper()
	spec := intake.ConsumerSpec{Project: "CAPTURE", Logger: r.w.log, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the give-up replay of the issue reconcile's tests"),
		PrepareRepository:        r.w.prepareRepository}
	giveUps, err := intake.NewGiveUps(intake.Records{Pool: r.w.pool, Spec: spec,
		Repositories: func() []ghrepo.Repository { return []ghrepo.Repository{ghrepo.MustParse("acme/widgets")} }}, r.w.handlers...)
	if err != nil {
		t.Fatalf("NewGiveUps: %v", err)
	}
	answer, err := giveUps.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil {
		t.Fatalf("replay give-up %d: %v", given.ID, err)
	}
	if len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
		t.Fatalf("the replay of give-up %d answered %+v, want the one record applied and none left", given.ID, answer)
	}
	return answer
}

// readRunning is the view of the running root, failing the test when nothing was read: an
// empty view (no record, or a rig that read no database) says nothing of the reconcile.
func readRunning(t *testing.T, what string, got reconcileView) reconcileView {
	t.Helper()
	if got.Phase == "" {
		t.Fatalf("nothing read of %s after %s: its record is missing, so this case decides nothing", reconcileRunning, what)
	}
	return got
}

// working holds the running root at work in implementing, with its in_progress and its slot.
func working(t *testing.T, what string, got reconcileView) {
	t.Helper()
	if got := readRunning(t, what, got); got.Phase != phase.Implementing || got.Status != "in_progress" || !got.Slot {
		t.Fatalf("%s after %s = %+v, want it at work in implementing with its slot", reconcileRunning, what, got)
	}
}

// atWork holds the running root at work in implementing, with its in_progress, Dispatch's
// in_progress recorded at sequence 3 and its slot: where a person's backlog and their move back,
// at sequences 2 and 3, leave it.
func atWork(t *testing.T, what string, got reconcileView) {
	t.Helper()
	working(t, what, got)
	if got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 3 {
		t.Fatalf("%s after %s = %+v, want Dispatch's in_progress recorded at 3", reconcileRunning, what, got)
	}
}

// stoppedRoot holds the running root stopped: out of implementing, at Dispatch's backlog. A root
// the backlog closed lingers, and a lingering root keeps its slot until its linger ends, so the
// slot says nothing here.
func stoppedRoot(t *testing.T, what string, got reconcileView) {
	t.Helper()
	if got := readRunning(t, what, got); got.Phase == phase.Implementing || got.DispatchStatus != "backlog" {
		t.Fatalf("%s after %s = %+v, want it stopped, out of implementing at Dispatch's backlog: the control cannot fail", reconcileRunning, what, got)
	}
}

// A person moves a running root to backlog and back to in_progress, and the intake gives up both
// events. The give-up's read finds the record level with Dispatch at sequence 3, and the record
// takes that sequence, so the later replay of the backlog's give-up (`legion intake replay`) is
// outdated and stops nothing. A record left at its old sequence lets the replay stop the root
// while Dispatch shows it in_progress. The control replays the backlog with no read before it,
// which stops the root, so the check can fail.
func TestAReplayOfAMoveALevelReadPassedStopsNothing(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	back := func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }

	stoppedRoot(t, "the control's replay of its backlog", eventPath(t, "the control, the replay with no read before it", reconcileRunning,
		func(t *testing.T, control *issueReconcileRig) {
			control.replay(t, control.giveUp(t, control.client.move(t, reconcileRunning, "status", backlog), 11))
		}))

	rig := newIssueReconcileRig(t)
	given := rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", backlog), 11)
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", back), 12)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	working(t, "the give-up's read", viewOf(t, rig.w.pool, reconcileRunning))

	rig.replay(t, given)
	atWork(t, "the replay of the backlog's give-up", viewOf(t, rig.w.pool, reconcileRunning))
	if lines := rig.repairsLogged(t); len(lines) != 0 {
		t.Fatalf("the read logged repairs %v, want none: the record was level with Dispatch", lines)
	}
	rig.client.assertNoWrite(t)
}

// A person moves a running root to backlog and back to in_progress, and a read of every issue
// (the consumer made past a gap) reads Dispatch's row before the stream holds either event. The
// read finds the record level with Dispatch at sequence 3, and the record takes that sequence, so
// the two events, delivered after it, are outdated and stop nothing. A record left at its old
// sequence lets the backlog stop the root and the move back start it again. The control delivers
// the backlog with no read before it, which stops the root, so the check can fail.
func TestAQueuedMoveALevelReadPassedStopsNothing(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	back := func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }

	stoppedRoot(t, "the control's backlog", eventPath(t, "the control, the backlog with no read before it", reconcileRunning,
		func(t *testing.T, control *issueReconcileRig) {
			control.deliver(t, "dispatch-1002", control.client.move(t, reconcileRunning, "status", backlog))
		}))

	rig := newIssueReconcileRig(t)
	toBacklog := rig.client.move(t, reconcileRunning, "status", backlog)
	moveBack := rig.client.move(t, reconcileRunning, "status", back)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	working(t, "the gap's read", viewOf(t, rig.w.pool, reconcileRunning))

	rig.deliver(t, "dispatch-1002", toBacklog)
	atWork(t, "the backlog delivered after the read", viewOf(t, rig.w.pool, reconcileRunning))
	rig.deliver(t, "dispatch-1003", moveBack)
	atWork(t, "the move back delivered after the read", viewOf(t, rig.w.pool, reconcileRunning))
	rig.client.assertNoWrite(t)
}

// A person renames a running root and moves it in the line, and the intake gives up both events.
// The give-up's read finds the record's status, label and parent level with Dispatch, and the record
// takes the row's title and rank at its sequence, as the listing applies them.
func TestALevelReadTakesTheRowsTitleAndRank(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" }), 11)
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "rank", func(summary *dispatch.IssueSummary) { summary.Rank = "Z" }), 12)

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})

	got := readIssue(t, rig.w.pool, reconcileRunning)
	if got == nil {
		t.Fatalf("nothing read of %s after the give-up's read: its record is missing, so this case decides nothing", reconcileRunning)
	}
	if got.Title != "renamed in Dispatch" || got.Rank != "Z" || got.LastDispatchSeq != 3 ||
		got.Phase != phase.Implementing || got.Status != "in_progress" || got.DispatchStatus != "in_progress" {
		t.Fatalf("%s after the give-up's read = %+v, want it at work in implementing with Dispatch's title %q and rank %q at sequence 3",
			reconcileRunning, got, "renamed in Dispatch", "Z")
	}
	if lines := rig.repairsLogged(t); len(lines) != 0 {
		t.Fatalf("the read logged repairs %v, want none: no status, label or parent changed", lines)
	}
}

// waitingRoot adds reconcileMerged to the rig: a root at done, out of the workflow, whose request
// for new work waits for its merge read (record.Store.QueueMergeRead, which the record reads as
// Issue.MergeReadWaits). A person ends such a wait by linking the merged pull request.
func waitingRoot(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: reconcileMerged, Tree: reconcileMerged, Project: "CAPTURE", Title: reconcileMerged,
		Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "C", HandedOver: true,
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		queued, err := record.NewStore().QueueMergeRead(ctx, tx, record.MergeRead{Issue: reconcileMerged, Generation: 1,
			Requester: record.RequesterPerson, Request: "new work"}, time.Now().Add(-time.Hour))
		if err == nil && !queued {
			t.Fatalf("%s already waits for a merge read, so this case decides nothing", reconcileMerged)
		}
		return err
	}); err != nil {
		t.Fatalf("queue the merge read of %s: %v", reconcileMerged, err)
	}
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: reconcileMerged, ResolvedRepo: "acme/widgets", Title: reconcileMerged,
		Status: "done", Rank: "C", HandedOver: true, LastSeq: 1})
}

// linkPullRequest is a person's link of url on key in the stand-in Dispatch: the issue's row shows
// the link from now on, and its log gains the edit's event, as moveBy's edits do.
func (d *droppingDispatch) linkPullRequest(t *testing.T, key, url string) intake.DispatchIssue {
	t.Helper()
	d.mu.Lock()
	if d.links == nil {
		d.links = map[string][]dispatch.IssueLink{}
	}
	d.links[key] = append(d.links[key], dispatch.IssueLink{URL: url})
	d.mu.Unlock()
	return d.move(t, key, "external_links", func(*dispatch.IssueSummary) {})
}

// linksOf is each pull request the record holds as key's link, by repository and number
// (record.Store.PullRequestSetsOf, which answers each pull request the issue links).
func linksOf(t *testing.T, rig *issueReconcileRig, key string) []workflow.PullRequestKey {
	t.Helper()
	var links []workflow.PullRequestKey
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		sets, err := record.NewStore().PullRequestSetsOf(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, row := range sets[key] {
			links = append(links, workflow.PullRequestKey{Repo: row.Repo, Number: row.Number})
		}
		return nil
	}); err != nil {
		t.Fatalf("read the links of %s: %v", key, err)
	}
	return links
}

// refreshesOf is how many reads of its links the standing merge read of key has been asked for
// (record.Store.RefreshMergeRead's count), and whether one stands at all.
func refreshesOf(t *testing.T, rig *issueReconcileRig, key string) (int, bool) {
	t.Helper()
	var refreshes int
	var stands bool
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		pending, err := record.NewStore().PendingMergeRead(ctx, tx, key)
		if err != nil || pending == nil {
			return err
		}
		stands, refreshes = true, pending.Read.Progress.Refreshes
		return nil
	}); err != nil {
		t.Fatalf("read the merge read of %s: %v", key, err)
	}
	return refreshes, stands
}

// A person links the merged pull request of a root at done whose request waits for its merge read,
// and the intake gives up that event. The give-up's read records the row's sequence, which fences
// the link event, so the read takes what that event carries past the fence: the row's links, and
// one read of them for the waiting request (workflow.Engine.TakeRead). The root is out of the
// workflow, which is where such a wait stands. The control delivers the link event with no read
// before it, which writes the same link, so the check can fail.
func TestAReadTakesTheLinksAndTheMergeReadOfARootAtDone(t *testing.T) {
	t.Parallel()
	want := []workflow.PullRequestKey{{Repo: "acme/widgets", Number: 7}}

	control := newIssueReconcileRig(t)
	waitingRoot(t, control)
	controlBefore, _ := refreshesOf(t, control, reconcileMerged)
	control.deliver(t, "dispatch-1002", control.client.linkPullRequest(t, reconcileMerged, mergedLink))
	if got := linksOf(t, control, reconcileMerged); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("the control's delivered link leaves %s with links %+v, want %+v: the control cannot fail", reconcileMerged, got, want)
	}
	if controlAfter, stands := refreshesOf(t, control, reconcileMerged); !stands || controlAfter <= controlBefore {
		t.Fatalf("the control's delivered link leaves the merge read of %s stands=%t at %d refreshes, want one more than %d: the control cannot fail",
			reconcileMerged, stands, controlAfter, controlBefore)
	}

	rig := newIssueReconcileRig(t)
	waitingRoot(t, rig)
	before, stands := refreshesOf(t, rig, reconcileMerged)
	if !stands {
		t.Fatalf("%s waits for no merge read before the read, so this case decides nothing", reconcileMerged)
	}
	rig.giveUp(t, rig.client.linkPullRequest(t, reconcileMerged, mergedLink), 11)

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileMerged})

	if got := linksOf(t, rig, reconcileMerged); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("%s after the give-up's read holds links %+v, want %+v: the read passed the person's link", reconcileMerged, got, want)
	}
	after, stands := refreshesOf(t, rig, reconcileMerged)
	if !stands || after <= before {
		t.Fatalf("the merge read of %s after the give-up's read stands=%t at %d refreshes, want it asked for one more than %d",
			reconcileMerged, stands, after, before)
	}
	got := readIssue(t, rig.w.pool, reconcileMerged)
	if got == nil || got.LastDispatchSeq != 2 {
		t.Fatalf("%s after the give-up's read = %+v, want the row's sequence 2 recorded", reconcileMerged, got)
	}
}

// A person links a pull request on an issue, and the intake loses that event: a give-up of the
// running root's link alone (its record level with the row), a give-up of the waiting root's link
// and its move to backlog (its record stale), and a consumer made past a gap that dropped the
// running root's link (a read of every issue, which lists summaries with no links and so reads the
// row of each record it has run past). In each, the read records the row's sequence, which fences
// the link event, so the read must take the row's links as the event would have. Each case's
// control delivers the same events with no read before them, which writes the same link, so the
// check can fail.
func TestAReadTakesTheLinksOfTheEventsItPassed(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	want := []workflow.PullRequestKey{{Repo: "acme/widgets", Number: 8}}
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	for _, c := range []struct {
		name  string
		key   string
		cause string
		moves func(*issueReconcileRig) []intake.DispatchIssue
	}{
		{name: "a level record's give-up", key: reconcileRunning, cause: issueReconcileOnGiveUp,
			moves: func(rig *issueReconcileRig) []intake.DispatchIssue {
				return []intake.DispatchIssue{rig.client.linkPullRequest(t, reconcileRunning, link)}
			}},
		{name: "a stale record's give-up", key: reconcileWaiting, cause: issueReconcileOnGiveUp,
			moves: func(rig *issueReconcileRig) []intake.DispatchIssue {
				return []intake.DispatchIssue{rig.client.linkPullRequest(t, reconcileWaiting, link),
					rig.client.move(t, reconcileWaiting, "status", backlog)}
			}},
		{name: "a level record past a gap", key: reconcileRunning, cause: issueReconcileOnGap,
			moves: func(rig *issueReconcileRig) []intake.DispatchIssue {
				return []intake.DispatchIssue{rig.client.linkPullRequest(t, reconcileRunning, link)}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			control := newIssueReconcileRig(t)
			for i, move := range c.moves(control) {
				control.deliver(t, "dispatch-"+strconv.Itoa(1002+i), move)
			}
			if got := linksOf(t, control, c.key); len(got) != 1 || got[0] != want[0] {
				t.Fatalf("the control's delivered events leave %s with links %+v, want %+v: the control cannot fail", c.key, got, want)
			}

			rig := newIssueReconcileRig(t)
			moves := c.moves(rig)
			var keys []string
			if c.cause == issueReconcileOnGiveUp {
				for i, move := range moves {
					rig.giveUp(t, move, uint64(11+i))
				}
				keys = []string{c.key}
			}
			rig.w.reconcileIssues(t.Context(), c.cause, keys)

			last := moves[len(moves)-1].Seq
			if got := readIssue(t, rig.w.pool, c.key); got == nil || got.LastDispatchSeq != last {
				t.Fatalf("%s after the read = %+v, want the row's sequence %d recorded", c.key, got, last)
			}
			if got := linksOf(t, rig, c.key); len(got) != 1 || got[0] != want[0] {
				t.Fatalf("%s after the read holds links %+v, want %+v: the read passed the person's link", c.key, got, want)
			}
		})
	}
}

// A record still behind the read takes nothing the read carries (workflow.Engine.TakeRead): that is
// a record admission held for the Dispatch consumer to catch up, and the events the stream holds
// for it apply after, each with the links as of its own sequence, so links taken from the later
// read would be set back by an older event. The read here is one sequence past the record; the
// control is the same read once the record stands at its sequence, which takes the link.
func TestARecordBehindItsReadTakesNoLinks(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/9"
	want := []workflow.PullRequestKey{{Repo: "acme/widgets", Number: 9}}
	rig := newIssueReconcileRig(t)
	read := rig.client.linkPullRequest(t, reconcileRunning, link)
	takeRead := func(what string) {
		t.Helper()
		if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
			return rig.w.engine.TakeRead(ctx, tx, read)
		}); err != nil {
			t.Fatalf("take %s: %v", what, err)
		}
	}

	takeRead("the read of a record behind it")
	if got := linksOf(t, rig, reconcileRunning); len(got) != 0 {
		t.Fatalf("%s at sequence 1 took links %+v from a read at sequence %d, want none", reconcileRunning, got, read.Seq)
	}

	if _, err := rig.w.pool.Exec(t.Context(), "update issues set last_dispatch_seq = $2 where key = $1", reconcileRunning, read.Seq); err != nil {
		t.Fatal(err)
	}
	takeRead("the read of a record at its sequence")
	if got := linksOf(t, rig, reconcileRunning); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("%s at sequence %d took links %+v from its read, want %+v: the control cannot fail", reconcileRunning, read.Seq, got, want)
	}
}
