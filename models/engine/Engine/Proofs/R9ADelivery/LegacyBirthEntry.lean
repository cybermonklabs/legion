import Engine.Proofs.R9ADelivery.LegacyBirth

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- Find the first installed legacy cut that can own a source born after
its last A2 fence and before a later active A1 observation. The source
may be born in the native drain, in active A1, or in a reverse drain
that aborts without returning to A2. -/
theorem legacyBirthHasEntryBeforeActiveCut (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence install birth limit old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (afterFence : fence < birth) (bornByLimit : birth < limit)
    (installBeforeLimit : install < limit)
    (nativeFence : IssueFenceAt r key.issue old fence .a2 .a1)
    (nativeRun : CutoverRunAt (r.state fence) key old res)
    (nativeDrain : ∀ k, fence < k → k ≤ install →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1)
    (handoff : CutoverConclusion r install key.issue (old + 1) .a2 .a1 false)
    (installed : CutoverRunAt (r.state (install + 1)) key (old + 1) res)
    (legacyAtLimit : ((r.state limit).native.drain.ledger (timed (r.state limit)) key.issue).phase = .active .a1)
    (tenure : ∀ k, install < k → k ≤ limit →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2)
    (writer : r.owner birth = .dispatch) (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (openAfterBirth : ∀ k, birth < k → k ≤ limit → DutyOpen (r.state k) key duty) :
    ∃ entry, install < entry ∧ entry ≤ limit ∧ birth < entry ∧
      LegacyDeciderOwns r entry key ∧ LegacyDutySource r entry key duty := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  have notControl := dutyBirthIsNotControlEdge r missing born
  have runAt (k epoch : Nat) (lower : install < k) (upper : k ≤ limit) (row : Issue)
      (found : (world (r.state k)).dispatch.issues key.issue = some row) (stamp : row.modeEpoch = epoch) :
      CutoverRunAt (r.state k) key epoch res := by
    obtain ⟨held, ⟨actual, stored, exactKey, _⟩, _⟩ := tenure k lower upper
    have same := Option.some.inj (found.symm.trans stored)
    subst actual
    exact ⟨⟨row, found, exactKey.symm, stamp⟩, held, installed.2.2⟩
  by_cases beforeInstall : birth < install
  · have ⟨owner, source⟩ := sourceBornInsideDrainHasLegacyEntry r boot configured afterFence beforeInstall nativeFence
      nativeRun writer sameKey missing born nativeDrain handoff rfl installed
      (tenure (install + 1) (by omega) (by omega)).2.1 (openAfterBirth (install + 1) (by omega) (by omega))
    exact ⟨install + 1, by omega, by omega, by omega, owner, source⟩
  have afterInstall : install < birth := by
    by_cases same : birth = install
    · subst birth
      exact (notControl.2 _ _ _ _ _ handoff).elim
    · omega
  cases phase : ((r.state (birth + 1)).native.drain.ledger (timed (r.state (birth + 1))) key.issue).phase with
  | active owner =>
    cases owner with
    | a2 => exact ((tenure (birth + 1) (by omega) (by omega)).2.2 phase).elim
    | a1 =>
      obtain ⟨owner, source⟩ := sourceWrittenInActiveLegacyHasEntry r boot configured afterInstall handoff installed phase
        (fun k lo hi => ⟨(tenure k lo (by omega)).1, (tenure k lo (by omega)).2.1⟩)
        writer sameKey missing born (openAfterBirth (birth + 1) (by omega) (by omega))
      exact ⟨birth + 1, by omega, by omega, by omega, owner, source⟩
  | draining owner target =>
    have observedPhase : IssueDrainPhase (r.state (birth + 1)) key.issue owner target := phase
    obtain ⟨reverseFence, reverseOld, prior, actualFence, history⟩ :=
      initialDrainingCutHasExactFence r boot configured (birth + 1) key.issue owner target observedPhase
    have afterFirst : install < reverseFence := by
      apply Classical.byContradiction
      intro notLater
      by_cases same : reverseFence = install
      · subst reverseFence
        cases handoff.2.2.1.symm.trans actualFence.1
      · have conflicting := (history (install + 1) (by omega) (by omega)).1
        cases handoff.2.2.2.2.2.1.symm.trans conflicting
    have ownerIsLegacy : owner = .a1 := by
      cases owner
      · rfl
      · exact ((tenure reverseFence afterFirst (by omega)).2.2 actualFence.1).elim
    subst owner
    obtain ⟨wasOwner, active, distinct⟩ := R9ARecovery.selectedFenceRequiresDifferentActive r reverseFence key.issue target
      (cfg reverseFence) actualFence.2.2
    have wasLegacy := OpaqueModeDrain.Phase.active.inj (active.symm.trans actualFence.1)
    subst wasOwner
    have targetNative : target = .a2 := by cases target <;> first | exact (distinct rfl).elim | rfl
    subst target
    obtain ⟨actualStart, reverseEnd, epoch, beforeProbe, afterProbe, beforeLimit, reverse, inReverse, aborted⟩ :=
      reverseDrainHadActualAbortBeforeA1 r boot configured (Nat.le_of_lt bornByLimit) phase legacyAtLimit
        (fun k lo hi => (tenure k (by omega) hi).2.2)
    have abortAfterInstall : install < actualStart := by
      apply Classical.byContradiction
      intro notLater
      by_cases same : actualStart = install
      · subst actualStart
        cases handoff.2.2.1.symm.trans reverse.1
      · have conflicting := (inReverse (install + 1) (by omega) (by omega)).1
        cases handoff.2.2.2.2.2.1.symm.trans conflicting
    have reverseBeforeBirth : actualStart < birth := by
      by_cases same : actualStart = birth
      · subst actualStart
        exact (notControl.1 _ _ _ _ reverse).elim
      · omega
    obtain ⟨beforeRow, foundBefore, beforeStamp⟩ := fenceReadsAlignedRow r (cfg actualStart) reverse
    obtain ⟨_, cert⟩ := Ownership.certifiedConclusionAt r reverseEnd key.issue (epoch + 2) (cfg reverseEnd)
      (cutoverHasConclusionLabel r aborted)
    obtain ⟨afterRow, foundAfter, afterStamp, _⟩ := cert.reflection
    have reverseWindow (k : Nat) (lo : actualStart < k) (hi : k ≤ reverseEnd) :
        CutoverRunAt (r.state k) key (epoch + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 := by
      obtain ⟨draining, stamp⟩ := inReverse k lo hi
      obtain ⟨row, found, aligned⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue .a1 .a2 draining
      exact ⟨runAt k (epoch + 1) (by omega) (by omega) row found (aligned.trans stamp), draining⟩
    obtain ⟨owner, source⟩ := sourceBornInsideDrainHasLegacyEntry r boot configured reverseBeforeBirth (by omega)
      reverse (runAt actualStart epoch abortAfterInstall (by omega) beforeRow foundBefore beforeStamp)
      writer sameKey missing born reverseWindow aborted rfl
      (runAt (reverseEnd + 1) (epoch + 2) (by omega) (by omega) afterRow foundAfter afterStamp)
      (tenure (reverseEnd + 1) (by omega) (by omega)).2.1 (openAfterBirth (reverseEnd + 1) (by omega) (by omega))
    exact ⟨reverseEnd + 1, by omega, by omega, by omega, owner, source⟩

#print axioms legacyBirthHasEntryBeforeActiveCut

end Engine.V7.Contracts.Proofs.R9ADelivery
