import Engine.Proofs.R9BSilent.TypedWindow
import Engine.Proofs.R9ADelivery.DrainAlignment
import Engine.Proofs.R9ADelivery.SwitchExit
import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9BSilent.TypedProvenance

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- No edge inside the drain can replace its frozen snapshot. The
interval ends before the installing edge, not at the end of the run. -/
theorem typedSnapshotStaysInBoundedDrain (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits)
    (first last issue old : Nat) (owner target : Mode) (duty : NativeDuties.Duty)
    (later : first ≤ last) (draining : ∀ k, first ≤ k → k < last → IssueDrainPhase (r.state k) issue owner target) :
    (r.state last).native.dutyDrain.snapshots (issue, old, duty) =
      (r.state first).native.dutyDrain.snapshots (issue, old, duty) := by
  have through (offset : Nat) (upper : first + offset ≤ last) :
      (r.state (first + offset)).native.dutyDrain.snapshots (issue, old, duty) =
        (r.state first).native.dutyDrain.snapshots (issue, old, duty) := by
    induction offset with
    | zero => rfl
    | succ off ih =>
      let k := first + off
      have previous := ih (by omega)
      change (r.state (k + 1)).native.dutyDrain.snapshots _ = _
      cases sender : r.senderEvent k with
      | some action =>
        rw [((r.senderMoveAt k action).mp sender).2.1]
        exact previous
      | none =>
        have valid := r.valid k
        rw [sender] at valid
        have step : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k + 1)) :=
          by simpa only [Runner.policy, ite_self] using valid.1
        have cfg := (r.configurationIsImmutable k).trans configured
        cases Outbox.typedChange step cfg with
        | stable snapshots _ => exact (congrFun snapshots _).trans previous
        | record _ _ _ rec _ wrote =>
          rw [wrote]
          cases conclusion : rec.conclusion <;> simpa [NativeDutyDrain.State.record, conclusion] using previous
        | fence i prior into _ _ label _ _ _ wrote =>
          by_cases same : issue = i
          · subst i
            obtain ⟨_, active⟩ := Outbox.fenceRequiresActive r k issue into cfg label
            have phase := draining k (by omega) (by omega)
            exact OpaqueModeDrain.Phase.noConfusion (phase.symm.trans active)
          · rw [wrote]
            cases prior <;> simpa [NativeDutyDrain.State.fence, same] using previous
  obtain ⟨offset, eq⟩ := Nat.exists_eq_add_of_le later
  rw [eq]
  exact through offset (by omega)

/-- An actual native fence takes eligibility from its prestate, including
when the exact source did not yet exist. The result is stable until switch. -/
theorem a2FenceSnapshotAtDrainCut (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence last issue old : Nat}
    (fenced : IssueFenceAt r issue old fence .a2 .a1) (later : fence < last)
    (draining : ∀ k, fence < k → k < last → IssueDrainPhase (r.state k) issue .a2 .a1)
    (duty : NativeDuties.Duty) :
    (r.state last).native.dutyDrain.snapshots (issue, old, duty) =
      NativeDutyDrain.eligible (timed (r.state fence)) issue duty := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨row, seen, stamp⟩ := fenceReadsAlignedRow r (cfg fence) fenced
  exact (typedSnapshotStaysInBoundedDrain r configured (fence + 1) last issue old .a2 .a1 duty (by omega)
    (fun k lo hi => draining k (by omega) hi)).trans
    (R9BSilent.typedSnapshotAtWorkFence r boot limits cfg fence issue old row seen stamp fenced.1 fenced.2.1 fenced.2.2 duty)

#print axioms typedSnapshotStaysInBoundedDrain

/-- An A2 fence does not capture legacy worker nudges, and no earlier
A1 fence could have used the new fence's old epoch. -/
theorem a2DrainHasNoLegacyWorkerCut (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence last issue old : Nat}
    (fenced : IssueFenceAt r issue old fence .a2 .a1) (later : fence < last)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue .a2 .a1)
    (epochs : ∀ k, fence < k → k ≤ last →
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = old + 1)
    (duty : NativeDuties.Duty) :
    (r.state last).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨row, seen, stamp⟩ := fenceReadsAlignedRow r (cfg fence) fenced
  have before : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none := by
    cases h : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, old, duty) with
    | none => rfl
    | some entry =>
      obtain ⟨actual, found, past⟩ :=
        R9BSilent.legacyCutHasOlderModeEpoch r boot limits configured fence issue old duty entry h
      have same := Option.some.inj (found.symm.trans seen)
      subst actual
      omega
  have first : (r.state (fence + 1)).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none := by
    rw [fenceWritesTypedCut r (cfg fence) fenced]
    exact before
  have same := R9BSilent.legacyCutsStayThroughLaterEpoch r limits cfg (fence + 1) last issue old duty
    (by omega) (by
      intro k lo hi
      obtain ⟨row, seen, stamp⟩ := drainingUsesIssueEpoch r boot limits configured k issue .a2 .a1
        (draining k (by omega) (by omega))
      exact ⟨row, seen, by rw [stamp, epochs k (by omega) (by omega)]; omega⟩)
  exact same.trans first

