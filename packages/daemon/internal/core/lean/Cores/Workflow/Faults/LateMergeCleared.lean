import Cores.Workflow.Faults.LateCloseCleared

/-!
# LateMergeCleared: without the guard, a late merge of a task's own pull request at its merge deletes the row and takes no merge

The extension to the merge of LEGION's ruling of 2026-12-19 05:29:34Z (INFRA-6532, `OwnPullChange`): the guard is on the row, so
neither a late close nor a late merge deletes the own pull request's row of a task standing at its merge. Before it,
the merged handler asked `earlierRunChange` (`workflow/pullrequest.go:997` on main e3ffe20c) and cleared any row it held
open or closed whose merge GitHub made before the run began, so a task whose own pull request merged before the run, its
event missed and delivered late, stood at its merge for ever: the merge GitHub never sends again was not taken. The
merge subtests of `TestAMergeTaskWhoseOwnPullRequestMergesTakesTheMerge` (`workflow/merge_at_closed_pull_test.go`)
hold it: the late merge is red on main, the timely merge is green.

- The plant is `LateCloseCleared.handleToday`, the unguarded `earlierRunChange` in the same handlers.
- `lateMerge`: GitHub merged #45 into the issue's base at 100, before the run's start at 150.
- `route_today`: the plant clears #45 and takes nothing; the close of the fact (`Progress.closeFact`, no engine act)
  changes nothing and no report is owed (`Progress.ReportOwed`): the stall.
- `route`: the copy keeps #45 merged and takes `m`'s merge at its merge place, as the merged event at its time does.
- `control_not_own`: a late merge of `x`'s #44 clears as without the guard, under both. `control_not_at_merge`: a late
  merge of `m`'s own #45 while `m` still implements clears as without the guard, under both. `control_timely`: a
  timely merge is the same under both, and takes the merge.
- `refutes`: the plant breaks `MergeRule`; `refutes_kept`: and `RowKept`.
-/

namespace Workflow.Faults.LateMergeCleared

open Workflow Workflow.OwnPullChange
open Workflow.Faults.LateCloseCleared (handleToday atRest xPull mImplementing mergeTask pr45)
open Workflow.Progress (ReportOwed closeFact)

/-- GitHub merged #45 into the issue's base at 100, before the run's start at 150; the engine reads it the own pull
request of the task that merges. -/
def lateMerge : Change :=
  { (default : Change) with merged := true, made := 100, head := "h45", ran := true, started := 150, own := true }

/-- The same merge made at 300, after the run's start. -/
def timelyMerge : Change := { lateMerge with made := 300 }

/-- The plant clears, and the rule's case holds. -/
theorem case_holds : ownAtMerge atRest lateMerge = true ∧
    LateCloseCleared.earlierRunToday atRest lateMerge = true ∧ earlierRun atRest lateMerge = false := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- **The stall, as the plant reaches it**: #45 cleared, no merge taken; the close of the fact with no engine act changes
nothing, `m` runs at its merge with no wait and no report owed (`Progress.ReportOwed`, M3), and the record holds no
pull request. -/
theorem route_today :
    handleToday atRest lateMerge = (cleared atRest, []) ∧
      closeFact step (cleared atRest) 300 [] [] = cleared atRest ∧
      ¬ ReportOwed (cleared atRest) LateCloseCleared.mergeTask := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- **The route under the rule**: #45 kept, merged into the issue's base, and `m`'s merge taken at its merge place. -/
theorem route :
    handle atRest lateMerge = (mergedState atRest lateMerge, [takeOf (mergedState atRest lateMerge)]) ∧
      (mergedState atRest lateMerge).pullRequest = { pr45 with state := PullRequestMerged } ∧
      (takeOf (mergedState atRest lateMerge)).kind = EffectEngineTakeMerge ∧
      (takeOf (mergedState atRest lateMerge)).step.task = "m" ∧
      (takeOf (mergedState atRest lateMerge)).step.place = 1 ∧
      (takeOf (mergedState atRest lateMerge)).merge = { repo := "sjawhar/legion", number := 45 } := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The controls -/

/-- **Control, not the task's own**: a late merge of `x`'s #44 clears as without the guard, under both. -/
theorem control_not_own :
    handleToday xPull { lateMerge with own := false } = (cleared xPull, []) ∧
      handle xPull { lateMerge with own := false } = (cleared xPull, []) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- **Control, not at its merge**: a late merge of `m`'s own #45 while `m` still implements clears as without the
guard, under both. -/
theorem control_not_at_merge :
    handleToday mImplementing lateMerge = (cleared mImplementing, []) ∧
      handle mImplementing lateMerge = (cleared mImplementing, []) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- **Control, timely**: a merge made after the run's start is the same under both: #45 merged, `m`'s merge taken. -/
theorem control_timely :
    handleToday atRest timelyMerge = handle atRest timelyMerge ∧
      handle atRest timelyMerge = (mergedState atRest timelyMerge, [takeOf (mergedState atRest timelyMerge)]) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- The control the fault entry names: each of the three. -/
theorem control :
    handleToday xPull { lateMerge with own := false } = handle xPull { lateMerge with own := false } ∧
      handleToday mImplementing lateMerge = handle mImplementing lateMerge ∧
      handleToday atRest timelyMerge = handle atRest timelyMerge := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The plant, refuted -/

/-- The rule refuses the plant: at the late merge the rule asks for #45 merged and `m`'s merge taken, and the plant
clears #45 and takes nothing. -/
theorem refutes : ¬ MergeRule handleToday := by
  intro h
  have h1 := h atRest lateMerge (by decide +kernel) rfl rfl (by decide +kernel) (by decide +kernel)
  rw [route_today.1] at h1
  exact absurd (congrArg Prod.snd h1) (by decide +kernel)

/-- The plant does not keep the row. -/
theorem refutes_kept : ¬ RowKept handleToday := by
  intro h
  have h1 := (h atRest lateMerge (by decide +kernel) (by decide +kernel)).2.2.2.1
  rw [route_today.1] at h1
  exact h1 rfl

/-- info: 'Workflow.Faults.LateMergeCleared.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'Workflow.Faults.LateMergeCleared.route_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_today
/-- info: 'Workflow.Faults.LateMergeCleared.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route
/-- info: 'Workflow.Faults.LateMergeCleared.control_not_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_not_own
/-- info: 'Workflow.Faults.LateMergeCleared.control_not_at_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_not_at_merge
/-- info: 'Workflow.Faults.LateMergeCleared.control_timely' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_timely
/-- info: 'Workflow.Faults.LateMergeCleared.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LateMergeCleared.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LateMergeCleared.refutes_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_kept

end Workflow.Faults.LateMergeCleared
