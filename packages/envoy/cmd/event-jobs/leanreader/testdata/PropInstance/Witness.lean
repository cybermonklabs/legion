import Lean

namespace Garden
class Ready : Prop where
  proof : True

instance : Ready := ⟨True.intro⟩
end Garden
