package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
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

const reconcileMerged = "CAPTURE-962"

const mergedLink = "https://github.com/acme/widgets/pull/7"

const levelServerErrorLine = "workflow: the issue reconcile leaves out of admission a level issue whose Dispatch event log read Dispatch answered with a server error"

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

func (r *issueReconcileRig) replay(t *testing.T, given record.IntakeFailure) intake.ReplayAnswer {
	t.Helper()
	answer := r.replayOf(t, given, true)
	if answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
		t.Fatalf("the replay of give-up %d answered %+v, want the one record applied and none left", given.ID, answer)
	}
	return answer
}

func readRunning(t *testing.T, what string, got reconcileView) reconcileView {
	t.Helper()
	if got.Phase == "" {
		t.Fatalf("nothing read of %s after %s: its record is missing, so this case decides nothing", reconcileRunning, what)
	}
	return got
}

func working(t *testing.T, what string, got reconcileView) {
	t.Helper()
	if got := readRunning(t, what, got); got.Phase != phase.Implementing || got.Status != "in_progress" || !got.Slot {
		t.Fatalf("%s after %s = %+v, want it at work in implementing with its slot", reconcileRunning, what, got)
	}
}

func atWork(t *testing.T, what string, got reconcileView) {
	t.Helper()
	working(t, what, got)
	if got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 3 {
		t.Fatalf("%s after %s = %+v, want Dispatch's in_progress recorded at 3", reconcileRunning, what, got)
	}
}

func stoppedRoot(t *testing.T, what string, got reconcileView) {
	t.Helper()
	if got := readRunning(t, what, got); got.Phase == phase.Implementing || got.DispatchStatus != "backlog" {
		t.Fatalf("%s after %s = %+v, want it stopped, out of implementing at Dispatch's backlog: the control cannot fail", reconcileRunning, what, got)
	}
}

func (r *issueReconcileRig) leaveUnread(t *testing.T) {
	t.Helper()
	if _, err := r.stream.Publish(t.Context(), "notifications.dispatch.issue.CAPTURE-999.issue.updated",
		[]byte(`{"seq":1,"type":"issue.updated","payload":{"status":"todo"}}`)); err != nil {
		t.Fatalf("publish the unread event: %v", err)
	}
}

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

func (r *issueReconcileRig) release(t *testing.T) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), r.w.pool, "dispatch", "reconcile-release",
		intake.DispatchConsumerPosition{AckFloorStream: 1 << 40, Idle: true}, r.w.handlers...); err != nil {
		t.Fatalf("release the hold: %v", err)
	}
	settleOwedPasses(t, r.w.pool, r.w.handlers...)
}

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

func linked(t *testing.T, rig *issueReconcileRig, key, what string, want workflow.PullRequestKey) {
	t.Helper()
	if got := linksOf(t, rig, key); len(got) != 1 || got[0] != want {
		t.Fatalf("%s after %s holds links %+v (record at sequence %d), want %+v", key, what, got, viewOf(t, rig.w.pool, key).LastDispatchSeq, want)
	}
}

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

const reconcileUnrecorded = "CAPTURE-963"

func unrecordedRoot(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: reconcileUnrecorded, ResolvedRepo: "acme/widgets", Title: reconcileUnrecorded,
		Status: "backlog", Rank: "D", HandedOver: true, LastSeq: 1})
}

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

type listingThenHook struct {
	*droppingDispatch
	after func()
}

func (d *listingThenHook) ListIssues(ctx context.Context, project string, labels []string) ([]dispatch.IssueSummary, error) {
	listed, err := d.droppingDispatch.ListIssues(ctx, project, labels)
	if after := d.after; after != nil {
		d.after = nil
		after()
	}
	return listed, err
}

func (d *droppingDispatch) showPriority(key string, level int) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	summary := d.listed[at]
	summary.Priority, summary.Resolved = &level, &dispatch.ResolvedPriority{Priority: &level}
	summary.LastSeq++
	d.listed[at] = summary
	payload := map[string]any{"key": key, "status": summary.Status, "title": summary.Title, "rank": summary.Rank, "labels": []string{dispatch.LegionLabel},
		"resolved_repo": summary.ResolvedRepo, "external_links": []any{}, "priority": level, "resolved_priority": level, "priority_from": nil,
		"changed": []string{"priority", "resolved_priority"}}
	if d.logs == nil {
		d.logs = map[string][]json.RawMessage{}
	}
	d.logs[key] = append(d.logs[key], issueEvent(key, summary.LastSeq, "issue.updated", aPerson, payload))
	return summary.LastSeq
}

func recordedPriorities(t *testing.T, rig *issueReconcileRig, after string, want record.Priority) {
	t.Helper()
	got := readIssue(t, rig.w.pool, reconcileRunning)
	if got == nil {
		t.Fatalf("nothing read of %s after %s: its record is missing, so this case decides nothing", reconcileRunning, after)
	}
	if got.Priority != want || !got.Resolved.Known || got.Resolved.Priority != want {
		t.Fatalf("%s after %s records own %s and resolved %s (known %t), want %s for both",
			reconcileRunning, after, got.Priority, got.Resolved.Priority, got.Resolved.Known, want)
	}
}

func TestAListingReadBeforeALivePriorityEventLeavesTheEventsPriority(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.w.taskIssues = &taskIssueQueue{}
	hooked := &listingThenHook{droppingDispatch: rig.client}
	rig.w.dispatch = hooked
	rig.client.showPriority(reconcileRunning, 1)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	recordedPriorities(t, rig, "a listing that shows P1", record.P1)

	hooked.after = func() {
		seq := rig.client.showPriority(reconcileRunning, 0)
		hint := intake.IssueHint{Issue: reconcileRunning, Revision: seq, Event: 1000 + seq, Kind: "issue.updated", Priority: true}
		if err := rig.w.recordEventPriorities(t.Context(), dispatch.WorkflowSnapshot{Issue: reconcileRunning, Revision: seq}, hint); err != nil {
			t.Fatalf("record the priorities of the P0 event at %d: %v", seq, err)
		}
		recordedPriorities(t, rig, "the P0 event delivered while the listing was read", record.P0)
	}
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	if hooked.after != nil {
		t.Fatal("the pass read no listing, so no event was delivered during it and this case decides nothing")
	}
	recordedPriorities(t, rig, "a listing read before the P0 event and applied after it", record.P0)

	rig.client.showPriority(reconcileRunning, 2)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	recordedPriorities(t, rig, "a listing that shows P2 after the P0 event", record.P2)
}
