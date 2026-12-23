import Engine.Proofs.R9A.NativeLeaseFrame
import Engine.Proofs.R9A.NativeStampFrame
import Engine.Proofs.R9A.ProtectedSettlement
import Engine.Proofs.R9A.ReadyOrigin
import Engine.Proofs.R9A.RuntimeStartFrame
import Engine.Proofs.R9A.SentExitSettlement

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem clockNeverBack (r : Runner Original) (n m : Nat) (later : n ≤ m) :
    (timed (r.state n)).now ≤ (timed (r.state m)).now := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact Nat.le_refl _
  | succ d previous => exact Nat.le_trans previous (FairContinuation.composedClockMonotone (r.valid (n+d)))

private theorem eternallyPendingNeedsRecurringProtection (r : Runner Original) (boot : Boots r) (service : Temporal r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (sent : (timed (r.state n)).sent id = some ()) (pending : ∀ m ≥ n, (timed (r.state m)).pending id ticket) :
    ∀ k ≥ n, ∃ m ≥ k, (r.state m).protectedReady id := by
  intro k lower
  apply Classical.byContradiction
  intro never
  obtain ⟨m, after, left⟩ := sentUnprotectedCannotRemainPending r boot service cfg k id ticket
    (sentBitPersists r n id sent k lower) (fun j after holds => never ⟨j, after, holds⟩)
  exact left (pending m (Nat.le_trans lower after))

private theorem coordinates {s : RuleRunner.State} {id : SessionId} {frame : RuleRunner.SavedReady}
    (valid : s.validReady id frame) : ∃ row, (world s).dispatch.issues frame.ticket.key.issue = some row ∧
      frame.ticket.key = row.key frame.ticket.key.issue ∧ row.active ∧ row.stepless = true ∧
      row.modeEpoch = frame.stamp.epoch ∧ NativeDrain.issueMode row = frame.stamp.mode := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, read⟩ := valid
  exact read

private theorem protectedAfterDeadlineStaysValid (r : Runner Original) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (frame : RuleRunner.SavedReady)
    (elapsed : frame.ticket.dueAt ≤ (timed (r.state n)).now)
    (saved : (r.state n).native.savedReady id = some frame) (valid : (r.state n).validReady id frame)
    (pending : ∀ m ≥ n, (timed (r.state m)).pending id frame.ticket)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, (r.state m).protectedReady id) :
    ∀ m ≥ n, (r.state m).native.savedReady id = some frame ∧ (r.state m).validReady id frame := by
  let key := frame.ticket.key
  obtain ⟨initial, found, keyed, active, stepless, mode, modeKind⟩ := coordinates valid
  have firstLabel : frame.stamp.mode = .a2 := by
    rw [← modeKind]
    simp [NativeDrain.issueMode, stepless]
  have sameLater (j : Nat) (later : n ≤ j) : ∃ m ≥ j,
      (r.state m).native.savedReady id = some frame ∧ (r.state m).validReady id frame := by
    obtain ⟨m, after, new, stored, actual⟩ := recurs j later
    have atFirst := savedReadyAfterDeadlineWasAlreadyStored r n m id frame.ticket valid.1.1 elapsed
      (Nat.le_trans later after) new stored
    have same := Option.some.inj (atFirst.symm.trans saved)
    subst new
    exact ⟨m, after, stored, actual⟩
  have unchangedRows (j : Nat) (after : n ≤ j) (row : Issue) (read : (world (r.state j)).dispatch.issues key.issue = some row) :
      row.row.basis.epoch = key.epoch ∧ row.modeEpoch = initial.modeEpoch := by
    obtain ⟨m, larger, _, actual⟩ := sameLater j after
    obtain ⟨final, finalRead, finalKey, _, _, finalMode, _⟩ := coordinates actual
    obtain ⟨middle, middleRead, lowRun, lowMode⟩ := issueEpochsNeverDecrease r n key.issue initial found j after
    have rowExact : middle = row := Option.some.inj (middleRead.symm.trans read)
    subst middle
    obtain ⟨last, lastRead, highRun, highMode⟩ := issueEpochsNeverDecrease r j key.issue row read m larger
    have lastExact : last = final := Option.some.inj (lastRead.symm.trans finalRead)
    subst last
    have sameFirst : key.epoch = initial.row.basis.epoch := congrArg EscalationKey.epoch keyed
    have sameLast : key.epoch = final.row.basis.epoch := congrArg EscalationKey.epoch finalKey
    exact ⟨Nat.le_antisymm (Nat.le_trans highRun (Nat.le_of_eq sameLast.symm)) (Nat.le_trans (Nat.le_of_eq sameFirst) lowRun),
      Nat.le_antisymm (Nat.le_trans highMode (Nat.le_of_eq (finalMode.trans mode.symm))) lowMode⟩
  have current := currentWhileRunEpochAgrees r n key ⟨initial, found, keyed, active⟩
    (fun m after row read => (unchangedRows m after row read).1)
  have owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key := by
    refine ⟨initial, found, keyed, stepless, ?_, ?_⟩
    · simpa only [firstLabel] using valid.2.2.2.2.2.2.2.1
    · exact valid.2.2.2.2.2.2.2.2.1.trans mode.symm
  have stableOwner := stableModeEpochKeepsNativeOwnership r cfg n key initial owns current
    (fun j after row read => (unchangedRows j after row read).2)
  intro j later
  obtain ⟨m, after, last, actual⟩ := sameLater j later
  have atTime := Nat.le_trans elapsed (clockNeverBack r n j later)
  have stillSaved := savedReadyAfterDeadlineWasAlreadyStored r j m id frame.ticket (pending j later).1 atTime after frame last
  have stillSent := sentBitPersists r n id valid.2.1 j later
  have runtime := sentTicketHasRuntimeOutbox r boot j id frame.ticket (pending j later).1 stillSent
  have proofStamp := nativeAddressPersists r n j key.issue (.executionGrant, id) later (by intro _ no; cases no)
  have stillEffect := proofStamp.1 frame.stamp valid.2.2.2.2.1
  have forward := nativeAddressPersists r j m key.issue (.executionGrant, id) after (by intro _ no; cases no)
  have noReceipt : ((r.state j).native.drain.rows key.issue).receipts (.executionGrant, id) = none := by
    cases h : ((r.state j).native.drain.rows key.issue).receipts (.executionGrant, id) with
    | none => rfl
    | some stamp => cases (forward.2.1 frame.stamp stamp stillEffect h).symm.trans actual.2.2.2.2.2.2.2.2.2.1
  have noDisposition := forward.2.2 actual.2.2.2.2.2.2.2.2.2.2.1
  obtain ⟨row, read, here, remains⟩ := current j later
  obtain ⟨ownedRow, ownedRead, _, isA2, phase, epoch⟩ := stableOwner j later
  have eq := Option.some.inj (ownedRead.symm.trans read)
  subst ownedRow
  have modeEpoch := (unchangedRows j later row read).2.trans mode
  refine ⟨stillSaved, pending j later, stillSent, runtime, valid.2.2.2.1, stillEffect, valid.2.2.2.2.2.1,
    valid.2.2.2.2.2.2.1, ?_, epoch.trans modeEpoch, noReceipt, noDisposition, row, read, here, remains, isA2, modeEpoch, ?_⟩
  · rw [firstLabel]; exact phase
  · rw [firstLabel]; simp [NativeDrain.issueMode, isA2]

