import Cores.Workflow.ProgressPullKept

/-!
# ProgressReplanBeyond: a version that extends the line of a task running beyond it

`EngineWrite.replan` before INFRA-6532's fidelity fix let a version extend the line of a started task wherever the task
stood. Go changes a running task only in its text (`compareVersion`, `workflow/plan_given.go:322-357`;
`RunningChange`, `plan/blocks.go:474-498`), its line only in its tail (the retro and the merge), so the place of a task
whose line changes stays a place of its line; the copy's `replan` now reads that.

The route: in `before`, `m` runs at place 2 of a line of one step (beyond it, a state the fact's start excludes, `Inv`'s
`Carried`, but which the acts' contract inside a fact does not), the merger's row at place 2 is completed and its run
open there, and the record holds no pull request of the issue. The version extends `m`'s line by the merge, keeping the
rows. `refutes`: every premise of `replan` but the new one holds, `before` keeps `PullKept` (`m` runs at no merge), and
the state after is loaded as `PullLoaded` reads with its rows sorted, breaks `MergerKept` and stands at
`Close.MergeAtClosedPull`. `control`: the new premise refuses the version.
-/

namespace Workflow.Faults.ProgressReplanBeyond

open Workflow Workflow.Progress

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `m` runs at place 2 of a line of one step: beyond its line. -/
def mergeTask : Task := { (default : Task) with id := "m", line := [implStep], «at» := 2, state := TaskRunning }

/-- `m` with its line extended by the merge. -/
def extended : Task := { mergeTask with line := [implStep, mergeStep] }

/-- The merger's run, open at place 2 in generation 3. -/
def mergerRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 2, role := Merger, claim := "m", entry := 1 }

/-- The merger's row at place 2, completed at 200. -/
def mergerRow : Row :=
  { (default : Row) with task := "m", place := 2, role := Merger, claim := "m", completed := 200 }

def before : State :=
  { (default : State) with
    generation := 3, owner := "L-1/architect", tasks := [mergeTask], openRuns := [mergerRun], rows := [mergerRow],
    pullRequest := { (default : PullRequest) with head := "hp" } }

def after : State := { before with tasks := [extended], rows := [mergerRow], planRoles := [] }

instance (s : State) (tasks : List Task) (rows : List Row) : Decidable (RowsOnLines s tasks rows) := by
  unfold RowsOnLines; infer_instance

instance (s : State) (t : Task) : Decidable (Close.MergeAtClosedPull s t) := by
  unfold Close.MergeAtClosedPull Idle ReportTaken; infer_instance

/-- **refutes**: every premise of `replan` but the new one holds of the version; `before` keeps `PullKept`, `after` is
loaded as `PullLoaded` reads with its rows sorted, breaks `MergerKept` and stands at `MergeAtClosedPull`. -/
theorem refutes :
    (before.lingers = false ∧ VersionAtWork before [extended] ∧
      (∀ t ∈ before.tasks, ¬ Unstarted t → ∃ t' ∈ [extended], t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
        (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
        (t'.line ≠ t.line → t.state ≠ TaskPassed)) ∧
      (∀ t' ∈ [extended], (∀ t ∈ before.tasks, t.id = t'.id → Unstarted t) → Unstarted t') ∧
      ([extended].map (·.id)).Nodup ∧ RowsOnLines before [extended] [mergerRow] ∧
      (∀ t' ∈ [extended], implements t' = false → t'.needs ≠ []) ∧
      (∀ t' ∈ [extended], (∀ t ∈ before.tasks, t.id = t'.id → Unstarted t) → ∀ r ∈ before.runs, r.task ≠ t'.id) ∧
      (∀ w ∈ [mergerRow], w ∈ before.rows)) ∧
    PullKept before ∧ PullLoaded after ∧ Heads.RowsSorted after.rows ∧ ¬ MergerKept after ∧
    Close.MergeAtClosedPull after extended := by
  decide +kernel

/-- **control**: `m`'s line changes and it stands beyond it, which `replan` refuses. -/
theorem control : ¬ ∀ t ∈ before.tasks, ¬ Unstarted t → ∀ t' ∈ [extended], t'.id = t.id → t'.line ≠ t.line →
    t.«at» ≤ Int64.ofNat t.line.length := by
  decide +kernel

end Workflow.Faults.ProgressReplanBeyond

/--
info: 'Workflow.Faults.ProgressReplanBeyond.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressReplanBeyond.refutes

/--
info: 'Workflow.Faults.ProgressReplanBeyond.control' does not depend on any axioms
-/
#guard_msgs in #print axioms Workflow.Faults.ProgressReplanBeyond.control
