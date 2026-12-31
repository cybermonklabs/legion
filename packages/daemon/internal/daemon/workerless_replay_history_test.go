package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAWorkerlessReplayLeavesItsGiveUpOpenWithoutCurrentRootHistory(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		gap  bool
	}{
		{name: "an event is missing before the replay", gap: true},
		{name: "the record advances after preparation"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			earlier := rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) {
				summary.Title = "The widget has a new title"
			})
			backlog := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) {
				summary.Status = "backlog"
			})
			given := rig.giveUp(t, backlog, 11)
			earlierID := intake.DispatchEventID(1000 + earlier.Seq)
			wantSeq := earlier.Seq
			wantError := fmt.Sprintf("needs history starting at its current revision %d", earlier.Seq)
			prepare := rig.w.prepareRepository
			var completeLog []json.RawMessage
			if test.gap {
				wantSeq = earlier.Seq - 1
				wantError = fmt.Sprintf("history of %s is unavailable at revision %d", reconcileRunning, earlier.Seq)
				rig.client.mu.Lock()
				completeLog = slices.Clone(rig.client.logs[reconcileRunning])
				missing, found, err := storedEvent(completeLog, reconcileRunning, 1000+earlier.Seq)
				if err == nil && found {
					rig.client.logs[reconcileRunning] = slices.DeleteFunc(slices.Clone(completeLog), func(raw json.RawMessage) bool {
						return bytes.Equal(raw, missing)
					})
				}
				remaining := len(rig.client.logs[reconcileRunning])
				rig.client.mu.Unlock()
				if err != nil || !found || remaining != len(completeLog)-1 {
					t.Fatalf("remove the earlier history event %s: found %t, remaining %d, %v", earlierID, found, remaining, err)
				}
			} else {
				prepare = func(ctx context.Context, fact intake.DispatchIssue) (intake.DispatchIssue, error) {
					prepared, err := rig.w.prepareRepository(ctx, fact)
					if err == nil {
						read := prepared.TaskRootHistory
						if read == nil || read.After != earlier.Seq-1 || read.Through != backlog.Seq {
							t.Fatalf("preparation read %+v, want history from %d through %d", read, earlier.Seq-1, backlog.Seq)
						}
						seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
							current, err := records.Issue(ctx, tx, earlier.Key)
							if err != nil {
								return err
							}
							if current == nil || current.LastDispatchSeq != read.After {
								t.Fatalf("before the intervening write, want the issue at revision %d: %+v", read.After, current)
							}
							current.Title, current.LastDispatchSeq = earlier.Title, earlier.Seq
							return recordtest.WriteIssue(ctx, tx, records, *current)
						})
					}
					return prepared, err
				}
			}

			spec := intake.ConsumerSpec{Project: "CAPTURE", Logger: rig.w.log, ReadDispatchEvent: rig.client.IssueEvent,
				ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "workerless history replay"), PrepareRepository: prepare}
			giveUps, err := intake.NewGiveUps(intake.Records{Pool: rig.w.pool, Spec: spec}, rig.w.handlers...)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := giveUps.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
			if err != nil {
				t.Fatal(err)
			}
			applied, err := intake.Applied(t.Context(), rig.w.pool, "dispatch", []string{given.EventID})
			if err != nil {
				t.Fatal(err)
			}
			failures, err := store.ReadOnly(t.Context(), rig.w.pool, "read the replay's give-up", func(ctx context.Context, tx pgx.Tx) ([]record.IntakeFailure, error) {
				return record.NewStore().IntakeRecords(ctx, tx)
			})
			if err != nil {
				t.Fatal(err)
			}
			index := slices.IndexFunc(failures, func(row record.IntakeFailure) bool { return row.ID == given.ID })
			if index < 0 {
				t.Fatalf("give-up %d disappeared: %+v", given.ID, failures)
			}
			closed := failures[index].ClosedHow
			if len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayFailed || answer.Remaining != 1 ||
				applied[given.EventID] || !failures[index].ClosedAt.IsZero() {
				t.Fatalf("replay with unusable history = %+v, event processed %t, give-up closed as %q; want failed, unprocessed, and open",
					answer, applied[given.EventID], closed)
			}
			if reason := answer.Replayed[0].Error; !strings.Contains(reason, wantError) {
				t.Fatalf("replay failed for %q, want %q", reason, wantError)
			}
			got := viewOf(t, rig.w.pool, reconcileRunning)
			working(t, "the refused replay", got)
			if got.LastDispatchSeq != wantSeq {
				t.Fatalf("the refused replay left revision %d, want %d", got.LastDispatchSeq, wantSeq)
			}
			if test.gap {
				rig.client.mu.Lock()
				rig.client.logs[reconcileRunning] = completeLog
				rig.client.mu.Unlock()
			}
			rig.replay(t, given)
			stoppedRoot(t, "the replay with current complete history", viewOf(t, rig.w.pool, reconcileRunning))
		})
	}
}

func TestAWorkerlessListingDoesNotReadmitOnAnOldTodo(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	todo := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) {
		summary.Status = "todo"
	})
	renamed := rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) {
		summary.Title = "The widget has a new title"
	})
	recorded := readIssue(t, rig.w.pool, reconcileRunning)
	if recorded == nil {
		t.Fatal("the rig seeded no running root")
	}
	recorded.Phase, recorded.DispatchStatus, recorded.LastDispatchSeq = phase.Verifying, "todo", todo.Seq
	if recorded.Readmittable() {
		t.Fatalf("the fixture has an earlier run available to readmit: %+v", recorded)
	}

	_, proof, err := rig.w.listingProof(t.Context(), recorded, intake.DispatchIssue{
		Key: reconcileRunning, Seq: renamed.Seq, Status: "todo", HandedOver: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if proof.history == nil || proof.history.After != todo.Seq || proof.history.Through != renamed.Seq || proof.move != 0 {
		t.Fatalf("a retitle after the recorded Todo gave proof %+v; want exact history over the retitle and no new Todo", proof)
	}
}

func (d *droppingDispatch) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.logErrs[key]; err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(key, after, d.logs[key])
}
