import Engine.Proofs.R9ARecovery.Records
import Engine.Proofs.Outbox.SentDrainCompletion
import Engine.Proofs.R9BSilent.AdmittedParentReady

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

theorem admittedFenceCoverage (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) : AdmittedFenceCoverage r := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let limits := input.limits
  have cfg (n : Nat) : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans configured
  apply admittedFenceCoverageOfFiniteCuts r boot limits configured
  · intro fence epoch key old target initial fenced survives stays keeps noExit
    apply admittedOrdinaryCoverageOfSentService r input boot causal temporal limits configured fence epoch key old target
      initial fenced survives stays keeps noExit
    intro id effect queued
    exact queuedStartGetsStableCompletionGuard r boot limits configured fence key.issue id effect queued
      (fun begin stamp => Outbox.fairSentDrainReceiptEventuallyCompletable r input boot causal temporal limits configured
        begin key.issue effect stamp)
  · intro fence epoch key initial fenced survives stays keeps _
    obtain ⟨active, stamped, row, known, rowEpoch, _⟩ := initial
    obtain ⟨current, seen, scope, _⟩ := (survives fence (Nat.le_refl _)).1
    have same := Option.some.inj (seen.symm.trans known)
    subst current
    exact R9BSilent.survivingA2DrainEventuallyCoversTyped r boot temporal.2.1 limits cfg fence key.issue epoch row known rowEpoch
      active stamped fenced.1 stays (fun m after => scope ▸ (survives m (by omega)).1) keeps

/-- The certified original runner records each recovery action's own
outcome. The worker clause uses only its specified per-launch availability. -/
theorem certifiedRecoveryRecords : CertifiedOriginal Temporal RecoveryRecords := by
  intro r input boot causal temporal
  exact recoveryRecordsOfAdmittedFenceCoverage r input boot causal temporal
    (admittedFenceCoverage r input boot causal temporal)

#print axioms certifiedRecoveryRecords

#print axioms admittedFenceCoverage
end Engine.V7.Contracts.Proofs.R9ARecovery
