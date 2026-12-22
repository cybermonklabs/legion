package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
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

func TestBusyJoinedMemberWithdrawsAllOwesAtItsPlace(t *testing.T) {
	t.Parallel()
	const place = 4
	reviewer := Owed{Effect: 1, Claim: cReviewer, Task: "a", Place: place, Role: Reviewer, Entry: 1}
	older := Owed{Effect: 2, Claim: "LEG-7/former-tester", Task: "a", Place: place, Role: Tester, Entry: 2}
	otherMember := Owed{Effect: 3, Claim: cReviewer, Task: "a", Place: 5, Role: Reviewer, Entry: 3}
	otherTask := Owed{Effect: 4, Claim: cReviewer, Task: "b", Place: place, Role: Reviewer, Entry: 4}
	for _, tc := range []struct {
		name    string
		old     []Owed
		subject []string
	}{
		{name: "same role", old: []Owed{reviewer}, subject: []string{"LEG-7/a/4/reviewer/1"}},
		{name: "both roles", old: []Owed{reviewer, older}, subject: []string{"LEG-7/a/4/reviewer/1", "LEG-7/a/4/tester/2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sharedAgentGroup()
			s.Tasks[0].Line[2].Agent = "lead"
			s.RunningAgentsKnown = true
			s.RunningAgents = []AgentOccupant{{Task: "b", Place: place, Agent: "shared", ClaimAgent: cReviewer}}
			s.Owed = append(slices.Clone(tc.old), otherMember, otherTask)
			s.LastEffect = 4
			next, effects := Step(s, NewReport(200, implementerReport()))
			if len(next.AgentWaiters) != 1 {
				t.Fatalf("agent queue = %+v, want one valid wait at a/4", next.AgentWaiters)
			}
			w := next.AgentWaiters[0]
			if w.Task != "a" || w.Place != place || w.Role != Reviewer || invalidAgentWait(next, w) != "" {
				t.Fatalf("agent queue = %+v, want a valid reviewer wait at a/4", next.AgentWaiters)
			}
			if slices.ContainsFunc(next.Owed, func(o Owed) bool { return o.Task == "a" && o.Place == place }) {
				t.Fatalf("the busy reviewer still has an owe beside its wait: %+v", next.Owed)
			}
			if !slices.Contains(next.Owed, otherMember) || !slices.Contains(next.Owed, otherTask) {
				t.Fatalf("the busy reviewer withdrew an owe outside a/4: %+v", next.Owed)
			}
			wait := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectAwaitAgent && f.ID == w.Episode })
			for i, owed := range tc.old {
				want := core.Moot{Kind: ObligationStep, Subject: tc.subject[i], Episode: int64(owed.Effect), By: core.EntrySuperseded}
				withdrawn := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectMoot && f.Moot == want })
				if withdrawn < 0 || withdrawn >= wait {
					t.Fatalf("effects = %s, want withdrawal of %+v before the wait", encoded(effects), want)
				}
			}
		})
	}
}

// A stale report of a step whose start waits for its agent is refused alone, also where the step
// is a group's first member, whose task waits for nothing while the member's start waits in the
// agent queue: rule 8c owes the entry again only to a step that runs free and has a recorded
// running row. The release of the member's wait owes the fresh entry. A wait of an earlier
// generation does not hold the re-owe back when the running row is present.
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
	free := with(waiting, func(s *State) {
		s.AgentWaiters = nil
		s.RunningAgentsKnown = true
		s.RunningAgents = []AgentOccupant{{Task: "a", Place: 3, Agent: "tester", ClaimAgent: cTester}}
	})
	staleWait := with(free, func(s *State) {
		s.AgentWaiters = slices.Clone(waiting.AgentWaiters)
		s.AgentWaiters[0].Generation = 2
	})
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

