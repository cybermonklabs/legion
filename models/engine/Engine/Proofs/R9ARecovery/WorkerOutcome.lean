import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem readyKeepsEmittedTurn (f : TimedFleet.State) (attempt : SessionId)
    (ticket : StartClock) (after : World) (turn : WorkerTurn)
    (emitted : after.daemon.workerOutbox = turn :: (NativeDuties.world f).daemon.workerOutbox) :
    (NativeDuties.world (NativeTiming.acceptReady f attempt ticket after)).daemon.workerOutbox =
      turn :: (NativeDuties.world f).daemon.workerOutbox := by
  unfold NativeTiming.acceptReady
  split <;> exact emitted

private theorem readyEdgeEmits {rules : Rules} {s t : RuleRunner.State} {p event id}
    {turn : WorkerTurn} (move : RuleRunner.Step rules s p event t)
    (label : event = .acceptReady id ∨ event = .recoverReady id)
    (pending : (world s).daemon.attempts id = some ⟨turn.key, .worker, .pending⟩)
    (ticket : (world s).daemon.workerTickets id = some turn) :
    (world t).daemon.workerOutbox = turn :: (world s).daemon.workerOutbox := by
  rcases label with rfl | rfl <;> cases move <;>
    exact readyKeepsEmittedTurn _ _ _ _ _ (Move.readyDispatchesWorkerTurn (by assumption) pending ticket)

/-- Accepted or recovered ready emits the work recorded on that exact
worker ticket. A send on its own is not a committed worker action. -/
theorem nativeReadyRecordsWorkerAction (r : Runner Original) (input : InputTrace)
    (n issue attempt : Nat) (request : V3.RequestKey) (turn : WorkerTurn)
    (selected : r.event n = .acceptReady attempt ∨ r.event n = .recoverReady attempt)
    (scope : turn.key = ⟨issue, request.runEpoch⟩) (requestId : turn.request = request)
    (ticket : (world (r.state n)).daemon.workerTickets attempt = some turn)
    (pending : (world (r.state n)).daemon.attempts attempt = some ⟨turn.key, .worker, .pending⟩) :
    DispositionAt r (project r input) n n issue (.worker request) .committed := by
  have projectTurn : (world (r.state (n+1))).daemon.workerOutbox =
      turn :: (world (r.state n)).daemon.workerOutbox := by
    rcases selected with label | label
    · exact readyEdgeEmits (r.nativeStepAt n _ label (by intro a impossible; cases impossible))
        (Or.inl rfl) pending ticket
    · exact readyEdgeEmits (r.nativeStepAt n _ label (by intro a impossible; cases impossible))
        (Or.inr rfl) pending ticket
  exact ⟨turn, scope, requestId, projectTurn⟩

/-- The observed timeout, queue expiry, or refusal is itself the exact worker
outcome. No later availability condition is needed to classify it. -/
theorem observedWorkerFailureIsDisposition {rules : Rules} (r : Runner rules) (b : Boundary)
    (origin n issue attempt : Nat) (request : V3.RequestKey)
    (failed : WorkerFailureAt r b origin n issue request attempt) :
    DispositionAt r b origin n issue (.worker request) .failed := ⟨request, attempt, rfl, failed⟩

#print axioms nativeReadyRecordsWorkerAction
#print axioms observedWorkerFailureIsDisposition

end Engine.V7.Contracts.Proofs.R9ARecovery
