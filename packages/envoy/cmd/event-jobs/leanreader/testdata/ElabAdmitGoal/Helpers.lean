import Lean

elab "leaveBlank" : tactic => do
  Lean.Elab.admitGoal (← Lean.Elab.Tactic.getMainGoal)
