import Cores.Workflow.Witnesses.Round

/-!
# RerunRunMarked: the run of a stale step at the merge is never over, as a retro's

The planted fault of the open runs' mark before c2101c3a (the loader's `rerunOpen`, `corerun/workflowcore/
settle_inputs.go` at 896d456b, which set `OpenRun.RetroOpen` for the run at the head of a task's reruns while it stands
at its merge): the run of an ordinary stale step read as a retro's run beside the merge, which no settle ends, so a
tree lingering on a merge that cannot land kept that run open. Since c2101c3a `retroOpen` marks only a retro whose
generation's retro of no phase is open (`settle_inputs.go:52-58` at c2101c3a), and the core's `runOver` keeps the
rerun's run itself under its standing and linger checks (Go `core/workflow/settle.go:206-227` at c2101c3a;
`TestSettleEndsOrdinaryRerunWhenMergeCannotLand`, control `merge_can_land`). The old reading is the copy's `runOver`
on the run marked as the old loader marked it.

Task `a` of `Witnesses/Round.lean` at its merge (3), running and waiting for nothing, its review step (2) owed again
in place, its reviewer's run at 2 open in the state's generation; the tree lingers on a merge that cannot land.

- `RerunEndsWhenMergeCannotLand`: that run is over.
- `fires`: the old reading keeps it. `refutes`: it breaks `RerunEndsWhenMergeCannotLand`.
- `control`: the copy meets it; `control_here`: where the merge can still land in the linger the copy keeps the run.
-/

namespace Workflow.Faults.RerunRunMarked

open Workflow Workflow.Witnesses.Round

/-- The old loader's mark: the run of the first stale step of a task standing at its merge reads as a retro's. -/
def markedAsRetro (s : State) (r : OpenRun) : OpenRun :=
  let t := s.tasks.getD (taskIndex s.tasks r.task).1 default
  let rerun := r.generation == s.generation && standing t == Merging && r.place != 0 && t.reruns.head? == some r.place
  { r with retroOpen := r.retroOpen || rerun }

/-- The copy's `runOver` on the run as the old loader marked it. -/
def runOverOld (s : State) (r : OpenRun) (starting : Option StartPlace) : Bool :=
  runOver s (markedAsRetro s r) starting

/-- The reviewer's run at 2, in the state's generation, unmarked. -/
def rerunRun : OpenRun :=
  { generation := 3, task := "a", place := 2, role := Reviewer, claim := Workflow.Witnesses.Round.reviewerClaim,
    entry := 1, retroOpen := false }

/-- Task `a` at its merge with its review step owed again in place, the tree lingering, its merge landing or not. -/
def lingering (cannotLand : Bool) : State :=
  { at_ 3 1 MergeStateClean with
    tasks := [{ (at_ 3 1 MergeStateClean).tasks.getD 0 default with reruns := [2] }],
    openRuns := [rerunRun], lingers := true, mergeCannotLand := cannotLand }

/-- c2101c3a: a lingering tree whose merge cannot land ends the rerun's run. -/
def RerunEndsWhenMergeCannotLand (over : State → OpenRun → Option StartPlace → Bool) : Prop :=
  over (lingering true) rerunRun none = true

/-- The fault fires: the old reading keeps the run. -/
theorem fires : runOverOld (lingering true) rerunRun none = false := by
  decide +kernel

/-- CLOSED: `RerunEndsWhenMergeCannotLand` refuses the old reading. -/
theorem refutes : ¬ RerunEndsWhenMergeCannotLand runOverOld := fun h => by
  unfold RerunEndsWhenMergeCannotLand at h
  rw [fires] at h
  exact Bool.noConfusion h

/-- The control: the copy meets `RerunEndsWhenMergeCannotLand`. -/
theorem control : RerunEndsWhenMergeCannotLand runOver := by
  unfold RerunEndsWhenMergeCannotLand
  decide +kernel

/-- The control: where the merge can still land in the linger the copy keeps the rerun's run. -/
theorem control_here : runOver (lingering false) rerunRun none = false := by
  decide +kernel

/-- info: 'Workflow.Faults.RerunRunMarked.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RerunRunMarked.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RerunRunMarked.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RerunRunMarked.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RerunRunMarked
