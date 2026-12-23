import Engine.Proofs.Outbox.DrainBirth

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem nativeConclusionPrestate {s t : NativeDrain.State} {f g : TimedFleet.State} {p event}
    (step : NativeDrain.Step s f p event t g) :
    match event with
    | .abortSwitch issue _ | .finishSwitch issue _ _ => ∃ old target, (s.ledger f issue).phase = .draining old target
    | _ => True := by
  cases step <;> first | exact True.intro | exact ⟨_, _, by assumption⟩

private theorem opaqueConclusionPrestate {rules : OpaqueModeDrain.Variant} {s t : OpaqueModeDrain.State} {p event}
    (step : OpaqueModeDrain.Step rules s p event t) :
    match event with
    | .abortSwitch _ | .finishSwitch _ _ => ∃ old target, s.phase = .draining old target
    | _ => True := by
  cases step <;> first | exact True.intro | exact ⟨_, _, by assumption⟩

private theorem attachedConclusionPrestate {s t : RuleRunner.State} {p event issue limits}
    (step : RuleRunner.Step Original s p (.mode event) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue)
    (mirrors : NativeDrain.mirrorsControl event = true)
    (kind : (∃ epoch target, event = .finishSwitch epoch target) ∨ ∃ epoch, event = .abortSwitch epoch) :
    ∃ old target, (s.native.drain.ledger s.fleet issue).phase = .draining old target := by
  have agree := step.attachedControlAgreesAtPhaseEdge configured attached mirrors
  have labeled : ∃ final, OpaqueModeDrain.Step Original.mode s.mode p event final := by
    cases step
    exact ⟨_, by assumption⟩
  obtain ⟨final, actual⟩ := labeled
  have phase := opaqueConclusionPrestate actual
  rcases kind with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ <;> rw [agree.1] <;> exact phase

private theorem selectedConclusionPrestate (r : Runner Original) (n issue generation : Nat) {limits : Limits}
    (configured : (r.state n).native.limits = some limits)
    (selected : Ownership.Concludes (r.state n) (r.event n) issue generation) :
    ∃ old target, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .draining old target := by
  rcases selected with ⟨_, _, label, _⟩ | ⟨_, label, _⟩ | ⟨attached, ⟨_, _, label, _⟩ | ⟨_, label, _⟩⟩
  · exact nativeConclusionPrestate (r.nativeStepAt n _ label (by intro _ h; cases h)).drainEffect
  · exact nativeConclusionPrestate (r.nativeStepAt n _ label (by intro _ h; cases h)).drainEffect
  · have step := r.nativeStepAt n _ label (by intro _ h; cases h)
    have uniform : r.policy n = Original := by simp [Runner.policy]
    rw [uniform] at step
    apply attachedConclusionPrestate step configured attached rfl
    exact Or.inl ⟨_, _, rfl⟩
  · have step := r.nativeStepAt n _ label (by intro _ h; cases h)
    have uniform : r.policy n = Original := by simp [Runner.policy]
    rw [uniform] at step
    apply attachedConclusionPrestate step configured attached rfl
    exact Or.inr ⟨_, rfl⟩

def NativeWindowAt (s : RuleRunner.State) (issue epoch : Nat) : Prop :=
  (∃ row, (world s).dispatch.issues issue = some row ∧ row.modeEpoch = epoch) ∧
  (s.native.drain.ledger (timed s) issue).phase = .active .a2 ∧
  (s.native.drain.ledger (timed s) issue).epoch = epoch

#print axioms NativeWindowAt

