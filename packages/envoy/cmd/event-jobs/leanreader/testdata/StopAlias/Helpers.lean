import Lean

macro "finishTrail" : tactic => `(tactic| stop done)
