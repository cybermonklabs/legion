import Lean

macro "skipProof" : tactic => `(tactic| admit)
