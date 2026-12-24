import Engine.Proofs.R9ADelivery.InstalledGeneration
import Engine.Proofs.R9.CutoverAttachedFrame
import Engine.Proofs.R9ADelivery.SwitchExit
import Engine.Proofs.R9ADelivery.CoveredTypedDuty
import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9ADelivery.LateSource
import Engine.Proofs.R9BSilent.TypedProvenance
import Engine.Proofs.R9ADelivery.FinalOrigin

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem finishNativePrestate {d next : NativeDrain.State} {f g : TimedFleet.State} {p issue stamp target}
    (step : NativeDrain.Step d f p (.finishSwitch issue stamp target) next g) :
    ∃ owner, (d.ledger f issue).phase = .draining owner target := by
  cases step
  exact ⟨_, by assumption⟩

private theorem abortNativePrestate {d next : NativeDrain.State} {f g : TimedFleet.State} {p issue stamp}
    (step : NativeDrain.Step d f p (.abortSwitch issue stamp) next g) :
    ∃ owner target, (d.ledger f issue).phase = .draining owner target := by
  cases step
  exact ⟨_, _, by assumption⟩

private theorem finishAttachedPrestate {rules : Rules} {s t : RuleRunner.State} {p issue stamp target limits}
    (step : RuleRunner.Step rules s p (.mode (.finishSwitch stamp target)) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue) :
    ∃ owner, (s.native.drain.ledger s.fleet issue).phase = .draining owner target := by
  have agrees := (step.attachedControlAgreesAtPhaseEdge configured attached rfl).1
  cases step
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  exact ⟨_, agrees.trans (by assumption)⟩

private theorem abortAttachedPrestate {rules : Rules} {s t : RuleRunner.State} {p issue stamp limits}
    (step : RuleRunner.Step rules s p (.mode (.abortSwitch stamp)) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue) :
    ∃ owner target, (s.native.drain.ledger s.fleet issue).phase = .draining owner target := by
  have agrees := (step.attachedControlAgreesAtPhaseEdge configured attached rfl).1
  cases step
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  exact ⟨_, _, agrees.trans (by assumption)⟩

/-- Read the old drain and its full compare-and-set from the exact earlier
conclusion that certified the observed installed generation. -/
theorem certifiedInstalledControlHasCutover (r : Runner Original) (boot : Boots r)
    {m issue installed : Nat} {mode : Mode} {limits : Limits}
    (configured : (r.state m).native.limits = some limits)
    (actual : Ownership.Conclusion (r.state m) (r.state (m + 1)) (r.owner m) (r.event m) issue installed mode) :
    ∃ epoch owner target abort, CutoverConclusion r m issue epoch owner target abort ∧
      (if abort then epoch + 1 else epoch) = installed ∧ (if abort then owner else target) = mode := by
  have modeOf {epoch : Nat} {owner target : Mode} {abort : Bool}
      (selected : CutoverConclusion r m issue epoch owner target abort) :
      (if abort then owner else target) = mode :=
    OpaqueModeDrain.Phase.active.inj (selected.2.2.2.2.2.1.symm.trans actual.installed.1)
  rcases actual.label with ⟨epoch, target, ran, installedEq⟩ | ⟨epoch, ran, installedEq⟩ |
      ⟨bound, ⟨epoch, target, ran, installedEq⟩ | ⟨epoch, ran, installedEq⟩⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, phase⟩ := finishNativePrestate step.drainEffect
    have selected := R9.nativeSelectedCutoverRecords r boot m issue epoch owner target false actual.owner ran phase
    exact ⟨epoch, owner, target, false, selected, installedEq.symm, modeOf selected⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, target, phase⟩ := abortNativePrestate step.drainEffect
    have selected := R9.nativeSelectedCutoverRecords r boot m issue epoch owner target true actual.owner ran phase
    exact ⟨epoch, owner, target, true, selected, installedEq.symm, modeOf selected⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, phase⟩ := finishAttachedPrestate step configured bound
    have selected := R9.attachedSelectedCutoverRecords r boot m issue epoch owner target false actual.owner
      bound limits configured ran phase
    exact ⟨epoch, owner, target, false, selected, installedEq.symm, modeOf selected⟩
  · have step := r.nativeStepAt m _ ran (by intro _ h; cases h)
    obtain ⟨owner, target, phase⟩ := abortAttachedPrestate step configured bound
    have selected := R9.attachedSelectedCutoverRecords r boot m issue epoch owner target true actual.owner
      bound limits configured ran phase
    exact ⟨epoch, owner, target, true, selected, installedEq.symm, modeOf selected⟩

