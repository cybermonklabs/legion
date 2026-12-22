import Cores.Workflow.SettlePasses

/-!
# Acceptance: a `Settle` that runs no attestation settle fails `settle_passes`

At `e6eeae09` `AttestationsSettled st A` held for `A = st` for every stepping, so `skipAttest`, a `Settle` that runs no
attestation settle at all, satisfied the shape `settle_passes` states for `settle`. `AttestationsSettled` now carries
the chain of the pass's steps (`SettleAttest.SettleChain`), which is the copy's settle (`chain_is_the_copy`). On the
attesting `soloCase` its one task waits for attestation at its last place, its row completed, so the rule moves it
past its last place and it waits for nothing; the later passes keep its wait. `skipAttest` leaves it waiting
(`skip_differs`, the control), so `skip_fails_settle_passes` states that it fails the statement. `soloCase` holds no
run of the task, so once it passed the settle's last pass returns it to its implementation step, as a passed task no
run of which stands in the current generation (LEGION's decision of 2026-12-17 06:33Z).
-/

namespace AccWf.SettleSkipsAttest

open Workflow SettleRules SettleKeeps SettlePasses SettleAttest

/-- `settle` without its first pass: no attestation settle. -/
def skipAttest (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := endOverRuns (releaseBlockingAttesters
    (returnLacking (joinCarried (releaseHeldRetro (endOverRuns st none))))) none
  (st.s, st.effects)

/-- On the attesting `soloCase` (one task waiting for its attestation, its row completed), the copy's `settle` moves
the task on (its `end_step`), and, as no run of it stands, returns it to its implementation step, running, its count of
returns raised, waiting for nothing (LEGION's decision of 2026-12-17 06:33Z); `skipAttest` leaves it waiting and emits
nothing. -/
theorem skip_differs :
    SettleFrame.soloCase.s.attests = true ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).state = TaskRunning ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).pass = 1 ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait = "" ∧
    (settle SettleFrame.soloCase.s 300).2.any (fun f => f.kind == EffectEndStep) = true ∧
    ((skipAttest SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (skipAttest SettleFrame.soloCase.s 300).2 = [] := by
  decide +kernel

theorem joinedTask_wait (t : Task) : (joinedTask t).wait = t.wait := by
  unfold joinedTask
  split <;> rfl

/-- `settle_passes`' statement, with `skipAttest` for `settle`, fails on `soloCase`. -/
theorem skip_fails_settle_passes :
    ¬ ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
<<<<<<< HEAD
      ∃ A B C D E F : Stepping,
        AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ AgentsReleased (returnLacking D) E ∧ RunsEnded none E F ∧
          skipAttest s t = (F.s, F.effects) := by
||||||| 78952305fa53
      ∃ A B C D : Stepping,
        AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ skipAttest s t = (D.s, D.effects) := by
=======
      ∃ R A B C D : Stepping,
        VerifyingReleased { s, effects := [], «at» := t } R ∧
        AttestationsSettled R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ skipAttest s t = (D.s, D.effects) := by
>>>>>>> origin/main
  intro h
<<<<<<< HEAD
  obtain ⟨A, B, C, D, E, F, hA, hB, hC, hD, hE, hF, hS⟩ :=
    h SettleFrame.soloCase.s 300 (by decide)
||||||| 78952305fa53
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h SettleFrame.soloCase.s 300 (by decide)
=======
  obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := h SettleFrame.soloCase.s 300 (by decide)
  rw [show R = releaseVerifying { s := SettleFrame.soloCase.s, effects := [], «at» := 300 } from hR0,
    releaseVerifying_of_none _ (by decide +kernel)] at hA
>>>>>>> origin/main
  obtain ⟨hK, -, -, -, hid, m, -, -, hr⟩ := hA
  have hAc : A = settleAttestations { s := SettleFrame.soloCase.s, effects := [], «at» := 300 } :=
    chain_is_the_copy (by decide) rfl rfl (hr rfl rfl).2
  have hAw : (A.s.tasks.getD 0 default).wait = "" := by
    rw [hAc]
    decide +kernel
  have hAs : (A.s.tasks.getD 0 default).state ≠ TaskHeldForChildren := by
    rw [hAc]
    decide +kernel
  have hAl : A.s.tasks.length = 1 := by
    have := congrArg List.length hid
    simp only [List.length_map] at this
    rw [this]
    rfl
  have hB' : B = _ := hB
  have hBt : B.s.tasks = A.s.tasks := by rw [hB']
  have hBo : B.s.outOfWorkflow = false := by rw [hB']; exact hK.2.2.2.2.2.1
  have hBl : B.s.lingers = false := by rw [hB']; exact hK.2.2.2.1
  have hBw : B.s.treeWaits = false := by rw [hB']; exact hK.2.2.2.2.2.2
  obtain ⟨-, -, hC2⟩ := hC
  obtain ⟨X', hX0, hXn, hXr⟩ := hC2 hBo hBl hBw
  have hBlen : B.s.tasks.length = 1 := by rw [hBt, hAl]
  rw [hBlen] at hXn
  have hR0 := hXr 0 (by rw [hBlen]; decide)
  have hnot : ¬ HeldAtRetro ((X' 0).s.tasks.getD 0 default) := by
    rw [hX0, hBt]; exact fun hh => hAs hh.2.1
  have hCB : C = B := by rw [← hXn, hR0.1 hnot, hX0]
  have hCl : C.s.lingers = false := by rw [hCB]; exact hBl
  have hDw : (D.s.tasks.getD 0 default).wait = "" := by
    rw [hD.2 hCl]
    show ((C.s.tasks.map joinedTask).getD 0 default).wait = ""
    rw [getD_map_task _ _ (by rw [hCB, hBlen]; decide), joinedTask_wait, hCB, hBt]
    exact hAw
  have hB0 : B = endOverRuns A none := hB.trans (runsEnded_endOverRuns A none).symm
  have hD0 : D = joinCarried C := (hD.2 hCl).trans ((joinedAgain_joinCarried C).2 hCl).symm
  have hDval : D = joinCarried (endOverRuns
      (settleAttestations { s := SettleFrame.soloCase.s, effects := [], «at» := 300 }) none) := by
    rw [hD0, hCB, hB0, hAc]
  have hNoRuns : (returnLacking D).s.openRuns = [] := by
    rw [hDval]
    decide +kernel
  have hE0 : E = returnLacking D := hE.eq_of_noOpenRuns hNoRuns
  have hF0 : F = endOverRuns E none := hF.trans (runsEnded_endOverRuns E none).symm
  have hFw : (F.s.tasks.getD 0 default).wait = (D.s.tasks.getD 0 default).wait := by
    rw [hF0, hE0, hDval]
    decide +kernel
  have hT := skip_differs.2.2.2.2.2.1
  rw [hS] at hT
  rw [hFw, hDw] at hT
  exact absurd hT (by decide)

/--
info: 'AccWf.SettleSkipsAttest.skip_fails_settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skip_fails_settle_passes

end AccWf.SettleSkipsAttest
