import Engine.Proofs.R9.WakeAnswerSnapshot
import Engine.Proofs.R9BSilent.TypedConclusion
import Engine.Proofs.R9ADelivery.InitialDrain

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private inductive FinalRowsUpdate (s t : RuleRunner.State) : Prop where
  | stable (finals : t.native.dutyDrain.dispositions = s.native.dutyDrain.dispositions)
      (successors : t.native.dutyDrain.successors = s.native.dutyDrain.successors)
  | record (issue epoch : Nat) (duty : NativeDuties.Duty) (result : NativeDutyDrain.Disposition)
      (allowed : s.dutyDrainMayRecord issue epoch duty result)
      (writes : t.native.dutyDrain = s.native.dutyDrain.record issue epoch duty result)
  | conclude (issue generation : Nat) (old target installed : Mode) (stamp : Nat)
      (phase : IssueDrainPhase s issue old target)
      (era : (s.native.drain.ledger s.fleet issue).epoch = generation)
      (activeAfter : (t.native.drain.ledger t.fleet issue).phase = .active installed)
      (finals : t.native.dutyDrain.dispositions =
        (s.native.dutyDrain.conclude s.fleet issue old (generation - 1) installed stamp).dispositions)
      (successors : t.native.dutyDrain.successors =
        (s.native.dutyDrain.conclude s.fleet issue old (generation - 1) installed stamp).successors)

private theorem nativeFinalRowsUpdate {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p (.drain e) t) (config : s.native.limits = some limits) :
    FinalRowsUpdate s t := by
  cases move
  cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact .stable rfl rfl
  case fence =>
    expose_names
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, config, active, NativeDutyDrain.State.fence]
    exact .stable rfl rfl
  case finishSwitch =>
    expose_names
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, config, draining, current]
    refine .conclude _ _ _ _ _ _ draining current ?_ rfl rfl
    simp [NativeDrain.State.handoverGrants, NativeDrain.State.setControl, NativeDrain.State.ledger, put]
  case abortSwitch =>
    expose_names
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, config, draining, current]
    refine .conclude _ _ _ _ _ _ draining current ?_ rfl rfl
    simp [NativeDrain.State.handoverGrants, NativeDrain.State.setControl, NativeDrain.State.ledger, put]
  case transfer =>
    expose_names
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, config, NativeDutyDrain.State.inherit]
    exact .stable rfl rfl
  case cancelWorkerReservation =>
    expose_names
    cases successor with
    | none => exact .stable rfl rfl
    | some id =>
      cases saved : source.nudge <;> exact .stable
        (by simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, config, saved])
        (by simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, config, saved])

private theorem attachedFinalRowsUpdate {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p (.mode e) t) (config : s.native.limits = some limits) :
    FinalRowsUpdate s t := by
  have mirrored (issue) (bound : s.modeIssue = some issue) (phase : NativeDrain.mirrorsControl e = true) :=
    move.attachedControlAgreesAtPhaseEdge config bound phase
  have installed (issue) (bound : s.modeIssue = some issue) (phase : NativeDrain.mirrorsControl e = true) :=
    move.attachedControlAgreesAfterPhaseEdge config bound phase
  cases move
  cases ‹OpaqueModeDrain.Step _ _ _ _ _› <;> try exact .stable rfl rfl
  case fence =>
    expose_names
    simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, config, active,
      NativeDutyDrain.State.fence]
    exact .stable rfl rfl
  case finishSwitch =>
    expose_names
    have agrees := mirrored issue bound rfl
    simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, config, draining]
    exact .conclude _ _ _ _ _ _ (agrees.1.trans draining) agrees.2.1 (installed issue bound rfl).1 rfl rfl
  case abortSwitch =>
    expose_names
    have agrees := mirrored issue bound rfl
    simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, config, draining]
    exact .conclude _ _ _ _ _ _ (agrees.1.trans draining) agrees.2.1 (installed issue bound rfl).1 rfl rfl

