package daemon

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// agentClaimToken is the claim token of agent on issue of the rig's project, legion.
func agentClaimToken(t *testing.T, issue string, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// The start of a second agent of one role, `…-implementer-2` on step 3 of `implementer reviewer
// implementer`, waits on its row where the issue's pod lacks the slot of that agent's name, though
// the pod holds the role implementer: a launch would go into a pod with no slot of that name, and
// no start ends another agent's process to make room. It makes no claim, the runtime is asked for
// nothing, and the agent `…-implementer`, whose slot the pod holds, runs on. Once the pod holds the
// slot (its update round replaced it), the same row creates the claim and spawns it.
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
	if spawns, resumes, suspends := rt.CallsOf("Spawn"), rt.CallsOf("Resume"), rt.CallsOf("Suspend"); len(spawns) != 1 || len(resumes)+len(suspends) > 0 {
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

// The start of a task's sub-owner waits on its row where the issue's pod lacks the sub-owner's
// slot. The sub-owner of task f is an agent of its own, `…-sub-owner-f` (stepplan.SubOwnerAgent),
// whose claim's role is sub-owner (claim.RoleSubOwner) and whose slot is its own name, which a pod
// built before the plan in force named f's owner lacks: the start makes no claim, the store holds
// none, the runtime is asked for nothing, and the agent `…-implementer`, whose slot the pod holds,
// runs on. No pod is built with a launcher of the role sub-owner, before the round or after it
// (the sandbox runtime builds the slot of each sub-owner its plan names, store.PlanAgents), so the
// fake answers that lack throughout, as a real pod would, and the wait names the slot alone
// (runtime.PodLacks). Once the pod holds the slot, which the round's new pod does, the same row
// creates the claim with the role sub-owner and the runtime is asked to spawn it. This rig's specs
// compose no prompt (outboxSpecs), so the spawn holds the outbox's start and the supervisor's
// launch, not the launch of a sub-owner's prompt.
//
// The controls: the start with its wait for the pod taken out (roleWaitsForItsPod answering nil)
// asks the runtime to spawn the sub-owner while the pod lacks its slot, and the first assertion
// fails; runtime.PodLacks that asks the role of a sub-owner's claim as of any step's names the role
// sub-owner beside the slot, so the text's assertion fails, and holds the start once the pod holds
// the slot too, so the second start's assertion fails.
func TestASubOwnerWhosePodLacksItsSlotWaitsForTheRound(t *testing.T) {
	t.Parallel()
	agent := stepplan.SubOwnerAgent("f")
	lacks := map[claim.Role]string{claim.Role(agent): "pod-1", claim.RoleSubOwner: "pod-1"}
	runner, sup, rt, issue := podWaitRunner(t, lacks)
	implementer, subOwner := agentClaimToken(t, issue.Key, "implementer"), agentClaimToken(t, issue.Key, agent)
	start := func(id int64, token claim.Token, role claim.Role) error {
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: token, Task: "Write the parts of f.", Generation: issue.Generation}, time.Now())
		row.ID = id
		return runner.execute(context.Background(), row)
	}
	if err := start(97, implementer, claim.RoleImplementer); err != nil {
		t.Fatalf("the start of %s = %v, want it to create its claim", implementer, err)
	}
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the implementer's spawn", func() bool { return len(rt.CallsOf("Spawn")) == 1 })

	err := start(98, subOwner, claim.RoleSubOwner)
	if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Errorf("the start of %s = %v, want a wait that is runtime.ErrAwaitsPodUpdate", subOwner, err)
	}
	if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) ||
		!strings.Contains(err.Error(), "built without "+string(agent)+", the slot of the claim's agent:") {
		t.Errorf("the start's text = %v, want it to begin %q and name the slot %s alone", err, pods.StartWaitsForPodPrefix, agent)
	}
	if _, found := sup.Machine(subOwner); found {
		t.Errorf("the start made the claim %s, want none while it waits", subOwner)
	}
	if _, stored, err := sup.deps.Store.(*outboxClaimStore).ReadClaim(context.Background(), subOwner); err != nil || stored {
		t.Errorf("the store holds a claim of %s (%v), want none while its start waits", subOwner, err)
	}
	if spawns, resumes, suspends, releases := rt.CallsOf("Spawn"), rt.CallsOf("Resume"), rt.CallsOf("Suspend"), rt.CallsOf("Release"); len(spawns) != 1 || len(resumes)+len(suspends)+len(releases) > 0 {
		t.Errorf("the runtime was asked %d spawns, %d resumes, %d suspends and %d releases, want the implementer's one spawn alone",
			len(spawns), len(resumes), len(suspends), len(releases))
	}
	if _, found := sup.Machine(implementer); !found {
		t.Errorf("the claim %s is gone, want it running beside the wait", implementer)
	}

	delete(lacks, claim.Role(agent))
	if err := start(98, subOwner, claim.RoleSubOwner); err != nil {
		t.Fatalf("the start of %s once its pod holds its slot = %v, want it to create its claim", subOwner, err)
	}
	machine, found := sup.Machine(subOwner)
	if !found || machine.Claim().Role != claim.RoleSubOwner {
		t.Fatalf("the start once the pod holds the slot made the claim %s (%t), want it of the role %s", subOwner, found, claim.RoleSubOwner)
	}
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the spawn of the sub-owner of f", func() bool {
		for _, call := range rt.CallsOf("Spawn") {
			if call.Spec.Claim == subOwner {
				return true
			}
		}
		return false
	})
}

// A supervise row that names a claim of the row's own issue but of another project than the
// daemon's is refused by the executor before it looks up a machine or admits a claim: the record's
// decode cannot know the daemon's project, so it passes such a claim, and supervise's one read of
// the claim (record.SuperviseRequest.ClaimOf) checks it against the daemon's own and refuses it
// before any path acts. The fault is one per case: a start would make a claim under the daemon's
// project with the foreign token; a left-tree suspend would read a machine in stopInLeftTree; and a
// tree_close of the issue's own lingering tree would let reservedTreeClose reserve the tree's
// cleanup, where supervise reads the claim before reservedTreeClose reserves it.
func TestASuperviseRowNamingAClaimOfAnotherProjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		row    record.SuperviseRequest
		linger bool
	}{
		{name: "a start", row: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Task: "Build it."}},
		{name: "a left-tree suspend", row: record.SuperviseRequest{Op: "suspend", Role: claim.RoleImplementer, Tree: "LEGION-777", Reason: "left tree"}},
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
			if spawns, suspends := rt.CallsOf("Spawn"), rt.CallsOf("Suspend"); len(spawns) > 0 || len(suspends) > 0 {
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