/-- A legacy reader is outside native responsibility only after the
covered compare-and-set that actually owns its current run and slot. -/
theorem runningArchitectHasLegacyDecider (r : Runner Original) (b : Boundary) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (id : SessionId)
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key)
    (legacyMode : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1) :
    LegacyDeciderOwns r n key ∧ ∃ m < n, ∃ epoch old target abort,
      CutoverConclusion r m key.issue epoch old target abort ∧ (if abort then old else target) = .a1 ∧
      ∀ source, m < source → source ≤ n → LegacyDeciderOwns r n key (some source) := by
  obtain ⟨m, earlier, installed, res, actual, era⟩ :=
    runningLegacyArchitectHasInstallingSwitch r b boot configured n key id running current legacyMode
  obtain ⟨stamp, old, target, abort, cutover, exactEpoch, exactOwner⟩ :=
    certifiedInstalledControlHasCutover r boot ((r.configurationIsImmutable m).trans configured) actual
  obtain ⟨⟨⟨row, seen, epoch, mode⟩, _, aligned⟩, ⟨⟨keyRow, visible, sameRun, _⟩, held, belongs⟩⟩ :=
    era n earlier (Nat.le_refl _)
  have same := Option.some.inj (visible.symm.trans seen)
  subst keyRow
  have stepless : row.stepless = false := by
    cases h : row.stepless
    · rfl
    · simp [NativeDrain.issueMode, h] at mode
  refine ⟨⟨row, res, seen, sameRun, stepless, held, belongs, legacyMode, aligned.trans epoch.symm,
    m, earlier, stamp, old, target, abort, cutover, exactOwner, exactEpoch.trans epoch.symm⟩,
      m, earlier, stamp, old, target, abort, cutover, exactOwner, ?_⟩
  intro source after before
  refine ⟨row, res, seen, sameRun, stepless, held, belongs, legacyMode, aligned.trans epoch.symm,
    m, earlier, stamp, old, target, abort, ⟨cutover, exactOwner, exactEpoch.trans epoch.symm⟩, after, before, ?_⟩
  intro k lower upper
  obtain ⟨⟨_, phase, currentEpoch⟩, same⟩ := era k lower upper
  exact ⟨epoch.symm ▸ same, phase, currentEpoch.trans epoch.symm⟩

#print axioms certifiedInstalledControlHasCutover
#print axioms runningArchitectHasLegacyDecider

