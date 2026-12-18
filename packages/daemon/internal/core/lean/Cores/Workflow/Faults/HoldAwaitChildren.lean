import Cores.Workflow.Faults.HoldsToday

/-!
# HoldAwaitChildren: a phase's start held while Dispatch shows an open child (hold 4)

Today's rule (`childrenHold`, `awaitChildren`, `Tree.lean:216-252` at `324e7d84`): "No phase of {parent} starts while
Dispatch shows an open child under it" (`Tree.lean:172`): on a plan of one task, a move between two phases a child
holds puts the task in `awaiting_children` instead of starting the next step. INFRA-3570 R29 ("Only affected tasks
wait. An open child stops no unrelated parent task") deletes it; LEGION's decision of 2026-12-17 22:45Z. The issue
itself still waits for its open children before it closes (R41), which is no hold of a task.

`plant` is today's step with an open Dispatch child (`TreeToday.openChildren`). `s0`: the plan's one task `t`,
implemented at `h1`, its pull request open at `h1`, its next place its testing step. The fact is that pull request's
event: the copy owes the tester's start (`control`); the plant puts `t` in `awaiting_children`, with no reason the spec
names (`refutes`).
-/

namespace Workflow.Faults.HoldAwaitChildren

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday

def plant : State → Event → State × List Effect := stepToday { openChildren := ["LEG-4"] }

def t0 : Task :=
  { (default : Task) with id := "t", line := [implStep, testStep], «at» := 1, state := TaskRunning }

def s0 : State :=
  { (default : State) with
    issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect", pullRequest := openPull,
    tasks := [t0], runs := [implRun "t"], rows := [implRow "t"] }

theorem s0_contract : HoldContract s0 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- The control: from `s0`, which holds nothing, the copy's fact owes the tester's start and leaves no obsolete hold. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "t")) ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).state = TaskRunning ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).«at» = 2 := by
  decide +kernel

/-- The plant puts `t` in `awaiting_children` with no reason the spec names. -/
theorem fires : ((fact1 plant s0 (pullAt "t")).tasks.getD 0 default).state = TaskAwaitingChildren ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "t")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldAwaitChildren.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldAwaitChildren.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HoldAwaitChildren
