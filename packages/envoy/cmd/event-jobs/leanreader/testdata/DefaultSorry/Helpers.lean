import Lean

def withDefault (n : Nat) (h : n = 0 := sorry) : Nat := n
