import Cores.AgentSession.Proofs.Lemmas.Calls

namespace AgentSession

open Lemmas

private theorem advance_fields (s : State) (q : Int64) :
    (advance s q).calls = s.calls ∧ (advance s q).phase = s.phase ∧
      (advance s q).calling = s.calling ∧ (advance s q).cancel = s.cancel ∧
      (advance s q).taken = s.taken ∧ (advance s q).turn = s.turn := by
  unfold advance
  split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

private theorem afterClose_ends (s : State) (hp : s.phase = .running) (hc : s.calling = false)
    (hcan : s.cancel = .none) (hall : ∀ c ∈ s.calls, c.status = .done)
    (hex : ∃ c ∈ s.calls, c.turn = s.turn ∧ c.endsTurn = true) :
    ∃ who ins, (afterClose s).2 = [.endTurn .done ins who] ∧
      ∃ c ∈ s.calls, c.id = who ∧ c.turn = s.turn ∧ c.endsTurn = true := by
  have hno : anyOpen s.calls = false := by
    simp only [anyOpen, List.any_eq_false, bne_iff_ne, ne_eq, Decidable.not_not]
    exact hall
  obtain ⟨c0, hc0, ht0, he0⟩ := hex
  have h1 : (s.phase == .running && !s.calling && !anyOpen s.calls) = true := by simp [hp, hc, hno]
  have h2 : ¬ (s.cancel != .none) = true := by simp [hcan]
  unfold afterClose
  rw [ite_eq_left_of_eq_true _ _ (eq_true h1), ite_eq_right_of_eq_false _ _ (eq_false h2)]
  cases hf : endsBy s.calls s.turn with
  | none =>
    exfalso
    simp only [endsBy, Option.map_eq_none_iff, List.find?_eq_none] at hf
    have := hf c0 hc0
    simp [ht0, he0, hall c0 hc0] at this
  | some who =>
    refine ⟨who, _, rfl, ?_⟩
    simp only [endsBy, Option.map_eq_some_iff] at hf
    obtain ⟨c, hfind, rfl⟩ := hf
    have hpred := List.find?_some hfind
    simp only [Bool.and_eq_true, beq_iff_eq] at hpred
    exact ⟨c, List.mem_of_find?_eq_some hfind, rfl, hpred.1.1, hpred.1.2⟩

private theorem afterClose_waits (s : State) (h : anyOpen (afterClose s).1.calls = true) :
    (afterClose s).2 = [] := by
  rw [(afterClose_fields s).1] at h
  unfold afterClose
  split
  · rename_i hc
    simp [h] at hc
  · rfl

private theorem toolResult_waits (s : State) (q : Int64) (id : String) (r : ResultStatus)
    (hopen : anyOpen (step s (.toolResult q id r)).1.calls = true) :
    (step s (.toolResult q id r)).2 = [] := by
  cases hl : s.lost with
  | true => simp [step, hl]
  | false =>
    simp only [step, hl, Bool.false_eq_true, ite_false, toolResult, advance_calls,
      Bool.not_eq_true'] at hopen ⊢
    by_cases hk : known s.calls id = false
    · simp [hk]
    · by_cases ho : hasOpen s.calls id = false
      · simp [hk, ho]
      · rw [ite_eq_right_of_eq_false _ _ (eq_false hk)] at hopen ⊢
        rw [ite_eq_right_of_eq_false _ _ (eq_false ho)] at hopen ⊢
        exact afterClose_waits _ hopen

theorem endsTurnAfterAllResults : EndsTurnAfterAllResults step := by
  refine ⟨toolResult_waits, ?_⟩
  intro s q id r hl hp hc hcan ho hall hex
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := advance_fields s q
  have hk : known s.calls id = true := by
    simp only [hasOpen, List.any_eq_true, Bool.and_eq_true, beq_iff_eq] at ho
    obtain ⟨c, hc', hid, -⟩ := ho
    exact (known_iff _ _).mpr ⟨c, hc', hid⟩
  obtain ⟨X, hX⟩ : ∃ X : State, X = { advance s q with
      calls := (advance s q).calls.map fun c =>
        if c.id == id && c.status != .done then
          { c with status := .done, closed := q, endsTurn := c.endsTurn && r == .ok } else c } :=
    ⟨_, rfl⟩
  have hs : step s (.toolResult q id r) = afterClose X := by
    have n1 : ¬ (!known (advance s q).calls id) = true := by simp [hk]
    have n2 : ¬ (!hasOpen (advance s q).calls id) = true := by simp [ho]
    rw [hX]
    simp only [step, hl, Bool.false_eq_true, ite_false]
    unfold toolResult
    rw [ite_eq_right_of_eq_false _ _ (eq_false n1), ite_eq_right_of_eq_false _ _ (eq_false n2)]
  rw [hs, (afterClose_fields X).1] at hall hex
  rw [hs, (afterClose_fields X).1]
  obtain ⟨who, ins, hw, c, hc1, hid, ht, he⟩ := afterClose_ends X (by rw [hX]; exact h2.trans hp)
    (by rw [hX]; exact h3.trans hc) (by rw [hX]; exact h4.trans hcan) hall (by
      obtain ⟨c, hc1, ht, he⟩ := hex
      exact ⟨c, hc1, by rw [ht, hX]; exact h6.symm, he⟩)
  exact ⟨who, ins, hw, c, hc1, hid, by rw [ht, hX]; exact h6, he⟩

/-- info: 'AgentSession.endsTurnAfterAllResults' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endsTurnAfterAllResults

end AgentSession
