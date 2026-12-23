import Engine.Proofs.R9ARecovery.PreTicketOutcome
import Engine.Proofs.R9ARecovery.FirstFence

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def CancellationWriter (s : RuleRunner.State) (event : RuleRunner.Event) (attempt : Nat)
    (record : NativeDrain.WorkerCancellation) : Prop :=
  let issue := record.source.decision.key.issue
  event = .drain (.cancelWorkerReservation issue attempt record.source record.successor) ∧
    (s.native.drain.ledger s.fleet issue).epoch = record.fence ∧
    s.native.drain.workerCancellationEnabled s.fleet issue attempt record.source record.successor

private structure WorkerLedgerFrame (s t : RuleRunner.State) (event : RuleRunner.Event) : Prop where
  persists : ∀ worker, worker ∈ s.native.drain.committedWorkers → worker ∈ t.native.drain.committedWorkers
  changes : ∀ attempt record, s.native.drain.workerCancellations attempt ≠ some record →
    t.native.drain.workerCancellations attempt = some record → CancellationWriter s event attempt record

private theorem unchangedLedger {s t : RuleRunner.State} {event : RuleRunner.Event}
    (committed : t.native.drain.committedWorkers = s.native.drain.committedWorkers := by rfl)
    (cancelled : t.native.drain.workerCancellations = s.native.drain.workerCancellations := by rfl) :
    WorkerLedgerFrame s t event :=
  ⟨fun _ present => committed.symm ▸ present,
    fun attempt _ before after => (before ((congrFun cancelled attempt).symm.trans after)).elim⟩

private theorem afterFleetAddsCommitted (d : NativeDrain.State) (f g : TimedFleet.State) (e : TimedFleet.Event)
    (worker : NativeDrain.CommittedWorker) (present : worker ∈ d.committedWorkers) :
    worker ∈ (d.afterFleet f e g).committedWorkers := by
  unfold NativeDrain.State.afterFleet
  split
  · exact List.mem_cons_of_mem _ present
  · exact present

private theorem fleetLedgerFrame {s t : RuleRunner.State} {p e event}
    (move : RuleRunner.Step Original s p e t) (seen : e.capturedFleet = some event)
    (configured : s.native.limits.isSome = true) : WorkerLedgerFrame s t e := by
  have frame := (move.captureEdge configured seen).2.1
  refine ⟨fun worker saved => ?_, fun attempt record missing wrote => ?_⟩
  · rw [frame]
    exact afterFleetAddsCommitted _ _ _ _ worker saved
  · rw [frame] at wrote
    exact (missing wrote).elim

private theorem nativeLedgerFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p (.drain event) t) : WorkerLedgerFrame s t (.drain event) := by
  cases move
  expose_names
  cases move <;> try exact unchangedLedger
  case fleet => cases identified
  case cancelWorkerReservation =>
    expose_names
    refine ⟨fun _ saved => saved, ?_⟩
    intro query record missing wrote
    by_cases same : query = attempt
    · subst query
      have exactRecord : (⟨source, (s.native.drain.ledger s.fleet i).epoch, successor⟩ : NativeDrain.WorkerCancellation) = record :=
        Option.some.inj (by simpa [put] using wrote)
      subst record
      have scope : source.decision.key.issue = i := allowed.2.2.1
      subst i
      exact ⟨rfl, rfl, allowed⟩
    · exact (missing (by simpa [put, same] using wrote)).elim