/-- A source born after the installing legacy switch is excluded only
with its durable writer, run and original clock. A source already present
at the switch instead keeps the actual handoff to classify. -/
theorem legacyDutyHasExactSourceOrEarlierHandoff (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (id : SessionId) (duty : DutyId)
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key)
    (opened : DutyOpen (r.state n) key duty)
    (legacyMode : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1) :
    LegacyDutySource r n key duty ∨
      ∃ m < n, ∃ epoch old target abort source debt, source < n ∧ source ≤ m ∧
        CutoverConclusion r m key.issue epoch old target abort ∧ (if abort then old else target) = .a1 ∧
        LegacyDeciderOwns r n key ∧ r.owner source = .dispatch ∧ debt.key = key ∧
        NativeDutyDrain.source (timed (r.state source)) duty.native = none ∧
        NativeDutyDrain.source (timed (r.state (source + 1))) duty.native = some debt ∧
        DutyClock (r.state n) duty = some (debt.since, debt.deadline) := by
  obtain ⟨legacy, m, earlier, epoch, old, target, abort, cutover, mode, latest⟩ :=
    runningArchitectHasLegacyDecider r b boot configured n key id running current legacyMode
  obtain ⟨atN, actualKey, actualClock, recorded⟩ := dutyOpenHasSource opened
  have present : (NativeDutyDrain.source (timed (r.state n)) duty.native).isSome := by rw [recorded]; rfl
  obtain ⟨birth, before, writer, empty, born, issued⟩ :=
    dutySourceHasFirstDispatchEdge r boot n duty.native present
  obtain ⟨still, stable, sameKey, sameSince, sameDeadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (birth + 1) n duty born issued before
  have same := Option.some.inj (stable.symm.trans recorded)
  subst still
  have bornKey := sameKey.symm.trans actualKey
  have bornClock : DutyClock (r.state n) duty = some (born.since, born.deadline) := by
    rw [← sameSince, ← sameDeadline]
    exact actualClock
  by_cases after : m < birth
  · exact Or.inl ⟨birth, before, born, writer, bornKey, empty, issued, opened, bornClock,
      Or.inl (latest birth after (Nat.le_of_lt before))⟩
  · exact Or.inr ⟨m, earlier, epoch, old, target, abort, birth, born, before, Nat.le_of_not_gt after,
      cutover, mode, legacy, writer, bornKey, empty, issued, bornClock⟩

#print axioms legacyDutyHasExactSourceOrEarlierHandoff

private theorem firstConclusionInInterval (r : Runner Original) (issue first limit : Nat)
    (found : ∃ m, first ≤ m ∧ m < limit ∧ ∃ gen, Ownership.Concludes (r.state m) (r.event m) issue gen) :
    ∃ m, first ≤ m ∧ m < limit ∧ (∃ gen, Ownership.Concludes (r.state m) (r.event m) issue gen) ∧
      ∀ j, first ≤ j → j < m → ∀ gen, ¬ Ownership.Concludes (r.state j) (r.event j) issue gen := by
  classical
  induction limit with
  | zero => obtain ⟨m, _, impossible, _⟩ := found; omega
  | succ limit ih =>
    by_cases before : ∃ m, first ≤ m ∧ m < limit ∧ ∃ gen, Ownership.Concludes (r.state m) (r.event m) issue gen
    · obtain ⟨m, low, high, selected, noEarlier⟩ := ih before
      exact ⟨m, low, by omega, selected, noEarlier⟩
    · obtain ⟨m, low, high, selected⟩ := found
      have same : m = limit := by
        apply Classical.byContradiction
        intro differs
        exact before ⟨m, low, by omega, selected⟩
      exact ⟨m, low, high, selected, fun j later earlier gen h =>
        before ⟨j, later, by omega, gen, h⟩⟩

