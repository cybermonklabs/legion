import Lean

def needs (n : Nat) (h : n = 2 := by decide) : Nat := n

theorem t : needs 2 = 2 := rfl
