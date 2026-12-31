import Lean

theorem t : (n : Nat) → n = n := step
  where
    step : (n : Nat) → n = n
      | 0 => rfl
      | n + 1 => congrArg Nat.succ (step n)
    termination_by n => n
    decreasing_by sorry
