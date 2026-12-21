import Cores.Workflow.Witnesses.NoFailedInputs
import Cores.Workflow.SettleAttest
set_option maxErrors 100000

/-!
# EmptyFailedStays: the failure that holds no failed input left in place, refuted by clause 24

`staysOnEmpty` is `Workflow.step` except at `Witnesses/NoFailedInputs`' `integration` and `t`'s failure, where it
answers what the copy answered before LEGION's decision of 2026-12-16 11:25Z: `returnAttested` answered `true` and
returned nothing, so `returnWork` ended the failed run returning nowhere, and the step's settle changed nothing. `t`
stays at its place, running, with no wait and nothing owed (`staysOut`, rebuilt from the fail's base as `returnWork`
answered then). Nothing moves it again: a `Settle` on that state returns it unchanged with no effect, and so did, at the
copy before the decision, the `SettleStart` of `t`'s place and a `Restart`; only a later pass of an input at a new head
rejoined `t`.

`refutes` reads clause 24 of `valid_report_advances`: the answer is the settle of the return `ReturnsFrom` states, whose
entry fixes its effects (`SettleAttest.entry_unique`), and the copy's own answer begins with the start it owes `t`;
`staysOut` begins with the run's `end_step`. `stays_differs` is the control: the plant and the copy answer differently.
-/

namespace Workflow.Faults.EmptyFailedStays

open Workflow Workflow.Witnesses.DoneInputs Workflow.Witnesses.NoFailedInputs

/-- The copy's answer before the decision: the fail's base, its failed run's `end_step` returning nowhere, then the
settle of its attestations. -/
def staysOut : State × List Effect :=
  let X := (emit (failBase integration 200 tReport)
    { (default : Effect) with kind := EffectEndStep, step := { worked integration 200 tReport with result := ResultFailed } }).2
  ((settleAttestations X).s, (settleAttestations X).effects)

/-- `Workflow.step`, but at `t`'s failure the answer before the decision. -/
def staysOnEmpty (s : State) (e : Event) : State × List Effect :=
  if s = integration ∧ e = tEvent then staysOut else step s e

theorem plant_at : staysOnEmpty integration (NewReport 200 tReport) = staysOut := by
  simp only [staysOnEmpty, tEvent, and_self, ↓reduceIte]

/-- The control: the plant leaves `t` at its place, running, with no wait, its pass as it was and nothing owed, its one
effect the run's `end_step` returning nowhere, and a `Settle` on its state changes nothing; the copy's answer differs
and begins with the start it owes `t`. -/
theorem stays_differs :
    staysOnEmpty integration tEvent = staysOut ∧ staysOut ≠ integrationOut ∧
    (taskIn staysOut.1 "t").«at» = 1 ∧ (taskIn staysOut.1 "t").state = TaskRunning ∧
    (taskIn staysOut.1 "t").wait = "" ∧ (taskIn staysOut.1 "t").pass = 0 ∧ staysOut.1.owed = [] ∧
    staysOut.2.map (·.kind) = [EffectEndStep] ∧ (staysOut.2.getD 0 default).step.returnedTo = 0 ∧
    step staysOut.1 (NewSettle 300) = (staysOut.1, []) ∧
    (report integration 200 tReport).2.head?.map (·.kind) = some EffectOweTask ∧
    staysOut.2.head?.map (·.kind) = some EffectEndStep := by
  refine ⟨plant_at, ?_⟩
  decide +kernel

/-- Clause 24 refuses the plant: where no input failed, the return is the copy's, which owes `t` a start first. -/
theorem refutes : ¬ ValidReportAdvances staysOnEmpty := by
  intro h
  obtain ⟨hv, ha, hnl, hf, he, -⟩ := own_step_runs_again
  obtain ⟨-, -, -, -, -, -, -, -, -, -, hrep, hplant⟩ := stays_differs
  have hG : grouped (Case.task integration tReport) = false := by decide +kernel
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h24, _⟩ :=
    h.at integration 200 tReport hG
  obtain ⟨pre, hS, hR⟩ := h24 hv ha hnl hf he
  obtain ⟨pre0, hS0, hR0⟩ := clause_emptyFailedAttest hG hv ha hnl hf he
  have hu := SettleAttest.entry_unique hR hR0
  obtain ⟨x, xs, hx⟩ := List.exists_cons_of_ne_nil (returnsFrom_ne rfl hR)
  obtain ⟨m, hm⟩ := settle_grows pre
  obtain ⟨m0, hm0⟩ := settle_grows pre0
  have h2 : staysOut.2 = x :: (xs ++ m) := by
    have := congrArg Prod.snd hS
    simp only at this
    rw [plant_at, hm, hx] at this
    exact this
  have h20 : (report integration 200 tReport).2 = x :: (xs ++ m0) := by
    have := congrArg Prod.snd hS0
    simp only at this
    rw [hm0, ← hu.2, hx] at this
    exact this
  rw [h2] at hplant
  rw [h20] at hrep
  simp only [List.head?_cons, Option.map_some, Option.some.injEq] at hplant hrep
  rw [hplant] at hrep
  exact absurd hrep (by decide)

/-- The statement with its cases read from doc.go refuses it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule staysOnEmpty := fun h =>
  refutes ((validReportAdvancesRule_iff staysOnEmpty).1 h)

/-- info: 'Workflow.Faults.EmptyFailedStays.stays_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stays_differs
/-- info: 'Workflow.Faults.EmptyFailedStays.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.EmptyFailedStays.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.EmptyFailedStays
