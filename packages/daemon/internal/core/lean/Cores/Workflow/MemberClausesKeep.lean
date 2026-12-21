import Cores.Workflow.AgentWaitRules

namespace Workflow.HeldRelease

namespace DuplicateMemberWait

private def tester : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "I/tester", agent := "tester" }

private def reviewer (joined : Bool) : LineStep :=
  { (default : LineStep) with
    role := Reviewer, phase := Reviewing, claim := "I/reviewer", agent := "reviewer", together := joined }

private def waiting (joined : Bool) : Task :=
  { (default : Task) with
    id := "t", «at» := 1, line := [tester, reviewer joined], state := TaskRunning,
    wait := if joined then "" else WaitAgent }

private def waiter (episode : Core.EffectID) : AgentWaiter :=
  {
    generation := 1, task := "t", place := 1, role := Tester, claim := "I/tester", agent := "tester",
    claimAgent := "I/tester", since := 1, episode, childrenHeld := false,
    start := { (default : Owe) with task := "t", place := 1, role := Tester, claim := "I/tester", phase := Testing } }

private def beforePoint (joined duplicate : Bool) : State :=
  { (default : State) with
    issue := "I", generation := 1, tasks := [waiting joined], runningAgentsKnown := true,
    agentWaiters := if duplicate then [waiter 1, waiter 2] else [waiter 1], lastEffect := 2 }

private def point : Event := NewWorkPoint 2 "start" "I/t/1/tester/agent-wait" 1

private def input : State := beforePoint true true

/-- A work point names only one episode. The second wait at its key stays valid after the first one owes the start. -/
theorem duplicate_member_wait_refutes :
    MemberAgentsMatch input ∧ MemberWaitsUnowed input ∧
    ¬ MemberWaitsUnique input ∧ NoGroupedTaskAgentWait input ∧
    (input.tasks.map (·.id)).Nodup ∧ input.runningAgents.isEmpty = true ∧
    (∀ w ∈ input.agentWaiters, 0 < w.episode ∧ w.episode ≤ input.lastEffect ∧ invalidAgentWait input w = "") ∧
    0 ≤ input.lastEffect ∧ (∀ f ∈ (step input point).2, 0 < f.id) ∧
    ((step input point).1.agentWaiters.map (·.episode)) = [2] ∧
    ((step input point).1.owed.map (·.place)) = [1] ∧ ¬ MemberWaitsUnowed (step input point).1 := by
  decide +kernel

/-- With one wait at the key the same release leaves none; without a join the selected wait still starts. -/
theorem duplicate_member_wait_control :
    MemberWaitsUnique (beforePoint true false) ∧
    MemberWaitsUnowed (step (beforePoint true false) point).1 ∧
    (step (beforePoint true false) point).1.agentWaiters.isEmpty = true ∧
    (step (beforePoint true false) point).1.owed.map (·.place) = [1] ∧
    MemberWaitsUnowed (step (beforePoint false true) point).1 ∧
    (step (beforePoint false true) point).1.owed.map (·.place) = [1] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_refutes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms duplicate_member_wait_refutes
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.duplicate_member_wait_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms duplicate_member_wait_control

private def mixedWaits (joined : Bool) : State :=
  let initial := waiting joined
  let head := { initial with wait := WaitAgent }
  let second := waiter 2
  let tail : AgentWaiter :=
    { second with
      place := 2, role := Reviewer, claim := "I/reviewer", agent := "reviewer", claimAgent := "I/reviewer",
      start := { second.start with place := 2, role := Reviewer, claim := "I/reviewer", phase := Reviewing } }
  let base := beforePoint joined true
  { base with
    tasks := [head], agentWaiters := [waiter 1, tail],
    runningAgents := [{ (default : AgentOccupant) with task := "t", place := 2, agent := "obsolete" }],
    owed := [{ (default : Owed) with task := "t", place := 2, role := Reviewer, claim := "I/reviewer", effect := 2 }] }

