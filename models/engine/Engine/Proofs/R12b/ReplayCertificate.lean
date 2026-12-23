import Engine.Proofs.R12b.ReplayOriginal

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet ReplayTrace

/-- The progress certificate and replay frame proofs establish independent conjuncts. -/
theorem replayOfProgress (progress : CertifiedOriginal Temporal r9B) :
    CertifiedOriginal Temporal replay := by
  intro run input boots fit fair
  exact ⟨progress run input boots fit fair, originalReplayFrames run input fit⟩

private theorem onlySnapshotLoss : SingleFault { gap := .losesGapSnapshot } := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp at member
  exact member

/-- The full matched stop/resume comparison reuses the unchanged progress theorem. -/
theorem stopResumeOfProgress (progress : CertifiedOriginal Temporal r9B) : r12_18_stopResume := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  obtain ⟨good, bad, gBoot, bBoot, gFit, bFit, mode, script, causes, states, labels, gFair, bFair,
    gTrigger, bTrigger, ⟨gCursor, gReconnect, gSaved, gRead⟩, ⟨bCursor, bReconnect, bSaved, bRead⟩, violation⟩ :=
    stopResumeMatchedRuns merge
  exact ⟨onlySnapshotLoss, replayOfProgress progress, good, bad, input, input, 13, epochProbe,
    gBoot, bBoot, gFit, bFit, mode, script, causes, states, labels, gFair, bFair, gTrigger, bTrigger,
    ⟨5, gCursor, gReconnect, gSaved, gRead⟩, ⟨5, bCursor, bReconnect, bSaved, bRead⟩,
    replayOfProgress progress good input gBoot gFit gFair, violation⟩

#print axioms replayOfProgress
#print axioms stopResumeOfProgress

end Engine.V7.Proofs.R12b
