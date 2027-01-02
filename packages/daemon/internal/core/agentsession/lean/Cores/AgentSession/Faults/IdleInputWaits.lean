import Cores.AgentSession.Props

namespace AgentSession.Faults.IdleInputWaits
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .input q true => if s.phase == .idle then ({ s with waiting := s.waiting ++ [q] }, []) else step s e
  | _ => step s e

theorem breaks_inputStartsIdleSession : ¬ InputStartsIdleSession faulty := by
  intro h
  obtain ⟨t, ins, he, _⟩ := h default 1 (by decide) (by decide) (by decide) (by decide) (by decide)
  have hn : (faulty default (.input 1 true)).2 = [] := by decide
  rw [hn] at he
  simp at he

theorem valid : (faulty default (.input 1 true)).2 = [] := by decide

/--
info: 'AgentSession.Faults.IdleInputWaits.breaks_inputStartsIdleSession' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_inputStartsIdleSession
/-- info: 'AgentSession.Faults.IdleInputWaits.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.IdleInputWaits
