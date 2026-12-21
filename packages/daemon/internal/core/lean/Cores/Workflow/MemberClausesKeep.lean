import Cores.Workflow.AgentWaitRules
set_option maxErrors 100000

namespace Workflow.HeldRelease

private theorem valid_wait_frame {a b : State} (ht : b.tasks = a.tasks)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) :
    invalidAgentWait b w = invalidAgentWait a w := by
  simp only [← staleWait_eq, staleWait, taskWithId, ht, hg, WantsWait, claimOf, ho]

private theorem memberAgents_frame {a b : State} (h : MemberAgentsMatch a) (ht : b.tasks = a.tasks)
    (hrs : ∀ o ∈ b.runningAgents, o ∈ a.runningAgents) : MemberAgentsMatch b := by
  intro o hm t htask hs
  have hlook : taskWithId b o.task = taskWithId a o.task := by simp only [taskWithId, ht]
  rw [hlook] at htask
  exact h o (hrs o hm) t htask hs

private theorem memberWaits_frame {a b : State} (h : MemberWaitsUnowed a)
    (ht : b.tasks = a.tasks) (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hws : ∀ w ∈ b.agentWaiters, w ∈ a.agentWaiters) (hos : ∀ o ∈ b.owed, o ∈ a.owed) :
    MemberWaitsUnowed b := by
  intro w hm hv t htask hs o hom hkey hp
  have hlook : taskWithId b w.task = taskWithId a w.task := by simp only [taskWithId, ht]
  rw [hlook] at htask
  exact h w (hws w hm) ((valid_wait_frame ht hg ho w).symm.trans hv) t htask hs o (hos o hom) hkey hp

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

private def mixedWaits (joined : Bool) : State :=
  let head := { waiting joined with wait := WaitAgent }
  let tail : AgentWaiter := {
    waiter 2 with place := 2, role := Reviewer, claim := "I/reviewer", agent := "reviewer", claimAgent := "I/reviewer",
    start := { (waiter 2).start with place := 2, role := Reviewer, claim := "I/reviewer", phase := Reviewing } }
  { beforePoint joined true with tasks := [head], agentWaiters := [waiter 1, tail],
    runningAgents := [{ (default : AgentOccupant) with task := "t", place := 2, agent := "obsolete" }],
    owed := [{ (default : Owed) with task := "t", place := 2, role := Reviewer, claim := "I/reviewer", effect := 2 }] }

/-- Releasing an ordinary wait at a group's head makes the rest of the group stand without entering it. -/
theorem ordinary_wait_at_group_refutes :
    MemberAgentsMatch (mixedWaits true) ∧ MemberWaitsUnowed (mixedWaits true) ∧
    ((mixedWaits true).agentWaiters.map (·.place)).Nodup ∧
    (∀ w ∈ (mixedWaits true).agentWaiters, 0 < w.episode ∧ w.episode ≤ (mixedWaits true).lastEffect) ∧
    (∀ f ∈ (step (mixedWaits true) point).2, 0 < f.id) ∧
    invalidAgentWait (mixedWaits true) ((mixedWaits true).agentWaiters.getD 1 default) ≠ "" ∧
    ¬ MemberAgentsMatch (step (mixedWaits true) point).1 ∧
    ¬ MemberWaitsUnowed (step (mixedWaits true) point).1 := by
  decide +kernel

theorem ordinary_wait_at_group_control :
    MemberAgentsMatch (step (mixedWaits false) point).1 ∧
    MemberWaitsUnowed (step (mixedWaits false) point).1 ∧
    (step (mixedWaits false) point).1.owed.map (·.place) = [2, 1] := by
  decide +kernel

/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ordinary_wait_at_group_refutes
/-- info: 'Workflow.HeldRelease.DuplicateMemberWait.ordinary_wait_at_group_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ordinary_wait_at_group_control

end DuplicateMemberWait

end Workflow.HeldRelease
