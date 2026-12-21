import Cores.Workflow.AgentWaitRules
import Cores.Workflow.Progress

namespace Workflow

def StartReady (s : State) (j : Nat) : Prop :=
  (s.agentWaiters.getD j default).episode ≠ 0 ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    staleWait s (s.agentWaiters.getD j default) = "" ∧ WaitReady s j

instance (s : State) (j : Nat) : Decidable (StartReady s j) := by unfold StartReady; infer_instance


namespace C5Witness
def turnLineY : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" },
    { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", agent := "y", together := true } ]

/-- The checker's start (place 3), held for agent `agent` (episode 5). -/
def checkerWait (agent : String) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 3, role := "checker", claim := "c", agent := agent, claimAgent := "c",
    since := 100, episode := 5,
    start := { (default : Owe) with claim := "c", role := "checker", task := "a", place := 3, phase := StepPhase } }


end C5Witness

namespace HeldRelease

def HeldStartsOwned (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.episode ≠ 0

instance (s : State) : Decidable (HeldStartsOwned s) := by unfold HeldStartsOwned; infer_instance

/-- No running agent is of a task whose step waits for its agent. -/
def WaitersRunNothing (s : State) : Prop :=
  ∀ o ∈ s.runningAgents, (taskWithId s o.task).all (fun t => t.wait != WaitAgent) = true

instance (s : State) : Decidable (WaitersRunNothing s) := by unfold WaitersRunNothing; infer_instance

/-- One row per task and place: the running-step query sorts task ids by byte order and places by number
(`pods.go:460-477`), and `plan_steps` has a primary key with task and position. `put` needs that order to
replace the same occupant `startIdentity` reads. -/
def OrderedOccupants (s : State) : Prop := s.runningAgents.Pairwise OccBefore

instance (s : State) : Decidable (OrderedOccupants s) := by unfold OrderedOccupants; infer_instance

/-- The loader's contracts the hand-on reads. -/
def LoadContract (s : State) : Prop :=
  WaitersRunNothing s ∧ HeldStartsOwned s ∧ MemberAgentsMatch s ∧ MemberWaitsUnowed s ∧ OrderedOccupants s ∧
    MemberWaitsUnique s ∧ NoGroupedTaskAgentWait s

instance (s : State) : Decidable (LoadContract s) := by unfold LoadContract; infer_instance


namespace Witness

/-- One implementer step, of logical agent `x`, under `claim`. -/
def xLine (claim : String) : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent := "x" }]

def xTask (id claim : String) (state : TaskState) («at» : Int64) : Task :=
  { (default : Task) with id, line := xLine claim, «at», state }

/-- The start of task `task`'s implementer step at place 1, under `claim`. -/
def startOf (task claim : String) : Owe :=
  { (default : Owe) with claim, role := Implementer, task, place := 1, phase := Implementing }


end Witness

open Witness

namespace GroupOccupantReplaced

def earlier : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 1, role := Implementer, claim := "ia", agent := "x", claimAgent := "ia",
    episode := 1, start := startOf "a" "ia" }

def later : AgentWaiter :=
  { C5Witness.checkerWait "y" with task := "b", start := { (C5Witness.checkerWait "y").start with task := "b" } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, lastEffect := 5, runningAgentsKnown := true,
    tasks := [{ xTask "a" "ia" TaskRunning 1 with wait := WaitAgent },
      { (default : Task) with id := "b", line := C5Witness.turnLineY, «at» := 2, state := TaskRunning }],
    runningAgents := [{ task := "b", place := 3, agent := "x", claimAgent := "c", childrenHeld := false }],
    agentWaiters := [earlier, later] }


end GroupOccupantReplaced
end HeldRelease
end Workflow

namespace Workflow.Progress.Stalls

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance

/-- `Contract` of a concrete state, the needs ranked by `r`: every other part is decided. -/
syntax "contract_dec " term : tactic
macro_rules
  | `(tactic| contract_dec $r) =>
    `(tactic| (unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;>
      (try unfold MemberContract) <;> decide +kernel))

/-- `Inv` of a concrete state, the needs ranked by `r`. -/
syntax "inv_dec " term : tactic
macro_rules
  | `(tactic| inv_dec $r) =>
    `(tactic| (unfold Inv; exact ⟨by contract_dec $r, by decide +kernel, by decide +kernel, by decide +kernel⟩))


end Workflow.Progress.Stalls

namespace Workflow.Progress.HeldBridge

open Stalls
namespace ReplacedMemberBlocker

open HeldRelease.GroupOccupantReplaced

