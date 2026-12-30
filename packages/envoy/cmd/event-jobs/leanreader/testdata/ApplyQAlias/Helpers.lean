import Lean

macro "findStep" : tactic => `(tactic| apply?)
