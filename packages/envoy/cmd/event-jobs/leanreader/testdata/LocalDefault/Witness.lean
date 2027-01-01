import Lean

def withDefault (n : Nat) (h : n = 0 := sorry) : Nat := n

theorem t : withDefault 2 = 2 := rfl
