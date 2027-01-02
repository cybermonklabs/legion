import Cores.AgentSession.Props

namespace AgentSession.Faults.CompleteUnasked
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .retryStops =>
    ({ (tryComplete { s with stops := s.stops.map fun r => { r with asked := true } }).1 with
      stops := (tryComplete { s with stops := s.stops.map fun r => { r with asked := true } }).1.stops.map
        fun r => { r with asked := false } },
     (tryComplete { s with stops := s.stops.map fun r => { r with asked := true } }).2)
  | _ => step s e

def waiting : State := { (default : State) with stops := [⟨2, false, false, []⟩] }

theorem breaks_stopAfterWork : ¬ StopAfterWork faulty := by
  intro h
  have asked := (h.1 waiting .retryStops 2 [] (by unfold StopInvariant; decide) (by decide)).2.1
    ⟨2, false, true, []⟩ (by decide)
  exact Bool.noConfusion asked

theorem valid : (faulty waiting .retryStops).2 = [.completeStop 2 []] := by decide

/-- info: 'AgentSession.Faults.CompleteUnasked.breaks_stopAfterWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_stopAfterWork
/-- info: 'AgentSession.Faults.CompleteUnasked.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CompleteUnasked
