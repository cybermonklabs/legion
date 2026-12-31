package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func backlogGiveUp(t *testing.T, rig *backlogStopRig, event intake.DispatchIssue, streamSeq uint64) record.IntakeFailure {
	t.Helper()
	id := 1000 + event.Seq
	raw, found, err := rig.client.IssueEvent(t.Context(), event.Key, id)
	if err != nil || !found {
		t.Fatalf("read stored event %d of %s: found %t, error %v", id, event.Key, found, err)
	}
	subject, envelope, eventID := reconcileEnvelope(t, event.Key, event.Type, id, raw)
	return storeReconcileGiveUp(t, rig.w, event.Key, subject, envelope, eventID, streamSeq)
}

func newBacklogGiveUps(t *testing.T, rig *backlogStopRig) *intake.GiveUps {
	t.Helper()
	w := rig.w
	spec := intake.ConsumerSpec{Project: w.dispatchProject, Logger: w.log, ReadDispatchEvent: rig.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the give-up replay of a native issue"),
		PrepareRepository:        w.prepareRepository}
	w.taskIssues.configureIntake(&spec)
	replays, err := intake.NewGiveUps(intake.Records{Pool: w.pool, Spec: spec, Held: w.admission.HoldsIssue},
		admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)...)
	if err != nil {
		t.Fatal(err)
	}
	return replays
}

func requireBacklogReplay(t *testing.T, replays *intake.GiveUps, given record.IntakeFailure, want intake.ReplayOutcome) {
	t.Helper()
	answer, err := replays.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil {
		t.Fatalf("replay of give-up %d: %v", given.ID, err)
	}
	if answer.Remaining != 0 || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != want {
		t.Fatalf("replay of give-up %d = %+v, want %s and no give-up left", given.ID, answer, want)
	}
}

func applyReconcileAdmissionPass(t *testing.T, rig *backlogStopRig, eventID string) {
	t.Helper()
	if _, err := rig.w.applyOwedAdmissionPass(t.Context(), eventID, intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("apply the admission pass after the listing: %v", err)
	}
	rig.settle(t)
}

func TestAReplayOfAMoveALevelReadPassedStopsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		read   bool
		behind bool
	}{
		{name: "replay alone"},
		{name: "a level read with the consumer caught up", read: true},
		{name: "a level read with the consumer behind", read: true, behind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newBacklogStopRig(t, true)
			move := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
			given := backlogGiveUp(t, rig, move, 11)
			if tc.read {
				rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("in_progress"))
				if tc.behind {
					leaveUnreadBacklogNotification(t, rig)
				} else if position, err := rig.w.consumers.DispatchPosition(t.Context(), intake.NoBarrier()); err != nil || !position.Idle {
					t.Fatalf("Dispatch consumer = %+v, %v, want it caught up before the level read", position, err)
				}
				rig.giveUp(t, backlogStopRoot)
			}
			before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			if before.Phase != phase.Implementing || !before.Slot || before.DispatchStatus != "in_progress" || before.LastDispatchSeq != 1 {
				t.Fatalf("%s before replay = %+v, want it at work with a slot and Dispatch's in_progress at 1", backlogStopRoot, before)
			}
			requireBacklogReplay(t, newBacklogGiveUps(t, rig), given, intake.ReplayApplied)
			if after := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); after != before {
				t.Fatalf("%s after replay = %+v, want its running state kept at %+v", backlogStopRoot, after, before)
			}
			rig.client.noWrites(t)
		})
	}
}

func leaveUnreadBacklogNotification(t *testing.T, rig *backlogStopRig) {
	t.Helper()
	sent, err := rig.stream.Publish(t.Context(), "notifications.dispatch.issue.CAPTURE-999.issue.updated",
		[]byte(`{"seq":1,"type":"issue.updated","payload":{"status":"todo"}}`))
	if err != nil {
		t.Fatalf("publish an unread Dispatch event: %v", err)
	}
	position, err := rig.w.consumers.DispatchPosition(t.Context(), intake.NoBarrier())
	if err != nil || position.Idle || position.AckFloorStream >= int64(sent.Sequence) {
		t.Fatalf("Dispatch consumer = %+v, %v, want the event at stream sequence %d still unread", position, err, sent.Sequence)
	}
}

