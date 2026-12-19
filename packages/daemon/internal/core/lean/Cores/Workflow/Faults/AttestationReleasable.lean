import Cores.Workflow.Witnesses.SettleAgain

/-!
# AttestationReleasable: the settle's single pass, refuted by `settle_again_still`

`onePass` is the copy's settle of the attestations (`settleAttestations`) except at `wCs` (`Witnesses.SettleAgain`:
ProgressProof's `wC` with `u` passing `w`, so the waiting rejoin spares it since LEGION's decision of 2026-12-19
02:28:59Z), where it answers with one pass (`settlePass`), as the settle did before LEGION's rule of 2026-12-18 01:41Z.
`t` is a tester that implements nothing, waits for its attestation, and failed its own test. Before the pass `t`'s join
is not ready (`u` waits); the pass moves `u` to passed, so `t`'s join is ready and its work stands and failed, but the
pass read `t` before its moves and leaves it waiting, released (rejoined) only by the next settle.

`refutes` reads `SettleAgainStill`: one more settle of `onePass`'s answer at `wCs` rejoins `t`. `releasable_differs` is
the control: the plant answers with a wait the rule releases, where the copy's settle rejoins it.
-/

namespace Workflow.Faults.AttestationReleasable

open Workflow Workflow.SettleAttest Workflow.SettleFixpoint Workflow.Witnesses.SettleAgain

/-- The copy's settle, but one pass at `wCs`. -/
def onePass (st : Stepping) : Stepping := if SameStepping st wCs then settlePass wCs else settleAttestations st

theorem plant_at : onePass wCs = settlePass wCs := by
  unfold onePass
  rw [if_pos ⟨rfl, rfl, rfl⟩]

/-- The control: the plant leaves `t` waiting for its attestation, its work standing and failed, where the copy
rejoins it. -/
theorem releasable_differs :
    onePass wCs = settlePass wCs ∧ ((settlePass wCs).s.tasks.getD 2 default).wait = WaitAttestation ∧
    RejoinsWaiting (settlePass wCs).s ((settlePass wCs).s.tasks.getD 2 default) ∧
    ((settleAttestations wCs).s.tasks.getD 2 default).wait = WaitJoin :=
  ⟨plant_at, one_pass_leaves_spared.2.2.2.2.2.2.1, one_pass_leaves_spared.2.2.2.2.2.2.2.1,
    settle_leaves_nothing_spared.2.2.2.2.1⟩

theorem facts :
    ¬ SameStepping (settlePass wCs) wCs ∧
      ((settleAttestations (settlePass wCs)).s.tasks.getD 2 default).wait = WaitJoin := by
  decide +kernel

/-- `settle_again_still` refuses the plant: one more settle of its answer at `wCs` rejoins `t`. -/
theorem refutes : ¬ SettleAgainStill onePass := by
  intro h
  have e := h wCs ids_distinct_spared.2.2
  rw [plant_at] at e
  unfold onePass at e
  rw [if_neg facts.1] at e
  have := congrArg (fun x : Stepping => (x.s.tasks.getD 2 default).wait) e
  try simp only at this
  rw [facts.2, releasable_differs.2.1] at this
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.AttestationReleasable.releasable_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms releasable_differs
/-- info: 'Workflow.Faults.AttestationReleasable.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.AttestationReleasable
