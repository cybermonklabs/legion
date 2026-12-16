import Cores.Workflow.Faults.HeadFailedIgnored
import Cores.Workflow.Rows.ChangeGuard

/-!
# Planted fault: a task that waits counts as running, and the cancel deadlocks

`holdsToday` counts every task the core runs as running, a task that waits on its inputs too. After `f` is
cancelled with its defect, task `d` needs `f` and waits; `f` is not done, so `d` never starts, and under
`holdsToday` the defect's next change, the only thing that can re-plan `d`, never starts either. `refutes`
shows that `FreesChange` does not hold of it; `deadlock` runs the sequence on the copy's `step`.
-/

namespace Workflow.Faults.WaitingHoldsChange

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.ChangeGuard Workflow.Faults.HeadFailedIgnored

/-- A task the core runs holds the next change, whether it has an open run or waits on its inputs. -/
def holdsToday (_ : State) (t : Task) : Bool := t.state == TaskRunning

/-- The state the cancel of `f` reaches; the cancel ends `f`'s open run itself (`endOpenRuns`; LEGION, 22:33Z). -/
def cancelled : State :=
  (step (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))).1

theorem refutes : ¬ FreesChange holdsToday := by
  intro h
  have hc : Contract (integration aOnMain) := by unfold Contract ImplementsAtSteps; decide
  have := h (integration aOnMain) 200 (ciAt "f" "f1") hc (by decide) (by decide) (by decide) cancelled rfl
    (by decide +kernel)
  exact absurd this (by decide)

/-- The sequence: `f` is cancelled and `d` waits on it. Under `holdsToday` the next change never may start;
under `holdsChange` it may. Neither a settle nor a free agent moves `d` or owes its start. -/
theorem deadlock :
    (cancelled.tasks.getD 1 default).state = TaskCancelled ∧ mayStart holdsToday cancelled = false ∧
      mayStart holdsChange cancelled = true ∧
      (step cancelled (NewSettle 300)).1.tasks.getD 2 default = cancelled.tasks.getD 2 default ∧
      countStarts "d" (step cancelled (NewSettle 300)).2 = 0 ∧
      (step cancelled (NewAgentAvailable 300 3)).1.tasks.getD 2 default = cancelled.tasks.getD 2 default ∧
      countStarts "d" (step cancelled (NewAgentAvailable 300 3)).2 = 0 := by
  decide +kernel

/-- info: 'Workflow.Faults.WaitingHoldsChange.deadlock' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deadlock

/-- info: 'Workflow.Faults.WaitingHoldsChange.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.WaitingHoldsChange
