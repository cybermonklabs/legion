import Lean

def Seed := Nat
theorem a : True := True.intro
  unif_hint (n : Nat) where
    n =?= sorry
    |- Seed =?= Nat
