import Cores.AgentSession.Props

namespace AgentSession

theorem inputStartsIdleSession : InputStartsIdleSession step := by
  intro s q hl hp hs hh hq
  refine ⟨s.turn + 1, s.started ++ (s.taken ++ (s.joined ++ (s.waiting ++ [q]))), ?_, ?_⟩
  · simp [step, hl, seqOfFresh, hq, input, blocked, hp, hs, hh, startTurn]
  · simp

example : (step default (.input 1 true)).2 = [.startTurn 1 [1]] := by decide

/-- info: 'AgentSession.inputStartsIdleSession' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputStartsIdleSession

end AgentSession