/-- Any exact sent pending ticket settles under the original causal run
and its unconditional services. Recurring protection after the deadline
means the same valid saved frame survives, not a stream of new arrivals. -/
theorem sentPendingSettlesAtExactCut (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (ticket : StartClock) (pending : (timed (r.state n)).pending id ticket)
    (sent : (timed (r.state n)).sent id = some ()) :
    ∃ m ≥ n, (timed (r.state m)).pending id ticket ∧ StartSettled r (project r input) m id ticket := by
  by_cases leaves : ∃ j ≥ n, ¬ (timed (r.state j)).pending id ticket
  · exact sentPendingExactExitCut r input boot causal cfg n id ticket pending sent leaves
  · have forever : ∀ m ≥ n, (timed (r.state m)).pending id ticket :=
      fun m later => Classical.byContradiction fun no => leaves ⟨m, later, no⟩
    have recurring := eternallyPendingNeedsRecurringProtection r boot service cfg n id ticket sent forever
    obtain ⟨due, after, elapsed⟩ := service.2.2.2.1 n ticket.dueAt
    obtain ⟨begin, later, frame, saved, valid⟩ := recurring due after
    have bound := Nat.le_trans after later
    have exactTicket := Option.some.inj (valid.1.1.symm.trans (forever begin bound).1)
    subst ticket
    have firstTime := Nat.le_trans elapsed (clockNeverBack r due begin later)
    have stays := protectedAfterDeadlineStaysValid r boot cfg begin id frame firstTime saved valid
      (fun m after => forever m (Nat.le_trans bound after))
      (fun k later => recurring k (Nat.le_trans bound later))
    obtain ⟨m, later, settled⟩ := persistentProtectedFrameSettles r input boot service cfg begin id frame stays
    have final := Nat.le_trans bound later
    exact ⟨m, final, forever m final, settled⟩

theorem sentPendingSettles (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (ticket : StartClock) (pending : (timed (r.state n)).pending id ticket)
    (sent : (timed (r.state n)).sent id = some ()) : ∃ m ≥ n, StartSettled r (project r input) m id ticket := by
  obtain ⟨m, later, _, settled⟩ := sentPendingSettlesAtExactCut r input boot causal service cfg n id ticket pending sent
  exact ⟨m, later, settled⟩

#print axioms sentPendingSettlesAtExactCut
#print axioms sentPendingSettles

end Engine.V7.Contracts.Proofs.R9A