private theorem followAttachedKeepsWorkers (s : NativeDrain.State) (f : TimedFleet.State) (issue : Nat)
    (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ((s.switchAttachedGrants f issue mode event).followAttached issue mode event).committedWorkers = s.committedWorkers ∧
    ((s.switchAttachedGrants f issue mode event).followAttached issue mode event).workerCancellations = s.workerCancellations := by
  unfold NativeDrain.State.followAttached
  have same : (s.switchAttachedGrants f issue mode event).committedWorkers = s.committedWorkers ∧
      (s.switchAttachedGrants f issue mode event).workerCancellations = s.workerCancellations := by
    cases event <;> try exact ⟨rfl, rfl⟩
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases mode.phase <;> exact ⟨rfl, rfl⟩
  split <;> exact same

private theorem afterAttachedKeepsWorkers (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue : Nat) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    (s.afterAttachedMode f issue mode event).drain.committedWorkers = s.drain.committedWorkers ∧
    (s.afterAttachedMode f issue mode event).drain.workerCancellations = s.drain.workerCancellations := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · exact followAttachedKeepsWorkers s.drain f issue mode event
  · exact ⟨rfl, rfl⟩

private theorem attachedLedgerFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p (.mode event) t) : WorkerLedgerFrame s t (.mode event) := by
  cases move
  expose_names
  have retained := afterAttachedKeepsWorkers s.native s.fleet issue t event
  exact unchangedLedger retained.1 retained.2

private theorem runnerWorkerLedgerFrame {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p e t) (configured : s.native.limits = some limits) : WorkerLedgerFrame s t e := by
  by_cases native : ∃ event, e = .drain event
  · obtain ⟨event, rfl⟩ := native
    exact nativeLedgerFrame move
  by_cases attached : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := attached
    exact attachedLedgerFrame move
  cases sampled : e.capturedFleet with
  | some event => exact fleetLedgerFrame move sampled (by rw [configured]; rfl)
  | none =>
    cases move <;> try exact unchangedLedger
    case mode => exact (attached ⟨_, rfl⟩).elim
    case drain => exact (native ⟨_, rfl⟩).elim
    case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
      cases (show some _ = (none : Option TimedFleet.Event) from sampled)
    case gap =>
      cases ‹GapControls.Event› <;> try cases sampled <;>
        simp only [RuleRunner.NativeState.captureGap, configured] <;> exact unchangedLedger
    case ingress => cases ‹RuleRunner.Ingress› <;> exact unchangedLedger
    case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact unchangedLedger

private theorem workerLedgerAt (r : Runner Original) (n : Nat) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) : WorkerLedgerFrame (r.state n) (r.state (n+1)) (r.event n) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact unchangedLedger
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact runnerWorkerLedgerFrame (by simpa [Runner.policy] using valid.1) ((r.configurationIsImmutable n).trans configured)

/-- Committed worker sources are durable. A later capture can add another
source but cannot remove the exact source of the reserved worker. -/
theorem committedWorkerSourcePersists (r : Runner Original) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n m : Nat) (later : n ≤ m) (worker : NativeDrain.CommittedWorker)
    (written : worker ∈ (r.state n).native.drain.committedWorkers) : worker ∈ (r.state m).native.drain.committedWorkers := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact written
  | succ k prior => exact (workerLedgerAt r (n+k) configured).persists worker prior

/-- An existing pre-ticket record comes from that exact cancellation
handler; the ledger cannot manufacture a cancellation on a later tick. -/
theorem workerCancellationHasActualWriter (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n attempt : Nat) (record : NativeDrain.WorkerCancellation)
    (saved : (r.state n).native.drain.workerCancellations attempt = some record) :
    ∃ m < n, CancellationWriter (r.state m) (r.event m) attempt record := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, empty⟩ := boot
    rw [empty] at saved
    cases saved
  | succ n previous =>
    by_cases old : (r.state n).native.drain.workerCancellations attempt = some record
    · obtain ⟨m, earlier, wrote⟩ := previous old
      exact ⟨m, Nat.lt_succ_of_lt earlier, wrote⟩
    · exact ⟨n, Nat.lt_succ_self n, (workerLedgerAt r n configured).changes attempt record old saved⟩

#print axioms committedWorkerSourcePersists
#print axioms workerCancellationHasActualWriter

end Engine.V7.Contracts.Proofs.R9ARecovery