/-- The uninterrupted legacy tenure of a running architect comes from
the first conclusion after the last active A2 cut on its launch run.
An intervening A1-to-A1 abort does not replace this native handoff. -/
theorem runningLegacyArchHasLastNativeHandoff (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (id : SessionId)
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key)
    (legacy : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1 ∨
      IssueDrainPhase (r.state n) key.issue .a1 .a2) :
    ∃ fence settled old res, fence < settled ∧ settled < n ∧
      IssueFenceAt r key.issue old fence .a2 .a1 ∧
      (CutoverRunAt (r.state fence) key old res ∧ (timed (r.state fence)).current key) ∧
      (∀ k, fence < k → k ≤ settled →
        CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1) ∧
      CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false ∧
      CutoverRunAt (r.state (settled + 1)) key (old + 1) res ∧
      (∀ k, settled < k → k ≤ n →
        res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2) := by
  classical
  obtain ⟨launch, early, _, res, opened, launchCurrent, launchRun, admitted⟩ :=
    runningArchitectHasNativeLaunch r b boot configured n key id running
  let isNative (k : Nat) := ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase = .active .a2
  obtain ⟨fence, afterLaunch, beforeN, native, last⟩ :=
    lastSelectedCut isNative launch n ⟨launch, Nat.le_refl _, early, opened.2.1⟩
  have noNative (k : Nat) (later : fence < k) (upper : k ≤ n) : ¬ isNative k := by
    by_cases atEnd : k = n
    · subst k
      intro bad
      rcases legacy with owned | reversing
      · cases owned.symm.trans bad
      · cases reversing.symm.trans bad
    · exact last k later (by omega)
  have remains := currentBetweenExactCuts r launch n key launchCurrent current
  have held := admittedReservationThroughCurrentInterval r boot launch n key res
    ⟨res, launchRun.2.1, launchRun.2.2, admitted⟩ launchRun.2.1 launchRun.2.2 launchCurrent current
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  have runAt (k stamp : Nat) (later : launch ≤ k) (before : k ≤ n) (row : Issue)
      (known : (world (r.state k)).dispatch.issues key.issue = some row) (epoch : row.modeEpoch = stamp) :
      CutoverRunAt (r.state k) key stamp res := by
    obtain ⟨found, seen, runKey, _⟩ := remains k later before
    have same := Option.some.inj (seen.symm.trans known)
    subst found
    exact ⟨⟨row, known, runKey.symm, epoch⟩, held k later before, launchRun.2.2⟩
  have noExit : ∀ gen, ¬ Ownership.Concludes (r.state fence) (r.event fence) key.issue gen := by
    intro gen picked
    obtain ⟨_, cert⟩ := Ownership.certifiedConclusionAt r fence key.issue gen (cfg fence) picked
    obtain ⟨_, owner, target, abort, actual, _, _⟩ := certifiedInstalledControlHasCutover r boot (cfg fence) cert
    exact OpaqueModeDrain.Phase.noConfusion (native.symm.trans (show IssueDrainPhase (r.state fence) key.issue owner target from actual.2.2.1))
  have entry : ∃ owner target, IssueDrainPhase (r.state (fence + 1)) key.issue owner target := by
    cases phase : ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) key.issue).phase with
    | draining owner target => exact ⟨owner, target, phase⟩
    | active owner =>
      obtain ⟨row, seen, _, _⟩ := remains fence afterLaunch (by omega)
      obtain ⟨next, visible, _, _⟩ := remains (fence + 1) (by omega) (by omega)
      obtain ⟨epoch, _⟩ := Ownership.activeStampStepWithoutConclusion r fence key.issue row next
        (cfg fence) seen visible phase noExit
      have keep := R9.composedWindow configured (.start, 0) .a2 (by intro _ bad; cases bad)
        native seen visible epoch.symm
      exact (noNative (fence + 1) (by omega) (by omega) (keep.1.1.trans native)).elim
  obtain ⟨oldOwner, aim, draining⟩ := entry
  obtain ⟨actualFence, advanced⟩ :=
    activeEntersDrainAt r configured fence key.issue .a2 oldOwner aim native draining
  have sameOwner := OpaqueModeDrain.Phase.active.inj (native.symm.trans actualFence.1)
  subst oldOwner
  let old := ((r.state fence).native.drain.ledger (timed (r.state fence)) key.issue).epoch
  have existsExit : ∃ m, fence + 1 ≤ m ∧ m < n ∧
      ∃ gen, Ownership.Concludes (r.state m) (r.event m) key.issue gen := by
    apply Classical.byContradiction
    intro missing
    have stay := drainStaysUntilExactConclusion r configured (fence + 1) n key.issue (old + 1)
      (by omega) draining advanced (fun j lower upper gen picked => missing ⟨j, lower, upper, gen, picked⟩)
    rcases legacy with active | reversing
    · exact OpaqueModeDrain.Phase.noConfusion (stay.1.symm.trans active)
    · have impossible := (OpaqueModeDrain.Phase.draining.inj (stay.1.symm.trans reversing)).1
      cases impossible
  obtain ⟨settled, later, beforeEnd, ⟨gen, picked⟩, first⟩ :=
    firstConclusionInInterval r key.issue (fence + 1) n existsExit
  have window (k : Nat) (lower : fence < k) (upper : k ≤ settled) :=
    drainStaysUntilExactConclusion r configured (fence + 1) k key.issue (old + 1)
      (by omega) draining advanced (fun j lo hi => first j lo (Nat.lt_of_lt_of_le hi upper))
  obtain ⟨installed, cert⟩ := Ownership.certifiedConclusionAt r settled key.issue gen (cfg settled) picked
  obtain ⟨stamp, prior, target, abort, cutover, installedStamp, decider⟩ :=
    certifiedInstalledControlHasCutover r boot (cfg settled) cert
  have ⟨phaseAtExit, epochAtExit⟩ := window settled (by omega) (Nat.le_refl _)
  have ⟨samePrior, sameTarget⟩ := OpaqueModeDrain.Phase.draining.inj (cutover.2.2.1.symm.trans phaseAtExit)
  subst prior
  subst target
  have sameStamp := cutover.2.2.2.1.symm.trans epochAtExit
  subst stamp
  have a1 : installed = .a1 := by
    cases installed with
    | a1 => rfl
    | a2 => exact (noNative (settled + 1) (by omega) (by omega) cert.installed.1).elim
  rw [a1] at decider
  have finish : abort = false := by
    cases abort
    · rfl
    · cases decider
  subst abort
  change aim = .a1 at decider
  subst aim
  obtain ⟨row, seen, stamp⟩ := fenceReadsAlignedRow r (cfg fence) actualFence
  obtain ⟨after, visible, installedEpoch, _⟩ := cert.reflection
  refine ⟨fence, settled, old, res, by omega, beforeEnd, actualFence,
    ⟨runAt fence old afterLaunch (by omega) row seen stamp, remains fence afterLaunch (by omega)⟩, ?_, cutover,
    runAt (settled + 1) (old + 1) (by omega) (by omega) after visible (installedEpoch.trans installedStamp.symm), ?_⟩
  · intro k a z
    obtain ⟨phase, stamped⟩ := window k a z
    obtain ⟨just, found, aligned⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue .a2 .a1 phase
    exact ⟨runAt k (old + 1) (by omega) (by omega) just found (aligned.trans stamped), phase⟩
  · intro k a z
    exact ⟨held k (by omega) z, remains k (by omega) z, noNative k (by omega) z⟩

