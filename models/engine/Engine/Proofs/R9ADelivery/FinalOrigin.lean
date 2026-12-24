import Engine.Proofs.R9ADelivery.FrozenHistory
import Engine.Proofs.R9ADelivery.CoveredTypedDuty

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem otherControlKeepsFinal (s : RuleRunner.State) (owner issue old epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option OpaqueModeDrain.Mode)) (duty : NativeDuties.Duty)
    (other : issue ≠ owner) :
    (Original.afterDutyDrain s owner phase epoch action).dispositions (issue, old, duty) =
      s.native.dutyDrain.dispositions (issue, old, duty) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase <;> cases action <;> try rfl
    all_goals
      rename_i action
      cases action <;> simp [NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, other] <;>
        first | rfl | (cases ‹OpaqueModeDrain.Mode› <;> rfl)

private theorem attachedFinalFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.mode e) t) (query scope : Nat) (duty : NativeDuties.Duty)
    (noExit : ¬ Outbox.DrainExitLabel s (.mode e) query) :
    t.native.dutyDrain.dispositions (query, scope, duty) = s.native.dutyDrain.dispositions (query, scope, duty) := by
  cases step
  expose_names
  cases e <;> try rfl
  case fence =>
    cases move
    expose_names
    cases old <;> simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, active] <;>
      split <;> rfl
  case finishSwitch generation target =>
    have other : query ≠ issue := fun same =>
      noExit (Or.inr (Or.inr ⟨same.symm ▸ bound, Or.inl ⟨generation, target, rfl⟩⟩))
    exact otherControlKeepsFinal _ _ _ _ _ _ _ _ other
  case abortSwitch generation =>
    have other : query ≠ issue := fun same =>
      noExit (Or.inr (Or.inr ⟨same.symm ▸ bound, Or.inr ⟨generation, rfl⟩⟩))
    exact otherControlKeepsFinal _ _ _ _ _ _ _ _ other

private theorem nativeFinalFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.drain e) t) (query scope : Nat) (duty : NativeDuties.Duty)
    (noExit : ¬ Outbox.DrainExitLabel s (.drain e) query) :
    t.native.dutyDrain.dispositions (query, scope, duty) = s.native.dutyDrain.dispositions (query, scope, duty) := by
  cases step
  expose_names
  cases e <;> try rfl
  case fence =>
    cases move
    expose_names
    cases identified
    cases old <;> simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, active] <;>
      split <;> rfl
  case finishSwitch owner generation target =>
    cases identified
    have other : query ≠ issue := fun same =>
      noExit (Or.inl ⟨generation, target, congrArg (fun x => RuleRunner.Event.drain (.finishSwitch x generation target)) same.symm⟩)
    exact otherControlKeepsFinal _ _ _ _ _ _ _ _ other
  case abortSwitch owner generation =>
    cases identified
    have other : query ≠ issue := fun same =>
      noExit (Or.inr (Or.inl ⟨generation, congrArg (fun x => RuleRunner.Event.drain (.abortSwitch x generation)) same.symm⟩))
    exact otherControlKeepsFinal _ _ _ _ _ _ _ _ other
  case transfer =>
    cases move
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> rfl
  case cancelWorkerReservation owner attempt source successor =>
    cases move
    cases identified
    cases successor <;> cases stamp : source.nudge <;>
      simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
        NativeDutyDrain.State.seedWorkerNudge, stamp] <;> split <;> rfl

private theorem recordedFinalFrame (s : RuleRunner.State) {issue old selected scope : Nat}
    {duty which : NativeDuties.Duty} {action record : NativeDutyDrain.Disposition}
    (written : (s.native.dutyDrain.record issue old duty action).dispositions (selected, scope, which) = some record) :
    s.native.dutyDrain.dispositions (selected, scope, which) = some record ∨
      ((selected, scope, which) = (issue, old, duty) ∧ action = record ∧ record.conclusion ≠ .carry) := by
  cases kind : action.conclusion with
  | carry => exact Or.inl (by simpa only [NativeDutyDrain.State.record, kind] using written)
  | handled | cancelled =>
    by_cases same : (selected, scope, which) = (issue, old, duty)
    · have exactRow : action = record := by simpa [NativeDutyDrain.State.record, kind, put, same] using written
      subst record
      exact Or.inr ⟨same, rfl, fun eq => by rw [kind] at eq; cases eq⟩
    · exact Or.inl (by simpa [NativeDutyDrain.State.record, kind, put, same] using written)

