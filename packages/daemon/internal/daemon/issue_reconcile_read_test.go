package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

func (r *issueReconcileRig) envelopeOf(t *testing.T, event intake.DispatchIssue) (subject string, envelope []byte, eventID string) {
	t.Helper()
	id := r.client.eventNumber(event.Key, event.Seq)
	r.client.mu.Lock()
	raw, found, err := storedEvent(r.client.logs[event.Key], event.Key, id)
	r.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the stand-in Dispatch stores no event %d of %s (%v), so there is nothing to deliver", id, event.Key, err)
	}
	subject = dispatchSubject(event.Key, event.Type)
	eventID = intake.DispatchEventID(id)
	envelope, err = json.Marshal(dispatchEnvelope(subject, id, raw))
	if err != nil {
		t.Fatal(err)
	}
	return subject, envelope, eventID
}

func (r *issueReconcileRig) giveUp(t *testing.T, event intake.DispatchIssue, seq uint64) record.IntakeFailure {
	t.Helper()
	return r.giveUpEvent(t, event, seq, false)
}

func (r *issueReconcileRig) giveUpEvent(t *testing.T, event intake.DispatchIssue, seq uint64, fromEarlierRelease bool) record.IntakeFailure {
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
		at := time.Now().Add(-time.Hour)
		given, _, err = records.GiveUpIntakeMessage(ctx, tx, message.Project, noted.ID, record.GiveUpBound, noted.LastError, at)
		if err != nil || !fromEarlierRelease {
			return err
		}
		if !given.Dropped {
			return errors.New("the unrecorded root's give-up was kept, want it dropped")
		}
		// A replay can still read the record an earlier release kept for this event.
		given, err = records.NoteFailure(ctx, tx, message, noted.Deliveries, noted.LastError, noted.FirstFailedAt)
		if err != nil {
			return err
		}
		given.GivenUpAt, given.GiveUpReason, given.UpdatedAt = at, record.GiveUpBound, at
		_, err = tx.Exec(ctx, `update intake_failures set given_up_at = $2, give_up_reason = $3, updated_at = $2 where id = $1`,
			given.ID, at, string(given.GiveUpReason))
		return err
	}); err != nil {
		t.Fatalf("give up event %s of %s: %v", eventID, event.Key, err)
	}
	return given
}

func (r *issueReconcileRig) consume(t *testing.T, event intake.DispatchIssue) {
	r.deliverOnStream(t, event)
	if r.client.native {
		r.settleNativeAdmission(t)
	}
	drainFixtureRank(t, r.w.pool, r.w.admission, r.w.dispatch, r.w.handlers...)
}

func (r *issueReconcileRig) deliverOnStream(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	subject, envelope, eventID := r.envelopeOf(t, event)
	spec := intake.ConsumerSpec{Project: "CAPTURE", AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond,
		Logger: r.w.log, PrepareRepository: r.prepareConsumedIssue, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the Dispatch consumer of the issue reconcile's tests")}
	if r.client.native {
		spec.PrepareRepository = r.w.prepareRepository
		r.w.taskIssues.configureIntake(&spec)
	}
	consumers, err := intake.OpenConsumers(t.Context(), r.stream, r.w.pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	published, err := r.stream.Publish(t.Context(), subject, envelope)
	if err != nil {
		t.Fatalf("publish %s: %v", eventID, err)
	}
	run, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, r.w.handlers...) }()
	if r.client.native {
		dispatchHandled(t, r.stream, "CAPTURE", published.Sequence)
	} else {
		testwait.Eventually(t, "the Dispatch consumer to apply "+eventID, func() bool {
			applied, err := intake.Applied(t.Context(), r.w.pool, "dispatch", []string{eventID})
			if err != nil {
				t.Fatalf("read whether %s is applied: %v", eventID, err)
			}
			return applied[eventID]
		})
	}
	cancel()
	if err := testwait.Receive(t, "the Dispatch consumer to stop", done); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("the Dispatch consumer: %v", err)
	}
}

func (r *issueReconcileRig) giveUpRecord(t *testing.T, id int64) record.IntakeFailure {
	t.Helper()
	rows, err := store.ReadOnly(t.Context(), r.w.pool, "read the recorded give-up", record.NewStore().IntakeRecords)
	if err != nil {
		t.Fatalf("read give-up %d: %v", id, err)
	}
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("give-up %d is absent", id)
	return record.IntakeFailure{}
}

// The workerless consumer needs the same history proof as direct fixture delivery. Read it
// after intake settles any earlier give-up, since that can move the issue's recorded revision.
func (r *issueReconcileRig) prepareConsumedIssue(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
	recorded, err := r.w.recordOf(ctx, issue.Key)
	if err != nil {
		return issue, err
	}
	if recorded != nil && r.w.engine.TaskRootStatusWaitsForHistory(*recorded, issue) {
		after := recorded.LastDispatchSeq
		closed, err := intake.ReadUnobservedTaskClose(ctx, r.client.EventsPage, issue.Key, after, issue.Seq)
		if err != nil {
			return issue, err
		}
		if closed.Event != 0 {
			return issue, fmt.Errorf("the history of %s through revision %d contains an unapplied verified close", issue.Key, issue.Seq)
		}
		issue.TaskRootHistory = &intake.TaskRootHistoryRead{After: after, Through: issue.Seq}
	}
	return r.w.prepareRepository(ctx, issue)
}

func (d *droppingDispatch) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, issue, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	last := after
	if len(events) > 0 {
		var final dispatch.Event
		if err := json.Unmarshal(events[len(events)-1], &final); err != nil {
			return dispatch.EventPage{}, err
		}
		last = final.Seq
	}
	return dispatch.EventPage{Events: events, Last: last}, nil
}

func (r *issueReconcileRig) replayAnswer(t *testing.T, given record.IntakeFailure, held bool) (intake.ReplayAnswer, error) {
	t.Helper()
	if held {
		return r.replayAnswerWithRead(t, given, r.w.admission.HoldsIssue, r.client.IssueEvent)
	}
	return r.replayAnswerWithRead(t, given, nil, r.client.IssueEvent)
}

