import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

private theorem nativeIgnoresGit {s t : RuleRunner.State} {p : Part} {e : RuleRunner.Event}
    (step : RuleRunner.Step Original s p e t) (notMerge : ∀ m, e ≠ .merge m)
    (other : OpaqueMerge.State) :
    RuleRunner.Step Original { s with merge := other } p e { t with merge := other } := by
  cases step with
  | fleet move mode gap _ parent native drain =>
    exact .fleet _ move mode gap (RuleRunner.originalPermitsFleetEvent (rules := Original) rfl _ _) parent native drain
  | admission move mode gap _ parent native drain =>
    exact .admission _ move mode gap (RuleRunner.originalPermitsFleetEvent (rules := Original) rfl _ _) parent native drain
  | parent move mode gap _ native drain =>
    exact .parent _ move mode gap (RuleRunner.originalPermitsFleetEvent (rules := Original) rfl _ _) native drain
  | merge => exact (notMerge _ rfl).elim
  | mode => exact .mode _ (by assumption) (by assumption) (by assumption) (by assumption)
  | gap tracked move keeps _ native drain =>
    cases ‹TimedFleet.GapControls.Event› <;>
      exact .gap _ tracked move keeps (by first | exact Or.inl rfl | trivial) native drain
  | request => exact .request _ (by assumption) (by assumption)
  | ingress => exact .ingress _ _ (by assumption)
  | acceptReady =>
    exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption)
  | discardReady => exact .discardReady _ _ (by assumption) (by assumption)
  | applyStop => exact .applyStop _ _ (by assumption)
  | expireQueue =>
    exact .expireQueue _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption)
  | workerClock => exact .workerClock _ _ (by assumption) (by assumption) (by assumption)
  | workerDueSource => exact .workerDueSource _ (by assumption) (by assumption)
  | replaceSilent =>
    exact .replaceSilent _ _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  | drain => exact .drain _ (by assumption) (by assumption) (by assumption) (by assumption)
  | dutyInput => exact .dutyInput _ (by assumption) (by assumption)
  | trainInput => exact .trainInput _ (by assumption) (by assumption)
  | duties => exact .duties _ (by assumption) (by assumption) (by assumption)
  | finalization => exact .finalization _ (by assumption) (by assumption) (by assumption)
  | releaseEndInput => exact .releaseEndInput _ _
  | eligibility verdict authorized publish payload applied mode drain =>
    exact .eligibility _ verdict authorized publish payload applied mode drain

/-- Every non-train step, including a sender-only step, is independent of the
opaque merge observation when the original rule is selected. -/
theorem originalNoGitRead (r : Runner Original) : NoGitRead r := by
  intro n _ noMerge other
  cases tag : r.senderEvent n with
  | some action => exact r.senderStepIgnoresGit n tag other
  | none =>
    have policy : r.policy n = Original := by simp [Runner.policy]
    have step := r.valid n
    change ComposedStep (r.policy n) _ _ _ _ _ _ _ at step
    rw [policy, tag] at step
    change ComposedStep (r.policy n) _ _ _ _ _ _ _
    rw [policy, tag]
    exact ⟨nativeIgnoresGit step.1 noMerge other, step.2.1, step.2.2⟩

/-- Keep the actual configured send and its successor fixed, varying only
the protected revision exposed by the external train. -/
theorem configuredGitReadFork :
    ∃ before after : RuleRunner.State, ∃ other : OpaqueMerge.State,
      before.native.limits.isSome = true ∧ before.merge.base.revision ≠ other.base.revision ∧
      RuleRunner.Step Original before .daemon (.fleet (.send 8)) after ∧
      RuleRunner.Step { readsGitBeforeSend := true } before .daemon (.fleet (.send 8)) after ∧
      RuleRunner.Step Original { before with merge := other } .daemon (.fleet (.send 8))
        { after with merge := other } ∧
      (∀ t, ¬ RuleRunner.Step { readsGitBeforeSend := true } { before with merge := other }
        .daemon (.fleet (.send 8)) t) := by
  obtain ⟨f, t, _, _, _, send, _⟩ := TimedFleet.Audit.sentReceiptFixture
  let merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let other : OpaqueMerge.State := { merge with base := ⟨⟨1⟩, ⟨1⟩⟩ }
  let before : RuleRunner.State := {
    fleet := f, merge, mode := OpaqueModeDrain.initial .a2, native := { limits := some {} } }
  let after : RuleRunner.State := {
    before with fleet := t, native := before.native.captureFleet f (.send 8) t }
  have drain : ∀ (rules : Rules), rules.permitsDrainFleet before (.send 8) t := by
    intro rules
    apply NativeDrain.permitsBlank (.send _)
    intro i row found
    have equal := TimedFleet.writesOnlyOwnedFacts send (.core .issue) (by decide)
    exact ⟨row, (congrFun equal i).trans found, rfl, rfl⟩
  have good : RuleRunner.Step Original before .daemon (.fleet (.send 8)) after :=
    .fleet _ (.native send) (by intro i h; cases h) rfl (Or.inl rfl) (Or.inl rfl)
      ⟨trivial, trivial⟩ (drain _)
  have bad : RuleRunner.Step { readsGitBeforeSend := true } before .daemon (.fleet (.send 8)) after :=
    .fleet _ (.native send) (by intro i h; cases h) rfl (Or.inr rfl) (Or.inl rfl)
      ⟨trivial, trivial⟩ (drain _)
  have different : before.merge.base.revision ≠ other.base.revision := by
    intro same
    exact Nat.noConfusion (congrArg OpaqueMerge.BaseRevision.id same)
  refine ⟨before, after, other, rfl, different, good, bad,
    RuleRunner.daemonFleetDecisionIgnoresGit good other, ?_⟩
  intro t blocked
  cases blocked with
  | fleet _ _ _ permits _ _ _ | admission _ _ _ permits _ _ _ | parent _ _ _ permits _ _ =>
    exact permits.elim (by decide) (fun same => Nat.noConfusion (congrArg OpaqueMerge.BaseRevision.id same))

#print axioms configuredGitReadFork
#print axioms originalNoGitRead

end Engine.V7.Proofs.R12b
