import Engine.Proofs.R9BSilent.SilentOutcomeAssembly
import Engine.Proofs.R9BSilent.DepartureProgress
import Engine.Proofs.R9.WorkingArchitect
import Engine.Proofs.R9.AdmittedDrainService
import Engine.Proofs.R9BDrain.Continuation

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- Reader handling, inherited nudge service and the departure continuation
use the actual selected transitions. The admitted-fence case uses the
shared exact cutover proof. -/
theorem silentReplacementOfExactCutover (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (cutovers : SilentFenceContinuation r) :
    SilentReplacement r (project r input) := by
  apply silentReplacementFromExactContinuations r input boot causal service limits
    (fun k => (r.configurationIsImmutable k).trans configured) _ cutovers
  intro m id owed reader reading _ stored _ after
  exact departureContinuesByExactArchitectService r input boot causal service.1 cutovers
    (R9.architectOwedReachesExactArchitectExit r input boot service configured) m id owed reader reading stored after

#print axioms silentReplacementOfExactCutover

/-- The selected reader outcome settles the exact due duty in every
booted original run with causal inputs and fair handler service. -/
theorem certifiedSilentReplacement (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) : SilentReplacement r (project r input) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact silentReplacementOfExactCutover r input boot causal service input.limits configured
    (R9BDrain.silentFenceContinuationOfAdmittedService r input boot causal service
      (R9.admittedDrainService r input boot causal service))

#print axioms certifiedSilentReplacement

end Engine.V7.Contracts.Proofs.R9BSilent
