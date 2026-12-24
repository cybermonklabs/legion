import Engine.Proofs.R9.R9BAssembly
import Engine.Proofs.R9BSilent.SilentReplacement

namespace Engine.V7.Contracts.Proofs.R12b2

/-- Use the published universal silence proof, not a premise on the fitted control. -/
theorem originalR9B : CertifiedOriginal Temporal r9B := by
  intro r input boot fit fair
  exact R9.r9BOfSilentReplacement r input boot fit fair
    (R9BSilent.certifiedSilentReplacement r input boot fit fair)

theorem fleetOnlyFault {variant : Audit.Variant} (different : variant ≠ Original.fleet) :
    SingleFault { fleet := variant } := by
  unfold SingleFault
  refine Or.inl ⟨different, ?_⟩
  intro q member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
    exact fun differs => differs rfl

#print axioms originalR9B
#print axioms fleetOnlyFault

end Engine.V7.Contracts.Proofs.R12b2
