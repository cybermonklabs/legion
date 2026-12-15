package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

// A supervise row that names a claim of the row's own issue but of another project than the
// daemon's is refused by the executor before it looks up a machine or admits a claim: the record's
// decode cannot know the daemon's project, so it passes such a claim, and supervise's one read of
// the claim (claim.ResolveSlot) checks it against the daemon's own and refuses it
// before any path acts. The fault is one per case: a start would make a claim under the daemon's
// project with the foreign token; a left-tree suspend would read a machine in stopInLeftTree; and a
// tree_close of the issue's own closed tree would let reservedTreeClose reserve the tree's
// cleanup, where supervise reads the claim before reservedTreeClose reserves it.
func TestASuperviseRowNamingAClaimOfAnotherProjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		row    record.SuperviseRequest
		closed bool
	}{
		{name: "a start", row: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Task: "Build it."}},
		{name: "a left-tree suspend", row: record.SuperviseRequest{Op: "suspend", Role: claim.RoleImplementer, Tree: "LEGION-777", Reason: "left tree"}},
		{name: "a tree_close of its own closed tree", row: record.SuperviseRequest{Op: "tree_close", Role: claim.RoleImplementer, TreeClose: 1}, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, sup, rt, issue := podWaitRunner(t, nil)
			foreign, err := claim.AgentToken("other", issue.Key, "implementer-2")
			if err != nil {
				t.Fatal(err)
			}
			if tc.closed {
				done := issue
				done.Phase, done.Status = phase.Done, "done"
				putOutboxIssue(t, runner.pool, runner.records, done)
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
			if tc.closed {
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

func TestAnOrdinaryStartKeepsItsLegacyStrictWireShape(t *testing.T) {
	t.Parallel()
	row, err := record.NewOutboxRow("LEGION-208", record.SuperviseRequest{
		Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
		Task: "Implement the task.", PlanTask: "f", Generation: 1, Phase: phase.Implementing,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	decodeOld := func(payload string) error {
		t.Helper()
		var old struct {
			Op         string `json:"op"`
			Tree       string `json:"tree"`
			Role       string `json:"role"`
			Task       string `json:"task"`
			PlanTask   string `json:"planTask"`
			Generation uint64 `json:"generation"`
			Phase      string `json:"phase"`
		}
		decoder := json.NewDecoder(strings.NewReader(payload))
		decoder.DisallowUnknownFields()
		return decoder.Decode(&old)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &fields); err != nil {
		t.Fatal(err)
	}
	if value, exists := fields["ownerRunId"]; exists {
		t.Errorf("ordinary start carries ownerRunId %s; want the field absent", value)
	}
	if err := decodeOld(string(row.Payload)); err != nil {
		t.Fatalf("the old strict decoder refused an ordinary start: %v", err)
	}
	fields["ownerRunId"] = json.RawMessage(`"owner-run-control"`)
	control, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeOld(string(control)); err == nil {
		t.Fatal("the old strict decoder took a start carrying the new field")
	}
}