func TestAGiveUpReadDoesNotHoldAReopenedRootForReplay(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	closed := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(record.DoneStatus))
	given := backlogGiveUp(t, rig, closed, 11)
	rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
	leaveUnreadBacklogNotification(t, rig)
	rig.giveUp(t, backlogStopRoot)
	if rig.w.admission.HoldsIssue(backlogStopRoot) {
		t.Fatalf("the give-up read held %s before the owed admission pass", backlogStopRoot)
	}
	applyReconcileAdmissionPass(t, rig, "reopened-root")
	before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
	if before.Phase != phase.Implementing || before.Status != "in_progress" || before.DispatchStatus != "todo" || before.LastDispatchSeq != 3 || !before.Slot {
		t.Fatalf("%s after the give-up read = %+v, want the newer Todo recorded and current work kept", backlogStopRoot, before)
	}
	requireBacklogReplay(t, newBacklogGiveUps(t, rig), given, intake.ReplayApplied)
	if after := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); after != before {
		t.Fatalf("%s after replay of the old close = %+v, want the newer state %+v", backlogStopRoot, after, before)
	}
}

func TestEachWakeReadsWhatItsLossOwes(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
	rig.client.move(t, backlogStopWaiting, "labels", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.HandedOver = false })
	rig.giveUp(t, backlogStopRoot)
	if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); got.DispatchStatus != "backlog" || got.Slot {
		t.Fatalf("%s after its give-up read = %+v, want it stopped at Backlog with no slot", backlogStopRoot, got)
	}
	if got := backlogStopViewOf(t, rig.w.pool, backlogStopWaiting); !got.HandedOver || got.LastDispatchSeq != 1 {
		t.Fatalf("%s after the other root's give-up read = %+v, want its label kept at revision 1", backlogStopWaiting, got)
	}
	listings, reads := rig.client.reconcileReads()
	if listings != 0 || len(reads) != 1 || reads[backlogStopRoot] == 0 {
		t.Fatalf("the give-up made %d listings and read %v, want it to read only %s", listings, reads, backlogStopRoot)
	}
	var spec intake.ConsumerSpec
	rig.w.taskIssues.configureIntake(&spec)
	spec.DispatchGap()
	if !rig.w.owesIssueReconcile() {
		t.Fatal("the Dispatch gap queued no issue reconciliation")
	}
	rig.settle(t)
	if got := backlogStopViewOf(t, rig.w.pool, backlogStopWaiting); got.HandedOver || got.LastDispatchSeq != 2 {
		t.Fatalf("%s after the gap's listing = %+v, want the label removal at revision 2", backlogStopWaiting, got)
	}
	if listings, reads := rig.client.reconcileReads(); listings != 1 || rig.w.owesIssueReconcile() {
		t.Fatalf("after the gap: %d listings, issue reads %v, reconcile owed %t, want one listing to settle the gap", listings, reads, rig.w.owesIssueReconcile())
	}
}

type backlogHistoryProbe struct {
	*backlogStopDispatch
	before func(context.Context, string) error
}

func (d *backlogHistoryProbe) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if err := d.before(ctx, key); err != nil {
		return nil, err
	}
	return d.backlogStopDispatch.EventsAfter(ctx, key, after)
}

func (d *backlogHistoryProbe) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	if err := d.before(ctx, key); err != nil {
		return dispatch.EventPage{}, err
	}
	return d.backlogStopDispatch.EventsPage(ctx, key, after)
}

