import Engine.Proofs.R9A.ArchitectFailureProgress
import Engine.Proofs.R9A.StartProgressArchitect
import Engine.Proofs.R9A.StartProgressWorker
import Engine.Proofs.R9A.SubmittedProgress

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- The original causal run serves architect and worker offers and takes
an exact disposition for every submitted launch. Only authoring and
sending use the per-launch joint availability premises. -/
theorem startProgress (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits) :
    StartProgress r (project r input) := by
  refine ⟨architectStartProgress r input boot service cfg, workerStartProgress r input boot service cfg, ?_,
    writtenStartWasSubmitted r (project r input) limits cfg, architectFailureProgress r input boot cfg,
    sentPendingSettles r input boot causal service cfg⟩
  intro n id ticket submitted joint
  have leaves := submittedStartLeavesQueue r input boot service cfg n id ticket submitted joint
  obtain ⟨disposed, settled⟩ := leavingUnsentQueueYieldsDispositionAndSettlement r input boot causal service cfg
    n id ticket submitted.1 leaves
  exact ⟨Or.inl disposed, Or.inl settled⟩

theorem certifiedStartProgress : CertifiedOriginal Temporal StartProgress := by
  intro r input boot causal service
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, cfg⟩ := causal.1
  exact startProgress r input boot causal service cfg

#print axioms certifiedStartProgress
#print axioms startProgress

end Engine.V7.Contracts.Proofs.R9A