def base (agent : String) : State :=
  { before with
    runningAgents := [{ task := "b", place := 3, agent, claimAgent := "c", childrenHeld := false }],
    runs := [{ (default : Run) with task := "b", place := 2, role := Tester, claim := "t", entry := 1, given := true }],
    openRuns := [
      { generation := 3, task := "b", place := 2, role := Tester, claim := "t", entry := 1, retroOpen := false }] }

def available : Event := NewAgentAvailable 200 3

/-- Replacing a member's incorrect logical agent removes the only blocker after the hand-on passes that wait. -/
theorem witness :
    InvAt [] (base "x") ∧ ¬ HeldRelease.MemberAgentsMatch (base "x") ∧
    ¬ StartReady (base "x") 0 ∧ StartReady (base "x") 1 ∧
    ((step (base "x") available).1.agentWaiters.map (·.episode)) = [1] ∧
    StartReady (step (base "x") available).1 0 := by
  have hc : ContractBase (base "x") := by
    unfold ContractBase
    refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> decide +kernel
  exact ⟨⟨hc, by decide +kernel, by decide +kernel, by decide +kernel⟩, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- Correcting only the occupant's logical agent lets the first wait start at its turn. -/
theorem control :
    Inv (base "y") ∧ HeldRelease.LoadContract (base "y") ∧ StartReady (base "y") 0 ∧
    (step (base "y") available).1.agentWaiters = [] := by
  exact ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel⟩

theorem refutes : ¬ (∀ s, InvAt [] s → ∀ j, ¬ StartReady (step s available).1 j) := by
  intro keep
  exact keep (base "x") witness.1 0 witness.2.2.2.2.2

end ReplacedMemberBlocker

namespace HeldMemberOccupant

def targetStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "legacy", implements := true }

def target : Task :=
  { (default : Task) with id := "a", state := TaskRunning, «at» := 1, wait := WaitAgent, line := [targetStep] }

def targetWait : AgentWaiter :=
  { (default : AgentWaiter) with
    task := "a", generation := 3, place := 1, role := Implementer, claim := "legacy",
    claimAgent := "legacy", episode := 6, start := HeldRelease.Witness.startOf "a" "legacy" }

/-- The joined member's occupant has the right planned agent but its old claim is marked held by children. -/
def before (held : Bool) : State :=
  let s := ReplacedMemberBlocker.base "y"
  { s with
    lastEffect := 6,
    tasks := [target, s.tasks.getD 1 default],
    runningAgents := if held then
      [{ task := "b", place := 3, agent := "y", claimAgent := "legacy", childrenHeld := true }] else [],
    agentWaiters := [HeldRelease.GroupOccupantReplaced.later, targetWait] }

def result (held : Bool) : State := (step (before held) ReplacedMemberBlocker.available).1

/-- Starting the earlier member exposes its saved claim, despite the later wait having no initial blocker. -/
theorem witness :
    Contract (before true) ∧ NoHolds { before true with runningAgents := [] } ∧
    Ledger [] (before true) ∧ Occupants (before true) ∧ ¬ NoHolds (before true) ∧
    HeldRelease.LoadContract (before true) ∧ HeldStart (before true) target 1 ∧
    (∀ a, ¬ OccupantHolds (before true) 1 a) ∧ (∀ j, ¬ EarlierHolds (before true) 1 j) ∧
    ((result true).tasks.getD 0 default).wait = WaitAgent := by
  refine ⟨by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, ?_, ?_, by decide +kernel⟩
  · intro a ha
    have he : a = { task := "b", place := 3, agent := "y", claimAgent := "legacy", childrenHeld := true } := by
      simpa [before] using ha.1
    subst a
    exact (by decide : true ≠ false) ha.2.2.1
  · intro j hj
    have he : j = 0 := by have h := hj.1; omega
    subst j
    exact absurd hj (by decide +kernel)

/-- Removing the held occupant restores the match between the earlier wait's saved names and its release. -/
theorem control :
    Inv (before false) ∧ HeldRelease.LoadContract (before false) ∧
    ((result false).tasks.getD 0 default).wait = "" := by
  exact ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel⟩

end HeldMemberOccupant


/--
info: 'Workflow.Progress.HeldBridge.ReplacedMemberBlocker.witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ReplacedMemberBlocker.witness
/--
info: 'Workflow.Progress.HeldBridge.ReplacedMemberBlocker.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ReplacedMemberBlocker.control
/--
info: 'Workflow.Progress.HeldBridge.ReplacedMemberBlocker.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ReplacedMemberBlocker.refutes
/--
info: 'Workflow.Progress.HeldBridge.HeldMemberOccupant.witness' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms HeldMemberOccupant.witness
/--
info: 'Workflow.Progress.HeldBridge.HeldMemberOccupant.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms HeldMemberOccupant.control

end Workflow.Progress.HeldBridge
