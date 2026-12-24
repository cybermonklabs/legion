import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9ADelivery.AlreadyDraining
import Engine.Proofs.R9ADelivery.LegacyOwnership

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- A closed parent duty cannot enter a frozen cut through another duty
key: the stored source determines the exact parent key. -/
theorem closedParentIsIneligible (s : RuleRunner.State) (parent : ParentDutyKey)
    (closed : ¬ DutyOpen s parent.parent (.parent parent)) :
    NativeDutyDrain.eligible (timed s) parent.parent.issue (.parent parent) = none := by
  cases eligible : NativeDutyDrain.eligible (timed s) parent.parent.issue (.parent parent) with
  | none => rfl
  | some debt =>
    obtain ⟨source, _, _, opened⟩ := NativeDutyDrain.eligibleSource eligible
    change ((timed s).fleet.engine.owed parent).map
      (fun d => (⟨parent.parent, d.owedSince, d.deadline, none⟩ : NativeDutyDrain.Debt)) = some debt at source
    cases stored : (timed s).fleet.engine.owed parent with
    | none => rw [stored] at source; cases source
    | some d =>
      rw [stored] at source
      have same := Option.some.inj source
      subst debt
      exact (closed opened).elim

#print axioms closedParentIsIneligible

/-- The issue-row reflection at a fence cannot itself reopen a parent
duty. It changes neither the run key nor the parent relation. -/
theorem parentOpenAfterModeReflection {f : TimedFleet.State} {issue : IssueId} {row : Issue}
    (found : (NativeDuties.world f).dispatch.issues issue = some row)
    (mode : OpaqueModeDrain.Mode) (epoch : Nat) (parent : ParentDutyKey) (key : EscalationKey)
    (opened : NativeDuties.Open (NativeDrain.reflect f issue row mode epoch) key (.parent parent)) :
    NativeDuties.Open f key (.parent parent) := by
  have oldRow (i : IssueId) (new : Issue)
      (visible : (NativeDuties.world (NativeDrain.reflect f issue row mode epoch)).dispatch.issues i = some new) :
      ∃ old, (NativeDuties.world f).dispatch.issues i = some old ∧ old.key i = new.key i ∧
        (new.active → old.active) := by
    change put (NativeDuties.world f).dispatch.issues issue
      (some { row with stepless := decide (mode = .a2), modeEpoch := epoch }) i = some new at visible
    by_cases same : i = issue
    · subst i
      simp only [put, if_pos rfl] at visible
      subst new
      exact ⟨row, found, rfl, id⟩
    · exact ⟨new, by simpa only [put, same, ite_false] using visible, rfl, id⟩
  obtain ⟨exactKey, ⟨link, p, c, hasParent, hasChild, keyP, keyC, active, unadmitted⟩, debt, undecided, uncancelled⟩ := opened
  obtain ⟨p', hasP, sameP, wasActive⟩ := oldRow parent.parent.issue p hasParent
  obtain ⟨c', hasC, sameC, _⟩ := oldRow parent.child.issue c hasChild
  exact ⟨exactKey, ⟨link, p', c', hasP, hasC, sameP.trans keyP, sameC.trans keyC, wasActive active, unadmitted⟩,
    debt, undecided, uncancelled⟩

#print axioms parentOpenAfterModeReflection

/-- Reopening eligibility cannot manufacture an old snapshot for a
parent duty that was ineligible at the native fence. -/
theorem reopenedParentHasNoOldTypedRows (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence last issue old : Nat} {parent : ParentDutyKey}
    (fenced : IssueFenceAt r issue old fence .a2 .a1)
    (ineligible : NativeDutyDrain.eligible (timed (r.state fence)) issue (.parent parent) = none)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue .a2 .a1)
    (epochs : ∀ k, fence < k → k ≤ last →
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = old + 1) :
    ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.dispositions (issue, old, .parent parent) = none ∧
      (r.state k).native.dutyDrain.successors (issue, old, .parent parent) = none := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨row, found, modeEpoch⟩ := fenceReadsAlignedRow r (cfg fence) fenced
  have blank := Outbox.typedRowsBeforeOldEpoch r boot limits cfg fence issue old (by
    intro other visible
    have same := Option.some.inj (visible.symm.trans found)
    subst other
    exact Nat.le_of_eq modeEpoch)
  have captured := fenceWritesTypedCut r (cfg fence) fenced
  have initialSnapshot : (r.state (fence + 1)).native.dutyDrain.snapshots (issue, old, .parent parent) = none := by
    rw [captured]
    simp [NativeDutyDrain.State.fence, ineligible, (blank (.parent parent)).1]
  intro k lower upper
  have stableSnapshot := typedSnapshotStaysInBoundedDrain r configured (fence + 1) k issue old .a2 .a1 (.parent parent)
    (by omega) (fun j lo hi => draining j (by omega) (by omega))
  have noLegacy := a2DrainHasNoLegacyWorkerCut r boot configured fenced lower
    (fun j lo hi => draining j lo (Nat.le_trans hi upper))
    (fun j lo hi => epochs j lo (Nat.le_trans hi upper)) (.parent parent)
  have noSnapshot := stableSnapshot.trans initialSnapshot
  exact ⟨noSnapshot, R9BSilent.typedRowsRequireSnapshot r boot k issue old (.parent parent) noSnapshot noLegacy⟩

#print axioms reopenedParentHasNoOldTypedRows

