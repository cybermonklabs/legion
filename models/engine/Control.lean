import Engine.ActiveRules
import Engine.Proofs.R12a2.QueuedRelease
import Engine.Proofs.R12a2.StaleRelease

namespace Engine.V7.RuleRunner.Control

open Engine.V7.Contracts

/-- Row 13 selects the release-drain fault. The old-completion comparison
remains a separate control, checked against the same original theorem. -/
theorem counterexample (original : CertifiedOriginal Temporal ReleaseProgress) :
    activeRules = { fleet := .skipsReleaseDrain } ∧
    r12_13_undrainedPause activeRules ∧ r12_13_repeatedRelease activeRules ∧ r12_13_staleCompletion :=
  ⟨rfl, Proofs.R12a2.undrainedPauseOfReleaseProgress original,
    Proofs.R12a2.repeatedReleaseOfOriginal original,
    Proofs.R12a2.staleCompletionControlOfReleaseProgress original⟩

#print axioms counterexample

end Engine.V7.RuleRunner.Control
