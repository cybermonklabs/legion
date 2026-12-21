package workflow

import (
	"slices"
	"testing"
)

// sharedAgentGroup is task a at its implementing step on its open pull request at h2, whose tester
// and reviewer are joined (tester+reviewer) and name one agent, shared: one agent works both steps,
// so they take their turns. The implementer's completion moves the task into the group (a
// completion with no pull request known is held and moves nothing).
func sharedAgentGroup() State {
	return with(atImplementing(PullRequest{State: PullRequestOpen, Head: "h2"}), func(s *State) {
		s.Tasks[0].Line[2].Agent, s.Tasks[0].Line[3].Agent = "shared", "shared"
		s.Tasks[0].Line[3].Together = true
	})
}

// memberWaitSubject is the subject of the start obligation of the reviewer's wait for its agent at
// place 4 of task a.
const memberWaitSubject = "LEG-7/a/4/reviewer/agent-wait"

// A member of a group whose agent another member holds waits for it as any step waits for its
// agent: an await_agent of its own start at its own place, with its start obligation, in the agent
// queue, while the task waits for nothing and stands at its group's first member. When the other
// member's report frees the agent, the wait ends as started and the member's task is owed from the
// wait, at its place.
//
// The fault it catches is a member that waits in the group with no wait of its own: the start
// obligation of its entry is withdrawn with no held start to answer for it, and nothing shows it
// waits (the agent queue holds no wait of it).
func TestAMemberWhoseAgentIsBusyWaitsInTheAgentQueue(t *testing.T) {
	t.Parallel()
	entered, effects := Step(sharedAgentGroup(), NewReport(200, implementerReport()))
	waits := slices.IndexFunc(effects, func(f Effect) bool {
		return f.Kind == EffectAwaitAgent && f.Owe.Task == "a" && f.Owe.Place == 4 && f.Owe.Role == Reviewer
	})
	opened := slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectOpen && f.Open.Kind == "start" && f.Open.Subject == memberWaitSubject
	})
	if waits < 0 || !opened {
		t.Fatalf("the reviewer whose agent the tester holds = effects %s, want an await_agent of its start at place 4 and its start obligation open", encoded(effects))
	}
	if a := entered.Tasks[0]; a.At != 3 || a.Wait != "" {
		t.Fatalf("task a after its group entered = %+v, want it at its group's first member, waiting for nothing", a)
	}
	if !slices.ContainsFunc(entered.AgentWaiters, func(w AgentWaiter) bool { return w.Task == "a" && w.Place == 4 }) {
		t.Fatalf("the agent queue after the group entered = %+v, want the reviewer's wait at place 4", entered.AgentWaiters)
	}

	freed, effects := Step(entered, NewReport(300, testerPass()))
	closed := slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectClose && f.Close.Subject == memberWaitSubject
	})
	owed := slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectOweTask && f.Owe.Place == 4 && f.Owe.Role == Reviewer && f.Owe.FromAgentWait
	})
	if !closed || !owed {
		t.Fatalf("the tester's pass that frees the shared agent = effects %s, want the reviewer's wait closed and its task owed from the wait at place 4", encoded(effects))
	}
	if len(freed.AgentWaiters) != 0 {
		t.Fatalf("the agent queue after the reviewer started = %+v, want it empty", freed.AgentWaiters)
	}
}

// A stale report of a step whose start waits for its agent is refused alone, also where the step
// is a group's first member, whose task waits for nothing while the member's start waits in the
// agent queue: rule 8c owes the entry again only to a step that runs free, and the release of the
// member's wait owes the fresh entry. Without the member's wait, or with a wait of an earlier
// generation (no wait the core keeps: invalidAgentWait), the same report owes the entry again.
func TestAStaleReportOfAWaitingGroupHeadOwesNothing(t *testing.T) {
	t.Parallel()
	// waiting is staleTester with the reviewer joined to the tester, so task a stands at its group
	// [3, 4], and the tester's start of entry 2 held in the agent queue.
	waiting := with(staleTester(), func(s *State) {
		s.Tasks[0].Line[3].Together = true
		s.AgentWaiters = []AgentWaiter{{Generation: 3, Task: "a", Place: 3, Role: Tester, Claim: cTester, ClaimAgent: cTester,
			Since: 150, Episode: 1, Start: Owe{Claim: cTester, Role: Tester, Task: "a", Place: 3, Phase: Testing, Entry: 2}}}
		s.LastEffect = 1
	})
	free := with(waiting, func(s *State) { s.AgentWaiters = nil })
	staleWait := with(waiting, func(s *State) { s.AgentWaiters[0].Generation = 2 })
	stale := testerReport(func(r *Report) { r.Commit = "h1" })
	for _, c := range []struct {
		name, control string
		start         State
		reowes        bool
	}{
		{"the first member's start waits for its agent: the refusal alone", "rule 8c reads only the task's wait and owes a start beside the held one", waiting, false},
		{"the first member runs free: the entry is owed again", "a stale report owes nothing where its step runs free", free, true},
		{"a wait of an earlier generation is no wait: the entry is owed again", "any wait at the place, kept or not, holds the re-owe back", staleWait, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(c.start, NewReport(200, stale))
			reowes := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectOweEntry && f.Owe.Task == "a" })
			refused := slices.ContainsFunc(effects, func(f Effect) bool {
				return f.Kind == EffectRefuse && f.Refuse.Code == "HANDOFF_STALE_ENTRY"
			})
			if reowes != c.reowes || !refused {
				t.Fatalf("the stale report emitted %s, want the entry owed again %v and HANDOFF_STALE_ENTRY\nthis case catches: %s", encoded(effects), c.reowes, c.control)
			}
		})
	}
}

func TestReviewApprovalAttestsEachInputWithOrWithoutAGroup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		together bool
	}{
		{name: "serial"},
		{name: "joined", together: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := attesting()
			c := &s.Tasks[2]
			c.JoinedHead, c.JoinedInputs = "c1", slices.Clone(bothInputs)
			c.Line = append(c.Line, LineStep{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Type: TypeReview, Attests: true, Together: tc.together})
			s.PullRequest.MergeState = MergeStateClean
			if tc.together {
				s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1, Given: true})
				s.OpenRuns = []OpenRun{
					{Generation: 3, Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1},
					{Generation: 3, Task: "c", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 1},
				}
			}

			s, effects := Step(s, NewReport(200, cReport(nil)))
			if row := rowAt(s.Rows, "c", 1, Tester); row.Record != "rec-c" {
				t.Fatalf("tester report not taken: row %+v, effects %s", row, encoded(effects))
			}
			s.Rows = putRow(s.Rows, Row{Task: "c", Place: 2, Role: Reviewer, Decision: ReviewDecision{State: DecisionApproved, Head: "c1"}})
			review := reviewerReport()
			review.Task, review.Commit = "c", "c1"
			s, effects = Step(s, NewReport(300, review))
			if c := s.Tasks[2]; !stepsPassed(c) {
				t.Fatalf("task c did not pass after both reports: task %+v, effects %s", c, encoded(effects))
			}

			for _, want := range []Attestation{
				{Task: "a", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: VerdictPass, Report: "rec-review"},
				{Task: "b", Attester: "c", Position: 2, Entry: 1, Attempt: 1, SourceHead: "b1", ReadHead: "c1", Verdict: VerdictPass, Report: "rec-review"},
			} {
				got, ok := evidenceOf(s.Evidence, want.Task, want.Attester, want.Position)
				if !ok || got != want {
					t.Errorf("review attestation of %s = %+v, want %+v", want.Task, got, want)
				}
			}
		})
	}
}
