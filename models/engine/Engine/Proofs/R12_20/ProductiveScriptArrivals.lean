import Engine.Proofs.R12_20.ProductiveScript

/-! # R12 row 20, `productiveHolder`: matched and causal arrivals

The two tapes of `ProductiveScript` differ only at the Original's response
inputs. The mutant never has a durable child-duty reply and never owes the
child duty in the holder cycle, so neither input is available to it. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet
open Engine.V7.Contracts.FairContinuation

local macro "script_prefix_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | later)

/-! ## Where the tapes differ -/

theorem scriptSharedEarly {n : Nat} (early : n < 42) : scriptOnly n = false := by
  rw [scriptOnly, ite_eq_left (show n < 44 by omega)]
  cases equal : n == 42
  · rfl
  · simp at equal
    omega

theorem scriptAgree {n : Nat} (solo : scriptOnly n = false) :
    (productiveTape false).at n = (productiveTape true).at n := by
  simp [productiveTape, scriptTakes, solo]

theorem scriptMutantNone {n : Nat} (solo : scriptOnly n = true) : (productiveTape true).at n = none := by
  simp [productiveTape, scriptTakes, solo]

theorem scriptOriginalAt {n : Nat} (solo : scriptOnly n = true) :
    (n = 42 ∧ (productiveTape false).at n = some (.senderAccepted parentDutyRef)) ∨
      (44 ≤ n ∧ (productiveTape false).at n = some (.dutyTaken (.parent duty) 3)) := by
  by_cases early : n < 44
  · rw [scriptOnly, ite_eq_left early] at solo
    have fixed : n = 42 := by simpa using solo
    subst fixed
    exact Or.inl ⟨rfl, rfl⟩
  · rw [scriptOnly, ite_eq_right early] at solo
    have phase : (n - 44) % 10 = 4 := by simpa using solo
    refine Or.inr ⟨by omega, ?_⟩
    rw [productiveTape, atSampleScript, scriptEntries, ite_eq_right early, phase]
    rfl

#print axioms scriptSharedEarly
#print axioms scriptAgree
#print axioms scriptMutantNone
#print axioms scriptOriginalAt

/-! ## The mutant has neither response available -/

set_option maxHeartbeats 4000000 in
/-- The mutant has no durable child-duty reply up to sample `42`. -/
theorem mutantNoDutyReply (m : OpaqueMerge.State) (k : Nat) (early : k ≤ 42) :
    RuleRunner.DurableReply (fullState m true k) parentDutyRef = none := by
  script_prefix_cases k <;> first | omega | rfl

/-- The mutant never owes the child duty in the holder cycle. -/
theorem mutantNeverOwes (m : OpaqueMerge.State) {n : Nat} (late : 44 ≤ n) :
    (fleet (fullState m true n)).engine.owed duty = none := by
  rw [fullState, ite_eq_right (show ¬ n < 44 by omega)]
  rfl

#print axioms mutantNoDutyReply
#print axioms mutantNeverOwes

/-! ## Contract theorems -/

theorem productiveMatched : MatchedArrivals (productiveTape false) (productiveTape true) 38 true := by
  apply sampleScriptMatches
  · intro n early
    simp [scriptTakes, scriptSharedEarly (show n < 42 by omega)]
  · intro n entry listed required
    cases solo : scriptOnly n
    · simp [scriptTakes, solo]
    · exact (required (scriptOnlyResponse solo entry listed)).elim

/-- The Original's two kinds of extra response input are unavailable to the
mutant: it has no durable child-duty reply, and it never owes the child duty
in the holder cycle. The Original's states are not needed. -/
theorem productiveCausalArrivals {m : OpaqueMerge.State} (good : Runner Original) (bad : Runner (rulesOf true))
    (_goodStates : ∀ n, good.state n = fullState m false n) (badStates : ∀ n, bad.state n = fullState m true n) :
    CausalArrivals good bad (productiveTape false) (productiveTape true) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id present _
    cases solo : scriptOnly n
    · exact (scriptAgree solo).symm
    · rcases scriptOriginalAt solo with ⟨_, listed⟩ | ⟨_, listed⟩ <;> rw [listed] at present <;> cases present
  · intro n id present _
    cases solo : scriptOnly n
    · exact scriptAgree solo
    · rw [scriptMutantNone solo] at present
      cases present
  · intro n req present available
    cases solo : scriptOnly n
    · exact (scriptAgree solo).symm
    · rcases scriptOriginalAt solo with ⟨fixed, listed⟩ | ⟨_, listed⟩
      · rw [listed] at present
        have same : req = parentDutyRef := by
          cases present
          rfl
        subst same
        subst fixed
        obtain ⟨k, early, durable⟩ := available
        rw [badStates] at durable
        exact (durable (mutantNoDutyReply m k early)).elim
      · rw [listed] at present
        cases present
  · intro n req present _
    cases solo : scriptOnly n
    · exact scriptAgree solo
    · rw [scriptMutantNone solo] at present
      cases present
  · intro n stop present _
    cases solo : scriptOnly n
    · exact (scriptAgree solo).symm
    · rcases scriptOriginalAt solo with ⟨_, listed⟩ | ⟨_, listed⟩ <;> rw [listed] at present <;> cases present
  · intro n stop present _
    cases solo : scriptOnly n
    · exact scriptAgree solo
    · rw [scriptMutantNone solo] at present
      cases present
  · intro n taken id present offered
    cases solo : scriptOnly n
    · exact (scriptAgree solo).symm
    · rcases scriptOriginalAt solo with ⟨_, listed⟩ | ⟨late, listed⟩
      · rw [listed] at present
        cases present
      · rw [listed] at present
        have same : taken = .parent duty ∧ id = 3 := by
          cases present
          exact ⟨rfl, rfl⟩
        obtain ⟨rfl, rfl⟩ := same
        obtain ⟨_, _, _, _, _, ⟨_, owes⟩, _⟩ := offered
        have never : (fleet (bad.state n)).engine.owed duty = none := by
          rw [badStates]
          exact mutantNeverOwes m late
        exact nomatch never.symm.trans owes
  · intro n taken id present _
    cases solo : scriptOnly n
    · exact scriptAgree solo
    · rw [scriptMutantNone solo] at present
      cases present

#print axioms productiveMatched
#print axioms productiveCausalArrivals

end Engine.V7.Proofs.R12_20.Productive
