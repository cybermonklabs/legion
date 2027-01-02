import Cores.AgentSession.Props

namespace AgentSession.Faults.TurnDuringRewind

private def fault (s : State) (e : Event) : State × List Effect :=
  match e with
  | .turnEnded .. => step { s with rewinds := [] } e
  | _ => step s e

private def ending : State :=
  { (default : State) with
    seq := 7, phase := .ending, turn := 1, waiting := [5], rewinds := [⟨6, 1⟩] }

theorem breaks_rewindStopsTurn : ¬ RewindStopsTurn fault := by
  intro h
  have bad := h.2 ending (.turnEnded 8 1 .cancelled) (by decide) (.startTurn 2 [5]) (by decide)
  revert bad
  decide

theorem valid : (step ending (.turnEnded 8 1 .cancelled)).2 = [.rewind 6 1 [5]] ∧
    (fault ending (.turnEnded 8 1 .cancelled)).2 = [.startTurn 2 [5]] := by decide

/-- info: 'AgentSession.Faults.TurnDuringRewind.breaks_rewindStopsTurn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_rewindStopsTurn
/-- info: 'AgentSession.Faults.TurnDuringRewind.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.TurnDuringRewind
