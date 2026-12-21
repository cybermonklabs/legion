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
