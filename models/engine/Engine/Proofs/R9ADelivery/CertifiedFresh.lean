import Engine.Proofs.R9ADelivery.FenceLink
import Engine.Proofs.R9ARecovery.AdmittedCoverage

namespace Engine.V7.Contracts.Proofs.R9ADelivery

/-- Fresh delivery pairs the original duty and the exact sent attempt's
execution grant at the same fence, under the original runner's declared service. -/
theorem certifiedFreshDelivery : CertifiedOriginal Temporal FreshDelivery := by
  intro r input boot causal temporal
  exact freshDeliveryOfAdmittedFenceCoverage r input boot causal temporal
    (R9ARecovery.admittedFenceCoverage r input boot causal temporal)

#print axioms certifiedFreshDelivery

end Engine.V7.Contracts.Proofs.R9ADelivery
