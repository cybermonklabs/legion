import Engine.Proofs.R9A.NativeLeaseFrame
import Engine.Proofs.R9A.NativeStampFrame
import Engine.Proofs.R9A.StableSend
import Engine.Proofs.R9A.StartCancellationHistory
import Engine.Proofs.R9A.StartStampOrigin
import Engine.Proofs.R9A.SubmittedSettlement
import Engine.Proofs.R9A.UnsentCancellation
import Engine.Proofs.R9A.UnsentRunEpoch
import Engine.Proofs.R9A.UnsentStampFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem noTicketBeforeAuthorship (r : Runner Original) (n id : Nat) (fresh : (timed (r.state n)).starts id = none) :
    ∀ m ≤ n, (timed (r.state m)).starts id = none := by
  intro m before
  cases known : (timed (r.state m)).starts id with
  | none => rfl
  | some old => cases fresh.symm.trans (startTicketPersists r m id old known n before)

private theorem permanentUnsentKeepsCurrent (r : Runner Original) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) (stays : ∀ m > n, PendingStart (r.state m) id ticket) :
    ∀ m ≥ n, (timed (r.state m)).current ticket.key := by
  have source := Ownership.startIntentCurrent r n id ticket.key (startWrittenHasLabel r n id ticket written)
  obtain ⟨row, found, keyed, active⟩ := source
  have keyEpoch : ticket.key.epoch = row.row.basis.epoch := congrArg EscalationKey.epoch keyed
  apply currentWhileRunEpochAgrees r n ticket.key ⟨row, found, keyed, active⟩
  intro m later new lookup
  by_cases same : m = n
  · subst m
    cases Option.some.inj (lookup.symm.trans found)
    exact keyEpoch.symm
  · have past : n + 1 ≤ m := by omega
    obtain ⟨carried, read, low⟩ := issueRunEpochNeverDecreases r n ticket.key.issue row found m later
    have exactRow := Option.some.inj (read.symm.trans lookup)
    subst carried
    have high := persistentPendingCannotLagRunEpoch r service cfg (n+1) id ticket
      (fun j after => ⟨(stays j after).1, (stays j after).2.2⟩) m past new lookup
    exact Nat.le_antisymm high (Nat.le_trans (Nat.le_of_eq keyEpoch) low)

private abbrev drainLedger (r : Runner Original) (ticket : StartClock) (m : Nat) :=
  (r.state m).native.drain.ledger (timed (r.state m)) ticket.key.issue

theorem openDrainEpochPersists (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock) (effect : OpaqueModeDrain.Effect)
    (current : ∀ m ≥ n, (timed (r.state m)).current ticket.key)
    (openRow : ∀ m ≥ n, NativeDrain.Uncommitted (r.state m).native.drain ticket.key.issue (.start, id) effect)
    (k : Nat) (later : n ≤ k) (old target : OpaqueModeDrain.Mode)
    (phase : (drainLedger r ticket k).phase = .draining old target) : ∀ m ≥ k,
      (drainLedger r ticket m).phase = .draining old target ∧
      (drainLedger r ticket m).epoch = (drainLedger r ticket k).epoch := by
  intro m after
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction d with
  | zero => exact ⟨phase, rfl⟩
  | succ d carried =>
    have prev : n ≤ k+d := Nat.le_trans later (Nat.le_add_right _ _)
    obtain ⟨x, found, _⟩ := current (k+d) prev
    obtain ⟨y, next, _⟩ := current (k+d+1) (Nat.le_trans prev (Nat.le_succ _))
    have openNow := (openRow (k+d) prev).1
    rcases openStartKeepsPhaseOrFences r (k+d) ticket.key.issue id cfg openNow.1 openNow.2.2.1 x y found next with
      ⟨_, unchanged, epoch⟩ | ⟨_, _, active, _⟩
    · exact ⟨unchanged.trans carried.1, epoch.trans carried.2⟩
    · cases carried.1.symm.trans active

theorem unsentHasOpenStampAtCut (r : Runner Original) (input : InputTrace) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) (m : Nat) (after : n < m)
    (stays : ∀ j, n < j → j ≤ m → PendingStart (r.state j) id ticket) :
    NativeDrain.Uncommitted (r.state m).native.drain ticket.key.issue (.start, id)
      ⟨id, .start, .a2, (project r input).attemptMode id⟩ := by
  obtain ⟨row, _, _, epoch, born⟩ := nativeStartStampWasWritten r input cfg n id ticket written
  have effects := nativeAddressPersists r (n+1) m ticket.key.issue (.start, id) after (by intro _ impossible; cases impossible)
  have stamped := effects.1 _ born
  have ⟨unreceived, clean⟩ := unsentStartAddressRemainsOpen r boot m ticket.key.issue id (by
    intro j bound
    by_cases earlier : j ≤ n
    · have vacant := noTicketBeforeAuthorship r n id written.1 j earlier
      exact ⟨unusedTicketNeverSent r boot j id vacant, Or.inl vacant⟩
    · have ready := stays j (Nat.lt_of_not_ge earlier) bound
      exact ⟨ready.2.1, Or.inr ⟨ticket, ⟨ready.1, ready.2.2⟩, rfl⟩⟩)
  rw [epoch]
  exact ⟨⟨stamped, rfl, clean, by intro impossible; cases impossible⟩, unreceived⟩

