import Cores.Workflow.VersionRules

/-!
# LaterStartsKept: a later version over a kept request starts its waiting task in verifying

While a version's request is kept (the issue in verifying, its added task `x` written waiting at no act, no change
open), a later version that adds no task (say, only `x`'s steps) skips the change (`added` is empty), and a take with no
hold on it (`takeUnheld`) starts every ready task (`startReadyUnguarded`): `x` at the generation that ended while the
issue stands in verifying; `x`'s join then reads a need done at an empty head and never answers. While a kept request
stands, a later version is written and starts nothing, and the change the judge opens carries the plan then in force.

- `LaterRule takeFn`: over a kept request, a later version that adds no task is written and starts nothing.
- `later_rule`: the copy's `take` meets it (`VersionRules.later_over_kept_starts_nothing`).
- `plant_starts_x`: the probe's kept state, version 3 changing only `x`'s steps: `takeUnheld` starts `x` at its first
  step at generation 4, the generation that ended, while a task verifies, its join never ready. `refutes`:
  `later_rule`'s statement refuses the plant.
- `probe_green`: the copy writes version 3 and starts nothing; the change the judge opens holds `x` with version 3's
  steps, at generation 5, and at its gate `x`'s join is ready at the base.
- `control`: a later version with no kept request (the issue at its work) is taken by the copy as the take with no hold
  on a later version (`takeUnheld`) and as the unguarded take (`takeUnguarded`) take it.
-/

namespace Workflow.Faults.LaterStartsKept

open Workflow Workflow.VersionRules

/-- The rule on a later version over a take. -/
def LaterRule (takeFn : Given → Version → VersionRules.Taken) : Prop :=
  ∀ (g : Given) (v : Version), v.number ≠ g.inForce → g.s.lingers = false → g.s.outOfWorkflow = false →
    aTaskVerifies g.s.tasks = true → g.s.tasks.any unstarted = true → added g.s v = [] →
    takeFn g v = .written { g.s with tasks := written g.s v }

/-- The copy's take meets the rule. -/
theorem later_rule : LaterRule take := fun g v hv hl ho hver hk ha =>
  (later_over_kept_starts_nothing g v hv hl ho hver hk ha).1

/-- The probe's kept state: version 2 written over the ended change, `x` waiting at no act, the request kept. -/
def keptState : State := { (endedState (aEnded "")) with tasks := written (endedState (aEnded "")) version2 }

def keptGiven : Given := { s := keptState, inForce := 2, inPlace := false }

/-- What the take with no hold on a later version writes: version 3, and every ready task started. -/
def unheldState : State := startReadyUnguarded { keptState with tasks := written keptState version3 }

def xUnheld : Task := unheldState.tasks.getD 1 default

/-- **The plant starts `x` while a task verifies**: the take with no hold on a later version starts `x` at its first
step at generation 4, the generation that ended, waiting for a join that is never ready, `a` at an empty head. -/
theorem plant_starts_x :
    takeUnheld keptGiven version3 = .written unheldState ∧ unheldState.generation = 4 ∧
      aTaskVerifies keptState.tasks = true ∧ xUnheld.«at» = 1 ∧ xUnheld.wait = WaitJoin ∧
      joinInputs unheldState.tasks xUnheld = ([], false) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `later_rule`'s statement refuses the plant. -/
theorem refutes : ¬ LaterRule takeUnheld := by
  intro h
  have := h keptGiven version3 (by decide) rfl rfl (by decide +kernel) (by decide +kernel) (by decide +kernel)
  rw [plant_starts_x.1] at this
  have hx := congrArg (fun t => match t with | .written s => (s.tasks.getD 1 default).«at» | _ => 0) this
  exact absurd hx (by decide +kernel)

/-- The state the copy writes. -/
def keptLater : State := { keptState with tasks := written keptState version3 }

/-- **Green**: the copy writes version 3 and starts nothing, `x` waiting at no act with version 3's steps; the change the
judge opens is at generation 5 and holds `x` with those steps, and at its gate `x`'s join is ready with no input. -/
theorem probe_green :
    take keptGiven version3 = .written keptLater ∧ unstarted (keptLater.tasks.getD 1 default) = true ∧
      judgeStart keptLater = openChange keptState keptLater.tasks ∧ (judgeStart keptLater).generation = 5 ∧
      ((judgeStart keptLater).tasks.getD 1 default).line = [implStep, reviewStep, mergeStep] ∧
      joinInputs (gate (judgeStart keptLater)).tasks ((gate (judgeStart keptLater)).tasks.getD 1 default) = ([], true) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

def workingGiven : Given := { s := working, inForce := 2 }

/-- **Control**: a later version with no kept request is taken by the copy as the take with no hold on a later version
and as the unguarded take take it. -/
theorem control :
    take workingGiven version3 = takeUnheld workingGiven version3 ∧
      take workingGiven version3 = takeUnguarded workingGiven version3 := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.LaterStartsKept.later_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms later_rule
/-- info: 'Workflow.Faults.LaterStartsKept.plant_starts_x' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_starts_x
/-- info: 'Workflow.Faults.LaterStartsKept.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LaterStartsKept.probe_green' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms probe_green
/-- info: 'Workflow.Faults.LaterStartsKept.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.LaterStartsKept