private theorem stepTypedFinalFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (issue old : Nat) (duty : NativeDuties.Duty)
    (record : NativeDutyDrain.Disposition) (noExit : ¬ Outbox.DrainExitLabel s e issue)
    (written : t.native.dutyDrain.dispositions (issue, old, duty) = some record) :
    s.native.dutyDrain.dispositions (issue, old, duty) = some record ∨
      (e = .dutyDrain issue old duty record ∧ record.conclusion ≠ .carry ∧ s.dutyDrainMayRecord issue old duty record) := by
  cases step <;> try exact Or.inl written
  case mode =>
    expose_names
    have stable := attachedFinalFrame (.mode s move bound observes drain duties) issue old duty noExit
    exact Or.inl (stable.symm.trans written)
  case drain =>
    expose_names
    have stable := nativeFinalFrame (.drain s identified move keepsMode routed duties) issue old duty noExit
    exact Or.inl (stable.symm.trans written)
  case dutyDrain =>
    expose_names
    have saved : (s.native.dutyDrain.record i epoch duty_1 disposition).dispositions (issue, old, duty) = some record := written
    rcases recordedFinalFrame s saved with prior | ⟨same, rfl, noncarry⟩
    · exact Or.inl prior
    · obtain ⟨key, rest⟩ := Prod.mk.inj same
      obtain ⟨stamp, id⟩ := Prod.mk.inj rest
      subst issue
      subst old
      subst duty
      exact Or.inr ⟨rfl, noncarry, allowed⟩
  case gap =>
    apply Or.inl
    unfold RuleRunner.NativeState.captureGap at written
    split at written
    · exact written
    · cases ‹GapControls.Event› <;> exact written
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl written
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd at written; split at written <;> exact Or.inl written

/-- Prior to the actual switch, a final row can only come from the exact
Dispatch record action. A carry proposal is not a final row. -/
theorem typedFinalFirstWriterBeforeConclusion (r : Runner Original) (start finish issue old : Nat)
    (duty : NativeDuties.Duty) (record : NativeDutyDrain.Disposition) (ordered : start ≤ finish)
    (empty : (r.state start).native.dutyDrain.dispositions (issue, old, duty) = none)
    (noExit : ∀ k, start ≤ k → k < finish → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue)
    (found : (r.state finish).native.dutyDrain.dispositions (issue, old, duty) = some record) :
    ∃ k, start ≤ k ∧ k < finish ∧ r.event k = .dutyDrain issue old duty record ∧ record.conclusion ≠ .carry ∧
      (r.state k).dutyDrainMayRecord issue old duty record ∧ DutyFinalAt r k (issue, old, duty) record := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le ordered
  clear ordered
  induction offset with
  | zero =>
    change (r.state start).native.dutyDrain.dispositions (issue, old, duty) = some record at found
    rw [empty] at found
    cases found
  | succ offset ih =>
    let k := start + offset
    change (r.state (k + 1)).native.dutyDrain.dispositions (issue, old, duty) = some record at found
    have prev (saved : (r.state k).native.dutyDrain.dispositions (issue, old, duty) = some record) :
        ∃ j, start ≤ j ∧ j < k + 1 ∧ r.event j = .dutyDrain issue old duty record ∧ record.conclusion ≠ .carry ∧
          (r.state j).dutyDrainMayRecord issue old duty record ∧ DutyFinalAt r j (issue, old, duty) record := by
      obtain ⟨j, lower, upper, facts⟩ := ih (fun q lo hi => noExit q lo (by omega)) saved
      exact ⟨j, lower, by omega, facts⟩
    cases sender : r.senderEvent k with
    | some action =>
      rw [((r.senderMoveAt k action).mp sender).2.1] at found
      exact prev found
    | none =>
      have valid := r.valid k
      rw [sender] at valid
      have actual : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k + 1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      rcases stepTypedFinalFrame actual issue old duty record (noExit k (by omega) (by omega)) found with
        oldWrite | ⟨selected, noncarry, allowed⟩
      · exact prev oldWrite
      · exact ⟨k, by omega, by omega, selected, noncarry, allowed, allowed.2.2.2.1, found⟩

