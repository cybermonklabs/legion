package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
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

// levelServerErrorLine is the Warn line of the issue reconcile's listing that leaves a level issue
// out of admission because Dispatch answered the read of its event log with a 5xx
// (listedWriteLeftOut).
const levelServerErrorLine = "workflow: the issue reconcile leaves out of admission a level issue whose Dispatch event log read Dispatch answered with a server error"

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

// replayOf replays the give-up given as `legion intake replay --give-up` does (intake.GiveUps.Replay,
// built as the daemon builds it in daemon_api.go, admission's HoldsIssue among it): the event read
// back from the stand-in Dispatch, prepared as the daemon prepares a delivered one, and applied with
// the rig's handler chain. held false leaves the hold out, as the Go before this change did. A
// replay reports a message it could not apply inside its answer and not as an error
// (intake.ReplayFailed and ReplayNoFact), so the answer is the caller's to hold.
func (r *issueReconcileRig) replayOf(t *testing.T, given record.IntakeFailure, held bool) intake.ReplayAnswer {
	t.Helper()
	spec := intake.ConsumerSpec{Project: "CAPTURE", Logger: r.w.log, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the give-up replay of the issue reconcile's tests"),
		PrepareRepository:        r.w.prepareRepository}
	records := intake.Records{Pool: r.w.pool, Spec: spec,
		Repositories: func() []ghrepo.Repository { return []ghrepo.Repository{ghrepo.MustParse("acme/widgets")} }}
	if held {
		records.Held = r.w.admission.HoldsIssue
	}
	giveUps, err := intake.NewGiveUps(records, r.w.handlers...)
	if err != nil {
		t.Fatalf("NewGiveUps: %v", err)
	}
	answer, err := giveUps.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil {
		t.Fatalf("replay give-up %d: %v", given.ID, err)
	}
	if len(answer.Replayed) != 1 {
		t.Fatalf("the replay of give-up %d answered %+v, want the one record replayed", given.ID, answer)
	}
	return answer
}

// replay is replayOf with the hold the daemon wires in, held to the one record applied and none
// left: without that, a case after it would read a record the replay never touched.
func (r *issueReconcileRig) replay(t *testing.T, given record.IntakeFailure) intake.ReplayAnswer {
	t.Helper()
	answer := r.replayOf(t, given, true)
	if answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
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

// stoppedRoot holds the running root stopped: at Dispatch's backlog, its stop recorded
// (record.Issue.BacklogAt) and its one backlog stop queued. A backlog stops the root and keeps its
// step and slot until that stop runs (R36 of dispatch://INFRA-3570/spec), so neither says anything
// here.
func stoppedRoot(t *testing.T, what string, got reconcileView) {
	t.Helper()
	if got := readRunning(t, what, got); got.DispatchStatus != "backlog" || !got.Parked || got.BacklogStops != 1 {
		t.Fatalf("%s after %s = %+v, want it stopped at Dispatch's backlog with its one backlog stop queued: the control cannot fail", reconcileRunning, what, got)
	}
}

// leaveUnread puts one event of another issue on the Dispatch consumer's subjects that no consumer
// reads, so the consumer stands behind the stream's target and admission holds every summary it
// may hold (admit's applySummary with hold set).
func (r *issueReconcileRig) leaveUnread(t *testing.T) {
	t.Helper()
	if _, err := r.stream.Publish(t.Context(), "notifications.dispatch.issue.CAPTURE-999.issue.updated",
		[]byte(`{"seq":1,"type":"issue.updated","payload":{"status":"todo"}}`)); err != nil {
		t.Fatalf("publish the unread event: %v", err)
	}
}

// A person moves a running root to backlog and back to in_progress, and the intake gives up both
// events. The give-up's read finds the record level with Dispatch at sequence 3, and the record
// takes that sequence at once, whether the Dispatch consumer has caught up with its stream or not
// (admit's summaryLevel), so the later replay of the backlog's give-up (`legion intake replay`) is
// outdated and stops nothing. A record left at its old sequence, by a read that wrote nothing or
// by a hold, lets the replay stop the root while Dispatch shows it in_progress. With the consumer
// behind, admission still holds the level key for what waits on the consumer, and the daemon's
// replay would wait for the release (TestAReplayWaitsForTheReleaseOfAHeldRow); the replay here
// has no hold wired in, so it reaches the fence itself. The control replays the backlog with no
// read before it, which stops the root, so the check can fail.
func TestAReplayOfAMoveALevelReadPassedStopsNothing(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	back := func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }

	stoppedRoot(t, "the control's replay of its backlog", eventPath(t, "the control, the replay with no read before it", reconcileRunning,
		func(t *testing.T, control *issueReconcileRig) {
			control.replay(t, control.giveUp(t, control.client.move(t, reconcileRunning, "status", backlog), 11))
		}))

	for _, behind := range []bool{false, true} {
		name := "the consumer caught up"
		if behind {
			name = "the consumer behind its stream"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			given := rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", backlog), 11)
			rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", back), 12)
			if behind {
				rig.leaveUnread(t)
			}
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			atWork(t, "the give-up's read", viewOf(t, rig.w.pool, reconcileRunning))

			if answer := rig.replayOf(t, given, false); answer.Replayed[0].Outcome != intake.ReplayApplied {
				t.Fatalf("the replay of the backlog's give-up answered %+v, want it applied", answer)
			}
			atWork(t, "the replay of the backlog's give-up", viewOf(t, rig.w.pool, reconcileRunning))
			if lines := rig.repairsLogged(t); len(lines) != 0 {
				t.Fatalf("the read logged repairs %v, want none: the record was level with Dispatch", lines)
			}
			rig.client.assertNoWrite(t)
		})
	}
}

