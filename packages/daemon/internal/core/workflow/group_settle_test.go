package workflow

import (
	"slices"
	"testing"
)

// groupSettleState is LEG-7 on an attesting plan (attesting) whose task c, the attester of a and b,
// stands at a group of joined steps, its second step second as line names it, both attesting; and
// whose task y, the reviewer of a's work alone, waits for attestation with its reviewer's own
// approval of its head y1 standing on a row that reported, its join of a current: the next settle of
// attestations moves y on past its last step (settleAttestations), whatever moves the step that
// settles.
func groupSettleState(second LineStep) State {
	second.Together = true
	return with(attesting(), func(s *State) {
		s.Tasks[2].Line = []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}, second}
		s.Tasks = append(s.Tasks, Task{ID: "y", Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "LEG-7/reviewer-2", Attests: true}},
			At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"}, JoinedHead: "y1", JoinedInputs: []Input{{Key: "a", Head: "a1"}},
			JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "y1"})
		s.Runs = append(s.Runs,
			Run{Task: "c", Place: 2, Role: second.Role, Claim: second.Claim, Entry: 1, Given: true},
			Run{Task: "y", Place: 1, Role: Reviewer, Claim: "LEG-7/reviewer-2", Entry: 1, Given: true})
		s.OpenRuns = []OpenRun{
			{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Generation: 3},
			{Task: "c", Place: 2, Role: second.Role, Claim: second.Claim, Entry: 1, Generation: 3},
		}
		s.Rows = []Row{{Task: "y", Place: 1, Role: Reviewer, Claim: "LEG-7/reviewer-2", Commit: "y1", Summary: "reviewed", Record: "rec-y",
			Version: 1, Report: reviewBody, Session: "s-reviewer-2", Completed: 150, Decision: ReviewDecision{State: DecisionApproved, Head: "y1"}}}
	})
}

// yMovedOn fails unless y left its wait for attestation and moved past its last step.
func yMovedOn(t *testing.T, s State, effects []Effect) {
	t.Helper()
	ti, _ := taskIndex(s.Tasks, "y")
	if y := s.Tasks[ti]; y.Wait != "" || y.State != TaskPassed {
		t.Fatalf("y after the step = %+v (effects %s), want it moved on past its last step: the settle that follows a member's report moves every task it would move", y, encoded(effects))
	}
}

// A member's report is followed, in the same step, by the settle of attestations, which moves y on
// as it would after the report of a step of its own; the report of c's tester, a member whose group
// has not decided, moves c nowhere. The fault it catches is the settle run while the member's report
// is under way (stepping.group set), under which the group takes y's move for the tester's and y
// stays in its wait.
func TestTheSettleAfterAMembersReportMovesATaskItReleases(t *testing.T) {
	t.Parallel()
	start := groupSettleState(LineStep{Phase: StepPhase, Role: trCritic, Claim: trClaim, Type: TypeReview})
	after, effects := Step(start, NewReport(200, cReport(nil)))
	yMovedOn(t, after, effects)
	if c := after.Tasks[2]; c.State != TaskRunning || c.At != 1 || !slices.Equal(c.GroupTaken, []int64{1}) {
		t.Fatalf("c after its tester's pass = %+v, want it running at its group, the tester's report taken and its critic's not", c)
	}
}

// A reviewer member whose completion leaves its round open has not reported: the group neither
// takes its report, forgets its agent, nor starts it again, while the settle that follows its
// completion moves y on. The fault it catches is the settle run while the member's report is under
// way, under which y's move marks the reviewer reported, the group reads its open round as one to run
// again, and owes the reviewer a second start.
func TestAReviewerMemberWithAnOpenRoundStaysRunningThroughTheSettle(t *testing.T) {
	t.Parallel()
	start := with(groupSettleState(LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}), func(s *State) {
		s.Tasks[2].GroupTaken = []int64{1}
		s.Rows = append(s.Rows, cRow(cReport(nil), 150))
	})
	review := Report{Key: "c-review", Claim: cReviewer, Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1, Commit: "c1",
		Summary: "reviewed", Body: reviewBody, Record: "rec-c-review", Version: 1, Session: "s-reviewer",
		Read: AttestationRead{Task: "c", Position: 2, Entry: 1, Attempt: 1, Head: "c1", Inputs: bothInputs}}
	after, effects := Step(start, NewReport(200, review))
	yMovedOn(t, after, effects)
	if c := after.Tasks[2]; c.State != TaskRunning || !slices.Equal(c.GroupTaken, []int64{1}) {
		t.Fatalf("c after its reviewer's completion with its round open = %+v, want its group to keep the tester's report alone", c)
	}
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.Task == "c" && f.Owe.Role == Reviewer {
			t.Fatalf("the reviewer's completion with its round open owed the reviewer a start again: %s", encoded(effects))
		}
	}
}

