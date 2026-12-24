import Engine.Proofs.R12a2.StaleRelease

namespace Engine.V7.Contracts.Proofs.R12a2

/-- Both close rows use the same unconditional terminal property under the
approved Dispatch and Envoy service premises. -/
theorem originalCloseOfR9C (terminal : R9C) : CertifiedOriginal Temporal (fun r _ => r9C r) := by
  intro r input boot causal temporal
  exact terminal r input boot causal ⟨temporal.2.1, temporal.2.2.1⟩

theorem originalGrantOfR9 (acts : R9A) (working : R9B) (safe : CertifiedOriginal Temporal GrantSafe) :
    CertifiedOriginal Temporal GrantProgress := by
  intro r input boot causal temporal
  exact ⟨(acts r input boot causal temporal).1, (working r input boot causal temporal).1,
    safe r input boot causal temporal⟩

theorem originalDirectWorkingOfR9 (working : R9B)
    (safe : CertifiedOriginal Temporal (fun r _ => FirstTurnSafe r)) :
    CertifiedOriginal Temporal DirectWorking := by
  intro r input boot causal temporal
  exact ⟨(working r input boot causal temporal).1, safe r input boot causal temporal⟩

theorem originalRecoveryOfR9 (acts : R9A) (working : R9B) : CertifiedOriginal Temporal SessionRecovery := by
  intro r input boot causal temporal
  have a := (acts r input boot causal temporal).1
  have b := (working r input boot causal temporal).1
  exact ⟨a.1, a.2.1, a.2.2.1, b.2.2.2.1, a.2.2.2.2.2.2.2.1, a.2.2.2.2.2.2.2.2⟩

theorem originalReleaseOfR9 (acts : R9A) (working : R9B) : CertifiedOriginal Temporal ReleaseProgress := by
  intro r input boot causal temporal
  have a := acts r input boot causal temporal
  exact ⟨(working r input boot causal temporal).1, a.2.1, a.1.2.1, a.1.1⟩

theorem staleCompletionControlOfR9 (acts : R9A) (working : R9B) : r12_13_staleCompletion :=
  staleCompletionControlOfReleaseProgress (originalReleaseOfR9 acts working)

#print axioms originalCloseOfR9C
#print axioms originalGrantOfR9
#print axioms originalDirectWorkingOfR9
#print axioms originalRecoveryOfR9
#print axioms originalReleaseOfR9
#print axioms staleCompletionControlOfR9

end Engine.V7.Contracts.Proofs.R12a2
