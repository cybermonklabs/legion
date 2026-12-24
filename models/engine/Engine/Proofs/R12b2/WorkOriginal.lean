import Engine.Proofs.R9.R9C
import Engine.Proofs.R12b2.Report
import Engine.Proofs.R12b2.AskOnce
import Engine.Proofs.R12b2.WorkerActionOrigin

namespace Engine.V7.Contracts.Proofs.R12b2

/-- The original work record also needs the task-discharge and single-receipt
proofs. R9C and report provenance supply the other two components unchanged. -/
theorem originalWorkRecordOfReceipts (discharge : R9A)
    (receipts : CertifiedOriginal Temporal OncePerAction) : CertifiedOriginal Temporal WorkRecord := by
  intro r input boot causal temporal
  exact ⟨(discharge r input boot causal temporal).1,
    R9.certifiedR9C r input boot causal ⟨temporal.2.1, temporal.2.2.1⟩,
    receipts r input boot causal temporal,
    Engine.V7.Proofs.R12b2.originalReportCurrent r⟩

/-- A terminal occurrence is the first committed reply for its durable
request id. The reply cannot disappear or be written as fresh again. -/
theorem originalTerminalActionOnce (r : Runner Original) (input : InputTrace)
    {n m issue id : Nat}
    (one : (project r input).actionReceipt n issue (.terminal id))
    (two : (project r input).actionReceipt m issue (.terminal id)) : n = m := by
  have cannotRepeat {a b : Nat} (prior : a < b)
      (first : ActualCommit r a issue (.terminal id))
      (second : ActualCommit r b issue (.terminal id)) : False := by
    obtain ⟨req, sent, _, _, _, committed, _⟩ := first
    obtain ⟨_, _, _, _, pending, _, _⟩ := second
    have after := R9.terminalRequestPersists r a id req sent (a + 1) (Nat.le_succ _)
    have receipt := R9.terminalReplyPersists r (a + 1) id req .committed after committed b (Nat.succ_le_of_lt prior)
    rw [pending] at receipt
    cases receipt
  rcases Nat.lt_trichotomy n m with earlier | same | later
  · exact (cannotRepeat earlier one two).elim
  · exact same
  · exact (cannotRepeat later two one).elim

/-- Every observable action receipt in the unchanged runner is unique. -/
theorem originalOncePerAction : CertifiedOriginal Temporal OncePerAction := by
  intro r input boot _ _ n m issue action first second
  cases action with
  | worker req => exact Engine.V7.Proofs.R12b2.originalWorkerActionOnce r input boot first second
  | terminal id => exact originalTerminalActionOnce r input first second
  | ask id => exact Engine.V7.Proofs.R12b2.originalAskActionOnce r input first second
  | cancel id => exact False.elim first

#print axioms originalOncePerAction

#print axioms originalWorkRecordOfReceipts
#print axioms originalTerminalActionOnce

end Engine.V7.Contracts.Proofs.R12b2