private theorem fenceOrSameWindow (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (m issue epoch : Nat)
    (prior : NativeWindowAt (r.state m) issue epoch) :
    NativeWindowAt (r.state (m + 1)) issue epoch ∨
      ∃ target, IssueFenceAt r issue epoch m .a2 target ∧
        ((r.state (m + 1)).native.drain.ledger (timed (r.state (m + 1))) issue).epoch = epoch + 1 := by
  obtain ⟨⟨row, known, epochRow⟩, phase, epochLedger⟩ := prior
  have config := (r.configurationIsImmutable m).trans configured
  rcases Ownership.runPhaseMove r m issue config with ordinary | ⟨_, target, fence, _, _⟩ | ⟨generation, conclude⟩
  · obtain ⟨after, found, _⟩ := R9.issueModeEpochNeverBackwards r limits configured m issue row known (m + 1) (Nat.le_succ _)
    have sameEpoch := (ordinary.1 row after known found).1.symm
    obtain ⟨samePhase, sameStamp, _⟩ := (R9.composedWindow configured (.start, 0) .a2
      (by intro _ h; cases h) phase known found sameEpoch).1
    exact Or.inl ⟨⟨after, found, sameEpoch.trans epochRow⟩, samePhase.trans phase, sameStamp.trans epochLedger⟩
  · have next := Outbox.fenceAdvancesExactEpoch r m issue target config fence row known
    rw [epochRow] at next
    exact Or.inr ⟨target, ⟨phase, epochLedger, fence⟩, next⟩
  · obtain ⟨_, _, wrongPhase⟩ := selectedConclusionPrestate r m issue generation config conclude
    cases phase.symm.trans wrongPhase

/-- A later different issue-mode stamp after an active native cut has a
real intervening fence of that native generation. A later conclusion or
unrelated issue's switch cannot serve as this fence. -/
theorem firstFenceWithStableNativePrefix (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (start last issue epoch : Nat) (later : start ≤ last)
    (prior : NativeWindowAt (r.state start) issue epoch)
    (changed : ∃ row, (world (r.state last)).dispatch.issues issue = some row ∧ row.modeEpoch ≠ epoch) :
    ∃ fence, start ≤ fence ∧ fence < last ∧
      (∀ j, start ≤ j → j ≤ fence → NativeWindowAt (r.state j) issue epoch) ∧
      ∃ target, IssueFenceAt r issue epoch fence .a2 target ∧
        ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) issue).epoch = epoch + 1 := by
  have travel (k : Nat) : (∀ j, start ≤ j → j ≤ start + k → NativeWindowAt (r.state j) issue epoch) ∨
      ∃ fence, start ≤ fence ∧ fence < start + k ∧
        (∀ j, start ≤ j → j ≤ fence → NativeWindowAt (r.state j) issue epoch) ∧
        ∃ target, IssueFenceAt r issue epoch fence .a2 target ∧
          ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) issue).epoch = epoch + 1 := by
    induction k with
    | zero =>
      refine Or.inl ?_
      intro j later earlier
      have same : j = start := by omega
      subst j
      exact prior
    | succ k ih =>
      rcases ih with same | ⟨fence, lower, upper, stable, target⟩
      · rcases fenceOrSameWindow r configured (start + k) issue epoch (same _ (by omega) (Nat.le_refl _)) with current | recorded
        · refine Or.inl ?_
          intro j later earlier
          by_cases before : j ≤ start + k
          · exact same j later before
          · have lastOne : j = start + k + 1 := by omega
            subst j
            exact current
        · exact Or.inr ⟨start+k, by omega, by omega, same, recorded⟩
      · exact Or.inr ⟨fence, lower, by omega, stable, target⟩
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  rcases travel k with same | actual
  · obtain ⟨after, found, different⟩ := changed
    obtain ⟨⟨before, known, stamp⟩, _⟩ := same (start + k) (by omega) (Nat.le_refl _)
    have same := Option.some.inj (known.symm.trans found)
    subst after
    exact (different stamp).elim
  · exact actual

theorem firstFenceAfterNativeWindow (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (start last issue epoch : Nat) (later : start ≤ last)
    (prior : NativeWindowAt (r.state start) issue epoch)
    (changed : ∃ row, (world (r.state last)).dispatch.issues issue = some row ∧ row.modeEpoch ≠ epoch) :
    ∃ fence, start ≤ fence ∧ fence < last ∧ ∃ target,
      IssueFenceAt r issue epoch fence .a2 target ∧
      ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) issue).epoch = epoch + 1 := by
  obtain ⟨fence, lower, upper, _, target⟩ :=
    firstFenceWithStableNativePrefix r configured start last issue epoch later prior changed
  exact ⟨fence, lower, upper, target⟩

#print axioms firstFenceWithStableNativePrefix
#print axioms firstFenceAfterNativeWindow

private theorem nativeFenceStartsDrainFrame {d d' : NativeDrain.State} {f g : TimedFleet.State} {p issue target owner}
    (step : NativeDrain.Step d f p (.fence issue target) d' g)
    (prior : (d.ledger f issue).phase = .active owner) : (d'.ledger g issue).phase = .draining owner target := by
  cases step
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans prior)
  subst owner
  simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]

private theorem attachedFenceStartsDrainFrame {rules : Rules} {s t : RuleRunner.State} {p issue target owner limits}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (attached : s.modeIssue = some issue) (configured : s.native.limits = some limits)
    (prior : (s.native.drain.ledger s.fleet issue).phase = .active owner) :
    (t.native.drain.ledger t.fleet issue).phase = .draining owner target := by
  have agree := step.attachedControlAgreesAtPhaseEdge configured attached rfl
  have priorMode := agree.1.symm.trans prior
  cases step
  expose_names
  have boundIssue := Option.some.inj (bound.symm.trans attached)
  subst issue
  cases move
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans priorMode)
  subst owner
  simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
    NativeDrain.State.setControl, NativeDrain.State.ledger, OpaqueModeDrain.State.fence, configured, put]

/-- The actual issue-local fence starts the old owner's drain. Both the
native and attached route update the same ledger phase. -/
theorem fenceStartsExactDrain (r : Runner Original) {limits : Limits} {issue epoch fence : Nat}
    {owner target : OpaqueModeDrain.Mode}
    (configured : (r.state fence).native.limits = some limits)
    (actual : IssueFenceAt r issue epoch fence owner target) :
    IssueDrainPhase (r.state (fence + 1)) issue owner target := by
  rcases actual.2.2 with edge | ⟨attachment, edge⟩
  · exact nativeFenceStartsDrainFrame (r.nativeStepAt fence _ edge (by intro _ h; cases h)).drainEffect actual.1
  · exact attachedFenceStartsDrainFrame (r.nativeStepAt fence _ edge (by intro _ h; cases h)) attachment configured actual.1

#print axioms fenceStartsExactDrain

end Engine.V7.Contracts.Proofs.R9ADelivery
