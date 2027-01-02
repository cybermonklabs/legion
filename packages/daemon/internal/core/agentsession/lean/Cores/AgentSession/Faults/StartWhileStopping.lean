import Cores.AgentSession.Props

namespace AgentSession.Faults.StartWhileStopping
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .input q true => startTurn { s with seq := q } (s.waiting ++ [q])
  | _ => step s e

def stopped : State := { (default : State) with stops := [⟨1, false, false, []⟩] }

theorem breaks_noWorkWhileStopping : ¬ NoWorkWhileStopping faulty := by
  intro h
  have bad := (h.1 stopped (.input 2 true) (by unfold StopInvariant; decide)
    (by unfold Stopping; decide)).2.2 1 [2] (by decide)
  simp [Event.isRecovered] at bad

theorem valid : (faulty stopped (.input 2 true)).2 = [.startTurn 1 [2]] := by decide

/--
info: 'AgentSession.Faults.StartWhileStopping.breaks_noWorkWhileStopping' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_noWorkWhileStopping
/-- info: 'AgentSession.Faults.StartWhileStopping.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.StartWhileStopping
