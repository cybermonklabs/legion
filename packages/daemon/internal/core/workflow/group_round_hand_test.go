package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// An approval of the task's own pull request that waits on GitHub's merge state passes the joined
// reviewer's round only where an approval stands on the head of every pull request of the round: a
// review round covers each pull request of the task, own and linked (spec, "A review round"), so an
// own approval waiting on GitHub conceals no linked head that moved past its approval, nor a linked
// pull request with no decision.
//
// The fault it catches is approvalWaits reading the own pull request alone (its control: the
// `stands` clause dropped from approvalWaits' result), under which the first two cases wait, and the
// joined reviewer's taken report passes its group though the round no longer ends.
func TestAnOwnApprovalWaitingOnGitHubConcealsNoLinkedPullRequestOfTheRound(t *testing.T) {
	t.Parallel()
	view := Task{ID: "a", At: 1, State: TaskRunning, Line: []LineStep{
		{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer", Type: TypeReview},
		{Phase: Merging, Role: Merger, Claim: "LEG-7/merger"},
	}}
	row := Row{Task: "a", Place: 1, Role: Reviewer, Claim: "LEG-7/reviewer", Commit: "h1", Completed: 100,
		Decision: ReviewDecision{State: DecisionApproved, Head: "h1"}}
	for _, tc := range []struct {
		name   string
		linked ReviewDecision
		want   bool
	}{
		{name: "the linked head moved past its approval", linked: ReviewDecision{State: DecisionApproved, Head: "l1"}},
		{name: "the linked pull request holds no decision"},
		{name: "the linked approval stands on its head", linked: ReviewDecision{State: DecisionApproved, Head: "l2"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := State{
				PullRequest: PullRequest{State: PullRequestOpen, Head: "h1", Repo: "acme/widgets", Number: 1},
				Linked:      []PullRequest{{State: PullRequestOpen, Head: "l2", Repo: "acme/deploy", Number: 2, Decision: tc.linked}},
			}
			if waiting, _ := approvalWaits(s, view, row); waiting != tc.want {
				t.Fatalf("the own approval waiting on GitHub with the linked decision %+v at head l2 waits = %v, want %v", tc.linked, waiting, tc.want)
			}
		})
	}
}

// The fault it catches is a hand-off that gives each member the start's own report alone (its
// control: completedWork dropped from handGroup), under which the first case starts both members on
// no report.
func TestAGroupHandedToTheCoreStartsEachMemberOnTheGroupsWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		completed core.Time
		want      Handoff
	}{
		{name: "the implementer's completion is recorded", completed: 90,
			want: Handoff{Word: "implementation", Role: Implementer, Head: "h1", Summary: "implemented", Version: 1}},
		{name: "the record holds no completion of the implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation},
				{Phase: Testing, Role: Tester, Claim: "LEG-7/tester", Type: TypeTesting},
				{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer", Type: TypeReview, Together: true},
			}
			s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
				PullRequest: PullRequest{State: PullRequestOpen, Head: "h1", Number: 12, Task: "a"},
				Tasks:       []Task{{ID: "a", Line: line, At: 2, State: TaskRunning, PullState: PullRequestOpen, PullHead: "h1"}},
				Rows: []Row{{Task: "a", Place: 1, Role: Implementer, Claim: cImplementer, Commit: "h1", Summary: "implemented", Version: 1,
					Completed: tc.completed}}}
			st := &stepping{s: s, at: 100}
			st.handGroup(0, Owe{Claim: "LEG-7/tester", Role: Tester, Task: "a", Place: 2, Phase: Testing, Reason: "the move's reason"})
			var places []int64
			for _, f := range st.effects {
				if f.Kind != EffectOweTask {
					continue
				}
				places = append(places, f.Owe.Place)
				if f.Owe.Report.Head != tc.want.Head || f.Owe.Report.Role != tc.want.Role || f.Owe.Report.Summary != tc.want.Summary {
					t.Fatalf("the hand-off owes step %d on the report %+v, want %+v", f.Owe.Place, f.Owe.Report, tc.want)
				}
			}
			if len(places) != 2 {
				t.Fatalf("the hand-off owes the steps %v (effects %s), want both members, 2 and 3", places, encoded(st.effects))
			}
		})
	}
}

