import Engine.Proofs.R9A.Reports
import Engine.Proofs.R9ARecovery.DecisionControl
import Engine.Proofs.R9ARecovery.DecisionEffect
import Engine.Proofs.R9ARecovery.FailureGate
import Engine.Proofs.R9ARecovery.FailureHistory
import Engine.Proofs.R9ARecovery.FailureWrite
import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.R9ARecovery.AskCutover
import Engine.Proofs.R9ARecovery.IssueFootprint
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R9ARecovery.DecisionService
import Engine.Proofs.R9ARecovery.DecisionWindow
import Engine.Proofs.R9ARecovery.DecisionOrigin
import Engine.Proofs.R9ARecovery.AuthorSlot
import Engine.Proofs.R9ARecovery.TerminalIntent
import Engine.Proofs.R9ARecovery.AskService
import Engine.Proofs.R9ARecovery.AskDrain
import Engine.Proofs.R9ARecovery.WorkerOutcome
import Engine.Proofs.R9ARecovery.DrainOutcome
import Engine.Proofs.R9ARecovery.DrainProgress
import Engine.Proofs.R9ARecovery.FirstFence
import Engine.Proofs.R9ARecovery.FenceSettlement
import Engine.Proofs.R9ARecovery.AskOrigin
import Engine.Proofs.R9ARecovery.AskRecovery
import Engine.Proofs.R9ARecovery.DecisionRecovery
import Engine.Proofs.R9ARecovery.CoverageAssembly
import Engine.Proofs.R9ARecovery.WorkerCommit
import Engine.Proofs.R9ARecovery.WorkerSettlement
import Engine.Proofs.R9ARecovery.PreTicketWindow
import Engine.Proofs.R9ARecovery.GrantSettlement
import Engine.Proofs.R9ARecovery.ExecutionGrantOrigin
import Engine.Proofs.R9ARecovery.OrdinaryCoverage
import Engine.Proofs.R9ARecovery.WorkerRecovery
import Engine.Proofs.R9A.StartProgress
import Engine.Proofs.R9A.WorkerFairness
import Engine.Proofs.R9ARecovery.DecisionAuthority
import Engine.Proofs.R9ARecovery.ReleaseExit
import Engine.Proofs.R9ARecovery.PreTicketOutcome
import Engine.Proofs.R9ARecovery.TransferHistory
import Engine.Proofs.R9ARecovery.DispositionOrigin

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- Real Dispatch sources and reports create the exact corresponding duty
atomically, before any service or replay argument about that duty. -/
theorem recoverySourcesRecordAtomically (r : Runner Original) (input : InputTrace) :
    SourceAtomic r (project r input) ∧ ReportAtomic r :=
  ⟨R9A.sourceAtomic r input, R9A.reportAtomic r⟩

#print axioms recoverySourcesRecordAtomically

/-- The intent belonging to a decided obligation is already present in the
run history, or is recorded at a later index. No endpoint receipt is used. -/
theorem recoveryDecisionsRecordIntents (r : Runner Original) (input : InputTrace) (boot : Boots r) :
    ∀ n issue id owed action, (world (r.state n)).dispatch.obligations id = some owed →
      owed.key.issue = issue → (world (r.state n)).dispatch.decided id ≠ none →
      (project r input).actionOf issue id action →
      (∃ m < n, (project r input).actionIntent m issue action) ∨
      ∃ m ≥ n, (project r input).actionIntent m issue action ∨ IssueReplaced r m owed.key := by
  intro n issue id owed _ _ _ decided belongs
  obtain ⟨m, seen⟩ := decidedActionHasIntent r input boot n issue id _ decided belongs
  rcases Nat.lt_or_ge m n with before | after
  · exact Or.inl ⟨m, before, seen⟩
  · exact Or.inr ⟨m, after, Or.inl seen⟩

#print axioms recoveryDecisionsRecordIntents

