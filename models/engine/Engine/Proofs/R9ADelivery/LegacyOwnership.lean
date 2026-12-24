import Engine.Proofs.R9ADelivery.TypedService
import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9ADelivery.LateSource

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- The clock from the original source remains the clock of the last
opening; reopening eligibility is not a new timer write. -/
theorem lastDutyOpeningOfForwardRun (r : Runner Original) (boot : Boots r)
    {opened through : Nat} {key : EscalationKey} {duty : DutyId} {debt : NativeDutyDrain.Debt}
    (beforeEnd : opened < through) (closed : ¬ DutyOpen (r.state opened) key duty)
    (source : NativeDutyDrain.source (timed (r.state (opened + 1))) duty.native = some debt)
    (sameKey : debt.key = key)
    (staysOpen : ∀ k, opened < k → k ≤ through → DutyOpen (r.state k) key duty) :
    LastDutyOpening r opened through key duty debt := by
  refine ⟨beforeEnd, closed, source, sameKey, ?_⟩
  intro k lower upper
  obtain ⟨now, saved, _, since, deadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (opened + 1) k duty debt source (by omega)
  have clock := dutyClockReadsSource (r.state k) duty
  rw [saved, Option.map_some, since, deadline] at clock
  exact ⟨staysOpen k lower upper, clock.symm⟩

#print axioms lastDutyOpeningOfForwardRun

/-- If the duty is closed at an earlier cut and open at a later one,
take the last actual closed-to-open edge, not the first source write. -/
theorem dutyHasLastOpeningAfterClosedCut (r : Runner Original) (boot : Boots r)
    {lower upper : Nat} {key : EscalationKey} {duty : DutyId}
    (ordered : lower ≤ upper) (closed : ¬ DutyOpen (r.state lower) key duty)
    (opened : DutyOpen (r.state upper) key duty) :
    ∃ edge ≥ lower, ∃ debt, LastDutyOpening r edge upper key duty debt := by
  induction upper with
  | zero =>
    have eq : lower = 0 := by omega
    subst lower
    exact (closed opened).elim
  | succ previous ih =>
    have earlier : lower ≤ previous := by
      apply Classical.byContradiction
      intro beyond
      have eq : lower = previous + 1 := by omega
      subst lower
      exact closed opened
    by_cases kept : DutyOpen (r.state previous) key duty
    · obtain ⟨edge, afterLower, debt, certificate⟩ := ih earlier kept
      refine ⟨edge, afterLower, debt, lastDutyOpeningOfForwardRun r boot (by have := certificate.1; omega)
        certificate.2.1 certificate.2.2.1 certificate.2.2.2.1 ?_⟩
      intro k lo hi
      by_cases before : k ≤ previous
      · exact (certificate.2.2.2.2 k lo before).1
      · have eq : k = previous + 1 := by omega
        subst k
        exact opened
    · obtain ⟨debt, sameKey, _, source⟩ := dutyOpenHasSource opened
      refine ⟨previous, earlier, debt, lastDutyOpeningOfForwardRun r boot (Nat.lt_succ_self _) kept source sameKey ?_⟩
      intro k lo hi
      have eq : k = previous + 1 := by omega
      subst k
      exact opened

#print axioms dutyHasLastOpeningAfterClosedCut

theorem missingBeforeOpeningIsClosed {s : RuleRunner.State} {key : EscalationKey} {duty : DutyId}
    (missing : NativeDutyDrain.source (timed s) duty.native = none) : ¬ DutyOpen s key duty := by
  intro opened
  obtain ⟨_, _, _, stored⟩ := dutyOpenHasSource opened
  rw [missing] at stored
  cases stored

#print axioms missingBeforeOpeningIsClosed

