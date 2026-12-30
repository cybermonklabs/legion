import Lean

macro "skipTactic" : tactic => `(tactic| sorry)
