import Cores.AgentSession.Props

namespace AgentSession.Faults.CompactWhileStopping
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .contextFull m =>
    ({ (step { s with held := [], stops := [] } (.contextFull m)).1 with held := s.held, stops := s.stops },
      (step { s with held := [], stops := [] } (.contextFull m)).2)
  | _ => step s e

def held : State := { (default : State) with seq := 1, shown := 1, held := ["parent"] }

theorem breaks_noCompactWhileStopping : ¬ NoCompactWhileStopping faulty := by
  intro h
  exact h held (.contextFull "shake") (by unfold Stopping; decide) "shake" 1 (by decide)

theorem valid : (faulty held (.contextFull "shake")).2 = [.compact "shake" 1] := by decide

/--
info: 'AgentSession.Faults.CompactWhileStopping.breaks_noCompactWhileStopping' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_noCompactWhileStopping
/-- info: 'AgentSession.Faults.CompactWhileStopping.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CompactWhileStopping
