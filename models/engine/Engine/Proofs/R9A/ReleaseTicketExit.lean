import Engine.Proofs.Ownership.Authority
import Engine.Proofs.R9A.DelayedReleaseSample
import Engine.Proofs.R9A.ReleaseOrdering
import Engine.Proofs.R9A.ReleasePendingMarker
import Engine.Proofs.R9A.ReleaseQueuedHistory
import Engine.Proofs.R9A.SentExitSettlement

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem readyInterval {r : Runner Original} (boot : Boots r) {begin endCut episode : Nat}
    (positive : 0 < episode) (ready : (fleet (r.state begin)).release = .ready episode)
    (owed : ∀ k, begin ≤ k → k < endCut → (timed (r.state k)).unsentStartOwed) :
    ∀ k, begin ≤ k → k ≤ endCut → (fleet (r.state k)).release = .ready episode :=
  owedStartHoldsReleaseInterval r begin endCut episode positive ready
    (fun k first before => ⟨bootKeepsReleaseDrainPolicy r boot k, owed k first before⟩)

private theorem exitBeforeAnyLaterCut (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (begin id : Nat) (ticket : StartClock)
    (initial : PendingStart (r.state begin) id ticket)
    (joint : JointLaunchAvailability r (project r input) (.send id ticket)) :
    ∃ m ≥ begin, (∀ k, begin ≤ k → k ≤ m → PendingStart (r.state k) id ticket) ∧
      StartDisposition r (project r input) m id ticket := by
  classical
  obtain ⟨bound, later, left⟩ := pendingEventuallyLeavesQueue r input boot service cfg begin id ticket initial joint
  obtain ⟨first, lower, gone, before⟩ := firstAtOrAfter (p := fun k => ¬ PendingStart (r.state k) id ticket)
    begin bound ⟨bound, later, Nat.le_refl _, left⟩
  have afterBegin : begin < first := by
    apply Classical.byContradiction
    intro tooEarly
    have same : first = begin := by omega
    subst first
    exact gone initial
  let m := first-1
  have next : m+1 = first := by omega
  have still (k : Nat) (after : begin ≤ k) (earlier : k ≤ m) : PendingStart (r.state k) id ticket :=
    Classical.byContradiction (before k after (by omega))
  have pending := still m (by omega) (Nat.le_refl _)
  have notAfter : ¬ PendingStart (r.state (m+1)) id ticket := by rw [next]; exact gone
  refine ⟨m, by omega, still, ?_⟩
  rcases pendingOrExactExit r m id ticket ⟨pending.1, pending.2.2⟩ with stays | exit
  · have sent : (timed (r.state (m+1))).sent id = some () := by
      cases found : (timed (r.state (m+1))).sent id with
      | none => exact (notAfter ⟨stays.1, found, stays.2⟩).elim
      | some token => cases token; rfl
    obtain ⟨j, earlier, _, launched⟩ := startSendOrigin r boot (m+1) id ticket sent stays.1
    have thisEdge : j = m := by
      apply Classical.byContradiction
      intro prior
      have already := sentBitPersists r (j+1) id launched.2.1 m (by omega)
      cases pending.2.1.symm.trans already
    subst j
    exact Or.inl launched
  · exact (unsentPendingExactExitSettles r input boot causal cfg m id ticket pending exit).1

/-- Exact protected departure is either a real send or a timestamped
obsolete write. Queue expiry is not a permitted substitute. -/
theorem protectedTicketLeavesBySendOrObsolete (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (begin id : Nat) (ticket : StartClock)
    (initial : PendingStart (r.state begin) id ticket)
    (joint : JointLaunchAvailability r (project r input) (.send id ticket))
    (protects : ∀ m ≥ begin, (∀ k, begin ≤ k → k < m → PendingStart (r.state k) id ticket) →
      (r.state m).native.releasePending id ≠ none ∨ (r.state m).native.releaseDebt.issued id) :
    ∃ m ≥ begin, (∀ k, begin ≤ k → k ≤ m → PendingStart (r.state k) id ticket) ∧
      (StartSent r m id ticket.key ∨ (StartNoLongerOwed r (project r input) m id ticket.key ∧
        (timed (r.state (m+1))).results id = some (.obsolete (timed (r.state m)).now))) := by
  obtain ⟨m, later, pending, actual⟩ := exitBeforeAnyLaterCut r input boot causal service cfg begin id ticket initial joint
  refine ⟨m, later, pending, ?_⟩
  rcases actual with sent | obsolete | ⟨_, _, _, expiry, _⟩
  · exact Or.inl sent
  · exact Or.inr obsolete
  · exact (protectedGapTicketCannotExpire r input m id
      (protects m later (fun k a b => pending k a (Nat.le_of_lt b))) expiry).elim

private theorem sendRoute {e : RuleRunner.Event} {id : Nat} (seen : timedEvent e = some (.send id)) :
    e = .fleet (.send id) ∨ e = .gap (.fleet (.send id)) := by
  cases e <;> try contradiction
  case fleet event => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap event =>
    cases event <;> try contradiction
    exact Or.inr (congrArg (fun action => RuleRunner.Event.gap (.fleet action)) (Option.some.inj seen))
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases seen
    | _ => cases seen
  case acceptReady => cases seen
  case recoverReady => cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem nativeSendHasCurrentKey {s t : RuleRunner.State} {p e limits id ticket}
    (configured : s.native.limits = some limits) (step : RuleRunner.Step Original s p e t)
    (pending : PendingStart s id ticket) (seen : timedEvent e = some (.send id)) : s.fleet.current ticket.key := by
  have current {next} (gate : Original.permitsNativeFleet s (.send id) next) : s.fleet.current ticket.key := by
    have allowed : Original.allowsNormal s.native ∧ Original.permitsCompetingStart s ∧
        ∀ attempt, (world s).daemon.attempts id = some attempt →
          Original.authorizesStartAction s.fleet attempt.key attempt.role ∧ Original.permitsEpoch s.fleet attempt.key := by
      simpa only [RuleRunner.Rules.permitsNativeFleet, configured] using gate
    have auth := (allowed.2.2 _ pending.2.2.2).1
    exact auth.resolve_right (by intro fault; cases fault.1)
  rcases sendRoute seen with rfl | rfl
  · cases step <;> first | exact current (by assumption) | cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  · cases step
    case gap =>
      obtain ⟨next, allowed⟩ : ∃ next, Original.permitsNativeGap s (.fleet (.send id)) next := ⟨_, by assumption⟩
      exact current (by simpa only [RuleRunner.Rules.permitsNativeGap, configured] using allowed)

private theorem exactSendHasCurrentKey (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (m id : Nat) (ticket : StartClock)
    (pending : PendingStart (r.state m) id ticket) (sent : StartSent r m id ticket.key) :
    (timed (r.state m)).current ticket.key := by
  have seen := sent.1
  have raw := r.nativeStepAt m (r.event m) rfl (by
    intro action wrong
    change timedEvent (r.event m) = _ at seen
    rw [wrong] at seen
    cases seen)
  exact nativeSendHasCurrentKey ((r.configurationIsImmutable m).trans cfg)
    (by simpa only [Runner.policy, ite_self] using raw) pending seen

private theorem currentBetween (r : Runner Original) (begin last : Nat) (key : EscalationKey)
    (seed : (timed (r.state begin)).current key) (final : (timed (r.state last)).current key) :
    ∀ k, begin ≤ k → k ≤ last → (timed (r.state k)).current key := by
  obtain ⟨initial, firstRow, firstKey, firstActive⟩ := seed
  obtain ⟨ending, lastRow, lastKey, _⟩ := final
  have firstEpoch := congrArg EscalationKey.epoch firstKey
  have lastEpoch := congrArg EscalationKey.epoch lastKey
  have epoch (k : Nat) (low : begin ≤ k) (high : k ≤ last) (row : Issue)
      (found : (world (r.state k)).dispatch.issues key.issue = some row) : row.row.basis.epoch = key.epoch := by
    obtain ⟨here, saved, lower⟩ := issueRunEpochNeverDecreases r begin key.issue initial firstRow k low
    obtain ⟨there, finalRow, upper⟩ := issueRunEpochNeverDecreases r k key.issue row found last high
    cases Option.some.inj (saved.symm.trans found)
    cases Option.some.inj (finalRow.symm.trans lastRow)
    change key.epoch = initial.row.basis.epoch at firstEpoch
    change key.epoch = ending.row.basis.epoch at lastEpoch
    omega
  intro k low high
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le low
  clear low
  induction d with
  | zero => exact ⟨initial, firstRow, firstKey, firstActive⟩
  | succ d prior =>
    have previous := prior (by omega)
    obtain ⟨row, found, _, active⟩ := previous
    obtain ⟨next, stored, _, _, remains⟩ := currentRowsAt r (begin+d) key.issue row found
    have oldEpoch := epoch (begin+d) (by omega) (by omega) row found
    have newEpoch := epoch (begin+d+1) (by omega) (by omega) next stored
    exact ⟨next, stored, congrArg (EscalationKey.mk key.issue) newEpoch.symm,
      remains active (newEpoch.trans oldEpoch.symm)⟩

private theorem cancelledStartAtExactIssue (r : Runner Original) (input : InputTrace) (k id : Nat)
    (ticket : StartClock) (pending : PendingStart (r.state k) id ticket)
    (cancelled : (project r input).cancelledStart k id) : r.event k = .drain (.cancelStart ticket.key.issue id) := by
  obtain ⟨issue, taken⟩ := cancelled
  have move := (r.nativeStepAt k _ taken (by intro _ impossible; cases impossible)).drainEffect
  obtain ⟨_, _, _, _, actual, _, _⟩ := move.cancelledStartExactly
  obtain ⟨other, before, exactIssue, _, _⟩ := actual
  have same : other = ticket := Option.some.inj (before.1.symm.trans pending.1)
  subst other
  cases exactIssue
  exact taken

/-- The currency-loss branch uses an authoritative Dispatch write, not a
different observation of the cursor or loss of process availability. -/
theorem releaseCurrencyInvalidationHasDispatchWriter (r : Runner Original) (b : Boundary)
    (n id : Nat) (key : EscalationKey)
    (owed : ¬ StartNoLongerOwed r b n id key)
    (invalidated : ¬ (timed (r.state (n+1))).current key ∨
      ∃ row, (world (r.state (n+1))).dispatch.issues key.issue = some row ∧ row.modeEpoch ≠ b.attemptMode id) :
    r.owner n = .dispatch := by
  apply Classical.byContradiction
  intro other
  have same := (Ownership.singleOwner r n).1 (.core .issue) other
  change (world (r.state (n+1))).dispatch.issues = (world (r.state n)).dispatch.issues at same
  rcases invalidated with inactive | ⟨row, found, changed⟩
  · have prior : (timed (r.state n)).current key :=
      Classical.byContradiction fun lost => owed (Or.inl lost)
    obtain ⟨row, read, exactKey, active⟩ := prior
    have next : (world (r.state (n+1))).dispatch.issues key.issue = some row := by rwa [same]
    exact inactive ⟨row, next, exactKey, active⟩
  · rw [same] at found
    exact owed (Or.inr (Or.inl ⟨row, found, changed⟩))

#print axioms releaseCurrencyInvalidationHasDispatchWriter

/-- An already-pending start is sent in the original ready gap, or its
first invalidation is in the gap and that same ticket settles obsolete. -/
theorem reopenedPendingSendsOrRetires (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n episode id : Nat) (ticket : StartClock)
    (finish : Seen r n (.finishRelease episode)) (ready : (fleet (r.state (n+1))).release = .ready episode)
    (pending : PendingStart (r.state (n+1)) id ticket)
    (owed : ¬ StartNoLongerOwed r (project r input) (n+1) id ticket.key)
    (joint : JointLaunchAvailability r (project r input) (.send id ticket)) :
    let b := project r input
    let inGap := fun m => n < m ∧ ∀ k, n < k → k ≤ m → (fleet (r.state k)).release = .ready episode
    (∃ m, inGap m ∧ StartSent r m id ticket.key) ∨
    ∃ k, inGap k ∧ PendingStart (r.state k) id ticket ∧
      ((¬ StartNoLongerOwed r b k id ticket.key ∧
        (¬ (timed (r.state (k + 1))).current ticket.key ∨
          ∃ x, (world (r.state (k + 1))).dispatch.issues ticket.key.issue = some x ∧
            x.modeEpoch ≠ b.attemptMode id)) ∨
        r.event k = .drain (.cancelStart ticket.key.issue id)) ∧
      ∃ m ≥ k, PendingStart (r.state m) id ticket ∧
        (timed (r.state (m + 1))).results id = some (.obsolete (timed (r.state m)).now) := by
  classical
  have marked := reopenedPendingHasReleaseMark r cfg n episode id ticket finish pending
  have positive : 0 < episode := by
    have shape := finishReleaseReopens r n episode finish
    exact activeEpisodePositive r boot n episode shape.1
  have initiallyCurrent : (timed (r.state (n+1))).current ticket.key :=
    Classical.byContradiction fun invalid => owed (Or.inl invalid)
  obtain ⟨m, after, still, outcome⟩ := protectedTicketLeavesBySendOrObsolete r input boot causal service cfg
    (n+1) id ticket pending joint (by
      intro k lower before
      apply Or.inl
      exact releaseMarkPersistsWhilePending r cfg (n+1) k id ticket
        (by rw [marked]; intro impossible; cases impossible) lower before)
  rcases outcome with sent | ⟨invalid, result⟩
  · have lastCurrent := exactSendHasCurrentKey r cfg m id ticket (still m after (Nat.le_refl _)) sent
    have between := currentBetween r (n+1) m ticket.key initiallyCurrent lastCurrent
    refine Or.inl ⟨m, ⟨by omega, ?_⟩, sent⟩
    exact readyInterval boot positive ready (fun k first before =>
      pendingOwesReleaseStart (still k first (Nat.le_of_lt before)) (between k first (Nat.le_of_lt before)))
  · obtain ⟨j, lower, invalidAt, earlier⟩ := firstAtOrAfter
      (p := fun k => StartNoLongerOwed r (project r input) k id ticket.key) (n+1) m ⟨m, after, Nat.le_refl _, invalid⟩
    have jLe : j ≤ m := by
      apply Classical.byContradiction
      intro tooLate
      exact earlier m after (by omega) invalid
    have interval := readyInterval boot (endCut := j) positive ready (fun k first before =>
      pendingOwesReleaseStart (still k first (by omega))
        (Classical.byContradiction fun inactive => earlier k first before (Or.inl inactive)))
    have atM := still m after (Nat.le_refl _)
    rcases invalidAt with key | mode | cancel
    · have jAfter : n+1 < j := by
        apply Classical.byContradiction
        intro tooEarly
        have same : j = n+1 := by omega
        exact owed (Or.inl (same ▸ key))
      let k := j-1
      have next : k+1 = j := by omega
      exact Or.inr ⟨k, ⟨by omega, fun i a b => interval i (by omega) (by omega)⟩,
        still k (by omega) (by omega), Or.inl ⟨earlier k (by omega) (by omega), Or.inl (by rw [next]; exact key)⟩,
        m, by omega, atM, result⟩
    · have jAfter : n+1 < j := by
        apply Classical.byContradiction
        intro tooEarly
        have same : j = n+1 := by omega
        exact owed (Or.inr (Or.inl (same ▸ mode)))
      let k := j-1
      have next : k+1 = j := by omega
      exact Or.inr ⟨k, ⟨by omega, fun i a b => interval i (by omega) (by omega)⟩,
        still k (by omega) (by omega), Or.inl ⟨earlier k (by omega) (by omega), Or.inr (by rw [next]; exact mode)⟩,
        m, by omega, atM, result⟩
    · have atJ := still j lower jLe
      exact Or.inr ⟨j, ⟨by omega, fun i a b => interval i (by omega) b⟩, atJ,
        Or.inr (cancelledStartAtExactIssue r input j id ticket atJ cancel), m, jLe, atM, result⟩

#print axioms protectedTicketLeavesBySendOrObsolete
#print axioms reopenedPendingSendsOrRetires

end Engine.V7.Contracts.Proofs.R9A
