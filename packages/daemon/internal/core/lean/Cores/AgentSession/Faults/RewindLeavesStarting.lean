import Cores.AgentSession.Props

namespace AgentSession.Faults.RewindLeavesStarting

private def fault (s : State) (e : Event) : State × List Effect :=
  match e with
  | .rewindRequested q t =>
    seqOfFresh s q fun next =>
      stopTurn { next with rewinds := next.rewinds ++ [⟨q, t⟩] } .cancelled
  | _ => step s e

private def starting : State :=
  { (default : State) with
    seq := 11, turn := 3, phase := .starting, started := [10], cancel := .cancelling }

theorem breaks_rewindWithdrawsStarting : ¬ RewindWithdrawsStarting fault := by
  intro h
  have bad := (h starting 12 9 (by decide) (by decide) (by decide) (by decide) (by decide) (by decide)).1
  revert bad
  decide

theorem valid : (step starting (.rewindRequested 12 9)).2 = [.rewind 12 9 [10]] ∧
    (fault starting (.rewindRequested 12 9)).2 = [] := by decide

/-- info: 'AgentSession.Faults.RewindLeavesStarting.breaks_rewindWithdrawsStarting' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms breaks_rewindWithdrawsStarting
/-- info: 'AgentSession.Faults.RewindLeavesStarting.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.RewindLeavesStarting