#print axioms a2DrainHasNoLegacyWorkerCut
#print axioms a2FenceSnapshotAtDrainCut

/-- A fresh source first written inside this drain cannot join the old
cut or acquire a proposal there. -/
theorem lateSourceHasNoFrozenSnapshotOrProposal (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence source last issue old : Nat}
    (fenced : IssueFenceAt r issue old fence .a2 .a1) (afterFence : fence < source)
    (duty : DutyId) (missing : NativeDutyDrain.source (timed (r.state source)) duty.native = none)
    (draining : ∀ k, fence < k → k < last → IssueDrainPhase (r.state k) issue .a2 .a1) :
    ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, duty.native) = none := by
  have absent := absentDutySourceWasAbsent r boot duty (Nat.le_of_lt afterFence) missing
  have noEligible : NativeDutyDrain.eligible (timed (r.state fence)) issue duty.native = none := by
    cases h : NativeDutyDrain.eligible (timed (r.state fence)) issue duty.native with
    | none => rfl
    | some debt => cases absent.symm.trans (NativeDutyDrain.eligibleSource h).1
  intro k later before
  have noSnapshot := (a2FenceSnapshotAtDrainCut r boot configured fenced later
    (fun j lo hi => draining j lo (Nat.lt_of_lt_of_le hi before)) duty.native).trans noEligible
  refine ⟨noSnapshot, ?_⟩
  cases h : (r.state k).native.dutyDrain.proposals (issue, old, duty.native) with
  | none => rfl
  | some record =>
    obtain ⟨_, present⟩ := R9BSilent.typedProposalHasSnapshot r boot limits
      (fun j => (r.configurationIsImmutable j).trans configured) k issue old duty.native record h
    rw [noSnapshot] at present
    cases present

#print axioms lateSourceHasNoFrozenSnapshotOrProposal

