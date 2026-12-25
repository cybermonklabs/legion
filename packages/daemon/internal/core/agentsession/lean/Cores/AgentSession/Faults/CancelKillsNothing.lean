import Cores.AgentSession.Props

/-! Planted fault: a cancel records itself and kills no running call, so the turn's tools run on
(the spec's Design: the executor "kills the process group on a timeout or a cancel"). -/

namespace AgentSession.Faults.CancelKillsNothing

open AgentSession

def isKill : Effect → Bool
  | .killTool _ => true
  | _ => false

def stepNoKill (s : State) (e : Event) : State × List Effect :=
  match e with
  | .cancelRequested .. => ((step s e).1, (step s e).2.filter fun x => !isKill x)
  | _ => step s e

/-- A running turn with call "a" started. -/
def running : State :=
  { (default : State) with
    seq := 5, turn := 1, phase := .running, step := 1, taken := [1],
    calls := [⟨"a", .executor, 1, .started, 3, 0, false⟩] }

theorem breaks_cancelKillsRunning : ¬ CancelKillsRunning stepNoKill := by
  intro h
  have := (h.1 running 6 (by decide) (by decide) (Or.inr (by decide)) (by decide)).1
    ⟨"a", .executor, 1, .started, 3, 0, false⟩ (by decide) (by decide)
  revert this
  decide

/-- The control: the copy's cancel kills "a" and the fault's does not. -/
theorem valid :
    (step running (.cancelRequested 6)).2 = [.applyCancel 1 ["a"] .cancelled, .killTool "a"] ∧
      (stepNoKill running (.cancelRequested 6)).2 = [.applyCancel 1 ["a"] .cancelled] := by
  decide

/--
info: 'AgentSession.Faults.CancelKillsNothing.breaks_cancelKillsRunning' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_cancelKillsRunning
/-- info: 'AgentSession.Faults.CancelKillsNothing.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CancelKillsNothing
