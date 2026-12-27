import Cores.AgentSession.Props

namespace AgentSession

theorem continuesAfterStop : ContinuesAfterStop step := by
  refine ⟨?_, ?_, ?_⟩
  · intro s q r hl hp hw hs hh hq
    refine ⟨s.turn + 1, s.started ++ (s.taken ++ (s.joined ++ s.waiting)), ?_, ?_⟩
    · simp [step, hl, seqOfFresh, hq, stopComplete, resumeWaiting, blocked, hs, hh, hp, hw, startTurn]
    · simpa [List.append_assoc] using
        (List.suffix_append (s.started ++ s.taken ++ s.joined) s.waiting)
  · intro s q o hl hp hw hs hh hq
    refine ⟨s.turn + 1, s.started ++ (s.taken ++ (s.joined ++ s.waiting)), ?_, ?_⟩
    · simp [step, hl, seqOfFresh, hq, holdReleased, resumeWaiting, blocked, hs, hh, hp, hw, startTurn]
    · simpa [List.append_assoc] using
        (List.suffix_append (s.started ++ s.taken ++ s.joined) s.waiting)
  · intro s q o₁ o₂ hh hn t ins
    cases hl : s.lost with
    | true => simp [step, hl]
    | false =>
      by_cases hq : s.seq < q
      · simp [step, hl, seqOfFresh, hq, holdReleased, resumeWaiting, blocked, hh, Ne.symm hn]
      · simp [step, hl, seqOfFresh, hq]

example :
    let s := (runWith step default [.stopRequested 1 [], .childrenStopping 2 1 [], .input 3 true]).1
    (step s (.stopComplete 4 1)).2 = [.startTurn 1 [3]] := by decide

/-- info: 'AgentSession.continuesAfterStop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms continuesAfterStop

end AgentSession
