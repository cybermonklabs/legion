import Engine.Proofs.R9ADelivery.ProposalOrigin
import Engine.Proofs.R9ADelivery.SwitchExit

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

theorem openProposalResolvesCarry (r : Runner Original) {m old : Nat}
    {key : EscalationKey} {duty : DutyId} {proposal : NativeDutyDrain.Debt}
    (keyMatches : proposal.key = key) (openNow : DutyOpen (r.state m) key duty)
    (sameRun : ¬ IssueReplaced r m key)
    (noFinal : (r.state m).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (proposed : (r.state m).native.dutyDrain.proposals (key.issue, old, duty.native) = some ⟨proposal, .carry⟩)
    (covered : ((r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue old duty.native).isSome) :
    ∃ installed,
      (r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue old duty.native = some ⟨installed, .carry⟩ ∧
      NativeDutyDrain.source (timed (r.state m)) duty.native = some installed ∧
      installed.key = proposal.key ∧ installed.since = proposal.since ∧ installed.deadline = proposal.deadline ∧
      ∀ stamp, proposal.nudged = some stamp → installed.nudged = some stamp := by
  classical
  obtain ⟨record, writes⟩ : ∃ record,
      (r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue old duty.native = some record := by
    cases h : (r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue old duty.native
    · rw [h] at covered
      cases covered
    · exact ⟨_, rfl⟩
  have reduced := writes
  unfold NativeDutyDrain.State.resolve at reduced
  simp only [noFinal, Option.orElse_none, proposed, Option.bind_some] at reduced
  split at reduced
  · rename_i handled
    exfalso
    cases duty with
    | work id => obtain ⟨_, _, _, absent⟩ := openNow; exact handled absent
    | refusal id => obtain ⟨_, _, _, absent⟩ := openNow; exact handled absent
    | parent id => exact handled openNow.2.2.2.1
  · split at reduced
    · rename_i cancelled
      exfalso
      rcases cancelled with invalid | parent
      · rw [keyMatches] at invalid
        obtain ⟨row, found, replaced | closed | stopped⟩ := invalid
        · exact sameRun ⟨row, found, Or.inr (Or.inr replaced)⟩
        · exact sameRun ⟨row, found, Or.inl closed⟩
        · exact sameRun ⟨row, found, Or.inr (Or.inl stopped)⟩
      · cases duty with
        | work id => exact parent
        | refusal id => exact parent
        | parent id => exact parent openNow.2.2.2.2
    · cases saved : NativeDutyDrain.eligible (timed (r.state m)) key.issue duty.native with
      | none => simp [saved, Option.filter] at reduced
      | some debt =>
        simp only [saved, Option.filter] at reduced
        split at reduced
        · rename_i accepted
          have matching := @of_decide_eq_true _ (Classical.propDecidable _) accepted
          change proposal.key = debt.key ∧ proposal.since = debt.since ∧ proposal.deadline = debt.deadline ∧
              (∀ stamp, proposal.nudged = some stamp → debt.nudged = some stamp) at matching
          have sameRecord := Option.some.inj reduced
          subst record
          exact ⟨debt, writes, (NativeDutyDrain.eligibleSource saved).1,
            matching.1.symm, matching.2.1.symm, matching.2.2.1.symm, matching.2.2.2⟩
        · cases reduced

/-- A covered switch with this exact old debt still open resolves the
same clock and nudge. The proof names the actual earlier proposal edge. -/
theorem coveredOpenDutyHasExactCarry (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence settled old : Nat}
    {key : EscalationKey} {duty : DutyId} {snapshot : NativeDutyDrain.Debt}
    {target : OpaqueModeDrain.Mode} {abort : Bool}
    (fenced : DutyFenceAt r key.issue old fence) (ordered : fence < settled)
    (scope : ∀ k, fence < k → k ≤ settled →
      (r.state k).native.dutyDrain.growingCuts (key.issue, old) = none ∧
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot)
    (keyMatches : snapshot.key = key)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 target abort)
    (unwritten : (r.state settled).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (openNow : DutyOpen (r.state settled) key duty) (sameRun : ¬ IssueReplaced r settled key) :
    ∃ m planned installed, fence < m ∧ m < settled ∧ DutyDrainAt (r.state m) key.issue old ∧
      r.event m = .dutyDrain key.issue old duty.native ⟨planned, .carry⟩ ∧
      (r.state m).native.dutyDrain.proposals (key.issue, old, duty.native) = none ∧
      snapshot.key = planned.key ∧ snapshot.since = planned.since ∧ snapshot.deadline = planned.deadline ∧
      (∀ stamp, snapshot.nudged = some stamp → planned.nudged = some stamp) ∧
      (r.state settled).native.dutyDrain.resolve (timed (r.state settled)) key.issue old duty.native =
        some ⟨installed, .carry⟩ ∧
      NativeDutyDrain.source (timed (r.state settled)) duty.native = some installed ∧
      installed.key = planned.key ∧ installed.since = planned.since ∧ installed.deadline = planned.deadline ∧
      ∀ stamp, planned.nudged = some stamp → installed.nudged = some stamp := by
  have atInstall := (r.configurationIsImmutable settled).trans configured
  obtain ⟨frozen, stored⟩ := scope settled ordered (Nat.le_refl _)
  obtain ⟨proposal, proposed⟩ := coveredSnapshotNeedsProposal r atInstall cutover frozen stored unwritten
  obtain ⟨m, afterFence, beforeInstall, stillDraining, written, carry, fresh, _⟩ :=
    carryProposalBelongsToFence r boot configured fenced proposed
  obtain ⟨planned, kind⟩ := proposal
  change kind = .carry at carry
  subst kind
  have step := r.nativeStepAt m _ written (by intro _ h; cases h)
  obtain ⟨prior, remembered, _, same⟩ :=
    selectedProposalUsesFrozenSource step rfl (scope m afterFence (Nat.le_of_lt beforeInstall)).1
  have sameSnapshot := Option.some.inj (remembered.symm.trans (scope m afterFence (Nat.le_of_lt beforeInstall)).2)
  subst prior
  have forRun : planned.key = key := same.1.symm.trans keyMatches
  have checked := conclusionChecksTypedCoverage r atInstall cutover
  have resolves := checked.1 duty.native snapshot ((NativeDutyDrain.State.frozenCut frozen).trans stored)
  obtain ⟨installed, resolution, source, keyEq, since, deadline, nudge⟩ :=
    openProposalResolvesCarry r forRun openNow sameRun unwritten proposed resolves
  exact ⟨m, planned, installed, afterFence, beforeInstall, stillDraining, written, fresh, same.1, same.2.1,
    same.2.2.1, same.2.2.2, resolution, source, keyEq, since, deadline, nudge⟩

#print axioms coveredOpenDutyHasExactCarry
#print axioms openProposalResolvesCarry

/-- At an actual covered cutover, an exact frozen duty still open on its
original run must have a real proposal and the matching installed carry. -/
theorem coveredOpenDutyInstallsCarry (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {n fence settled old : Nat}
    {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation} {snapshot : NativeDutyDrain.Debt}
    {target : OpaqueModeDrain.Mode} {abort : Bool}
    (fenced : DutyFenceAt r key.issue old fence) (ordered : fence < settled) (later : n ≤ settled)
    (scope : ∀ k, fence < k → k ≤ settled →
      (r.state k).native.dutyDrain.growingCuts (key.issue, old) = none ∧
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot)
    (keyMatches : snapshot.key = key) (clock : DutyClock (r.state n) duty = some (snapshot.since, snapshot.deadline))
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 target abort)
    (installedRun : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (unwritten : (r.state settled).native.dutyDrain.dispositions (key.issue, old, duty.native) = none)
    (uninstalled : (r.state settled).native.dutyDrain.successors (key.issue, old, duty.native) = none)
    (openNow : DutyOpen (r.state settled) key duty) (sameRun : ¬ IssueReplaced r settled key) :
    DutyModeDispositionAt r n key duty old fence := by
  obtain ⟨m, planned, installed, afterFence, beforeInstall, stillDraining, written, fresh, plannedKey, plannedSince,
    plannedDeadline, _, resolution, source, keyEq, since, deadline, nudge⟩ :=
    coveredOpenDutyHasExactCarry r boot configured fenced ordered scope keyMatches cutover unwritten openNow sameRun
  have atInstall := (r.configurationIsImmutable settled).trans configured
  have forRun := plannedKey.symm.trans keyMatches
  have plannedClock : DutyClock (r.state n) duty = some (planned.since, planned.deadline) := by
    rw [← plannedSince, ← plannedDeadline]
    exact clock
  exact nativeCarrySettlesAtExactConclusion r atInstall fenced later afterFence stillDraining written fresh
    plannedClock forRun beforeInstall cutover unwritten uninstalled resolution source keyEq since deadline nudge installedRun

#print axioms coveredOpenDutyInstallsCarry

end Engine.V7.Contracts.Proofs.R9ADelivery
