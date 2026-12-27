import Cores.AgentSession.Faults.EndsTurnEarly

namespace AgentSession.Faults.ModelCallAfterEnd

open AgentSession

private def ready : State := (step EndsTurnEarly.ready (.toolResult 8 "a" .ok)).1

def stepCallsAgain (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  match e, out.2 with
  | .toolResult _ _ _, [.endTurn .done _ who] =>
    if who == "" then out else (out.1, out.2 ++ [.callModel s.turn (s.step + 1)])
  | _, _ => out

theorem breaks_endsTurnAfterAllResults : ¬ EndsTurnAfterAllResults stepCallsAgain := by
  intro h
  obtain ⟨who, ins, only, -⟩ := h.2 ready 9 "b" .ok (by decide) (by decide) (by decide) (by decide)
    (by decide) (by decide) (by decide)
  have emitted : (stepCallsAgain ready (.toolResult 9 "b" .ok)).2 =
      [.endTurn .done [1] "a", .callModel 1 2] := by decide
  rw [emitted] at only
  simp at only

theorem valid :
    (step ready (.toolResult 9 "b" .ok)).2 = [.endTurn .done [1] "a"] ∧
    (stepCallsAgain ready (.toolResult 9 "b" .ok)).2 = [.endTurn .done [1] "a", .callModel 1 2] := by
  decide

/--
info: 'AgentSession.Faults.ModelCallAfterEnd.breaks_endsTurnAfterAllResults' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_endsTurnAfterAllResults
/-- info: 'AgentSession.Faults.ModelCallAfterEnd.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.ModelCallAfterEnd
