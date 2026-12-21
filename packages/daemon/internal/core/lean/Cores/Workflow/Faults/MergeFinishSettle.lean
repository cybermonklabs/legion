import Cores.Workflow.ProgressStalls
import Cores.Workflow.SettleDetermined

/-!
# MergeFinishSettle: a taken merger's report whose hold clears with no event, left at its merge

INFRA-6532 (LEGION 2026-12-20 17:31Z): the copy at 0a811fc5 judged the finish of a merge with nothing of its own to
merge only at the merger's report and at the merge of a pull request the issue links. Where a link held the issue's
close when the merger reported (the boot had not taken the links, or a linked pull request was open, unread or
refused), the report was taken and the task stayed at its merge. When the hold cleared (the boot's take of the links,
the removal or refusal of the last link that held the close), no report and no linked merge came again: the fact
raises a `Settle`, and that copy's settle had no pass that finishes a merge. The task stood idle at its merge, its
report taken (`Close.MergeAtClosedPull`), with no next move, forever. The copy's settle now ends with the merges'
finishes (`settleMergeFinishes`, Go's `settle.go`), which judges each such merge again.

- `settleBefore`, `stepBefore`: the plant, the copy with its `Settle` before the merges' finishes.
- `heldTaken`: `Stalls.mergeOwed` with a link holding the close, after its merger's report: taken, `m` running at its
  merge, nothing finished (`held_report_taken`). `cleared`: the same state once the hold cleared.
- `plant_stalls`: from `cleared` the plant's fact, its close alone, meets the fact's contract and leaves `m` in
  `MergeAtClosedPull` with no next move whatever notices reach.
- `copy_finishes`: the copy's `Settle` of `cleared` makes `m` verifying and tells the runner to take its merge, named
  by no pull request, and its fact leaves no task in `MergeAtClosedPull`.
- `refutes`: the settle statement (`SettlePassesAt`, read by `settle_passes`) refuses the plant: it fixes every
  `Settle`'s answer as the copy's (`SettleDetermined.settle_fixed`), and at `cleared` the two differ.
- `control`: while the link still holds the close (`heldTaken`), the copy's `Settle` finishes nothing and the plant
  answers as the copy, so the plant differs from the copy only where a merge has what finishes it.
-/

namespace Workflow.Faults.MergeFinishSettle

open Workflow Progress.Stalls

/-- The copy's `settle` before the merges' finishes: its first five passes. -/
def settleBefore (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none)))
  (st.s, st.effects)

/-- The plant: the copy, its `Settle` before the merges' finishes. -/
def stepBefore (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventSettle then settleBefore s e.«at» else step s e

def e1 : Event := NewReport 200 mergerReport

/-- `Stalls.mergeOwed` with a link of the issue's set holding its close, after the merger's report of `m`'s merge. -/
def heldTaken : State := (step { mergeOwed with closeHeld := true } e1).1

/-- `heldTaken` once the hold cleared: the boot took the links, or the last link that held the close went. -/
def cleared : State := { heldTaken with closeHeld := false }

/-- The report taken under the hold: `m` running at its merge, its merger's row completed, nothing finished. -/
theorem held_report_taken :
    (heldTaken.tasks.getD 0 default).state = TaskRunning ∧ (rowAt heldTaken.rows "m" 1 Merger).completed = 200 ∧
      (step { mergeOwed with closeHeld := true } e1).2.all (fun f => f.kind != EffectFinishMerge) = true := by
  decide +kernel

/-- **The plant stalls**: from `cleared`, the plant's fact meets the fact's contract and leaves `m` idle at its merge,
its report taken, with no next move whatever notices reach. -/
theorem plant_stalls :
    Progress.FactActs stepBefore 300 [] [] cleared [] [] ∧
      Progress.Close.MergeAtClosedPull (Progress.factOf stepBefore cleared [] 300 [] []) mergeTask ∧
      ∀ reaches, ¬ Progress.NextMove reaches (Progress.factOf stepBefore cleared [] 300 [] []) mergeTask := by
  refine ⟨?_, by decide +kernel, fun _ => idle_merge_no_move (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)⟩
  simp only [Progress.FactActs, Progress.ActsOK, Progress.CloseOK]
  decide +kernel

/-- **The copy finishes the merge at the `Settle`**: `m` verifying, the runner told to take `m`'s merge at its place,
named by no pull request, and no task left in `MergeAtClosedPull` after the fact. -/
theorem copy_finishes :
    ((step cleared (NewSettle 300)).1.tasks.getD 0 default).state = TaskVerifying ∧
      (step cleared (NewSettle 300)).2.any (fun f => f.kind == EffectFinishMerge && f.step.task == "m" &&
        f.step.place == 1 && f.merge.repo == "" && f.merge.number == 0) = true ∧
      Progress.Close.NoMergeAtClosedPull (Progress.factOf step cleared [] 300 [] []) := by
  decide +kernel

/-- **The settle statement refutes the plant**: it fixes the answer to the `Settle` of `cleared` as the copy's, which
makes `m` verifying, where the plant leaves it running. -/
theorem refutes : ¬ SettlePassesAt stepBefore := by
  intro h
  have hfix := SettleDetermined.settle_fixed h cleared (NewSettle 300) rfl (by decide +kernel)
  have hs := congrArg (fun o : State × List Effect => (o.1.tasks.getD 0 default).state) hfix
  exact absurd hs (by decide +kernel)

/-- **Control**: while the link holds the close, the `Settle` finishes nothing, and the plant answers as the copy. -/
theorem control :
    stepBefore heldTaken (NewSettle 300) = step heldTaken (NewSettle 300) ∧
      ((step heldTaken (NewSettle 300)).1.tasks.getD 0 default).state = TaskRunning := by
  decide +kernel

/--
info: 'Workflow.Faults.MergeFinishSettle.held_report_taken' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms held_report_taken
/-- info: 'Workflow.Faults.MergeFinishSettle.plant_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_stalls
/--
info: 'Workflow.Faults.MergeFinishSettle.copy_finishes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_finishes
/-- info: 'Workflow.Faults.MergeFinishSettle.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeFinishSettle.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.MergeFinishSettle
