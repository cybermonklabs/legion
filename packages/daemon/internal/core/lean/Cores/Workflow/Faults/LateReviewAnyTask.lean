import Cores.Workflow.CaseRules

/-!
# LateReviewAnyTask: the late review read on any task's run and row at T's place number

The copy's `lateReviewReport` before LEGION's ruling of 2026-12-15 (18:57Z): it tested the reviewer's run and row by
place and role only, not by task. Where T's line gives the reviewer no place, `report` takes `entry` from the reviewer's
runs of every task (doc.go:417-420), so another task's reviewer run and row at T's place number made a report on T a
late review. doc.go rule 14b (doc.go:490-494) reads "the reviewer's run of T's place" and T's row "of that place".

`refutes` takes `LateCase` of `CaseRules`: the reading planted here judges the reviewer's pass on task `a` a late review
by task `b`'s run and row, which `CaseRules.other_task_never_late` forbids, and which `lateReviewReport_rule` shows is
not rule 14b. `control` is the copy on the same input.
-/

namespace Workflow.Faults.LateReviewAnyTask

open Workflow CaseRules

/-- The late review as the copy read it before the ruling: place and role, any task. -/
def anyTaskLateReview (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) : Bool :=
  s.attests && !implements t && entry.role == Reviewer && entry.place == t.«at» && entry.given && isStepPlace t t.«at» &&
    t.wait == WaitAttestation && row.place == t.«at» && row.completed == 0 &&
    row.decision.state == DecisionChangesRequested && row.decision.head == r.commit && r.commit != ""

/-- The planted reading lets another task's run and row make a report on T a late review, which the registered statement
`other_task_never_late` forbids. On `LateCase` the pass on `a` is judged by `b`'s reviewer run and row. -/
theorem refutes :
    ¬ ∀ (s : State) (t : Task) (row : Row) (entry : Run) (r : Report),
      entry.task ≠ t.id ∨ row.task ≠ t.id → anyTaskLateReview s t row entry r = false := by
  intro h
  have := h LateCase.state LateCase.T LateCase.row LateCase.run LateCase.pass (Or.inl (by decide))
  revert this
  decide +kernel

/-- Nor is it rule 14b: on the same input it says late review, `LateReview` says not. -/
theorem refutes_rule :
    ¬ ∀ (s : State) (t : Task) (row : Row) (entry : Run) (r : Report),
      anyTaskLateReview s t row entry r = decide (CaseRules.LateReview s t row entry r) := by
  intro h
  have := h LateCase.state LateCase.T LateCase.row LateCase.run LateCase.pass
  revert this
  decide +kernel

/-- The copy on the same input: not a late review. The report on `a` is refused at rule 7, `a` still running: since
LEGION's rule of 2026-12-18 18:52Z (`StepOwnWorker.lean`) `b`'s reviewer does not pass `a`'s testing step, where this
control said before that it passed `a`. -/
theorem control :
    lateReviewReport LateCase.state LateCase.T LateCase.row LateCase.run LateCase.pass = false ∧
      anyTaskLateReview LateCase.state LateCase.T LateCase.row LateCase.run LateCase.pass = true ∧
      ((report LateCase.state 1 LateCase.pass).1.tasks.getD 0 default).state = TaskRunning ∧
      (report LateCase.state 1 LateCase.pass).2.map (fun f => (f.kind, f.refuse.code)) =
        [(EffectRefuse, "HANDOFF_NOT_THE_STEPS_WORKER")] := by
  decide +kernel

/-- info: 'Workflow.Faults.LateReviewAnyTask.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LateReviewAnyTask.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule
/-- info: 'Workflow.Faults.LateReviewAnyTask.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.LateReviewAnyTask
