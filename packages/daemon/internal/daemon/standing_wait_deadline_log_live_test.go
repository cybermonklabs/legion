package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (r *standingWaitRig) importRetainedWait(w standingWorker, kept standingRetained) {
	r.t.Helper()
	attempts, err := json.Marshal([]dispatch.TaskImportAttempt{{ID: w.launch.Attempt, Task: w.task, TeamRun: w.launch.TeamRun,
		Launches: []dispatch.TaskImportLaunch{{WorkflowLaunch: dispatch.WorkflowLaunch{Number: w.launch.Launch, Session: w.request.SessionID},
			BindingID: w.launch.BindingID}}}})
	if err != nil {
		r.t.Fatal(err)
	}
	tasks, err := json.Marshal([]dispatch.TaskImportPlanTask{{WorkflowTask: dispatch.WorkflowTask{ID: w.task, BlockID: w.launch.Task,
		Role: "tester", Type: "testing"}}})
	if err != nil {
		r.t.Fatal(err)
	}
	waits, err := json.Marshal([]dispatch.TaskImportWait{{ID: kept.id, Attempt: w.launch.Attempt, Session: w.request.SessionID,
		WaitingOn: standingWaitReason, WakeAt: kept.wakeAt}})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := store.TransactScoped(r.ctx, r.built.store.Pool(), "import the retained wait", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		written, err := tx.Exec(ctx, `update task_workflow_imports set payload = payload
			|| jsonb_build_object('attempts', $2::jsonb, 'waits', $3::jsonb, 'plan', (payload->'plan') || jsonb_build_object('tasks', $4::jsonb))
			where issue = $1 and imported_at is not null`, r.issue, attempts, waits, tasks)
		if err == nil && written.RowsAffected() != 1 {
			err = fmt.Errorf("the import receipt of %s took the retained wait %s on %d rows, want one", r.issue, kept.id, written.RowsAffected())
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *standingWaitRig) waitEndLines(id string) []map[string]any {
	var ends []map[string]any
	for line := range strings.SplitSeq(r.d.logs.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "wait: ended" && entry["wait"] == id {
			ends = append(ends, entry)
		}
	}
	return ends
}

// TestARetainedWaitEndedAtItsDeadlineAfterTheImportLogsItsEndOnce passes the deadline of a step run wait
// that the task import kept. The daemon tells the worker, ends the wait on its original run and logs that
// end once, with the run's task, attempt and claim, the cause and what ended it.
func TestARetainedWaitEndedAtItsDeadlineAfterTheImportLogsItsEndOnce(t *testing.T) {
	t.Parallel()
	r := newStandingWaitRig(t)
	b := r.startWork("b")
	runs := r.seedLegacyRuns(b)
	kept := r.declareRetained(b, runs["b"], "retained-deadline-b", time.Now().UTC().Add(20*time.Minute))
	r.stageReceipt()
	r.importRetainedWait(b, kept)
	if ends := r.waitEndLines(kept.id); len(ends) != 0 {
		t.Fatalf("the daemon logged the ends %v of %s before its deadline", ends, kept.id)
	}
	r.clock.passBeyond(kept.wakeAt)
	var stored record.RunWait
	testwait.Eventually(t, "the deadline of "+kept.id+" to end it on its original run", func() bool {
		stored = r.storedDeclaration(kept.id)
		return stored.EndedAt != nil
	})
	by := "wait-due:" + kept.id
	if stored.EndCause != record.WaitTimeCame || stored.EndedBy != by {
		t.Fatalf("the run of task %s stores the end of %s as %+v, want cause %q by %s", kept.task, kept.id, stored, record.WaitTimeCame, by)
	}
	testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return len(r.waitEndLines(kept.id)) != 0 })
	ends := r.waitEndLines(kept.id)
	if len(ends) != 1 {
		t.Fatalf("the daemon logged %d ends of the retained wait %s, want one: %v", len(ends), kept.id, ends)
	}
	want := map[string]any{"issue": r.issue, "task": kept.run.Ref.Task().String(), "attempt": float64(kept.run.Ref.Starts()),
		"claim": string(kept.claim), "wait": kept.id, "cause": record.WaitTimeCame, "ended_by": by}
	for key, value := range want {
		if ends[0][key] != value {
			t.Fatalf("the daemon's end line of the retained wait %s gives %s %v, want %v: %v", kept.id, key, ends[0][key], value, ends[0])
		}
	}
}
