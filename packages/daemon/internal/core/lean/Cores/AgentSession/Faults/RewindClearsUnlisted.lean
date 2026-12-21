import Cores.AgentSession.Props

namespace AgentSession.Faults.RewindClearsUnlisted

private def fault (s : State) (e : Event) : State × List Effect :=
  let (next, effects) := step s e
  match e with
  | .rewound .. => ({ next with waiting := [] }, effects)
  | _ => (next, effects)

private def waiting : State := { (default : State) with seq := 4, waiting := [2, 3] }

theorem breaks_noLostInput : ¬ NoLostInput fault := by
  intro h
  have bad := h.1.2.2 waiting 5 4 4 [2] [] (by decide) (by decide)
  revert bad
  decide

theorem valid : (step waiting (.rewound 5 4 4 [2] [])).1.waiting = [3] ∧
    (fault waiting (.rewound 5 4 4 [2] [])).1.waiting = [] := by decide

/-- info: 'AgentSession.Faults.RewindClearsUnlisted.breaks_noLostInput' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_noLostInput
/-- info: 'AgentSession.Faults.RewindClearsUnlisted.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.RewindClearsUnlisted
