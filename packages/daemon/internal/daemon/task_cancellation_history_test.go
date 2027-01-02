package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// TestARemovalWithoutAReasonIsToldOnlyWhereTheDaemonReadIt runs, on a real Dispatch, the task
// (check) that version 2 of an authored plan removes with no reason, and that version 3 restores
// unchanged. Each write goes through Dispatch's plan route with the check's block kept in the
// document, so Dispatch keeps the check's slot, and its restore clears the slot's cancellation.
// Each upload and each plan write reaches the daemon through Dispatch's outbox some time after it
// returns, so the test wakes the daemon itself and waits for it to settle.
//
// Where the daemon reads the removal before the restoration, the architect is told the
// cancellation, with no reason, once. Where Dispatch restores the slot before the daemon ever reads
// the removal, because the daemon is down across both writes, the daemon never sees the check
// cancelled: it writes no notice, and the cancellation's mark stays unspent. Version 1, the owner's
// first plan, replaced each task of the default plan: it cancelled the slot of each default step,
// with no reason. The daemon tells the architect none of those five ends in either arm: they
// supersede the generated default, and are no decision to cancel a task.
func TestARemovalWithoutAReasonIsToldOnlyWhereTheDaemonReadIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		readRemoval bool
	}{
		{name: "the daemon reads the removal before the restoration", readRemoval: true},
		{name: "Dispatch restores the slot before the daemon reads the removal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, client := newTypedPlanRig(t, func(r *tasksRig) { r.cfg.Linger = time.Hour })
			recordOutboxWrites(t, r.st.Pool())
			architect := r.worker(claim.RoleArchitect)
			topic := notify.RoleTopicPrefix + string(architect.token)
			rows := func() []record.Notice { return writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) }
			accepted := func() []listenerPublish { return taskFinishedPublishes(t, r.notices.acceptedOn(topic)) }
			const work = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nDo the work.\n:::\n"
			dependency := "dispatch://" + r.key + "/artifact/plan-md#b-work"
			check := fmt.Sprintf("\n:::plan_task{#check role=\"reviewer\" needs=%q attests=%q}\nCheck the work.\n:::\n", dependency, dependency)
			artifact := r.document("plan.md", work+check)
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register the authored task plan: %d %s", status, body)
			}
			approveTypedPlan(r)
			takePlanTask(r, client, "work", claim.RoleImplementer)
			registered := readTypedPlan(t, client, r.key)
			waiting := typedPlanSlot(t, registered, "check")
			if waiting.Key == "" || waiting.Cancelled || waiting.Ready || waiting.Attempt != "" {
				t.Fatalf("the registered check slot reads %+v, want it waiting for the work it checks", waiting)
			}
			// Version 1, the owner's first plan, replaced the default plan, whose tasks are the five
			// default steps: Dispatch cancelled the slot of each of them, with no reason, by version 1.
			// Each is a slot of the generated default, keyed default/<task>, that no authored block made.
			replaced := []string{"acceptance", "implementer", "planner", "reviewer", "tester"}
			if registered.Plan == nil || registered.Plan.Version == nil || *registered.Plan.Version != 1 {
				t.Fatalf("after the registration Dispatch selects %+v, want version 1 of the authored plan", registered.Plan)
			}
			for _, id := range replaced {
				if slot := typedPlanSlot(t, registered, id); slot.Key != "default/"+id || slot.Authored || !slot.Cancelled ||
					slot.CancelReason != nil || slot.Cancellation == nil || slot.Cancellation.PlanID != registered.Plan.ID ||
					slot.Cancellation.Version == nil || *slot.Cancellation.Version != 1 {
					t.Fatalf("after version 1 Dispatch's default slot %s reads %+v naming %+v, want the unauthored slot default/%s cancelled with no reason by version 1 of plan %s",
						id, slot, slot.Cancellation, id, registered.Plan.ID)
				}
			}
			// The daemon tells the architect none of those five ends, whether it reads them or not:
			// noticeTaskFinishes skips a cancelled slot whose key starts with default/, that is not
			// authored, and that carries no reason (task_finished.go:208-212). Selecting an authored
			// plan supersedes the generated default without deciding to cancel each of its tasks,
			// and the architect is the one who selected it.
			toldDefaults := func(after string) {
				t.Helper()
				for _, notice := range writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind) {
					if notice.TaskFinished != nil && slices.Contains(replaced, notice.TaskFinished.Task) {
						t.Fatalf("after %s the daemon wrote %+v, a task-finished notice of a default-step slot that version 1 replaced, want none of the %d",
							after, notice, len(replaced))
					}
				}
			}
			definitions := registered.Plan.Tasks

			// wake moves the issue after Dispatch revision after and replays that event to the daemon,
			// which returns once the daemon has settled it.
			wake := func(after int64, title string) {
				t.Helper()
				r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"title": title}, http.StatusOK, nil)
				replayTaskIssueEvent(t, r, client, after, "issue.updated")
			}
			// selectTasks uploads body, which keeps the check's block, as the next version of the
			// document, and selects that version as the plan with the tasks of version 1 that keep
			// keeps, naming no cancellation. It writes through Dispatch's plan route as register_plan
			// writes it: the same plan, generation and group, and the architect's plan attempt where
			// one holds the plan. It returns the version and Dispatch's workflow after the write.
			selectTasks := func(body string, keep func(dispatch.WorkflowTask) bool) (int, dispatch.WorkflowSnapshot) {
				t.Helper()
				current := readTypedPlan(t, client, r.key)
				var tasks []dispatch.WorkflowTask
				for _, task := range definitions {
					if !keep(task) {
						continue
					}
					task.DependencyInputs = nil
					if task.Needs == nil {
						task.Needs = []string{}
					}
					tasks = append(tasks, task)
				}
				doc := r.upload("plan.md", body, r.live(artifact).Token)
				write := dispatch.TaskPlanWrite{Generation: uint64(current.Plan.Generation), Source: "owner", Group: current.Plan.Group,
					PlanDocument: &dispatch.PlanDocument{ArtifactID: doc.id, Version: doc.version}, Tasks: tasks}
				if held := current.PlanTask; held != nil && held.Attempt != "" {
					write.PlanAttempt, write.ArchitectSession = held.Attempt, architect.session
				}
				if plan, err := client.PutTaskPlan(t.Context(), r.key, current.Plan.ID, write); err != nil || plan.Version == nil || *plan.Version != doc.version {
					t.Fatalf("select version %d of the plan with %d task(s): %+v, %v", doc.version, len(tasks), plan, err)
				}
				view := readTypedPlan(t, client, r.key)
				if view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != doc.version {
					t.Fatalf("after the write of version %d Dispatch selects %+v", doc.version, view.Plan)
				}
				return doc.version, view
			}
			spent := func(mark string) bool {
				t.Helper()
				spent, err := store.ReadOnly(t.Context(), r.st.Pool(), "read a notice mark", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return r.records.Processed(ctx, tx, "dispatch-task-finished", mark)
				})
				if err != nil {
					t.Fatalf("read the mark %s: %v", mark, err)
				}
				return spent
			}

			removeCheck := func() (int, dispatch.WorkflowSnapshot) {
				return selectTasks(work+check+"\nVersion 2 leaves the check out of the plan.\n",
					func(task dispatch.WorkflowTask) bool { return task.ID == "work" })
			}
			restoreCheck := func() (int, dispatch.WorkflowSnapshot) {
				return selectTasks(work+check, func(dispatch.WorkflowTask) bool { return true })
			}
			var removedVersion, restoredVersion int
			var removed, restored dispatch.WorkflowSnapshot
			if tc.readRemoval {
				removedVersion, removed = removeCheck()
			} else {
				// Dispatch removes the check and restores it while the daemon is down, so no wake
				// from Dispatch's outbox can land between the two writes. The daemon boots after the
				// restoration and reads Dispatch as it is then.
				r.d.stop()
				removedVersion, removed = removeCheck()
				restoredVersion, restored = restoreCheck()
				rebindHeldPorts(t, &r.cfg)
				r.boot()
				for _, c := range r.claims {
					c.reconnect()
				}
			}
			if slot := typedPlanSlot(t, removed, "check"); slot.Key != waiting.Key || !slot.Cancelled || slot.CancelReason != nil ||
				slot.Cancellation == nil || slot.Cancellation.PlanID != removed.Plan.ID ||
				slot.Cancellation.Version == nil || *slot.Cancellation.Version != int64(removedVersion) {
				t.Fatalf("after version %d Dispatch's check slot reads %+v naming %+v, want the slot %s cancelled with no reason by version %d of plan %s",
					removedVersion, slot, slot.Cancellation, waiting.Key, removedVersion, removed.Plan.ID)
			}
			by := record.NoticeCancellation{PlanID: removed.Plan.ID, Version: int64(removedVersion)}
			cancellationMark := r.key + "/" + waiting.Key + "/cancellation/" + removed.Plan.ID + "/" + fmt.Sprint(removedVersion)
			cancelledEnd := record.NoticeTaskFinished{Task: "check", Generation: uint64(removed.Plan.Generation), Ended: "cancelled",
				Cancellation: &by}
			cancelledReason := "Task check of " + r.key + " is cancelled."
			told := 0
			if tc.readRemoval {
				// The daemon reads the removal, and the architect is told the cancellation, which
				// carries no reason.
				wake(removed.Revision, "The check is removed")
				toldDefaults("the daemon's read of the removal")
				told = 1
				if got := rows(); len(got) != told || !sameEnd(got[0].TaskFinished, cancelledEnd) || got[0].Reason != cancelledReason {
					t.Fatalf("the daemon's read of the removal wrote %+v, want one notice of %+v with reason %q", got, cancelledEnd, cancelledReason)
				}
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the cancellation to reach the architect", func() bool {
					return len(accepted()) >= told
				})
				restoredVersion, restored = restoreCheck()
			}

			// Version 3 restored the check unchanged: the same slot, which waits again for the work
			// and names no cancelling write. It holds no reason: a restore keeps the reason of the
			// slot's last cancellation, and version 2 named none.
			if slot := typedPlanSlot(t, restored, "check"); slot.Key != waiting.Key || slot.Cancelled || slot.Cancellation != nil ||
				slot.CancelReason != nil || slot.Ready || slot.Attempt != "" {
				t.Fatalf("after version %d Dispatch's check slot reads %+v, want the slot %s restored, waiting and naming no cancelling write",
					restoredVersion, slot, waiting.Key)
			}
			// The wake's replay returns once the daemon has settled every event before it, the plan
			// writes' own among them. Where the daemon was not to read the removal, a notice or a
			// spent cancellation mark here says it did.
			wake(restored.Revision, "The check is restored")
			toldDefaults("the daemon's read of the restoration")
			if got := rows(); len(got) != told || spent(cancellationMark) != tc.readRemoval {
				t.Fatalf("the daemon's read of the restoration left %+v written, and the cancellation's mark %s is spent=%t; want %d notice(s), and the mark spent=%t",
					got, cancellationMark, spent(cancellationMark), told, tc.readRemoval)
			}
			if got := accepted(); len(got) != told {
				t.Fatalf("the architect's topic accepted %d task-finished notices, %+v, want %d", len(got), got, told)
			}
			replayTaskIssueEvent(t, r, client, removed.Revision, "issue.updated")
			replayTaskIssueEvent(t, r, client, restored.Revision, "issue.updated")
			toldDefaults("the replays")
			if got := rows(); len(got) != told {
				t.Fatalf("the replays left %+v written, want %d notice(s)", got, told)
			}
		})
	}
}
