import Cores.AgentSession.Props

namespace AgentSession.Faults.SettleAfterRequest
open AgentSession

def badStop (r : Stop) : Stop :=
  if r.completing then { r with settled := r.settled ++ [r.seq] } else r

def badEffect : Effect → Effect
  | .completeStop q ins => .completeStop q (ins ++ [q])
  | e => e

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .retryStops => ({ (step s e).1 with stops := (step s e).1.stops.map badStop }, (step s e).2.map badEffect)
  | _ => step s e

def waiting : State := { (default : State) with stops := [⟨2, true, false, []⟩] }

theorem breaks_stopAfterWork : ¬ StopAfterWork faulty := by
  intro h
  have bound := (h.1 waiting .retryStops 2 [2] (by unfold StopInvariant; decide) (by decide)).2.2.2.2.2.2.2
  have bad := bound 2 (by decide)
  have impossible : ¬ (2 : Int64) < 2 := by decide
  exact impossible bad

theorem valid : (faulty waiting .retryStops).2 = [.completeStop 2 [2]] := by decide

/-- info: 'AgentSession.Faults.SettleAfterRequest.breaks_stopAfterWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_stopAfterWork
/-- info: 'AgentSession.Faults.SettleAfterRequest.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.SettleAfterRequest
