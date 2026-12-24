import Engine.Proofs.R9ADelivery.FrozenParent
import Engine.Proofs.R9ADelivery.ReopenedParent
import Engine.Proofs.R9ADelivery.LiveModeCases

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- Coverage of a frozen parent row with no durable final result forces
eligibility at the actual conclusion. It does not imply openness at
every earlier observation in the drain. -/
private theorem coveredParentIsOpenAtSwitch (r : Runner Original) {m old : Nat}
    {parent : ParentDutyKey} {planned : NativeDutyDrain.Debt}
    (belongs : planned.key = parent.parent)
    (sameRun : ¬ IssueReplaced r m parent.parent)
    (undecided : (fleet (r.state m)).engine.decisions parent = none)
    (uncancelled : (fleet (r.state m)).engine.cancelledChoices parent = none)
    (noFinal : (r.state m).native.dutyDrain.dispositions (parent.parent.issue, old, .parent parent) = none)
    (proposed : (r.state m).native.dutyDrain.proposals (parent.parent.issue, old, .parent parent) = some ⟨planned, .carry⟩)
    (resolved : ((r.state m).native.dutyDrain.resolve (timed (r.state m)) parent.parent.issue old (.parent parent)).isSome) :
    DutyOpen (r.state m) parent.parent (.parent parent) := by
  classical
  unfold NativeDutyDrain.State.resolve at resolved
  simp only [noFinal, Option.orElse_none, proposed, Option.bind_some] at resolved
  split at resolved
  · rename_i handled
    exact (handled undecided).elim
  · split at resolved
    · rename_i cancelled
      exfalso
      rcases cancelled with invalid | parentCancelled
      · rw [belongs] at invalid
        obtain ⟨row, found, replaced | closed | stopped⟩ := invalid
        · exact sameRun ⟨row, found, Or.inr (Or.inr replaced)⟩
        · exact sameRun ⟨row, found, Or.inl closed⟩
        · exact sameRun ⟨row, found, Or.inr (Or.inl stopped)⟩
      · exact parentCancelled uncancelled
    · cases eligible : NativeDutyDrain.eligible (timed (r.state m)) parent.parent.issue (.parent parent) with
      | none => simp [eligible, Option.filter] at resolved
      | some debt =>
        obtain ⟨source, _, _, opened⟩ := NativeDutyDrain.eligibleSource eligible
        change ((fleet (r.state m)).engine.owed parent).map
          (fun d => (⟨parent.parent, d.owedSince, d.deadline, none⟩ : NativeDutyDrain.Debt)) = some debt at source
        cases stored : (fleet (r.state m)).engine.owed parent with
        | none => rw [stored] at source; cases source
        | some entry =>
          rw [stored] at source
          have same := Option.some.inj source
          subst debt
          exact opened