func (r *issueReconcileRig) replayAnswerWithRead(t *testing.T, given record.IntakeFailure, held func(string) bool, read func(context.Context, string, int64) (json.RawMessage, bool, error)) (intake.ReplayAnswer, error) {
	t.Helper()
	spec := intake.ConsumerSpec{Project: "CAPTURE", Logger: r.w.log, ReadDispatchEvent: read,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the give-up replay of the issue reconcile's tests"),
		PrepareRepository:        r.w.prepareRepository}
	records := intake.Records{Pool: r.w.pool, Spec: spec, Held: held}
	giveUps, err := intake.NewGiveUps(records, r.w.handlers...)
	if err != nil {
		return intake.ReplayAnswer{}, err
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
	t.Run("the control, the replay with no read before it", func(t *testing.T) {
		checkNativeOperatorReplayAppliesCurrentBacklog(t, false)
	})
	t.Run("private Dispatch replay", func(t *testing.T) {
		checkNativeOperatorReplayAppliesCurrentBacklog(t, true)
	})

	for _, behind := range []bool{false, true} {
		name := "the consumer caught up"
		if behind {
			name = "the consumer behind its stream"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, true)
			rig.client.rootPlan = &dispatch.WorkflowPlan{ID: "default", Generation: 1, Source: "default",
				Tasks: []dispatch.WorkflowTask{{ID: "implement", Role: "implementer"}}}
			given := rig.storeGiveUp(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")), 11)
			current := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("in_progress"))
			rig.storeGiveUp(t, current, 12)
			tag, err := rig.w.pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2 where key = $1`, backlogStopRoot, current.Seq)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("seed the running root already level with Dispatch at %d: %v", current.Seq, err)
			}
			if behind {
				rig.leaveUnread(t)
			}
			target, position, err := rig.w.consumers.ReconcileDispatch(t.Context())
			if err != nil || position.Reached(target) == behind {
				t.Fatalf("read Dispatch's position: %+v, target %v, error %v, want behind=%t", position, target, err, behind)
			}
			was := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			rig.giveUp(t, backlogStopRoot)
			afterRead := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			if afterRead != was || was.Phase != phase.Implementing || was.Status != "in_progress" ||
				was.DispatchStatus != "in_progress" || was.LastDispatchSeq != 3 || was.StoppedBy != "" || !was.Slot {
				t.Fatalf("the level read changed %s from %+v to %+v, want running at revision 3 with its slot", backlogStopRoot, was, afterRead)
			}
			answer, err := rig.operatorGiveUps(t, true).Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
			if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
				t.Fatalf("the replay of the old Backlog answered %+v (%v), want it applied with no record left", answer, err)
			}
			if after := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); after != afterRead {
				t.Fatalf("the replay of the old Backlog changed %s from %+v to %+v", backlogStopRoot, afterRead, after)
			}
			if lines := loggedMessages(t, rig.logs.String(), issueRepairedLine); len(lines) != 0 {
				t.Fatalf("the level read and replay logged repairs %v, want none", lines)
			}
			rig.client.noWrites(t)
		})
	}
}

func heldDone(t *testing.T, rig *issueReconcileRig) record.IntakeFailure {
	t.Helper()
	done := rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus }), 11)
	holdNewerTodo(t, rig)
	return done
}

func holdNewerTodo(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" }), 12)
	rig.leaveUnread(t)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	if !rig.w.admission.HoldsIssue(reconcileRunning) {
		t.Fatalf("admission holds no row of %s after the give-up's read, so this case decides nothing", reconcileRunning)
	}
	working(t, "the give-up's read", viewOf(t, rig.w.pool, reconcileRunning))
}

func (r *issueReconcileRig) finishCatchUp(t *testing.T, issue string) {
	t.Helper()
	r.w.holdPollInterval = 20 * time.Millisecond
	run, cancel := context.WithCancel(t.Context())
	polled := make(chan struct{})
	go func() { r.w.pollHoldRelease(run); close(polled) }()
	defer func() {
		cancel()
		testwait.Receive(t, "the hold release poller to stop", polled)
	}()
	testwait.Eventually(t, "admission to release the held issue after Dispatch catches up", func() bool {
		return !r.w.admission.HoldsIssue(issue)
	})
	r.settleNativeAdmission(t)
}

func TestAReplayWaitsForTheReleaseOfAHeldRow(t *testing.T) {
	t.Parallel()
	t.Run("the control, the replay during the hold with no hold wired in", func(t *testing.T) {
		control := newNativeIssueReconcileRig(t)
		done := heldDone(t, control)
		if answer := control.replayOf(t, done, false); answer.Replayed[0].Outcome != intake.ReplayApplied {
			t.Fatalf("the control's replay of the done answered %+v, want it applied", answer)
		}
		if got := viewOf(t, control.w.pool, reconcileRunning); got.Phase == phase.Implementing {
			t.Fatalf("%s after the control's replay of the done = %+v, want it closed: the control cannot fail", reconcileRunning, got)
		}
	})
	pausedReplay := func(t *testing.T, withEarlierGiveUp bool) {
		rig := newNativeIssueReconcileRig(t)
		var older record.IntakeFailure
		if withEarlierGiveUp {
			earlier := rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) {
				summary.Title = "Earlier title that intake gave up on"
			})
			older = rig.giveUp(t, earlier, 10)
		}
		event := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus })
		done := rig.giveUp(t, event, 11)
		entered := make(chan struct{})
		resume, unblock := context.WithCancel(t.Context())
		defer unblock()
		type result struct {
			answer intake.ReplayAnswer
			err    error
		}
		replayed := make(chan result, 1)
		go func() {
			answer, err := rig.replayAnswerWithRead(t, done, rig.w.admission.HoldsIssue, func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
				if key == event.Key && id == rig.client.eventNumber(event.Key, event.Seq) {
					close(entered)
					select {
					case <-resume.Done():
					case <-ctx.Done():
						return nil, false, ctx.Err()
					}
				}
				return rig.client.IssueEvent(ctx, key, id)
			})
			replayed <- result{answer: answer, err: err}
		}()
		testwait.Receive(t, "the replay to read the done before recovery", entered)
		holdNewerTodo(t, rig)
		unblock()
		got := testwait.Receive(t, "the interrupted replay's answer", replayed)
		if got.err != nil || len(got.answer.Replayed) != 1 || got.answer.Remaining != 1 ||
			got.answer.Replayed[0].Outcome != intake.ReplayFailed ||
			!strings.Contains(got.answer.Replayed[0].Error, (&intake.ReplayHeldError{Issue: reconcileRunning}).Error()) {
			t.Fatalf("the replay that started before the hold answered %+v (%v), want the replay refused on the hold and still owed", got.answer, got.err)
		}
		working(t, "the refused concurrent replay", viewOf(t, rig.w.pool, reconcileRunning))
		if withEarlierGiveUp {
			if got := readIssue(t, rig.w.pool, reconcileRunning); got == nil || got.LastDispatchSeq != 1 || got.Title != reconcileRunning {
				t.Errorf("the refused replay of Done applied earlier give-up %d: record %+v, want the original title and revision 1", older.ID, got)
			}
			if got := rig.giveUpRecord(t, older.ID); !got.ClosedAt.IsZero() {
				t.Errorf("the refused replay of Done closed earlier give-up %d as %q, want it left open", older.ID, got.ClosedHow)
			}
		}
	}
	t.Run("a replay already reading the done when recovery installs the hold", func(t *testing.T) {
		pausedReplay(t, false)
	})
	t.Run("a replay already reading the done also leaves an earlier give-up open during the hold", func(t *testing.T) {
		pausedReplay(t, true)
	})
	t.Run("a todo commits before the release of its later held rename", func(t *testing.T) {
		rig := newNativeIssueReconcileRig(t)
		todo := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
		const title = "Changed while the todo notification was behind"
		renamed := rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = title })
		rig.leaveUnread(t)
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		if !rig.w.admission.HoldsIssue(reconcileRunning) {
			t.Fatalf("admission holds no row for %s's rename at %d", reconcileRunning, renamed.Seq)
		}
		rig.consume(t, todo)
		if got := readIssue(t, rig.w.pool, reconcileRunning); got == nil || got.LastDispatchSeq != todo.Seq || got.Title != reconcileRunning {
			t.Fatalf("%s after the todo = %+v, want it at %d with its original title before the release", reconcileRunning, got, todo.Seq)
		}
		rig.finishCatchUp(t, reconcileRunning)
		if got := readIssue(t, rig.w.pool, reconcileRunning); got == nil || got.LastDispatchSeq != renamed.Seq || got.Title != title {
			t.Fatalf("%s after the release = %+v, want the held title %q at %d", reconcileRunning, got, title, renamed.Seq)
		}
	})

	rig := newNativeIssueReconcileRig(t)
	done := heldDone(t, rig)
	answer := rig.replayOf(t, done, true)
	if got := answer.Replayed[0]; got.Outcome != intake.ReplayFailed || answer.Remaining != 1 ||
		!strings.Contains(got.Error, (&intake.ReplayHeldError{Issue: reconcileRunning}).Error()) {
		t.Fatalf("the replay of the done during the hold answered %+v, want it failed on the hold of %s with the give-up left open", answer, reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.Phase != phase.Implementing || got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 1 || !got.Slot {
		t.Fatalf("%s after the replay during the hold = %+v, want it at work as it stood", reconcileRunning, got)
	}

	_, target := rig.w.admission.HoldBarrier()
	behind, err := rig.w.consumers.DispatchPosition(t.Context(), target)
	if err != nil {
		t.Fatalf("read the Dispatch position before catch-up: %v", err)
	}
	if behind.Reached(target) {
		t.Fatalf("the Dispatch position %+v already reaches the held target %v before catch-up", behind, target)
	}
	rig.consume(t, rig.client.move(t, reconcileWaiting, "title", func(summary *dispatch.IssueSummary) {
		summary.Title = "An edit on the waiting issue"
	}))
	rig.finishCatchUp(t, reconcileRunning)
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

	fresh := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.consume(t, fresh)
	got := viewOf(t, rig.w.pool, reconcileRunning)
	stoppedRoot(t, "the fresh backlog event after the release", got)
	if got.LastDispatchSeq != fresh.Seq || got.Slot {
		t.Fatalf("%s after the fresh backlog event = %+v, want sequence %d and no slot", reconcileRunning, got, fresh.Seq)
	}
}

func TestAnAdmissionWriterWaitsForReplayToCommit(t *testing.T) {
	t.Parallel()
	rig := newNativeIssueReconcileRig(t)
	event := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) {
		summary.Status = record.DoneStatus
	})
	done := rig.giveUp(t, event, 11)
	eventID := rig.client.eventNumber(event.Key, event.Seq)
	ctx := t.Context()
	resume, unblock := context.WithCancel(ctx)
	defer unblock()
	checked := make(chan bool, 1)
	type replayResult struct {
		answer intake.ReplayAnswer
		err    error
	}
	replayed := make(chan replayResult, 1)
	go func() {
		readDone, paused := false, false
		read := func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
			raw, found, err := rig.client.IssueEvent(ctx, key, id)
			if key == event.Key && id == eventID && found && err == nil {
				readDone = true
			}
			return raw, found, err
		}
		held := func(key string) bool {
			held := rig.w.admission.HoldsIssue(key)
			// The initial hold check precedes the stored read. Pause the check within the write.
			if key == event.Key && readDone && !paused {
				paused = true
				checked <- held
				<-resume.Done()
			}
			return held
		}
		answer, err := rig.replayAnswerWithRead(t, done, held, read)
		replayed <- replayResult{answer, err}
	}()
	if testwait.Receive(t, "replay to read the hold inside its transaction", checked) {
		t.Fatalf("replay found %s held before the competing admission write", event.Key)
	}

	writerPID := make(chan int32, 1)
	type writerResult struct {
		applied bool
		err     error
	}
	writerDone := make(chan writerResult, 1)
	go func() {
		defer close(writerPID)
		var written writerResult
		written.err = store.Transact(ctx, rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
			var pid int32
			if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
				return err
			}
			writerPID <- pid
			if err := store.LockAdmission(ctx, tx); err != nil {
				return err
			}
			var err error
			written.applied, err = record.NewStore().Processed(ctx, tx, "dispatch", done.EventID)
			return err
		})
		writerDone <- written
	}()
	pid := testwait.Receive(t, "the competing admission transaction's backend", writerPID)
	if pid == 0 {
		t.Fatalf("the competing admission transaction did not start: %v", testwait.Receive(t, "the admission writer's error", writerDone).err)
	}
	var writer writerResult
	finished := false
	testwait.Eventually(t, "the admission writer to wait on the lock or finish", func() bool {
		select {
		case writer = <-writerDone:
			finished = true
			return true
		default:
		}
		var waiting bool
		if err := rig.w.pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1 and `+
			lockwaittest.WaitingOn("advisory")+` and cardinality(pg_blocking_pids(pid)) > 0)`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read whether the admission writer waits on the replay: %v", err)
		}
		return waiting
	})
	if finished {
		t.Errorf("the admission writer finished while replay was paused after checking the hold: applied=%t, error=%v", writer.applied, writer.err)
	}
	unblock()
	got := testwait.Receive(t, "replay to commit its receipt", replayed)
	if got.err != nil || len(got.answer.Replayed) != 1 || got.answer.Replayed[0].Outcome != intake.ReplayApplied || got.answer.Remaining != 0 {
		t.Fatalf("replay answered %+v (%v), want the eligible Done applied", got.answer, got.err)
	}
	if !finished {
		writer = testwait.Receive(t, "the admission writer to finish after replay commits", writerDone)
	}
	if writer.err != nil || !writer.applied {
		t.Errorf("the admission writer read applied=%t, error=%v, want the replay's receipt committed", writer.applied, writer.err)
	}
}

