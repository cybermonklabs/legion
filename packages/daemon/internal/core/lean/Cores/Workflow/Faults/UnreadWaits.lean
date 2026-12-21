import Cores.Workflow.UnreadRules
import Cores.Workflow.Witnesses.UnreadReturn

/-!
# UnreadWaits: a passed task the settle cannot read, left neither done nor returned

Before LEGION's decision of 2026-12-17 06:33Z the settle's return pass returned only a task whose own head's read lacks
an input (`UnreadRules.lackingPass`, the copy's pass at 953bf344). A passed task no run of which stands at its place in
the current generation, as a re-admission that carries the plan leaves it, is never read (`queueAttestationRead` names
the read by that run's entry), so it was not done, not returned, and the `Settle` left the state as it was: it waited
forever. On `carriedCase` (#9982's `c`, passed at `head-c` with its pull request open, no read of `head-c`, no run of
`c`) the plant leaves `c` passed.

`refutes` reads `ReturnsIn UnreadCase` (`unread_returns`); `control`: `c` is in the decided case, the copy's pass returns it to its implementation
step, running, its count of returns raised, and the plant leaves it passed, its count of returns as it was.
-/

namespace Workflow.Faults.UnreadWaits

open Workflow Workflow.UnreadRules Workflow.LackingRules Workflow.Rows Workflow.Witnesses.UnreadReturn

/-- #9982's state carried into a generation that holds no run of `c`, `c`'s pull request open. -/
def carriedCase : Stepping := { s := noRun PullRequestOpen, effects := [], «at» := 100 }

theorem carriedCase_contract : Contract carriedCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: `c` is in the decided case; the copy's pass returns it, running and its count of returns raised; the
plant leaves it passed, its count of returns as it was, and changes nothing. -/
theorem control :
    UnreadCase carriedCase.s (carriedCase.s.tasks.getD 1 default) ∧
    ((returnLacking carriedCase).s.tasks.getD 1 default).state = TaskRunning ∧
    ((returnLacking carriedCase).s.tasks.getD 1 default).pass = 1 ∧
    (lackingPass carriedCase).s = carriedCase.s ∧ (lackingPass carriedCase).effects = [] ∧
    ((lackingPass carriedCase).s.tasks.getD 1 default).state = TaskPassed ∧
    ((lackingPass carriedCase).s.tasks.getD 1 default).pass = 0 := by
  decide +kernel

/-- `unread_returns` refuses the plant: `c` is in the decided case and the plant leaves its count of returns as it
was. -/
theorem refutes : ¬ ReturnsIn UnreadCase lackingPass := by
  intro h
  obtain ⟨hu, -, -, -, -, -, hp⟩ := control
  obtain ⟨hk, -, -⟩ := h carriedCase carriedCase_contract 1 (by decide) hu
  have := congrArg (fun k : String × Int64 × Int64 × List LineStep => k.2.2.1) hk
  simp only [key] at this
  rw [hp] at this
  exact absurd this (by decide +kernel)

/-- info: 'Workflow.Faults.UnreadWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.UnreadWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.UnreadWaits
