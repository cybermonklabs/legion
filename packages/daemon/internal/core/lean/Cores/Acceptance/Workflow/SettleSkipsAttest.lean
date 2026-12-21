import Cores.Workflow.SettlePasses

/-!
# Acceptance: a `Settle` that runs no attestation settle fails `settle_passes`

At `e6eeae09` `AttestationsSettled st A` held for `A = st` for every stepping, so `skipAttest`, a `Settle` that runs no
attestation settle at all, satisfied the shape `settle_passes` states for `settle`. `AttestationsSettled` now carries
the chain of the pass's steps (`SettleAttest.SettleChain`), which is the copy's pass (`chain_is_the_copy`), and the
settle repeats its pass until a pass changes nothing (`AttestationsRepeated`, which is the copy's settle,
`AttestationsRepeated.is_the_copy`). On the attesting `soloCase` its one task waits for attestation at its last place,
its row completed, so the rule moves it past its last place and it waits for nothing; its row holds no commit, so it
passed at no commit and the next pass finishes it with no read of its head (`finishPass`): it is done, and the later
passes keep it. `skipAttest` leaves it waiting (`skip_differs`, the control), so `skip_fails_settle_passes` states that
it fails the statement. The statement is `settle_passes`' six passes word for word: every pass after the first is fixed
by its input, so a `Settle` that meets it is the copy's.
-/

namespace AccWf.SettleSkipsAttest

open Workflow SettleRules SettleKeeps SettlePasses SettleAttest

/-- `settle` without its first pass: no attestation settle. -/
def skipAttest (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := settleMergeFinishes (returnLacking (joinCarried (releaseHeldRetro (endOverRuns st none))))
  (st.s, st.effects)

/-- On the attesting `soloCase` (one task waiting for its attestation, its row completed at no commit), the copy's
`settle` moves the task on (its `end_step`) and, as it passed at no commit, finishes it: done, waiting for nothing;
`skipAttest` leaves it waiting and emits nothing. -/
theorem skip_differs :
    SettleFrame.soloCase.s.attests = true ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).state = TaskDone ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait = "" ∧
    (settle SettleFrame.soloCase.s 300).2.any (fun f => f.kind == EffectEndStep) = true ∧
    ((skipAttest SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (skipAttest SettleFrame.soloCase.s 300).2 = [] := by
  decide +kernel

theorem joinedTask_wait (t : Task) : (joinedTask t).wait = t.wait := by
  unfold joinedTask
  split <;> rfl

/-- `settle_passes`' statement, with `skipAttest` for `settle`, fails on `soloCase`: its passes fix the `Settle` as
the copy's, which leaves the task waiting for nothing. -/
theorem skip_fails_settle_passes :
    ¬ ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
      ∃ R A B C D E : Stepping,
        VerifyingReleased { s, effects := [], «at» := t } R ∧
        AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ MergesFinished (returnLacking D) E ∧ skipAttest s t = (E.s, E.effects) := by
  intro h
  obtain ⟨R, A, B, C, D, E, hR0, hA, hB, hC, hD, hE, hS⟩ := h SettleFrame.soloCase.s 300 (by decide)
  rw [show R = releaseVerifying { s := SettleFrame.soloCase.s, effects := [], «at» := 300 } from hR0,
    releaseVerifying_of_none _ (by decide +kernel)] at hA
  have hK := hA.kept
  have hid := hA.ids
  have hAc : A = settleAttestations { s := SettleFrame.soloCase.s, effects := [], «at» := 300 } :=
    hA.is_the_copy (by decide)
  have hAs : (A.s.tasks.getD 0 default).state ≠ TaskHeldForChildren := by
    rw [hAc]
    decide +kernel
  have hAl : A.s.tasks.length = 1 := by
    have := congrArg List.length hid
    simp only [List.length_map] at this
    rw [this]
    rfl
  have hB' : B = _ := hB
  have hBe : B = endOverRuns A none :=
    hB'.trans (show endOverRuns A none = _ from runsEnded_endOverRuns A none).symm
  have hBt : B.s.tasks = A.s.tasks := by rw [hB']
  have hBl : B.s.lingers = false := by rw [hB']; exact hK.2.2.2.1
  have hBlen : B.s.tasks.length = 1 := by rw [hBt, hAl]
  have hn : ∀ k, k < B.s.tasks.length → ¬ HeldAtRetro (B.s.tasks.getD k default) := by
    intro k hk
    have hk0 : k = 0 := by omega
    subst hk0
    rw [hBt]
    exact fun hh => hAs hh.2.1
  have hCB : C = B := later_same hC hn
  have hNB : (B.s.tasks.map (·.id)).Nodup := by
    rw [hBt, hid]
    decide
  have hRB : releaseHeldRetro B = B := later_same (heldReleased_releaseHeldRetro B hNB) hn
  have hCl : C.s.lingers = false := by rw [hCB]; exact hBl
  have hDD : D = joinCarried C := (hD.2 hCl).trans ((joinedAgain_joinCarried C).2 hCl).symm
  have hDc : D = joinCarried (releaseHeldRetro (endOverRuns
      (settleAttestations { s := SettleFrame.soloCase.s, effects := [], «at» := 300 }) none)) := by
    rw [hDD, hCB, ← hRB, hBe, hAc]
  have hE' : E = settleMergeFinishes (returnLacking D) :=
    mergesFinished_unique hE (mergesFinished_settleMergeFinishes _)
  have hfin : (skipAttest SettleFrame.soloCase.s 300).1 = (settle SettleFrame.soloCase.s 300).1 := by
    rw [hS, hE', hDc]
    show _ = (settleMergeFinishes (returnLacking (joinCarried (releaseHeldRetro (endOverRuns
      (settleAttestations (releaseVerifying { s := SettleFrame.soloCase.s, effects := [], «at» := 300 })) none))))).s
    rw [releaseVerifying_of_none _ (by decide +kernel)]
  have hT := skip_differs.2.2.2.2.1
  rw [hfin, skip_differs.2.2.1] at hT
  exact absurd hT (by decide)

/--
info: 'AccWf.SettleSkipsAttest.skip_fails_settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skip_fails_settle_passes

end AccWf.SettleSkipsAttest
