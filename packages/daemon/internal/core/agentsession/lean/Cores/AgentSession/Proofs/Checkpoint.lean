import Cores.AgentSession.Proofs.Lemmas.Effects

namespace AgentSession

open Lemmas

private theorem splits_iff (c : Call) (b : Int64) : splits c b = true ↔ Splits c b := by
  simp [splits, Splits]

private theorem validBoundary_iff (cs : List Call) (b : Int64) :
    validBoundary cs b = true ↔ ∀ c ∈ cs, ¬ Splits c b := by
  unfold validBoundary
  rw [List.all_eq_true]
  refine forall_congr' fun c => imp_congr_right fun _ => ?_
  rw [← splits_iff]
  cases splits c b <;> simp

private theorem addCalls_planned (t q : Int64) (cs : List Call) (tcs : List ToolCall) (id : String)
    (p : Placement) (h : .planTool id p ∈ (addCalls t q cs tcs).2) :
    ∃ c ∈ (addCalls t q cs tcs).1, c.id = id ∧ c.opened = q ∧ c.status = .planning := by
  induction tcs generalizing cs with
  | nil => simp [addCalls] at h
  | cons tc rest ih =>
    by_cases hk : known cs tc.id = true
    · simp only [addCalls, hk, ↓reduceIte] at h ⊢
      exact ih cs h
    · simp only [addCalls, hk, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at h ⊢
      rcases h with h | h
      · simp only [Effect.planTool.injEq] at h
        obtain ⟨rfl, -⟩ := h
        obtain ⟨d, hd⟩ := addCalls_append t q (cs ++ [⟨tc.id, tc.placement, t, .planning, q, 0, false⟩]) rest
        rw [hd]
        exact ⟨⟨tc.id, tc.placement, t, .planning, q, 0, false⟩, by simp, rfl, rfl, rfl⟩
      · exact ih _ h

private theorem afterClose_no_plan (s : State) (id : String) (p : Placement) :
    .planTool id p ∉ (afterClose s).2 := by
  unfold afterClose callModel
  repeat' split
  all_goals simp_all [endTurn]

private theorem reply_planned (s : State) (q t k r : Int64) (cs : List ToolCall) (f : Bool)
    (u : Fault) (id : String) (p : Placement) (h : .planTool id p ∈ (reply s q t k r cs f u).2) :
    ∃ c ∈ (reply s q t k r cs f u).1.calls, c.id = id ∧ c.opened = q ∧ c.status = .planning := by
  unfold reply at h ⊢
  by_cases h1 : (s.phase == .running && s.calling && t == s.turn && k == s.step) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1)] at h ⊢
    by_cases h2 : (u != .none) = true
    · rw [ite_eq_left_of_eq_true _ _ (eq_true h2)] at h
      simp [endTurn] at h
    · rw [ite_eq_right_of_eq_false _ _ (eq_false h2)] at h ⊢
      by_cases hb : (blocked s || s.cancel != .none) = true
      · rw [ite_eq_left_of_eq_true _ _ (eq_true hb)] at h
        exact absurd h (afterClose_no_plan _ _ _)
      · rw [ite_eq_right_of_eq_false _ _ (eq_false hb)] at h ⊢
        dsimp only at h ⊢
        by_cases h3 : ((addCalls s.turn q s.calls cs).2 != []) = true
        · rw [ite_eq_left_of_eq_true _ _ (eq_true h3)] at h ⊢
          exact addCalls_planned _ _ _ _ _ _ h
        · rw [ite_eq_right_of_eq_false _ _ (eq_false h3)] at h
          by_cases h4 : (!f || (markShown (replied s r u) r u).waiting != []) = true
          · rw [ite_eq_left_of_eq_true _ _ (eq_true h4)] at h
            unfold callModel at h
            split at h <;> simp at h
          · rw [ite_eq_right_of_eq_false _ _ (eq_false h4)] at h
            simp [endTurn] at h
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h1)] at h
    simp at h

theorem checkpointKeepsPairs : CheckpointKeepsPairs step := by
  refine ⟨?_, ?_⟩
  · intro s e m b hx
    obtain ⟨-, h⟩ := step_mem s e _ hx
    rcases h with h | ⟨_, h, -⟩ | ⟨_, h⟩ | ⟨m', b', h, h1, h2, h3, h4⟩
    · simp [Effect.benign] at h
    · simp at h
    · simp at h
    · simp only [Effect.compact.injEq] at h
      obtain ⟨-, rfl⟩ := h
      exact ⟨h1, h2, h3, (validBoundary_iff _ _).mp h4⟩
  · intro s q t k r cs f u id p h
    by_cases hl : s.lost = true
    · simp [step, hl] at h
    · have hl' : s.lost = false := by simpa using hl
      by_cases hq : s.seq < q
      · have hs : step s (.reply q t k r cs f u) = reply { s with seq := q } q t k r cs f u := by
          simp [step, hl', seqOfFresh, hq]
        rw [hs] at h ⊢
        exact reply_planned _ _ _ _ _ _ _ _ _ _ h
      · simp [step, hl', seqOfFresh, hq] at h

/-- info: 'AgentSession.checkpointKeepsPairs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms checkpointKeepsPairs

end AgentSession
