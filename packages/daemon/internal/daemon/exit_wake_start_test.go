package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A start of a tree root's architect whose own exit ended its session starts it again in the
// session it kept: the exit leaves the claim queued with its session (supervise's exit), and the
// outbox's start executor launches a queued claim by resuming that session. So the start a message
// queues (workflow's sessionWake, workflow.SessionWakeRow) resumes it once, and so does a task's
// start, which no message queued and which carries a task for the architect: the claim then holds
// that task for its relaunched agent. A message's start that finds the claim running again, because
// another start brought it back first, finishes without acting (sessionWakeStale): it launches
// nothing more, records no start and hands the running session no task that says its session
// ended.
//
// The control: with the exit keeping no session (supervise's exit clearing the claim's session),
// every row fails at its premise; with sessionWakeStale taken away, the message's start after the
// task's start acts on the running claim.
func TestAStartForARootArchitectWhoseOwnExitEndedItsSessionStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// task is whether the start is a task's start rather than the start a message queued.
		task bool
		// cameFirst is whether a task's start brought the claim back before the message's start.
		cameFirst bool
	}{
		{name: "a message's start"},
		{name: "a task's start", task: true},
		{name: "a message's start after a task's start brought it back", cameFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := exitedRootArchitect(t, sup)
			machine, _ := sup.Machine(token)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
				tokens: outboxTokens{}, stateDir: t.TempDir(), now: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
				}}}
			root := readIssue(t, pool, "LEGION-1")
			taskStart := record.SuperviseRequest{Op: "start", Tree: "LEGION-1", Role: claim.RoleArchitect, Generation: 1, Task: "review the issue"}
			wakeStart := workflow.SessionWakeRow(*root, pods.WakeRoleMessage, string(token))
			run := func(start record.SuperviseRequest) record.OutboxRow {
				t.Helper()
				row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, root.Key, start, time.Now()))
				if err := runner.execute(ctx, row); err != nil {
					t.Fatalf("run the start %+v: %v", start, err)
				}
				testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
				return row
			}

			called := len(rt.Calls())
			if tc.cameFirst {
				run(taskStart)
				called = len(rt.Calls())
				row := run(wakeStart)
				if launches := launchesSince(rt, token, called); len(launches) != 0 {
					t.Fatalf("the message's start after the task's start launched %+v, want nothing", launches)
				}
				if held := machine.Claim(); held.LastStartRow == row.ID || held.Pending == nil || held.Pending.Task != taskStart.Task {
					t.Fatalf("the running architect after the message's start records start row %d (the message's is %d) and task %+v; want no start of the message's and the task's start's task alone",
						held.LastStartRow, row.ID, held.Pending)
				}
				return
			}
			start := wakeStart
			if tc.task {
				start = taskStart
			}
			run(start)
			launches := launchesSince(rt, token, called)
			if len(launches) != 1 || launches[0].Method != "Resume" ||
				(launches[0].Spec.ResumeSessionFile != "/tmp/root.jsonl" && launches[0].Spec.ResumeSession != "ses-root") {
				t.Fatalf("the start launched %+v, want one resume of the session the exit kept, ses-root (/tmp/root.jsonl)", launches)
			}
			if held := machine.Claim(); held.Session != "ses-root" || held.Pending == nil || held.Pending.Task != start.Task {
				t.Fatalf("the started architect records session %q and task %+v; want its kept session ses-root and the start's task %q",
					held.Session, held.Pending, start.Task)
			}
		})
	}
}
