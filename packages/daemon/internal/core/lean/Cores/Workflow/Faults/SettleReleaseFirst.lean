import Cores.Workflow.SettlePasses

/-!
# SettleReleaseFirst: a `Settle` that releases the held retro before it ends the runs that are over

doc.go's `Settle` ends the open runs that are over before it releases a task held for its children at its retro.
This copy of `settle` runs the release first, and is the copy's `settle` in every other pass. In `settleState` task `a`
is held at its retro, so the run of its retro place is over and the rule ends it; released first, `a` stands in that
step and the run stays open. `settle_passes` refutes it.
-/

namespace Workflow.Faults.SettleReleaseFirst

open Workflow SettleRules SettleKeeps SettlePasses

/-- `settle` with the release before the run end. -/
def settle (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := releaseVerifying { s, effects := [], «at» := at_ }
  let st := returnLacking (joinCarried (endOverRuns (releaseHeldRetro (settleAttestations st)) none))
  (st.s, st.effects)

theorem joinedAgain_prefix {C D : Stepping} (h : JoinedAgain C D) : ∃ l, D.effects = C.effects ++ l := by
  cases hl : C.s.lingers
  · rw [h.2 hl]; exact ⟨_, rfl⟩
  · rw [h.1 hl]; exact ⟨[], by simp⟩

theorem joinedAgain_attests {C D : Stepping} (h : JoinedAgain C D) : D.s.attests = C.s.attests := by
  cases hl : C.s.lingers
  · rw [h.2 hl]
  · rw [h.1 hl]

/-- Every `Settle` the passes of `settle_passes` give, in the rule's order, of `settleState` writes the stopped
`end_step` of `a`'s retro run: the release of the waits for a verifying leaves `settleState`, where no task waits for
one, the attestation settle leaves it too, as its plan does not attest and no task stands signed off, and the return
pass leaves what the carried joins left, as the plan does not attest. The fault writes none. -/
theorem refutes :
    ¬ ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
      ∃ R A B C D : Stepping,
        VerifyingReleased { s, effects := [], «at» := t } R ∧
        AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
          JoinedAgain C D ∧ settle s t = ((returnLacking D).s, (returnLacking D).effects) := by
  intro h
  obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := h settleState 300 (by decide)
  rw [show R = releaseVerifying { s := settleState, effects := [], «at» := 300 } from hR0,
    releaseVerifying_of_none _ (by decide +kernel)] at hA
  have hA0 := hA.idle (Or.inr ⟨rfl, rfl, by decide +kernel⟩)
  rw [verifyUnmerged_of_guard_false _ (by decide +kernel)] at hA0
  subst hA0
  have hDa : D.s.attests = false := by
    rw [joinedAgain_attests hD, hC.attests, hB]
    all_goals rfl
  rw [returnLacking_not_attests hDa] at hS
  have hE : (runEnds settleState [] none).1.any (fun e => e.kind == EffectEndStep) = true := by decide +kernel
  have hF : (settle settleState 300).2.any (fun e => e.kind == EffectEndStep) = false := by decide +kernel
  obtain ⟨e, he, hk⟩ := List.any_eq_true.mp hE
  have heB : e ∈ B.effects := by rw [hB]; simpa using he
  obtain ⟨l, hl⟩ := hC.prefix
  have heC : unId e ∈ C.effects.map unId := by rw [hl]; exact List.mem_append_left _ (List.mem_map_of_mem heB)
  obtain ⟨e', he', hu⟩ := List.mem_map.mp heC
  obtain ⟨m, hm⟩ := joinedAgain_prefix hD
  have hk' : e'.kind = EffectEndStep := by
    have := congrArg Effect.kind hu
    simp only [unId] at this
    rw [this]; simpa using hk
  rw [hS] at hF
  have := List.any_eq_false.mp hF e' (by rw [hm]; exact List.mem_append_left _ he')
  simp [hk'] at this

/-- info: 'Workflow.Faults.SettleReleaseFirst.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.SettleReleaseFirst
