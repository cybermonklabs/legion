import Lean

-- Each written sorry occurs once in the body of t or its helper.
theorem t : True ∧ True := And.intro seed True.intro
  where
    seed : True := True.intro
