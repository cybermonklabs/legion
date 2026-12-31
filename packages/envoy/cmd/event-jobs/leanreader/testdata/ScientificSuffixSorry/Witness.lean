import Lean

macro "~1e5sorry" : term => `(True.intro)

theorem t : True := ~1e5sorry
