package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAStartForARootArchitectWhoseOwnExitEndedItsSessionStartsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		task bool
	}{
		{name: "a message's start"},
		{name: "a task's start", task: true},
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
			start := wakeStart
			if tc.task {
				start = taskStart
			}
			row := run(start)
			launches := launchesSince(rt, token, called)
			if len(launches) != 1 || launches[0].Method != "Resume" ||
				(launches[0].Spec.ResumeSessionFile != "/tmp/root.jsonl" && launches[0].Spec.ResumeSession != "ses-root") {
				t.Fatalf("the start launched %+v, want one resume of the session the exit kept, ses-root (/tmp/root.jsonl)", launches)
			}
			held := machine.Claim()
			if held.Session != "ses-root" || held.Pending == nil || held.Pending.Task != start.Task {
				t.Fatalf("the started architect records session %q and task %+v; want its kept session ses-root and the start's task %q",
					held.Session, held.Pending, start.Task)
			}
			if tc.task {
				want := fmt.Sprintf("outbox:%d", row.ID)
				if held.LastStartRow != row.ID || held.Pending.ID != want {
					t.Fatalf("the architect started from row %d with delivery %q; want task row %d and delivery %q",
						held.LastStartRow, held.Pending.ID, row.ID, want)
				}
			}
		})
	}
}
