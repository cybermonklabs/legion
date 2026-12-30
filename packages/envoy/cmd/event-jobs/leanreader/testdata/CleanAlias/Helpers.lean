import Lean

macro "finishClean" : tactic => `(tactic| trivial)
