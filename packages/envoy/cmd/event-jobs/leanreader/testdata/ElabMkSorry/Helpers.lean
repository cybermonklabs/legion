import Lean

open Lean Elab Tactic Meta in
elab "setBlank" : tactic => do
  let goal ← getMainGoal
  goal.assign (← mkSorry (← goal.getType) false)