/-- In a drain, an existing source keeps its complete debt, including
an absent or present nudge, until the selected installation. -/
theorem sourceDebtStaysInsideDrain (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {first last : Nat}
    {key : EscalationKey} {duty : DutyId} {debt : NativeDutyDrain.Debt} {owner target : Mode}
    (saved : NativeDutyDrain.source (timed (r.state first)) duty.native = some debt)
    (sameKey : debt.key = key) (later : first ≤ last)
    (draining : ∀ k, first ≤ k → k < last → IssueDrainPhase (r.state k) key.issue owner target) :
    NativeDutyDrain.source (timed (r.state last)) duty.native = some debt := by
  cases duty with
  | parent id =>
    change ((fleet (r.state first)).engine.owed id).map _ = some debt at saved
    cases h : (fleet (r.state first)).engine.owed id with
    | none => rw [h] at saved; cases saved
    | some row =>
      change ((fleet (r.state last)).engine.owed id).map _ = some debt
      rw [parentDutySourcePersists r first last id row h later]
      rwa [h] at saved
  | refusal id =>
    change ((timed (r.state first)).refusalDuties id).map _ = some debt at saved
    cases h : (timed (r.state first)).refusalDuties id with
    | none => rw [h] at saved; cases saved
    | some row =>
      change ((timed (r.state last)).refusalDuties id).map _ = some debt
      rw [refusalDutySourcePersists r boot first last id row h later]
      rwa [h] at saved
  | work id =>
    change ((world (r.state first)).dispatch.obligations id).map _ = some debt at saved
    cases h : (world (r.state first)).dispatch.obligations id with
    | none => rw [h] at saved; cases saved
    | some row =>
      rw [h] at saved
      have rowKey := (congrArg NativeDutyDrain.Debt.key (Option.some.inj saved)).trans sameKey
      have through (offset : Nat) (upper : first + offset ≤ last) :
          (world (r.state (first + offset))).dispatch.obligations id = some row ∧
          (world (r.state (first + offset))).daemon.nudged id = (world (r.state first)).daemon.nudged id := by
        induction offset with
        | zero => exact ⟨h, rfl⟩
        | succ offset ih =>
          obtain ⟨before, clock⟩ := ih (by omega)
          have phase := draining (first + offset) (by omega) (by omega)
          have phaseAtRow : IssueDrainPhase (r.state (first + offset)) row.key.issue owner target :=
            (congrArg EscalationKey.issue rowKey).symm ▸ phase
          exact ⟨R9A.workDeadlineStable r (first + offset) id row before,
            (R9BSilent.frozenWorkNudgeStays r (first + offset) id row owner target limits
              ((r.configurationIsImmutable (first + offset)).trans configured) before phaseAtRow).trans clock⟩
      obtain ⟨offset, eq⟩ := Nat.exists_eq_add_of_le later
      obtain ⟨retained, nudge⟩ := through offset (by omega)
      rw [eq]
      change ((world (r.state (first + offset))).dispatch.obligations id).map _ = some debt
      rw [retained]
      change some (⟨row.key, row.since, row.deadline, (world (r.state (first + offset))).daemon.nudged id⟩ :
        NativeDutyDrain.Debt) = some debt
      rw [nudge]
      exact saved

#print axioms sourceDebtStaysInsideDrain

/-- A covered conclusion cannot still be draining in its immediate
poststate. This reads the exact issue's label, including the attached route. -/
theorem drainingPoststateExcludesExit (r : Runner Original) {limits : Limits}
    {k issue : Nat} {owner target : Mode} (configured : (r.state k).native.limits = some limits)
    (stillDraining : IssueDrainPhase (r.state (k + 1)) issue owner target) :
    ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue := by
  intro exit
  have label : ∃ gen, Ownership.Concludes (r.state k) (r.event k) issue gen := by
    rcases exit with ⟨epoch, target, finish⟩ | ⟨epoch, abort⟩ | ⟨attached, route⟩
    · exact ⟨epoch, Or.inl ⟨epoch, target, finish, rfl⟩⟩
    · exact ⟨epoch + 1, Or.inr (Or.inl ⟨epoch, abort, rfl⟩)⟩
    · rcases route with ⟨epoch, target, finish⟩ | ⟨epoch, abort⟩
      · exact ⟨epoch, Or.inr (Or.inr ⟨attached, Or.inl ⟨epoch, target, finish, rfl⟩⟩)⟩
      · exact ⟨epoch + 1, Or.inr (Or.inr ⟨attached, Or.inr ⟨epoch, abort, rfl⟩⟩)⟩
  obtain ⟨gen, selected⟩ := label
  obtain ⟨_, concluded⟩ := Ownership.certifiedConclusionAt r k issue gen configured selected
  exact OpaqueModeDrain.Phase.noConfusion (stillDraining.symm.trans concluded.installed.1)

#print axioms drainingPoststateExcludesExit

/-- A switch for this issue cannot install a successor before a cut that
still belongs to the same drain. Other issues' switches do not count. -/
theorem freshFenceHasNoEarlySuccessor (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence last issue old : Nat}
    {owner target : Mode} (fenced : IssueFenceAt r issue old fence owner target)
    (later : fence < last)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue owner target)
    (duty : NativeDuties.Duty) :
    (r.state last).native.dutyDrain.successors (issue, old, duty) = none := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨row, found, stamp⟩ := fenceReadsAlignedRow r (cfg fence) fenced
  exact R9BSilent.freshFenceHasNoSuccessorBeforeConclusion r boot limits cfg fence last issue old duty row found stamp
    (Nat.le_of_lt later) (fun k lo hi => drainingPoststateExcludesExit r (cfg k) (draining (k + 1) (by omega) (by omega)))

#print axioms freshFenceHasNoEarlySuccessor

private theorem absentSourceCannotSeedLegacyCut (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch : Nat) (duty : NativeDuties.Duty)
    (absent : NativeDutyDrain.source f duty = none) (empty : s.legacyWorkerCuts (issue, epoch, duty) = none) :
    (s.fence f issue .a1 epoch).legacyWorkerCuts (issue, epoch, duty) = none := by
  cases duty with
  | parent _ | refusal _ => simp [NativeDutyDrain.State.fence, empty]
  | work id =>
    let keep := fun entry : NativeDutyDrain.InheritedWorkerNudge =>
      let source := entry.source.clock
      let w := NativeDuties.world f
      decide (entry.installed = some epoch) &&
        (decide (source.key.issue = issue ∧ NativeDutyDrain.source f (.work id) =
          some ⟨source.key, source.since, source.deadline, none⟩ ∧ w.dispatch.decided id = none) &&
          (w.dispatch.issues issue).any (fun (row : Issue) =>
            letI : Decidable row.active := by unfold Issue.active; infer_instance
            decide (row.key issue = source.key ∧ row.active)))
    have projection : (s.fence f issue .a1 epoch).legacyWorkerCuts (issue, epoch, .work id) =
        (s.legacyWorkerCuts (issue, epoch, .work id)).orElse (fun _ => (s.workerNudges (issue, id)).filter keep) := by
      simp only [NativeDutyDrain.State.fence, and_self, ite_true]
      rfl
    rw [projection, empty]
    cases s.workerNudges (issue, id) <;> simp [keep, absent]

