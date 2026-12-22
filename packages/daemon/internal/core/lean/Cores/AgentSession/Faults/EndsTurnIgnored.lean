import Cores.AgentSession.Props

/-! Planted fault: the step calls the model again after the call that ends the turn has its result,
as if `EndsTurn` were ignored (the plan: "when every result of a step's calls is in and one of them
ends the turn, Step emits EndTurn{done, EndedBy: call} with no further CallModel"). -/

namespace AgentSession.Faults.EndsTurnIgnored

open AgentSession

def stepIgnoreEnds (s : State) (e : Event) : State × List Effect :=
  ((step s e).1, (step s e).2.map fun x =>
    match x with
    | .endTurn .done _ who => if who == "" then x else .callModel s.turn (s.step + 1)
    | _ => x)

/-- A running turn whose only call, "a", ends the turn and has started. -/
def ready : State :=
  { (default : State) with
    seq := 5, turn := 1, phase := .running, step := 1, taken := [1],
    calls := [⟨"a", .executor, 1, .started, 3, 0, true⟩] }

theorem breaks_endsTurnAfterAllResults : ¬ EndsTurnAfterAllResults stepIgnoreEnds := by
  intro h
  obtain ⟨who, ins, hw, -⟩ := h.2 ready 6 "a" .ok (by decide) (by decide) (by decide) (by decide)
    (by decide) (by decide) (by decide)
  have : (stepIgnoreEnds ready (.toolResult 6 "a" .ok)).2 = [.callModel 1 2] := by decide
  rw [this] at hw
  simp at hw

/-- The control: at the same result the copy ends the turn by "a"; the fault calls the model. -/
theorem valid :
    (step ready (.toolResult 6 "a" .ok)).2 = [.endTurn .done [1] "a"] ∧
      (stepIgnoreEnds ready (.toolResult 6 "a" .ok)).2 = [.callModel 1 2] := by
  decide

/--
info: 'AgentSession.Faults.EndsTurnIgnored.breaks_endsTurnAfterAllResults' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_endsTurnAfterAllResults
/-- info: 'AgentSession.Faults.EndsTurnIgnored.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.EndsTurnIgnored
