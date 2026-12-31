package daemon

import (
	"context"
	"encoding/json"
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

func backlogGiveUp(t *testing.T, rig *backlogStopRig, event intake.DispatchIssue) record.IntakeFailure {
	t.Helper()
	id := 1000 + event.Seq
	raw, found, err := rig.client.IssueEvent(t.Context(), event.Key, id)
	if err != nil || !found {
		t.Fatalf("read stored event %d of %s: found %t, error %v", id, event.Key, found, err)
	}
	subject, envelope, eventID := reconcileEnvelope(t, event.Key, event.Type, id, raw)
	return storeReconcileGiveUp(t, rig.w, event.Key, subject, envelope, eventID, 11)
}

func replayBacklogGiveUp(t *testing.T, rig *backlogStopRig, given record.IntakeFailure) {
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
	answer, err := replays.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil {
		t.Fatalf("replay of give-up %d: %v", given.ID, err)
	}
	if answer.Remaining != 0 || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied {
		t.Fatalf("replay of give-up %d = %+v, want its replay applied and no give-up left", given.ID, answer)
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
	for _, reread := range []bool{false, true} {
		t.Run(map[bool]string{false: "replay alone", true: "a level read before replay"}[reread], func(t *testing.T) {
			rig := newBacklogStopRig(t, true)
			move := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
			given := backlogGiveUp(t, rig, move)
			wantRevision := int64(1)
			if reread {
				rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("in_progress"))
				rig.giveUp(t, backlogStopRoot)
			}
			before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			if before.Phase != phase.Implementing || !before.Slot || before.DispatchStatus != "in_progress" || before.LastDispatchSeq != wantRevision {
				t.Fatalf("%s before replay = %+v, want it at work with a slot and Dispatch's in_progress at %d", backlogStopRoot, before, wantRevision)
			}
			replayBacklogGiveUp(t, rig, given)
			if after := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); after != before {
				t.Fatalf("%s after replay = %+v, want its running state kept at %+v", backlogStopRoot, after, before)
			}
			rig.client.noWrites(t)
		})
	}
}

