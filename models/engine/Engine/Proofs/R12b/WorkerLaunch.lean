import Engine.Proofs.R12b.GitShutdown
import Engine.Proofs.R12b.WorkerRequest

noncomputable section

namespace Engine.V7.Proofs.R12b.WorkerTrace

open Engine.V6 Contracts TimedFleet
open GitTrace (sent activeIssue startKey)

def unsolicitedRules : Rules := { fleet := .startsUnrequestedWorker }

def workerId : SessionId := 9

def workerTicket : StartClock := ⟨startKey, .worker, 1⟩

private def reservation : Admission.Reservation := ⟨3, startKey, ⟨1, 0⟩, .needsGrant⟩

private theorem admitted : (fleet sent).hasAdmittedSlot startKey :=
  ⟨reservation, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

private def staged : TimedFleet.State := {
  sent.fleet with
  starts := put sent.fleet.starts workerId (some workerTicket)
  fleet := { sent.fleet.fleet with engine := { sent.fleet.fleet.engine with world := {
    (world sent) with daemon := { (world sent).daemon with
      attempts := put (world sent).daemon.attempts workerId (some ⟨startKey, .worker, .pending⟩) } } } } }

private theorem workerMove : Audit.MoveWith .startsUnrequestedWorker
    sent.fleet .daemon (.worker startKey workerId) staged :=
  .startsUnrequestedWorker _ _ _ activeIssue rfl rfl rfl (Or.inl rfl) (List.mem_cons_self ..) admitted
    ⟨0, rfl⟩ rfl rfl rfl

private theorem noRequest (req : V3.RequestKey) : (world sent).dispatch.work startKey.issue req = none := rfl

/-- After a real admission grant, the fault alone can stage worker 9. The
original relation requires a committed request even though the slot is already
admitted. -/
theorem workerFaultFork :
    sent.native.limits.isSome = true ∧ sent.fleet.current startKey ∧
    (fleet sent).hasAdmittedSlot startKey ∧ (world sent).daemon.attempts workerId = none ∧
    (∀ req, (world sent).dispatch.work startKey.issue req = none) ∧
    (∀ t, ¬ TimedFleet.Step sent.fleet .daemon (.worker startKey workerId) t) ∧
    ∃ t, Audit.MoveWith .startsUnrequestedWorker sent.fleet .daemon (.worker startKey workerId) t ∧
      t.pending workerId workerTicket := by
  refine ⟨rfl, ⟨activeIssue, rfl, rfl, Or.inl rfl⟩, admitted, rfl, noRequest, ?_, staged, workerMove,
    rfl, rfl, rfl⟩
  intro t move
  obtain ⟨req, work, found, _, _⟩ := Audit.workerIntentUsesRequestedWork move
  rw [noRequest req] at found
  cases found

#print axioms workerFaultFork

end Engine.V7.Proofs.R12b.WorkerTrace