// release lets admission apply what it holds, as the Dispatch consumer's catching up does: the
// position fact the consume loop applies once the consumer has reached the stream's target, then
// the passes it owes.
func (r *issueReconcileRig) release(t *testing.T) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), r.w.pool, "dispatch", "reconcile-release",
		intake.DispatchConsumerPosition{AckFloorStream: 1 << 40, Idle: true}, r.w.handlers...); err != nil {
		t.Fatalf("release the hold: %v", err)
	}
	settleOwedPasses(t, r.w.pool, r.w.handlers...)
}

// heldDone is the board of the held-row replay: a person closes the running root (done, sequence
// 2) and moves it back to todo (sequence 3), the intake gives up both events, and the give-up's
// read finds the row todo at 3 while the Dispatch consumer is behind its stream, so admission holds
// that row, which moves the record (TestALostTodoOnARunningRootIsRecordedOnceWithItsStatusKept
// says what it does at the release). It answers the done's give-up.
func heldDone(t *testing.T, rig *issueReconcileRig) record.IntakeFailure {
	t.Helper()
	done := rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus }), 11)
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" }), 12)
	rig.leaveUnread(t)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	if !rig.w.admission.HoldsIssue(reconcileRunning) {
		t.Fatalf("admission holds no row of %s after the give-up's read, so this case decides nothing", reconcileRunning)
	}
	working(t, "the give-up's read", viewOf(t, rig.w.pool, reconcileRunning))
	return done
}

