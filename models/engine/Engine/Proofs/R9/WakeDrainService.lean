import Engine.Proofs.R9.WakeAnswerConclusion
import Engine.Proofs.R9.WakeDrainSettlement
import Engine.Proofs.R9.WakeExactProposal
import Engine.Proofs.R9.TerminalMarkerAge

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The exact wake ticket's clock result is followed by native work, the
current accepted wait, or the real resolution of the same frozen answer
at the admitted drain's exit. Only admitted drain service remains a
separate input; the exact typed answer resolution is derived here. -/
theorem wakePendingStartOfAdmittedDrainService (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (initial wake id ask owed : Nat)
    (key : EscalationKey) (ticket : StartClock) (record : OwedRecord)
    (actual : ExactNativeWake r initial wake key ask)
    (atWake : (timed (r.state (wake + 1))).pending id ticket) (belongs : ticket.key = key)
    (role : ticket.role = .architect) (recordKey : record.key = key)
    (source : (r.state (wake + 1)).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state (wake + 1))).dispatch.obligations owed = some record)
    (drainService : ∀ j, (timed (r.state j)).current key → (fleet (r.state j)).hasAdmittedSlot key →
      IssueDrainPhase (r.state j) key.issue .a2 .a1 → CutoverOwed r j key) :
    WakePendingStart r (project r input) (wake + 1) key ask := by
  apply wakePendingStartOfNativeDrainService r input boot causal service config initial wake id ask owed key ticket
    record actual atWake belongs role recordKey source stored
  intro k kLater fence epoch debt res pending settled ended notReplaced _ fenceLater beforeSettlement fenced
    snapshot debtKey since due phases _ _ paid history
  obtain ⟨seen, registered, _⟩ := actual
  obtain ⟨_, _, _, _, _, row, found, rowKey, active⟩ := registered
  have dispatch := (selectedWakeKeepsDebtAndReader r wake key.issue seen).2.1
  have start : (timed (r.state (wake + 1))).current key := by
    refine ⟨row, ?_, rowKey, active⟩
    change (world (r.state (wake + 1))).dispatch.issues key.issue = some row
    rwa [dispatch]
  have current := currentAcrossUnreplacedRun r (wake + 1) (k + 1) key (by omega) start notReplaced
  have knownSlot (j : Nat) (lo : fence < j) (hi : j ≤ k + 1) : CutoverRunAt (r.state j) key (epoch + 1) res := by
    obtain ⟨otherEpoch, ⟨slotRow, known, same, stamp⟩, held, resKey⟩ := history j (by omega) hi
    obtain ⟨phase, generation⟩ := phases j lo hi
    obtain ⟨aligned, visible, scope⟩ := Outbox.drainingUsesDispatchEpoch r boot limits config j key.issue (epoch + 1)
      ⟨⟨.a2, .a1, phase⟩, generation⟩
    cases Option.some.inj (visible.symm.trans known)
    exact ⟨⟨slotRow, known, same, scope⟩, held, resKey⟩
  have afterSlot := knownSlot (k + 1) (by omega) (Nat.le_refl _)
  have afterPhase := (phases (k + 1) (by omega) (Nat.le_refl _)).1
  have paidAt (j : Nat) (lo : wake + 1 ≤ j) : res.route = .alreadyWorking ∨
      ∃ reply, (fleet (r.state j)).grantReplies res.id = some (.committed reply) :=
    paid.imp (fun working => working) (fun ⟨reply, held⟩ =>
      ⟨reply, Outbox.grantReplyPersists r (wake + 1) res.id (.committed reply) held j lo⟩)
  have admission : (fleet (r.state (k + 1))).hasAdmittedSlot key :=
    ⟨res, afterSlot.2.1, afterSlot.2.2, paidAt (k + 1) (by omega)⟩
  have atFence := current fence fenceLater (by omega)
  obtain ⟨fenceRow, fenceKnown, _, _⟩ := atFence
  obtain ⟨_, _, fenceHeld, fenceKey⟩ := history fence fenceLater (by omega)
  have issue := congrArg EscalationKey.issue fenceKey
  have aligned := heldReservationActiveModeAligned r boot config fence res fenceHeld fenceRow .a2
    (by rw [issue]; exact fenceKnown) (by rw [issue]; exact fenced.1)
  have fenceStamp : fenceRow.modeEpoch = epoch := by
    rw [issue] at aligned
    exact aligned.2.symm.trans fenced.2.1
  have sourceAtFence := (recordedWakeRowsPersist r (wake + 1) fence fenceLater).2.2 owed record stored
  have snapshotAt (j : Nat) (after : fence < j) :
      (r.state j).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt := by
    obtain ⟨next, known, stamp⟩ := Outbox.drainingUsesDispatchEpoch r boot limits config (fence + 1) key.issue (epoch + 1)
      ⟨⟨.a2, .a1, (phases (fence + 1) (Nat.lt_succ_self _) (by omega)).1⟩,
        (phases (fence + 1) (Nat.lt_succ_self _) (by omega)).2⟩
    exact oldWakeAnswerSnapshotPersists r limits config (fence + 1) key.issue epoch owed next known
      (by omega) debt snapshot j (Nat.succ_le_of_lt after)
  have frozenAfter := snapshotAt (k + 1) (by omega)
  have empty := typedFinalRowsEmptyAtWakeFence r boot config fence key.issue epoch (.work owed) fenceRow fenceKnown fenceStamp fenced.1
  have blankProposal := (Outbox.typedRowsBeforeOldEpoch r boot limits
    (fun j => (r.configurationIsImmutable j).trans config) fence key.issue epoch (fun x found => by
      cases Option.some.inj (found.symm.trans fenceKnown)
      omega) (.work owed)).2
  apply wakeAnswerDrainExitOfRecordedResolution r input boot config (wake + 1) k id epoch ask owed key ticket res record debt
    (by omega) source stored frozenAfter debtKey since due
    ⟨knownSlot k beforeSettlement (Nat.le_succ _), phases k beforeSettlement (Nat.le_succ _)⟩ afterSlot afterPhase
    (paidAt (k + 1) (by omega)) pending belongs role settled ended
    (drainService (k + 1) (current (k + 1) (by omega) (Nat.le_refl _)) admission afterPhase)
  intro m later abort conclusion through
  have actualPhase (j : Nat) (lo : fence < j) (hi : j ≤ m) : IssueDrainPhase (r.state j) key.issue .a2 .a1 := by
    by_cases first : j ≤ k + 1
    · exact (phases j lo first).1
    · exact (through j (by omega) hi).2
  have actualRun (j : Nat) (lo : fence < j) (hi : j ≤ m) : (timed (r.state j)).current key := by
    by_cases first : j ≤ k + 1
    · exact current j (by omega) first
    · obtain ⟨⟨x, known, identity, _⟩, held, resKey⟩ := (through j (by omega) hi).1
      exact admittedWorkingIsCurrent r boot j key x ⟨res, held, resKey, paidAt j (by omega)⟩ known identity
  have exactEligibility (j : Nat) (lo : fence ≤ j) (hi : j ≤ m) (d : NativeDutyDrain.Debt)
      (eligible : NativeDutyDrain.eligible (timed (r.state j)) key.issue (.work owed) = some d) : d = debt := by
    by_cases atStart : j = fence
    · subst j
      have first := R9BSilent.typedSnapshotAtWorkFence r boot limits (fun j => (r.configurationIsImmutable j).trans config)
        fence key.issue epoch fenceRow fenceKnown fenceStamp fenced.1 fenced.2.1 (by
          obtain ⟨active, generation, target, event⟩ := fenced
          have notSame := actualFenceDifferent r ((r.configurationIsImmutable fence).trans config)
            (show IssueFenceAt r key.issue epoch fence .a2 target from ⟨active, generation, event⟩)
          cases target
          · exact event
          · exact (notSame rfl).elim) (.work owed)
      exact Option.some.inj (eligible.symm.trans (first.symm.trans snapshot))
    · have opened := (NativeDutyDrain.eligibleSource eligible).2.2.2
      obtain ⟨clock, currentRecord, clockKey, undecided⟩ := opened
      have atJ := (recordedWakeRowsPersist r fence j lo).2.2 owed record sourceAtFence
      cases Option.some.inj (atJ.symm.trans currentRecord)
      have exactDebt := exactFrozenAnswerRemainsEligible r boot config fence j epoch owed key fenceRow record debt
        fenceKnown fenceStamp fenced snapshot sourceAtFence recordKey (by omega)
        (fun a b c => actualPhase a b (by omega)) (actualRun j (by omega) hi) ⟨record, atJ, recordKey, undecided⟩
      exact Option.some.inj (eligible.symm.trans exactDebt)
  have proposals (j : Nat) (lo : fence + 1 ≤ j) (hi : j ≤ m) :=
    frozenWakeProposalRemainsExact r config fence j epoch owed key debt (by omega) blankProposal
      (fun a b c d eligible => exactEligibility a b (by omega) d eligible)
  obtain ⟨noSuccessor, final⟩ := frozenWakeFinalRowsAreExact r boot config (fence + 1) m epoch owed key debt debtKey
    (by omega) empty (fun j lo hi => ⟨actualPhase j (by omega) hi, snapshotAt j (by omega),
      currentRunIsNotReplaced r boot j key (actualRun j (by omega) hi)⟩) proposals
  have atM := (recordedWakeRowsPersist r fence m (by omega)).2.2 owed record sourceAtFence
  exact coveredWakeAnswerResolvesExactDebt r boot config m epoch owed key debt record abort debtKey atM recordKey
    (snapshotAt m (by omega)) conclusion (currentRunIsNotReplaced r boot m key (actualRun m (by omega) (Nat.le_refl _)))
    (proposals m (by omega) (Nat.le_refl _)) noSuccessor final (fun undecided =>
      exactFrozenAnswerRemainsEligible r boot config fence m epoch owed key fenceRow record debt fenceKnown fenceStamp
        fenced snapshot sourceAtFence recordKey (by omega) (fun j lo hi => actualPhase j lo (by omega))
        (actualRun m (by omega) (Nat.le_refl _)) ⟨record, atM, recordKey, undecided⟩)

#print axioms wakePendingStartOfAdmittedDrainService

end Engine.V7.Contracts.Proofs.R9
