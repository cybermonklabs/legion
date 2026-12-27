import Cores.AgentSession.Proofs.Lemmas.Calls

namespace AgentSession

open Lemmas

theorem noSecondRun : NoSecondRun step := by
  intro s pre e id hpre hrun
  have key : ∀ (pre : List Event) (s : State), (∀ x ∈ pre, x.isCheckpoint = false) →
      (startedOrDone s.calls id = true ∨ s.lost = true ∨ ∃ x ∈ pre, x.reports id = true) →
      (startedOrDone (runWith step s pre).1.calls id = true ∨ (runWith step s pre).1.lost = true) := by
    intro pre
    induction pre with
    | nil =>
      intro s _ h
      simpa [runWith] using h
    | cons x xs ih =>
      intro s hc h
      simp only [runWith]
      apply ih _ (fun y hy => hc y (List.mem_cons_of_mem _ hy))
      rcases h with h | h | ⟨y, hy, hr⟩
      · exact Or.inl (step_keeps s x (hc x (List.mem_cons_self ..)) id h)
      · exact Or.inr (Or.inl (by rw [step_of_lost s x h]; exact h))
      · simp only [List.mem_cons] at hy
        rcases hy with rfl | hy
        · rcases step_reports s y id hr with h | h
          · exact Or.inl h
          · exact Or.inr (Or.inl h)
        · exact Or.inr (Or.inr ⟨y, hy, hr⟩)
  have blocked : ¬ (startedOrDone (runWith step s pre).1.calls id = true ∨
      (runWith step s pre).1.lost = true) := by
    obtain ⟨hl, h⟩ := step_mem _ e _ hrun
    rcases h with h | ⟨id', h, -, hm, -⟩ | ⟨_, h⟩ | ⟨_, _, h, -⟩
    · simp [Effect.benign] at h
    · simp only [Effect.runTool.injEq] at h
      subst h
      rw [mayRun_unsettled _ _ hm, hl]
      simp
    · simp at h
    · simp at h
  refine ⟨?_, ?_, ?_⟩
  · cases h : startedOrDone s.calls id
    · rfl
    · exact absurd (key pre s hpre (Or.inl h)) blocked
  · intro x hx
    cases h : x.reports id
    · rfl
    · exact absurd (key pre s hpre (Or.inr (Or.inr ⟨x, hx, h⟩))) blocked
  · obtain ⟨-, h⟩ := step_mem _ e _ hrun
    rcases h with h | ⟨id', h, -, -, hr⟩ | ⟨_, h⟩ | ⟨_, _, h, -⟩
    · simp [Effect.benign] at h
    · exact hr id
    · simp at h
    · simp at h

/-- info: 'AgentSession.noSecondRun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noSecondRun

end AgentSession
