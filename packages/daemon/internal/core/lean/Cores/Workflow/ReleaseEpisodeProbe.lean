import Cores.Workflow.StartAgentStep
set_option maxErrors 100000

namespace Workflow

namespace ReleaseMemberEpisode

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

def implementer : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", agent := "x",
    implements := true, together := true }

def waiting : AgentWaiter :=
  { (default : AgentWaiter) with generation := 3, task := "a", place := 1, role := Tester,
    agent := "x", claim := "t", claimAgent := "t", episode := 2, since := 200,
    start := { (default : Owe) with task := "a", place := 1, role := Tester, phase := Testing, claim := "t" } }

def before : State :=
  { (default : State) with issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 0,
    tasks := [ { (default : Task) with id := "a", state := TaskRunning, «at» := 1, line := [tester, implementer] },
      { (default : Task) with id := "z", state := TaskRunning, «at» := 1,
        line := [{ implementer with claim := "z", together := false }] } ],
    rows := [{ (default : Row) with task := "a", place := 2, role := Implementer, completed := 10, commit := "old" }],
    runningAgents := [{ task := "z", place := 1, agent := "x", claimAgent := "z", childrenHeld := false }],
    agentWaiters := [waiting] }

def event : PullRequestEvent :=
  { (default : PullRequestEvent) with task := "a", own := true,
    pullRequest := { (default : PullRequest) with state := PullRequestClosed, head := "old" } }

theorem witness :
    AgentInv before ∧ 0 ≤ before.lastEffect.toInt ∧ IdsPositive (pullRequestEvent before 200 event).2 ∧
    ((pullRequestEvent before 200 event).1.agentWaiters.map fun w => (w.place, w.episode)) = [(2, 2)] ∧
    ¬ AgentInv (pullRequestEvent before 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

def unjoined : State :=
  { before with tasks := [{ before.tasks.getD 0 default with wait := WaitAgent,
    line := [tester, { implementer with together := false }] }, before.tasks.getD 1 default] }

theorem control :
    AgentInv unjoined ∧ (pullRequestEvent unjoined 200 event).2 = [] ∧
    AgentInv (pullRequestEvent unjoined 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

def minted : State := { before with lastEffect := waiting.episode }

theorem minted_control :
    AgentInv minted ∧
    ((pullRequestEvent minted 200 event).1.agentWaiters.map fun w => (w.place, w.episode)) = [(1, 2), (2, 4)] ∧
    AgentInv (pullRequestEvent minted 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end ReleaseMemberEpisode

/-- info: 'Workflow.ReleaseMemberEpisode.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.witness
/-- info: 'Workflow.ReleaseMemberEpisode.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.control
/-- info: 'Workflow.ReleaseMemberEpisode.minted_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.minted_control

end Workflow
