import Cores.AgentSession.Props

namespace AgentSession.Faults.EndedKeepsRewind

private def fault (s : State) (e : Event) : State × List Effect :=
  let (next, effects) := step s e
  match e with
  | .sessionEnded .. => ({ next with rewinds := s.rewinds }, effects)
  | _ => (next, effects)

private def closing : State :=
  { (default : State) with
    seq := 8, session := .ending, endCode := .closed, rewinds := [⟨6, 1⟩] }

theorem breaks_endedHasNoPendingRewind : ¬ EndedHasNoPendingRewind fault := by
  intro h
  have bad := (h closing 9 .closed (by decide) (by decide) (by decide)).1
  revert bad
  decide

theorem valid : (step closing (.sessionEnded 9 .closed)).1.rewinds = [] ∧
    (fault closing (.sessionEnded 9 .closed)).1.rewinds = [⟨6, 1⟩] := by decide

/-- info: 'AgentSession.Faults.EndedKeepsRewind.breaks_endedHasNoPendingRewind' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms breaks_endedHasNoPendingRewind
/-- info: 'AgentSession.Faults.EndedKeepsRewind.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.EndedKeepsRewind