/-- A parent duty that reopens after being ineligible at an A2 fence
keeps its source at the installing edge. A1 takes it by the last-opening
rule; an abort to A2 invokes native service on that source. -/
theorem reopenedParentFollowsActualConclusion (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n fence reopened settled old id : Nat} {key : EscalationKey} {parent : ParentDutyKey}
    {res : Admission.Reservation} {debt : NativeDutyDrain.Debt} {abort : Bool}
    (afterFence : fence < reopened) (beforeQuery : reopened < n) (beforeInstall : n ≤ settled)
    (fenced : IssueFenceAt r key.issue old fence .a2 .a1)
    (before : CutoverRunAt (r.state fence) key old res)
    (ineligible : NativeDutyDrain.eligible (timed (r.state fence)) key.issue (.parent parent) = none)
    (reader : (world (r.state n)).currentArchitect key id)
    (lastOpening : LastDutyOpening r reopened (settled + 1) key (.parent parent) debt)
    (during : ∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a2 .a1 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧ (timed (r.state k)).current key)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 .a1 abort)
    (installed : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current key)
    (grant : res.route = .alreadyWorking ∨ ∃ result, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed result)) :
    let b := project r input
    if abort then DeliveryOutcome r b n key (.parent parent) ∨
      InstalledNativeDutySettlement r b (settled + 1) key (.parent parent) (old + 2) res debt
    else LegacyOwnsDeliveryDuty r b n key (.parent parent) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let b := project r input
  let cfg := (r.configurationIsImmutable settled).trans configured
  have phase (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (during k lo hi).2.1
  have epoch (k : Nat) (lo : fence < k) (hi : k ≤ settled) := (during k lo hi).2.2.1
  have fromOpening := lastOpening.2.2.1
  have sameKey := lastOpening.2.2.2.1
  have atObservation := sourceDebtStaysInsideDrain r boot configured (duty := .parent parent) fromOpening sameKey
    (show reopened + 1 ≤ n by omega) (fun k lo hi => phase k (by omega) (by omega))
  have atConclusion := sourceDebtStaysInsideDrain r boot configured (duty := .parent parent) fromOpening sameKey
    (show reopened + 1 ≤ settled by omega) (fun k lo hi => phase k (by omega) (by omega))
  have atInstall := (conclusionKeepsDutySource r cutover (.parent parent)).trans atConclusion
  have openAtInstall := (lastOpening.2.2.2.2 _ (by omega) (Nat.le_refl _)).1
  cases abort with
  | true =>
    rcases fairInstalledNativeDelivery r input boot causal temporal coverage fenced (by omega) beforeInstall reader
      phase cutover rfl installed current grant openAtInstall atInstall with delivered | resumed
    · exact Or.inl (installedOutcomeAlsoDischargesEarlierDuty r input boot causal fenced (by omega) phase cutover delivered)
    · exact Or.inr resumed
  | false =>
    have legacy := cutoverInstallsLegacyImmediately r cfg cutover rfl installed
    have ownerCut : LegacyDeliveryOwnerCut r n (settled + 1) key res :=
      ⟨legacy, Or.inr ⟨fence, settled, old, .a2, .a1, false, by omega, beforeInstall, rfl, fenced, before,
        (fun k lo hi => ⟨(during k lo hi).1, phase k lo hi, epoch k lo hi⟩), cutover, rfl, installed⟩⟩
    have blank := reopenedParentHasNoOldTypedRows r boot configured fenced ineligible phase epoch
    obtain ⟨_, noProposal, noDisposition, noSuccessor⟩ := blank settled (by omega) (Nat.le_refl _)
    have noWorkerCut := a2DrainHasNoLegacyWorkerCut r boot configured fenced (by omega : fence < settled)
      phase epoch (.parent parent)
    have after : ((r.state (settled + 1)).native.drain.ledger (timed (r.state (settled + 1))) key.issue).phase ≠ .active .a2 := by
      intro wrong
      cases cutover.2.2.2.2.2.1.symm.trans wrong
    have late : LateSourceInstalledInLegacy r reopened (settled + 1) key (.parent parent) debt := by
      refine legacyLateOpeningOfExactHistory r cfg afterFence (by omega) (Nat.lt_succ_self _) fenced before
        ?_ atConclusion cutover rfl installed noSuccessor noWorkerCut ?_ legacy
      · intro k lo hi
        obtain ⟨snapshot, proposal, disposition, _⟩ := blank k lo hi
        exact ⟨(during k lo hi).1, phase k lo hi, epoch k lo hi, snapshot, proposal, disposition⟩
      · intro k lo hi
        have same : k = settled + 1 := by omega
        subst k
        exact ⟨installed.2.1, current, after⟩
    refine ⟨settled + 1, settled + 1, res, debt, reopened, debt, Nat.le_refl _, by omega, by omega, legacy,
      lastOpening, Or.inr (Or.inl late), ownerCut, atObservation, sameKey, installed.2.2, ?_,
      debt, atInstall, sameKey, rfl, rfl, fun _ h => h⟩
    intro k lo hi
    have aboveQuery : n ≤ k := by omega
    by_cases duringDrain : k ≤ settled
    · obtain ⟨run, draining, _, currentAt⟩ := during k (by omega) duringDrain
      exact ⟨run.2.1, currentAt, fun wrong => by cases draining.symm.trans wrong⟩
    · have same : k = settled + 1 := by omega
      subst k
      exact ⟨installed.2.1, current, after⟩

#print axioms reopenedParentFollowsActualConclusion

end Engine.V7.Contracts.Proofs.R9ADelivery
