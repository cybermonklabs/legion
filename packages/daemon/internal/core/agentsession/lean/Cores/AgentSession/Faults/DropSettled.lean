import Cores.AgentSession.Props

namespace AgentSession.Faults.DropSettled
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .retryStops => ({ (step s e).1 with
      stops := (step s e).1.stops.map fun r => { r with settled := [] } }, (step s e).2)
  | _ => step s e

def waiting : State := { (default : State) with stops := [⟨2, true, false, []⟩], waiting := [1] }

theorem breaks_noLostInput : ¬ NoLostInput faulty := by
  intro h
  have hp := h.1 waiting .retryStops rfl
  have bad : ¬ (pending waiting ++ admits waiting .retryStops).Perm
      (listsAt waiting .retryStops ++ pending (faulty waiting .retryStops).1) := by decide
  exact bad hp

theorem valid : (faulty waiting .retryStops).1.stops = [⟨2, true, true, []⟩] := by decide

/-- info: 'AgentSession.Faults.DropSettled.breaks_noLostInput' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_noLostInput
/-- info: 'AgentSession.Faults.DropSettled.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.DropSettled