/-- The fresh old epoch had no typed final row at its fence. Any final
row observed still inside that drain names a later actual Dispatch write. -/
theorem exactA2DrainFinalHasFirstWriter (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence last issue old : Nat} {target : OpaqueModeDrain.Mode}
    (fenced : IssueFenceAt r issue old fence .a2 target) (later : fence < last)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) issue .a2 target)
    (duty : NativeDuties.Duty) (record : NativeDutyDrain.Disposition)
    (found : (r.state last).native.dutyDrain.dispositions (issue, old, duty) = some record) :
    ∃ k, fence < k ∧ k < last ∧ r.event k = .dutyDrain issue old duty record ∧ record.conclusion ≠ .carry ∧
      (r.state k).dutyDrainMayRecord issue old duty record ∧ DutyFinalAt r k (issue, old, duty) record := by
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  obtain ⟨row, foundRow, stamp⟩ := fenceReadsAlignedRow r (cfg fence) fenced
  have empty := Outbox.typedRowsBeforeOldEpoch r boot limits cfg fence issue old (by
    intro actual seen
    have same := Option.some.inj (seen.symm.trans foundRow)
    subst actual
    exact Nat.le_of_eq stamp)
  have noLegacy : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, old, duty) = none := by
    cases atFence : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, old, duty) with
    | none => rfl
    | some entry =>
      obtain ⟨actual, seen, older⟩ :=
        R9BSilent.legacyCutHasOlderModeEpoch r boot limits configured fence issue old duty entry atFence
      have same := Option.some.inj (seen.symm.trans foundRow)
      subst actual
      exact (Nat.not_lt_of_ge (Nat.le_of_eq stamp) older).elim
  have noFinal := (R9BSilent.typedRowsRequireSnapshot r boot fence issue old duty (empty duty).1 noLegacy).2.1
  have noFinalNext : (r.state (fence + 1)).native.dutyDrain.dispositions (issue, old, duty) = none := by
    rw [fenceWritesTypedCut r (cfg fence) fenced]
    exact noFinal
  exact typedFinalFirstWriterBeforeConclusion r (fence + 1) last issue old duty record (by omega) noFinalNext
    (fun k lo hi => drainingPoststateExcludesExit r (cfg k) (draining (k + 1) (by omega) (by omega))) found

#print axioms exactA2DrainFinalHasFirstWriter

#print axioms typedFinalFirstWriterBeforeConclusion

private theorem directRecordOfOpenDebtMustCarry (r : Runner Original) {m old : Nat}
    {key : EscalationKey} {duty : DutyId} {snapshot : NativeDutyDrain.Debt}
    {record : NativeDutyDrain.Disposition}
    (captured : (r.state m).native.dutyDrain.cut (timed (r.state m)) key.issue .a2 old duty.native = some snapshot)
    (sameKey : snapshot.key = key) (stillOpen : DutyOpen (r.state m) key duty)
    (unreplaced : ¬ IssueReplaced r m key)
    (can : NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) key.issue .a2 old duty.native record) :
    record.conclusion = .carry := by
  cases can with
  | carry => rfl
  | handled _ _ decided =>
    cases duty with
    | work id => obtain ⟨_, _, _, empty⟩ := stillOpen; exact (decided empty).elim
    | refusal id => obtain ⟨_, _, _, empty⟩ := stillOpen; exact (decided empty).elim
    | parent id => exact (decided stillOpen.2.2.2.1).elim
  | cancelled debt found cancelled =>
    have same := Option.some.inj (found.symm.trans captured)
    subst debt
    rcases cancelled with invalid | parent
    · rw [sameKey] at invalid
      obtain ⟨row, saved, wrong | closed | stopped⟩ := invalid
      · exact (unreplaced ⟨row, saved, Or.inr (Or.inr wrong)⟩).elim
      · exact (unreplaced ⟨row, saved, Or.inl closed⟩).elim
      · exact (unreplaced ⟨row, saved, Or.inr (Or.inl stopped)⟩).elim
    · cases duty with
      | work id => exact parent.elim
      | refusal id => exact parent.elim
      | parent id => exact (parent stillOpen.2.2.2.2).elim

