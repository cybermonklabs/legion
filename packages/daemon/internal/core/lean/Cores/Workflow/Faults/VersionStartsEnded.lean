import Cores.Workflow.VersionRules

/-!
# VersionStartsEnded: a version over an ended change starts its task at the generation that ended

The unguarded take (`takeUnguarded`: `versionRefusal` refuses only a lingering tree, and the start of ready tasks
(`startReadyUnguarded`) starts every ready task once the work started, whatever the issue's phase) after a next change
ended with no pull request: the version is taken, and `x` runs at step 1 at the generation that ended, its join reading
nothing of `a`'s empty head.

- `VersionRule takeFn`: rule (1) over a take: a version over a recorded issue in verifying that adds a task opens one
  next change at the next generation, where each added task waits at no act: now, or at the judge's start of its kept
  request where the issue does not start its change in place.
- `version_rule`: the copy's `take` meets it (`VersionRules.starts_one_change`).
- `plant_starts_old`: the unguarded take starts `x` at generation 4, the generation that ended, waiting for a join that
  is never ready (`a` at an empty head). `refutes`: `version_rule`'s statement refuses the plant.
- `plant_starts_out`: rule (3)'s case: over an issue out of the workflow the unguarded take starts `x`; the copy's starts
  nothing.
- `control`: an identical version (both write nothing) and a version at the issue's work (both take it alike, and
  neither starts `x`, whose need still runs).
-/

namespace Workflow.Faults.VersionStartsEnded

open Workflow Workflow.VersionRules

/-- Rule (1) over a take: the change opens now, or the judge's start of the kept request opens it. -/
def VersionRule (takeFn : Given → Version → VersionRules.Taken) : Prop :=
  ∀ (g : Given) (v : Version), v.number ≠ g.inForce → g.s.lingers = false → g.s.outOfWorkflow = false →
    aTaskVerifies g.s.tasks = true → added g.s v ≠ [] →
    ∃ s', (takeFn g v = .change s' ∨ ∃ k, takeFn g v = .kept k ∧ judgeStart k = s') ∧
      s'.generation = g.s.generation + 1 ∧
      ∀ u ∈ s'.tasks, g.s.tasks.any (·.id == u.id) = false → unstarted u = true

/-- The copy's take meets rule (1). -/
theorem version_rule : VersionRule take := fun g v hv hl ho hver ha =>
  have h := starts_one_change g v hv hl ho hver ha
  ⟨_, h.1.elim Or.inl fun hk => Or.inr ⟨_, hk.1, hk.2⟩, h.2.1, h.2.2⟩

/-- The unguarded take's state after version 2 over the ended change. -/
def unguardedWritten : State :=
  startReadyUnguarded { endedState (aEnded "") with tasks := written (endedState (aEnded "")) version2 }

def xUnguarded : Task := unguardedWritten.tasks.getD 1 default

/-- **The plant starts `x` at the generation that ended**: the unguarded take writes version 2 at generation 4 and
starts `x` at its first step, waiting for a join that is never ready, `a`'s passed head being empty. -/
theorem plant_starts_old :
    takeUnguarded (endedGiven (aEnded "")) version2 = .written unguardedWritten ∧ unguardedWritten.generation = 4 ∧
      xUnguarded.«at» = 1 ∧ xUnguarded.wait = WaitJoin ∧
      joinInputs unguardedWritten.tasks xUnguarded = ([], false) := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `version_rule`'s statement refuses the plant: it opens no change, now or later. -/
theorem refutes : ¬ VersionRule takeUnguarded := by
  intro h
  obtain ⟨s', hs, -⟩ :=
    h (endedGiven (aEnded "")) version2 (by decide) rfl rfl (by decide +kernel) (by decide +kernel)
  rw [plant_starts_old.1] at hs
  rcases hs with hs | ⟨k, hk, -⟩
  · exact VersionRules.Taken.noConfusion hs
  · exact VersionRules.Taken.noConfusion hk

/-- The issue after a member's done-status leave: out of the workflow, `a` done. -/
def outState : State :=
  { endedState (aEnded "") with outOfWorkflow := true, tasks := [{ aEnded "" with state := TaskDone }] }

def outGiven : Given := { s := outState, inForce := 1 }

/-- **Rule (3)'s case**: over an issue out of the workflow the unguarded take starts `x`; the copy's writes version 2 and
starts nothing, `x` waiting at no act. -/
theorem plant_starts_out :
    takeUnguarded outGiven version2 =
        .written (startReadyUnguarded { outState with tasks := written outState version2 }) ∧
      ((startReadyUnguarded { outState with tasks := written outState version2 }).tasks.getD 1 default).«at» = 1 ∧
      take outGiven version2 = .written { outState with tasks := written outState version2 } ∧
      unstarted ((written outState version2).getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

def workingGiven : Given := { s := working, inForce := 1 }

/-- **Control**: the version in force given again writes nothing under both; a version at the issue's work is taken
alike under both, and neither starts `x`, whose need `a` still runs. -/
theorem control :
    take (endedGiven (aEnded "")) { version2 with number := 1 } = .same ∧
      takeUnguarded (endedGiven (aEnded "")) { version2 with number := 1 } = .same ∧
      take workingGiven version2 = takeUnguarded workingGiven version2 ∧
      take workingGiven version2 = .written (startReady { working with tasks := written working version2 }) ∧
      unstarted ((startReady { working with tasks := written working version2 }).tasks.getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Faults.VersionStartsEnded.version_rule' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms version_rule
/--
info: 'Workflow.Faults.VersionStartsEnded.plant_starts_old' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_starts_old
/-- info: 'Workflow.Faults.VersionStartsEnded.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.VersionStartsEnded.plant_starts_out' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_starts_out
/-- info: 'Workflow.Faults.VersionStartsEnded.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.VersionStartsEnded