private theorem finalRowsUpdate {s t : RuleRunner.State} {p e limits}
    (move : RuleRunner.Step Original s p e t) (config : s.native.limits = some limits) : FinalRowsUpdate s t := by
  cases move <;> try exact .stable rfl rfl
  case mode =>
    expose_names
    exact attachedFinalRowsUpdate (.mode s move bound observes drain duties) config
  case drain =>
    expose_names
    exact nativeFinalRowsUpdate (.drain s identified move keepsMode routed duties) config
  case dutyDrain => exact .record _ _ _ _ (by assumption) rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> exact .stable rfl rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact .stable rfl rfl
  all_goals
    first
    | (unfold RuleRunner.NativeState.captureFleet; split <;> exact .stable rfl rfl)
    | (unfold RuleRunner.NativeState.captureGap; split <;> first | exact .stable rfl rfl |
        (cases ‹GapControls.Event› <;> first | exact .stable rfl rfl |
          (unfold RuleRunner.NativeState.captureFleet; split <;> exact .stable rfl rfl)))

private theorem nativeAt {r : Runner Original} {n : Nat} (localEdge : r.senderEvent n = none) :
    RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
  have actual := r.valid n
  rw [localEdge] at actual
  simpa only [Runner.policy, ite_self] using actual.1

/-- While both cuts are in the same drain, the exact old-generation
successor is unchanged and any new final row comes from the actual
same-address typed record handler. -/
theorem drainingFinalRowHasExactWriter (r : Runner Original) {limits : Limits}
    (n issue epoch : Nat) (configured : (r.state n).native.limits = some limits) (duty : NativeDuties.Duty)
    (old target : Mode) (before : IssueDrainPhase (r.state n) issue old target)
    (after : IssueDrainPhase (r.state (n + 1)) issue old target) :
    (r.state (n + 1)).native.dutyDrain.successors (issue, epoch, duty) =
      (r.state n).native.dutyDrain.successors (issue, epoch, duty) ∧
    ((r.state (n + 1)).native.dutyDrain.dispositions (issue, epoch, duty) =
      (r.state n).native.dutyDrain.dispositions (issue, epoch, duty) ∨
      ∃ result, (r.state n).dutyDrainMayRecord issue epoch duty result ∧ result.conclusion ≠ .carry ∧
        (r.state (n + 1)).native.dutyDrain.dispositions (issue, epoch, duty) = some result) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact ⟨rfl, Or.inl rfl⟩
  | none =>
    cases finalRowsUpdate (nativeAt sender) configured with
    | stable final successor => exact ⟨congrFun successor _, Or.inl (congrFun final _)⟩
    | record owner generation selected row valid writes =>
      rw [writes]
      have sameSuccessor : ((r.state n).native.dutyDrain.record owner generation selected row).successors =
          (r.state n).native.dutyDrain.successors := by cases kind : row.conclusion <;> simp [NativeDutyDrain.State.record, kind]
      refine ⟨congrFun sameSuccessor _, ?_⟩
      by_cases key : (issue, epoch, duty) = (owner, generation, selected)
      · obtain ⟨i, rest⟩ := Prod.mk.inj key
        obtain ⟨e, d⟩ := Prod.mk.inj rest
        subst owner generation selected
        cases kind : row.conclusion with
        | carry => exact Or.inl (by simp [NativeDutyDrain.State.record, kind])
        | handled => exact Or.inr ⟨row, valid, by simp [kind], by simp [NativeDutyDrain.State.record, kind, put]⟩
        | cancelled => exact Or.inr ⟨row, valid, by simp [kind], by simp [NativeDutyDrain.State.record, kind, put]⟩
      · exact Or.inl (by cases kind : row.conclusion <;> simp [NativeDutyDrain.State.record, kind, put, key])
    | conclude owner generation source destination installed stamp _ _ active final successor =>
      by_cases same : issue = owner
      · subst owner
        unfold IssueDrainPhase at after
        cases active.symm.trans after
      · rw [final, successor]
        simp [NativeDutyDrain.State.conclude, same]

private def EmptyTypedFinal (s : RuleRunner.State) (issue epoch : Nat) (duty : NativeDuties.Duty) : Prop :=
  s.native.dutyDrain.dispositions (issue, epoch, duty) = none ∧
    s.native.dutyDrain.successors (issue, epoch, duty) = none

