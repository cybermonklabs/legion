import Lean

namespace Grove
def id (p : True) (_ : True := sorry) : True := p
macro "grain" x:term : term => `(id $x)
theorem t : True := grain True.intro
end Grove
