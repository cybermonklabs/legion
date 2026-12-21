import Cores.Workflow.Rows.EnterExact
import Cores.Workflow.Witnesses.Round

/-!
# RoundInputKeeps: a returned input keeps the reruns it owed at its merge

The return of an input before S3Sheet's change of 2026-12-18 that applies Q2 (`returnInput`): the input goes back to its last
implementing place with its `reruns` kept. A task at its merge (3), its review step (2) owed again, returned as an input
(the settle's `returnLacking`, probe `scratch/pd/W3.lean`): the planted return sends it to its implementing step (1)
still owing the rerun of place 2, a stale step of a merge it has left. Every return out of the merge leaves the owed
reruns behind (LEGION's Q2: "that return leaves the merge"; 16:54Z for the rejoin, the same rule).

- `refutes`: `InputReturnClears` refuses this return.
- `control`: the copy meets it (`returnInput_clears`, from `Rows.returnInput_exact`); `control_here` reads it on the
  same task: the copy's return leaves it owing no rerun.
-/

namespace Workflow.Faults.RoundInputKeeps

open Workflow Workflow.Witnesses.Round

/-- A return of the input of id `id` to the implementing place `place` leaves it owing no rerun. -/
def InputReturnClears (ret : Stepping → String → Int64 → FailedInput → Handoff → Stepping) : Prop :=
  ∀ st id place why carried k, (taskIndex st.s.tasks id).1 = k → k < st.s.tasks.length →
    (st.s.tasks.getD k default).id = id → (stepAt (st.s.tasks.getD k default) place).1.phase = Implementing →
    ((ret st id place why carried).s.tasks.getD k default).reruns = []

/-- The copy's `returnInput` before that change: the input's reruns kept, every other line as the copy. -/
def returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  st := leftFrom st input place
  input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ii input }
  let owed := st.effects.length
  st := enter st input true carried "" default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  return st

/-- Task `a` at its merge (3), its review step (2) owed again. -/
def atMerge : Stepping :=
  stepping { at_ 3 1 MergeStateClean with
    tasks := (at_ 3 1 MergeStateClean).tasks.map fun t => { t with reruns := [2] } }

/-- The fault fires: the planted return sends task `a` to its implementing step (1) still owing the rerun of place 2. -/
theorem fires :
    (taskIndex atMerge.s.tasks "a").1 = 0 ∧ 0 < atMerge.s.tasks.length ∧ (atMerge.s.tasks.getD 0 default).id = "a" ∧
    (stepAt (atMerge.s.tasks.getD 0 default) 1).1.phase = Implementing ∧
    ((returnInput atMerge "a" 1 default default).s.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- CLOSED: `InputReturnClears` refuses a return that keeps the owed reruns. -/
theorem refutes : ¬ InputReturnClears returnInput := fun h => by
  obtain ⟨h1, h2, h3, h4, h5⟩ := fires
  have := h atMerge "a" 1 default default 0 h1 h2 h3 h4
  rw [h5] at this
  exact absurd this (by decide)

/-- The copy's return leaves the input owing no rerun, whether its agent is busy or not. -/
theorem returnInput_clears : InputReturnClears Workflow.returnInput := by
  intro st id place why carried k hkk hk hid hph
  have h := Rows.returnInput_exact st id place why carried k hkk hk hid (by rw [hph]; decide) (by rw [hph]; decide)
    (by rw [hph]; decide)
  dsimp only at h
  obtain ⟨-, -, -, M, -, hB, hN⟩ := h
  generalize st.s.tasks.getD k default = X at hB hN
  by_cases hb : Rows.Busy st.s
    { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1, reruns := [] }
  · rw [(hB hb).1]
  · rw [(hN hb).1]

theorem control : InputReturnClears Workflow.returnInput := returnInput_clears

/-- The control on the same task: the copy's return leaves task `a` owing no rerun. -/
theorem control_here : ((Workflow.returnInput atMerge "a" 1 default default).s.tasks.getD 0 default).reruns = [] := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundInputKeeps.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundInputKeeps.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundInputKeeps.returnInput_clears' depends on axioms: [propext, Classical.choice,
Quot.sound] -/
#guard_msgs in #print axioms returnInput_clears
/-- info: 'Workflow.Faults.RoundInputKeeps.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundInputKeeps.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundInputKeeps
