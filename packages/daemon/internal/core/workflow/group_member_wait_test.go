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