private theorem emptyTypedFinalOfUpdate {s t : RuleRunner.State} {issue epoch : Nat} {duty : NativeDuties.Duty}
    (update : FinalRowsUpdate s t) (previous : EmptyTypedFinal s issue epoch duty)
    (notInEra : ∀ generation old target, IssueDrainPhase s issue old target →
      (s.native.drain.ledger s.fleet issue).epoch = generation → generation - 1 ≠ epoch) :
    EmptyTypedFinal t issue epoch duty := by
  unfold EmptyTypedFinal at previous ⊢
  cases update with
  | stable finals successors => rw [finals, successors]; exact previous
  | record owner generation selected record allowed writes =>
    by_cases address : (issue, epoch, duty) = (owner, generation, selected)
    · obtain ⟨sameIssue, rest⟩ := Prod.mk.inj address
      obtain ⟨sameEpoch, sameDuty⟩ := Prod.mk.inj rest
      subst owner generation selected
      obtain ⟨_, _, stamp, _, to, phase, _⟩ := allowed
      exact (notInEra (epoch + 1) .a2 to phase stamp (by omega)).elim
    · rw [writes]
      cases kind : record.conclusion <;> simpa [NativeDutyDrain.State.record, kind, put, address] using previous
  | conclude owner generation old target installed stamp phase era _ final successor =>
    have different : ¬ (issue = owner ∧ epoch = generation - 1) := by
      rintro ⟨same, exactEpoch⟩
      subst owner
      exact notInEra generation old target phase era exactEpoch.symm
    rw [final, successor]
    simpa [NativeDutyDrain.State.conclude, different] using previous

private theorem emptyFinalBeforeFence (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n issue epoch : Nat) (duty : NativeDuties.Duty)
    (bounded : ∀ row, (world (r.state n)).dispatch.issues issue = some row → row.modeEpoch ≤ epoch) :
    EmptyTypedFinal (r.state n) issue epoch duty := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, empty⟩ := boot
    unfold EmptyTypedFinal
    rw [empty]
    exact ⟨rfl, rfl⟩
  | succ n earlier =>
    have boundedBefore (row : Issue) (known : (world (r.state n)).dispatch.issues issue = some row) :
        row.modeEpoch ≤ epoch := by
      obtain ⟨next, found, advances⟩ :=
        issueModeEpochNeverBackwards r limits config n issue row known (n + 1) (Nat.le_succ n)
      exact Nat.le_trans advances (bounded next found)
    have previous := earlier boundedBefore
    cases sender : r.senderEvent n with
    | some action => rwa [((r.senderMoveAt n action).mp sender).2.1]
    | none =>
      refine emptyTypedFinalOfUpdate (finalRowsUpdate (nativeAt sender) ((r.configurationIsImmutable n).trans config))
        previous ?_
      intro generation old target phase era previousEpoch
      obtain ⟨fence, first, order, _, stays⟩ :=
        R9ADelivery.initialDrainingCutHasExactFence r boot config n issue old target phase
      have exactGeneration := era.symm.trans (stays n order (Nat.le_refl _)).2
      obtain ⟨row, found, aligned⟩ := Outbox.drainingUsesDispatchEpoch r boot limits config n issue generation
        ⟨⟨old, target, phase⟩, era⟩
      have bound := boundedBefore row found
      omega

/-- At a real first fence of this generation, no final disposition or
successor can be inherited from another issue or an earlier generation. -/
theorem typedFinalRowsEmptyAtWakeFence (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n issue epoch : Nat) (duty : NativeDuties.Duty)
    (row : Issue) (found : (world (r.state n)).dispatch.issues issue = some row) (stamp : row.modeEpoch = epoch)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active .a2) :
    (r.state (n + 1)).native.dutyDrain.dispositions (issue, epoch, duty) = none ∧
      (r.state (n + 1)).native.dutyDrain.successors (issue, epoch, duty) = none := by
  have previous := emptyFinalBeforeFence r boot config n issue epoch duty (fun x known => by
    cases Option.some.inj (known.symm.trans found)
    omega)
  change EmptyTypedFinal (r.state (n + 1)) issue epoch duty
  cases sender : r.senderEvent n with
  | some action => rwa [((r.senderMoveAt n action).mp sender).2.1]
  | none =>
    apply emptyTypedFinalOfUpdate (finalRowsUpdate (nativeAt sender) ((r.configurationIsImmutable n).trans config))
      previous
    intro generation old target phase _
    unfold IssueDrainPhase at phase
    cases active.symm.trans phase