// A replay of a given-up event of an issue admission holds a newer row of waits for the release:
// the replay answers failed with the reason (intake.ReplayHeldError) and leaves the give-up open,
// so the done Dispatch already superseded closes nothing; the release records the todo with the
// root's status kept; and a replay of the done after the release is fenced by the row's sequence.
// The control replays the done during the hold with no hold wired in, as the Go did before, and the
// done closes the running root, so the check can fail.
func TestAReplayWaitsForTheReleaseOfAHeldRow(t *testing.T) {
	t.Parallel()
	t.Run("the control, the replay during the hold with no hold wired in", func(t *testing.T) {
		control := newIssueReconcileRig(t)
		done := heldDone(t, control)
		if answer := control.replayOf(t, done, false); answer.Replayed[0].Outcome != intake.ReplayApplied {
			t.Fatalf("the control's replay of the done answered %+v, want it applied", answer)
		}
		if got := viewOf(t, control.w.pool, reconcileRunning); got.Phase == phase.Implementing {
			t.Fatalf("%s after the control's replay of the done = %+v, want it closed: the control cannot fail", reconcileRunning, got)
		}
	})

	rig := newIssueReconcileRig(t)
	done := heldDone(t, rig)
	answer := rig.replayOf(t, done, true)
	if got := answer.Replayed[0]; got.Outcome != intake.ReplayFailed || answer.Remaining != 1 ||
		!strings.Contains(got.Error, (&intake.ReplayHeldError{Issue: reconcileRunning}).Error()) {
		t.Fatalf("the replay of the done during the hold answered %+v, want it failed on the hold of %s with the give-up left open", answer, reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.Phase != phase.Implementing || got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 1 || !got.Slot {
		t.Fatalf("%s after the replay during the hold = %+v, want it at work as it stood", reconcileRunning, got)
	}

	rig.release(t)
	kept := func(what string) {
		t.Helper()
		if got := viewOf(t, rig.w.pool, reconcileRunning); got.Phase != phase.Implementing || got.Status != "in_progress" ||
			got.DispatchStatus != "todo" || got.LastDispatchSeq != 3 || !got.Slot {
			t.Fatalf("%s after %s = %+v, want it at work with Dispatch's todo recorded at 3 and its status kept", reconcileRunning, what, got)
		}
	}
	kept("the release")
	rig.replay(t, done)
	kept("the replay of the done after the release")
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

// A record level at the pass's first read that an event makes stale before the listing's
// transaction (the queued backlog delivered while the listing reads the issue's log) is repaired by
// that transaction, which moves it to the row's in_progress at 3; the repair is logged and counted,
// since the repairs are what the transaction changed, whatever the earlier reads found. The control
// is the same pass with no event delivered meanwhile, which finds the record level and logs no
// repair, so the check can fail.
func TestARecordMadeStaleDuringTheListingIsRepairedWithItsLine(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	back := func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }

	t.Run("the control, with no event delivered during the pass", func(t *testing.T) {
		control := newIssueReconcileRig(t)
		control.client.move(t, reconcileRunning, "status", backlog)
		control.client.move(t, reconcileRunning, "status", back)
		control.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		atWork(t, "the control's pass", viewOf(t, control.w.pool, reconcileRunning))
		if lines := control.repairsLogged(t); len(lines) != 0 {
			t.Fatalf("the control's pass over a level record logged repairs %v, want none: the control cannot fail", lines)
		}
	})

	rig := newIssueReconcileRig(t)
	toBacklog := rig.client.move(t, reconcileRunning, "status", backlog)
	rig.client.move(t, reconcileRunning, "status", back)
	delivered := false
	rig.client.onLog = func(key string) {
		if key == reconcileRunning {
			rig.deliver(t, "dispatch-1002", toBacklog)
			delivered = true
		}
	}
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	if !delivered {
		t.Fatalf("the pass read no event log of %s, so no backlog was delivered during it and this case decides nothing", reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 3 {
		t.Fatalf("%s after the pass = %+v, want Dispatch's in_progress recorded at 3", reconcileRunning, got)
	}
	rig.assertRepaired(t, reconcileRunning, "status", "backlog", "in_progress")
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
// (record.Store.PullRequestLinksOf, the links table, whatever pull requests the daemon has read).
func linksOf(t *testing.T, rig *issueReconcileRig, key string) []workflow.PullRequestKey {
	t.Helper()
	var links []workflow.PullRequestKey
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().PullRequestLinksOf(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, row := range rows {
			links = append(links, workflow.PullRequestKey{Repo: row.Repo, Number: row.Number})
		}
		return nil
	}); err != nil {
		t.Fatalf("read the links of %s: %v", key, err)
	}
	return links
}

// linked holds key's links to want alone, the one pull request a person linked.
func linked(t *testing.T, rig *issueReconcileRig, key, what string, want workflow.PullRequestKey) {
	t.Helper()
	if got := linksOf(t, rig, key); len(got) != 1 || got[0] != want {
		t.Fatalf("%s after %s holds links %+v (record at sequence %d), want %+v", key, what, got, viewOf(t, rig.w.pool, key).LastDispatchSeq, want)
	}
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
// one read of them for the waiting request (workflow.Engine.TakeRead), and the replay of the link's
// give-up then finds it outdated. The root is out of the workflow, which is where such a wait
// stands. The control replays the link's give-up with no read before it, which writes the link and
// asks the read, so the check can fail.
func TestAReadTakesTheLinksAndTheMergeReadOfARootAtDone(t *testing.T) {
	t.Parallel()
	want := workflow.PullRequestKey{Repo: "acme/widgets", Number: 7}

	t.Run("the control, the link's replay with no read before it", func(t *testing.T) {
		control := newIssueReconcileRig(t)
		waitingRoot(t, control)
		controlBefore, _ := refreshesOf(t, control, reconcileMerged)
		control.replay(t, control.giveUp(t, control.client.linkPullRequest(t, reconcileMerged, mergedLink), 11))
		linked(t, control, reconcileMerged, "the control's replay of the link", want)
		if controlAfter, stands := refreshesOf(t, control, reconcileMerged); !stands || controlAfter <= controlBefore {
			t.Fatalf("the control's replay of the link leaves the merge read of %s stands=%t at %d refreshes, want one more than %d: the control cannot fail",
				reconcileMerged, stands, controlAfter, controlBefore)
		}
	})

	rig := newIssueReconcileRig(t)
	waitingRoot(t, rig)
	before, stands := refreshesOf(t, rig, reconcileMerged)
	if !stands {
		t.Fatalf("%s waits for no merge read before the read, so this case decides nothing", reconcileMerged)
	}
	given := rig.giveUp(t, rig.client.linkPullRequest(t, reconcileMerged, mergedLink), 11)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileMerged})
	rig.replay(t, given)

	linked(t, rig, reconcileMerged, "the give-up's read and the link's replay", want)
	after, stands := refreshesOf(t, rig, reconcileMerged)
	if !stands || after <= before {
		t.Fatalf("the merge read of %s after the give-up's read stands=%t at %d refreshes, want it asked for one more than %d",
			reconcileMerged, stands, after, before)
	}
	if got := readIssue(t, rig.w.pool, reconcileMerged); got == nil || got.LastDispatchSeq != 2 {
		t.Fatalf("%s after the give-up's read = %+v, want the row's sequence 2 recorded", reconcileMerged, got)
	}
}

// The boot's listing carries no links, so a summary it leaves level is held unapplied while the
// Dispatch consumer is behind its stream, and the record keeps its old sequence: the link event the
// stream still holds then applies with its links. Were such a summary applied at once, as the issue
// reconcile's own reads are, the record would stand at the listing's sequence and fence that event,
// and the link and the read its waiting merge request asks for would both be lost. The control
// delivers the same event with no boot listing before it, which writes the link, so the check can
// fail.
func TestABootListingHoldsALevelSummaryUntilItsLinkArrives(t *testing.T) {
	t.Parallel()
	want := workflow.PullRequestKey{Repo: "acme/widgets", Number: 7}

	t.Run("the control, the link delivered with no boot listing before it", func(t *testing.T) {
		control := newIssueReconcileRig(t)
		waitingRoot(t, control)
		control.deliver(t, "dispatch-1002", control.client.linkPullRequest(t, reconcileMerged, mergedLink))
		linked(t, control, reconcileMerged, "the control's delivered link", want)
	})

	rig := newIssueReconcileRig(t)
	waitingRoot(t, rig)
	before, stands := refreshesOf(t, rig, reconcileMerged)
	if !stands {
		t.Fatalf("%s waits for no merge read before the boot, so this case decides nothing", reconcileMerged)
	}
	link := rig.client.linkPullRequest(t, reconcileMerged, mergedLink)
	rig.leaveUnread(t)
	if err := rig.w.reconcile(t.Context()); err != nil {
		t.Fatalf("the boot's listing: %v", err)
	}
	if !rig.w.admission.HoldsIssue(reconcileMerged) {
		t.Fatalf("the boot's listing holds no %s, so this case decides nothing: its summary must wait for the consumer", reconcileMerged)
	}
	if got := readIssue(t, rig.w.pool, reconcileMerged); got == nil || got.LastDispatchSeq != 1 {
		t.Fatalf("%s after the boot's listing = %+v, want its record at sequence 1: a held summary of a listing with no links applies nothing", reconcileMerged, got)
	}

	rig.deliver(t, "dispatch-1002", link)
	linked(t, rig, reconcileMerged, "the boot's listing and the delivered link", want)
	if after, stands := refreshesOf(t, rig, reconcileMerged); !stands || after <= before {
		t.Fatalf("the merge read of %s after the delivered link stands=%t at %d refreshes, want one more than %d", reconcileMerged, stands, after, before)
	}
}

// A gap's pass reads the row of every record its listing has run past, so a Dispatch that answers
// nothing at all stops it as it stops the key-scoped reads: that answer says nothing of the issue,
// and every read after it would meet the same outage and spend an attempt bound of the refresher's
// one goroutine. The pass applies the rows it read, owes the issue it stopped on and every one
// after it, and reads no further row. The control is the same pass with a refusal, which is about
// its own issue, so the pass goes on and reads the next row.
func TestAGapsRowReadDispatchDoesNotAnswerStopsThePassAndOwesTheRest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		err   error
		reads int
	}{
		{name: "the control, a refusal about its own issue", err: &dispatch.Error{Status: 404, Code: "NOT_FOUND", Message: "no issue"}, reads: 2},
		{name: "Dispatch answers nothing at all", err: &dispatch.TransientError{Err: errors.New("Dispatch is restarting")}, reads: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
			rig.client.move(t, reconcileWaiting, "labels", func(summary *dispatch.IssueSummary) { summary.HandedOver = false })
			rig.client.rowErrs = map[string]error{reconcileRunning: c.err}

			left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)

			if !left.issues[reconcileRunning] || left.all {
				t.Fatalf("the pass left %+v owed, want %s owed at least: its row read failed", left, reconcileRunning)
			}
			if owed := left.issues[reconcileWaiting]; owed == (c.reads == 2) {
				t.Fatalf("the pass left %s owed=%t, want %t: a refusal is about its own issue, an answer of nothing stops the pass", reconcileWaiting, owed, c.reads == 1)
			}
			if _, rows, _ := rig.client.reads(); len(rows) != c.reads {
				t.Fatalf("the pass read the rows %v, want %d of them", rows, c.reads)
			}
		})
	}
}

