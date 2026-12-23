import Engine.Proofs.R9ARecovery.FenceSettlement
import Engine.Proofs.R9ARecovery.LegacyCoverage

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- Specialize the finite ordinary and typed coverage proofs to the same
actual fence. The legacy branch resolves only captured native-origin
lineage; the native branch uses the opposite target forced by the writer. -/
theorem admittedFenceCoverageOfFiniteCuts (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits)
    (ordinary : ∀ fence epoch (key : EscalationKey) old target,
      ActiveStampWindow (r.state fence) key.issue epoch old →
      StartsExactFence r fence key.issue epoch old target →
      (∀ n ≥ fence, (timed (r.state n)).current key ∧ (fleet (r.state n)).hasAdmittedSlot key) →
      (∀ n ≥ fence+1, IssueDrainPhase (r.state n) key.issue old target ∧
        ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch+1) →
      (∀ n ≥ fence+1, (r.state n).keepsMode (timed (r.state n))) →
      (∀ n ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state n) (r.event n) key.issue) →
      ∃ cut ≥ fence+1, ∀ n ≥ cut, (r.state n).native.drain.coveredAtSwitch (timed (r.state n)) key.issue (epoch+2))
    (native : ∀ fence epoch (key : EscalationKey),
      ActiveStampWindow (r.state fence) key.issue epoch .a2 →
      StartsExactFence r fence key.issue epoch .a2 .a1 →
      (∀ n ≥ fence, (timed (r.state n)).current key ∧ (fleet (r.state n)).hasAdmittedSlot key) →
      (∀ n ≥ fence+1, IssueDrainPhase (r.state n) key.issue .a2 .a1 ∧
        ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch+1) →
      (∀ n ≥ fence+1, (r.state n).keepsMode (timed (r.state n))) →
      (∀ n ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state n) (r.event n) key.issue) →
      ∃ cut ≥ fence+1, ∀ n ≥ cut, (r.state n).native.dutyDrain.covered (timed (r.state n)) key.issue .a2 epoch) :
    AdmittedFenceCoverage r := by
  intro fence epoch key old target active fenced survives noExit
  have ⟨phase, epochAtFence, _⟩ := fenced.2
  have stays := Outbox.keepsDrainingUntilConclusion r limits configured (fence+1) key.issue (epoch+1)
    old target phase epochAtFence noExit
  have coherent (n : Nat) (later : fence+1 ≤ n) : (r.state n).keepsMode (timed (r.state n)) := by
    obtain ⟨row, known, _, _⟩ := (survives n (by omega)).1
    exact R9A.existingIssueKeepsMode r boot n key.issue row known
  obtain ⟨cut, later, records⟩ := ordinary fence epoch key old target active fenced survives stays coherent noExit
  cases old with
  | a1 =>
    refine ⟨cut, later, fun n after => ⟨records n after, ?_⟩⟩
    exact survivingLegacyFenceHasTypedCoverage r boot limits configured fence n epoch key target (by omega) active fenced
      (fun m after => (survives m after).1) (fun m after _ => noExit m after)
  | a2 =>
    have cfg := (r.configurationIsImmutable fence).trans configured
    obtain ⟨prior, priorPhase, distinct⟩ := selectedFenceRequiresDifferentActive r fence key.issue target cfg fenced.1
    have exactMode := OpaqueModeDrain.Phase.active.inj (priorPhase.symm.trans active.1)
    subst prior
    have goesLegacy : target = .a1 := by
      cases target with
      | a1 => rfl
      | a2 => exact (distinct rfl).elim
    subst target
    obtain ⟨typedFrom, _, typed⟩ := native fence epoch key active fenced survives stays coherent noExit
    exact ⟨max cut typedFrom, Nat.le_trans later (Nat.le_max_left _ _), fun n atBoth =>
      ⟨records n (Nat.le_trans (Nat.le_max_left _ _) atBoth), typed n (Nat.le_trans (Nat.le_max_right _ _) atBoth)⟩⟩

#print axioms admittedFenceCoverageOfFiniteCuts

end Engine.V7.Contracts.Proofs.R9ARecovery