#print axioms typedFinalRowsEmptyAtWakeFence

#print axioms drainingFinalRowHasExactWriter

/-- At this frozen answer address, recording a final row cannot cancel the
still-current issue. A prior carry proposal does not let the record choose
another obligation or clock. -/
theorem finalWakeAnswerWriterRecordsHandling (r : Runner Original) (n epoch owed : Nat)
    (key : EscalationKey) (debt : NativeDutyDrain.Debt) (result : NativeDutyDrain.Disposition)
    (keyOfDebt : debt.key = key)
    (frozen : (r.state n).native.dutyDrain.growingCuts (key.issue, epoch) = none)
    (snapshot : (r.state n).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt)
    (current : ¬ IssueReplaced r n key)
    (exactProposal : ∀ d, (r.state n).native.dutyDrain.proposals (key.issue, epoch, .work owed) = some d →
      d = ⟨debt, .carry⟩)
    (allowed : (r.state n).dutyDrainMayRecord key.issue epoch (.work owed) result)
    (final : result.conclusion ≠ .carry) :
    result = ⟨debt, .handled⟩ ∧ (world (r.state n)).dispatch.decided owed ≠ none := by
  classical
  have notInvalidated :
      ¬ ∃ row, (world (r.state n)).dispatch.issues key.issue = some row ∧
        (key ≠ row.key key.issue ∨ row.closed = some key ∨
          ∃ stop, row.stopped = some stop ∧ stop.stopped = key) := by
    rintro ⟨row, found, moved | closed | stopped⟩
    · exact current ⟨row, found, Or.inr (Or.inr moved)⟩
    · exact current ⟨row, found, Or.inl closed⟩
    · exact current ⟨row, found, Or.inr (Or.inl stopped)⟩
  obtain ⟨_, _, _, noFinal, _, _, law⟩ := allowed
  rcases law with ⟨_, law⟩ | ⟨proposal, saved, _, notCarry, resolved⟩
  · have atFence := (NativeDutyDrain.State.frozenCut (f := timed (r.state n)) (duty := .work owed) frozen).trans snapshot
    cases law with
    | handled captured stored handled =>
      cases Option.some.inj (stored.symm.trans atFence)
      exact ⟨rfl, handled⟩
    | cancelled captured stored forbidden =>
      cases Option.some.inj (stored.symm.trans atFence)
      rcases forbidden with forbidden | impossible
      · rw [keyOfDebt] at forbidden
        exact (notInvalidated forbidden).elim
      · exact impossible.elim
    | carry => exact (final rfl).elim
  · have sameProposal := exactProposal proposal saved
    subst proposal
    unfold NativeDutyDrain.State.resolve at resolved
    simp only [noFinal, Option.orElse_none, saved, Option.bind_some] at resolved
    split at resolved
    · rename_i handled
      exact ⟨(Option.some.inj resolved).symm, handled⟩
    · split at resolved
      · rename_i cancelled
        rcases cancelled with forbidden | impossible
        · rw [keyOfDebt] at forbidden
          exact (notInvalidated forbidden).elim
        · exact impossible.elim
      · cases eligible : NativeDutyDrain.eligible (timed (r.state n)) key.issue (.work owed) with
        | none => simp [eligible] at resolved
        | some next =>
          simp only [eligible, Option.filter] at resolved
          split at resolved
          · cases Option.some.inj resolved
            exact (notCarry rfl).elim
          · cases resolved

#print axioms finalWakeAnswerWriterRecordsHandling

end Engine.V7.Contracts.Proofs.R9