/-- Releasing an ordinary wait at a group's head makes the rest of the group stand without entering it. -/
theorem ordinary_wait_at_group_refutes :
    MemberAgentsMatch (mixedWaits true) ∧ MemberWaitsUnowed (mixedWaits true) ∧
    MemberWaitsUnique (mixedWaits true) ∧ ¬ NoGroupedTaskAgentWait (mixedWaits true) ∧
    ((mixedWaits true).agentWaiters.map (·.place)).Nodup ∧
    (∀ w ∈ (mixedWaits true).agentWaiters, 0 < w.episode ∧ w.episode ≤ (mixedWaits true).lastEffect) ∧
    (∀ f ∈ (step (mixedWaits true) point).2, 0 < f.id) ∧
    invalidAgentWait (mixedWaits true) ((mixedWaits true).agentWaiters.getD 1 default) ≠ "" ∧
    ¬ MemberAgentsMatch (step (mixedWaits true) point).1 ∧
    ¬ MemberWaitsUnowed (step (mixedWaits true) point).1 := by
  decide +kernel

theorem ordinary_wait_at_group_control :
    NoGroupedTaskAgentWait (mixedWaits false) ∧
    MemberAgentsMatch (step (mixedWaits false) point).1 ∧
    MemberWaitsUnowed (step (mixedWaits false) point).1 ∧
    (step (mixedWaits false) point).1.owed.map (·.place) = [2, 1] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_refutes' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms ordinary_wait_at_group_refutes
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms ordinary_wait_at_group_control

private def lastWait (joined held : Bool) : State :=
  let task := waiting joined
  let original := (mixedWaits true).agentWaiters.getD 1 default
  let base := beforePoint joined false
  let other : Task := {
    (default : Task) with id := "b", «at» := 1, line := [reviewer false], state := TaskRunning }
  { base with
    tasks := [{ task with «at» := if joined then 1 else 2, wait := if held && !joined then WaitAgent else "" }, other],
    agentWaiters := if held then [original] else [],
    runningAgents := [{ task := "b", place := 1, agent := "reviewer", claimAgent := "I/reviewer", childrenHeld := false }],
    runs := [{ (default : Run) with task := "t", place := 2, role := Reviewer, claim := "I/reviewer", entry := 2 }] }

private def lastReport : Event := NewReport 3
  { (default : Report) with
    task := "t", role := Reviewer, claim := "I/reviewer", serving := 1, generation := 1, entry := 1 }

private def lastView (s : State) : State :=
  { s with tasks := s.tasks.set 0 (memberView (s.tasks.getD 0 default) 2) }

/-- A report of the last member sees its valid held start even in the last-member view. -/
theorem last_member_stale_reowe_refused :
    let s := lastWait true true
    MemberAgentsMatch s ∧ MemberWaitsUnowed s ∧ MemberWaitsUnique s ∧ NoGroupedTaskAgentWait s ∧
    (s.tasks.map (·.id)).Nodup ∧ s.runningAgentsKnown = true ∧ s.runningAgents.length = 1 ∧
    (∀ w ∈ s.agentWaiters, 0 < w.episode ∧ w.episode ≤ s.lastEffect ∧ invalidAgentWait s w = "") ∧
    reportMember s lastReport.report = (0, 2) ∧ runsFreeAt (lastView s) "t" 2 = false ∧
    0 ≤ s.lastEffect ∧ (∀ f ∈ (step s lastReport).2, 0 < f.id) ∧
    (step s lastReport).1.owed.isEmpty = true ∧
    MemberWaitsUnowed (step s lastReport).1 := by
  decide +kernel

/-- At the same place without the held start, the projected state permits a re-owe. -/
theorem last_member_stale_reowe_control :
    runsFreeAt (lastView (lastWait false true)) "t" 2 = false ∧
    runsFreeAt (lastView (lastWait true false)) "t" 2 = true := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms last_member_stale_reowe_refused
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.last_member_stale_reowe_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms last_member_stale_reowe_control

end DuplicateMemberWait

end Workflow.HeldRelease
