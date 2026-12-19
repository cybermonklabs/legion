import Cores.Workflow.VersionRules

/-!
# LaterStartsKept: a later version over a kept request starts its waiting task in verifying

ProgressProof's FactNext (`infra-6532-progress-b/scratch/FactNext/KeptRequest.md`): while a version's request is kept
(the issue in verifying, its added task `x` written waiting at no act, no change open), a later version that adds no task
(say, only `x`'s steps) skips the change (`added` is empty) and reaches `afterVersion`, whose `startReady` starts `x` at
the generation that ended, while the issue stands in verifying; `x`'s join then reads a need done at an empty head and
never answers. The copy at 6e619847 did the same (`takeBefore`). LEGION's ruling of 2026-12-19 09:17:15Z: while a kept
request stands, a later version is written and starts nothing, and the change the judge opens carries the plan then in
force.

- `LaterRule takeFn`: over a kept request, a later version that adds no task is written and starts nothing.
- `later_rule`: the copy's `take` meets it (`VersionRules.later_over_kept_starts_nothing`).
- `plant_starts_x`: the probe's kept state, version 3 changing only `x`'s steps: `takeBefore` starts `x` at its first
  step at generation 4, the generation that ended, in verifying, its join never ready. `refutes`: `later_rule`'s
  statement refuses the plant.
- `probe_green`: the copy writes version 3 and starts nothing; the change the judge opens holds `x` with version 3's
  steps, at generation 5, and at its gate `x`'s join is ready at the base.
- `control`: a later version with no kept request (the issue at its work) is taken as before and as today.
-/

namespace Workflow.Faults.LaterStartsKept

open Workflow Workflow.VersionRules

/-- The ruling over a take. -/
def LaterRule (takeFn : Given → Version → VersionRules.Taken) : Prop :=
  ∀ (g : Given) (v : Version), v.number ≠ g.inForce → g.s.lingers = false → g.s.outOfWorkflow = false →
    verifying g.s = true → g.s.tasks.any unstarted = true → added g.s v = [] →
    takeFn g v = .written { g.s with tasks := written g.s v }

/-- The copy's take meets the ruling. -/
theorem later_rule : LaterRule take := fun g v hv hl ho hver hk ha =>
  (later_over_kept_starts_nothing g v hv hl ho hver hk ha).1

/-- The probe's kept state: version 2 written over the ended change, `x` waiting at no act, the request kept. -/
def keptState : State := { (endedState (aEnded "")) with tasks := written (endedState (aEnded "")) version2 }

def keptGiven : Given := { s := keptState, inForce := 2, inPlace := false }

/-- Version 3: `a` kept, `x` kept with other steps; no task added. -/
def version3 : Version :=
  { number := 3, tasks := [{ (default : Task) with id := "a", line := [implStep, reviewStep] },
                           { xGiven with line := [implStep, reviewStep, mergeStep] }] }

/-- What the copy at 6e619847 wrote: version 3, and every ready task started. -/
def beforeState : State := startReady { keptState with tasks := written keptState version3 }

def xBefore : Task := beforeState.tasks.getD 1 default

/-- **The plant starts `x` in verifying**: the take before the ruling starts `x` at its first step at generation 4, the
generation that ended, waiting for a join that is never ready, `a` at an empty head. -/
theorem plant_starts_x :
    takeBefore keptGiven version3 = .written beforeState ∧ beforeState.generation = 4 ∧ verifying keptState = true ∧
      xBefore.«at» = 1 ∧ xBefore.wait = WaitJoin ∧ joinInputs beforeState.tasks xBefore = ([], false) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `later_rule`'s statement refuses the plant. -/
theorem refutes : ¬ LaterRule takeBefore := by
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

/-- The issue at its work: `a` running at its first step, no kept request. -/
def working : State := { endedState (aEnded "") with tasks := [{ aEnded "" with state := TaskRunning }] }

def workingGiven : Given := { s := working, inForce := 2 }

/-- **Control**: a later version with no kept request is taken as before the ruling and as today. -/
theorem control :
    take workingGiven version3 = takeBefore workingGiven version3 ∧
      take workingGiven version3 = takeToday workingGiven version3 := by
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
