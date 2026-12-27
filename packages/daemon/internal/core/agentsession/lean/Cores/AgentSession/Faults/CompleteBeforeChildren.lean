import Cores.AgentSession.Props

namespace AgentSession.Faults.CompleteBeforeChildren
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .retryStops => ({ (tryComplete { s with awaiting := [] }).1 with awaiting := s.awaiting },
      (tryComplete { s with awaiting := [] }).2)
  | _ => step s e

def waiting : State := { (default : State) with
  stops := [⟨2, true, false, []⟩], awaiting := [⟨"child", 9⟩] }

theorem breaks_stopAfterWork : ¬ StopAfterWork faulty := by
  intro h
  have bad := (h.1 waiting .retryStops 2 [] (by unfold StopInvariant; decide) (by decide)).2.2.2.2.2.2.1
  have actual : (faulty waiting .retryStops).1.awaiting = [⟨"child", 9⟩] := by decide
  rw [actual] at bad
  simp at bad

theorem valid : (faulty waiting .retryStops).2 = [.completeStop 2 []] := by decide

/--
info: 'AgentSession.Faults.CompleteBeforeChildren.breaks_stopAfterWork' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_stopAfterWork
/-- info: 'AgentSession.Faults.CompleteBeforeChildren.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CompleteBeforeChildren