#print axioms runningLegacyArchHasLastNativeHandoff

/-- A historical carry can supply the legacy exit only while the exact
run, reservation and source have not returned to native ownership. -/
theorem historicalLegacyCarryAtExactConclusion (r : Runner Original) (b : Boundary) (boot : Boots r)
    {n fence settled old : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    {snapshot debt : NativeDutyDrain.Debt} {limits : NativeTiming.Limits}
    (configured : (r.state settled).native.limits = some limits)
    (fencedBefore : fence < settled) (settledBefore : settled < n)
    (fenced : IssueFenceAt r key.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) key old res)
    (captured : (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot)
    (snapshotKey : snapshot.key = key) (debtKey : debt.key = key)
    (sameSince : debt.since = snapshot.since) (sameDeadline : debt.deadline = snapshot.deadline)
    (keepsNudge : ∀ stamp, snapshot.nudged = some stamp → debt.nudged = some stamp)
    (scope : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false)
    (unwritten : (r.state settled).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (uninstalled : (r.state settled).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (resolution : (r.state settled).native.dutyDrain.resolve (timed (r.state settled)) key.issue old duty.native =
      some ⟨debt, .carry⟩)
    (source : NativeDutyDrain.source (timed (r.state settled)) duty.native = some debt)
    (sameLegacyEra : ∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2)
    (legacy : LegacyDeciderOwns r n key ∨ LegacyCarriedReverseDrain r b settled n key duty res debt) :
    LegacyCarriedDuty r b n key duty := by
  obtain ⟨final, successor⟩ := checkedResolutionWritesExactRows r configured cutover unwritten uninstalled resolution
  have sourceAtInstall := (conclusionKeepsDutySource r cutover duty.native).trans source
  obtain ⟨preserved, stored, _, since, deadline⟩ :=
    dutySourceKeepsKeyAndClock r boot (settled + 1) n duty debt sourceAtInstall (by omega)
  have clock := dutyClockReadsSource (r.state n) duty
  rw [stored, Option.map_some, since, deadline] at clock
  exact ⟨fence, settled, old, res, snapshot, debt, fencedBefore, settledBefore, fenced, before, captured,
    snapshotKey, debtKey, sameSince, sameDeadline, keepsNudge, scope, cutover, final, successor, sourceAtInstall,
    sameLegacyEra, clock.symm, legacy⟩

#print axioms historicalLegacyCarryAtExactConclusion

/-- Recover the frozen source and the exact carried row at an already
identified historical native handoff. -/
theorem historicalCarryAtKnownLegacyHandoff (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence settled old : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    (ordered : fence < settled) (earlier : settled < n)
    (fenced : IssueFenceAt r key.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) key old res) (wasCurrent : (timed (r.state fence)).current key)
    (draining : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false)
    (sameLegacyEra : ∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2)
    (wasOpen : DutyOpen (r.state fence) key duty)
    (throughout : ∀ k, fence < k → k ≤ settled → DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key)
    (retain : ∀ debt : NativeDutyDrain.Debt, debt.key = key →
      NativeDutyDrain.source (timed (r.state (settled + 1))) duty.native = some debt →
      DeliveryOutcome r b n key duty ∨ LegacyDeciderOwns r n key ∨ LegacyCarriedReverseDrain r b settled n key duty res debt) :
    DeliveryOutcome r b n key duty ∨ LegacyCarriedDuty r b n key duty := by
  obtain ⟨openAtExit, sameRun⟩ := throughout settled ordered (Nat.le_refl _)
  have thisFence : DutyFenceAt r key.issue old fence := ⟨fenced.1, fenced.2.1, .a1, fenced.2.2⟩
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨snapshot, snapshotKey, _, captured⟩ :=
    nativeFenceSnapshotsExactDuty r (cfg fence) thisFence wasCurrent wasOpen
  have frame (k : Nat) (lo : fence < k) (hi : k ≤ settled) :
      (r.state k).native.dutyDrain.growingCuts (key.issue, old) = none ∧
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot := by
    exact ⟨R9BSilent.bootedTypedCutIsFrozen r boot k key.issue old,
      (typedSnapshotStaysInBoundedDrain r configured (fence + 1) k key.issue old .a2 .a1 duty.native
        (by omega) (fun j low high => (draining j (by omega) (by omega)).2)).trans captured⟩
  have unwritten := stillOpenFrozenDutyHasNoEarlyFinal r boot configured fenced ordered
    (fun k lo hi => (draining k lo hi).2) (fun k lo hi => (frame k lo hi).2) snapshotKey
    (fun k lo hi => throughout k lo (Nat.le_of_lt hi))
  obtain ⟨_, _, debt, _, _, _, _, _, plannedKey, plannedSince, plannedDeadline, plannedNudge,
    resolution, source, exactKey, since, deadline, nudge⟩ :=
    coveredOpenDutyHasExactCarry r boot configured thisFence ordered frame snapshotKey cutover unwritten openAtExit sameRun
  have uninstalled := freshFenceHasNoEarlySuccessor r boot configured fenced ordered
    (fun k lo hi => (draining k lo hi).2) duty.native
  have keyEq := exactKey.trans (plannedKey.symm.trans snapshotKey)
  have sourceAtInstall := (conclusionKeepsDutySource r cutover duty.native).trans source
  rcases retain debt keyEq sourceAtInstall with
    delivered | legacy
  · exact Or.inl delivered
  · exact Or.inr (historicalLegacyCarryAtExactConclusion r b boot (cfg settled) ordered earlier fenced before captured
      snapshotKey keyEq (since.trans plannedSince.symm) (deadline.trans plannedDeadline.symm)
      (fun stamp h => nudge stamp (plannedNudge stamp h)) draining cutover unwritten uninstalled
      resolution source sameLegacyEra legacy)

#print axioms historicalCarryAtKnownLegacyHandoff

/-- Follow the incumbent's actual last native handoff, recover its
frozen source at the installing edge, and verify the exact final carry. -/
theorem historicalCarryThroughLegacyTenure (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n : Nat} {key : EscalationKey} {id : SessionId} {duty : DutyId}
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key)
    (legacyMode : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1 ∨
      IssueDrainPhase (r.state n) key.issue .a1 .a2)
    (openPast : ∀ fence settled old, fence < settled → settled < n →
      IssueFenceAt r key.issue old fence .a2 .a1 → CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false →
      DutyOpen (r.state fence) key duty ∧
      ∀ k, fence < k → k ≤ settled → DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key)
    (retain : ∀ carried old res debt, carried < n → debt.key = key →
      CutoverConclusion r carried key.issue (old + 1) .a2 .a1 false →
      NativeDutyDrain.source (timed (r.state (carried + 1))) duty.native = some debt →
      res ∈ (fleet (r.state n)).occupied → res.key = key →
      DeliveryOutcome r b n key duty ∨ LegacyDeciderOwns r n key ∨ LegacyCarriedReverseDrain r b carried n key duty res debt) :
    DeliveryOutcome r b n key duty ∨ LegacyCarriedDuty r b n key duty := by
  obtain ⟨fence, settled, old, res, ordered, earlier, fenced, ⟨before, wasCurrent⟩, draining, cutover, _, sameLegacyEra⟩ :=
    runningLegacyArchHasLastNativeHandoff r b boot configured n key id running current legacyMode
  obtain ⟨wasOpen, throughout⟩ := openPast fence settled old ordered earlier fenced cutover
  exact historicalCarryAtKnownLegacyHandoff r b boot configured ordered earlier fenced before wasCurrent
    draining cutover sameLegacyEra wasOpen throughout (fun debt keyEq source =>
      retain settled old res debt earlier keyEq cutover source (sameLegacyEra n earlier (Nat.le_refl _)).1 before.2.2)

#print axioms historicalCarryThroughLegacyTenure

/-- A fresh source born after the last native fence belongs to the
legacy installation of that drain, even across a later A1-only abort. -/
theorem historicalLateSourceFromLastNativeHandoff (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n birth : Nat} {key : EscalationKey} {id : SessionId} {duty : DutyId} {debt : NativeDutyDrain.Debt}
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key)
    (legacyMode : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1)
    (opened : DutyOpen (r.state n) key duty) (writer : r.owner birth = .dispatch)
    (sameKey : debt.key = key)
    (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (born : NativeDutyDrain.source (timed (r.state (birth + 1))) duty.native = some debt)
    (bracket : ∀ fence settled old, fence < settled → settled < n →
      IssueFenceAt r key.issue old fence .a2 .a1 → CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false →
      (∀ k, settled < k → k ≤ n →
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2) →
      fence ≤ birth ∧ birth ≤ settled) :
    LegacyDutySource r n key duty := by
  obtain ⟨fence, settled, old, res, ordered, earlier, fenced, ⟨before, _⟩, draining, cutover, installed, sameLegacyEra⟩ :=
    runningLegacyArchHasLastNativeHandoff r b boot configured n key id running current (Or.inl legacyMode)
  have ⟨lower, upper⟩ := bracket fence settled old ordered earlier fenced cutover
    (fun k lo hi => (sameLegacyEra k lo hi).2.2)
  have notControl := dutyBirthIsNotControlEdge r missing born
  have fromFence : fence < birth := by
    rcases Nat.eq_or_lt_of_le lower with eq | lt
    · subst birth
      exact (notControl.1 _ _ _ _ fenced).elim
    · exact lt
  have byInstall : birth < settled := by
    rcases Nat.eq_or_lt_of_le upper with eq | lt
    · subst birth
      exact (notControl.2 _ _ _ _ _ cutover).elim
    · exact lt
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  have noSnapshot := lateSourceHasNoFrozenSnapshotOrProposal r boot configured (last := settled) fenced fromFence duty missing
    (fun j lo hi => (draining j lo (Nat.le_of_lt hi)).2)
  have noLegacyCut (k : Nat) (lo : fence < k) (hi : k ≤ settled) :
      (r.state k).native.dutyDrain.legacyWorkerCuts (key.issue, old, duty.native) = none :=
    a2DrainHasNoLegacyWorkerCut r boot configured fenced lo
      (fun j h1 h2 => (draining j h1 (Nat.le_trans h2 hi)).2)
      (fun j h1 h2 => by
        obtain ⟨basis, phase⟩ := draining j h1 (Nat.le_trans h2 hi)
        obtain ⟨row, found, _, stamp⟩ := basis.1
        obtain ⟨visible, seen, aligned⟩ := drainingUsesIssueEpoch r boot limits configured j key.issue .a2 .a1 phase
        have same := Option.some.inj (seen.symm.trans found)
        subst visible
        exact aligned.symm.trans stamp) duty.native
  have history (k : Nat) (lo : fence < k) (hi : k ≤ settled) :
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.proposals (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.dispositions (key.issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.successors (key.issue, old, duty.native) = none := by
    obtain ⟨snapshotMissing, noProposal⟩ := noSnapshot k lo hi
    have empty := (R9BSilent.typedRowsRequireSnapshot r boot k key.issue old duty.native
      snapshotMissing (noLegacyCut k lo hi)).2
    exact ⟨snapshotMissing, noProposal, empty⟩
  have preserved := sourceDebtStaysInsideDrain r boot configured (duty := duty) born sameKey (Nat.succ_le_of_lt byInstall)
    (fun j lo hi => (draining j (by omega) (by omega)).2)
  have legacy := (runningArchitectHasLegacyDecider r b boot configured n key id running current legacyMode).1
  refine legacyLateSourceOfExactHistory r boot (cfg settled) fromFence byInstall earlier fenced before writer sameKey
    missing born ?_ preserved cutover rfl installed ?_ (noLegacyCut settled ordered (Nat.le_refl _))
    sameLegacyEra opened legacy
  · intro k lo hi
    obtain ⟨run, phase⟩ := draining k lo hi
    obtain ⟨row, found, aligned⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue .a2 .a1 phase
    obtain ⟨actual, seen, _, stamp⟩ := run.1
    have exactRow := Option.some.inj (seen.symm.trans found)
    subst actual
    obtain ⟨snapshotMissing, noProposal, noFinal, _⟩ := history k lo hi
    exact ⟨run, phase, aligned.symm.trans stamp, snapshotMissing, noProposal, noFinal⟩
  · exact (history settled ordered (Nat.le_refl _)).2.2.2

#print axioms historicalLateSourceFromLastNativeHandoff

end Engine.V7.Contracts.Proofs.R9ADelivery
