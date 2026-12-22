package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func TestAttestedGroupReturnWithdrawsTheWaitOfATakenMember(t *testing.T) {
	t.Parallel()
	// The group return (group.go:939–962) clears a taken mark that invalidates the wait
	// (agent_wait.go:164–175). The return itself must retire the episode before a later handoff.
	const checker = "checker"
	for _, tc := range []struct {
		name           string
		joined, waited bool
	}{
		{name: "taken member with a wait and an owe", joined: true, waited: true},
		{name: "serial control", waited: true},
		{name: "no waiter control", joined: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := Task{ID: "a", At: 2, State: TaskRunning, Needs: []string{"b"}, Line: []LineStep{
				{Phase: Planning, Role: Planner, Claim: "p"},
				{Phase: Testing, Role: Tester, Claim: "t", Attests: true},
				{Phase: StepPhase, Role: checker, Claim: "c", Together: tc.joined},
			}}
			if tc.joined {
				a.GroupTaken = []int64{2, 3}
			}
			pr := PullRequest{State: PullRequestOpen, Head: "h2", Repo: "acme/widgets", Number: 42}
			s := State{Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
				RunningAgentsKnown: true, LastEffect: 10, PullRequest: pr,
				Tasks: []Task{a, {ID: "b", At: 2, State: TaskPassed, PassedHead: "hb", Line: []LineStep{
					{Phase: Implementing, Role: Implementer, Claim: "j", Implements: true},
					{Phase: Testing, Role: Tester, Claim: "u"},
				}}},
				Runs: []Run{
					{Task: "a", Place: 1, Role: Planner, Claim: "p", Entry: 1, Given: true},
					{Task: "a", Place: 2, Role: Tester, Claim: "t", Entry: 1, Given: true},
					{Task: "a", Place: 3, Role: checker, Claim: "c", Entry: 1, Given: true},
				},
				Rows: []Row{
					{Task: "a", Place: 2, Role: Tester, Claim: "t", Commit: "h2", Verdict: VerdictFail, Completed: 150},
					{Task: "a", Place: 3, Role: checker, Claim: "c", Commit: "h2", Verdict: VerdictPass, Completed: 160},
				},
				Evidence: []Attestation{{Task: "b", Attester: "a", Position: 2, Verdict: VerdictFail, Entry: 1}},
				Owed: []Owed{
					{Effect: 9, Claim: "u", Task: "b", Place: 2, Role: Tester, Entry: 1},
					{Effect: 10, Claim: "c", Task: "a", Place: 3, Role: checker, Entry: 1},
				},
			}
			if tc.waited {
				w := AgentWaiter{Task: "a", Place: 3, Role: checker, Claim: "c", ClaimAgent: "c", Generation: 3, Since: 1, Episode: 1,
					Start: Owe{Task: "a", Place: 3, Role: checker, Claim: "c", Phase: StepPhase}}
				if got := invalidAgentWait(s, w); got != core.EntrySuperseded {
					t.Fatalf("fixture waiter = %q, want superseded", got)
				}
				s.AgentWaiters = []AgentWaiter{w}
			}
			next, effects := Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: pr}))
			if tc.joined && (next.Tasks[0].Wait != WaitAttestation || len(next.Tasks[0].GroupTaken) != 0 || next.Tasks[1].Pass != 1) {
				t.Fatalf("the attested return did not hold a and return b: %+v", next.Tasks)
			}
			wantMoot := core.Moot{Kind: "start", Subject: "L-7/a/3/checker/agent-wait", Episode: 1, By: core.EntrySuperseded}
			count := 0
			for _, f := range effects {
				if f.Kind == EffectMoot && f.Moot == wantMoot {
					count++
				}
			}
			present := slices.ContainsFunc(next.AgentWaiters, func(w AgentWaiter) bool { return w.Episode == 1 })
			if tc.joined && tc.waited {
				if present || count != 1 {
					t.Fatalf("taken wait after attested return: present=%t, withdrawals=%d, want absent and one withdrawal", present, count)
				}
			} else if count != 0 || present != tc.waited {
				t.Fatalf("control changed the old wait: present=%t, withdrawals=%d", present, count)
			}
		})
	}
}