// A person links a pull request on the running root, and the intake loses that event and a later
// one: a give-up whose read is followed by the replay of the link's give-up, or a consumer made past
// a gap whose read of every issue (a listing of summaries with no links, so it reads the row of each
// record it has run past) is followed by the delivery of both events. The later event is a rename
// (the read finds the record level) or a todo (the read finds it stale, and admission records the
// todo with the root's status kept). In each the read records the row's sequence, which fences the
// link event, so the read must take the row's links as the event would have; the replay or the
// delivery then finds the link event outdated. Each case's control runs the same replay or delivery
// with no read before it, which writes the link, so the check can fail.
func TestAReadTakesTheLinksOfTheEventsItPassed(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	want := workflow.PullRequestKey{Repo: "acme/widgets", Number: 8}
	later := map[string]func(*testing.T, *issueReconcileRig) intake.DispatchIssue{
		"level": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" })
		},
		"stale": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
		},
	}
	for _, read := range []string{"level", "stale"} {
		t.Run("the replay after a "+read+" give-up's read", func(t *testing.T) {
			t.Parallel()
			t.Run("the control, the link's replay with no read before it", func(t *testing.T) {
				control := newIssueReconcileRig(t)
				control.replay(t, control.giveUp(t, control.client.linkPullRequest(t, reconcileRunning, link), 11))
				linked(t, control, reconcileRunning, "the control's replay of the link", want)
			})

			rig := newIssueReconcileRig(t)
			given := rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, link), 11)
			rig.giveUp(t, later[read](t, rig), 12)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			if got := readIssue(t, rig.w.pool, reconcileRunning); got == nil || got.LastDispatchSeq != 3 {
				t.Fatalf("%s after the give-up's read = %+v, want the row's sequence 3 recorded", reconcileRunning, got)
			}
			rig.replay(t, given)
			linked(t, rig, reconcileRunning, "the give-up's read and the link's replay", want)
		})
		t.Run("the delivery after a "+read+" gap's read", func(t *testing.T) {
			t.Parallel()
			t.Run("the control, the link delivered with no read before it", func(t *testing.T) {
				control := newIssueReconcileRig(t)
				control.deliver(t, "dispatch-1002", control.client.linkPullRequest(t, reconcileRunning, link))
				linked(t, control, reconcileRunning, "the control's delivered link", want)
			})

			rig := newIssueReconcileRig(t)
			linkEvent := rig.client.linkPullRequest(t, reconcileRunning, link)
			laterEvent := later[read](t, rig)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			if got := readIssue(t, rig.w.pool, reconcileRunning); got == nil || got.LastDispatchSeq != 3 {
				t.Fatalf("%s after the gap's read = %+v, want the row's sequence 3 recorded", reconcileRunning, got)
			}
			rig.deliver(t, "dispatch-1002", linkEvent)
			rig.deliver(t, "dispatch-1003", laterEvent)
			linked(t, rig, reconcileRunning, "the gap's read and the delivery of both events", want)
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

// reconcileUnrecorded is an issue the workflow does not record: a root handed to Legion that
// Dispatch shows in backlog.
const reconcileUnrecorded = "CAPTURE-963"

// unrecordedRoot adds reconcileUnrecorded to the stand-in Dispatch's listing and records nothing
// of it: a root handed to Legion, in backlog at sequence 1.
func unrecordedRoot(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: reconcileUnrecorded, ResolvedRepo: "acme/widgets", Title: reconcileUnrecorded,
		Status: "backlog", Rank: "D", HandedOver: true, LastSeq: 1})
}