/-- The old snapshot of a parent that is open now cannot have been
finalized durably in between. Coverage therefore installs its precise
carry on the same reservation. -/
theorem historicalFrozenParentCarry (r : Runner Original) (b : Boundary) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {n fence settled old : Nat} {parent : ParentDutyKey} {res : Admission.Reservation}
    (ordered : fence < settled) (earlier : settled < n)
    (fenced : IssueFenceAt r parent.parent.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) parent.parent old res)
    (wasCurrent : (timed (r.state fence)).current parent.parent)
    (draining : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) parent.parent (old + 1) res ∧ IssueDrainPhase (r.state k) parent.parent.issue .a2 .a1)
    (cutover : CutoverConclusion r settled parent.parent.issue (old + 1) .a2 .a1 false)
    (tenure : ∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current parent.parent ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) parent.parent.issue).phase ≠ .active .a2)
    (wasOpen : DutyOpen (r.state fence) parent.parent (.parent parent))
    (openNow : DutyOpen (r.state n) parent.parent (.parent parent))
    (retain : ∀ debt : NativeDutyDrain.Debt, debt.key = parent.parent →
      NativeDutyDrain.source (timed (r.state (settled + 1))) (.parent parent) = some debt →
      LegacyDeciderOwns r n parent.parent ∨ LegacyCarriedReverseDrain r b settled n parent.parent (.parent parent) res debt) :
    LegacyCarriedDuty r b n parent.parent (.parent parent) := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  have named : DutyFenceAt r parent.parent.issue old fence := ⟨fenced.1, fenced.2.1, .a1, fenced.2.2⟩
  have notReplaced (k : Nat) (lo : fence < k) (hi : k ≤ settled) : ¬ IssueReplaced r k parent.parent :=
    R9.currentRunIsNotReplaced r boot k parent.parent (currentBetweenExactCuts r fence n parent.parent wasCurrent
      (tenure n earlier (Nat.le_refl _)).2.1 k (by omega) (by omega))
  obtain ⟨snapshot, snapshotKey, _, captured⟩ := nativeFenceSnapshotsExactDuty r (cfg fence) named wasCurrent wasOpen
  have snapshots (k : Nat) (lo : fence < k) (hi : k ≤ settled) :
      (r.state k).native.dutyDrain.snapshots (parent.parent.issue, old, .parent parent) = some snapshot :=
    (typedSnapshotStaysInBoundedDrain r configured (fence + 1) k parent.parent.issue old .a2 .a1 (.parent parent)
      (by omega) (fun j low high => (draining j (by omega) (by omega)).2)).trans captured
  have noFinal := parentOpenLaterExcludesEarlyFinal r boot configured fenced ordered (fun k lo hi => (draining k lo hi).2)
    snapshots snapshotKey (fun k lo hi => notReplaced k lo (by omega)) (Nat.le_of_lt earlier) openNow
  have frozen := R9BSilent.bootedTypedCutIsFrozen r boot settled parent.parent.issue old
  have stored := snapshots settled ordered (Nat.le_refl _)
  obtain ⟨proposal, proposed⟩ := coveredSnapshotNeedsProposal r (cfg settled) cutover frozen stored noFinal
  obtain ⟨m, afterFence, beforeInstall, _, wrote, isCarry, _, _⟩ :=
    carryProposalBelongsToFence r boot configured named proposed
  obtain ⟨planned, kind⟩ := proposal
  change kind = .carry at isCarry
  subst kind
  have step := r.nativeStepAt m _ wrote (by intro _ bad; cases bad)
  obtain ⟨prior, priorFrozen, _, planClock⟩ := selectedProposalUsesFrozenSource step rfl
    (R9BSilent.bootedTypedCutIsFrozen r boot m parent.parent.issue old)
  have same := Option.some.inj (priorFrozen.symm.trans (snapshots m afterFence (by omega)))
  subst prior
  have plannedKey := planClock.1.symm.trans snapshotKey
  obtain ⟨undecided, uncancelled⟩ := parentOpenExcludesEarlierFinals r (Nat.le_of_lt earlier) openNow
  have sameRun := notReplaced settled ordered (Nat.le_refl _)
  have coverage := conclusionChecksTypedCoverage r (cfg settled) cutover
  have resolves := coverage.1 (.parent parent) snapshot ((NativeDutyDrain.State.frozenCut frozen).trans stored)
  have openAtSwitch := coveredParentIsOpenAtSwitch r plannedKey sameRun undecided uncancelled noFinal proposed resolves
  obtain ⟨debt, resolution, source, debtKey, since, deadline, nudge⟩ :=
    openProposalResolvesCarry r plannedKey openAtSwitch sameRun noFinal proposed resolves
  have noSuccessor := freshFenceHasNoEarlySuccessor r boot configured fenced ordered
    (fun k lo hi => (draining k lo hi).2) (.parent parent)
  have keptKey := debtKey.trans plannedKey
  have installedSource := (conclusionKeepsDutySource r cutover (.parent parent)).trans source
  exact historicalLegacyCarryAtExactConclusion r b boot (cfg settled) ordered earlier fenced before captured
    snapshotKey keptKey (since.trans planClock.2.1.symm) (deadline.trans planClock.2.2.1.symm)
    (fun stamp h => nudge stamp (planClock.2.2.2 stamp h)) draining cutover noFinal noSuccessor resolution source
    tenure (retain debt keptKey installedSource)

#print axioms historicalFrozenParentCarry

