import Lean

macro "keep " "|>." value:term:max : term => `($value)

def result : Nat := keep |>.sorry