// A person moves an unrecorded root handed to Legion to todo and back to backlog, and the intake
// gives up both events. The give-up's read finds the issue unrecorded, and a replay of the todo's
// give-up then applies and records nothing: before an admission event of an unrecorded issue
// applies, the daemon reads Dispatch's row of the issue now and prepares that in its place
// (prepareIssueOn), so the replay applies the backlog Dispatch shows, not the todo the event
// carried. The control replays the todo with no backlog after it, which records the root, so the
// check can fail.
func TestAReplayOfAnUnrecordedRootsTodoAfterItsBacklogRecordsNothing(t *testing.T) {
	t.Parallel()
	todo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }

	t.Run("the control, the todo's replay with no backlog after it", func(t *testing.T) {
		control := newIssueReconcileRig(t)
		unrecordedRoot(t, control)
		given := control.giveUp(t, control.client.move(t, reconcileUnrecorded, "status", todo), 11)
		control.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileUnrecorded})
		control.replay(t, given)
		if got := readIssue(t, control.w.pool, reconcileUnrecorded); got == nil || got.DispatchStatus != "todo" {
			t.Fatalf("%s after the control's replay of its todo = %+v, want it recorded at Dispatch's todo: the control cannot fail", reconcileUnrecorded, got)
		}
	})

	rig := newIssueReconcileRig(t)
	unrecordedRoot(t, rig)
	given := rig.giveUp(t, rig.client.move(t, reconcileUnrecorded, "status", todo), 11)
	rig.giveUp(t, rig.client.move(t, reconcileUnrecorded, "status", backlog), 12)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileUnrecorded})
	if got := readIssue(t, rig.w.pool, reconcileUnrecorded); got != nil {
		t.Fatalf("%s after the give-up's read = %+v, want it unrecorded: Dispatch shows it in backlog", reconcileUnrecorded, got)
	}

	answer := rig.replay(t, given)
	if got := readIssue(t, rig.w.pool, reconcileUnrecorded); got != nil {
		t.Fatalf("%s after the replay of its todo's give-up (answered %+v) = %+v, want it unrecorded: Dispatch shows it in backlog",
			reconcileUnrecorded, answer, got)
	}
}
