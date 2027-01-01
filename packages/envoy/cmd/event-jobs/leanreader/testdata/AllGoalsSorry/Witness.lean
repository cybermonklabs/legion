import Lean

-- The two goals receive different terms at the same source position.
theorem t : True ∧ True := by
  constructor <;> sorry
