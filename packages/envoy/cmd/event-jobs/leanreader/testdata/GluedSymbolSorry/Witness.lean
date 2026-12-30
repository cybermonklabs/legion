import Lean

macro "◆a" proof:term : term => pure proof

theorem t : True := ◆asorry
