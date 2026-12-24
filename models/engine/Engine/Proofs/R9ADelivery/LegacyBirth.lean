import Engine.Proofs.R9ADelivery.InstalledCutover
import Engine.Proofs.R9ADelivery.LegacyOwnership
import Engine.Proofs.R9ARecovery.FirstFence

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- If a covered conclusion installs A1, a source born inside that
drain gets a legacy birth certificate even without a typed carry. -/
theorem sourceBornInsideDrainHasLegacyEntry (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence birth install old : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    {previous target : OpaqueModeDrain.Mode} {aborted : Bool}
    (laterBirth : fence < birth) (beforeInstall : birth < install)
    (fenced : IssueFenceAt r key.issue old fence previous target)
    (before : CutoverRunAt (r.state fence) key old res)
    (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (window : ∀ k, fence < k → k ≤ install →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue previous target)
    (finish : CutoverConclusion r install key.issue (old + 1) previous target aborted)
    (toLegacy : (if aborted then previous else target) = .a1)
    (installed : CutoverRunAt (r.state (install + 1)) key (if aborted then old + 2 else old + 1) res)
    (current : (timed (r.state (install + 1))).current key) :
    LegacyDeciderOwns r (install + 1) key ∧
      LateSourceInstalledInLegacy r birth (install + 1) key duty debt := by
  have cfg := (r.configurationIsImmutable install).trans configured
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ install) := (window k lo hi).2
  have epoch (k : Nat) (lo : fence < k) (hi : k ≤ install) :
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 := by
    obtain ⟨row, found, aligned⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue previous target (phase k lo hi)
    obtain ⟨recorded, stored, _, stamp⟩ := (window k lo hi).1.1
    have same := Option.some.inj (stored.symm.trans found)
    subst recorded
    exact aligned.symm.trans stamp
  have blank := lateBirthInEitherDrainHasNoOldTypedRows r boot configured (last := install) fenced laterBirth
    duty missing phase epoch
  have saved := sourceDebtStaysInsideDrain r boot configured (duty := duty) born sameKey
    (show birth + 1 ≤ install by omega) (fun k lo hi => phase k (by omega) (by omega))
  have owner := cutoverInstallsLegacyImmediately r cfg finish toLegacy installed
  obtain ⟨_, noLegacy, _, _, noSuccessor⟩ := blank install (by omega) (Nat.le_refl _)
  refine ⟨owner, legacyLateOpeningOfExactHistory r cfg laterBirth beforeInstall (Nat.lt_succ_self _) fenced
    before ?_ saved finish toLegacy installed noSuccessor noLegacy ?_ owner⟩
  · intro k lo hi
    obtain ⟨snapshot, _, proposal, disposition, _⟩ := blank k lo hi
    exact ⟨(window k lo hi).1, phase k lo hi, epoch k lo hi, snapshot, proposal, disposition⟩
  · intro k lo hi
    have same : k = install + 1 := by omega
    subst k
    have phaseAtInstall := finish.2.2.2.2.2.1.trans (congrArg OpaqueModeDrain.Phase.active toLegacy)
    exact ⟨installed.2.1, current, fun active => by cases phaseAtInstall.symm.trans active⟩

#print axioms sourceBornInsideDrainHasLegacyEntry


/-- Attach an opening in active A1 to its last actual installation,
whether or not it also wrote a new durable source. -/
theorem openingInActiveLegacyHasEntry (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {handoff nativeEpoch birth : Nat} {key : EscalationKey} {res : Admission.Reservation}
    (afterHandoff : handoff < birth)
    (initialSwitch : CutoverConclusion r handoff key.issue nativeEpoch .a2 .a1 false)
    (initialRun : CutoverRunAt (r.state (handoff + 1)) key nativeEpoch res)
    (atEntry : ((r.state (birth + 1)).native.drain.ledger (timed (r.state (birth + 1))) key.issue).phase = .active .a1)
    (tenure : ∀ k, handoff < k → k ≤ birth + 1 →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key)
    (notInstalling : ∀ epoch old target abort, ¬ CutoverConclusion r birth key.issue epoch old target abort) :
    LegacyDeciderOwns r (birth + 1) key ∧ LegacyDeciderOwns r (birth + 1) key (some birth) := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  have certify {m epoch : Nat} {owner target : OpaqueModeDrain.Mode} {abort : Bool}
      (afterStart : handoff ≤ m) (beforeBirth : m < birth)
      (cutover : CutoverConclusion r m key.issue epoch owner target abort)
      (installsLegacy : (if abort then owner else target) = .a1)
      (era : ∀ k, m < k → k ≤ birth + 1 →
        ActiveIssueGenerationAt (r.state k) key.issue .a1 (if abort then epoch + 1 else epoch)) :
      LegacyDeciderOwns r (birth + 1) key (some birth) := by
    obtain ⟨⟨row, found, stamp, mode⟩, active, ledgerEpoch⟩ := era (birth + 1) (by omega) (Nat.le_refl _)
    obtain ⟨held, visible, recorded, exactKey, _⟩ := tenure (birth + 1) (by omega) (Nat.le_refl _)
    have same := Option.some.inj (found.symm.trans recorded)
    subst visible
    have nonNative : row.stepless = false := by
      cases native : row.stepless
      · rfl
      · simp [NativeDrain.issueMode, native] at mode
    refine ⟨row, res, found, exactKey.symm, nonNative, held, initialRun.2.2, active, ledgerEpoch.trans stamp.symm,
      m, by omega, epoch, owner, target, abort, ⟨cutover, installsLegacy, stamp.symm⟩, beforeBirth, by omega, ?_⟩
    intro k later before
    obtain ⟨⟨rowAt, stored, rowEpoch, _⟩, phase, aligned⟩ := era k later before
    obtain ⟨stillHeld, known, present, belongs, _⟩ := tenure k (by omega) before
    have same := Option.some.inj (stored.symm.trans present)
    subst known
    exact ⟨⟨⟨rowAt, stored, belongs.symm, rowEpoch.trans stamp.symm⟩, stillHeld, initialRun.2.2⟩,
      phase, aligned.trans stamp.symm⟩
  obtain ⟨row, found, _, stamp, mode⟩ := conclusionReflectsExactRun r (cfg handoff) initialSwitch initialRun
  have initial : ActiveIssueGenerationAt (r.state (handoff + 1)) key.issue .a1 nativeEpoch :=
    ⟨⟨row, found, stamp, mode⟩, initialSwitch.2.2.2.2.2.1, initialSwitch.2.2.2.2.2.2.1⟩
  have assigned : LegacyDeciderOwns r (birth + 1) key (some birth) := by
    rcases activeIssueHasInstalledGeneration r configured (handoff + 1) (birth + 1) key.issue initial ⟨.a1, atEntry⟩ with
      same | ⟨m, after, earlier, generation, owner, installed, era⟩
    · exact certify (Nat.le_refl _) afterHandoff initialSwitch rfl (fun k lo hi => same k (by omega) hi)
    · obtain ⟨epoch, old, target, abort, cutover, exactEpoch, decider⟩ :=
        certifiedInstalledControlHasCutover r boot (cfg m) installed
      have beforeBirth : m < birth := by
        by_cases eq : m = birth
        · subst m
          exact (notInstalling _ _ _ _ cutover).elim
        · omega
      have actualOwner : owner = .a1 :=
        OpaqueModeDrain.Phase.active.inj ((era (birth + 1) earlier (Nat.le_refl _)).2.1.symm.trans atEntry)
      rw [actualOwner] at decider era
      refine certify (by omega) beforeBirth cutover decider ?_
      intro k lo hi
      rw [exactEpoch]
      exact era k lo hi
  have certificate := assigned
  obtain ⟨row, res, found, keyMatch, nonNative, held, belongs, active, stamp,
    m, earlier, epoch, old, target, abort, installed, _, _, _⟩ := certificate
  exact ⟨⟨row, res, found, keyMatch, nonNative, held, belongs, active, stamp,
    m, earlier, epoch, old, target, abort, installed⟩, assigned⟩

#print axioms openingInActiveLegacyHasEntry

theorem sourceWrittenInActiveLegacyHasEntry (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {handoff nativeEpoch birth : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (afterHandoff : handoff < birth)
    (initialSwitch : CutoverConclusion r handoff key.issue nativeEpoch .a2 .a1 false)
    (initialRun : CutoverRunAt (r.state (handoff + 1)) key nativeEpoch res)
    (atEntry : ((r.state (birth + 1)).native.drain.ledger (timed (r.state (birth + 1))) key.issue).phase = .active .a1)
    (tenure : ∀ k, handoff < k → k ≤ birth + 1 →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt) :
    LegacyDeciderOwns r (birth + 1) key ∧ LegacyDeciderOwns r (birth + 1) key (some birth) :=
  openingInActiveLegacyHasEntry r boot configured afterHandoff initialSwitch initialRun atEntry tenure
    (fun epoch old target abort => (dutyBirthIsNotControlEdge r missing born).2 _ epoch old target abort)

#print axioms sourceWrittenInActiveLegacyHasEntry

/-- A reverse drain followed by active A1, with no A2 cut in between,
has an actual first abort at an edge between those two observations. -/
theorem reverseDrainHadActualAbortBeforeA1 (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {observed n issue : Nat} (ordered : observed ≤ n)
    (reverse : IssueDrainPhase (r.state observed) issue .a1 .a2)
    (legacy : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active .a1)
    (noNative : ∀ k, observed ≤ k → k ≤ n →
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).phase ≠ .active .a2) :
    ∃ fence settled old, fence < observed ∧ observed ≤ settled ∧ settled < n ∧
      IssueFenceAt r issue old fence .a1 .a2 ∧
      (∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) issue .a1 .a2 ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = old + 1) ∧
      CutoverConclusion r settled issue (old + 1) .a1 .a2 true := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨fence, old, earlier, actual, history⟩ :=
    initialDrainingCutHasExactFence r boot configured observed issue .a1 .a2 reverse
  obtain ⟨initial, stamp⟩ := history (fence + 1) (by omega) (by omega)
  let exits (k : Nat) := ∃ gen, Ownership.Concludes (r.state k) (r.event k) issue gen
  have hasExit : ∃ k, fence + 1 ≤ k ∧ k ≤ n - 1 ∧ exits k := by
    apply Classical.byContradiction
    intro none
    have stays := drainStaysUntilExactConclusion r configured (fence + 1) n issue (old + 1)
      (by omega) initial stamp (fun k lo hi gen step => none ⟨k, lo, by omega, gen, step⟩)
    cases stays.1.symm.trans legacy
  obtain ⟨settled, afterFence, beforeEnd, ⟨gen, conclusion⟩, first⟩ :=
    R9ARecovery.earliestAtMost exits (fence + 1) (n - 1) hasExit
  have window (k : Nat) (lo : fence < k) (hi : k ≤ settled) :=
    drainStaysUntilExactConclusion r configured (fence + 1) k issue (old + 1)
      (by omega) initial stamp (fun j low upper gen exit => first j low (by omega) ⟨gen, exit⟩)
  obtain ⟨installed, cert⟩ := Ownership.certifiedConclusionAt r settled issue gen (cfg settled) conclusion
  obtain ⟨epoch, oldMode, target, abort, cutover, _, decider⟩ :=
    certifiedInstalledControlHasCutover r boot (cfg settled) cert
  have notEarlier : observed ≤ settled := by
    apply Classical.byContradiction
    intro tooEarly
    have kept := (history (settled + 1) (by omega) (by omega)).1
    cases kept.symm.trans cert.installed.1
  obtain ⟨draining, sameStamp⟩ := window settled (by omega) (Nat.le_refl _)
  obtain ⟨oldExact, targetExact⟩ := OpaqueModeDrain.Phase.draining.inj (cutover.2.2.1.symm.trans draining)
  subst oldMode
  subst target
  have exactEpoch := cutover.2.2.2.1.symm.trans sameStamp
  subst epoch
  have actualLegacy : installed = .a1 := by
    cases installed
    · rfl
    · exact (noNative (settled + 1) (by omega) (by omega) cert.installed.1).elim
  rw [actualLegacy] at decider
  have isAbort : abort = true := by
    cases abort
    · cases decider
    · rfl
  subst abort
  exact ⟨fence, settled, old, earlier, notEarlier, by omega, actual, window, cutover⟩

#print axioms reverseDrainHadActualAbortBeforeA1

end Engine.V7.Contracts.Proofs.R9ADelivery
