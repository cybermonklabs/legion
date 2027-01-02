import Lean

macro "skipTrail" : tactic => `(tactic| stop done)
