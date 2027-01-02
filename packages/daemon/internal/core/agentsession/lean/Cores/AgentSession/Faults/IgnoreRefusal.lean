import Cores.AgentSession.Props

namespace AgentSession.Faults.IgnoreRefusal
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .completeRefused _ => (s, [])
  | _ => step s e

def pendingStop : Stop := ⟨2, true, true, [1]⟩
def running : State := { (default : State) with stops := [pendingStop] }

theorem breaks_refusedStopRetries : ¬ RefusedStopRetries faulty := by
  intro h
  have hnot := (h running 2 pendingStop (by decide) (by decide) (by decide) (by decide)).2.2.1
    pendingStop (by decide) (by decide)
  exact Bool.noConfusion hnot

theorem valid : (faulty running (.completeRefused 2)).1.stops = [pendingStop] := by decide

/-- info: 'AgentSession.Faults.IgnoreRefusal.breaks_refusedStopRetries' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_refusedStopRetries
/-- info: 'AgentSession.Faults.IgnoreRefusal.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.IgnoreRefusal
