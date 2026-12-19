import Cores.Workflow.Witnesses.SettleAgain

/-!
# StaleJoinUnrejoined: the settle's single pass, refuted by `settle_again_still`

`onePass` is the copy's settle of the attestations (`settleAttestations`) except at ProgressProof's `wB`
(`Witnesses.SettleAgain`), where it answers with one pass (`settlePass`), as the settle did before LEGION's rule of
2026-12-18 01:41Z. `t` is a tester that implements nothing and passed; `u`'s join was answered at the merged head `hj`.
The pass moves `u` to passed, so `t`'s join is ready and no longer current, but the pass read the rejoin rule before its
moves and leaves `t` passed, rejoined only by the next settle.

`refutes` reads `SettleAgainStill`: one more settle of `onePass`'s answer at `wB` rejoins `t`. `stale_differs` is the
control: the plant answers with a task the rule rejoins, where the copy's settle rejoins it.
-/

namespace Workflow.Faults.StaleJoinUnrejoined

open Workflow Workflow.SettleAttest Workflow.SettleFixpoint Workflow.Witnesses.SettleAgain

/-- The copy's settle, but one pass at `wB`. -/
def onePass (st : Stepping) : Stepping := if SameStepping st wB then settlePass wB else settleAttestations st

theorem plant_at : onePass wB = settlePass wB := by
  unfold onePass
  rw [if_pos ⟨rfl, rfl, rfl⟩]

/-- The control: the plant leaves `t` passed, its join ready and no longer current, where the copy rejoins it. -/
theorem stale_differs :
    onePass wB = settlePass wB ∧ ((settlePass wB).s.tasks.getD 2 default).state = TaskPassed ∧
    RejoinsIdle (settlePass wB).s ((settlePass wB).s.tasks.getD 2 default) ∧
    ((settleAttestations wB).s.tasks.getD 2 default).wait = WaitJoin :=
  ⟨plant_at, one_pass_leaves.2.2.2.1, one_pass_leaves.2.2.2.2.1, settle_leaves_nothing.2.2.1⟩

theorem facts :
    ¬ SameStepping (settlePass wB) wB ∧
      ((settleAttestations (settlePass wB)).s.tasks.getD 2 default).state = TaskRunning := by
  decide +kernel

/-- `settle_again_still` refuses the plant: one more settle of its answer at `wB` rejoins `t`. -/
theorem refutes : ¬ SettleAgainStill onePass := by
  intro h
  have e := h wB ids_distinct.2.1
  rw [plant_at] at e
  unfold onePass at e
  rw [if_neg facts.1] at e
  have := congrArg (fun x : Stepping => (x.s.tasks.getD 2 default).state) e
  try simp only at this
  rw [facts.2, stale_differs.2.1] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.StaleJoinUnrejoined.stale_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_differs
/-- info: 'Workflow.Faults.StaleJoinUnrejoined.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StaleJoinUnrejoined
