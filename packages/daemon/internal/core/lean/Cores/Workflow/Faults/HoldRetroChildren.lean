import Cores.Workflow.Faults.HoldsToday

/-!
# HoldRetroChildren: the retro held while an issue is beneath (hold 2)

Today's rule (`retroHoldOf`, `holdRetro`, `Tree.lean:192-214` at `324e7d84`): a task that reaches its retro, or its
merge outside a retro, while an issue beneath it is still in the workflow, stands `held_for_children`, and the settle's
release pass holds it again while the issue is beneath. INFRA-3570 R29 ("an open child stops no unrelated parent task,
task acceptance or permitted merge") and R13 ("the retro ... holds neither the merge nor the close") delete it;
LEGION's decision of 2026-12-17 22:45Z.

`plant` is today's step with an issue beneath (`TreeToday.beneath`). `s0`: task `t`, implemented at `h1`, its pull
request open at `h1`, its next place its retro. The fact is that pull request's event: the copy enters the retro and
owes its start, so `t` runs (`control`); the plant holds `t` for its children, and no reason the spec names holds it
(`refutes`).
-/

namespace Workflow.Faults.HoldRetroChildren

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday

def plant : State → Event → State × List Effect := stepToday { beneath := ["LEG-2"] }

def t0 : Task :=
  { (default : Task) with id := "t", line := [implStep, retroStep], «at» := 1, state := TaskRunning }

def s0 : State :=
  { (default : State) with
    issue := "LEG-1", tree := "LEG-1", generation := 1, owner := "LEG-1/architect", pullRequest := openPull,
    tasks := [t0], runs := [implRun "t"], rows := [implRow "t"] }

theorem s0_contract : HoldContract s0 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- The control: from `s0`, which holds nothing, the copy's fact enters the retro and leaves no obsolete hold. -/
theorem control : NoObsoleteHold s0 ∧ NoObsoleteHold (fact1 step s0 (pullAt "t")) ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).state = TaskRunning ∧
    ((fact1 step s0 (pullAt "t")).tasks.getD 0 default).«at» = 2 := by
  decide +kernel

/-- The plant leaves `t` held for its children with no reason the spec names. -/
theorem fires : ((fact1 plant s0 (pullAt "t")).tasks.getD 0 default).state = TaskHeldForChildren ∧
    ¬ NoObsoleteHoldExcept (fact1 plant s0 (pullAt "t")) := by
  decide +kernel

theorem refutes : ¬ FactKeepsNoObsoleteHoldExcept plant :=
  refutes_of s0_contract (by decide) (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldRetroChildren.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldRetroChildren.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HoldRetroChildren
