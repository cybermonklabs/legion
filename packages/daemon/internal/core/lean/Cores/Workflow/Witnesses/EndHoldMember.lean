import Cores.Workflow.Progress

namespace Workflow.Witnesses.EndHoldMember

open Workflow Progress

private def task : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := [],
    line := [
      { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", agent := "x" },
      { (default : LineStep) with
        phase := Reviewing, role := Reviewer, claim := "reviewer", agent := "y", together := true }] }

private def initial : State :=
  { (default : State) with
    issue := "LEG-7", generation := 3, lastEffect := 8, runningAgentsKnown := true, attests := true,
    tasks := [task], agentWaiters := [], owed := [], openRuns := [] }

private def pending : List (String × Int64) := [("a", 1)]

private def before (member : Bool) : Stepping :=
  { s := initial, effects := [], «at» := 100, group := if member then some { place := 1 } else none }

private def after (member : Bool) : Stepping := endHold (before member) 0 "held completion refused" default

private theorem initial_inv : InvAt pending initial := by
  refine ⟨?_, by unfold NoHolds; decide +kernel, ?_, by unfold Occupants; decide +kernel⟩
  · unfold ContractBase
    refine ⟨?_, rfl, by decide +kernel, ⟨fun _ => 0, by decide +kernel⟩, ?_⟩
    · unfold Rows.Contract
      refine ⟨by decide +kernel, ?_, by decide +kernel⟩
      intro t ht
      have he : t = task := by simpa [initial] using ht
      subst t
      unfold Rows.ImplementsAtSteps
      decide +kernel
    · simp [OneMerge, OwesApart, EntriesBelow, RunsApart, NoMergeWaits, initial, task]
  · intro t ht
    have he : t = task := by simpa [initial] using ht
    subst t
    refine ⟨fun h => ?_, fun _ h => ?_, fun h => ?_⟩
    · exact ((by decide : task.state ≠ TaskPassed) h).elim
    · exact ((by decide : task.wait ≠ WaitAgent) h).elim
    · exact (h (by decide +kernel)).elim

/-- A member's reentry does not clear the task's attestation wait, even though it records an occupant. -/
theorem witness :
    InvAt pending (before true).s ∧ 0 < (before true).s.tasks.length ∧ task.state = TaskRunning ∧
      grouped task = true ∧ (stepAt task task.«at»).2 = true ∧ IdsPositive (after true).effects ∧
      ((after true).s.tasks.getD 0 default).wait = WaitAttestation ∧ ¬ Occupants (after true).s := by
  refine ⟨initial_inv, by decide +kernel, rfl, by decide +kernel, by decide +kernel, ?_, by decide +kernel, ?_⟩
  · unfold IdsPositive; decide +kernel
  · unfold Occupants; decide +kernel

/-- Without a member's take the same refusal clears the task's wait before it starts. -/
theorem control :
    InvAt pending (before false).s ∧ IdsPositive (after false).effects ∧
      ((after false).s.tasks.getD 0 default).wait = "" ∧ Occupants (after false).s := by
  refine ⟨initial_inv, ?_, by decide +kernel, ?_⟩
  · unfold IdsPositive; decide +kernel
  · unfold Occupants; decide +kernel

/-- Even for a real step of a running task, `endHold` does not preserve `InvAt` on every stepping. -/
theorem refutes :
    ¬ (∀ (st : Stepping), InvAt pending st.s → 0 < st.s.tasks.length → (st.s.tasks.getD 0 default).state = TaskRunning →
      (stepAt (st.s.tasks.getD 0 default) (st.s.tasks.getD 0 default).«at»).2 = true →
      IdsPositive (endHold st 0 "held completion refused" default).effects →
      InvAt pending (endHold st 0 "held completion refused" default).s) := by
  intro hold
  obtain ⟨hI, hi, hr, -, hp, hpos, -, hn⟩ := witness
  exact hn (hold (before true) hI hi hr hp hpos).2.2.2

/-- info: 'Workflow.Witnesses.EndHoldMember.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness
/-- info: 'Workflow.Witnesses.EndHoldMember.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Witnesses.EndHoldMember.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Witnesses.EndHoldMember
