import Lean

macro:max left:term:max "." noWs right:term:max : term => `(($left : Nat) + $right)