func testAndReviewAtMerge(together bool) State {
	pull := PullRequest{State: PullRequestMerged, Head: "h2", Repo: "acme/widgets", Number: 42, Task: "a"}
	impl, tester, reviewer := implementedRow(), testedRow(200), reviewedRow(DecisionApproved, pull.Head)
	impl.Place, tester.Place, reviewer.Place = 1, 2, 3
	reviewer.Verdict = VerdictPass
	task := Task{
		ID: "a", At: 2, State: TaskRunning, PullState: pull.State, PullHead: pull.Head,
		Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			{Phase: Testing, Role: Tester, Claim: cTester},
			{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Together: together},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		},
	}
	if together {
		task.GroupTaken = []int64{2, 3}
	}
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, PullRequest: pull,
		Tasks: []Task{task}, Rows: []Row{impl, tester, reviewer},
		Runs: []Run{run(1, Implementer, cImplementer, 1), run(2, Tester, cTester, 1), run(3, Reviewer, cReviewer, 1)},
	}
}

func TestAStaleEarlierMemberDoesNotSendMergedWorkBack(t *testing.T) {
	t.Parallel()
	for _, intoIssueBase := range []bool{false, true} {
		name, wantPlace := "main", int64(3)
		if intoIssueBase {
			name, wantPlace = "issue_base", 2
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := testAndReviewAtMerge(true)
			start.Tasks[0].At, start.Tasks[0].GroupTaken = 3, []int64{3}
			start.Rows[1].Commit = "h1"
			start.Tasks[0].PullMergedIntoIssueBase = intoIssueBase
			start.PullRequest.MergedIntoIssueBase = intoIssueBase
			got, effects := Step(start, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: start.PullRequest}))
			if a := got.Tasks[0]; a.At != wantPlace || a.Pass != 0 || a.State != TaskRunning {
				t.Errorf("after the merge task a stands at %d (%s), pass %d; want it running at %d with pass 0 (effects %s)",
					a.At, a.State, a.Pass, wantPlace, encoded(effects))
			}
		})
	}
}

func TestAMergeDoesNotReturnAJoinedTestFailure(t *testing.T) {
	t.Parallel()
	for _, together := range []bool{false, true} {
		name := "serial"
		if together {
			name = "joined"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := testAndReviewAtMerge(together)
			tester := &start.Rows[1]
			tester.Verdict, tester.Summary, tester.Report = VerdictFail, "tests fail", failBody
			if together {
				start.Tasks[0].GroupReturnTo = 1
			}
			fact := NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: start.PullRequest})
			got, effects := Step(start, fact)
			if a := got.Tasks[0]; a.At != 2 || a.Pass != 0 || a.State != TaskRunning {
				t.Errorf("after the merge task a stands at %d (%s), pass %d; want it left at testing with pass 0", a.At, a.State, a.Pass)
			}
			if slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.MovedBack || e.Kind == EffectEndStep && e.Step.ReturnedTo != 0
			}) {
				t.Errorf("the merge sent task a back: %s", encoded(effects))
			}
			if !together {
				if len(effects) != 0 {
					t.Errorf("the serial merge at testing emitted %s, want no effects", encoded(effects))
				}
				failure := testerReport(func(r *Report) { r.Verdict, r.Summary, r.Body = VerdictFail, tester.Summary, tester.Report })
				_, effects := Step(start, NewReport(300, failure))
				if !slices.ContainsFunc(effects, func(e Effect) bool {
					return e.Kind == EffectRefuse && e.Refuse.Code == "FAILED_INPUTS_ON_MAIN" && strings.Contains(e.Refuse.Words, "the failure is main's")
				}) {
					t.Errorf("the serial tester's failure of merged work was not refused: %s", encoded(effects))
				}
				return
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectRoleMessage && e.Message.To == cTester && strings.Contains(e.Message.Body, "the failure is main's")
			}) {
				t.Errorf("the merge did not tell the tester that the failure is main's: %s", encoded(effects))
			}
			_, repeated := Step(got, fact)
			if len(repeated) != 0 {
				t.Errorf("the already told merge emitted effects again: %s", encoded(repeated))
			}
		})
	}
}
