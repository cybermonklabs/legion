import Lean

-- Both printed sorries have the same type and false flag, with no label.
theorem t : True ∧ True := ⟨sorryAx True false, sorryAx True false⟩