func TestPassedFinalStepsTakeTheMergeWhenTheAttestationGateOpens(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		joined bool
	}{{"serial", false}, {"joined", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := attesting()
			s.PullRequest.Repo = "o/r"
			s.Tasks[2].PullRepo, s.Tasks[2].PullNumber = "o/r", 12
			s.PullRequest.MergeState = MergeStateClean
			s.Tasks[2].JoinedHead, s.Tasks[2].JoinedInputs = "c1", slices.Clone(bothInputs)
			s.Tasks[2].Line = append(s.Tasks[2].Line,
				LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true, Together: tc.joined},
				LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
			if tc.joined {
				s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true})
			}

			s, effects := Step(s, NewReport(200, cReport(nil)))
			c := s.Tasks[2]
			if tc.joined && (c.At != 1 || !slices.Equal(c.GroupTaken, []int64{1})) || !tc.joined && c.At != 2 {
				t.Fatalf("after the tester's pass: c at %d, takes %v, effects %s", c.At, c.GroupTaken, encoded(effects))
			}
			s.Rows = putRow(s.Rows, Row{Task: "c", Place: 2, Role: Reviewer, Decision: ReviewDecision{
				State: DecisionApproved, Head: "c1", Person: true}})
			review := Report{Key: "c-review", Claim: cReviewer, Role: Reviewer, Task: "c", Generation: 3, Serving: 3, Entry: 1,
				Commit: "c1", Verdict: VerdictPass, Summary: "reviewed", Body: reviewBody, Record: "rec-c-review", Version: 1,
				Session: "s-reviewer", Read: AttestationRead{Task: "c", Position: 2, Entry: 1, Attempt: 1, Head: "c1", Inputs: bothInputs}}
			s, effects = Step(s, NewReport(300, review))
			c = s.Tasks[2]
			if c.State != TaskRunning || c.At != 2 || c.Wait != WaitAttestation || c.PassedHead != "c1" ||
				s.Tasks[0].State != TaskDone || s.Tasks[1].State != TaskDone {
				t.Fatalf("after both passes: tasks %+v, want both inputs done and c waiting for its gate at c1 (effects %s)",
					s.Tasks, encoded(effects))
			}

			// The merge handler writes the pull request before the runner loads the settle.
			s.PullRequest.State, s.Tasks[2].PullState = PullRequestMerged, PullRequestMerged
			s, effects = Step(s, NewSettle(400))
			assertTookGateMerge(t, s.Tasks[2], effects)
		})
	}
}

func TestAPullRequestTakeLeavesTheFinalJoinAtTheGateUntilItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		joined bool
	}{{"serial", false}, {"joined", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := held()
			s.Attests = true
			a := &s.Tasks[0]
			a.Line = append(a.Line[:2:2], LineStep{Phase: Merging, Role: Merger, Claim: cMerger})
			a.Line[1].Implements, a.Line[1].Together = true, tc.joined
			if tc.joined {
				a.At, a.GroupTaken = 1, []int64{1}
				s.Rows = putRow(s.Rows, Row{Task: "a", Place: 1, Role: Planner, Commit: "h2", Completed: 100})
			}
			open := heldPullRequest("h2")
			a.PullState, a.PullHead, a.PullRepo, a.PullNumber = open.State, open.Head, open.Repo, open.Number
			s, effects := Step(s, pullRequestAt(300, open, true, false))
			if a := s.Tasks[0]; !WaitsAtMergeGate(a) || a.At != 2 || len(a.GroupTaken) != 0 {
				t.Fatalf("after the pull request released the held implementer: task %+v, want it waiting at the gate without a member take (effects %s)",
					a, encoded(effects))
			}

			open.State, s.Tasks[0].PullState = PullRequestMerged, PullRequestMerged
			s, merged := Step(s, pullRequestAt(400, open, true, false))
			if a := s.Tasks[0]; tc.joined && (!WaitsAtMergeGate(a) || len(merged) != 0) {
				t.Fatalf("the pull-request event at the joined gate changed the task or emitted effects: %+v, %s", a, encoded(merged))
			}
			s, effects = Step(s, NewSettle(400))
			assertTookGateMerge(t, s.Tasks[0], append(merged, effects...))
		})
	}
}

func assertTookGateMerge(t *testing.T, task Task, effects []Effect) {
	t.Helper()
	place := int64(len(task.Line))
	if task.At != place || task.State != TaskVerifying || task.Wait != "" || task.Pass != 0 {
		t.Errorf("%s at %d in %s, wait %q, returns %d; want verifying at merge place %d without a wait or return",
			task.ID, task.At, task.State, task.Wait, task.Pass, place)
	}
	want := PullRequestKey{Repo: task.PullRepo, Number: task.PullNumber}
	var takes []Effect
	for _, e := range effects {
		if e.Kind == EffectTakeMerge {
			takes = append(takes, e)
		}
	}
	if len(takes) != 1 || takes[0].Step.Task != task.ID || takes[0].Step.Place != place || takes[0].Merge != want {
		t.Fatalf("want one take_merge for %v, task %s at %d; effects %s", want, task.ID, place, encoded(effects))
	}
}