/-- Over one legacy tenure, the original source clock and reservation
certify the exact duty, not just the issue's owner. -/
theorem legacyOwnsDeliveryOfExactEntry (r : Runner Original) (b : Boundary) (boot : Boots r)
    {entry n owned opened : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    {openingDebt : NativeDutyDrain.Debt}
    (entryBefore : entry ≤ owned) (observedBefore : n ≤ owned)
    (entryOwner : LegacyDeciderOwns r entry key)
    (openedBefore : opened < min entry n) (opening : LastDutyOpening r opened owned key duty openingDebt)
    (assigned : LegacyDeciderOwns r entry key (some opened) ∨
      LateSourceInstalledInLegacy r opened entry key duty openingDebt ∨ LegacyCarriedDuty r b entry key duty)
    (ownerCut : LegacyDeliveryOwnerCut r n owned key res) (reservationKey : res.key = key)
    (tenure : ∀ k, min entry n ≤ k → k ≤ owned →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have opensThrough := opening.2.2.2.2
  have observedOpen := (opensThrough n (by omega) observedBefore).1
  have lastOpen := (opensThrough owned (by omega) (Nat.le_refl _)).1
  obtain ⟨observed, keyAtObservation, _, observedSource⟩ := dutyOpenHasSource observedOpen
  have lastCurrent := (tenure owned (by omega) (Nat.le_refl _)).2.1
  obtain ⟨last, eligible, lastKey, lastSince, lastDeadline, lastNudge⟩ :=
    openDutyCanCarryOriginalSource r boot observedSource keyAtObservation observedBefore lastCurrent lastOpen
  exact ⟨entry, owned, res, observed, opened, openingDebt, entryBefore, observedBefore, openedBefore, entryOwner,
    opening, assigned, ownerCut, observedSource, keyAtObservation, reservationKey, tenure, last,
    (NativeDutyDrain.eligibleSource eligible).1, lastKey.symm.trans keyAtObservation,
    lastSince.symm, lastDeadline.symm, lastNudge⟩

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

/-- The exact last opening was not in the old typed table. It takes
the responsibility installed by the actual covered conclusion. -/
theorem untabledOpeningTakesLegacyInstall (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence birth settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (afterFence : fence < birth) (beforeQuery : birth < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (before : CutoverRunAt (r.state fence) key old res)
    (opening : LastDutyOpening r birth (settled + 1) key duty debt)
    (blank : ∀ k, fence < k → k ≤ settled →
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.legacyWorkerCuts (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.proposals (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.dispositions (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (timed (r.state k)).current key)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (toLegacy : (if abort then owner else target) = .a1)
    (installed : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (currentAfter : (timed (r.state (settled + 1))).current key) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have cfg := (r.configurationIsImmutable settled).trans configured
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (inside k lo hi).2.1
  have exactSource := sourceDebtStaysInsideDrain r boot configured (duty := duty) opening.2.2.1 opening.2.2.2.1
    (show birth + 1 ≤ settled by omega) (fun k lo hi => phase k (by omega) (by omega))
  obtain ⟨_, noLegacyCut, _, _, noSuccessor⟩ := blank settled (by omega) (Nat.le_refl _)
  have ownerCut := legacyOwnerCutOfConclusion r cfg (by omega : fence < n) beforeInstall fenced before
    (fun k lo hi => ⟨(inside k lo hi).1, phase k lo hi, (inside k lo hi).2.2.1⟩) cutover toLegacy installed
  have legacy := ownerCut.1
  have activeA1 := cutover.2.2.2.2.2.1.trans (congrArg OpaqueModeDrain.Phase.active toLegacy)
  have installedSource := legacyLateOpeningOfExactHistory r cfg afterFence (by omega)
    (Nat.lt_succ_self settled) fenced before
    (by
      intro k lo hi
      obtain ⟨snapshot, _, proposal, disposition, _⟩ := blank k lo hi
      exact ⟨(inside k lo hi).1, phase k lo hi, (inside k lo hi).2.2.1, snapshot, proposal, disposition⟩)
    exactSource cutover toLegacy installed noSuccessor noLegacyCut
    (by
      intro k lo hi
      have same : k = settled + 1 := by omega
      subst k
      exact ⟨installed.2.1, currentAfter, fun native => by cases activeA1.symm.trans native⟩)
    legacy
  refine legacyOwnsDeliveryOfExactEntry r b boot (entry := settled + 1) (owned := settled + 1)
    (Nat.le_refl _) (by omega) legacy (by omega) opening (Or.inr (Or.inl installedSource)) ownerCut installed.2.2 ?_
  intro k lo hi
  have pastObservation : n ≤ k := by simpa [Nat.min_eq_right (show n ≤ settled + 1 by omega)] using lo
  by_cases beforeConclusion : k ≤ settled
  · obtain ⟨run, draining, _, current⟩ := inside k (by omega) beforeConclusion
    exact ⟨run.2.1, current, fun native => by cases draining.symm.trans native⟩
  · have same : k = settled + 1 := by omega
    subst k
    exact ⟨installed.2.1, currentAfter, fun native => by cases activeA1.symm.trans native⟩

#print axioms untabledOpeningTakesLegacyInstall

/-- A new source in the reverse drain is assigned to A1 by its actual abort. -/
theorem reverseAbortOwnsLateSource (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence birth settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (afterFence : fence < birth) (beforeQuery : birth < n) (beforeAbort : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a1 .a2)
    (before : CutoverRunAt (r.state fence) key old res)
    (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (timed (r.state k)).current key)
    (abort : CutoverConclusion r settled key.issue (old + 1) .a1 .a2 true)
    (installed : CutoverRunAt (r.state (settled + 1)) key (old + 2) res)
    (currentAfter : (timed (r.state (settled + 1))).current key)
    (stillOpen : ∀ k, birth < k → k ≤ settled + 1 → DutyOpen (r.state k) key duty) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have opening := lastDutyOpeningOfForwardRun r boot (show birth < settled + 1 by omega)
    (missingBeforeOpeningIsClosed missing) born sameKey stillOpen
  have blank := lateBirthInEitherDrainHasNoOldTypedRows r boot configured (last := settled) fenced afterFence
    duty missing (fun k lo hi => (inside k lo hi).2.1) (fun k lo hi => (inside k lo hi).2.2.1)
  exact untabledOpeningTakesLegacyInstall r b boot configured afterFence beforeQuery beforeAbort fenced before
    opening blank inside abort rfl installed currentAfter

#print axioms reverseAbortOwnsLateSource

/-- Aborting the reverse drain retains an earlier legacy assignment on
the same reservation, even if the source was never in a typed snapshot. -/
theorem reverseAbortRetainsEarlierOwner (r : Runner Original) (b : Boundary) (boot : Boots r)
    {n entry fence settled old opened : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    {openingDebt : NativeDutyDrain.Debt}
    {limits : Limits} (configured : (r.state settled).native.limits = some limits)
    (earlier : entry ≤ n) (inDrain : fence < n) (beforeAbort : n ≤ settled)
    (entryOwner : LegacyDeciderOwns r entry key)
    (openedBefore : opened < entry)
    (opening : LastDutyOpening r opened (settled + 1) key duty openingDebt)
    (assigned : LegacyDeciderOwns r entry key (some opened) ∨
      LateSourceInstalledInLegacy r opened entry key duty openingDebt ∨ LegacyCarriedDuty r b entry key duty)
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
    (currentAfter : (timed (r.state (settled + 1))).current key) :
    LegacyOwnsDeliveryDuty r b n key duty := by
  have ownerCut := legacyOwnerCutOfConclusion r configured inDrain beforeAbort fenced before
    (fun k lo hi => ⟨(inside k lo hi).1, (inside k lo hi).2.1, (inside k lo hi).2.2.1⟩) abort rfl installed
  refine legacyOwnsDeliveryOfExactEntry r b boot (entry := entry) (owned := settled + 1)
    (by omega) (by omega) entryOwner (by omega) opening assigned ownerCut installed.2.2 ?_
  intro k lo hi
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
