import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.SentPendingProgress
import Engine.Proofs.R9A.FreshStart

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

theorem writtenIsPendingUnsent (r : Runner Original) (boot : Boots r) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) : PendingStart (r.state (n + 1)) id ticket := by
  have noSend : (timed (r.state (n + 1))).sent id = none := by
    cases sent : (timed (r.state (n + 1))).sent id with
    | none => rfl
    | some token =>
      cases token
      obtain ⟨j, before, known, launched⟩ := startSendOrigin r boot (n+1) id ticket sent written.2.1
      by_cases earlier : j < n
      · have cannot := startTicketPersists r j id ticket known n (Nat.le_of_lt earlier)
        cases written.1.symm.trans cannot
      · have same : j = n := by omega
        subst j
        cases written.1.symm.trans known
  refine ⟨written.2.1, noSend, ?_, written.2.2⟩
  -- The timed start result is absent by inversion of the exact source edge.
  rw [launchResultsUnchanged r n id ticket.key (startWrittenHasLabel r n id ticket written)]
  exact (unusedTicketHasNoAttemptOrResult r boot n id written.1).2

theorem settledUnsentCannotRemainPending (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (before : PendingStart (r.state n) id ticket)
    (after : PendingStart (r.state (n+1)) id ticket)
    (settled : StartSettled r (project r input) n id ticket) : False := by
  rcases settled with connected | ⟨disposition, unsent⟩ | ⟨_, _, failed | refused⟩
  · cases before.2.1.symm.trans connected.2.1
  · rcases disposition with sent | ⟨_, obsolete⟩ | ⟨_, _, _, _, _, ended⟩
    · exact unsent sent
    · cases after.2.2.1.symm.trans obsolete
    · cases congrArg Attempt.phase (Option.some.inj (ended.symm.trans after.2.2.2))
  · cases before.2.1.symm.trans failed.2.1
  · cases before.2.1.symm.trans refused.2.1

#print axioms settledUnsentCannotRemainPending

/-- If the unsent phase of the exact ticket ends, it either settles on
that edge or sends on that edge and then settles by the sent-ticket service. -/
theorem leavingUnsentQueueSettlesAtExactCut (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (initial : PendingStart (r.state n) id ticket)
    (leaves : ∃ j ≥ n, ¬ PendingStart (r.state j) id ticket) :
    (∃ m ≥ n, StartDisposition r (project r input) m id ticket) ∧
      (∃ m ≥ n, (timed (r.state m)).pending id ticket ∧ StartSettled r (project r input) m id ticket) := by
  obtain ⟨j, later, lost⟩ := leaves
  have first : ∃ m ≥ n, PendingStart (r.state m) id ticket ∧ ¬ PendingStart (r.state (m+1)) id ticket := by
    apply Classical.byContradiction
    intro no
    have still (d : Nat) : PendingStart (r.state (n+d)) id ticket := by
      induction d with
      | zero => exact initial
      | succ d old =>
        apply Classical.byContradiction
        intro gone
        exact no ⟨n+d, by omega, old, gone⟩
    obtain ⟨d, eq⟩ := Nat.exists_eq_add_of_le later
    exact lost (eq.symm ▸ still d)
  obtain ⟨m, after, before, left⟩ := first
  have pending : (timed (r.state m)).pending id ticket := ⟨before.1, before.2.2⟩
  rcases pendingOrExactExit r m id ticket pending with next | exited
  · have nextSent : (timed (r.state (m+1))).sent id = some () := by
      cases tag : (timed (r.state (m+1))).sent id with
      | none => exact (left ⟨next.1, tag, next.2⟩).elim
      | some token => cases token; rfl
    obtain ⟨k, prior, stored, launched⟩ := startSendOrigin r boot (m+1) id ticket nextSent next.1
    have equal : k = m := by
      apply Classical.byContradiction
      intro other
      have tooSoon : k+1 ≤ m := by omega
      have already := sentBitPersists r (k+1) id launched.2.1 m tooSoon
      cases before.2.1.symm.trans already
    subst k
    obtain ⟨q, qAfter, pendingAtCut, settled⟩ :=
      sentPendingSettlesAtExactCut r input boot causal service cfg (m+1) id ticket next nextSent
    exact ⟨⟨m, after, Or.inl launched⟩, ⟨q, by omega, pendingAtCut, settled⟩⟩
  · obtain ⟨disposition, settled⟩ := unsentPendingExactExitSettles r input boot causal cfg m id ticket before exited
    exact ⟨⟨m, after, disposition⟩, ⟨m, after, pending, settled⟩⟩

theorem leavingUnsentQueueYieldsDispositionAndSettlement (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket)
    (leaves : ∃ j > n, ¬ PendingStart (r.state j) id ticket) :
    (∃ m > n, StartDisposition r (project r input) m id ticket) ∧
      (∃ m > n, StartSettled r (project r input) m id ticket) := by
  obtain ⟨⟨m, after, disposition⟩, q, qAfter, _, settled⟩ :=
    leavingUnsentQueueSettlesAtExactCut r input boot causal service cfg (n+1) id ticket
      (writtenIsPendingUnsent r boot n id ticket written) leaves
  exact ⟨⟨m, after, disposition⟩, ⟨q, qAfter, settled⟩⟩

#print axioms writtenIsPendingUnsent
#print axioms leavingUnsentQueueSettlesAtExactCut
#print axioms leavingUnsentQueueYieldsDispositionAndSettlement

end Engine.V7.Contracts.Proofs.R9A
