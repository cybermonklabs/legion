package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The last check before a task worker starts runs after Dispatch's final confirmation of the launch. What
// holds the start there answers with its own error. Only the project release answers
// runtime.ErrProjectReleased, which the supervisor waits out as the release; a pause of the project, a
// stop of the issue and a store read that fails each keep their own error, so none of them is reported or
// retried as the release.
func TestATaskLaunchHeldAtItsLastCheckAnswersWithTheErrorOfWhatHoldsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		hold     func(context.Context, *store.Store, *workflowRuntime) error
		released bool
		names    string
	}{
		{name: "the project release", released: true, names: runtime.ErrProjectReleased.Error(),
			hold: func(context.Context, *store.Store, *workflowRuntime) error { return nil }},
		{name: "a pause of the project", names: custodyTestIssue + ": " + string(taskWorkPaused),
			hold: func(ctx context.Context, st *store.Store, _ *workflowRuntime) error {
				_, err := st.Pool().Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', now(), 'operator', 'hold the launch at its last check')`)
				return err
			}},
		{name: "a stop of the issue", names: custodyTestIssue + ": " + string(taskWorkStopped),
			hold: func(ctx context.Context, st *store.Store, _ *workflowRuntime) error {
				_, err := st.Pool().Exec(ctx, `update issues set stopped_by = 'sami' where key = $1`, custodyTestIssue)
				return err
			}},
		{name: "a store read that fails", names: `"project_pauses" does not exist`,
			hold: func(ctx context.Context, st *store.Store, _ *workflowRuntime) error {
				_, err := st.Pool().Exec(ctx, `alter table project_pauses rename to project_pauses_gone`)
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			client := &holdAtLastConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				outbox: &outbox{supervisor: r.sup}, releaseMark: &projectRelease{}}
			client.hold = func(ctx context.Context) error {
				if tc.released {
					w.releaseMark.mark()
				}
				return tc.hold(ctx, st, w)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
					Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}, Current: true}}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			err = w.launchSelectedTask(ctx, snapshot, slot)
			spawns := len(r.rt.CallsOf("Spawn"))
			if client.confirmations != 2 || spawns != 0 || err == nil || errors.Is(err, runtime.ErrProjectReleased) != tc.released ||
				!strings.Contains(err.Error(), tc.names) {
				t.Fatalf("held at its last check by %s, the launch confirmed %d times, started %d workers and answered %v (the release's error: %t), "+
					"want two confirmations, no worker and an error naming %q that is the release's only for the release (%t)",
					tc.name, client.confirmations, spawns, err, errors.Is(err, runtime.ErrProjectReleased), tc.names, tc.released)
			}
		})
	}
}

type holdAtLastConfirmation struct {
	taskConfirmationTestClient
	hold func(context.Context) error
}

func (c *holdAtLastConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && c.confirmations == 2 {
		err = c.hold(ctx)
	}
	return confirmed, err
}