func holdNativeTodoForReplay(t *testing.T, rig *backlogStopRig) record.IntakeFailure {
	t.Helper()
	from := backlogStopViewOf(t, rig.w.pool, backlogStopRoot).LastDispatchSeq
	done := rig.storeGiveUp(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(record.DoneStatus)), 11)
	rig.storeGiveUp(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo")), 12)
	rig.leaveUnread(t)
	row, err := rig.client.IssueRow(t.Context(), backlogStopRoot)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := rig.w.prepareRepository(t.Context(), intake.ListedIssue(summaryOf(row)))
	if err != nil {
		t.Fatalf("prepare the held Todo for %s: %v", backlogStopRoot, err)
	}
	verified, err := intake.ReadUnobservedTaskClose(t.Context(), rig.client.EventsPage, backlogStopRoot, from, summary.Seq)
	if err != nil || verified.Event != 0 {
		t.Fatalf("read the held Todo's history: close %+v, error %v, want no verified close", verified, err)
	}
	summary.TaskRootHistory = &intake.TaskRootHistoryRead{After: from, Through: summary.Seq}
	target, position, err := rig.w.consumers.ReconcileDispatch(t.Context())
	if err != nil || position.Reached(target) {
		t.Fatalf("read the held Todo's stream barrier: position %+v, target %v, error %v, want a consumer behind", position, target, err)
	}
	if err := store.TransactKept(t.Context(), rig.w.pool, "recover a Todo ahead of the Dispatch consumer", func(ctx context.Context, tx pgx.Tx) error {
		refused, err := rig.w.admission.Recover(ctx, tx, []intake.DispatchIssue{summary}, target, position)
		if err == nil && len(refused) != 0 {
			t.Errorf("the recovery refused its own current row for %v", refused)
		}
		return err
	}); err != nil {
		t.Fatalf("recover the held Todo: %v", err)
	}
	if !rig.w.admission.HoldsIssue(backlogStopRoot) {
		t.Fatalf("the recovery listing held no newer row for %s while its consumer was behind", backlogStopRoot)
	}
	return done
}