func TestAwaitAgentClearsTheWaitOfAnOwedStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		wait  string
		want  int
		group bool
	}{
		{name: "idle", want: 1},
		{name: "idle group", want: 2, group: true},
		{name: "serial attestation wait", wait: WaitAttestation, want: 1},
		{name: "grouped attestation wait", wait: WaitAttestation, want: 2, group: true},
		{name: "serial agent wait", wait: WaitAgent, want: 1},
		{name: "join wait", wait: WaitJoin, group: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Agent: "tester"}}
			if tc.group {
				line = append(line, LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Agent: "reviewer", Together: true})
			}
			s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, RunningAgentsKnown: true,
				Tasks: []Task{{ID: "a", At: 1, State: TaskRunning, Wait: tc.wait, JoinAttempt: 1, Line: line}}}
			event := NewAwaitAgent(200, Owe{Task: "a", Place: 1, Phase: Testing, Role: Tester, Claim: cTester})
			next, effects := Step(s, event)
			if tc.want == 0 {
				if len(effects) != 0 || !reflect.DeepEqual(next, s) {
					t.Fatal("the hand-off changed a task still waiting for its join")
				}
				return
			}
			owes := 0
			for _, effect := range effects {
				if effect.Kind == EffectOweTask && effect.Owe.Task == "a" {
					owes++
				}
			}
			if owes != tc.want || len(next.RunningAgents) != tc.want || next.Tasks[0].At != 1 {
				t.Fatalf("hand-off owed %d starts, recorded %d occupants, left place %d; want %d starts and occupants, place 1",
					owes, len(next.RunningAgents), next.Tasks[0].At, tc.want)
			}
			if wait := next.Tasks[0].Wait; wait != "" {
				t.Fatalf("the hand-off owed %d starts but the task still waits for %q", owes, wait)
			}
			again, effects := Step(next, event)
			if len(effects) != 0 || !reflect.DeepEqual(again, next) {
				t.Fatal("the repeated hand-off changed an already-owed start")
			}
		})
	}
}

func TestAJoinedAcceptanceIsNotNotifiedAgainOnARepeatedHandOff(t *testing.T) {
	t.Parallel()
	line := []LineStep{
		{Phase: Testing, Role: Tester, Claim: cTester},
		{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Agent: "shared-reviewer", Together: true},
		{Phase: Accepting, Role: Architect, Owner: true, Together: true},
	}
	s := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner,
		Tasks: []Task{{ID: "a", Line: line, At: 1, State: TaskRunning}}, RunningAgentsKnown: true,
		RunningAgents: []AgentOccupant{{Task: "b", Place: 1, Agent: "shared-reviewer"}}}
	event := NewAwaitAgent(200, Owe{Task: "a", Place: 1, Phase: Testing, Role: Tester, Claim: cTester})
	next, effects := Step(s, event)
	if !slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectAwaitAgent && f.Owe.Place == 2 }) ||
		!slices.ContainsFunc(effects, func(f Effect) bool {
			return f.Kind == EffectNotice && f.Notice.Kind == NoticeOwnerStepStart && f.Notice.Place == 3
		}) {
		t.Fatalf("the first hand-off emitted %s; want a reviewer wait at place 2 and an owner notice at place 3", encoded(effects))
	}
	if repeated, effects := Step(next, event); len(effects) != 0 || !reflect.DeepEqual(next, repeated) {
		t.Fatalf("the repeated hand-off changed the state or emitted %s; want neither", encoded(effects))
	}
}

func TestAGroupHandoffLetsAnotherTaskStartOnTheWaitingMembersOldAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		oldOccupant bool
	}{
		{name: "no prior occupant"},
		{name: "old checker", oldOccupant: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lead := AgentOccupant{Task: "a", Place: 1, Agent: "x", ClaimAgent: "s"}
			s := State{
				Issue: "L-7", Generation: 3, RunningAgentsKnown: true, LastEffect: 7,
				Tasks: []Task{
					{ID: "a", At: 1, State: TaskRunning, Line: []LineStep{
						{Phase: Testing, Role: Tester, Claim: "s", Agent: "x"},
						{Phase: StepPhase, Role: "checker", Claim: "m", Agent: "x", Together: true},
					}},
					{ID: "b", At: 1, State: TaskRunning, Wait: WaitAgent,
						Line: []LineStep{{Phase: Reviewing, Role: "critic", Claim: "m", Agent: "y"}}},
				},
				OpenRuns:      []OpenRun{{Task: "a", Place: 1, Role: Tester, Claim: "s", Entry: 1, Generation: 3}},
				RunningAgents: []AgentOccupant{lead},
				AgentWaiters: []AgentWaiter{{Generation: 3, Task: "b", Place: 1, Role: "critic", Claim: "m",
					Agent: "y", ClaimAgent: "m", Since: 100, Episode: 7,
					Start: Owe{Task: "b", Place: 1, Role: "critic", Claim: "m", Phase: Reviewing}}},
			}
			if tc.oldOccupant {
				s.RunningAgents = append(s.RunningAgents, AgentOccupant{Task: "a", Place: 2, Agent: "x", ClaimAgent: "m"})
			}
			hand := NewAwaitAgent(300, Owe{Task: "a", Place: 1, Role: Tester, Claim: "s", Phase: Testing})
			handed, _ := Step(s, hand)
			if ws := handed.AgentWaiters; len(ws) != 2 || ws[0].Task != "b" || ws[0].Episode != 7 || ws[1].Task != "a" || ws[1].Place != 2 {
				t.Fatalf("want b still queued, then a's checker waiting for the tester's agent, got %+v", ws)
			}
			if !slices.Equal(handed.RunningAgents, []AgentOccupant{lead}) {
				t.Errorf("want only a's tester to keep its reservation, got %+v", handed.RunningAgents)
			}
			next, _ := Step(handed, NewAgentAvailable(310, 3))
			if ws := next.AgentWaiters; len(ws) != 1 || ws[0].Task != "a" || ws[0].Place != 2 ||
				len(next.Owed) != 1 || next.Owed[0].Task != "b" {
				t.Errorf("want b to start and a's checker to keep waiting: waiters %+v, owed %+v", ws, next.Owed)
			}
		})
	}
}
