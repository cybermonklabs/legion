import Engine.Proofs.R9ADelivery.SwitchExit

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6

/-- A source authored after the fence follows the installed decider. Its
clock comes from the source, not an old typed row or the installing edge. -/
theorem lateDutyCutoverOfSourceHistory (r : Runner Original) (b : Boundary)
    {n old fence source settled : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    (configured : (r.state settled).native.limits = some limits)
    (afterFence : fence < source) (beforeObservation : source < n) (observationInDrain : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (before : CutoverRunAt (r.state fence) key old res)
    (writer : r.owner source = .dispatch) (notOpen : ¬ DutyOpen (r.state source) key duty)
    (sameKey : debt.key = key)
    (notWritten : NativeDutyDrain.source (timed (r.state source)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (source + 1))) duty.native = some debt)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.proposals (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (openThrough : ∀ k, source < k → k ≤ settled →
      DutyOpen (r.state k) key duty ∧ DutyClock (r.state k) duty = some (debt.since, debt.deadline))
    (exactSource : NativeDutyDrain.source (timed (r.state settled)) duty.native = some debt)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (newRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (stillOpen : DutyOpen (r.state (settled + 1)) key duty)
    (noSuccessor : (r.state settled).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (noLegacyCut : (r.state settled).native.dutyDrain.legacyWorkerCuts (key.issue, old, duty.native) = none)
    (resumes : (if abort then owner else target) = .a2 →
        InstalledNativeDutySettlement r b (settled + 1) key duty (if abort then old + 2 else old + 1) res debt) :
    LateDutyCutover r b n key duty := by
  obtain ⟨_, _, _, _, noProposal, noDisposition⟩ := inside settled (by omega) (Nat.le_refl _)
  obtain ⟨finalMissing, successorMissing⟩ := conclusionLeavesLateDutyUnrecorded r duty.native configured
    cutover noProposal noDisposition noSuccessor noLegacyCut
  have sourceAtInstall := (conclusionKeepsDutySource r cutover duty.native).trans exactSource
  have openAndClock (k : Nat) (afterBirth : source < k) (byInstall : k ≤ settled + 1) :
      DutyOpen (r.state k) key duty ∧ DutyClock (r.state k) duty = some (debt.since, debt.deadline) := by
    by_cases beforeInstall : k ≤ settled
    · exact openThrough k afterBirth beforeInstall
    · have same : k = settled + 1 := by omega
      subst k
      have clock := dutyClockReadsSource (r.state (settled + 1)) duty
      rw [sourceAtInstall] at clock
      exact ⟨stillOpen, clock.symm⟩
  refine ⟨old, fence, source, settled, res, debt, abort, owner, target, afterFence, beforeObservation,
    observationInDrain, fenced, before, writer, notOpen, sameKey, notWritten, born, inside, openAndClock,
    cutover, newRun, finalMissing, successorMissing, ?_⟩
  cases decider : (if abort then owner else target) with
  | a2 => exact resumes decider
  | a1 =>
    obtain ⟨row, found, exactKey, epoch, mode⟩ := conclusionReflectsExactRun r configured cutover newRun
    rw [decider] at mode
    refine ⟨row, found, exactKey, epoch, ?_⟩
    cases native : row.stepless
    · rfl
    · simp [NativeDrain.issueMode, native] at mode

#print axioms lateDutyCutoverOfSourceHistory

/-- An untabled opening takes the actual legacy installation, whether it
created the durable source or reopened its eligibility. -/
theorem legacyLateOpeningOfExactHistory (r : Runner Original)
    {n old fence source settled : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    (configured : (r.state settled).native.limits = some limits)
    (afterFence : fence < source) (beforeInstall : source < settled) (beforeObservation : settled < n)
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (before : CutoverRunAt (r.state fence) key old res)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.proposals (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (exactSource : NativeDutyDrain.source (timed (r.state settled)) duty.native = some debt)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (toLegacy : (if abort then owner else target) = .a1)
    (newRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (noSuccessor : (r.state settled).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (noLegacyCut : (r.state settled).native.dutyDrain.legacyWorkerCuts (key.issue, old, duty.native) = none)
    (sameLegacyEra : ∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2)
    (legacy : LegacyDeciderOwns r n key) :
    LateSourceInstalledInLegacy r source n key duty debt := by
  obtain ⟨_, _, _, _, noProposal, noDisposition⟩ := inside settled (by omega) (Nat.le_refl _)
  obtain ⟨finalMissing, successorMissing⟩ := conclusionLeavesLateDutyUnrecorded r duty.native configured
    cutover noProposal noDisposition noSuccessor noLegacyCut
  have sourceAtInstall := (conclusionKeepsDutySource r cutover duty.native).trans exactSource
  exact ⟨fence, settled, old, owner, target, abort, res, afterFence, beforeInstall, beforeObservation,
    fenced, before, inside, cutover, toLegacy, newRun, sourceAtInstall, finalMissing, successorMissing,
    sameLegacyEra, legacy⟩

#print axioms legacyLateOpeningOfExactHistory

/-- The birth-only certificate remains available for the original clause
and the historical proof that compares it to last-opening ownership. -/
theorem legacyLateSourceOfExactHistory (r : Runner Original) (boot : Boots r)
    {n old fence source settled : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool} {limits : NativeTiming.Limits}
    (configured : (r.state settled).native.limits = some limits)
    (afterFence : fence < source) (beforeInstall : source < settled) (beforeObservation : settled < n)
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (before : CutoverRunAt (r.state fence) key old res)
    (writer : r.owner source = .dispatch) (sameKey : debt.key = key)
    (notWritten : NativeDutyDrain.source (timed (r.state source)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (source + 1))) duty.native = some debt)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.proposals (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (exactSource : NativeDutyDrain.source (timed (r.state settled)) duty.native = some debt)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (toLegacy : (if abort then owner else target) = .a1)
    (newRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (noSuccessor : (r.state settled).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (noLegacyCut : (r.state settled).native.dutyDrain.legacyWorkerCuts (key.issue, old, duty.native) = none)
    (sameLegacyEra : ∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2)
    (opened : DutyOpen (r.state n) key duty) (legacy : LegacyDeciderOwns r n key) :
    LegacyDutySource r n key duty := by
  have sourceAtInstall := (conclusionKeepsDutySource r cutover duty.native).trans exactSource
  obtain ⟨kept, currentSource, _, sameSince, sameDeadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (settled + 1) n duty debt sourceAtInstall (by omega)
  have clock := dutyClockReadsSource (r.state n) duty
  rw [currentSource, Option.map_some, sameSince, sameDeadline] at clock
  exact ⟨source, by omega, debt, writer, sameKey, notWritten, born, opened, clock.symm,
    Or.inr (legacyLateOpeningOfExactHistory r configured afterFence beforeInstall beforeObservation fenced before
      inside exactSource cutover toLegacy newRun noSuccessor noLegacyCut sameLegacyEra legacy)⟩

#print axioms legacyLateSourceOfExactHistory

end Engine.V7.Contracts.Proofs.R9ADelivery
