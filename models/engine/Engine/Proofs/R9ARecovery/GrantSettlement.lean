import Engine.Proofs.R9AReady.ResultFrame

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- One durable result eliminates the pending-start guard at both typed
addresses, permanently. The result, not the send receipt, is sufficient. -/
theorem recordedResultClearsStartAndGrant (r : Runner Original) (start id : Nat)
    (recorded : (timed (r.state start)).results id ≠ none) :
    ∀ m ≥ start, ∀ issue kind, NativeDrain.NoLiveStart (timed (r.state m)) issue (kind, id) := by
  intro m later issue kind _ ticket pending _
  exact R9AReady.resultRemainsRecorded r start id recorded m later pending.2.1

#print axioms recordedResultClearsStartAndGrant

end Engine.V7.Contracts.Proofs.R9ARecovery
