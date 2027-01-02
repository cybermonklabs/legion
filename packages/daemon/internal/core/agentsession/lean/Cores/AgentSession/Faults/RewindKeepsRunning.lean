import Cores.AgentSession.Props

namespace AgentSession.Faults.RewindKeepsRunning

private def fault (s : State) (e : Event) : State × List Effect :=
  match e with
  | .rewindRequested q t => seqOfFresh s q fun s => ({ s with rewinds := s.rewinds ++ [⟨q, t⟩] }, [])
  | _ => step s e

private def running : State :=
  { (default : State) with
    phase := .running, turn := 1, calls := [⟨"tool", .executor, 1, .started, 1, 0, false⟩] }

theorem breaks_rewindStopsTurn : ¬ RewindStopsTurn fault := by
  intro h
  have bad := h.1 running 2 1 (by decide) (by decide) (by decide) (by decide) (by decide)
    (Or.inr rfl) (by decide)
  exact bad.2.2 rfl

theorem valid : (step running (.rewindRequested 2 1)).2 =
    [.applyCancel 1 ["tool"] .cancelled, .killTool "tool"] ∧
    (fault running (.rewindRequested 2 1)).2 = [] := by decide

/-- info: 'AgentSession.Faults.RewindKeepsRunning.breaks_rewindStopsTurn' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms breaks_rewindStopsTurn
/-- info: 'AgentSession.Faults.RewindKeepsRunning.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.RewindKeepsRunning
