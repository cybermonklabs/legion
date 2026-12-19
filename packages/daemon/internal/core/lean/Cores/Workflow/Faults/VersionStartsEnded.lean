import Cores.Workflow.VersionRules

/-!
# VersionStartsEnded: a version over an ended change starts its task at the old generation

Today's take of a version (`takeToday`, main f7f1fd03: `versionRefusal` refuses only a lingering tree,
`workflow/plan_given.go:226-231`; `afterVersion` starts every ready task once the work started, `:644-695`) after a next
change ended with no pull request: ClassifyB's test `TestAVersionAfterANextChangeEndedStartsNoTask`
(origin/infra-6532/classify-version-after-end 1b780a5b) finds the version taken, the issue moved to implementing and `x`
running at step 1 at the old generation, its join reading nothing of `a`'s empty head.

- `VersionRule takeFn`: rule (1) over a take: a version over a recorded issue in verifying that adds a task opens one
  next change at the next generation, where each added task waits at no act: now, or at the judge's start of its kept
  request where the issue does not start its change in place (ruling (A)).
- `version_rule`: the copy's `take` meets it (`VersionRules.starts_one_change`).
- `plant_starts_old`: today's take starts `x` at generation 4, the issue's old one, waiting for a join that is never
  ready (`a` at an empty head). `refutes`: `version_rule`'s statement refuses the plant.
- `plant_starts_out`: rule (3)'s case: over an issue out of the workflow today's take starts `x`; the copy's starts
  nothing.
- `control`: an identical version (both write nothing) and a version at the issue's work (both take it alike, and
  neither starts `x`, whose need still runs).
-/

namespace Workflow.Faults.VersionStartsEnded

open Workflow Workflow.VersionRules

/-- Rule (1) over a take: the change opens now, or the judge's start of the kept request opens it. -/
def VersionRule (takeFn : Given → Version → VersionRules.Taken) : Prop :=
  ∀ (g : Given) (v : Version), v.number ≠ g.inForce → g.s.lingers = false → g.s.outOfWorkflow = false →
    verifying g.s = true → added g.s v ≠ [] →
    ∃ s', (takeFn g v = .change s' ∨ ∃ k, takeFn g v = .kept k ∧ judgeStart k = s') ∧
      s'.generation = g.s.generation + 1 ∧
      ∀ u ∈ s'.tasks, g.s.tasks.any (·.id == u.id) = false → unstarted u = true

/-- The copy's take meets rule (1). -/
theorem version_rule : VersionRule take := fun g v hv hl ho hver ha =>
  have h := starts_one_change g v hv hl ho hver ha
  ⟨_, h.1.elim Or.inl fun hk => Or.inr ⟨_, hk.1, hk.2⟩, h.2.1, h.2.2⟩

/-- Today's state after version 2 over ClassifyB's ended change. -/
def todayWritten : State :=
  startReady { endedState (aEnded "") with tasks := written (endedState (aEnded "")) version2 }

def xToday : Task := todayWritten.tasks.getD 1 default

/-- **The plant starts `x` at the old generation**: today's take writes version 2 at generation 4 and starts `x` at its
first step, waiting for a join that is never ready, `a`'s passed head being empty. -/
theorem plant_starts_old :
    takeToday (endedGiven (aEnded "")) version2 = .written todayWritten ∧ todayWritten.generation = 4 ∧
      xToday.«at» = 1 ∧ xToday.wait = WaitJoin ∧ joinInputs todayWritten.tasks xToday = ([], false) := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `version_rule`'s statement refuses the plant: it opens no change, now or later. -/
theorem refutes : ¬ VersionRule takeToday := by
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

/-- **Rule (3)'s case**: over an issue out of the workflow today's take starts `x`; the copy's writes version 2 and
starts nothing, `x` waiting at no act. -/
theorem plant_starts_out :
    takeToday outGiven version2 = .written (startReady { outState with tasks := written outState version2 }) ∧
      ((startReady { outState with tasks := written outState version2 }).tasks.getD 1 default).«at» = 1 ∧
      take outGiven version2 = .written { outState with tasks := written outState version2 } ∧
      unstarted ((written outState version2).getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The issue at its work: `a` running at its first step. -/
def working : State := { endedState (aEnded "") with tasks := [{ aEnded "" with state := TaskRunning }] }

def workingGiven : Given := { s := working, inForce := 1 }

/-- **Control**: the version in force given again writes nothing under both; a version at the issue's work is taken
alike under both, and neither starts `x`, whose need `a` still runs. -/
theorem control :
    take (endedGiven (aEnded "")) { version2 with number := 1 } = .same ∧
      takeToday (endedGiven (aEnded "")) { version2 with number := 1 } = .same ∧
      take workingGiven version2 = takeToday workingGiven version2 ∧
      take workingGiven version2 = .written (startReady { working with tasks := written working version2 }) ∧
      unstarted ((startReady { working with tasks := written working version2 }).tasks.getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.VersionStartsEnded.version_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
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
