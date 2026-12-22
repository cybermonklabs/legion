import Cores.Workflow.SettlePasses

/-!
# SettleReleaseFirst: a `Settle` that releases the held retro before it ends the runs that are over

doc.go's `Settle` ends the open runs that are over before it releases a task held for its children at its retro.
This copy of `settle` runs the release first. In `settleState` task `a` is held at its retro, so the run of its retro
place is over and the rule ends it; released first, `a` stands in that step and the run stays open. `settle_passes`
refutes it.
-/

namespace Workflow.Faults.SettleReleaseFirst

open Workflow SettleRules SettleKeeps SettlePasses

/-- `settle` with the release before the run end. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
<<<<<<< HEAD
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := endOverRuns (releaseBlockingAttesters
    (returnLacking (joinCarried (endOverRuns (releaseHeldRetro (settleAttestations st)) none)))) none
||||||| 78952305fa53
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := joinCarried (endOverRuns (releaseHeldRetro (settleAttestations st)) none)
=======
  let st : Stepping := releaseVerifying { s, effects := [], «at» := at_ }
  let st := joinCarried (endOverRuns (releaseHeldRetro (settleAttestations st)) none)
>>>>>>> origin/main
  (st.s, st.effects)

/-- Every `Settle` the passes give, in the rule's order, of `settleState` writes the stopped `end_step` of `a`'s
retro run; the fault writes none. -/
theorem refutes :
    ¬ ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
<<<<<<< HEAD
      ∃ A B C D E F : Stepping,
        AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ AgentsReleased (returnLacking D) E ∧ RunsEnded none E F ∧ settle s t = (F.s, F.effects) := by
||||||| 78952305fa53
      ∃ A B C D : Stepping,
        AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ settle s t = (D.s, D.effects) := by
=======
      ∃ R A B C D : Stepping,
        VerifyingReleased { s, effects := [], «at» := t } R ∧
        AttestationsSettled R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ settle s t = (D.s, D.effects) := by
>>>>>>> origin/main
  intro h
<<<<<<< HEAD
  obtain ⟨A, B, C, D, E, F, hA, hB, hC, hD, hE, hF, hS⟩ := h settleState 300 (by decide)
||||||| 78952305fa53
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h settleState 300 (by decide)
=======
  obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := h settleState 300 (by decide)
  rw [show R = releaseVerifying { s := settleState, effects := [], «at» := 300 } from hR0,
    releaseVerifying_of_none _ (by decide +kernel)] at hA
>>>>>>> origin/main
  have hA0 := hA.2.1 (Or.inl rfl)
  subst hA0
  have hB0 : B = endOverRuns { s := settleState, effects := [], «at» := 300 } none :=
    hB.trans (runsEnded_endOverRuns _ none).symm
  subst B
  have hC0 : C = releaseHeldRetro (endOverRuns { s := settleState, effects := [], «at» := 300 } none) :=
    HeldReleased.unique hC (heldReleased_releaseHeldRetro _ (by decide +kernel))
  subst C
  have hD0 : D = joinCarried
      (releaseHeldRetro (endOverRuns { s := settleState, effects := [], «at» := 300 } none)) := by
    have hc := joinedAgain_joinCarried
      (releaseHeldRetro (endOverRuns { s := settleState, effects := [], «at» := 300 } none))
    cases hl : (releaseHeldRetro (endOverRuns { s := settleState, effects := [], «at» := 300 } none)).s.lingers
    · exact (hD.2 hl).trans (hc.2 hl).symm
    · exact (hD.1 hl).trans (hc.1 hl).symm
  subst D
  have hnot :
      (joinCarried (releaseHeldRetro (endOverRuns { s := settleState, effects := [], «at» := 300 } none))).s.attests =
        false := by decide +kernel
  rw [returnLacking_not_attests hnot] at hE
  have hE0 := hE.eq_of_not_attests hnot
  subst E
  have hF0 : F = endOverRuns
      (joinCarried (releaseHeldRetro (endOverRuns { s := settleState, effects := [], «at» := 300 } none))) none :=
    hF.trans (runsEnded_endOverRuns _ none).symm
  have hbad : (settle settleState 300).2.any (fun e => e.kind == EffectEndStep) = false := by decide +kernel
  rw [hS] at hbad
  change F.effects.any (fun e => e.kind == EffectEndStep) = false at hbad
  rw [hF0] at hbad
  have hgood :
      (endOverRuns (joinCarried (releaseHeldRetro
        (endOverRuns { s := settleState, effects := [], «at» := 300 } none))) none).effects.any
          (fun e => e.kind == EffectEndStep) = true := by decide +kernel
  rw [hgood] at hbad
  contradiction

/-- info: 'Workflow.Faults.SettleReleaseFirst.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.SettleReleaseFirst
