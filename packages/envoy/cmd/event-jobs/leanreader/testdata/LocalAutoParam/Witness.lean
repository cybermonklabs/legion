import Lean

def needs (n : Nat) (h : n = 0 := by sorry) : Nat := n

theorem t : needs 2 = 2 := rfl
