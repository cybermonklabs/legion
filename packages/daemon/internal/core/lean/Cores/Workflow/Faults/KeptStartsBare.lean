import Cores.Workflow.VersionRules

/-!
# KeptStartsBare: the judge starts a kept version request with no plan

Rule (1) where the issue does not start its change in place (`RequestInPlace`, `merge_read.go:267-283`: a child of a tree
that is not live): the version is written and its request kept (`KeepRequest`), and the judge of the close starts the
change once the tree runs (`startChangeIfDue`, `next_change.go:778-809`). Today that start carries no plan
(`judgeToday`), so the task the version added never runs in the change. LEGION's ruling (A) of 2026-12-19 07:25:55Z: the
kept request, when the judge starts it, carries the plan in force, exactly as rule (1) would have (`judgeStart`).

- `KeptRule judgeFn`: over every version that rule (1) keeps, the judge's start is the change rule (1) opens.
- `kept_rule`: the copy's `judgeStart` meets it (`VersionRules.kept_starts_as_change`).
- `plant_bare`: the probe's case on a child whose tree is not live: version 2 is kept, and today's judge start opens a
  change whose plan holds no task, `x` among them. `refutes`: `kept_rule`'s statement refuses the plant.
- `probe_green`: the copy's judge start is the change of the probe's case (`changed`), where `x` joins the base at the
  gate (`VersionRules.probe_case`).
- `control`: a kept request over a plan that holds no waiting task (a person's request on the ended issue) starts alike
  under both.
-/

namespace Workflow.Faults.KeptStartsBare

open Workflow Workflow.VersionRules

/-- Ruling (A) over a judge's start. -/
def KeptRule (judgeFn : State → State) : Prop :=
  ∀ (g : Given) (v : Version), v.number ≠ g.inForce → g.s.lingers = false → g.s.outOfWorkflow = false →
    verifying g.s = true → added g.s v ≠ [] → g.inPlace = false →
    take g v = .kept { g.s with tasks := written g.s v } ∧
      judgeFn { g.s with tasks := written g.s v } = openChange g.s (written g.s v)

/-- The copy's judge start meets ruling (A). -/
theorem kept_rule : KeptRule judgeStart := kept_starts_as_change

/-- The probe's issue as a child of a tree that is not live. -/
def keptGiven : Given := { endedGiven (aEnded "") with inPlace := false }

/-- The plan version 2 writes there, the request kept. -/
def keptState : State := { (endedState (aEnded "")) with tasks := written (endedState (aEnded "")) version2 }

/-- **The plant starts the kept request bare**: version 2 is kept, and today's judge start opens a change at generation 5
whose plan holds no task, so `x` never runs in it. -/
theorem plant_bare :
    take keptGiven version2 = .kept keptState ∧ (judgeToday keptState).generation = 5 ∧
      (judgeToday keptState).tasks = [] := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- `kept_rule`'s statement refuses the plant. -/
theorem refutes : ¬ KeptRule judgeToday := by
  intro h
  have := (h keptGiven version2 (by decide) rfl rfl (by decide +kernel) (by decide +kernel) rfl).2
  have hl := congrArg (fun s : State => s.tasks.length) this
  exact absurd hl (by decide +kernel)

/-- **Green: the copy's judge start is the probe's change**, where `x` joins the base at the gate. -/
theorem probe_green :
    take keptGiven version2 = .kept keptState ∧ judgeStart keptState = changed (aEnded "") ∧
      joinInputs (gate (judgeStart keptState)).tasks ((gate (judgeStart keptState)).tasks.getD 1 default) = ([], true) := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- **Control**: a kept request over the ended plan, which holds no waiting task, starts alike under both. -/
theorem control : judgeStart (endedState (aEnded "")) = judgeToday (endedState (aEnded "")) := by
  decide +kernel

/-- info: 'Workflow.Faults.KeptStartsBare.kept_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_rule
/-- info: 'Workflow.Faults.KeptStartsBare.plant_bare' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_bare
/-- info: 'Workflow.Faults.KeptStartsBare.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.KeptStartsBare.probe_green' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms probe_green
/-- info: 'Workflow.Faults.KeptStartsBare.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.KeptStartsBare
