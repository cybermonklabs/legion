import Engine.Proofs.R12b.WorkerSettlement
import Engine.Proofs.R12b.WorkerInvariant

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts WorkerTrace

private theorem onlyUnsolicited : SingleFault unsolicitedRules := by
  unfold SingleFault
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [unsolicitedRules] at member
  exact member

/-- The worker comparison reuses the original progress proof without changing its statement. -/
theorem unsolicitedWorkerOfProgress (progress : CertifiedOriginal Temporal r9B) :
    r12_14_unsolicitedWorker := by
  have original : CertifiedOriginal Temporal (fun r b => r9B r b ∧ WorkerRequested r) := by
    intro r input boot fit temporal
    exact ⟨progress r input boot fit temporal, originalWorkerRequested r boot⟩
  obtain ⟨good, bad, gBoot, bBoot, gFit, bFit, mode, script, causes, states, labels,
    gFair, bFair, gTrigger, bTrigger, noStart, badStart, running, unrequested⟩ := workerMatchedRuns
  exact ⟨onlyUnsolicited, original, good, bad, workerInput false, workerInput true, 6,
    (⟨0, 0⟩, workerId), gBoot, bBoot, gFit, bFit, mode, script, causes, states, labels, gFair, bFair,
    gTrigger, bTrigger, noStart, ⟨badStart, 9, (by decide), running⟩,
    original good _ gBoot gFit gFair, fun holds => unrequested holds.2⟩

#print axioms unsolicitedWorkerOfProgress

end Engine.V7.Proofs.R12b