/-- In a certified configured execution, a failed worker start either opens
the duty under its exact failure sequence or is displaced by a real run
replacement. The recorded worker request supplies the original currency. -/
theorem recoveryWorkerFailureRecordsDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : DispatchService r) :
    ∀ n issue req m attempt, (project r input).actionIntent n issue (.worker req) → n ≤ m →
      WorkerFailureAt r (project r input) (n+1) m issue req attempt →
      let key : EscalationKey := ⟨issue, req.runEpoch⟩
      ∃ k ≥ m, IssueReplaced r k key ∨
        ∃ seq id owed, (project r input).failureSequence m attempt = some seq ∧
        (project r input).sourceCommit k = some (.session attempt seq, key, id) ∧
        (world (r.state (k+1))).dispatch.obligations id = some owed ∧ owed.key = key := by
  intro n issue req m attempt written later failed
  let key : EscalationKey := ⟨issue, req.runEpoch⟩
  by_cases moved : ∃ k ≥ m, IssueReplaced r k key
  · obtain ⟨k, after, replaced⟩ := moved
    exact ⟨k, after, Or.inl replaced⟩
  · obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    have limits : (r.state m).native.limits.isSome = true := by
      rw [r.configurationIsImmutable, configured]
      rfl
    have initial : (timed (r.state (n+1))).current key := writtenWorkerRequestStartsCurrent r input n issue req written
    have laterCurrent (k : Nat) (after : m+1 ≤ k) : (timed (r.state k)).current key := by
      rcases currentRunHasCurrentOrReplacement r (n+1) k key (by omega) initial with remains | replaced
      · exact remains
      · exact (moved ⟨k, by omega, replaced⟩).elim
    obtain ⟨sequence, recorded, saved, consumed⟩ :=
      configuredWorkerFailureWritesExactSequence r input boot (n+1) m issue attempt req limits failed
    have missing : (timed (r.state m)).results attempt = none := by
      obtain ⟨_, _, _, _, _, _, _, missing, _, _⟩ := failed
      exact missing
    have unused := noFailureHasNoConsumption r boot attempt m (missingStartResultHasNoFailureRow r boot attempt m missing)
    obtain ⟨k, after, id, owed, source, duty, same⟩ :=
      recordedCurrentFailureOpensExactDuty r input boot service configured (m+1) attempt sequence key
        saved (consumed.trans unused) laterCurrent
    exact ⟨k, by omega, Or.inr ⟨sequence, id, owed, recorded, source, duty, same⟩⟩

#print axioms recoveryWorkerFailureRecordsDuty

/-- Connect the independently proved recovery clauses. The fence
coverage argument is supplied by the finite native and legacy cut proofs. -/
theorem recoveryRecordsOfAdmittedFenceCoverage (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r) (covers : AdmittedFenceCoverage r) :
    RecoveryRecords r (project r input) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  obtain ⟨sources, reports⟩ := recoverySourcesRecordAtomically r input
  refine ⟨sources, reports, ?_, recoveryDecisionsRecordIntents r input boot, ?_,
    recoveryWorkerFailureRecordsDuty r input boot causal temporal.2.1⟩
  · intro n id key debt saved scope authored
    obtain ⟨m, later, result⟩ := recoveryAuthoredDecisionRecordsOutcome r boot temporal input.limits configured covers
      n id key debt saved scope authored
    refine ⟨m, later, ?_⟩
    rcases result with committed | obsolete | ⟨decision, exactKey, refused⟩ | drained
    · exact Or.inl committed
    · exact Or.inr (Or.inl obsolete)
    · obtain ⟨signed, transport, identity, reply, next, recorded, sourceKey⟩ := refused
      exact Or.inr (Or.inr (Or.inl ⟨decision, signed, transport, identity, reply, next, recorded, sourceKey.trans exactKey⟩))
    · exact Or.inr (Or.inr (Or.inr drained))
  · intro n issue action intent available
    cases action with
    | worker request =>
      exact workerIntentRecordsOutcome r input boot causal temporal input.limits configured covers n issue request intent available
    | terminal id => exact certifiedTerminalIntentReceivesDisposition r input boot causal temporal n issue id intent
    | ask id => exact askIntentRecordsOutcome r input boot temporal.2.1 input.limits configured covers n issue id intent
    | cancel id => exact False.elim intent

#print axioms recoveryRecordsOfAdmittedFenceCoverage

end Engine.V7.Contracts.Proofs.R9ARecovery