func releaseNativeReplayHold(t *testing.T, rig *backlogStopRig) {
	t.Helper()
	hold, target := rig.w.admission.HoldBarrier()
	run, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- rig.w.consumers.Run(run, rig.w.handlers...) }()
	defer func() {
		cancel()
		if err := testwait.Receive(t, "the Dispatch consumer to end", done); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}()
	var reached intake.DispatchConsumerPosition
	testwait.Eventually(t, "the consumer to reach the held Dispatch listing", func() bool {
		position, err := rig.w.consumers.DispatchPosition(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		reached = position
		return position.Reached(target)
	})
	reached.HoldVersion = hold
	if _, err := intake.ApplyFact(t.Context(), rig.w.pool, "dispatch", "native-replay-release", reached, rig.w.handlers...); err != nil {
		t.Fatalf("release the held row with the consumer's position: %v", err)
	}
	rig.settle(t)
	rig.settleAdmission(t)
}

func TestAnIssueWorkerReplayWaitsForTheReleaseOfAHeldRow(t *testing.T) {
	t.Parallel()
	t.Run("the control, the replay during the hold with no hold wired in", func(t *testing.T) {
		control := newBacklogStopRig(t, true)
		holdNativeTodoForReplay(t, control)
		done := control.storeGiveUp(t, control.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(record.DoneStatus)), 13)
		answer, err := control.operatorGiveUps(t, false).Replay(t.Context(), record.IntakeSelector{ID: done.ID}, "operator")
		if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
			t.Fatalf("the control's replay of current Done answered %+v (%v), want it applied", answer, err)
		}
		if got := backlogStopViewOf(t, control.w.pool, backlogStopRoot); got.Phase == phase.Implementing || got.DispatchStatus != record.DoneStatus {
			t.Fatalf("%s after the control's replay of current Done = %+v, want it closed", backlogStopRoot, got)
		}
	})

	rig := newBacklogStopRig(t, true)
	done := holdNativeTodoForReplay(t, rig)
	operator := rig.operatorGiveUps(t, true)
	selector := record.IntakeSelector{ID: done.ID}
	answer, err := operator.Replay(t.Context(), selector, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayFailed ||
		answer.Remaining != 1 || !strings.Contains(answer.Replayed[0].Error, (&intake.ReplayHeldError{Issue: backlogStopRoot}).Error()) {
		t.Fatalf("the replay of Done during the hold answered %+v (%v), want it refused on the held row and left open", answer, err)
	}
	if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); got.Phase != phase.Implementing ||
		got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 1 || !got.Slot {
		t.Fatalf("%s after the replay during the hold = %+v, want it at work as it stood", backlogStopRoot, got)
	}

	releaseNativeReplayHold(t, rig)
	kept := func(what string) {
		t.Helper()
		if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); got.Phase != phase.Implementing || got.Status != "in_progress" ||
			got.DispatchStatus != "todo" || got.LastDispatchSeq != 3 || !got.Slot || got.StoppedBy != "" {
			t.Fatalf("%s after %s = %+v, want it at work with Dispatch's Todo recorded at revision 3", backlogStopRoot, what, got)
		}
	}
	if rig.w.admission.HoldsIssue(backlogStopRoot) {
		t.Fatalf("%s still has a held row after the consumer reached the listing", backlogStopRoot)
	}
	kept("the release")
	answer, err = operator.Replay(t.Context(), selector, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
		t.Fatalf("replay after the release answered %+v (%v), want it applied without replacing the newer row", answer, err)
	}
	kept("the replay of Done after the release")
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

func TestAReadTakesTheLinksOfTheEventsItPassed(t *testing.T) {
	t.Parallel()
	link := "https://github.com/acme/widgets/pull/8"
	want := linkedPull{Repo: "acme/widgets", Number: 8}
	later := map[string]func(*testing.T, *issueReconcileRig) intake.DispatchIssue{
		"level": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" })
		},
		"stale": func(t *testing.T, rig *issueReconcileRig) intake.DispatchIssue {
			return rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "needs_review" })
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

func TestAStandingStatusReadSettlesALinkedRoot(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	useStandingStatusWorker(t, rig)
	parent := "CAPTURE-969"
	tag, err := rig.w.pool.Exec(t.Context(), `update issues set parent = $2 where key = $1`, reconcileRunning, parent)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the root's Dispatch parent link: updated %d rows, error %v", tag.RowsAffected(), err)
	}
	rig.client.listed[0].Parent = &parent
	move := rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
		issue.Status = "needs_review"
	})

	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	owed := left.issues[reconcileRunning]
	for range 2 {
		if !left.issues[reconcileRunning] {
			break
		}
		left = rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	}
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	_, rows, logs := rig.client.reads()
	got := readIssue(t, rig.w.pool, reconcileRunning)
	if owed || rows[reconcileRunning] != 2 || logs[reconcileRunning] != 1 ||
		got.LastDispatchSeq != move.Seq || got.DispatchStatus != "needs_review" ||
		got.Tree != reconcileRunning || got.Phase != phase.Implementing || got.Status != "in_progress" {
		t.Fatalf("the linked root left revision %d, Dispatch status %q, tree %q, phase %s and status %q; retry owed=%t, row reads=%d, history reads=%d",
			got.LastDispatchSeq, got.DispatchStatus, got.Tree, got.Phase, got.Status, owed, rows[reconcileRunning], logs[reconcileRunning])
	}
}

