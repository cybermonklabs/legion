import Cores.AgentSession.Props

namespace AgentSession

theorem refusedStopRetries : RefusedStopRetries step := by
  intro s r x hl hx hseq hc
  have hm : refused r x = true := by simp [refused, hseq, hc]
  have ha : s.stops.any (refused r) = true := by
    simp only [List.any_eq_true]
    exact ⟨x, hx, hm⟩
  simp only [step, hl, Bool.false_eq_true, ite_false, completeRefused, ha, ite_true]
  refine ⟨True.intro, ?_, ?_, ?_⟩
  · refine ⟨{ x with completing := false, settled := [] }, ?_, by simp [hseq]⟩
    simp only [List.mem_map]
    exact ⟨x, hx, by simp [hm]⟩
  · intro y hy hys
    simp only [List.mem_map] at hy
    obtain ⟨z, hz, rfl⟩ := hy
    by_cases hzmatch : refused r z = true
    · simp [hzmatch]
    · simp only [hzmatch, Bool.false_eq_true, ite_false] at hys ⊢
      simp [refused, hys] at hzmatch
      exact hzmatch
  · intro q hq
    simp only [List.mem_mergeSort, List.mem_append, List.mem_flatMap, List.mem_filter]
    exact Or.inr ⟨x, ⟨hx, hm⟩, hq⟩

example :
    let events : List Event := [.holdSet 1 ["parent"], .input 2 true,
      .stopRequested 3 [], .childrenStopping 4 3 []]
    let s := (runWith step default events).1
    (step s (.completeRefused 3)).2 = [] ∧
      2 ∈ (step s (.completeRefused 3)).1.waiting := by
  let events : List Event := [.holdSet 1 ["parent"], .input 2 true,
    .stopRequested 3 [], .childrenStopping 4 3 []]
  let s := (runWith step default events).1
  let r : Stop := ⟨3, true, true, [2]⟩
  have hs : r ∈ s.stops := by decide
  have hl : s.lost = false := by decide
  have h := refusedStopRetries s 3 r hl hs rfl rfl
  exact ⟨h.1, h.2.2.2 2 (by decide)⟩

/-- info: 'AgentSession.refusedStopRetries' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refusedStopRetries

end AgentSession