private theorem foreverUnsentHasOpenStamp (r : Runner Original) (input : InputTrace) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) (stays : ∀ m > n, PendingStart (r.state m) id ticket) :
    ∀ m > n, NativeDrain.Uncommitted (r.state m).native.drain ticket.key.issue (.start, id)
      ⟨id, .start, .a2, (project r input).attemptMode id⟩ :=
  fun m after => unsentHasOpenStampAtCut r input boot cfg n id ticket written m after (fun j past _ => stays j past)

/-- An authored start cannot stay in the unsent queue. On an unchanged
mode epoch its exact recurring runnable opportunities send that ticket.
If the issue fences, its open native stamp holds the drain at that epoch
until the two-owner cancellation servo settles the real attempt.
An observed invalidation of this ticket also forces an exit, without
needing joint launch availability. -/
theorem submittedStartLeavesQueueOrInvalidated (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (ticket : StartClock) (submitted : SubmittedStart r (project r input) n id ticket)
    (serviceOrInvalidation : JointLaunchAvailability r (project r input) (.send id ticket) ∨
      ∃ m > n, StartNoLongerOwed r (project r input) m id ticket.key) :
    ∃ m > n, ¬ PendingStart (r.state m) id ticket := by
  apply Classical.byContradiction
  intro no
  have pending (m : Nat) (after : n < m) : PendingStart (r.state m) id ticket :=
    Classical.byContradiction fun absent => no ⟨m, after, absent⟩
  let i := ticket.key.issue
  let effect : OpaqueModeDrain.Effect := ⟨id, .start, .a2, (project r input).attemptMode id⟩
  have current := permanentUnsentKeepsCurrent r service cfg n id ticket submitted.1 pending
  have openRow := foreverUnsentHasOpenStamp r input boot cfg n id ticket submitted.1 pending
  have keeps (m : Nat) (later : n ≤ m) : (r.state m).keepsMode (timed (r.state m)) := by
    obtain ⟨row, found, _⟩ := current m later
    exact existingIssueKeepsMode r boot m i row found
  have stableDrain (k : Nat) (later : n < k) (old target : OpaqueModeDrain.Mode)
      (phase : (drainLedger r ticket k).phase = .draining old target) :=
    openDrainEpochPersists r cfg (n+1) id ticket effect
      (fun m h => current m (Nat.le_trans (Nat.le_succ _) h)) openRow k later old target phase
  by_cases fences : ∃ k > n, ∃ old target, (drainLedger r ticket k).phase = .draining old target
  · obtain ⟨k, later, old, target, phase⟩ := fences
    let epoch := (drainLedger r ticket k).epoch
    have atFence m (after : k ≤ m) := stableDrain k later old target phase m after
    have recentAuth (m : Nat) (after : k ≤ m) :
        ((r.state m).native.drain.rows i).startCancellation id = none ∨
        ((r.state m).native.drain.rows i).startCancellation id = some epoch := by
      cases row : ((r.state m).native.drain.rows i).startCancellation id with
      | none => exact Or.inl rfl
      | some seen =>
        obtain ⟨j, earlier, _, stamp, ⟨firstOld, firstTarget, earlierPhase⟩, own, owned, _⟩ :=
          startCancellationAuthorizationOrigin r boot m i id seen row
        have afterBirth : n < j := by
          apply Nat.lt_of_not_ge
          intro before
          cases (noTicketBeforeAuthorship r n id submitted.1.1 j before).symm.trans owned.1
        have still := stableDrain j afterBirth firstOld firstTarget earlierPhase m (Nat.le_of_lt earlier)
        exact Or.inr (congrArg some (stamp.symm.trans (still.2.symm.trans (atFence m after).2)))
    obtain ⟨m, after, settled⟩ := persistentUnsentFenceSettles r input boot service cfg k id epoch ticket effect
      (fun m h => pending m (Nat.lt_of_lt_of_le later h)) (fun m h => keeps m (Nat.le_trans (Nat.le_of_lt later) h))
      (fun m h => ⟨⟨old, target, (atFence m h).1⟩, (atFence m h).2⟩)
      (fun m h => openRow m (Nat.lt_of_lt_of_le later h)) recentAuth
      (fun k m _ after stored => startCancellationAuthorizationPersists r k m i id epoch after stored)
    have still := pending (m+1) (Nat.lt_of_lt_of_le later (Nat.le_trans after (Nat.le_succ _)))
    -- The cancellation theorem selects the actual daemon edge; that edge
    -- cannot leave the very ticket pending with an empty result.
    exact settledUnsentCannotRemainPending r input m id ticket (pending m (Nat.lt_of_lt_of_le later after)) still settled
  · obtain ⟨initial, found, _, mode, _⟩ := nativeStartStampWasWritten r input cfg n id ticket submitted.1
    obtain ⟨next, nextRead, epoch⟩ := authoringPreservesIssueModeEpoch r cfg n id ticket submitted.1 i initial found
    have modeSame (m : Nat) (later : n ≤ m) (x : Issue) (read : (world (r.state m)).dispatch.issues i = some x) :
        x.modeEpoch = initial.modeEpoch := by
      have hold (d : Nat) : ∀ row, (world (r.state (n+1+d))).dispatch.issues i = some row →
          row.modeEpoch = initial.modeEpoch := by
        induction d with
        | zero =>
          intro row read
          cases Option.some.inj (read.symm.trans nextRead)
          exact epoch
        | succ d prior =>
          intro y seen
          obtain ⟨x, read, _⟩ := current (n+1+d) (by omega)
          have remains := (openRow (n+1+d) (by omega)).1
          rcases openStartKeepsPhaseOrFences r (n+1+d) i id cfg remains.1 remains.2.2.1 x y read seen with
            ⟨rowEpoch, _, _⟩ | ⟨old, target, _, phase, _⟩
          · exact rowEpoch.trans (prior x read)
          · exact (fences ⟨n+1+d+1, by omega, old, target, phase⟩).elim
      by_cases same : m = n
      · subst m
        cases Option.some.inj (read.symm.trans found)
        rfl
      · obtain ⟨d, eq⟩ := Nat.exists_eq_add_of_le (show n+1 ≤ m by omega)
        exact hold d x (eq ▸ read)
    have firstOwner := submitted.2.elim (fun h => h.2.1.2.2) (fun h => h.2.2.1)
    have own := stableModeEpochKeepsNativeOwnership r cfg n ticket.key initial firstOwner current modeSame
    have stillOwed (m : Nat) (after : n < m) : ¬ StartNoLongerOwed r (project r input) m id ticket.key := by
      rintro (invalid | ⟨row, read, changed⟩ | cancelled)
      · exact invalid (current m (Nat.le_of_lt after))
      · exact changed ((modeSame m (Nat.le_of_lt after) row read).trans mode.symm)
      · obtain ⟨actual, before, settled⟩ := cancellationSettlesUnsent r input m id cancelled
        have same := Option.some.inj (before.1.symm.trans (pending m after).1)
        subst actual
        exact settledUnsentCannotRemainPending r input m id ticket before (pending (m+1) (by omega)) settled
    have joint := serviceOrInvalidation.resolve_right (fun ⟨m, after, invalid⟩ => stillOwed m after invalid)
    obtain ⟨m, after, sent⟩ := stableExactSendServiced r input boot service cfg (n+1) id ticket joint (by
      intro m after
      exact ⟨pending m after, stillOwed m after⟩) (by
      intro m after
      have fromStart := Nat.le_trans (Nat.le_succ _) after
      obtain ⟨row, read, _, a2, phase, activeEpoch⟩ := own m fromStart
      have sameEpoch := (modeSame m fromStart row read).trans mode.symm
      have wasOpen := openRow m after
      have fresh := (unusedLaunchAddresses r boot m i id).2 (pending m after).2.1
      refine ⟨row, read, a2, ?_, ?_, wasOpen.2, wasOpen.1.2.2.1, fresh⟩
      · rw [sameEpoch]; exact wasOpen.1.1
      · intro live
        exact ⟨live, phase, activeEpoch, rfl, by simp [NativeDrain.issueMode, a2]⟩)
    cases (pending (m+1) (by omega)).2.1.symm.trans sent.2.1

/-- The joint launch service case of submitted queue progress. -/
theorem submittedStartLeavesQueue (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (ticket : StartClock) (submitted : SubmittedStart r (project r input) n id ticket)
    (joint : JointLaunchAvailability r (project r input) (.send id ticket)) :
    ∃ m > n, ¬ PendingStart (r.state m) id ticket :=
  submittedStartLeavesQueueOrInvalidated r input boot service cfg n id ticket submitted (Or.inl joint)

#print axioms submittedStartLeavesQueueOrInvalidated
#print axioms openDrainEpochPersists
#print axioms unsentHasOpenStampAtCut
#print axioms submittedStartLeavesQueue

end Engine.V7.Contracts.Proofs.R9A