/-- In the uninterrupted A2 drain of a still-open debt, neither a direct
write nor an upgrade of a proposal can write a final row. The actual
compare-and-set is the first installation of a carry. -/
theorem stillOpenFrozenDutyHasNoEarlyFinal (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {fence last old : Nat}
    {key : EscalationKey} {duty : DutyId} {snapshot : NativeDutyDrain.Debt} {target : OpaqueModeDrain.Mode}
    (fenced : IssueFenceAt r key.issue old fence .a2 target) (later : fence < last)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) key.issue .a2 target)
    (same : ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (key.issue, old, duty.native) = some snapshot)
    (sameKey : snapshot.key = key)
    (openRun : ∀ k, fence < k → k < last → DutyOpen (r.state k) key duty ∧ ¬ IssueReplaced r k key) :
    (r.state last).native.dutyDrain.dispositions (key.issue, old, duty.native) = none := by
  cases saved : (r.state last).native.dutyDrain.dispositions (key.issue, old, duty.native) with
  | none => rfl
  | some record =>
    obtain ⟨k, after, before, _, noncarry, allowed, final⟩ :=
      exactA2DrainFinalHasFirstWriter r boot configured fenced later draining duty.native record saved
    obtain ⟨stillOpen, sameRun⟩ := openRun k after before
    have captured : (r.state k).native.dutyDrain.cut (timed (r.state k)) key.issue .a2 old duty.native = some snapshot :=
      (NativeDutyDrain.State.frozenCut (R9BSilent.bootedTypedCutIsFrozen r boot k key.issue old)).trans
        (same k after (Nat.le_of_lt before))
    rcases allowed.2.2.2.2 with ⟨_, _, ⟨_, direct⟩ | ⟨prior, proposed, carry, _, resolved⟩⟩
    · exact (noncarry (directRecordOfOpenDebtMustCarry r captured sameKey stillOpen sameRun direct)).elim
    · have actualFence : DutyFenceAt r key.issue old fence := ⟨fenced.1, fenced.2.1, target, fenced.2.2⟩
      obtain ⟨m, sinceFence, beforeFinal, _, label, _, _, _⟩ :=
        carryProposalBelongsToFence r boot configured actualFence proposed
      have step := r.nativeStepAt m _ label (by intro _ h; cases h)
      obtain ⟨initial, atM, _, keyEq, _⟩ := selectedProposalUsesFrozenSource step carry
        (R9BSilent.bootedTypedCutIsFrozen r boot m key.issue old)
      have sameSnapshot := Option.some.inj (atM.symm.trans (same m sinceFence (by omega)))
      subst initial
      have proposalKey := keyEq.symm.trans sameKey
      obtain ⟨debt, shape⟩ := prior
      change shape = .carry at carry
      subst shape
      have covered : ((r.state k).native.dutyDrain.resolve (timed (r.state k)) key.issue old duty.native).isSome := by
        rw [resolved]
        rfl
      obtain ⟨installed, written, _⟩ :=
        openProposalResolvesCarry r proposalKey stillOpen sameRun final.1 proposed covered
      have sameRecord := Option.some.inj (resolved.symm.trans written)
      exact (noncarry (congrArg NativeDutyDrain.Disposition.conclusion sameRecord)).elim

#print axioms stillOpenFrozenDutyHasNoEarlyFinal

end Engine.V7.Contracts.Proofs.R9ADelivery
