import Cores.Workflow.Proofs
import Cores.Workflow.ProgressStalls

/-!
# MergeFinishRead: the merge of a task with nothing of its own to merge, finished on a branch with no clear read

INFRA-6532 B1 (LEGION 2026-12-20 17:31Z): the copy at 0a811fc5 finished, at the merger's report, the merge of a task at
its merge that holds no pull request of its own wherever nothing else was left to merge (`mergeFinishes`). Such a
task's branch can hold commits its base lacks: no pull request was opened for them, or they came after the last read
of the branch. That copy made the task verifying and the runner took the merge, with that work on no merge. The copy
now finishes such a merge only where the last read of the task's branch found nothing its base lacks at the last head
the daemon heard (`branchClear`); else it asks the read (`read_branch`) and finishes nothing. The read's answer clears
the branch, or records the task's pull request as its own (the one open on its branch, or one the read opens), after
which a `Settle` finishes the merge (`settleMergeFinish`, Go's `step.go`).

- `reportBefore`, `stepBefore`: the plant, the copy at 0a811fc5's report. Where the report is valid and reads the
  branch (`ReadsBranch`), it finishes the merge from rule 17's step as that copy did; every other event is the copy's.
- `unread`: `Stalls.mergeOwed` with `m`'s branch not read clear.
- `plant_finishes`: the plant makes `m` verifying and tells the runner to take its merge.
- `copy_reads`: the copy takes the report, leaves `m` running at its merge, asks the read of `m`'s branch and finishes
  nothing.
- `refutes`: R9's read clause (`ValidReportAdvancesOn.reads`) refuses the plant.
- `control`: on `mergeOwed`, whose branch read clear, the report finishes the merge (`FinishesMerge`), asks no read,
  and the plant answers as the copy.
- `cleared_settle_finishes`: after the copy's answer at `unread`, the read clears the branch (`branchClear`), and the
  `Settle` that answer raises finishes `m`'s merge, named by no pull request.
-/

namespace Workflow.Faults.MergeFinishRead

open Workflow Progress.Stalls

/-- The plant's report: where the report reads the branch, the finish of the merge from rule 17's step, as the copy at
0a811fc5 finished every merge with nothing left to merge; every other report as the copy's. -/
def reportBefore (s : State) (t : Core.Time) (r : Report) : State × List Effect :=
  if Valid s r ∧ ReadsBranch s t r then
    report.settleStep (readStep s t r (rateStep s t r (finishMerge (takenSt s t r) (Case.index s r) default)))
  else report s t r

def stepBefore (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport then reportBefore s e.«at» e.report else step s e

def e1 : Event := NewReport 200 mergerReport

/-- `Stalls.mergeOwed` with no clear read of `m`'s branch. -/
def unread : State := { mergeOwed with tasks := [{ mergeTask with branchClear := false }] }

theorem case_holds : Valid unread mergerReport ∧ ReadsBranch unread 200 mergerReport ∧ unread.attests = false := by
  decide +kernel

/-- **The plant finishes the merge on the unread branch**: `m` verifying and the runner told to take its merge. -/
theorem plant_finishes :
    ((stepBefore unread e1).1.tasks.getD 0 default).state = TaskVerifying ∧
      (stepBefore unread e1).2.any (fun f => f.kind == EffectFinishMerge && f.step.task == "m") = true := by
  decide +kernel

/-- **The copy reads the branch first**: the report taken, `m` running at its merge, the read of `m`'s branch asked at
its merge, and no merge finished. -/
theorem copy_reads :
    ((step unread e1).1.tasks.getD 0 default).state = TaskRunning ∧
      (rowAt (step unread e1).1.rows "m" 1 Merger).completed = 200 ∧
      (step unread e1).2.any (fun f => f.kind == EffectReadBranch && f.step.task == "m" && f.step.place == 1 &&
        f.step.role == Merger) = true ∧
      (step unread e1).2.all (fun f => f.kind != EffectFinishMerge) = true := by
  decide +kernel

/-- **R9 refutes the plant**: its answer makes `m` verifying where the read clause leaves it running. -/
theorem refutes : ¬ ValidReportAdvances stepBefore := by
  intro h
  obtain ⟨hv, hb, ha⟩ := case_holds
  have hc := (ValidReportAdvancesOn.reads (h.at unread 200 mergerReport) hv hb).1 ha
  exact absurd hc.2.2.2.1 (by decide +kernel)

/-- **Control**: on a branch that read clear the report finishes the merge and asks no read, and the plant answers as
the copy. -/
theorem control :
    FinishesMerge mergeOwed 200 mergerReport ∧ ¬ ReadsBranch mergeOwed 200 mergerReport ∧
      stepBefore mergeOwed e1 = step mergeOwed e1 := by
  decide +kernel

/-- `unread` after the copy's answer, once the read of `m`'s branch found nothing its base lacks. -/
def readClear : State :=
  let s1 := (step unread e1).1
  { s1 with tasks := s1.tasks.map fun t => { t with branchClear := true } }

/-- **The read's answer, then the `Settle`**: once the branch reads clear, the `Settle` finishes `m`'s merge, named by
no pull request. -/
theorem cleared_settle_finishes :
    ((step readClear (NewSettle 300)).1.tasks.getD 0 default).state = TaskVerifying ∧
      (step readClear (NewSettle 300)).2.any (fun f => f.kind == EffectFinishMerge && f.step.task == "m" &&
        f.merge.repo == "" && f.merge.number == 0) = true := by
  decide +kernel

/-- info: 'Workflow.Faults.MergeFinishRead.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'Workflow.Faults.MergeFinishRead.plant_finishes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_finishes
/-- info: 'Workflow.Faults.MergeFinishRead.copy_reads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_reads
/-- info: 'Workflow.Faults.MergeFinishRead.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeFinishRead.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.MergeFinishRead.cleared_settle_finishes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms cleared_settle_finishes

end Workflow.Faults.MergeFinishRead
