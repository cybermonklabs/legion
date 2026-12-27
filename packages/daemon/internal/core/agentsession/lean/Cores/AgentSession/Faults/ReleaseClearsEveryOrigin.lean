import Cores.AgentSession.Props

namespace AgentSession.Faults.ReleaseClearsEveryOrigin
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .holdReleased q origin => step { s with held := [] } (.holdReleased q origin)
  | _ => step s e

def held : State := { (default : State) with held := ["a", "b"] }

theorem breaks_noWorkWhileStopping : ¬ NoWorkWhileStopping faulty := by
  intro h
  have hm := h.2 held 1 "a" "b" (by decide) (by decide)
  have hn : (faulty held (.holdReleased 1 "a")).1.held = [] := by decide
  rw [hn] at hm
  simp at hm

theorem valid : (faulty held (.holdReleased 1 "a")).1.held = [] := by decide

/--
info: 'AgentSession.Faults.ReleaseClearsEveryOrigin.breaks_noWorkWhileStopping' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_noWorkWhileStopping
/-- info: 'AgentSession.Faults.ReleaseClearsEveryOrigin.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.ReleaseClearsEveryOrigin
