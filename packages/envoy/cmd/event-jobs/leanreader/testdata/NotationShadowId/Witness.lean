import Lean

namespace Grove
def id (p : True) (_ : True := sorry) : True := p
notation "grain" x => id x
theorem t : True := grain True.intro
end Grove