func TestAStandingStatusReadDoesNotOweARootWithAHistoryGap(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	useStandingStatusWorker(t, rig)
	rig.client.move(t, reconcileRunning, "title", func(issue *dispatch.IssueSummary) {
		issue.Title = "Title at the missing revision"
	})
	rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
		issue.Status = "needs_review"
	})
	rig.client.logs[reconcileRunning] = rig.client.logs[reconcileRunning][1:]

	before := readIssue(t, rig.w.pool, reconcileRunning)
	listed := intake.ListedIssue(rig.client.listed[0])
	_, covered, err := rig.w.readStandingStatus(t.Context(), *before, listed, dispatch.Issue{})
	if covered || err != nil {
		t.Errorf("the history gap gave covered=%t and error %v, want false and no error", covered, err)
	}
	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	got := readIssue(t, rig.w.pool, reconcileRunning)
	if left.issues[reconcileRunning] || rig.w.taskIssues.retryReads[reconcileRunning] != 0 ||
		got.LastDispatchSeq != before.LastDispatchSeq || got.DispatchStatus != before.DispatchStatus || got.Title != before.Title {
		t.Fatalf("the history gap changed the root to revision %d, status %q and title %q; listing retry owed=%t, reload revision=%d",
			got.LastDispatchSeq, got.DispatchStatus, got.Title, left.issues[reconcileRunning], rig.w.taskIssues.retryReads[reconcileRunning])
	}
}

func TestAStandingStatusReadQueuesAReloadWhenTheSnapshotMovesAhead(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	useStandingStatusWorker(t, rig)
	rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
		issue.Status = "needs_review"
	})
	board := rig.w.dispatch.(*standingStatusDispatch)
	var latest int64
	board.beforeSnapshot = func() {
		latest = rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
			issue.Status = "testing"
		}).Seq
	}

	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	got := readIssue(t, rig.w.pool, reconcileRunning)
	if reload := rig.w.taskIssues.retryReads[reconcileRunning]; latest == 0 || reload != latest ||
		left.issues[reconcileRunning] || got.LastDispatchSeq != 1 || got.DispatchStatus != "in_progress" {
		t.Fatalf("the snapshot moved to revision %d; reload revision=%d, listing retry owed=%t, recorded revision=%d and status=%q",
			latest, reload, left.issues[reconcileRunning], got.LastDispatchSeq, got.DispatchStatus)
	}
}

func TestAStandingStatusRetryFromARelistHoldsTheNewTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		relist bool
	}{
		{name: "recovery relist", relist: true},
		{name: "ordinary admission read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			useStandingStatusWorker(t, rig)
			rig.client.move(t, reconcileWaiting, "status", func(issue *dispatch.IssueSummary) {
				issue.Status = "needs_review"
			})
			rig.client.logErrs = map[string]error{reconcileWaiting: errors.New("Dispatch history is unavailable")}
			rig.leaveUnread(t)
			target, position, err := rig.w.consumers.ReconcileDispatch(t.Context())
			if err != nil || position.Reached(target) {
				t.Fatalf("read the Dispatch consumer: position %+v, target %v, error %v, want a consumer behind", position, target, err)
			}
			if tc.relist {
				rig.w.wakeIssueRelist()
			} else {
				rig.w.wakeTaskAdmission(reconcileWaiting)
			}
			rig.w.reconcileOwed(t.Context())
			if _, owed := rig.w.issueReconcileOwed.issues[reconcileWaiting]; !owed || rig.w.issueReconcileOwed.all {
				t.Fatalf("the failed standing-status read left %+v, want one keyed retry for %s", rig.w.issueReconcileOwed, reconcileWaiting)
			}
			if held := rig.w.admission.HoldsIssue(reconcileWaiting); held {
				t.Fatalf("%s was already held before the retry could see a Todo", reconcileWaiting)
			}

			delete(rig.client.logErrs, reconcileWaiting)
			todo := rig.client.move(t, reconcileWaiting, "status", func(issue *dispatch.IssueSummary) {
				issue.Status = "todo"
			})
			rig.w.reconcileOwed(t.Context())
			got := readIssue(t, rig.w.pool, reconcileWaiting)
			if held := rig.w.admission.HoldsIssue(reconcileWaiting); held != tc.relist {
				t.Fatalf("the retry saw Todo at revision %d and left a hold=%t and recorded revision %d, want hold=%t while the consumer is behind",
					todo.Seq, held, got.LastDispatchSeq, tc.relist)
			}
			want := todo.Seq
			if tc.relist {
				want = 1
			}
			if got.LastDispatchSeq != want {
				t.Fatalf("the retry recorded revision %d, want %d", got.LastDispatchSeq, want)
			}
		})
	}
}

func TestAnAdmissionWakeKeepsItsFreshReadUntilItIsTaken(t *testing.T) {
	t.Parallel()
	w := &workflowRuntime{issueReconcileWake: make(chan struct{}, 1)}
	w.wakeIssueReconcile(reconcileRunning)
	delete(w.issueReconcileOwed.issues, reconcileRunning)
	w.wakeTaskAdmission(reconcileWaiting)
	if catchUp, owed := w.issueReconcileOwed.issues[reconcileWaiting]; !owed || catchUp {
		t.Fatalf("the admission wake set owed=%t and catch-up=%t, want only an owed read", owed, catchUp)
	}

	w.keepIssueReconcileFresh()
	if !w.takeIssueReconcileFresh(reconcileWaiting) {
		t.Fatal("the queued admission read lost its freshness before it was taken")
	}
	if w.takeIssueReconcileFresh(reconcileWaiting) || w.takeIssueReconcileFresh(reconcileRunning) {
		t.Fatal("a taken or no longer owed read kept its freshness")
	}
}

