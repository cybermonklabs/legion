import Cores.Workflow.SettlePasses

/-!
# Acceptance: a `Settle` that runs no attestation settle fails `settle_passes`

At `e6eeae09` `AttestationsSettled st A` held for `A = st` for every stepping, so `skipAttest`, a `Settle` that runs no
attestation settle at all, satisfied the shape `settle_passes` states for `settle`. `AttestationsSettled` now carries
the chain of the pass's steps (`SettleAttest.SettleChain`), which is the copy's pass (`chain_is_the_copy`), and
`settle_passes` reads the settle as that pass repeated until a pass changes nothing (`AttestationsRepeated`, LEGION's
decision of 2026-12-18 01:41Z), which is the copy's settle (`AttestationsRepeated.is_the_copy`). On the
attesting `soloCase` its one task waits for attestation at its last place, its row completed, so the rule moves it
past its last place and it waits for nothing; the later passes keep its wait. `skipAttest` leaves it waiting
(`skip_differs`, the control), so `skip_fails_settle_passes` states that it fails the statement. `soloCase` holds no
run of the task, so once it passed the settle's last pass returns it to its implementation step, as a passed task no
run of which stands in the current generation (LEGION's decision of 2026-12-17 06:33Z). The statement has no release
pass since LEGION's decision of 2026-12-17 22:45Z removed the release of a task held for its children.
-/

namespace AccWf.SettleSkipsAttest

open Workflow SettleRules SettleKeeps SettlePasses SettleAttest

/-- `settle` without its first pass: no attestation settle. -/
def skipAttest (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := joinCarried (endOverRuns st none)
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

/-- `settle_passes`' statement, with `skipAttest` for `settle`, fails on `soloCase`. Restated to LEGION's decision of
2026-12-17 22:45Z: no release pass stands between the run end and the joins. Restated for INFRA-6532 on 2026-12-18:
the first pass is the repeated settle (`AttestationsRepeated`), as `settle_passes` now states it. -/
theorem skip_fails_settle_passes :
    ¬ ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
      ∃ A B C : Stepping,
        AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧
          JoinedAgain B C ∧ skipAttest s t = (C.s, C.effects) := by
  intro h
  obtain ⟨A, B, C, hA, hB, hC, hS⟩ := h SettleFrame.soloCase.s 300 (by decide)
  have hid := hA.ids
  have hAc : A = settleAttestations { s := SettleFrame.soloCase.s, effects := [], «at» := 300 } :=
    hA.is_the_copy (by decide)
  have hAw : (A.s.tasks.getD 0 default).wait = "" := by
    rw [hAc]
    decide +kernel
  have hAl : A.s.tasks.length = 1 := by
    have := congrArg List.length hid
    simp only [List.length_map] at this
    rw [this]
    rfl
  have hB' : B = _ := hB
  have hBt : B.s.tasks = A.s.tasks := by rw [hB']
  have hBlen : B.s.tasks.length = 1 := by rw [hBt, hAl]
  have hDw : (C.s.tasks.getD 0 default).wait = "" := by
    rw [hC]
    show ((B.s.tasks.map joinedTask).getD 0 default).wait = ""
    rw [getD_map_task _ _ (by rw [hBlen]; decide), joinedTask_wait, hBt]
    exact hAw
  have hT := skip_differs.2.2.2.2.2.1
  rw [hS] at hT
  rw [hDw] at hT
  exact absurd hT (by decide)

/--
info: 'AccWf.SettleSkipsAttest.skip_fails_settle_passes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skip_fails_settle_passes

end AccWf.SettleSkipsAttest
