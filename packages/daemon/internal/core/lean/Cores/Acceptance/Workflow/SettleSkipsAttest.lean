import Cores.Workflow.SettlePasses

/-!
# Acceptance: a `Settle` that runs no attestation settle fails `settle_passes`

At `e6eeae09` `AttestationsSettled st A` held for `A = st` for every stepping, so `skipAttest`, a `Settle` that runs no
attestation settle at all, satisfied the shape `settle_passes` states for `settle`. `AttestationsSettled` now carries
the chain of the pass's steps (`SettleAttest.SettleChain`), in which a task that moves on by the rule leaves its place
(`MovesFrom`). On the attesting `soloCase` its one task waits for attestation at its last place, its row completed, so
the rule moves it past its last place and it waits for nothing; the later passes keep its wait. `skipAttest` leaves
it waiting (`skip_differs`, the control), so `skip_fails_settle_passes` states that it fails the statement.
-/

namespace AccWf.SettleSkipsAttest

open Workflow SettleRules SettleKeeps SettlePasses SettleAttest

/-- `settle` without its first pass: no attestation settle. -/
def skipAttest (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := joinCarried (releaseHeldRetro (endOverRuns st none))
  (st.s, st.effects)

/-- On the attesting `soloCase` (one task waiting for its attestation, its row completed), the copy's `settle` moves
the task on (passed, with its `end_step`), and `skipAttest` leaves it waiting and emits nothing. -/
theorem skip_differs :
    SettleFrame.soloCase.s.attests = true ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).state = TaskPassed ∧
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
      ∃ A B C D : Stepping,
        AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ skipAttest s t = (D.s, D.effects) := by
  intro h
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h SettleFrame.soloCase.s 300 (by decide)
  obtain ⟨hK, -, -, -, hid, m, -, -, hr⟩ := hA
  obtain ⟨X, -, hAF, ht, hend, hs, -⟩ := (hr rfl rfl).2
  have hlen : (finishedTasks SettleFrame.soloCase.s).length = 1 := by decide +kernel
  rw [hlen] at hend hs
  have h0 := hs 0 (by decide)
  unfold SettleStep at h0
  dsimp only at h0
  have hm := h0.2.1 (by decide +kernel)
  unfold MovedStep at hm
  dsimp only at hm
  obtain ⟨B0, hB0F, hB0, hMF⟩ := hm.1 (Or.inl (by decide +kernel))
  have hk : 0 < B0.s.tasks.length := by rw [length_of_frame hB0F, length_of_frame hAF]; decide
  have hAw : (A.s.tasks.getD 0 default).wait = "" := by
    rw [← hend]; exact (movesFrom_task hMF hB0 hk).1 (by decide +kernel)
  have hAs : (A.s.tasks.getD 0 default).state ≠ TaskHeldForChildren := by
    rw [← hend]
    rcases movesFrom_last_state hMF hB0 hk (by decide +kernel) with h | h <;> rw [h] <;> decide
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
  have hT := skip_differs.2.2.2.1
  rw [hS] at hT
  rw [hDw] at hT
  exact absurd hT (by decide)

/--
info: 'AccWf.SettleSkipsAttest.skip_fails_settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skip_fails_settle_passes

end AccWf.SettleSkipsAttest
