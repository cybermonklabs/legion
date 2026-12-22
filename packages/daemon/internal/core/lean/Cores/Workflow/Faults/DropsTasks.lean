import Cores.Workflow.DoneKept

/-!
# DropsTasks: two steps that drop a class of tasks before the check, refuted by 8a's kept-tasks half

Spec line 590: "No removed-task filter may silently make either property true." Each plant is `Workflow.step` except at
one input, where it answers the copy's output with a class of tasks taken out of the task list:

- `dropsUndone` drops every task that is not done. Its output then holds no task that is not done, so a statement
  over the tasks that are not done ("each has a next move", guarantee 1) would hold of it with nothing to check
  (`undone_fires`).
- `dropsUnimplemented` drops every task with no implementation step, such as an integration task (`t` here).

The input `three` holds `a` done, `b` running at its implementation step, and `t`, which implements nothing, running at
its tester. Each `fires` theorem is the control that the plant's answer drops the class and fails `StepKeepsTasks`;
`copy_keeps` is the control that the copy's own answer on the same input keeps every task; `control` is the copy
meeting the statement over every event (`step_keeps_tasks`).
-/

namespace Workflow.Faults.DropsTasks

open Workflow Workflow.DoneKept

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true, type := TypeTesting }

/-- `a` done, `b` running at its implementation step, `t` (no implementation step) running at its tester. -/
def three : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    tasks := [{ (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone },
              { (default : Task) with id := "b", line := [implStep], «at» := 1, state := TaskRunning },
              { (default : Task) with
                id := "t", line := [testStep], «at» := 1, state := TaskRunning, needs := ["a"],
                attestationTargets := some ["a"] }] }

def settleEvent : Event := NewSettle 300

theorem three_nodup : (three.tasks.map (·.id)).Nodup := by decide

/-- The control: the copy meets the statement over every event. -/
theorem control : StepKeepsTasks step := step_keeps_tasks

/-- The copy's own answer keeps every task of `three`, in order. -/
theorem copy_keeps : idsLines (step three settleEvent).1 = idsLines three ∧
    (step three settleEvent).1.tasks.length = 3 := by
  decide +kernel

/-! ## Dropping the tasks that are not done -/

def undoneOut : State × List Effect :=
  let o := step three settleEvent
  ({ o.1 with tasks := o.1.tasks.filter (·.state == TaskDone) }, o.2)

def dropsUndone (s : State) (e : Event) : State × List Effect :=
  if s = three ∧ e = settleEvent then undoneOut else step s e

theorem undone_at : dropsUndone three settleEvent = undoneOut := by
  simp only [dropsUndone, and_self, ↓reduceIte]

/-- The plant fires: its output holds `a` alone, so every task it holds is done, and its ids and lines are not
`three`'s. -/
theorem undone_fires :
    undoneOut.1.tasks.map (·.id) = ["a"] ∧ (∀ T ∈ undoneOut.1.tasks, T.state = TaskDone) ∧
    idsLines undoneOut.1 ≠ idsLines three := by
  decide +kernel

theorem undone_refuted : ¬ StepKeepsTasks dropsUndone := by
  intro h
  have := h three settleEvent three_nodup
  rw [undone_at] at this
  exact undone_fires.2.2 this

/-! ## Dropping the tasks with no implementation step -/

def unimplementedOut : State × List Effect :=
  let o := step three settleEvent
  ({ o.1 with tasks := o.1.tasks.filter implements }, o.2)

def dropsUnimplemented (s : State) (e : Event) : State × List Effect :=
  if s = three ∧ e = settleEvent then unimplementedOut else step s e

theorem unimplemented_at : dropsUnimplemented three settleEvent = unimplementedOut := by
  simp only [dropsUnimplemented, and_self, ↓reduceIte]

/-- The plant fires: its output drops `t`, the one task of `three` with no implementation step. -/
theorem unimplemented_fires :
    implements (three.tasks.getD 2 default) = false ∧ unimplementedOut.1.tasks.map (·.id) = ["a", "b"] ∧
    idsLines unimplementedOut.1 ≠ idsLines three := by
  decide +kernel

theorem unimplemented_refuted : ¬ StepKeepsTasks dropsUnimplemented := by
  intro h
  have := h three settleEvent three_nodup
  rw [unimplemented_at] at this
  exact unimplemented_fires.2.2 this

/-- info: 'Workflow.Faults.DropsTasks.copy_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps
/-- info: 'Workflow.Faults.DropsTasks.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.DropsTasks.undone_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms undone_fires
/-- info: 'Workflow.Faults.DropsTasks.undone_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms undone_refuted
/-- info: 'Workflow.Faults.DropsTasks.unimplemented_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unimplemented_fires
/-- info: 'Workflow.Faults.DropsTasks.unimplemented_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unimplemented_refuted

end Workflow.Faults.DropsTasks
