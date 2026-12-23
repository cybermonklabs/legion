import Engine.Proofs.R9A.Reports
import Engine.Proofs.R9ARecovery.DecisionControl
import Engine.Proofs.R9ARecovery.DecisionEffect
import Engine.Proofs.R9ARecovery.FailureGate
import Engine.Proofs.R9ARecovery.FailureHistory
import Engine.Proofs.R9ARecovery.FailureWrite
import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.R9ARecovery.AskCutover

namespace Engine.V7.Contracts.Proofs.R9ARecovery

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

end Engine.V7.Contracts.Proofs.R9ARecovery
