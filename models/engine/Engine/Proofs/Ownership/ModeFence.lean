import Engine.Proofs.Ownership.ReceiptCompleteness
import Engine.Proofs.Ownership.Witnesses

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

/-- Both the attached mode and native per-issue ledger fence commits against
Dispatch's authoritative issue stamp. The native ledger records every applied
fleet effect and each cutover accounts for every old row. -/
theorem modeFence (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (configured : (r.state 0).native.limits = some limits) :
    ModeFence r (project r input) := by
  have cfg (n : Nat) : (r.state n).native.limits = some limits := by rwa [r.configurationIsImmutable]
  have enabled (n : Nat) : (r.state n).native.limits.isSome = true := by rw [cfg n]; rfl
  refine ⟨?commit, ?finish, ?dispose, ?launch, ?captured, ?applied, ?cutover, ?settled, ?cancelled⟩
  case commit => exact fun n effect taken _ => attachedCommitFence r boot n effect taken
  case finish => exact fun n epoch target taken id effect row _ => attachedFinishFence r n epoch target taken id effect row
  case dispose =>
    intro n id d taken
    obtain ⟨effect, found, rest⟩ := attachedDisposition r n id d taken
    exact ⟨effect, found, fun _ => rest⟩
  case launch =>
    intro n id a seen found
    rcases seen with sent | ready
    · exact (sendHasAuthorMode r input boot enabled n id a found sent).1
    · exact (readyHasAuthorMode r input boot cfg n id a found ready).1
  case captured => exact fun n issue effect receipt _ => capturedModeFence r input n issue effect (enabled n) receipt
  case applied => exact fleetReceiptComplete r input boot configured
  case cutover =>
    intro n issue old new pre post changed active addr effect found _
    exact cutoverCoverage r input n issue old new boot (cfg n) pre post changed active addr effect found
  case settled =>
    intro n issue addr d present fresh
    cases d with
    | completed =>
      exact nativeDispositionSafety r input n issue addr .completed
        (by intro _ impossible; cases impossible) (enabled n) present fresh
    | cancelled =>
      exact nativeDispositionSafety r input n issue addr .cancelled
        (by intro _ impossible; cases impossible) (enabled n) present fresh
    | transferred deadline =>
      exact nativeDispositionSafety r input n issue addr (.transferred deadline)
        (by intro _ impossible; cases impossible) (enabled n) present fresh
    | grantHandedOver generation => exact handoverDispositionSafety r input boot n issue generation (cfg n) addr present fresh
  case cancelled =>
    intro n issue id taken applies
    obtain ⟨row, effect, known, queued, settled⟩ := cancelledStartHasExactDisposition r input boot configured n issue id taken applies
    exact ⟨row, effect, known, queued, Or.inr settled⟩

theorem modeFenceWitness :
    ∃ (r : Runner Original) (input : InputTrace) (limits : Limits),
      Boots r ∧ (r.state 0).native.limits = some limits ∧ CausalInputs r input ∧
      AppliedFleetEffect r 5 0 3 .start ∧ ModeFence r (project r input) := by
  obtain ⟨r, input, limits, boot, cfg, causal, applied⟩ := configuredFencePremises
  exact ⟨r, input, limits, boot, cfg, causal, applied, modeFence r input boot cfg⟩

#print axioms modeFence
#print axioms modeFenceWitness

end Engine.V7.Contracts.Ownership