private theorem parentUntabledLegacyEntryAtConclusion (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence opened settled old through : Nat} {parent : ParentDutyKey}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt} {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (later : fence < opened) (beforeSwitch : opened < settled)
    (fenced : IssueFenceAt r parent.parent.issue old fence owner target)
    (before : CutoverRunAt (r.state fence) parent.parent old res)
    (window : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) parent.parent (old + 1) res ∧ IssueDrainPhase (r.state k) parent.parent.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) parent.parent.issue).epoch = old + 1)
    (concluded : CutoverConclusion r settled parent.parent.issue (old + 1) owner target abort)
    (toLegacy : (if abort then owner else target) = .a1)
    (newRun : CutoverRunAt (r.state (settled + 1)) parent.parent (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current parent.parent)
    (opening : LastDutyOpening r opened through parent.parent (.parent parent) debt)
    (noEligible : owner = .a2 → NativeDutyDrain.eligible (timed (r.state fence)) parent.parent.issue (.parent parent) = none) :
    LegacyDeciderOwns r (settled + 1) parent.parent ∧
      LateSourceInstalledInLegacy r opened (settled + 1) parent.parent (.parent parent) debt := by
  have cfg := (r.configurationIsImmutable settled).trans configured
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (window k lo hi).2.1
  have blank := freshDrainHasNoRows r boot configured (last := settled) fenced (.parent parent) noEligible
    (fun _ empty => by simp [NativeDutyDrain.State.fence, empty]) phase
    (fun k lo hi => (window k lo hi).2.2)
  have source := sourceDebtStaysInsideDrain r boot configured (duty := .parent parent) opening.2.2.1 opening.2.2.2.1
    (show opened + 1 ≤ settled by omega) (fun k lo hi => phase k (by omega) (by omega))
  have legacy := cutoverInstallsLegacyImmediately r cfg concluded toLegacy newRun
  obtain ⟨_, noWorker, _, _, noSuccessor⟩ := blank settled (by omega) (Nat.le_refl _)
  refine ⟨legacy, legacyLateOpeningOfExactHistory r cfg later beforeSwitch (Nat.lt_succ_self _)
    fenced before ?_ source concluded toLegacy newRun noSuccessor noWorker ?_ legacy⟩
  · intro k lo hi
    obtain ⟨snapshot, _, proposal, disposition, _⟩ := blank k lo hi
    obtain ⟨run, mode, gen⟩ := window k lo hi
    exact ⟨run, mode, gen, snapshot, proposal, disposition⟩
  · intro k lo hi
    have installCut : k = settled + 1 := by omega
    subst k
    refine ⟨newRun.2.1, current, ?_⟩
    intro wrong
    have active := concluded.2.2.2.2.2.1.trans (congrArg OpaqueModeDrain.Phase.active toLegacy)
    cases active.symm.trans wrong

/-- A later native drain would need a new fence under active A2. That
cannot occur inside the same uninterrupted A1 ownership interval. -/
private theorem openingAfterNativeHandoffHasLegacyPhase (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {m k issue epoch : Nat} (after : m < k)
    (handoff : CutoverConclusion r m issue epoch .a2 .a1 false)
    (noNative : ∀ j, m < j → j ≤ k →
      ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase ≠ .active .a2) :
    ((r.state k).native.drain.ledger (timed (r.state k)) issue).phase = .active .a1 ∨
    IssueDrainPhase (r.state k) issue .a1 .a2 := by
  rcases liveDeliveryObservationMode r boot configured k issue with native | legacy | draining | reverse
  · exact (noNative k after (Nat.le_refl _) native).elim
  · exact Or.inl legacy
  · obtain ⟨fence, _, prior, fenced, window⟩ :=
      initialDrainingCutHasExactFence r boot configured k issue .a2 .a1 draining
    by_cases earlier : fence < m
    · cases handoff.2.2.2.2.2.1.symm.trans (window (m + 1) (by omega) (by omega)).1
    · by_cases same : fence = m
      · subst fence
        cases handoff.2.2.1.symm.trans fenced.1
      · exact (noNative fence (by omega) (by omega) fenced.1).elim
  · exact Or.inr reverse

/-- Recover the last opening's assigned A1 entry from the last native
handoff, or from the actual reverse abort that owned a later opening. -/
theorem untabledParentOpeningHasLegacyEntry (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence install opened limit through old : Nat} {parent : ParentDutyKey}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt}
    (openingAfterFence : fence < opened) (openingBeforeLimit : opened < limit)
    (limitByEnd : limit ≤ through) (installBeforeLimit : install < limit)
    (fenced : IssueFenceAt r parent.parent.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) parent.parent old res)
    (closedAtFence : ¬ DutyOpen (r.state fence) parent.parent (.parent parent))
    (draining : ∀ k, fence < k → k ≤ install →
      CutoverRunAt (r.state k) parent.parent (old + 1) res ∧ IssueDrainPhase (r.state k) parent.parent.issue .a2 .a1)
    (handoff : CutoverConclusion r install parent.parent.issue (old + 1) .a2 .a1 false)
    (installed : CutoverRunAt (r.state (install + 1)) parent.parent (old + 1) res)
    (legacyAtLimit : ((r.state limit).native.drain.ledger (timed (r.state limit)) parent.parent.issue).phase = .active .a1)
    (tenure : ∀ k, install < k → k ≤ limit →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current parent.parent ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) parent.parent.issue).phase ≠ .active .a2)
    (opening : LastDutyOpening r opened through parent.parent (.parent parent) debt) :
    ∃ entry, install < entry ∧ entry ≤ limit ∧ opened < entry ∧ LegacyDeciderOwns r entry parent.parent ∧
      (LegacyDeciderOwns r entry parent.parent (some opened) ∨
        LateSourceInstalledInLegacy r opened entry parent.parent (.parent parent) debt) := by
  let key := parent.parent
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  have openNext := (opening.2.2.2.2 (opened + 1) (by omega) (by omega)).1
  have notConclusion {epoch : Nat} {previous target : OpaqueModeDrain.Mode} {abort : Bool}
      (conclusion : CutoverConclusion r opened key.issue epoch previous target abort) : False :=
    actualConclusionDoesNotOpenParent r conclusion opening.2.1 openNext
  have runAt (k gen : Nat) (lo : install < k) (hi : k ≤ limit) (row : Issue)
      (found : (world (r.state k)).dispatch.issues key.issue = some row) (stamp : row.modeEpoch = gen) :
      CutoverRunAt (r.state k) key gen res := by
    obtain ⟨held, ⟨same, stored, exactKey, _⟩, _⟩ := tenure k lo hi
    have eq := Option.some.inj (found.symm.trans stored)
    subst same
    exact ⟨⟨row, found, exactKey.symm, stamp⟩, held, installed.2.2⟩
  by_cases early : opened < install
  · have stamps (k : Nat) (lo : fence < k) (hi : k ≤ install) :
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 := by
      obtain ⟨row, present, aligned⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue .a2 .a1 (draining k lo hi).2
      obtain ⟨actual, recorded, _, epoch⟩ := (draining k lo hi).1.1
      have same := Option.some.inj (recorded.symm.trans present)
      subst actual
      exact aligned.symm.trans epoch
    obtain ⟨legacy, entry⟩ := parentUntabledLegacyEntryAtConclusion r boot configured openingAfterFence early fenced before
      (fun k lo hi => ⟨(draining k lo hi).1, (draining k lo hi).2, stamps k lo hi⟩) handoff rfl installed
      (tenure (install + 1) (by omega) (by omega)).2.1 opening (fun _ => closedParentIsIneligible _ parent closedAtFence)
    exact ⟨install + 1, by omega, by omega, by omega, legacy, Or.inr entry⟩
  have installedBeforeOpening : install < opened := by
    by_cases same : install = opened
    · subst install
      exact (notConclusion handoff).elim
    · omega
  rcases openingAfterNativeHandoffHasLegacyPhase r boot configured (by omega : install < opened + 1)
      handoff (fun k lo hi => (tenure k lo (by omega)).2.2) with active | reverse
  · obtain ⟨owner, direct⟩ := openingInActiveLegacyHasEntry r boot configured installedBeforeOpening handoff installed
      active (fun k lo hi => ⟨(tenure k lo (by omega)).1, (tenure k lo (by omega)).2.1⟩)
      (fun _ _ _ _ conclusion => notConclusion conclusion)
    exact ⟨opened + 1, by omega, by omega, by omega, owner, Or.inl direct⟩
  · obtain ⟨start, last, epoch, beforeProbe, pastProbe, beforeLimit, reverseFence, scope, aborted⟩ :=
      reverseDrainHadActualAbortBeforeA1 r boot configured (show opened + 1 ≤ limit by omega) reverse legacyAtLimit
        (fun k lo hi => (tenure k (by omega) hi).2.2)
    have afterHandoff : install < start := by
      apply Classical.byContradiction
      intro notLater
      by_cases same : install = start
      · subst start
        cases handoff.2.2.1.symm.trans reverseFence.1
      · cases handoff.2.2.2.2.2.1.symm.trans (scope (install + 1) (by omega) (by omega)).1
    have earlier : start < opened := by
      by_cases same : start = opened
      · subst start
        exact (actualFenceDoesNotOpenParent r reverseFence opening.2.1 openNext).elim
      · omega
    obtain ⟨oldRow, oldVisible, oldEpoch⟩ := fenceReadsAlignedRow r (cfg start) reverseFence
    obtain ⟨_, cert⟩ := Ownership.certifiedConclusionAt r last key.issue (epoch + 2) (cfg last)
      (cutoverHasConclusionLabel r aborted)
    obtain ⟨newRow, newVisible, newEpoch, _⟩ := cert.reflection
    have precise (k : Nat) (lo : start < k) (hi : k ≤ last) :
        CutoverRunAt (r.state k) key (epoch + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = epoch + 1 := by
      obtain ⟨draining, stamp⟩ := scope k lo hi
      obtain ⟨row, found, aligned⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue .a1 .a2 draining
      exact ⟨runAt k (epoch + 1) (by omega) (by omega) row found (aligned.trans stamp), draining, stamp⟩
    obtain ⟨legacy, entry⟩ := parentUntabledLegacyEntryAtConclusion r boot configured earlier (by omega) reverseFence
      (runAt start epoch afterHandoff (by omega) oldRow oldVisible oldEpoch) precise aborted rfl
      (runAt (last + 1) (epoch + 2) (by omega) (by omega) newRow newVisible newEpoch)
      (tenure (last + 1) (by omega) (by omega)).2.1 opening (fun impossible => by cases impossible)
    exact ⟨last + 1, by omega, by omega, by omega, legacy, Or.inr entry⟩

#print axioms untabledParentOpeningHasLegacyEntry

/-- A1 either inherited the parent's exact typed carry or owns its last
untabled opening. Current eligibility is not read back through the past. -/
theorem activeLegacySettlesParentDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) {n id : Nat} {parent : ParentDutyKey}
    (first : FirstExecutable r n parent.parent (.parent parent))
    (reader : (world (r.state n)).currentArchitect parent.parent id)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) parent.parent.issue).phase = .active .a1) :
    LegacyCarriedDuty r (project r input) n parent.parent (.parent parent) ∨
    LegacyOwnsDeliveryDuty r (project r input) n parent.parent (.parent parent) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let b := project r input
  let key := parent.parent
  have opened := first.1.1
  have current := first.1.2.1
  have legacy := (runningArchitectHasLegacyDecider r b boot configured n key id reader current active).1
  obtain ⟨fence, install, _, _, ordered, earlier, fenced, ⟨before, priorCurrent⟩, draining, handoff, installed, tenure⟩ :=
    runningLegacyArchHasLastNativeHandoff r b boot configured n key id reader current (Or.inl active)
  by_cases past : DutyOpen (r.state fence) key (.parent parent)
  · exact Or.inl (historicalFrozenParentCarry r b boot configured ordered earlier fenced before priorCurrent
      draining handoff tenure past opened (fun _ _ _ => Or.inl legacy))
  · obtain ⟨edge, afterFence, debt, opening⟩ := dutyHasLastOpeningAfterClosedCut r boot
      (show fence + 1 ≤ n by omega) (actualFenceDoesNotOpenParent r fenced past) opened
    obtain ⟨entry, afterInstall, byNow, openedBefore, owner, assignment⟩ :=
      untabledParentOpeningHasLegacyEntry r boot configured (by omega) opening.1 (Nat.le_refl _) earlier
        fenced before past draining handoff installed active tenure opening
    refine Or.inr (legacyOwnsDeliveryOfExactEntry r b boot byNow (Nat.le_refl _) owner (by have := opening.1; omega)
      opening (assignment.elim Or.inl (fun late => Or.inr (Or.inl late))) ⟨legacy, Or.inl rfl⟩ before.2.2 ?_)
    intro k lo hi
    have afterEntry : entry ≤ k := by simpa only [Nat.min_eq_left byNow] using lo
    exact tenure k (by omega) hi

