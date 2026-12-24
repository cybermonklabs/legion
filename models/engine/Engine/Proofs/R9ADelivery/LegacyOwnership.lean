import Engine.Proofs.R9ADelivery.TypedService
import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9ADelivery.LateSource

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- Over one legacy tenure, the original source clock and reservation
certify the exact duty, not just the issue's owner. -/
theorem legacyOwnsDeliveryOfExactEntry (r : Runner Original) (b : Boundary) (boot : Boots r)
    {entry n owned : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    (entryBefore : entry ≤ owned) (observedBefore : n ≤ owned)
    (entryOwner : LegacyDeciderOwns r entry key)
    (authored : LegacyDutySource r entry key duty ∨ LegacyCarriedDuty r b entry key duty)
    (ownerCut : LegacyDeliveryOwnerCut r n owned key res) (reservationKey : res.key = key)
    (firstOpen : DutyOpen (r.state (min entry n)) key duty)
    (lastOpen : DutyOpen (r.state owned) key duty)
    (tenure : ∀ k, min entry n ≤ k → k ≤ owned →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have beforeObservation : min entry n ≤ n := Nat.min_le_right ..
  obtain ⟨atEntry, entryKey, _, entrySource⟩ := dutyOpenHasSource firstOpen
  obtain ⟨observed, observedSource, observedKey, observedSince, observedDeadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (min entry n) n duty atEntry entrySource beforeObservation
  have keyAtObservation := observedKey.trans entryKey
  have lastCurrent := (tenure owned (Nat.le_trans beforeObservation observedBefore) (Nat.le_refl _)).2.1
  obtain ⟨last, eligible, lastKey, lastSince, lastDeadline, lastNudge⟩ :=
    openDutyCanCarryOriginalSource r boot observedSource keyAtObservation observedBefore lastCurrent lastOpen
  refine ⟨entry, owned, res, observed, entryBefore, observedBefore, entryOwner, authored, ownerCut,
    observedSource, keyAtObservation, reservationKey, ?_, last,
    (NativeDutyDrain.eligibleSource eligible).1, lastKey.symm.trans keyAtObservation,
    lastSince.symm, lastDeadline.symm, lastNudge⟩
  intro k lo hi
  obtain ⟨held, current, notNative⟩ := tenure k lo hi
  obtain ⟨retained, retainedSource, _, since, deadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (min entry n) k duty atEntry entrySource lo
  have clock := dutyClockReadsSource (r.state k) duty
  rw [retainedSource, Option.map_some, since, deadline, ← observedSince, ← observedDeadline] at clock
  exact ⟨held, current, notNative, clock.symm⟩

/-- A covered drain conclusion supplies the post-install owner cut. -/
theorem legacyOwnerCutOfConclusion (r : Runner Original)
    {n fence settled old : Nat} {key : EscalationKey} {res : Admission.Reservation} {limits : Limits}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (configured : (r.state settled).native.limits = some limits)
    (inside : fence < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (before : CutoverRunAt (r.state fence) key old res)
    (window : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (installsLegacy : (if abort then owner else target) = .a1)
    (installed : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res) :
    LegacyDeliveryOwnerCut r n (settled + 1) key res := by
  exact ⟨cutoverInstallsLegacyImmediately r configured cutover installsLegacy installed,
    Or.inr ⟨fence, settled, old, owner, target, abort, inside, beforeInstall, rfl,
      fenced, before, window, cutover, installsLegacy, installed⟩⟩

/-- No historical search beyond the source's own certificate is needed
when the observation is already in that installed legacy generation. -/
theorem legacyObservedSourceHasOwner (r : Runner Original) (b : Boundary) (boot : Boots r)
    {n : Nat} {key : EscalationKey} {duty : DutyId}
    (legacy : LegacyDeciderOwns r n key) (source : LegacyDutySource r n key duty)
    (current : (timed (r.state n)).current key) (opened : DutyOpen (r.state n) key duty) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have installed := legacy
  obtain ⟨_, res, _, _, _, held, reservationKey, phase, _⟩ := installed
  refine legacyOwnsDeliveryOfExactEntry r b boot (n := n) (entry := n) (owned := n) (res := res)
    (Nat.le_refl n) (Nat.le_refl n) legacy (Or.inl source) ⟨legacy, Or.inl rfl⟩
    reservationKey (by simpa using opened) opened ?_
  intro k lower upper
  have same : k = n := by
    have lower' : n ≤ k := by simpa using lower
    exact Nat.le_antisymm upper lower'
  subst k
  exact ⟨held, current, fun native => by cases phase.symm.trans native⟩

#print axioms legacyObservedSourceHasOwner

/-- A new source in the reverse drain is assigned to A1 by its actual
abort. The birth and original clock are certified at the installing cut. -/
theorem reverseAbortOwnsLateSource (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence birth settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (afterFence : fence < birth) (beforeQuery : birth < n) (beforeAbort : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a1 .a2)
    (before : CutoverRunAt (r.state fence) key old res)
    (writer : r.owner birth = .dispatch) (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (timed (r.state k)).current key)
    (abort : CutoverConclusion r settled key.issue (old + 1) .a1 .a2 true)
    (installed : CutoverRunAt (r.state (settled + 1)) key (old + 2) res)
    (currentAfter : (timed (r.state (settled + 1))).current key)
    (stillOpen : ∀ k ≥ n, DutyOpen (r.state k) key duty) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have cfg := (r.configurationIsImmutable settled).trans configured
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (inside k lo hi).2.1
  have blank := lateBirthInEitherDrainHasNoOldTypedRows r boot configured (last := settled) fenced afterFence
    duty missing phase (fun k lo hi => (inside k lo hi).2.2.1)
  have exactSource := sourceDebtStaysInsideDrain r boot configured (duty := duty) born sameKey
    (show birth + 1 ≤ settled by omega) (fun k lo hi => phase k (by omega) (by omega))
  obtain ⟨_, noLegacyCut, _, _, noSuccessor⟩ := blank settled (by omega) (Nat.le_refl _)
  have ownerCut := legacyOwnerCutOfConclusion r cfg (by omega : fence < n) beforeAbort fenced before
    (fun k lo hi => ⟨(inside k lo hi).1, phase k lo hi, (inside k lo hi).2.2.1⟩) abort rfl installed
  have legacy := ownerCut.1
  have openAfter := stillOpen (settled + 1) (by omega)
  have installedSource := legacyLateSourceOfExactHistory r boot cfg afterFence (by omega)
    (Nat.lt_succ_self settled) fenced before writer sameKey missing born
    (by
      intro k lo hi
      obtain ⟨snapshot, _, proposal, disposition, _⟩ := blank k lo hi
      exact ⟨(inside k lo hi).1, phase k lo hi, (inside k lo hi).2.2.1, snapshot, proposal, disposition⟩)
    exactSource abort rfl installed noSuccessor noLegacyCut
    (by
      intro k lo hi
      have same : k = settled + 1 := by omega
      subst k
      exact ⟨installed.2.1, currentAfter, fun native => by cases abort.2.2.2.2.2.1.symm.trans native⟩)
    openAfter legacy
  refine legacyOwnsDeliveryOfExactEntry r b boot (entry := settled + 1) (owned := settled + 1)
    (Nat.le_refl _) (by omega) legacy (Or.inl installedSource) ownerCut installed.2.2
    ?_ openAfter ?_
  · simpa [Nat.min_eq_right (show n ≤ settled + 1 by omega)] using stillOpen n (Nat.le_refl _)
  · intro k lo hi
    have pastObservation : n ≤ k := by simpa [Nat.min_eq_right (show n ≤ settled + 1 by omega)] using lo
    by_cases beforeConclusion : k ≤ settled
    · obtain ⟨run, draining, _, current⟩ := inside k (by omega) beforeConclusion
      exact ⟨run.2.1, current, fun native => by cases draining.symm.trans native⟩
    · have same : k = settled + 1 := by omega
      subst k
      exact ⟨installed.2.1, currentAfter, fun native => by cases abort.2.2.2.2.2.1.symm.trans native⟩

#print axioms reverseAbortOwnsLateSource

/-- Aborting the reverse drain retains an earlier legacy assignment on
the same reservation, even if the source was never in a typed snapshot. -/
theorem reverseAbortRetainsEarlierOwner (r : Runner Original) (b : Boundary) (boot : Boots r)
    {n entry fence settled old : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    {limits : Limits} (configured : (r.state settled).native.limits = some limits)
    (earlier : entry ≤ n) (inDrain : fence < n) (beforeAbort : n ≤ settled)
    (entryOwner : LegacyDeciderOwns r entry key)
    (source : LegacyDutySource r entry key duty ∨ LegacyCarriedDuty r b entry key duty)
    (entryOpen : DutyOpen (r.state entry) key duty)
    (beforeObservation : ∀ k, entry ≤ k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2)
    (fenced : IssueFenceAt r key.issue old fence .a1 .a2)
    (before : CutoverRunAt (r.state fence) key old res)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (timed (r.state k)).current key)
    (abort : CutoverConclusion r settled key.issue (old + 1) .a1 .a2 true)
    (installed : CutoverRunAt (r.state (settled + 1)) key (old + 2) res)
    (currentAfter : (timed (r.state (settled + 1))).current key)
    (openAfter : DutyOpen (r.state (settled + 1)) key duty) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have ownerCut := legacyOwnerCutOfConclusion r configured inDrain beforeAbort fenced before
    (fun k lo hi => ⟨(inside k lo hi).1, (inside k lo hi).2.1, (inside k lo hi).2.2.1⟩) abort rfl installed
  refine legacyOwnsDeliveryOfExactEntry r b boot (entry := entry) (owned := settled + 1)
    (by omega) (by omega) entryOwner source ownerCut installed.2.2 ?_ openAfter ?_
  · simpa [Nat.min_eq_left earlier] using entryOpen
  · intro k lo hi
    have afterEntry : entry ≤ k := by simpa [Nat.min_eq_left earlier] using lo
    by_cases beforeQuery : k ≤ n
    · exact beforeObservation k afterEntry beforeQuery
    · by_cases beforeConclusion : k ≤ settled
      · obtain ⟨run, draining, _, current⟩ := inside k (by omega) beforeConclusion
        exact ⟨run.2.1, current, fun native => by cases draining.symm.trans native⟩
      · have same : k = settled + 1 := by omega
        subst k
        exact ⟨installed.2.1, currentAfter, fun native => by cases abort.2.2.2.2.2.1.symm.trans native⟩

#print axioms reverseAbortRetainsEarlierOwner

#print axioms legacyOwnsDeliveryOfExactEntry
#print axioms legacyOwnerCutOfConclusion

end Engine.V7.Contracts.Proofs.R9ADelivery
