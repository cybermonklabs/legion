import Lean

section
local macro "grain" x:term : term => `(id $x)
end
def grain (p : True) (_ : True := sorry) : True := p
macro "sprout" x:term : term => `(grain $x)
theorem t : True := sprout True.intro
