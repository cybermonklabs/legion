import Cores.AgentSession.Props

namespace AgentSession.Faults.IgnoreInputAfterStop
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .stopComplete .. => (s, [])
  | _ => step s e

def request : Stop := ⟨2, true, true, []⟩
def waiting : State := { (default : State) with stops := [request], waiting := [3] }

theorem breaks_continuesAfterStop : ¬ ContinuesAfterStop faulty := by
  intro h
  obtain ⟨t, ins, he, _⟩ := h.1 waiting 4 request (by decide) (by decide) (by decide)
    (by decide) (by decide) (by decide)
  simp [faulty] at he

theorem valid : (faulty waiting (.stopComplete 4 2)).2 = [] := by decide

/--
info: 'AgentSession.Faults.IgnoreInputAfterStop.breaks_continuesAfterStop' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_continuesAfterStop
/-- info: 'AgentSession.Faults.IgnoreInputAfterStop.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.IgnoreInputAfterStop
