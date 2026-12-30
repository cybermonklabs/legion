import Lean

-- Each written sorry occurs once in the body of t or its helper.
theorem t : True ∧ True := And.intro seed sorry
  where
    seed : True := sorry
