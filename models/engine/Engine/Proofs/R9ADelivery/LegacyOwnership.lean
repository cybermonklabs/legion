import Engine.Proofs.R9ADelivery.TypedService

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

#print axioms legacyOwnsDeliveryOfExactEntry
#print axioms legacyOwnerCutOfConclusion

end Engine.V7.Contracts.Proofs.R9ADelivery
