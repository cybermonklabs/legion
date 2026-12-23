import Engine.Proofs.FairContinuation.ClockFrame
import Engine.Proofs.R9A.NativeLeaseFrame
import Engine.Proofs.R9A.ReadyOrigin
import Engine.Proofs.R9A.RuntimeStartFrame
import Engine.Proofs.R9AReady.Disposition
import Engine.Proofs.R9AReady.GrantAddress
import Engine.Proofs.R9AReady.SendStamp

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet R9A

private theorem clockMonotone (r : Runner Original) (n m : Nat) (after : n ≤ m) :
    (timed (r.state n)).now ≤ (timed (r.state m)).now := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d with
  | zero => exact Nat.le_refl _
  | succ d previous => exact Nat.le_trans previous (FairContinuation.composedClockMonotone (r.valid (n+d)))

private theorem activeWindowKeepsGrantOpen (r : Runner Original) (send finish issue id : Nat)
    (initial : ((r.state (send + 1)).native.drain.rows issue).dispositions (.executionGrant, id) = none)
    (active : ∀ n, send ≤ n → n < finish →
      ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active .a2) :
    ∀ m, send < m → m ≤ finish → ((r.state m).native.drain.rows issue).dispositions (.executionGrant, id) = none := by
  intro m after bound
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le (Nat.succ_le_of_lt after)
  clear after
  induction d with
  | zero => exact initial
  | succ d prior =>
    exact (activeExecutionDispositionUnchanged r (send + 1 + d) issue id .a2 (active _ (by omega) (by omega))).trans
      (prior (by omega))

/-- A frame uses the first-turn grant of the exact sent attempt. Continued
currency of the same run and mode preserves the grant even during a crash. -/
theorem sentFrameValidInLease (r : Runner Original) (input : InputTrace) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (send m id : Nat) (ticket : StartClock) (atTime : Nat)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (strict : send < m) (pending : (timed (r.state m)).pending id ticket) (timely : atTime < ticket.dueAt)
    (current : ∀ n, send ≤ n → n ≤ m → (timed (r.state n)).current ticket.key)
    (mode : ∀ n, send ≤ n → n ≤ m → ∀ row, (world (r.state n)).dispatch.issues ticket.key.issue = some row →
      row.modeEpoch = (project r input).attemptMode id) :
    (r.state m).validReady id ⟨ticket, ⟨id, .executionGrant, .a2, (project r input).attemptMode id⟩, atTime⟩ := by
  obtain ⟨stamp, openGrant, owns, _⟩ := sentExecutionStamp r input boot cfg send id ticket stored sent
  have native := boundedModeEpochKeepsNativeOwnership r cfg send m ticket.key ((project r input).attemptMode id)
    owns current mode
  have clears := activeWindowKeepsGrantOpen r send m ticket.key.issue id openGrant
    (fun n lower upper => by obtain ⟨_, _, _, _, active, _⟩ := native n lower (Nat.le_of_lt upper); exact active)
    m strict (Nat.le_refl _)
  obtain ⟨row, read, key, stepless, active, epoch⟩ := native m (Nat.le_of_lt strict) (Nat.le_refl _)
  obtain ⟨curr, found, _, live⟩ := current m (Nat.le_of_lt strict) (Nat.le_refl _)
  have same := Option.some.inj (found.symm.trans read)
  subst curr
  have epochAt := mode m (Nat.le_of_lt strict) (Nat.le_refl _) row read
  have grant := R9.queuedEffectPersists r (send + 1) ticket.key.issue (.executionGrant, id) _ stamp m (Nat.succ_le_of_lt strict)
  have sentBit := sentBitPersists r (send + 1) id sent.2.1 m (Nat.succ_le_of_lt strict)
  have outbox := sentTicketHasRuntimeOutbox r boot m id ticket pending.1 sentBit
  have noReceipt := unansweredExecutionHasNoReceipt r boot m ticket.key.issue id pending.2.1
  exact ⟨pending, sentBit, outbox, timely, grant, rfl, rfl, active, epoch.trans epochAt,
    noReceipt, clears, row, read, key, live, stepless, epochAt, by simp [NativeDrain.issueMode, stepless]⟩

/-- If the same grant is valid at this cut, a previously stored duplicate
uses the same immutable ticket and grant and cannot have a later arrival. -/
theorem storedReadyStillMatches (r : Runner Original) (boot : Boots r) (n id : Nat)
    (saved live : RuleRunner.SavedReady) (stored : (r.state n).native.savedReady id = some saved)
    (valid : (r.state n).validReady id live) :
    (r.state n).validReady id saved ∧ saved.ticket = live.ticket ∧ saved.arrival ≤ (timed (r.state n)).now := by
  obtain ⟨author, earlier, _, _, retained, _⟩ := savedReadyComesFromExactRetention r boot n id saved stored
  have old := retained.2.2.2.2.1
  have still := startTicketPersists r author id saved.ticket old.1.1 n (Nat.le_of_lt earlier)
  have ticket := Option.some.inj (still.symm.trans valid.1.1)
  have stamp := R9.queuedEffectPersists r author saved.ticket.key.issue (.executionGrant, id) saved.stamp
    old.2.2.2.2.1 n (Nat.le_of_lt earlier)
  rw [ticket] at stamp
  have exactStamp := Option.some.inj (stamp.symm.trans valid.2.2.2.2.1)
  refine ⟨?_, ticket, ?_⟩
  · rcases saved with ⟨savedTicket, savedStamp, atTime⟩
    simp only at ticket exactStamp
    subst savedTicket
    subst savedStamp
    exact ⟨valid.1, valid.2.1, valid.2.2.1, old.2.2.2.1, valid.2.2.2.2.2⟩
  · rw [retained.2.2.2.1]
    exact clockMonotone r author n (Nat.le_of_lt earlier)

#print axioms sentFrameValidInLease
#print axioms storedReadyStillMatches

end Engine.V7.Contracts.Proofs.R9AReady
