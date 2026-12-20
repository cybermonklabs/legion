import Cores.Workflow.LackingRules

/-!
# LackingWaits: a passed task whose own head's read lacks an input, left neither done nor returned

Before LEGION's decision of 2026-12-16 22:36Z the settle had no return pass: a passed task whose own head's read lacks
an input was not made done (its read lacks the input) and not returned, and the read of the same head cannot change, so
it waited forever. `waitsPass` is that settle's last pass: none (the identity). On #9982's state with `c`'s pull request
open (`lackingCase`: `c` passed at `head-c`, the read of `head-c` lacking `a`), it leaves `c` passed.

`refutes` reads `ReturnsLacking`; `control`: the copy's pass returns `c` to its implementation step, running, its count
of returns raised; the plant leaves `c` passed, neither done nor returned.
-/

namespace Workflow.Faults.LackingWaits

open Workflow Workflow.LackingRules Workflow.Rows Workflow.Witnesses.OwnHeadRead

/-- The settle with no return pass: its last pass changes nothing. -/
def waitsPass (st : Stepping) : Stepping := st

/-- #9982's state with `c`'s pull request open, the read of `head-c` lacking `a`. -/
def lackingCase : Stepping := { s := withC lacking PullRequestOpen, effects := [], «at» := 100 }

theorem lackingCase_contract : Contract lackingCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: the pass returns `c`, which the copy's pass returns to its implementation step, running and its count
of returns raised; the plant leaves `c` passed. -/
theorem control :
    returnsLacking lackingCase.s (lackingCase.s.tasks.getD 1 default) = true ∧
    ((returnLacking lackingCase).s.tasks.getD 1 default).state = TaskRunning ∧
    ((returnLacking lackingCase).s.tasks.getD 1 default).pass = 1 ∧
    ((waitsPass lackingCase).s.tasks.getD 1 default).state = TaskPassed ∧
    ((waitsPass lackingCase).s.tasks.getD 1 default).pass = 0 := by
  decide +kernel

/-- `returnLacking_returns` refuses the plant: `c` is in the return's case and the plant leaves its count of returns as
it was. -/
theorem refutes : ¬ ReturnsLacking waitsPass := by
  intro h
  obtain ⟨hr, -, -, -, hp⟩ := control
  obtain ⟨hk, -, -⟩ := (h lackingCase lackingCase_contract (by decide +kernel) 1 (by decide) hr).1 (by decide +kernel)
  have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hk
  simp only [key] at this
  rw [hp] at this
  exact absurd this (by decide +kernel)

/-- info: 'Workflow.Faults.LackingWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LackingWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.LackingWaits
