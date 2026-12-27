import Cores.AgentSession.Props

namespace AgentSession.Faults.StartWhileHeld
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .input q true => startTurn { s with seq := q } (s.waiting ++ [q])
  | _ => step s e

def held : State := { (default : State) with held := ["parent"] }

theorem breaks_noWorkWhileStopping : ¬ NoWorkWhileStopping faulty := by
  intro h
  have bad := (h.1 held (.input 1 true) (by unfold StopInvariant; decide)
    (by unfold Stopping; decide)).2.2 1 [1] (by decide)
  simp [Event.isRecovered] at bad

theorem valid : (faulty held (.input 1 true)).2 = [.startTurn 1 [1]] := by decide

/--
info: 'AgentSession.Faults.StartWhileHeld.breaks_noWorkWhileStopping' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_noWorkWhileStopping
/-- info: 'AgentSession.Faults.StartWhileHeld.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.StartWhileHeld