func TestAStandingStatusReadLeavesEventsItCannotApply(t *testing.T) {
	t.Parallel()
	t.Run("history is unavailable", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		useStandingStatusWorker(t, rig)
		rig.client.move(t, reconcileRunning, "title", func(issue *dispatch.IssueSummary) {
			issue.Title = "The title Dispatch shows"
		})
		rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
			issue.Status = "needs_review"
		})
		rig.client.logErrs = map[string]error{reconcileRunning: errors.New("Dispatch history is unavailable")}

		left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		if got := readIssue(t, rig.w.pool, reconcileRunning); got.LastDispatchSeq != 1 || !left.issues[reconcileRunning] {
			t.Errorf("without history the record is at revision %d and retry is owed=%t, want revision 1 and a retry",
				got.LastDispatchSeq, left.issues[reconcileRunning])
		}

		delete(rig.client.logErrs, reconcileRunning)
		left = rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		got := readIssue(t, rig.w.pool, reconcileRunning)
		if got.LastDispatchSeq != 3 || got.DispatchStatus != "needs_review" || got.Title != "The title Dispatch shows" ||
			got.Phase != phase.Implementing || got.Status != "in_progress" || got.Generation != 1 || left.issues[reconcileRunning] {
			t.Fatalf("after complete history the record is at revision %d, Dispatch status %s, title %q, local phase %s and status %s, generation %d, retry owed=%t",
				got.LastDispatchSeq, got.DispatchStatus, got.Title, got.Phase, got.Status, got.Generation, left.issues[reconcileRunning])
		}
	})
	t.Run("a later status hides a park", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		useStandingStatusWorker(t, rig)
		controller := dispatch.Actor{Kind: "session", ID: "ses-controller"}
		park := rig.client.moveWith(t, reconcileRunning, "status", controller, map[string]any{
			"status_role": string(claim.RoleController),
		}, func(issue *dispatch.IssueSummary) {
			issue.Status = "backlog"
		})
		rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
			issue.Status = "needs_review"
		})
		later := rig.client.move(t, reconcileRunning, "title", func(issue *dispatch.IssueSummary) {
			issue.Title = "A later title"
		})

		rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
		if got := readIssue(t, rig.w.pool, reconcileRunning); got.LastDispatchSeq >= park.Seq {
			t.Fatalf("the status read advanced to revision %d before the park at revision %d applied", got.LastDispatchSeq, park.Seq)
		}
		hint := intake.IssueHint{Issue: reconcileRunning, Revision: later.Seq, Reload: true}
		if err := rig.w.taskIssues.reconcile(t.Context(), hint); err != nil {
			t.Fatalf("reload the root after the park: %v", err)
		}
		if got := readIssue(t, rig.w.pool, reconcileRunning); got.StoppedBy != reconcileRunning || got.StopSeq != park.Seq {
			t.Fatalf("the reload recorded stop by %q at revision %d, want %s at revision %d", got.StoppedBy, got.StopSeq, reconcileRunning, park.Seq)
		}
	})
	t.Run("a title edit while todo", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		useStandingStatusWorker(t, rig)
		if _, err := rig.w.pool.Exec(t.Context(), `update issues set dispatch_status = 'todo' where key = $1`, reconcileRunning); err != nil {
			t.Fatal(err)
		}
		rig.client.move(t, reconcileRunning, "title", func(issue *dispatch.IssueSummary) {
			issue.Status = "todo"
			issue.Title = "Renamed while Todo"
		})
		later := rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
			issue.Status = "needs_review"
		})
		left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		got := readIssue(t, rig.w.pool, reconcileRunning)
		if got.LastDispatchSeq != later.Seq || got.Title != "Renamed while Todo" || got.DispatchStatus != "needs_review" ||
			got.Status != "in_progress" || got.Phase != phase.Implementing || left.issues[reconcileRunning] {
			t.Fatalf("the title edit before the move left revision %d, title %q, Dispatch status %q, local status %q, phase %s, retry owed=%t",
				got.LastDispatchSeq, got.Title, got.DispatchStatus, got.Status, got.Phase, left.issues[reconcileRunning])
		}
	})
	t.Run("a session status still needs its event", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		useStandingStatusWorker(t, rig)
		session := dispatch.Actor{Kind: "session", ID: "another-session"}
		event := rig.client.moveBy(t, reconcileRunning, "status", session, func(issue *dispatch.IssueSummary) {
			issue.Status = "needs_review"
		})
		left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		got := readIssue(t, rig.w.pool, reconcileRunning)
		if got.LastDispatchSeq >= event.Seq || got.DispatchStatus != "in_progress" || left.issues[reconcileRunning] {
			t.Fatalf("a session's open status moved the record to revision %d and status %q, retry owed=%t",
				got.LastDispatchSeq, got.DispatchStatus, left.issues[reconcileRunning])
		}
	})
	t.Run("detail from a different project", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		useStandingStatusWorker(t, rig)
		board := rig.w.dispatch.(*standingStatusDispatch)
		board.detailProject = "OTHER"
		rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
			issue.Status = "needs_review"
			issue.Title = "Title from a different project"
		})
		left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		got := readIssue(t, rig.w.pool, reconcileRunning)
		if got.LastDispatchSeq != 1 || got.DispatchStatus != "in_progress" || got.Title != reconcileRunning || !left.issues[reconcileRunning] {
			t.Fatalf("a foreign detail left revision %d, status %q and title %q, retry owed=%t",
				got.LastDispatchSeq, got.DispatchStatus, got.Title, left.issues[reconcileRunning])
		}
	})
	t.Run("a link still needs its event", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		useStandingStatusWorker(t, rig)
		event := rig.client.linkPullRequest(t, reconcileRunning, "https://github.com/acme/widgets/pull/8")
		rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) {
			issue.Status = "needs_review"
		})

		rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
		if got := readIssue(t, rig.w.pool, reconcileRunning); got.LastDispatchSeq >= event.Seq {
			t.Errorf("the status read consumed revision %d before its link event was delivered", event.Seq)
		}
		if got := linksOf(t, rig, reconcileRunning); len(got) != 0 {
			t.Fatalf("the status read recorded links %+v before delivery", got)
		}
		rig.consume(t, event)
		linked(t, rig, reconcileRunning, "the stored link event's delivery", linkedPull{Repo: "acme/widgets", Number: 8})
	})
	t.Run("uncovered child history reaches the fold", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		useStandingStatusWorker(t, rig)
		const child = "CAPTURE-964"
		parent := reconcileRunning
		rig.w.dispatch.(*standingStatusDispatch).taskBindings = map[string]string{child: "default/child"}
		local := closedOnChecksRecord(2)
		local.Key, local.Tree, local.Parent, local.Project = child, parent, &parent, "CAPTURE"
		local.Title, local.Repo, local.DefaultBranch, local.GitHubRepo = child, "acme/widgets", "main", "acme/widgets"
		local.HandedOver, local.Generation, local.Rank = true, 1, "C"
		putOutboxIssue(t, rig.w.pool, rig.w.records, local)
		rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{
			Key: child, Parent: &parent, Title: child, Status: "needs_review", Rank: "C", HandedOver: true,
			LastSeq: 4, ResolvedRepo: "acme/widgets",
		})
		first := nativeStatusMove(child, 1, aPerson, "testing", map[string]any{
			"parent": parent, "changed": []string{"title"},
		})
		close := issueEvent(child, 2, "issue.closed", aPerson, map[string]any{
			"key": child, "parent": parent, "status": record.DoneStatus, "closed_at": local.ClosedOnChecksAt,
			"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
		})
		todo := nativeStatusMove(child, 3, aPerson, "todo", map[string]any{
			"parent": parent, "changed": []string{"status", "closed_at"},
		})
		current := nativeStatusMove(child, 4, aPerson, "needs_review", map[string]any{"parent": parent})
		rig.client.logs = map[string][]json.RawMessage{child: {first, close, current}}
		todoID := intake.DispatchEventID(1003)
		receivedTodo := func() bool {
			t.Helper()
			applied, err := intake.Applied(t.Context(), rig.w.pool, "dispatch", []string{todoID})
			if err != nil {
				t.Fatal(err)
			}
			return applied[todoID]
		}
		left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{child})
		if got := readIssue(t, rig.w.pool, child); got.LastDispatchSeq != 2 || got.Generation != 1 || receivedTodo() {
			t.Fatalf("an incomplete event range changed the child at revision %d, generation %d", got.LastDispatchSeq, got.Generation)
		}
		_, _, logs := rig.client.reads()
		if logs[child] != 2 || left.issues[child] || rig.w.taskIssues.retryReads[child] != 4 {
			t.Errorf("the gap gave %d history reads, listing retry owed=%t, reload revision=%d; want a standing read and a child fold that queues revision 4",
				logs[child], left.issues[child], rig.w.taskIssues.retryReads[child])
		}

		rig.client.logs[child] = []json.RawMessage{first, close, todo, current}
		rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{child})
		if got := readIssue(t, rig.w.pool, child); got.Generation != 2 || got.ReadmittedSeq != 3 || !receivedTodo() {
			t.Fatalf("the complete range left the child at generation %d, readmitted at %d, and Todo applied=%t, want generation 2 and applied Todo 3",
				got.Generation, got.ReadmittedSeq, receivedTodo())
		}
	})
}

