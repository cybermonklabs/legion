package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The start a message queues for a tree root's architect whose session ended (workflow's
// sessionWake) starts that claim again from where it stands, queued with its session kept. When
// another start brought the claim back first, the wake's start finishes without acting
// (sessionWakeStale): its task says the session ended and this start is for a message, which a
// running session would read as untrue, so no task reaches it and nothing is launched. The control
// is the same start of the queued claim, which launches it.
func TestASessionWakeStartOfARootArchitectThatRunsAgainFinishesWithoutActing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    supervise.ClaimState
		launches bool
	}{
		{name: "an architect running again", state: supervise.StateReady},
		{name: "control: an architect whose session ended", state: supervise.StateQueued, launches: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, State: tc.state, Session: "ses-root", SessionFile: "/sessions/root.jsonl", Generation: 1}, "")
			if err != nil {
				t.Fatalf("create the root architect's claim: %v", err)
			}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
				tokens: outboxTokens{}, stateDir: t.TempDir(), now: time.Now,
				acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
					return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-1"}, nil
				}}}
			root := readIssue(t, pool, "LEGION-1")
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, root.Key, workflow.SessionWakeRow(*root, pods.WakeRoleMessage, string(token)), time.Now()))

			called := len(rt.Calls())
			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("run the wake's start: %v", err)
			}
			machine.Wait()
			launches := launchesSince(rt, token, called)
			if launched := len(launches) > 0; launched != tc.launches {
				t.Fatalf("the wake's start launched %+v, want a launch %t", launches, tc.launches)
			}
			if !tc.launches {
				if held := machine.Claim(); held.Pending != nil || held.LastStartRow == row.ID {
					t.Fatalf("the running architect after the wake's start holds %+v and last start %d, want no task and no start recorded", held.Pending, held.LastStartRow)
				}
			}
		})
	}
}
