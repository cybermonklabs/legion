import Lean

namespace Grove
class Ripe : Prop where
  proof : True

local instance : Ripe := ⟨True.intro⟩
end Grove