func TestALostTodoOnARunningRootIsRecordedOnceWithItsStatusKept(t *testing.T) {
	t.Parallel()
	for _, boot := range []bool{false, true} {
		t.Run(map[bool]string{false: "give-up read", true: "boot listing"}[boot], func(t *testing.T) {
			rig := newBacklogStopRig(t, true)
			var reads atomic.Int64
			rig.w.dispatch = &backlogHistoryProbe{rig.client, func(_ context.Context, key string) error {
				if key == backlogStopRoot {
					reads.Add(1)
				}
				return nil
			}}
			original := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			if boot {
				if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
					t.Fatalf("boot admission listing: %v", err)
				}
				rig.settle(t)
			} else {
				rig.giveUp(t, backlogStopRoot)
			}
			if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); got != original {
				t.Fatalf("%s before the admission pass = %+v, want the listing to leave its running state %+v until admission", backlogStopRoot, got, original)
			}
			applyReconcileAdmissionPass(t, rig, "listed-todo")
			before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			if before.Phase != phase.Implementing || before.Status != "in_progress" || before.DispatchStatus != "todo" || before.LastDispatchSeq != 2 || !before.Slot {
				t.Fatalf("%s after the listing = %+v, want Dispatch's Todo at revision 2 and the running slot kept", backlogStopRoot, before)
			}
			initialReads := reads.Load()
			if initialReads == 0 {
				t.Fatal("the listing recorded Todo without reading the root's history")
			}
			for range 2 {
				rig.giveUp(t, backlogStopRoot)
			}
			if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); got != before || reads.Load() != initialReads {
				t.Fatalf("%s after repeated reads = %+v and %d history reads, want %+v and %d history reads", backlogStopRoot, got, reads.Load(), before, initialReads)
			}
		})
	}
}

func TestASlowLogReadDoesNotStarveTheReconcile(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	bounds := productionAppCalls()
	bounds.attempt = 50 * time.Millisecond
	rig.w.appCalls = &bounds
	var completed atomic.Bool
	rig.w.dispatch = &backlogHistoryProbe{rig.client, func(ctx context.Context, key string) error {
		if key != backlogStopRoot {
			return nil
		}
		timer := time.NewTimer(3 * bounds.attempt)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			err := ctx.Err()
			completed.Store(err == nil)
			return err
		}
	}}
	rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); !completed.Load() || got.DispatchStatus != "backlog" || got.Slot || left.all || len(left.issues) != 0 {
		t.Fatalf("%s after reconciliation = %+v, slow history read completed: %t, reads owed: %+v, want Backlog applied and its slot released", backlogStopRoot, got, completed.Load(), left)
	}
}

func TestAnIssueTheListingLeftOutIsOwedAgain(t *testing.T) {
	t.Parallel()
	for _, rename := range []bool{false, true} {
		t.Run(map[bool]string{false: "an omitted Backlog move", true: "an omitted rename at Todo"}[rename], func(t *testing.T) {
			rig := newBacklogStopRig(t, true)
			const title = "renamed in Dispatch"
			var missed intake.DispatchIssue
			if rename {
				rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
				rig.giveUp(t, backlogStopRoot)
				applyReconcileAdmissionPass(t, rig, "todo-before-rename")
				missed = rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = title })
			} else {
				missed = rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
			}
			before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			var failed atomic.Bool
			rig.w.dispatch = &backlogHistoryProbe{rig.client, func(_ context.Context, key string) error {
				if key == backlogStopRoot && !failed.Swap(true) {
					return &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "history unavailable"}
				}
				return nil
			}}
			rig.w.wakeIssueReconcile(backlogStopRoot)
			rig.w.reconcileOwed(t.Context())
			queue := rig.w.taskIssues
			queue.mu.Lock()
			owed, owedCount := queue.retryReads[backlogStopRoot], len(queue.retryReads)
			queue.mu.Unlock()
			if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); !failed.Load() || got != before || owed != missed.Seq || owedCount != 1 {
				t.Fatalf("%s after its failed history read = %+v, %d retries, root revision %d, want %+v and one retry at %d", backlogStopRoot, got, owedCount, owed, before, missed.Seq)
			}
			rig.settle(t)
			applyReconcileAdmissionPass(t, rig, "after-retry")
			got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			if rename {
				if got.Title != title || got.LastDispatchSeq != 3 || !got.Slot || got.Phase != phase.Implementing {
					t.Fatalf("%s after the owed read = %+v, want the rename at revision 3 and current work kept", backlogStopRoot, got)
				}
			} else if got.DispatchStatus != "backlog" || got.LastDispatchSeq != 2 || got.Slot {
				t.Fatalf("%s after the owed read = %+v, want Backlog at revision 2 and no slot", backlogStopRoot, got)
			}
		})
	}
}

type reconciledRun struct {
	phase                               phase.Phase
	status, dispatchStatus, stoppedBy   string
	generation                          uint64
	dispatchSeq, readmittedSeq, stopSeq int64
}

