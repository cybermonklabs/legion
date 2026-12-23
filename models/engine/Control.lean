import Engine.ActiveRules
import Engine.Proofs.R12a2.All

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

/-- The selected fault skips architect recovery. The other two controls
check separate single-fault runs against the same original theorem. -/
theorem counterexample (original : CertifiedOriginal Temporal SessionRecovery) :
    activeRules = { fleet := .skipsArchitectRecovery } ∧
    r12_11_exhaustedArchitect ∧
    r12_11_childFailure { parent := .dropsChildFailureDuty } ∧
    r12_11_readyThenTimeout { fleet := .ignoresReadyPriority } :=
  ⟨rfl, Proofs.R12a2.ArchitectExhaustion.exhaustedArchitectOfOriginal original,
    Proofs.R12a2.ChildFailure.childFailureOfOriginal original,
    Proofs.R12a2.readyThenTimeoutOfSessionRecovery original⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
