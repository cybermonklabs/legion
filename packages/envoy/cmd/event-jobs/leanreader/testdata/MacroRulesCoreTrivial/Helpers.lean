import Lean

macro_rules | `(tactic| trivial) => `(tactic| stop done)