func reconciledRunOf(t *testing.T, rig *backlogStopRig, key string) reconciledRun {
	t.Helper()
	row := readIssue(t, rig.w.pool, key)
	if row == nil {
		t.Fatalf("no stored issue %s", key)
	}
	return reconciledRun{
		phase: row.Phase, status: row.Status, dispatchStatus: row.DispatchStatus, stoppedBy: row.StoppedBy,
		generation: row.Generation, dispatchSeq: row.LastDispatchSeq, readmittedSeq: row.ReadmittedSeq, stopSeq: row.StopSeq,
	}
}

func readReconcileIssue(t *testing.T, rig *backlogStopRig, key string) {
	t.Helper()
	_, before := rig.client.reconcileReads()
	rig.giveUp(t, key)
	_, after := rig.client.reconcileReads()
	if after[key] <= before[key] {
		t.Fatalf("the give-up did not read %s: reads before %v, after %v", key, before, after)
	}
}

func TestAStoppedRootsTodoTheReconcileReadPastALaterEditResumesItOnItsEvent(t *testing.T) {
	t.Parallel()
	t.Run("retitle and two stored copies of the Todo", func(t *testing.T) {
		rig := newBacklogStopRig(t, true)
		rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
		todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
		first := backlogGiveUp(t, rig, todo, 11)
		second := backlogGiveUp(t, rig, todo, 12)
		if first.ID == second.ID {
			t.Fatalf("the two deliveries share give-up record %d", first.ID)
		}
		retitle := rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" })
		readReconcileIssue(t, rig, backlogStopRoot)
		resumed := reconciledRunOf(t, rig, backlogStopRoot)
		if resumed.phase != phase.Admitted || resumed.status != "todo" || resumed.dispatchStatus != "todo" ||
			resumed.generation != 2 || resumed.readmittedSeq != todo.Seq || resumed.stoppedBy != "" {
			t.Fatalf("the read before any delivery left %+v, want the next generation admitted on Todo at %d", resumed, todo.Seq)
		}
		readReconcileIssue(t, rig, backlogStopRoot)
		replays := newBacklogGiveUps(t, rig)
		requireBacklogReplay(t, replays, first, intake.ReplayAlreadyApplied)
		requireBacklogReplay(t, replays, second, intake.ReplayAlreadyApplied)
		var closed *record.IntakeGiveUpClosedError
		if _, err := replays.Replay(t.Context(), record.IntakeSelector{ID: first.ID}, "operator"); !errors.As(err, &closed) || closed.How != record.IntakeAlreadyApplied {
			t.Fatalf("the next replay of give-up %d = %v, want its closed already-applied result", first.ID, err)
		}
		rig.receive(t, todo)
		rig.receive(t, retitle)
		if got := reconciledRunOf(t, rig, backlogStopRoot); got != resumed {
			t.Fatalf("the second read, replays and late events left %+v, want the recovered run %+v", got, resumed)
		}
	})
	for _, laterStatus := range []string{"in_progress", "backlog"} {
		t.Run(laterStatus, func(t *testing.T) {
			run := func(t *testing.T, readFirst bool) reconciledRun {
				t.Helper()
				rig := newBacklogStopRig(t, true)
				rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
				stopped := reconciledRunOf(t, rig, backlogStopRoot)
				if stopped.stoppedBy != backlogStopRoot || stopped.generation != 1 {
					t.Fatalf("after the first Backlog = %+v, want the root stopped in generation 1", stopped)
				}
				todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
				later := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(laterStatus))
				beforeDelivery := stopped
				if laterStatus == "backlog" {
					beforeDelivery.stopSeq, beforeDelivery.dispatchSeq = later.Seq, later.Seq
				}
				if readFirst {
					for range 2 {
						readReconcileIssue(t, rig, backlogStopRoot)
						if got := reconciledRunOf(t, rig, backlogStopRoot); got != beforeDelivery {
							t.Fatalf("the read before delivery left %+v, want %+v", got, beforeDelivery)
						}
					}
				}
				rig.receive(t, later)
				rig.receive(t, todo)
				want := beforeDelivery
				if laterStatus == "in_progress" {
					want = reconciledRun{phase: phase.Admitted, status: "todo", dispatchStatus: "todo", generation: 2,
						dispatchSeq: todo.Seq, readmittedSeq: todo.Seq}
				}
				got := reconciledRunOf(t, rig, backlogStopRoot)
				if got != want {
					t.Fatalf("after the later %s and the Todo = %+v, want %+v", laterStatus, got, want)
				}
				return got
			}
			var control reconciledRun
			if !t.Run("notifications alone", func(t *testing.T) { control = run(t, false) }) {
				return
			}
			t.Run("two give-up reads first", func(t *testing.T) {
				if got := run(t, true); got != control {
					t.Fatalf("the reads and notifications left %+v, want the delivery-only state %+v", got, control)
				}
			})
		})
	}
}

func TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-972"
	controls := make(map[string]reconciledRun)
	for _, readFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "event first", true: "give-up read first"}[readFirst], func(t *testing.T) {
			for _, key := range []string{child, backlogStopRoot} {
				t.Run(key, func(t *testing.T) {
					rig := newBacklogStopRig(t, true)
					parent := backlogStopRoot
					if key == child {
						// This fixture starts after the child has received its inherited stop.
						putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: parent, Parent: &parent, Project: "CAPTURE", Title: child,
							Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "in_progress", Rank: "C",
							LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
						seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
							if _, err := records.MarkStoppedBy(ctx, tx, []string{child}, parent, record.StopActorDispatch); err != nil {
								return err
							}
							_, err := records.HoldStopSeq(ctx, tx, child, parent, 1)
							return err
						})
						rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: child, Parent: &parent, Title: child,
							Status: "in_progress", Rank: "C", LastSeq: 1, ResolvedRepo: "acme/widgets"})
					} else {
						rig.receive(t, rig.client.move(t, parent, "status", backlogStopPerson, backlogStopTo("backlog")))
					}
					stopped := reconciledRunOf(t, rig, key)
					if stopped.stoppedBy != parent || stopped.generation != 1 || stopped.phase != phase.Done {
						t.Fatalf("premise: %s = %+v, want it stopped by %s in generation 1", key, stopped, parent)
					}
					actor := dispatch.Actor{Kind: "session", ID: "ses-controller"}
					fields := map[string]any{"status_role": string(claim.RoleController)}
					todo := rig.client.moveWith(t, key, "status", actor, fields, backlogStopTo("todo"))
					later := rig.client.move(t, key, "status", backlogStopPerson, backlogStopTo("in_progress"))
					if readFirst {
						readReconcileIssue(t, rig, key)
						if got := reconciledRunOf(t, rig, key); got != stopped {
							t.Fatalf("%s after the read before its Todo arrived = %+v, want the stop left at %+v", key, got, stopped)
						}
					}
					rig.receive(t, todo)
					afterTodo := reconciledRunOf(t, rig, key)
					if key == child {
						want := reconciledRun{phase: phase.Admitted, status: "todo", dispatchStatus: "todo", generation: 2,
							dispatchSeq: todo.Seq, readmittedSeq: todo.Seq}
						if afterTodo != want {
							t.Fatalf("%s after the controller's Todo = %+v, want %+v", key, afterTodo, want)
						}
					} else if afterTodo.phase != stopped.phase || afterTodo.status != stopped.status ||
						afterTodo.stoppedBy != stopped.stoppedBy || afterTodo.stopSeq != stopped.stopSeq ||
						afterTodo.generation != stopped.generation {
						t.Fatalf("%s after the controller's Todo = %+v, want the root's stop and generation kept from %+v", key, afterTodo, stopped)
					}
					rig.receive(t, later)
					afterLater := reconciledRunOf(t, rig, key)
					rig.receive(t, todo)
					if got := reconciledRunOf(t, rig, key); got != afterLater {
						t.Fatalf("%s after duplicate Todo = %+v, want the state after the later edit %+v", key, got, afterLater)
					}
					if !readFirst {
						controls[key] = afterLater
					} else if want, ok := controls[key]; !ok || afterLater != want {
						t.Fatalf("%s after the read and both notifications = %+v, want the event-only control %+v (ran: %t)", key, afterLater, want, ok)
					}
				})
			}
		})
	}
}
