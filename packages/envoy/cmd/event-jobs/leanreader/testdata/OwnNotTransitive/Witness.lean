import Lean

-- usesBad has the constant bad for its entire value.
def spec : Prop := True
theorem bad : spec := sorry
theorem usesBad : spec := bad
