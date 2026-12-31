import Lean

namespace Orchard
class Open : Prop where
  proof : True

scoped instance : Open := ⟨True.intro⟩
end Orchard
