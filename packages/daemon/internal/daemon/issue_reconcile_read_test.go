package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const reconcileMerged = "CAPTURE-962"

const mergedLink = "https://github.com/acme/widgets/pull/7"

const levelServerErrorLine = "workflow: the issue reconcile leaves out of admission a level issue whose Dispatch event log read Dispatch answered with a server error"

// droppingTaskDispatch is the dropping stand-in as the native issue worker reads it: the workflow of
// an issue is its listed row and the status move of its event log that the row shows.
type droppingTaskDispatch struct {
	*droppingDispatch
	dispatch.TaskIssueClient
}

func (d *droppingTaskDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(key, after, events)
}

func (d *droppingTaskDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return childrenIn(d.listed, parent), nil
}

func (d *droppingTaskDispatch) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no issue " + key}
	}
	summary := d.listed[at]
	open := summary.Status != record.DoneStatus
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Revision: summary.LastSeq, Open: open, Status: summary.Status,
		Labeled: summary.HandedOver, Admission: dispatch.WorkflowAdmission{Rank: &summary.Rank,
			Eligible: open && summary.HandedOver && !dispatch.Parked(summary.Status) && summary.Status != "triage"}}
	if summary.Parent != nil {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: *summary.Parent}
	}
	for _, raw := range slices.Backward(d.logs[key]) {
		change, err := intake.StatusChangeOf(raw)
		if err != nil {
			return dispatch.WorkflowSnapshot{}, err
		}
		if !change.Changed || change.Seq > summary.LastSeq {
			continue
		}
		var event struct {
			ID int64     `json:"id"`
			At time.Time `json:"created_at"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.WorkflowSnapshot{}, err
		}
		status := dispatch.WorkflowStatus{Value: summary.Status, IssueRevision: summary.LastSeq,
			Changed: &dispatch.WorkflowPeopleSource{EventID: event.ID, Sequence: change.Seq, At: event.At, Actor: change.Actor}}
		if change.StatusRole != "" {
			status.WriterRole = new(string(change.StatusRole))
		}
		snapshot.People = &dispatch.WorkflowPeople{Status: status}
		break
	}
	return snapshot, nil
}

func (*droppingTaskDispatch) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

// PutTaskPlan takes the default plan the daemon writes for an admitted root whose workflow shows none,
// as Dispatch takes it. A refusal would fail every apply of that root's workflow, and the receiver
// would return the notification for ever.
func (*droppingTaskDispatch) PutTaskPlan(_ context.Context, _, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{ID: id, Source: write.Source, Group: write.Group, Tasks: write.Tasks}, nil
}

func (r *issueReconcileRig) envelopeOf(t *testing.T, event intake.DispatchIssue) (subject string, envelope []byte, eventID string) {
	t.Helper()
	id := 1000 + event.Seq
	r.client.mu.Lock()
	raw, found, err := storedEvent(r.client.logs[event.Key], event.Key, id)
	r.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the stand-in Dispatch stores no event %d of %s (%v), so there is nothing to deliver", id, event.Key, err)
	}
	eventID = intake.DispatchEventID(id)
	envelope, err = json.Marshal(map[string]any{"event_id": eventID, "source": "dispatch", "source_event_id": strconv.FormatInt(id, 10), "topic": "issue",
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": event.Key + " issue updated", "payload": string(raw), "trace_id": eventID})
	if err != nil {
		t.Fatal(err)
	}
	return "notifications.dispatch.issue." + event.Key + ".issue.updated", envelope, eventID
}

func (r *issueReconcileRig) giveUp(t *testing.T, event intake.DispatchIssue, seq uint64) record.IntakeFailure {
	t.Helper()
	subject, envelope, eventID := r.envelopeOf(t, event)
	message := record.IntakeMessage{Project: "CAPTURE", Consumer: "legion-go-CAPTURE-dispatch", Subject: subject,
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
		t.Fatalf("give up event %s of %s: %v", eventID, event.Key, err)
	}
	return given
}

func (r *issueReconcileRig) consume(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	subject, envelope, eventID := r.envelopeOf(t, event)
	consumers, err := intake.OpenConsumers(t.Context(), r.stream, r.w.pool, intake.ConsumerSpec{Project: "CAPTURE",
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond,
		Logger: r.w.log, PrepareRepository: r.w.prepareRepository, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the Dispatch consumer of the issue reconcile's tests")})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	if _, err := r.stream.Publish(t.Context(), subject, envelope); err != nil {
		t.Fatalf("publish %s: %v", eventID, err)
	}
	run, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, r.w.handlers...) }()
	testwait.Eventually(t, "the Dispatch consumer to apply "+eventID, func() bool {
		applied, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{eventID})
		if err != nil {
			t.Fatalf("read whether %s is applied: %v", eventID, err)
		}
		return applied[eventID]
	})
	cancel()
	if err := testwait.Receive(t, "the Dispatch consumer to stop", done); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("the Dispatch consumer: %v", err)
	}
	settleOwedPasses(t, r.w.pool, r.w.handlers...)
	drainFixtureRank(t, r.w.pool, r.w.admission, r.w.dispatch, r.w.handlers...)
}

// receiveWithTaskWorker delivers event to the native issue worker through the daemon's Dispatch
// receiver, and waits until the receiver has acknowledged it.
func (r *issueReconcileRig) receiveWithTaskWorker(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	spec := intake.ConsumerSpec{Project: r.w.dispatchProject, AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond,
		Logger: r.w.log, PrepareRepository: r.w.prepareRepository, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the task issue receiver of the reconcile fixture")}
	r.w.taskIssues.configureIntake(&spec)
	consumers, err := intake.OpenConsumers(t.Context(), r.stream, r.w.pool, spec)
	if err != nil {
		t.Fatalf("open the task issue receiver: %v", err)
	}
	defer consumers.Close()
	if err := consumers.StartDispatch(t.Context(), r.w.consumerHandlers()...); err != nil {
		t.Fatalf("start the task issue receiver: %v", err)
	}
	subject, envelope, eventID := r.envelopeOf(t, event)
	ack, err := r.stream.Publish(t.Context(), subject, envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", eventID, err)
	}
	dispatchHandled(t, r.stream, r.w.dispatchProject, ack.Sequence)
}

func (r *issueReconcileRig) replayAnswer(t *testing.T, given record.IntakeFailure, held bool) (intake.ReplayAnswer, error) {
	t.Helper()
	spec := intake.ConsumerSpec{Project: "CAPTURE", Logger: r.w.log, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the give-up replay of the issue reconcile's tests"),
		PrepareRepository:        r.w.prepareRepository}
	records := intake.Records{Pool: r.w.pool, Spec: spec}
	if held {
		records.Held = r.w.admission.HoldsIssue
	}
	giveUps, err := intake.NewGiveUps(records, r.w.handlers...)
	if err != nil {
		t.Fatalf("NewGiveUps: %v", err)
	}
	return giveUps.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
}

func (r *issueReconcileRig) replayOf(t *testing.T, given record.IntakeFailure, held bool) intake.ReplayAnswer {
	t.Helper()
	answer, err := r.replayAnswer(t, given, held)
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
	position := heldPosition(r.w.admission, 1<<40)
	position.Source = dispatchSourceOf(t, r.w.consumers)
	if _, err := intake.ApplyFact(t.Context(), r.w.pool, "dispatch", "reconcile-release", position, r.w.handlers...); err != nil {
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

func linksOf(t *testing.T, rig *issueReconcileRig, key string) []linkedPull {
	t.Helper()
	var links []linkedPull
	if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().PullRequestLinksOf(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, row := range rows {
			links = append(links, linkedPull{Repo: row.Repo, Number: row.Number})
		}
		return nil
	}); err != nil {
		t.Fatalf("read the links of %s: %v", key, err)
	}
	return links
}

func linked(t *testing.T, rig *issueReconcileRig, key, what string, want linkedPull) {
	t.Helper()
	if got := linksOf(t, rig, key); len(got) != 1 || got[0] != want {
		t.Fatalf("%s after %s holds links %+v (record at sequence %d), want %+v", key, what, got, viewOf(t, rig.w.pool, key).LastDispatchSeq, want)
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

// TestAReadTakesTheLinksOfTheEventsItPassed holds R53 (spec v193): a pull request Dispatch linked to
// an issue is a committed fact, which a native root's workflow core reads (workflowcore's
// LinkedPullRequests), and a lost or late notice does not lose it. The native issue worker takes the
// link from its own event when that event comes first, and the read that moves the record past the
// event takes it from the row when the read comes first, so the late event, outdated, loses nothing.
func TestAReadTakesTheLinksOfTheEventsItPassed(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	later := map[string]func(*testing.T, *issueReconcileRig) intake.DispatchIssue{
		"level": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" })
		},
		"stale": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
		},
	}
	// A stale read moves the record past both events. A level read moves no record on the native path:
	// the reconcile hands admission the listing, and a running root's level listing changes nothing
	// admission or a stop takes (reconcileReadTaskAdmission), so its link comes from its own event.
	passed := func(t *testing.T, rig *issueReconcileRig, read, what string) {
		t.Helper()
		got := readIssue(t, rig.w.pool, reconcileRunning)
		if got == nil {
			t.Fatalf("%s after %s has no record", reconcileRunning, what)
		}
		if read == "stale" && got.LastDispatchSeq != 3 {
			t.Fatalf("%s after %s = %+v, want the row's sequence 3 recorded", reconcileRunning, what, got)
		}
	}
	for _, read := range []string{"level", "stale"} {
		t.Run("the replay after a "+read+" give-up's read", func(t *testing.T) {
			t.Parallel()
			t.Run("the control, the link's replay with no read before it", func(t *testing.T) {
				control := newIssueReconcileRig(t)
				control.useTaskIssueWorker(t)
				control.replay(t, control.giveUp(t, control.client.linkPullRequest(t, reconcileRunning, link), 11))
				linked(t, control, reconcileRunning, "the control's replay of the link", want)
			})

			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			given := rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, link), 11)
			rig.giveUp(t, later[read](t, rig), 12)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			rig.settleTaskAdmission(t)
			passed(t, rig, read, "the give-up's read")
			rig.replay(t, given)
			linked(t, rig, reconcileRunning, "the give-up's read and the link's replay", want)
		})
		t.Run("the delivery after a "+read+" gap's read", func(t *testing.T) {
			t.Parallel()
			t.Run("the control, the link delivered with no read before it", func(t *testing.T) {
				control := newIssueReconcileRig(t)
				control.useTaskIssueWorker(t)
				control.receiveWithTaskWorker(t, control.client.linkPullRequest(t, reconcileRunning, link))
				control.settleTaskAdmission(t)
				linked(t, control, reconcileRunning, "the control's delivered link", want)
			})

			rig := newIssueReconcileRig(t)
			rig.useTaskIssueWorker(t)
			linkEvent := rig.client.linkPullRequest(t, reconcileRunning, link)
			laterEvent := later[read](t, rig)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			rig.settleTaskAdmission(t)
			passed(t, rig, read, "the gap's read")
			rig.receiveWithTaskWorker(t, linkEvent)
			rig.receiveWithTaskWorker(t, laterEvent)
			rig.settleTaskAdmission(t)
			linked(t, rig, reconcileRunning, "the gap's read and the delivery of both events", want)
		})
	}
}

func linkedAll(t *testing.T, rig *issueReconcileRig, key, what string, want ...linkedPull) {
	t.Helper()
	if got := linksOf(t, rig, key); !slices.Equal(got, want) {
		t.Fatalf("%s after %s holds links %+v (record at sequence %d), want %+v", key, what, got, viewOf(t, rig.w.pool, key).LastDispatchSeq, want)
	}
}

// TestEachReadOfARowGivesTheRecordItsLinks holds R53 (spec v193, line 429) for each read of an issue's
// Dispatch row on the native path: the read gives the record the row's links whether or not it moves
// the record. Each link here came only in an event the intake gave up, and no replay follows, so the
// read is the one fact that carries it.
func TestEachReadOfARowGivesTheRecordItsLinks(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	t.Run("the give-up read of a level root", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, link), 11)
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		rig.settleTaskAdmission(t)
		t.Logf("after the read %s stands at sequence %d", reconcileRunning, viewOf(t, rig.w.pool, reconcileRunning).LastDispatchSeq)
		linked(t, rig, reconcileRunning, "the give-up read alone", want)
	})
	t.Run("the listing's read of a behind root that admission takes", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		rig.giveUp(t, rig.client.linkPullRequest(t, reconcileWaiting, link), 11)
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
		rig.settleTaskAdmission(t)
		if _, rows, _ := rig.client.reads(); rows[reconcileWaiting] == 0 {
			t.Fatalf("the listing read no row of %s, so this case decides nothing", reconcileWaiting)
		}
		linked(t, rig, reconcileWaiting, "the listing's read alone", want)
	})
	t.Run("the listing's read of a stale root", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, link), 11)
		rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" }), 12)
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
		rig.settleTaskAdmission(t)
		if _, rows, _ := rig.client.reads(); rows[reconcileRunning] == 0 {
			t.Fatalf("the listing read no row of %s, so this case decides nothing", reconcileRunning)
		}
		linked(t, rig, reconcileRunning, "the listing's read alone", want)
	})
}

// TestAGapListingGivesARunningRootTheLinkWhoseOnlyNoticeWasLost holds R53 (spec v193, line 429: "A
// lost publication does not lose the committed fact"). Dispatch links a pull request to a running
// root, and its notification is lost: no event reaches the issue worker and the intake records no
// give-up, so no replay follows. The running root's status does not change, so neither admission nor
// a stop moves its record. The next gap listing shows the record behind Dispatch, reads its row and
// gives the record the link.
func TestAGapListingGivesARunningRootTheLinkWhoseOnlyNoticeWasLost(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.useTaskIssueWorker(t)
	rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8")
	rig.settleTaskAdmission(t)
	if got := linksOf(t, rig, reconcileRunning); len(got) != 0 {
		t.Fatalf("premise: %s before any listing holds links %+v, want none: the notification was lost, so only the listing can carry the link", reconcileRunning, got)
	}

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	rig.settleTaskAdmission(t)

	if _, rows, _ := rig.client.reads(); rows[reconcileRunning] != 1 {
		t.Fatalf("the gap listing read the rows %v, want %s's once: its record is behind Dispatch", rows, reconcileRunning)
	}
	linked(t, rig, reconcileRunning, "the gap listing after the lost notification", linkedPull{Repo: "acme/widgets", Number: 8})
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.Phase != phase.Implementing || got.DispatchStatus != "in_progress" {
		t.Fatalf("%s after the gap listing = %+v, want it still at work with Dispatch's in_progress: a link changes nothing else", reconcileRunning, got)
	}
}

// TestAGapListingReadsTheRowOfEachBehindRecordOnce bounds the cost of R53's listing reads: each gap
// listing reads the row of each record behind Dispatch once, and reads no row of a record level with
// Dispatch.
func TestAGapListingReadsTheRowOfEachBehindRecordOnce(t *testing.T) {
	t.Parallel()
	const behind, level = 3, 1
	rig := newIssueReconcileRig(t)
	rig.w.admission = admit.New(rig.w.records, rig.w.engine, 1+behind+level, "CAPTURE", rig.w.log)
	roots := []string{reconcileRunning}
	for i := range behind + level - 1 {
		key := "CAPTURE-97" + strconv.Itoa(i)
		roots = append(roots, key)
		putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: key,
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C" + strconv.Itoa(i), HandedOver: true,
			LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
		seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 1 + i, AdmittedAt: catchUpClock()}); err != nil {
				return err
			}
			return openTreeTx(ctx, tx, "CAPTURE", key)
		})
		rig.client.mu.Lock()
		rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: key,
			Status: "in_progress", Rank: "C" + strconv.Itoa(i), HandedOver: true, LastSeq: 1})
		rig.client.mu.Unlock()
	}
	rig.useTaskIssueWorker(t)
	for i, key := range roots[:behind] {
		rig.client.linkPullRequest(t, key, "https://github.com/acme/widgets/pull/"+strconv.Itoa(10+i))
	}
	behindNow := func() map[string]int {
		rig.client.mu.Lock()
		listed := slices.Clone(rig.client.listed)
		rig.client.mu.Unlock()
		want := map[string]int{}
		for _, summary := range listed {
			if got := readIssue(t, rig.w.pool, summary.Key); got != nil && got.Behind(summary.LastSeq) {
				want[summary.Key] = 1
			}
		}
		return want
	}
	read := map[string]int{}
	for listing := 1; listing <= 2; listing++ {
		want := behindNow()
		if listing == 1 && len(want) != behind {
			t.Fatalf("premise: before the first listing the records behind Dispatch are %v, want the %d linked roots %v", want, behind, roots[:behind])
		}
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
		rig.settleTaskAdmission(t)
		_, rows, _ := rig.client.reads()
		got := map[string]int{}
		for key, n := range rows {
			if n -= read[key]; n != 0 {
				got[key] = n
			}
		}
		read = rows
		if !maps.Equal(got, want) {
			t.Fatalf("gap listing %d read the rows %v, want each record behind Dispatch read once and no other: %v", listing, got, want)
		}
	}
	for i, key := range roots[:behind] {
		linked(t, rig, key, "the gap listings", linkedPull{Repo: "acme/widgets", Number: 10 + i})
	}
}

// TestALateLinkEventLeavesTheLinksOfANewerRead: a read at sequence 3 gave a level root the links
// Dispatch shows there, and the link event at 2 arrives after it. The older event does not write its
// links over the newer ones (R53, line 429): the event at 3 was given up, so no later event would
// repair them.
func TestALateLinkEventLeavesTheLinksOfANewerRead(t *testing.T) {
	t.Parallel()
	first, second := linkedPull{Repo: "acme/widgets", Number: 8}, linkedPull{Repo: "acme/widgets", Number: 9}
	t.Run("the control, the link event at 2 with no read before it", func(t *testing.T) {
		t.Parallel()
		control := newIssueReconcileRig(t)
		control.useTaskIssueWorker(t)
		event := control.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8")
		control.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/9")
		control.receiveWithTaskWorker(t, event)
		control.settleTaskAdmission(t)
		linkedAll(t, control, reconcileRunning, "the control's link event at 2", first)
	})
	t.Run("the link event at 2 after the read at 3", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.useTaskIssueWorker(t)
		event := rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8")
		rig.giveUp(t, rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/9"), 11)
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		rig.settleTaskAdmission(t)
		linkedAll(t, rig, reconcileRunning, "the give-up read at 3", first, second)
		rig.receiveWithTaskWorker(t, event)
		rig.settleTaskAdmission(t)
		linkedAll(t, rig, reconcileRunning, "the read at 3 and the late link event at 2", first, second)
	})
}

func TestARecordBehindItsReadTakesNoLinks(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/9"
	want := []linkedPull{{Repo: "acme/widgets", Number: 9}}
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

type linkedPull struct {
	Repo   string
	Number int
}

type listingThenHook struct {
	*droppingDispatch
	dispatch.TaskIssueClient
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

func (d *listingThenHook) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	row, err := d.IssueRow(ctx, key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	return dispatch.WorkflowSnapshot{
		Issue: row.Key, Project: row.Project, Revision: row.LastSeq,
		Status: row.Status, Open: row.Status != record.DoneStatus, Labeled: row.HandedOver,
	}, nil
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
	hooked := &listingThenHook{droppingDispatch: rig.client}
	rig.w.taskIssues = &taskIssueQueue{work: rig.w, client: hooked}
	rig.w.dispatch = hooked
	rig.client.showPriority(reconcileRunning, 1)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	recordedPriorities(t, rig, "a listing that shows P1", record.P1)

	hooked.after = func() {
		seq := rig.client.showPriority(reconcileRunning, 0)
		hint := intake.IssueHint{Issue: reconcileRunning, Revision: seq, Event: 1000 + seq, Kind: "issue.updated", Priority: true}
		if err := rig.w.recordEventPriorities(t.Context(), dispatch.WorkflowSnapshot{Issue: reconcileRunning, Revision: seq}, hint, rig.w.dispatch.IssueEvent); err != nil {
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
