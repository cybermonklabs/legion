import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem readPreTicketCancellation {s t : RuleRunner.State} {p issue successor}
    (source : NativeDrain.CommittedWorker) (limits : Limits)
    (configured : s.native.limits = some limits)
    (move : RuleRunner.Step Original s p
      (.drain (.cancelWorkerReservation issue source.decision.work.worker source successor)) t) :
    p = .dispatch ∧ s.native.drain.workerCancellationEnabled s.fleet issue source.decision.work.worker source successor ∧
      let fence := (s.native.drain.ledger s.fleet issue).epoch
      (t.native.drain.ledger t.fleet issue).epoch = fence ∧
      t.native.drain.workerCancellations source.decision.work.worker = some ⟨source, fence, successor⟩ ∧
      match successor with
      | none => True
      | some id =>
        (world t).dispatch.obligations id = some source.clock ∧
        t.native.dutyDrain.inherited (issue, fence - 1, .work id) =
          some ((.workDecision, source.obligation), ⟨source.clock.key, source.clock.since, source.clock.deadline, none⟩) ∧
        (source.nudge.isSome → t.native.dutyDrain.workerNudges (issue, id) =
          some ⟨source.decision.work.worker, source, fence, none⟩) := by
  cases move
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  expose_names
  have enabled : s.native.drain.workerCancellationEnabled s.fleet issue source.decision.work.worker source successor := by assumption
  refine ⟨rfl, enabled, ?_⟩
  cases successor with
  | none => exact ⟨rfl, by simp [put], trivial⟩
  | some id =>
    have reservation := enabled.2.2.2.2.2
    have ownership := reservation.2.2.2.2.2
    have successorGuard := ownership.2.2.2.2.2
    have missing : (world s).daemon.nudged id = none := successorGuard.2.2.2.2
    refine ⟨rfl, by simp [put], ?_, ?_, ?_⟩
    · simp [world, NativeDrain.writeWorkerRedecision, NativeDrain.writeObligation, NativeDrain.world, put]
    · cases stamp : source.nudge <;>
        simp [RuleRunner.Rules.afterNativeDutyDrain, configured, Original, NativeDutyDrain.State.seedWorkerNudge,
          NativeDutyDrain.State.inherit, NativeDutyDrain.source, NativeDrain.writeWorkerRedecision,
          NativeDrain.writeObligation, NativeDuties.world, NativeDrain.world, missing, stamp, put]
    · intro pending
      cases stamp : source.nudge with
      | none => rw [stamp] at pending; cases pending
      | some value =>
        simp [RuleRunner.Rules.afterNativeDutyDrain, configured, Original, NativeDutyDrain.State.seedWorkerNudge,
          stamp, put]

/-- The real Dispatch cancellation of the reserved attempt classifies only
its exact pre-ticket worker action. The successor is still uninstalled. -/
theorem preTicketCancellationDisposesExactWorker (r : Runner Original) (input : InputTrace)
    (origin n issue : Nat) (req : V3.RequestKey) (source : NativeDrain.CommittedWorker) (succ : Option Nat)
    (later : origin ≤ n) (request : source.decision.request = req)
    (registered : (world (r.state origin)).dispatch.work issue req = some source.decision.work)
    (label : r.event n = .drain (.cancelWorkerReservation issue source.decision.work.worker source succ))
    {limits : Limits} (configured : (r.state n).native.limits = some limits) :
    DispositionAt r (project r input) origin n issue (.worker req) .cancelled := by
  have move := r.nativeStepAt n _ label (by intro a impossible; cases impossible)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  obtain ⟨owner, actual, epoch, written, lineage⟩ := readPreTicketCancellation source limits configured move
  exact Or.inr (Or.inr ⟨req, rfl, later, owner, source, succ, request, registered,
    ⟨succ, label, actual⟩, epoch, written, lineage⟩)

#print axioms preTicketCancellationDisposesExactWorker

end Engine.V7.Contracts.Proofs.R9ARecovery