type standingStatusDispatch struct {
	*droppingDispatch
	dispatch.TaskIssueClient
	detailProject  string
	taskBindings   map[string]string
	beforeSnapshot func()
}

func (d *standingStatusDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := d.droppingDispatch.IssueRow(ctx, key)
	if err == nil && d.detailProject != "" {
		row.Project = d.detailProject
	}
	return row, err
}

func (d *standingStatusDispatch) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if before := d.beforeSnapshot; before != nil {
		d.beforeSnapshot = nil
		before()
	}
	row, err := d.droppingDispatch.IssueRow(ctx, key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: row.Key, Project: row.Project, Revision: row.LastSeq, Status: row.Status,
		Open: row.Status != record.DoneStatus, Labeled: row.HandedOver,
		Admission: dispatch.WorkflowAdmission{Rank: &row.Rank, Eligible: row.HandedOver && !dispatch.Parked(row.Status)},
	}
	if task := d.taskBindings[row.Key]; task != "" && row.Parent != nil {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: *row.Parent, TaskKey: task}
	}
	return snapshot, nil
}

func (d *standingStatusDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return childrenIn(d.listed, parent), nil
}

func useStandingStatusWorker(t *testing.T, rig *issueReconcileRig) {
	t.Helper()
	w := rig.w
	board := &standingStatusDispatch{droppingDispatch: rig.client}
	w.dispatch, w.life = board, t.Context()
	w.bootStore = openOutboxStore(t, w.pool)
	w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	queue, err := newTaskIssueQueue(w, board, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = t.Context(), w.handlers
	w.taskIssues = queue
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
		given := control.giveUpEvent(t, control.client.move(t, reconcileUnrecorded, "status", todo), 11, true)
		control.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileUnrecorded})
		control.replay(t, given)
		if got := readIssue(t, control.w.pool, reconcileUnrecorded); got == nil || got.DispatchStatus != "todo" {
			t.Fatalf("%s after the control's replay of its todo = %+v, want it recorded at Dispatch's todo: the control cannot fail", reconcileUnrecorded, got)
		}
	})

	rig := newIssueReconcileRig(t)
	unrecordedRoot(t, rig)
	given := rig.giveUpEvent(t, rig.client.move(t, reconcileUnrecorded, "status", todo), 11, true)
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

func recordedPriorities(t *testing.T, rig *issueReconcileRig, key, after string, want record.Priority) {
	t.Helper()
	got := readIssue(t, rig.w.pool, key)
	if got == nil {
		t.Fatalf("nothing read of %s after %s: its record is missing, so this case decides nothing", key, after)
	}
	if got.Priority != want || !got.Resolved.Known || got.Resolved.Priority != want {
		t.Fatalf("%s after %s records own %s and resolved %s (known %t), want %s for both",
			key, after, got.Priority, got.Resolved.Priority, got.Resolved.Known, want)
	}
}

func takePriorityEvent(t *testing.T, rig *issueReconcileRig, key string, seq int64) {
	t.Helper()
	hint := intake.IssueHint{Issue: key, Revision: seq, Event: 1000 + seq, Kind: "issue.updated", Priority: true}
	if err := rig.w.recordEventPriorities(t.Context(), dispatch.WorkflowSnapshot{Issue: key, Revision: seq}, hint, rig.w.dispatch.IssueEvent); err != nil {
		t.Fatalf("record the priorities of the event of %s at %d: %v", key, seq, err)
	}
}

func listingOfP1(t *testing.T, key string) (*issueReconcileRig, *listingThenHook) {
	t.Helper()
	rig := newIssueReconcileRig(t)
	hooked := &listingThenHook{droppingDispatch: rig.client}
	queue, err := newTaskIssueQueue(rig.w, hooked, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatalf("open the task issue queue: %v", err)
	}
	queue.life = t.Context()
	rig.w.taskIssues = queue
	rig.w.dispatch = hooked
	rig.client.showPriority(key, 1)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	recordedPriorities(t, rig, key, "a listing that shows P1", record.P1)
	return rig, hooked
}

type hookedRecords struct {
	record.Store
	afterSlots, beforeConfirm func()
}

func runOnce(hook *func()) {
	if run := *hook; run != nil {
		*hook = nil
		run()
	}
}

func (h *hookedRecords) Slots(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
	defer runOnce(&h.afterSlots)
	return h.Store.Slots(ctx, tx)
}

func (h *hookedRecords) ConfirmPriority(ctx context.Context, tx pgx.Tx, shown record.Issue) (bool, error) {
	runOnce(&h.beforeConfirm)
	return h.Store.ConfirmPriority(ctx, tx, shown)
}