func TestAGiveUpReadDoesNotHoldAReopenedRootForReplay(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	closed := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(record.DoneStatus))
	given := backlogGiveUp(t, rig, closed)
	rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
	if _, err := rig.stream.Publish(t.Context(), "notifications.dispatch.issue.CAPTURE-999.issue.updated",
		[]byte(`{"seq":1,"type":"issue.updated","payload":{"status":"todo"}}`)); err != nil {
		t.Fatalf("publish an unread Dispatch event: %v", err)
	}
	rig.giveUp(t, backlogStopRoot)
	applyReconcileAdmissionPass(t, rig, "reopened-root")
	before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
	if before.Phase != phase.Implementing || before.Status != "in_progress" || before.DispatchStatus != "todo" || before.LastDispatchSeq != 3 || !before.Slot {
		t.Fatalf("%s after the give-up read = %+v, want the newer Todo recorded and current work kept", backlogStopRoot, before)
	}
	replayBacklogGiveUp(t, rig, given)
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
	rig.client.mu.Lock()
	listings, waitingReads := rig.client.listings, rig.client.rowReads[backlogStopWaiting]
	rig.client.mu.Unlock()
	if listings != 0 || waitingReads != 0 {
		t.Fatalf("the give-up read made %d listings and %d reads of %s, want none", listings, waitingReads, backlogStopWaiting)
	}
	var spec intake.ConsumerSpec
	rig.w.taskIssues.configureIntake(&spec)
	spec.DispatchGap()
	rig.settle(t)
	if got := backlogStopViewOf(t, rig.w.pool, backlogStopWaiting); got.HandedOver || got.LastDispatchSeq != 2 {
		t.Fatalf("%s after the gap's listing = %+v, want the label removal at revision 2", backlogStopWaiting, got)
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
			rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			if boot {
				if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
					t.Fatalf("boot admission listing: %v", err)
				}
				rig.settle(t)
			} else {
				rig.giveUp(t, backlogStopRoot)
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
			if rename {
				rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
				rig.giveUp(t, backlogStopRoot)
				applyReconcileAdmissionPass(t, rig, "todo-before-rename")
				rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = title })
			} else {
				rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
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
			if got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); !failed.Load() || got != before || !rig.w.taskIssues.owesRetry() {
				t.Fatalf("%s after its failed history read = %+v, want %+v with a retry owed", backlogStopRoot, got, before)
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

func TestAStoppedRootsTodoTheReconcileReadPastALaterEditResumesItOnItsEvent(t *testing.T) {
	t.Parallel()
	for _, laterStatus := range []string{"in_progress", "backlog"} {
		t.Run(laterStatus, func(t *testing.T) {
			rig := newBacklogStopRig(t, true)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot || stopped.Generation != 1 {
				t.Fatalf("after the first Backlog = %+v, want the root stopped in generation 1", stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			later := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(laterStatus))
			rig.giveUp(t, backlogStopRoot)
			rig.receive(t, later)
			rig.receive(t, todo)
			got := readIssue(t, rig.w.pool, backlogStopRoot)
			if laterStatus == "backlog" {
				if got == nil || got.Generation != 1 || got.StoppedBy != backlogStopRoot || got.StopSeq != later.Seq || got.LastDispatchSeq != later.Seq {
					t.Fatalf("after the later Backlog = %+v, want its stop at %d on the original generation", got, later.Seq)
				}
			} else if got == nil || got.Generation != 2 || got.ReadmittedSeq != todo.Seq || got.StoppedBy != "" || got.LastDispatchSeq != todo.Seq {
				t.Fatalf("after Todo and the later in_progress = %+v, want generation 2 from the Todo at %d", got, todo.Seq)
			}
		})
	}
}

func TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-972"
	for _, throughDaemon := range []bool{false, true} {
		t.Run(map[bool]string{false: "controller session", true: "controller request through the daemon"}[throughDaemon], func(t *testing.T) {
			for _, key := range []string{child, backlogStopRoot} {
				t.Run(key, func(t *testing.T) {
					rig := newBacklogStopRig(t, true)
					parent := backlogStopRoot
					if key == child {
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
					stopped := readIssue(t, rig.w.pool, key)
					if stopped == nil || stopped.StoppedBy != parent || stopped.Generation != 1 {
						t.Fatalf("premise: %s = %+v, want it stopped by %s in generation 1", key, stopped, parent)
					}
					actor, fields := dispatch.Actor{Kind: "session", ID: "ses-controller"}, map[string]any{"status_role": "controller"}
					if throughDaemon {
						recordOwnWriteIn(t, rig.w.pool, record.OwnWriteAsker{Issue: key, ReadingSeq: stopped.LastDispatchSeq, Status: "todo",
							Requester: claim.RoleController, Operation: "legion:set_status:" + key + ":controller-todo"})
						actor, fields = dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, nil
					}
					todo := rig.client.moveWith(t, key, "status", actor, fields, backlogStopTo("todo"))
					later := rig.client.move(t, key, "status", backlogStopPerson, backlogStopTo("in_progress"))
					rig.giveUp(t, key)
					rig.receive(t, todo)
					rig.receive(t, later)
					rig.receive(t, todo)
					got := readIssue(t, rig.w.pool, key)
					if key == child {
						if got == nil || got.StoppedBy != "" || got.Generation != 2 || got.ReadmittedSeq != todo.Seq || !record.InWorkflow(*got) {
							t.Fatalf("%s after the controller's Todo and later edit = %+v, want the child resumed once by its Todo at %d", key, got, todo.Seq)
						}
					} else if got == nil || got.StoppedBy != parent || got.Generation != 1 {
						t.Fatalf("%s after the controller's Todo and later edit = %+v, want the root's original stop and generation kept", key, got)
					}
				})
			}
		})
	}
}
