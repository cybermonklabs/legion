import Cores.AgentSession.Props

/-! Planted fault: a cost limit records itself and kills no running call, so the turn's tools run on
past the limit (the plan: "LimitReached{Turn} → kill running calls, EndTurn{cost_limit}"). -/

namespace AgentSession.Faults.LimitKillsNothing

open AgentSession

def isKill : Effect → Bool
  | .killTool _ => true
  | _ => false

def stepLimitNoKill (s : State) (e : Event) : State × List Effect :=
  match e with
  | .limitReached .. => ((step s e).1, (step s e).2.filter fun x => !isKill x)
  | _ => step s e

/-- A running turn with call "a" started. -/
def running : State :=
  { (default : State) with
    seq := 5, turn := 1, phase := .running, step := 1, taken := [1],
    calls := [⟨"a", .executor, 1, .started, 3, 0, false⟩] }

theorem breaks_limitKillsRunning : ¬ LimitKillsRunning stepLimitNoKill := by
  intro h
  have := (h running (.limitReached 1) .costLimit ⟨rfl, rfl⟩ (by decide) (Or.inr (by decide))
    (by decide)).2.1 ⟨"a", .executor, 1, .started, 3, 0, false⟩ (by decide) (by decide)
  revert this
  decide

/-- The control: the copy's limit kills "a" and the fault's does not. -/
theorem valid :
    (step running (.limitReached 1)).2 = [.applyCancel 1 ["a"] .costLimit, .killTool "a"] ∧
      (stepLimitNoKill running (.limitReached 1)).2 = [.applyCancel 1 ["a"] .costLimit] := by
  decide

/--
info: 'AgentSession.Faults.LimitKillsNothing.breaks_limitKillsRunning' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_limitKillsRunning
/-- info: 'AgentSession.Faults.LimitKillsNothing.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.LimitKillsNothing
