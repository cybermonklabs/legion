import Engine.Proofs.R9ADelivery.DrainOrigin
import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.R9.TerminalLifetime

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
  · have exactFence : IssueFenceAt r issue epoch m .a2 target := ⟨phase, epochLedger, fence⟩
    exact Or.inr ⟨target, exactFence, (fenceStartsAndAdvances r config exactFence).2⟩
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

/-- The actual issue-local fence starts the old owner's drain. Both the
native and attached route update the same ledger phase. -/
theorem fenceStartsExactDrain (r : Runner Original) {limits : Limits} {issue epoch fence : Nat}
    {owner target : OpaqueModeDrain.Mode}
    (configured : (r.state fence).native.limits = some limits)
    (actual : IssueFenceAt r issue epoch fence owner target) :
    IssueDrainPhase (r.state (fence + 1)) issue owner target :=
  (fenceStartsAndAdvances r configured actual).1

#print axioms fenceStartsExactDrain

/-- A native generation stays authoritative through every cut before
its first fence, provided the issue run itself is not replaced. -/
theorem nativeOwnerThroughFenceFreeInterval (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (start finish : Nat) (key : EscalationKey)
    (ordered : start ≤ finish)
    (owned : RuleRunner.nativeDeciderOwns (r.state start).native.drain (timed (r.state start)) key)
    (current : ∀ j, start ≤ j → j ≤ finish → (timed (r.state j)).current key)
    (noFence : ∀ j, start ≤ j → j < finish → ∀ target,
      ¬ IssueFenceAt r key.issue ((r.state start).native.drain.ledger (timed (r.state start)) key.issue).epoch j .a2 target) :
    RuleRunner.nativeDeciderOwns (r.state finish).native.drain (timed (r.state finish)) key ∧
      ((r.state finish).native.drain.ledger (timed (r.state finish)) key.issue).epoch =
        ((r.state start).native.drain.ledger (timed (r.state start)) key.issue).epoch := by
  have initial := owned
  obtain ⟨first, stored, _, _, phase, epoch⟩ := initial
  have window : NativeWindowAt (r.state start) key.issue first.modeEpoch := ⟨⟨first, stored, rfl⟩, phase, epoch⟩
  have rowEpoch (j : Nat) (lower : start ≤ j) (upper : j ≤ finish) (row : Issue)
      (found : (world (r.state j)).dispatch.issues key.issue = some row) : row.modeEpoch = first.modeEpoch := by
    apply Classical.byContradiction
    intro changed
    obtain ⟨fence, after, before, target, exactFence, _⟩ :=
      firstFenceAfterNativeWindow r configured start j key.issue first.modeEpoch lower window ⟨row, found, changed⟩
    exact noFence fence after (Nat.lt_of_lt_of_le before upper) target (epoch.symm ▸ exactFence)
  have covers (k : Nat) (bound : start + k ≤ finish) :
      RuleRunner.nativeDeciderOwns (r.state (start + k)).native.drain (timed (r.state (start + k))) key := by
    induction k with
    | zero => exact owned
    | succ k ih =>
      obtain ⟨prior, priorAt, _, native, active, aligned⟩ := ih (by omega)
      obtain ⟨row, rowAt, same, _⟩ := current (start + k + 1) (by omega) bound
      have sameEpoch := (rowEpoch _ (by omega) bound row rowAt).trans
        (rowEpoch _ (by omega) (by omega) prior priorAt).symm
      obtain ⟨keeps, mode⟩ := R9.composedWindow configured (.start, 0) .a2
        (by intro _ h; cases h) active priorAt rowAt sameEpoch
      have nativeRow : row.stepless = true := by
        unfold NativeDrain.issueMode at mode
        rw [native] at mode
        split at mode
        · assumption
        · cases mode
      exact ⟨row, rowAt, same, nativeRow, keeps.1.trans active, keeps.2.1.trans (aligned.trans sameEpoch.symm)⟩
  obtain ⟨k, same⟩ := Nat.exists_eq_add_of_le ordered
  have ownerAtFinish : RuleRunner.nativeDeciderOwns (r.state finish).native.drain (timed (r.state finish)) key := by
    rw [same]
    exact covers k (by omega)
  refine ⟨ownerAtFinish, ?_⟩
  obtain ⟨atFinish, lookup, _, _, _, lastEpoch⟩ := ownerAtFinish
  exact lastEpoch.trans ((rowEpoch finish ordered (Nat.le_refl _) atFinish lookup).trans epoch.symm)

#print axioms nativeOwnerThroughFenceFreeInterval

end Engine.V7.Contracts.Proofs.R9ADelivery
