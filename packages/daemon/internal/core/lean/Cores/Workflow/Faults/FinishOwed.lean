import Cores.Workflow.Witnesses.SettleAgain

/-!
# FinishOwed: the settle's single pass, refuted by `settle_again_still`

`onePass` is the copy's settle of the attestations (`settleAttestations`) except at `wAs` (`Witnesses.SettleAgain`:
ProgressProof's `wA` with `u` passing `w`, so the waiting rejoin spares it since LEGION's decision of 2026-12-19
02:28:59Z), where it answers with one pass (`settlePass`), as the settle did before LEGION's rule of 2026-12-18 01:41Z.
That pass moves `u` to passed, so `t`, which implements and passed, has its attestation complete; the pass finished
before its moves and leaves `t` passed, made done only by the next settle (HoldsRemoval's `wHold` is the same shape:
`Witnesses.SettleAgain.one_pass_leaves`).

`refutes` reads `SettleAgainStill`: one more settle of `onePass`'s answer at `wAs` makes `t` done. `owed_differs` is the
control: the plant answers with a task passed whose attestation is complete, where the copy's settle makes it done.
-/

namespace Workflow.Faults.FinishOwed

open Workflow Workflow.SettleAttest Workflow.SettleFixpoint Workflow.Witnesses.SettleAgain

/-- The copy's settle, but one pass at `wAs`. -/
def onePass (st : Stepping) : Stepping := if SameStepping st wAs then settlePass wAs else settleAttestations st

theorem plant_at : onePass wAs = settlePass wAs := by
  unfold onePass
  rw [if_pos ⟨rfl, rfl, rfl⟩]

/-- The control: the plant leaves `t` passed with its attestation complete, where the copy makes it done. -/
theorem owed_differs :
    onePass wAs = settlePass wAs ∧ ((settlePass wAs).s.tasks.getD 2 default).state = TaskPassed ∧
    AttestationComplete (settlePass wAs).s ((settlePass wAs).s.tasks.getD 2 default) ∧
    ((settleAttestations wAs).s.tasks.getD 2 default).state = TaskDone :=
  ⟨plant_at, one_pass_leaves_spared.1, one_pass_leaves_spared.2.1, settle_leaves_nothing_spared.1⟩

theorem facts :
    ¬ SameStepping (settlePass wAs) wAs ∧
      ((settleAttestations (settlePass wAs)).s.tasks.getD 2 default).state = TaskDone := by
  decide +kernel

/-- `settle_again_still` refuses the plant: one more settle of its answer at `wAs` makes `t` done. -/
theorem refutes : ¬ SettleAgainStill onePass := by
  intro h
  have e := h wAs ids_distinct_spared.1
  rw [plant_at] at e
  unfold onePass at e
  rw [if_neg facts.1] at e
  have := congrArg (fun x : Stepping => (x.s.tasks.getD 2 default).state) e
  try simp only at this
  rw [facts.2, owed_differs.2.1] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.FinishOwed.owed_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_differs
/-- info: 'Workflow.Faults.FinishOwed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.FinishOwed
