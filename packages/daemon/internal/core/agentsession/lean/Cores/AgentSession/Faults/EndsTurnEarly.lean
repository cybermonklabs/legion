import Cores.AgentSession.Props

namespace AgentSession.Faults.EndsTurnEarly

open AgentSession

def ready : State :=
  { (default : State) with
    seq := 7, turn := 1, phase := .running, step := 1, taken := [1],
    calls := [⟨"a", .executor, 1, .started, 3, 0, true⟩,
              ⟨"b", .executor, 1, .started, 3, 0, false⟩] }

def stepEarly (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  match e with
  | .toolResult _ _ _ =>
    if anyOpen out.1.calls then
      match endsBy out.1.calls s.turn with
      | some id => endTurn out.1 .done id
      | none => out
    else out
  | _ => out

theorem breaks_endsTurnAfterAllResults : ¬ EndsTurnAfterAllResults stepEarly := by
  intro h
  have empty := h.1 ready 8 "a" .ok (by decide)
  have emitted : (stepEarly ready (.toolResult 8 "a" .ok)).2 = [.endTurn .done [1] "a"] := by decide
  rw [emitted] at empty
  simp at empty

theorem valid :
    (step ready (.toolResult 8 "a" .ok)).2 = [] ∧
    (stepEarly ready (.toolResult 8 "a" .ok)).2 = [.endTurn .done [1] "a"] := by
  decide

/--
info: 'AgentSession.Faults.EndsTurnEarly.breaks_endsTurnAfterAllResults' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_endsTurnAfterAllResults
/-- info: 'AgentSession.Faults.EndsTurnEarly.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.EndsTurnEarly
