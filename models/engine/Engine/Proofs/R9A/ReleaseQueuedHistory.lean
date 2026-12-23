import Engine.Proofs.R9A.AttemptDebt
import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.EndedFrame
import Engine.Proofs.R9A.SubmittedProgress

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem writeKeepsResult {α : Type} {rows : Table SessionId α} {id : SessionId}
    (stored : rows id ≠ none) (next : SessionId) (result : α) :
    put rows next (some result) id ≠ none := by
  by_cases same : id = next
  · subst next
    simp [put]
  · simpa [put, same] using stored

private theorem timedKeepsResult {s t : TimedFleet.State} {p e id}
    (step : TimedFleet.Step s p e t) (stored : s.results id ≠ none) : t.results id ≠ none := by
  cases step <;> try solve | exact stored | exact writeKeepsResult stored _ _
  case base => rw [afterBaseResults]; exact stored

private theorem observedKeepsResult {s t : TimedFleet.State} {e id}
    (step : AdmissionControls.DispatchObservation s e t) (stored : s.results id ≠ none) :
    t.results id ≠ none := by
  cases step <;> exact stored

private theorem finalizationKeepsResult {flag z s p e next t id}
    (step : NativeFinalization.StepWith flag z s p e next t) (stored : s.results id ≠ none) :
    t.results id ≠ none := by
  cases step <;> try exact stored
  · unfold NativeFinalization.observeOpenFleet; split <;> exact stored
  · unfold NativeFinalization.recordFleet; split <;> exact stored

private theorem nativeKeepsResult {s t : RuleRunner.State} {p e id}
    (step : RuleRunner.Step Original s p e t) (stored : s.fleet.results id ≠ none) : t.fleet.results id ≠ none := by
  cases step <;> try solve | exact stored | exact writeKeepsResult stored _ _
  case fleet => exact timedKeepsResult (Audit.originalStep (by assumption)) stored
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedKeepsResult (by assumption) stored
    | exact observedKeepsResult (by assumption) stored
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact stored
    | exact timedKeepsResult (by assumption) stored
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with move | ⟨_, seen⟩
    · exact timedKeepsResult move stored
    · exact observedKeepsResult seen stored
  case applyStop =>
    expose_names
    cases found : s.fleet.fleet.engine.world.daemon.attempts id with
    | none => simpa [NativeTiming.applyStop, found] using stored
    | some a =>
      by_cases eligible : NativeTiming.retires (Original.stopFromView s stop) a ∧ a.phase = .pending
      · simp [NativeTiming.applyStop, found, eligible]
      · simpa [NativeTiming.applyStop, found, eligible] using stored
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact stored
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact stored
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | exact stored | exact writeKeepsResult stored _ _ | contradiction
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact stored
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact stored
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact stored
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationKeepsResult actual stored
    · exact stored
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact stored
    case delivery => contradiction
    case finalized =>
      have frame := finalizationKeepsResult ‹NativeFinalization.Step _ _ _ _ _ _› stored
      exact frame
  case finalization => exact finalizationKeepsResult (by assumption) stored
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsResult (Audit.originalStep (by assumption)) stored
    · exact stored
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case retireOlder =>
    unfold NativeTiming.retireOlder
    split <;> first | exact stored | exact writeKeepsResult stored _ _

private theorem resultNeverClears (r : Runner Original) (n m id : Nat) (after : n ≤ m)
    (stored : (timed (r.state n)).results id ≠ none) : (timed (r.state m)).results id ≠ none := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d with
  | zero => exact stored
  | succ d prior =>
    rw [← Nat.add_assoc]
    cases sender : r.senderEvent (n+d) with
    | some action =>
      change (r.state (n+d+1)).fleet.results id ≠ none
      rw [((r.senderMoveAt (n+d) action).mp sender).2.1]
      exact prior
    | none =>
      have valid := r.valid (n+d)
      rw [sender] at valid
      exact nativeKeepsResult (by simpa only [Runner.policy, ite_self] using valid.1) prior

/-- An exact still-pending ticket has never had an intervening send,
settlement result, or nonpending attempt phase after its original write. -/
theorem pendingTicketHistory (r : Runner Original) (boot : Boots r) (before last id : Nat) (ticket : StartClock)
    (written : StartWritten r before id ticket) (pending : PendingStart (r.state last) id ticket)
    (k : Nat) (after : before < k) (earlier : k ≤ last) : PendingStart (r.state k) id ticket := by
  have stored := startTicketPersists r (before+1) id ticket written.2.1 k after
  have unsent : (timed (r.state k)).sent id = none := by
    cases sent : (timed (r.state k)).sent id with
    | none => rfl
    | some token =>
      cases token
      cases pending.2.1.symm.trans (sentBitPersists r k id sent last earlier)
  have fresh : (timed (r.state k)).results id = none := Classical.byContradiction fun wrote =>
    resultNeverClears r k last id earlier wrote pending.2.2.1
  obtain ⟨a, known, exactKey, exactRole⟩ := storedStartHasExactAttempt r boot k id ticket stored
  have phase : a.phase = .pending := by
    apply Classical.byContradiction
    intro nonpending
    obtain ⟨b, still, noPending⟩ := nonpendingAttemptNeverPending r k id a known nonpending last earlier
    cases Option.some.inj (still.symm.trans pending.2.2.2)
    exact noPending rfl
  refine ⟨stored, unsent, fresh, ?_⟩
  obtain ⟨key, role, status⟩ := a
  change key = ticket.key at exactKey
  change role = ticket.role at exactRole
  change status = .pending at phase
  rw [← exactKey, ← exactRole, ← phase]
  exact known

/-- Exact launch availability at an arbitrary pending cut forces that same
queue entry to leave pending at or after that cut. -/
theorem pendingEventuallyLeavesQueue (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (begin id : Nat) (ticket : StartClock) (pending : PendingStart (r.state begin) id ticket)
    (joint : JointLaunchAvailability r (project r input) (.send id ticket)) :
    ∃ m ≥ begin, ¬ PendingStart (r.state m) id ticket := by
  obtain ⟨before, earlier, written⟩ := startTicketOrigin r boot begin id ticket pending.1
  obtain ⟨m, after, left⟩ := submittedStartLeavesQueue r input boot service cfg before id ticket
    (writtenStartWasSubmitted r (project r input) limits cfg before id ticket written) joint
  refine ⟨m, ?_, left⟩
  apply Classical.byContradiction
  intro tooEarly
  exact left (pendingTicketHistory r boot before begin id ticket written pending m after (by omega))

#print axioms pendingTicketHistory
#print axioms pendingEventuallyLeavesQueue

end Engine.V7.Contracts.Proofs.R9A
