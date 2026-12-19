import Cores.Workflow.ProgressPullKept

/-!
# ProgressReplanRow: a version of the plan that writes a step row

`EngineWrite.replan` before INFRA-6532's fidelity fix read the rows a version leaves through `RowsOnLines` alone: each
stands at a step of a task of the version, and a task kept on its line keeps its rows. A version could then write a row
the record never held. Go's version writes no step row: `DeleteTasks` (`workflow/plan_given.go:528-531`,
`record/plan.go:1630`) deletes, and `PutPlan` (`record/plan.go:878-975`) and `PutPlanRoles` (`plan_given.go:535-536`)
write the plan's tables alone; the copy's `replan` now reads `∀ w ∈ rows, w ∈ s.rows`.

The route: in `before`, `m` runs at its merge (place 2 of `[implement, merge]`), the merger's run is open there, and
the record holds no pull request of the issue; the version keeps `m` and writes the merger's row completed. `refutes`:
every premise of `replan` but the new one holds, `before` keeps `PullKept`, the state after is loaded as `PullLoaded`
reads with its rows sorted, and it breaks `MergerKept` and stands at `Close.MergeAtClosedPull` (a merge at rest on a
pull request the record does not hold, the close's exclusion `mergeAtClosedPull` named). `control`: the new premise
refuses the version.
-/

namespace Workflow.Faults.ProgressReplanRow

open Workflow Workflow.Progress

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `m` runs at its merge, place 2 of `[implement, merge]`. -/
def mergeTask : Task :=
  { (default : Task) with id := "m", line := [implStep, mergeStep], «at» := 2, state := TaskRunning }

/-- The merger's run, open at `m`'s merge in generation 3. -/
def mergerRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 2, role := Merger, claim := "m", entry := 1 }

/-- Before the version: no row, and no pull request recorded. -/
def before : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], openRuns := [mergerRun],
    pullRequest := { (default : PullRequest) with head := "hp" } }

/-- The merger's row at `m`'s merge, completed at 200, which `before` does not hold. -/
def writtenRow : Row :=
  { (default : Row) with task := "m", place := 2, role := Merger, claim := "m", completed := 200 }

/-- After the version: `m` kept, the merger's row written. -/
def after : State := { before with tasks := [mergeTask], rows := [writtenRow], planRoles := [] }

instance (s : State) (tasks : List Task) (rows : List Row) : Decidable (RowsOnLines s tasks rows) := by
  unfold RowsOnLines; infer_instance

instance (s : State) (t : Task) : Decidable (Close.MergeAtClosedPull s t) := by
  unfold Close.MergeAtClosedPull Idle ReportTaken; infer_instance

/-- **refutes**: every premise of `replan` but the one on its rows holds of the version; `before` keeps `PullKept`,
`after` is loaded as `PullLoaded` reads with its rows sorted, breaks `MergerKept` and stands at `MergeAtClosedPull`. -/
theorem refutes :
    (before.lingers = false ∧ VersionAtWork before [mergeTask] ∧
      (∀ t ∈ before.tasks, ¬ Unstarted t → ∃ t' ∈ [mergeTask], t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
        (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
        (t'.line ≠ t.line → t.state ≠ TaskPassed)) ∧
      (∀ t' ∈ [mergeTask], (∀ t ∈ before.tasks, t.id = t'.id → Unstarted t) → Unstarted t') ∧
      ([mergeTask].map (·.id)).Nodup ∧ RowsOnLines before [mergeTask] [writtenRow] ∧
      (∀ t' ∈ [mergeTask], implements t' = false → t'.needs ≠ []) ∧
      (∀ t' ∈ [mergeTask], (∀ t ∈ before.tasks, t.id = t'.id → Unstarted t) → ∀ r ∈ before.runs, r.task ≠ t'.id) ∧
      (∀ t ∈ before.tasks, ¬ Unstarted t → ∀ t' ∈ [mergeTask], t'.id = t.id → t'.line ≠ t.line →
        t.«at» ≤ Int64.ofNat t.line.length)) ∧
    PullKept before ∧ PullLoaded after ∧ Heads.RowsSorted after.rows ∧ ¬ MergerKept after ∧
    Close.MergeAtClosedPull after mergeTask := by
  repeat' apply And.intro
  all_goals decide +kernel

/-- **control**: the version writes a row `before` does not hold, which `replan` refuses. -/
theorem control : ¬ ∀ w ∈ [writtenRow], w ∈ before.rows := by
  decide +kernel

end Workflow.Faults.ProgressReplanRow

/--
info: 'Workflow.Faults.ProgressReplanRow.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressReplanRow.refutes

/--
info: 'Workflow.Faults.ProgressReplanRow.control' depends on axioms: [propext]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressReplanRow.control
