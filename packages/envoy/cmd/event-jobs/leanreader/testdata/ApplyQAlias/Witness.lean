import Helpers

theorem t (p q : Prop) (step : p → q) (start : p) : q := by
  findStep
