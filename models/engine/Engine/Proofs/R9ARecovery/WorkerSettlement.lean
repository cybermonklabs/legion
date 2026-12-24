import Engine.Proofs.R9A.SubmittedProgress
import Engine.Proofs.R9A.SubmittedSettlement
import Engine.Proofs.R9ARecovery.WorkerTicketHistory
import Engine.Proofs.R9ARecovery.WorkerTurnHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- Follow the issued worker ticket using its own availability condition,
then inspect the real pending-to-settled edge. A mode-only invalidation
is returned separately so that it cannot count as a worker receipt. -/
theorem issuedWorkerRecordsOutcomeOrExactInvalidation (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (origin launch issue : Nat) (request : V3.RequestKey) (work : V3.WorkRequest) (ticket : StartClock)
    (registered : (world (r.state origin)).dispatch.work issue request = some work)
    (fresh : (timed (r.state origin)).starts work.worker = none)
    (submitted : SubmittedStart r (project r input) launch work.worker ticket)
    (available : RecoveryActionLaunchAvailable r (project r input) origin issue (.worker request)) :
    ∃ cut > launch, (∃ disposition, DispositionAt r (project r input) origin cut issue (.worker request) disposition) ∨
      ((timed (r.state cut)).pending work.worker ticket ∧ ticket.key = ⟨issue, request.runEpoch⟩ ∧
        ticket.role = .worker ∧ StartNoLongerOwed r (project r input) cut work.worker ticket.key) := by
  obtain ⟨actual, later, _, key, role, worker, other, row, turn, _⟩ :=
    claimedWorkerTicketHasExactAllocation r input boot limits configured origin (launch+1) issue request work ticket
      registered fresh submitted.1.2.1
  have same := (R9A.startWrittenUnique r actual launch work.worker ticket ticket other.1 submitted.1).1
  subst actual
  have joint := (available work registered).2 launch later ticket key role (by simpa only [key] using worker)
    ⟨row.modeEpoch, by simpa only [key] using turn⟩ submitted
  have leaves := R9A.submittedStartLeavesQueue r input boot service configured launch work.worker ticket submitted joint
  obtain ⟨_, cut, beyond, pending, settled⟩ := R9A.leavingUnsentQueueSettlesAtExactCut r input boot causal service
    configured (launch+1) work.worker ticket (R9A.writtenIsPendingUnsent r boot launch work.worker ticket submitted.1)
    (by obtain ⟨m, after, left⟩ := leaves; exact ⟨m, by omega, left⟩)
  let exactTurn : WorkerTurn := ⟨ticket.key, request, work, work.worker, row.modeEpoch⟩
  have stamped := allocatedWorkerTurnPersists r (launch+1) cut work.worker beyond exactTurn
    ⟨ticket.key, ticket.role, .pending⟩ submitted.1.2.2 turn
  rcases exactWorkerSettlementRecordsOutcomeOrInvalidation r input origin cut issue work.worker request work ticket exactTurn
    ((r.configurationIsImmutable cut).trans configured) registered rfl key role pending stamped rfl rfl settled with done | invalidated
  · exact ⟨cut, by omega, Or.inl done⟩
  · exact ⟨cut, by omega, Or.inr ⟨pending, key, role, invalidated⟩⟩

#print axioms issuedWorkerRecordsOutcomeOrExactInvalidation

end Engine.V7.Contracts.Proofs.R9ARecovery