/-- An epoch with neither a captured snapshot nor an inherited worker
cut cannot acquire typed records before the drain concludes. -/
theorem freshDrainHasNoRows (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence last issue old : Nat}
    {owner target : Mode} (fenced : IssueFenceAt r issue old fence owner target)
    (duty : NativeDuties.Duty)
    (noEligible : owner = .a2 → NativeDutyDrain.eligible (timed (r.state fence)) issue duty = none)
    (noInherited : owner = .a1 → (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none →
      ((r.state fence).native.dutyDrain.fence (timed (r.state fence)) issue .a1 old).legacyWorkerCuts
        (issue, old, duty) = none)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue owner target)
    (epochs : ∀ k, fence < k → k ≤ last →
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = old + 1) :
    ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (issue, old, duty) = none ∧
      (r.state k).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, duty) = none ∧
      (r.state k).native.dutyDrain.dispositions (issue, old, duty) = none ∧
      (r.state k).native.dutyDrain.successors (issue, old, duty) = none := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨row, found, modeEpoch⟩ := fenceReadsAlignedRow r (cfg fence) fenced
  have blank := Outbox.typedRowsBeforeOldEpoch r boot limits cfg fence issue old (by
    intro other visible
    have same := Option.some.inj (visible.symm.trans found)
    subst other
    exact Nat.le_of_eq modeEpoch)
  have noEarlierLegacy : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none := by
    cases known : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, old, duty) with
    | none => rfl
    | some entry =>
      obtain ⟨other, visible, earlier⟩ := R9BSilent.legacyCutHasOlderModeEpoch r boot limits configured fence issue old
        duty entry known
      have same := Option.some.inj (visible.symm.trans found)
      subst other
      omega
  have write := fenceWritesTypedCut r (cfg fence) fenced
  have initialSnapshot : (r.state (fence + 1)).native.dutyDrain.snapshots (issue, old, duty) = none := by
    rw [write]
    cases owner with
    | a1 => exact (blank duty).1
    | a2 => simp [NativeDutyDrain.State.fence, noEligible rfl, (blank duty).1]
  have initialLegacy : (r.state (fence + 1)).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none := by
    rw [write]
    cases owner with
    | a1 => exact noInherited rfl noEarlierLegacy
    | a2 => exact noEarlierLegacy
  intro k lower upper
  have stableSnapshot := typedSnapshotStaysInBoundedDrain r configured (fence + 1) k issue old owner target duty
    (by omega) (fun j lo hi => draining j (by omega) (by omega))
  have stableLegacy := R9BSilent.legacyCutsStayThroughLaterEpoch r limits cfg (fence + 1) k issue old duty
    (by omega) (by
      intro j lo hi
      obtain ⟨current, seen, stamp⟩ := drainingUsesIssueEpoch r boot limits configured j issue owner target
        (draining j (by omega) (by omega))
      exact ⟨current, seen, by rw [stamp, epochs j (by omega) (by omega)]; omega⟩)
  have noSnapshot := stableSnapshot.trans initialSnapshot
  have noLegacy := stableLegacy.trans initialLegacy
  exact ⟨noSnapshot, noLegacy, R9BSilent.typedRowsRequireSnapshot r boot k issue old duty noSnapshot noLegacy⟩

#print axioms freshDrainHasNoRows

/-- A fresh duty born during either switch direction was absent from the
old typed cut, including the inherited worker cut under A1. -/
theorem lateBirthInEitherDrainHasNoOldTypedRows (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence birth last issue old : Nat}
    {owner target : Mode} (fenced : IssueFenceAt r issue old fence owner target)
    (afterFence : fence < birth)
    (duty : DutyId) (missing : NativeDutyDrain.source (timed (r.state birth)) duty.native = none)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue owner target)
    (epochs : ∀ k, fence < k → k ≤ last →
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch = old + 1) :
    ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.legacyWorkerCuts (issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.proposals (issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.dispositions (issue, old, duty.native) = none ∧
      (r.state k).native.dutyDrain.successors (issue, old, duty.native) = none := by
  have absent := absentDutySourceWasAbsent r boot duty (Nat.le_of_lt afterFence) missing
  have noEligible : NativeDutyDrain.eligible (timed (r.state fence)) issue duty.native = none := by
    cases found : NativeDutyDrain.eligible (timed (r.state fence)) issue duty.native with
    | none => rfl
    | some debt => cases absent.symm.trans (NativeDutyDrain.eligibleSource found).1
  exact freshDrainHasNoRows r boot configured fenced duty.native (fun _ => noEligible)
    (fun _ empty => absentSourceCannotSeedLegacyCut _ _ _ _ _ absent empty) draining epochs

#print axioms lateBirthInEitherDrainHasNoOldTypedRows

end Engine.V7.Contracts.Proofs.R9ADelivery
