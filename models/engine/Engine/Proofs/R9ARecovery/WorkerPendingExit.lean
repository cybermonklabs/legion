import Engine.Proofs.R9A.SentExitSettlement
import Engine.Proofs.R9A.SubmittedSettlement
import Engine.Proofs.R9ARecovery.FirstFence
import Engine.Proofs.R9ARecovery.WorkerOutcome
import Engine.Proofs.R9ARecovery.WorkerTurnHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem stepHasOlderRun (r : Runner Original) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (label : r.event n = .retireOlder id) :
    ¬ (timed (r.state n)).current ticket.key := by
  have edge := r.nativeStepAt n _ label (by intro action impossible; cases impossible)
  obtain ⟨_, attempt, x, read, found, older, _, _⟩ := edge.retireOlderEffect
  have exactAttempt := Option.some.inj (read.symm.trans pending.2.2)
  subst attempt
  have earlier : ticket.key.epoch < x.row.basis.epoch := by
    rcases older with earlier | stale
    · exact earlier
    · cases stale.2.1
  intro current
  obtain ⟨row, known, scope, _⟩ := current
  have same := Option.some.inj (known.symm.trans found)
  subst row
  exact (Nat.ne_of_lt earlier) (congrArg EscalationKey.epoch scope)

private theorem timeoutLabelWasSent (r : Runner Original) (n id : Nat) {limits : Limits}
    (cfg : (r.state n).native.limits = some limits) (label : Seen r n (.timeout id)) :
    (timed (r.state n)).sent id = some () := by
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action impossible
    change timedEvent (r.event n) = some (.timeout id) at label
    rw [impossible] at label
    cases label)
  have rules : r.policy n = Original := by simp [Runner.policy]
  rw [rules] at step
  exact R9A.timeoutRequiresSent cfg step label

/-- The actual ticket's first departure from pending is a receipt, a
failure, an exact daemon cancellation, or a genuine run replacement.
An invalidation inferred only from the mode number is not a departure. -/
theorem firstPendingExitRecordsWorkerOutcome (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (origin launch finish issue : Nat) (request : V3.RequestKey) (work : V3.WorkRequest) (ticket : StartClock)
    (claimed : (world (r.state origin)).dispatch.work issue request = some work)
    (current : (timed (r.state origin)).current ⟨issue, request.runEpoch⟩)
    (later : origin ≤ launch) (after : launch+1 ≤ finish)
    (scope : ticket.key = ⟨issue, request.runEpoch⟩) (role : ticket.role = .worker)
    (mode : Nat) (written : StartWritten r launch work.worker ticket)
    (turn : (world (r.state (launch+1))).daemon.workerTickets work.worker = some ⟨ticket.key, request, work, work.worker, mode⟩)
    (gone : ¬ (timed (r.state finish)).pending work.worker ticket) :
    ∃ cut > launch, cut < finish ∧ ∃ disposition, DispositionAt r (project r input) origin cut issue (.worker request) disposition := by
  let id := work.worker
  obtain ⟨k, afterBirth, bound, notPending, first⟩ := earliestAtMost
    (fun m => ¬ (timed (r.state m)).pending id ticket) (launch+1) finish ⟨finish, after, Nat.le_refl _, gone⟩
  have atBirth := R9A.writtenIsPendingUnsent r boot launch id ticket written
  have began : (timed (r.state (launch+1))).pending id ticket := ⟨atBirth.1, atBirth.2.2⟩
  have strict : launch+1 < k := by
    by_cases same : launch+1 = k
    · exact (notPending (same ▸ began)).elim
    · omega
  let cut := k-1
  have pending : (timed (r.state cut)).pending id ticket :=
    Classical.byContradiction (first cut (by omega) (by omega))
  have exit : R9A.PendingExit id ticket (r.event cut) := by
    rcases R9A.pendingOrExactExit r cut id ticket pending with stays | exit
    · exact (notPending ((by omega : cut+1 = k) ▸ stays)).elim
    · exact exit
  have obsolete (no : ¬ (timed (r.state cut)).current ticket.key) :
      DispositionAt r (project r input) origin cut issue (.worker request) .obsolete := by
    rw [scope] at no
    rcases currentRunHasCurrentOrReplacement r origin cut ⟨issue, request.runEpoch⟩ (by omega) current with still | replaced
    · exact (no still).elim
    · exact ⟨_, rfl, replaced⟩
  have runtime (label : Seen r cut (.timeout id) ∨ Seen r cut (.runtimeRefused id)) :
      DispositionAt r (project r input) origin cut issue (.worker request) .failed := by
    obtain ⟨ended, observed⟩ := R9A.observedStartFailureWritesOutcome r cut id ticket pending.1 label
    have sent := label.elim (timeoutLabelWasSent r cut id ((r.configurationIsImmutable cut).trans configured))
      (R9A.runtimeRefusalWasSent r cut id)
    exact ⟨request, id, rfl, work, ticket, claimed, rfl, pending.1, scope, role, pending.2.1,
      by simpa only [role] using ended, Or.inr ⟨sent, observed⟩⟩
  refine ⟨cut, by omega, by omega, ?_⟩
  rcases exit with ⟨event, label, exact⟩ | expired | older | ⟨stop, applied, retires⟩ | ⟨object, cancel⟩
  · rcases exact with rfl | rfl | rfl | rfl
    · have exactTurn : (world (r.state cut)).daemon.workerTickets id = some ⟨ticket.key, request, work, id, mode⟩ :=
        allocatedWorkerTurnPersists r (launch+1) cut id (by omega) _ _ written.2.2 turn
      have live : (world (r.state cut)).daemon.attempts id = some ⟨ticket.key, .worker, .pending⟩ := by
        simpa only [role] using pending.2.2
      exact ⟨.committed, configuredWorkerConnectionCommits r input origin cut issue id request
        ⟨ticket.key, request, work, id, mode⟩ ((r.configurationIsImmutable cut).trans configured) label scope rfl exactTurn live⟩
    · exact ⟨.failed, runtime (Or.inl label)⟩
    · exact ⟨.failed, runtime (Or.inr label)⟩
    · exact ⟨.obsolete, obsolete (R9A.observedRetirementRequiresObsoleteRun r cut id ticket pending.1 label)⟩
  · obtain ⟨actual, unsent, _, due, _, ended⟩ := R9A.observedQueueExpiryWritesExactOutcome r input cut id expired
    have same := Option.some.inj (unsent.1.symm.trans pending.1)
    subst actual
    exact ⟨.failed, request, id, rfl, work, ticket, claimed, rfl, pending.1, scope, role, pending.2.1,
      by simpa only [role] using ended, Or.inl ⟨expired, unsent.2.1, due⟩⟩
  · exact ⟨.obsolete, obsolete (stepHasOlderRun r cut id ticket pending older)⟩
  · exact ⟨.obsolete, obsolete (R9A.appliedStopAlreadyInvalidates r input boot causal cut stop _ applied retires)⟩
  · exact ⟨.cancelled, Or.inl ⟨request, work, rfl, claimed, object, cancel⟩⟩

#print axioms firstPendingExitRecordsWorkerOutcome

end Engine.V7.Contracts.Proofs.R9ARecovery
