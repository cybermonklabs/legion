import Cores.Workflow.SettlePasses

/-!
# Acceptance: `settle_passes`' first pass is a permission shape the identity satisfies

`AttestationsSettled st A` (`SettlePasses.lean:67-77`) holds for `A = st` for every stepping: its last
conjunct's first disjunct leaves every task as it was, `m = []`, and nothing pins what an attesting plan's
settle must do. So `skipAttest`, a `Settle` that runs no attestation settle at all, satisfies the shape
`settle_passes` states for `settle` (the same shape `Faults/SettleReleaseFirst.lean` refutes for its fault).
On an attesting plan the copy's `settle` moves a task that waits for its attestation on; `skipAttest` does not.
-/

namespace AccWf.SettleSkipsAttest

open Workflow SettleRules SettleKeeps SettlePasses

/-- The identity is an attestation settle under `AttestationsSettled`, for every stepping, attesting or not. -/
theorem identity_settles (st : Stepping) : AttestationsSettled st st :=
  ⟨SettleKeeps.Kept.refl st, fun _ => rfl, rfl, rfl, rfl, [], by simp, fun _ => Or.inl rfl⟩

/-- `settle` without its first pass: no attestation settle. -/
def skipAttest (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := joinCarried (releaseHeldRetro (endOverRuns st none))
  (st.s, st.effects)

/-- `settle_passes`' statement, with `skipAttest` for `settle`, holds. -/
theorem skip_satisfies_settle_passes (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ A B C D : Stepping,
      AttestationsSettled { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ skipAttest s t = (D.s, D.effects) := by
  have hR := runsEnded_endOverRuns { s, effects := [], «at» := t } none
  have hNB : ((endOverRuns { s, effects := [], «at» := t } none).s.tasks.map (·.id)).Nodup := by
    rw [hR]
    exact hN
  exact ⟨_, _, _, _, identity_settles _, hR, heldReleased_releaseHeldRetro _ hNB, joinedAgain_joinCarried _, rfl⟩

/-- `skipAttest` is a wrong step: on the attesting `soloCase` (one task waiting for its attestation), the copy's
`settle` moves the task on (passed, with its `end_step`), and `skipAttest` leaves it waiting and emits nothing. -/
theorem skip_differs :
    SettleFrame.soloCase.s.attests = true ∧
    ((settle SettleFrame.soloCase.s 300).1.tasks.getD 0 default).state = TaskPassed ∧
    (settle SettleFrame.soloCase.s 300).2.any (fun f => f.kind == EffectEndStep) = true ∧
    ((skipAttest SettleFrame.soloCase.s 300).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (skipAttest SettleFrame.soloCase.s 300).2 = [] := by
  decide +kernel

#print axioms identity_settles
#print axioms skip_satisfies_settle_passes
#print axioms skip_differs

end AccWf.SettleSkipsAttest
