package daemon

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

func agentClaimToken(t *testing.T, issue string, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestAStartOfAnAgentWhosePodLacksItsSlotWaits(t *testing.T) {
	t.Parallel()
	lacks := map[claim.Role]string{"implementer-2": "pod-1"}
	runner, sup, rt, issue := podWaitRunner(t, lacks)
	implementer, second := agentClaimToken(t, issue.Key, "implementer"), agentClaimToken(t, issue.Key, "implementer-2")
	start := func(id int64, token claim.Token) error {
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Claim: token, Task: "Build it.", Generation: issue.Generation}, time.Now())
		row.ID = id
		return runner.execute(context.Background(), row)
	}
	if err := start(97, implementer); err != nil {
		t.Fatalf("the start of %s = %v, want it to create its claim", implementer, err)
	}
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the implementer's spawn", func() bool { return len(rt.CallsOf("Spawn")) == 1 })

	err := start(98, second)
	if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("the start of %s = %v, want a wait that is runtime.ErrAwaitsPodUpdate", second, err)
	}
	if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) || !strings.Contains(err.Error(), "without implementer-2, the slot of the claim's agent") {
		t.Errorf("the start's text = %v, want it to begin %q and name the slot implementer-2", err, pods.StartWaitsForPodPrefix)
	}
	if _, found := sup.Machine(second); found {
		t.Errorf("the start made the claim %s, want none while it waits", second)
	}
	if spawns, resumes, suspends := rt.CallsOf("Spawn"), rt.CallsOf("Resume"), rt.CallsOf("Stop"); len(spawns) != 1 || len(resumes)+len(suspends) > 0 {
		t.Errorf("the runtime was asked %d spawns, %d resumes and %d suspends, want the implementer's one spawn alone", len(spawns), len(resumes), len(suspends))
	}
	if _, found := sup.Machine(implementer); !found {
		t.Errorf("the claim %s is gone, want it running beside the wait", implementer)
	}

	delete(lacks, "implementer-2")
	if err := start(98, second); err != nil {
		t.Fatalf("the start of %s once its pod holds its slot = %v, want it to create its claim", second, err)
	}
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the spawn of implementer-2", func() bool {
		for _, call := range rt.CallsOf("Spawn") {
			if call.Spec.Claim == second {
				return true
			}
		}
		return false
	})
}

func TestASuperviseRowNamingAClaimOfAnotherProjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		row    record.SuperviseRequest
		linger bool
	}{
		{name: "a start", row: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Task: "Build it."}},
		{name: "a left-tree suspend", row: record.SuperviseRequest{Op: "end_session", Role: claim.RoleImplementer, Tree: "LEGION-777", Reason: "left tree"}},
		{name: "a tree_close of its own lingering tree", row: record.SuperviseRequest{Op: "tree_close", Role: claim.RoleImplementer, Linger: 1}, linger: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, sup, rt, issue := podWaitRunner(t, nil)
			foreign, err := claim.AgentToken("other", issue.Key, "implementer-2")
			if err != nil {
				t.Fatal(err)
			}
			if tc.linger {
				lingered := issue
				until := time.Now().Add(-time.Minute)
				lingered.Phase, lingered.Status, lingered.LingerUntil = phase.Done, "done", &until
				putOutboxIssue(t, runner.pool, runner.records, lingered)
			}
			req := tc.row
			req.Claim, req.Generation, req.Tree = foreign, issue.Generation, cmp.Or(tc.row.Tree, issue.Tree)
			row := mustOutboxRow(t, issue.Key, req, time.Now())
			row.ID = 96
			if err := runner.execute(context.Background(), row); err == nil || !strings.Contains(err.Error(), "not of the daemon's project") {
				t.Errorf("%s naming %s = %v, want it refused as a claim of another project", tc.name, foreign, err)
			}
			if _, found := sup.Machine(foreign); found {
				t.Errorf("%s made the claim %s, want none", tc.name, foreign)
			}
			if spawns, suspends := rt.CallsOf("Spawn"), rt.CallsOf("Stop"); len(spawns) > 0 || len(suspends) > 0 {
				t.Errorf("the runtime was asked %d spawns and %d suspends, want none", len(spawns), len(suspends))
			}
			if tc.linger {
				var started bool
				if err := runner.pool.QueryRow(context.Background(), `select cleanup_started from tree_lifecycles where project = 'legion' and tree = $1`, issue.Key).Scan(&started); err != nil {
					t.Fatalf("read the tree lifecycle of %s: %v", issue.Key, err)
				}
				if started {
					t.Errorf("the refused tree_close reserved the tree's cleanup, want none: supervise reads the claim before reservedTreeClose reserves it")
				}
			}
		})
	}
}
