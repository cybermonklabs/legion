import Cores.AgentSession.Proofs.Lemmas.Calls

namespace AgentSession

open Lemmas

private theorem closeUnstarted_done (cs : List Call) (q : Int64)
    (h : ∀ c ∈ cs, c.status ≠ .started ∧ c.status ≠ .marking) :
    anyOpen (closeUnstarted cs q) = false := by
  simp only [anyOpen, closeUnstarted, List.any_map, List.any_eq_false, Function.comp_apply]
  intro c hc
  obtain ⟨h1, h2⟩ := h c hc
  split <;> cases hs : c.status <;> simp_all

private theorem thenComplete_spec (s : State) (code : TurnCode)
    (h : (∃ ks, .applyCancel s.turn ks code ∈ (stopTurn s code).2) ∧
      (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (stopTurn s code).2) ∧
      (∀ id, .runTool id ∉ (stopTurn s code).2) ∧
      (stopTurn s code).1.cancel ≠ .none ∧ (stopTurn s code).1.code = code ∧
      (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
        ∃ ins, .endTurn code ins "" ∈ (stopTurn s code).2)) :
    (∃ ks, .applyCancel s.turn ks code ∈ (thenComplete (stopTurn s code)).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (thenComplete (stopTurn s code)).2) ∧
    (∀ id, .runTool id ∉ (thenComplete (stopTurn s code)).2) ∧
    (thenComplete (stopTurn s code)).1.cancel ≠ .none ∧
    (thenComplete (stopTurn s code)).1.code = code ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
      ∃ ins, .endTurn code ins "" ∈ (thenComplete (stopTurn s code)).2) := by
  obtain ⟨⟨ks, hks⟩, hkill, hrun, hcan, hcode, hend⟩ := h
  refine ⟨⟨ks, by simp [hks]⟩, fun c hc hm => by simp [hkill c hc hm], fun id hx => ?_,
    by simpa using hcan, by simpa using hcode, fun hp hall => ?_⟩
  · rcases List.mem_append.mp (by simpa using hx) with h | h
    · exact hrun id h
    · simpa [Effect.benign] using tryComplete_benign _ _ h
  · obtain ⟨ins, hins⟩ := hend hp hall
    exact ⟨ins, by simp [hins]⟩

theorem limitKillsRunning : LimitKillsRunning step := by
  refine ⟨?_, ?_, ?_⟩
  · intro s hl hp hcan
    have hkill : ∀ c ∈ s.calls, mayHaveProcess c = true → c.id ∈ killList s.calls := by
      intro c hc' hm
      simp only [killList, List.mem_map, List.mem_filter]
      exact ⟨c, ⟨hc', by simpa [mayHaveProcess] using hm⟩, rfl⟩
    have hcond : (s.turn == s.turn && (s.phase == .starting || s.phase == .running) &&
        s.cancel == .none) = true := by
      rcases hp with hp | hp <;> simp [hp, hcan]
    have hs : step s (.limitReached s.turn) =
        (s, Effect.applyCancel s.turn (killList s.calls) .costLimit ::
          (killList s.calls).map .killTool) := by
      simp only [step, hl, Bool.false_eq_true, ite_false, limitReached]
      rw [ite_eq_left_of_eq_true _ _ (eq_true hcond)]
    rw [hs]
    refine ⟨⟨killList s.calls, by simp⟩, fun c hc' hm => ?_, fun id => by simp, rfl⟩
    simp only [List.mem_cons, List.mem_map]
    exact Or.inr ⟨c.id, hkill c hc' hm, rfl⟩
  · intro s r hl hp hcan
    obtain ⟨Y, hY⟩ : ∃ Y : State, Y = { s with compacting := false, method := "", coversTo := 0 } :=
      ⟨_, rfl⟩
    have hs : step s (.compactFailed r false false) =
        thenComplete (stopTurn Y (failedCompactionCode r)) := by
      rw [hY]; cases r <;> simp [step, hl, compactFailed, failedCompactionCode]
    have hfields : Y.turn = s.turn ∧ Y.calls = s.calls ∧ Y.phase = s.phase ∧ Y.cancel = s.cancel := by
      rw [hY]; exact ⟨rfl, rfl, rfl, rfl⟩
    rw [hs]
    have := thenComplete_spec Y (failedCompactionCode r)
      (stopTurn_spec Y _ (by rw [hfields.2.2.1]; exact hp) (by rw [hfields.2.2.2]; exact hcan))
    rw [hfields.1, hfields.2.1, hfields.2.2.1] at this
    exact this
  · intro s q code hl hq hp hc
    have hcond : (s.phase != .idle && s.cancel != .cancelled && s.turn == s.turn) = true := by
      simp [hp, hc]
    have hs : step s (.cancelApplied q s.turn code) = afterClose
        { s with
          seq := q, cancel := .cancelled, code := code, calling := false,
          calls := closeUnstarted s.calls q } := by
      simp only [step, hl, Bool.false_eq_true, ite_false, seqOfFresh, hq, ite_true, cancelApplied]
      rw [ite_eq_left_of_eq_true _ _ (eq_true hcond)]
    rw [hs]
    refine ⟨by rw [(afterClose_fields _).2], ?_, fun id hx => ?_, fun hr hns => ?_⟩
    · unfold afterClose
      split <;> simp [endTurn]
    · have := afterClose_benign _ _ hx
      simp [Effect.benign] at this
    · have hno : anyOpen (closeUnstarted s.calls q) = false := closeUnstarted_done _ _ hns
      unfold afterClose
      rw [ite_eq_left_of_eq_true _ _ (eq_true (by simp [hr, hno])),
        ite_eq_left_of_eq_true _ _ (eq_true (by simp))]
      exact ⟨_, List.mem_singleton_self _⟩

/-- info: 'AgentSession.limitKillsRunning' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms limitKillsRunning

end AgentSession
