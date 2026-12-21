import Cores.Workflow.AgentWaitRules
set_option maxErrors 100000

namespace Workflow.HeldRelease

namespace DuplicateMemberWait

private def tester : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "I/tester", agent := "tester" }

private def reviewer (joined : Bool) : LineStep :=
  { (default : LineStep) with role := Reviewer, phase := Reviewing, claim := "I/reviewer", agent := "reviewer",
    together := joined }

private def waiting (joined : Bool) : Task :=
  { (default : Task) with id := "t", «at» := 1, line := [tester, reviewer joined], state := TaskRunning,
    wait := if joined then "" else WaitAgent }

private def waiter (episode : Core.EffectID) : AgentWaiter :=
  { generation := 1, task := "t", place := 1, role := Tester, claim := "I/tester", agent := "tester",
    claimAgent := "I/tester", since := 1, episode, childrenHeld := false,
    start := { (default : Owe) with task := "t", place := 1, role := Tester, claim := "I/tester", phase := Testing } }

private def beforePoint (joined duplicate : Bool) : State :=
  { (default : State) with issue := "I", generation := 1, tasks := [waiting joined], runningAgentsKnown := true,
    agentWaiters := if duplicate then [waiter 1, waiter 2] else [waiter 1], lastEffect := 2 }

private def point : Event := NewWorkPoint 2 "start" "I/t/1/tester/agent-wait" 1

private def input : State := beforePoint true true

/-- A work point names only one episode. The second wait at its key stays valid after the first one owes the start. -/
theorem duplicate_member_wait_refutes :
    MemberAgentsMatch input ∧ MemberWaitsUnowed input ∧
    (input.tasks.map (·.id)).Nodup ∧ input.runningAgents.isEmpty = true ∧
    (∀ w ∈ input.agentWaiters, 0 < w.episode ∧ w.episode ≤ input.lastEffect ∧ invalidAgentWait input w = "") ∧
    0 ≤ input.lastEffect ∧ (∀ f ∈ (step input point).2, 0 < f.id) ∧
    ((step input point).1.agentWaiters.map (·.episode)) = [2] ∧
    ((step input point).1.owed.map (·.place)) = [1] ∧ ¬ MemberWaitsUnowed (step input point).1 := by
  decide +kernel

/-- With one wait at the key the same release leaves none; without a join the selected wait still starts. -/
theorem duplicate_member_wait_control :
    MemberWaitsUnowed (step (beforePoint true false) point).1 ∧
    (step (beforePoint true false) point).1.agentWaiters.isEmpty = true ∧
    (step (beforePoint true false) point).1.owed.map (·.place) = [1] ∧
    MemberWaitsUnowed (step (beforePoint false true) point).1 ∧
    (step (beforePoint false true) point).1.owed.map (·.place) = [1] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms duplicate_member_wait_refutes
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms duplicate_member_wait_control

end DuplicateMemberWait

end Workflow.HeldRelease
