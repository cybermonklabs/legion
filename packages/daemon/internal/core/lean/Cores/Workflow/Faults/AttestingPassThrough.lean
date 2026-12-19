import Cores.Workflow.Proofs

/-!
# An attesting plan's pass the merge's gate lets through, dropped

`dropsThrough` is `Workflow.step` except on one input: the planner's valid pass on an attesting plan (`at_ 1` with
`attests`), which no gate holds (the plan is no last step of a line that merges). It takes the report (the key spent,
`movedAt` the time) and then drops it: the task does not move, and nothing is emitted.

Clause 16 of `ValidReportAdvances` states the attesting pass the gate lets through: T moves on from a stepping that
keeps the report's step, as clause 7 states, then the attestations settle, which only append effects (`settle_grows`).
A move on emits at least the run's `end_step` (`movesOnFrom_ne`), so a step that emits nothing fails it; it no longer
emits a phase-finished notice (INFRA-8378 R1).
-/

namespace Workflow.Faults.AttestingPassThrough

open Workflow Workflow.Witness

def attestingPlan : State := { at_ 1 with attests := true }

def dropsThrough (s : State) (e : Event) : State × List Effect :=
  if s = attestingPlan ∧ e = NewReport 200 planner then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

/-- The report `dropsThrough` drops is a valid pass the gate lets through, which the copy moves on. -/
theorem drops_a_pass_let_through :
    Valid attestingPlan planner ∧ ¬ LateReviewed attestingPlan planner ∧ PassingStep attestingPlan 200 planner ∧
    GateLets attestingPlan 200 planner ∧ (dropsThrough attestingPlan (NewReport 200 planner)).2 = [] ∧
    (step attestingPlan (NewReport 200 planner)).2 ≠ [] := by
  decide +kernel

/-- Clause 16 fails at the case: whatever stepping the move is stated from, it emits, and the settle keeps it. -/
theorem refutes : ¬ ValidReportAdvances dropsThrough := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h16, -, -, -, -, -⟩ := h.at attestingPlan 200 planner
  obtain ⟨hv, hnl, hp, hg, he, -⟩ := drops_a_pass_let_through
  obtain ⟨B, pre, -, hA, hS⟩ := h16 hv rfl hnl hp hg
  obtain ⟨m, hm⟩ := settle_grows pre
  have h2 := congrArg Prod.snd hS
  simp only at h2
  rw [he, hm] at h2
  exact advancesFrom_ne hA (List.append_eq_nil_iff.mp h2.symm).1

/-- info: 'Workflow.Faults.AttestingPassThrough.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.AttestingPassThrough.drops_a_pass_let_through' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms drops_a_pass_let_through

end Workflow.Faults.AttestingPassThrough