#print axioms activeLegacySettlesParentDuty

/-- The first reverse conclusion is an abort, so it retains the parent's
exact old carry or gives its last untabled opening to A1. -/
theorem reverseAbortSettlesParentDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input)
    {n id fence settled old : Nat} {parent : ParentDutyKey} {res : Admission.Reservation}
    (first : FirstExecutable r n parent.parent (.parent parent))
    (reader : (world (r.state n)).currentArchitect parent.parent id)
    (inDrain : fence < n) (beforeAbort : n ≤ settled)
    (fenced : IssueFenceAt r parent.parent.issue old fence .a1 .a2)
    (before : CutoverRunAt (r.state fence) parent.parent old res)
    (inside : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) parent.parent (old + 1) res ∧ IssueDrainPhase (r.state k) parent.parent.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) parent.parent.issue).epoch = old + 1 ∧
      (timed (r.state k)).current parent.parent)
    (abort : CutoverConclusion r settled parent.parent.issue (old + 1) .a1 .a2 true)
    (installed : CutoverRunAt (r.state (settled + 1)) parent.parent (old + 2) res)
    (currentAfter : (timed (r.state (settled + 1))).current parent.parent)
    (stillOpen : ∀ k ≥ n, DutyOpen (r.state k) parent.parent (.parent parent)) :
    LegacyCarriedDuty r (project r input) n parent.parent (.parent parent) ∨
    LegacyOwnsDeliveryDuty r (project r input) n parent.parent (.parent parent) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let b := project r input
  let key := parent.parent
  have reverse := (inside n inDrain beforeAbort).2.1
  obtain ⟨nativeFence, install, _, oldRes, ordered, earlier, nativeFenced, ⟨nativeRun, nativeCurrent⟩,
    nativeDrain, handoff, newLegacyRun, tenure⟩ :=
    runningLegacyArchHasLastNativeHandoff r b boot configured n key id reader first.1.2.1 (Or.inr reverse)
  have installedBeforeFence : install < fence := by
    apply Classical.byContradiction
    intro tooLate
    by_cases same : install = fence
    · subst install
      cases handoff.2.2.1.symm.trans fenced.1
    · have wrong := (inside install (by omega) (by omega)).2.1
      cases (OpaqueModeDrain.Phase.draining.inj (handoff.2.2.1.symm.trans wrong)).1
  have query := (inside n inDrain beforeAbort).1
  have same := Outbox.occupiedReservationsAgree r boot n res oldRes query.2.1 (tenure n earlier (Nat.le_refl _)).1
    (congrArg EscalationKey.issue (query.2.2.trans nativeRun.2.2.symm))
  subst oldRes
  by_cases past : DutyOpen (r.state nativeFence) key (.parent parent)
  · refine Or.inl (historicalFrozenParentCarry r b boot configured ordered earlier nativeFenced nativeRun nativeCurrent
      nativeDrain handoff tenure past first.1.1 ?_)
    intro debt sameKey stored
    exact Or.inr (reverseCarryAtExactConclusion r b boot configured installedBeforeFence inDrain beforeAbort fenced before
      (fun k lo hi => ⟨(inside k lo hi).1, (inside k lo hi).2.1, (inside k lo hi).2.2.1⟩)
      stored sameKey (fun k lo _ => stillOpen k lo) abort installed (fun _ impossible _ => by cases impossible))
  · obtain ⟨edge, afterNativeFence, debt, opening⟩ := dutyHasLastOpeningAfterClosedCut r boot
      (show nativeFence + 1 ≤ n by omega) (actualFenceDoesNotOpenParent r nativeFenced past) first.1.1
    have beforeQuery := opening.1
    have through := lastDutyOpeningOfForwardRun r boot (show edge < settled + 1 by omega)
      opening.2.1 opening.2.2.1 opening.2.2.2.1 (by
        intro k lo hi
        by_cases late : n ≤ k
        · exact stillOpen k late
        · exact (opening.2.2.2.2 k lo (by omega)).1)
    by_cases beforeReverse : edge < fence
    · obtain ⟨entry, afterInstall, byFence, openedBefore, owner, assignment⟩ :=
        untabledParentOpeningHasLegacyEntry r boot configured (by omega) beforeReverse (by omega : fence ≤ settled + 1)
          installedBeforeFence nativeFenced nativeRun past nativeDrain handoff newLegacyRun fenced.1
          (fun k lo hi => tenure k lo (by omega)) through
      exact Or.inr (reverseAbortRetainsEarlierOwner r b boot ((r.configurationIsImmutable settled).trans configured)
        (by omega) inDrain beforeAbort owner openedBefore through
        (assignment.elim Or.inl (fun late => Or.inr (Or.inl late)))
        (fun k lo hi => tenure k (by omega) hi) fenced before inside abort installed currentAfter)
    · have afterReverse : fence < edge := by
        by_cases same : fence = edge
        · subst fence
          exact (actualFenceDoesNotOpenParent r fenced opening.2.1
            (opening.2.2.2.2 (edge + 1) (by omega) (by omega)).1).elim
        · omega
      have blank := reverseDrainHasNoParentRows (parent := parent) r boot configured fenced
        (fun k lo hi => (inside k lo hi).2.1) (fun k lo hi => (inside k lo hi).2.2.1)
      exact Or.inr (untabledOpeningTakesLegacyInstall r b boot configured afterReverse beforeQuery
        beforeAbort fenced before through blank inside abort rfl installed currentAfter)

#print axioms reverseAbortSettlesParentDuty

end Engine.V7.Contracts.Proofs.R9ADelivery