func reconcileWithHooks(t *testing.T, rig *issueReconcileRig, hooks *hookedRecords) {
	t.Helper()
	hooks.Store, rig.w.records = rig.w.records, hooks
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	if hooks.afterSlots != nil || hooks.beforeConfirm != nil {
		t.Fatal("the listing did not reach the place where another writer commits, so this case decides nothing")
	}
}

// An event and a listing commit in any order, and either can be the newer read of Dispatch. Dispatch shows P1, then P0, then
// in three of the cases P1 again or P2.
func TestThePriorityOfTheNewerRevisionStandsInEveryOrder(t *testing.T) {
	t.Parallel()
	for name, commit := range map[string]func(t *testing.T, rig *issueReconcileRig, hooked *listingThenHook, key string) record.Priority{
		"an older event commits after a newer listing read the record and before it locks": func(t *testing.T, rig *issueReconcileRig, _ *listingThenHook, key string) record.Priority {
			older := rig.client.showPriority(key, 0)
			rig.client.showPriority(key, 1)
			reconcileWithHooks(t, rig, &hookedRecords{beforeConfirm: func() {
				takePriorityEvent(t, rig, key, older)
				recordedPriorities(t, rig, key, "the older event", record.P0)
			}})
			return record.P1
		},
		"an older event commits after a newer listing": func(t *testing.T, rig *issueReconcileRig, _ *listingThenHook, key string) record.Priority {
			older := rig.client.showPriority(key, 0)
			rig.client.showPriority(key, 1)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			takePriorityEvent(t, rig, key, older)
			return record.P1
		},
		"a newer event commits while an older listing is read": func(t *testing.T, rig *issueReconcileRig, hooked *listingThenHook, key string) record.Priority {
			hooked.after = func() { takePriorityEvent(t, rig, key, rig.client.showPriority(key, 0)) }
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			if hooked.after != nil {
				t.Fatal("the pass read no listing, so no event committed during it and this case decides nothing")
			}
			return record.P0
		},
		"a newer listing commits after an event": func(t *testing.T, rig *issueReconcileRig, _ *listingThenHook, key string) record.Priority {
			takePriorityEvent(t, rig, key, rig.client.showPriority(key, 0))
			rig.client.showPriority(key, 2)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			return record.P2
		},
	} {
		for state, key := range map[string]string{"a running issue": reconcileRunning, "a queued issue": reconcileWaiting} {
			t.Run(name+"/"+state, func(t *testing.T) {
				t.Parallel()
				rig, hooked := listingOfP1(t, key)
				want := commit(t, rig, hooked, key)
				recordedPriorities(t, rig, key, "both committed", want)
			})
		}
	}
}

// The listing read the record of the issue while the issue stood in backlog, and shows a priority that is newer than the move
// to todo that commits meanwhile.
func TestAListingRecordsThePriorityOfAnIssueThatComesBackWhileItIsRead(t *testing.T) {
	t.Parallel()
	rig, _ := listingOfP1(t, reconcileWaiting)
	rig.deliver(t, "backlog", rig.client.move(t, reconcileWaiting, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }))
	if got := readIssue(t, rig.w.pool, reconcileWaiting); !record.OutOfWorkflow(got.Status) {
		t.Fatalf("%s after its backlog stands at %s, want it out of the workflow", reconcileWaiting, got.Status)
	}
	todo := rig.client.move(t, reconcileWaiting, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
	rig.client.moveBy(t, reconcileWaiting, "status", aSession, func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" })
	rig.client.showPriority(reconcileWaiting, 0)

	reconcileWithHooks(t, rig, &hookedRecords{afterSlots: func() {
		if err := store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.NewStore().ResumeStopped(ctx, tx, reconcileWaiting)
			return err
		}); err != nil {
			t.Errorf("clear the stop of %s, as the issue worker does with the person's todo: %v", reconcileWaiting, err)
		}
		rig.deliver(t, intake.DispatchEventID(1000+todo.Seq), todo)
		if got := readIssue(t, rig.w.pool, reconcileWaiting); record.OutOfWorkflow(got.Status) || got.Priority == record.P0 {
			t.Errorf("%s after its todo stands at %s with %s, want it in the workflow and not at P0", reconcileWaiting, got.Status, got.Priority)
		}
	}})

	recordedPriorities(t, rig, reconcileWaiting, "the listing that shows P0", record.P0)
}

func TestAHeldFirstTodoDoesNotAdmitARootClosedMeanwhile(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-970"
	for _, tc := range []struct {
		name              string
		delivered         bool
		releaseDuringRead bool
	}{
		{name: "the close is given up too"},
		{name: "catch-up releases during the close read", releaseDuringRead: true},
		{name: "control: the close is delivered", delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newNativeIssueReconcileRig(t)
			todo := dispatch.IssueSummary{
				Key: key, Title: key, Status: "todo", HandedOver: true, Rank: "C", ResolvedRepo: "acme/widgets", LastSeq: 1,
			}
			rig.client.mu.Lock()
			rig.client.listed = append(rig.client.listed, todo)
			rig.client.mu.Unlock()
			rig.client.seedHistory(todo)

			rig.leaveUnread(t)
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{key})
			rig.settleNativeAdmission(t)
			if got, held := readIssue(t, rig.w.pool, key), rig.w.admission.HoldsIssue(key); got != nil || !held {
				t.Fatalf("%s after the first todo read: record %+v, held=%t; want the unrecorded root held", key, got, held)
			}

			closed := rig.client.move(t, key, "status", func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus })
			if tc.delivered {
				rig.consume(t, closed)
			} else {
				rig.giveUp(t, closed, 12)
				takeLaterEvent := func() {
					rig.consume(t, rig.client.move(t, reconcileWaiting, "title", func(summary *dispatch.IssueSummary) {
						summary.Title = "An edit after the give-up"
					}))
				}
				var hooks *hookedRecords
				if tc.releaseDuringRead {
					takeLaterEvent()
					hooks = &hookedRecords{Store: rig.w.records, afterSlots: func() { rig.finishCatchUp(t, key) }}
					rig.w.records = hooks
				}
				if owed := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{key}); owed.all || len(owed.issues) != 0 {
					t.Fatalf("the recovery read of %s at Done still owes %+v", key, owed)
				}
				rig.settleNativeAdmission(t)
				if hooks == nil {
					takeLaterEvent()
				} else if hooks.afterSlots != nil {
					t.Fatal("the close read never reached the hold release")
				}
			}
			rig.finishCatchUp(t, key)

			if got := readIssue(t, rig.w.pool, key); got != nil && (got.Status != record.DoneStatus || got.LastDispatchSeq < closed.Seq) {
				t.Errorf("%s closed at Dispatch revision %d but stands at %s/%s revision %d after catch-up; want it unrecorded or closed",
					key, closed.Seq, got.Phase, got.Status, got.LastDispatchSeq)
			}
		})
	}
}
