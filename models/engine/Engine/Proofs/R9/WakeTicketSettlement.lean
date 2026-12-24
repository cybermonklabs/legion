import Engine.Proofs.R9A.SubmittedProgress
import Engine.Proofs.R9.WakePendingResult
import Engine.Proofs.R9.WakeAnswerSource

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- Once the unsent queue phase has an exit, use the existing exact settlement
proof. For a sent ticket no admission, launch, or availability premise is needed. -/
theorem pendingTicketSettlesAtExactCut (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket)
    (exits : PendingStart (r.state n) id ticket → ∃ j ≥ n, ¬ PendingStart (r.state j) id ticket) :
    ∃ k ≥ n, (timed (r.state k)).pending id ticket ∧ StartSettled r (project r input) k id ticket := by
  cases sent : (timed (r.state n)).sent id with
  | none =>
    have queued : PendingStart (r.state n) id ticket := ⟨pending.1, sent, pending.2⟩
    exact (R9A.leavingUnsentQueueSettlesAtExactCut r input boot causal service configured n id ticket
      queued (exits queued)).2
  | some mark =>
    cases mark
    exact R9A.sentPendingSettlesAtExactCut r input boot causal service configured n id ticket pending sent

/-- A ticket pending now was pending at every earlier cut after its one
actual write. Its attempt cannot revert from running or ended. -/
theorem pendingSinceWrite (r : Runner Original) (boot : Boots r) (birth n id : Nat)
    (ticket : StartClock) (written : StartWritten r birth id ticket)
    (queued : (timed (r.state n)).pending id ticket) :
    ∀ j, birth < j → j ≤ n → (timed (r.state j)).pending id ticket := by
  intro j born prior
  have exactTicket := R9A.startTicketPersists r (birth + 1) id ticket written.2.1 j born
  obtain ⟨attempt, found, key, role⟩ :=
    R9A.attemptIdentityPersists r (birth + 1) id _ written.2.2 j born
  have phase : attempt.phase = .pending := by
    by_cases pending : attempt.phase = .pending
    · exact pending
    · obtain ⟨after, stored, notPending⟩ := R9A.nonpendingAttemptNeverPending r j id attempt found pending n prior
      exact (notPending (congrArg Attempt.phase (Option.some.inj (stored.symm.trans queued.2.2)))).elim
  have exactAttempt : attempt = ⟨ticket.key, ticket.role, .pending⟩ := by
    cases attempt
    simp_all
  refine ⟨exactTicket, bootedPendingResultsEmpty r boot j id attempt found phase, ?_⟩
  rw [← exactAttempt]
  exact found

/-- The unsent bit cannot be cleared by replay, so the same history also
stays unsent when the ticket has not yet been sent. -/
theorem pendingUnsentSinceWrite (r : Runner Original) (boot : Boots r) (birth n id : Nat)
    (ticket : StartClock) (written : StartWritten r birth id ticket)
    (queued : PendingStart (r.state n) id ticket) :
    ∀ j, birth < j → j ≤ n → PendingStart (r.state j) id ticket := by
  intro j born prior
  have pending := pendingSinceWrite r boot birth n id ticket written ⟨queued.1, queued.2.2⟩ j born prior
  have unsent : (timed (r.state j)).sent id = none := by
    cases bit : (timed (r.state j)).sent id with
    | none => rfl
    | some mark =>
      cases mark
      cases queued.2.1.symm.trans (R9A.sentBitPersists r j id bit n prior)
  exact ⟨pending.1, unsent, pending.2⟩

#print axioms pendingSinceWrite

/-- The approved settlement trigger yields the exact pending-to-settled
edge at or after the queried cut. A recorded invalidation does not need
joint launch availability. -/
theorem settlementDueHasExactCut (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket)
    (due : SettlementDue r (project r input) n id ticket) :
    ∃ k ≥ n, (timed (r.state k)).pending id ticket ∧ StartSettled r (project r input) k id ticket := by
  apply pendingTicketSettlesAtExactCut r input boot causal service configured n id ticket pending
  intro queued
  obtain ⟨birth, earlier, written⟩ := R9A.startTicketOrigin r boot n id ticket pending.1
  have submitted := R9A.writtenStartWasSubmitted r (project r input) limits configured birth id ticket written
  have trigger : JointLaunchAvailability r (project r input) (.send id ticket) ∨
      ∃ m > birth, StartNoLongerOwed r (project r input) m id ticket.key := by
    rcases due with sent | joint | ⟨m, later, _, invalid⟩
    · cases queued.2.1.symm.trans sent
    · exact Or.inl joint
    · exact Or.inr ⟨m, Nat.lt_of_lt_of_le earlier later, invalid⟩
  obtain ⟨k, after, lost⟩ := R9A.submittedStartLeavesQueueOrInvalidated r input boot service configured
    birth id ticket submitted trigger
  have later : n ≤ k := by
    by_cases early : k ≤ n
    · exact (lost (pendingUnsentSinceWrite r boot birth n id ticket written queued k after early)).elim
    · omega
  exact ⟨k, later, lost⟩

/-- The ticket's own settlement cannot reset or delete the prior answer
record or substitute an answer to another ask. -/
theorem wakeAnswerDebtAtSettlement (r : Runner Original) (n k owed ask : Nat) (key : EscalationKey)
    (record : OwedRecord) (later : n ≤ k)
    (source : (r.state n).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state n)).dispatch.obligations owed = some record) :
    (r.state (k + 1)).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state (k + 1))).dispatch.obligations owed = some record := by
  have next := Nat.le_trans later (Nat.le_succ k)
  exact ⟨sourceRecordPersists r n owed (.answer ask, key) source (k + 1) next,
    (recordedWakeRowsPersist r n (k + 1) next).2.2 owed record stored⟩

#print axioms settlementDueHasExactCut
#print axioms wakeAnswerDebtAtSettlement

#print axioms pendingTicketSettlesAtExactCut
#print axioms pendingUnsentSinceWrite

end Engine.V7.Contracts.Proofs.R9
