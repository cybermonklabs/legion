package workflow

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stopped row with no recorded cause is not an owner stop or a lost-role stop. The boot and a
// todo tell the controller once and do not restart it, even where its reason resembles a known
// cause. A recorded owner stop is the control: its todo restarts the task.
func TestAnUnknownStopCauseIsReportedOnceAndNeverRestarted(t *testing.T) {
	for _, tc := range []struct {
		name string
		cause string
		reason string
		unknown bool
	}{
		{"unknown with owner-like text", "", "task a of LEGION-208 was stopped by its owner", true},
		{"unknown with lost-role-like text", "", "step 2 names the role checker, which the deployment no longer defines", true},
		{"known owner", "owner", "task a of LEGION-208 was stopped by its owner", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			// The pre-change engine has no column; making the legacy row representable lets the
			// control fail on behavior rather than on a missing migration.
			execSQL(t, pool, `alter table plan_tasks add column if not exists stop_cause text not null default ''`)
			engine := deploymentEngine()
			root := checkerAtStep2(t, pool)
			if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
				t.Fatalf("seed the stopped task: %+v", result.Refusal)
			}
			execSQL(t, pool, `update plan_tasks set stop_cause = $2, stopped_reason = $3 where issue = $1 and task = 'a'`, root.Key, tc.cause, tc.reason)
			seedTreeLifecycle(t, pool, root.Key)
			var logs bytes.Buffer
			engine.log = slog.New(slog.NewTextHandler(&logs, nil))
			for boot := int64(1); boot <= 2; boot++ {
				rebooted(t, pool)
				applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
			}
			notices := func() (int, string) {
				t.Helper()
				var n int
				var reasons string
				if err := pool.QueryRow(t.Context(), `select count(*), coalesce(string_agg(payload->>'reason', ' '), '') from outbox where issue = $1 and kind = 'controller_notice' and payload->>'kind' = 'task-stopped'`, root.Key).Scan(&n, &reasons); err != nil {
					t.Fatal(err)
				}
				return n, reasons
			}
			count, reasons := notices()
			if tc.unknown && (count != 1 || !strings.Contains(reasons, "task a") || !strings.Contains(reasons, "unknown")) {
				t.Errorf("controller stop notices after two boots = %d, %q, want one naming task a and the unknown cause", count, reasons)
			}
			if !tc.unknown && count != 0 {
				t.Errorf("controller stop notices for the owner's stop = %d, want none", count)
			}
			if tc.unknown && (strings.Count(logs.String(), "unknown stop cause") != 1 || !strings.Contains(logs.String(), "task=a")) {
				t.Errorf("unknown-stop log = %q, want one line naming task a and the unknown cause", logs.String())
			}
			if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
				t.Fatalf("the todo was refused: %+v", result.Refusal)
			}
			task := taskOf(t, pool, engine, root.Key)
			if tc.unknown {
				if task.State != record.TaskStopped || issueOf(t, pool, engine, root.Key).Phase != phase.Held {
					t.Errorf("unknown-cause task after todo = %s, want stopped and its issue held", task.State)
				}
				if count, reasons := notices(); count != 1 {
					t.Errorf("controller stop notices after todo = %d, %q, want exactly one", count, reasons)
				}
			} else if task.State != record.TaskRunning {
				t.Errorf("owner-stopped task after todo = %s, want running", task.State)
			}
		})
	}
}
