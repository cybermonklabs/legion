import Cores.AgentSession.Props

namespace AgentSession.Faults.RewoundKeepsWaiting

private def fault (s : State) (e : Event) : State × List Effect :=
  let (next, effects) := step s e
  match e with
  | .rewound .. => ({ next with waiting := s.waiting }, effects)
  | _ => (next, effects)

private def waiting : State := { (default : State) with seq := 3, waiting := [2] }

theorem breaks_rewoundDropsAbandoned : ¬ RewoundDropsAbandoned fault := by
  intro h
  have bad := (h waiting 4 3 3 [2] [] (by decide) (by decide)).2.1
  revert bad
  decide

theorem valid : (step waiting (.rewound 4 3 3 [2] [])).1.waiting = [] ∧
    (fault waiting (.rewound 4 3 3 [2] [])).1.waiting = [2] := by decide

/-- info: 'AgentSession.Faults.RewoundKeepsWaiting.breaks_rewoundDropsAbandoned' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms breaks_rewoundDropsAbandoned
/-- info: 'AgentSession.Faults.RewoundKeepsWaiting.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.RewoundKeepsWaiting
