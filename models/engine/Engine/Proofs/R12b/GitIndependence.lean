import Engine.Contracts
import Engine.NativeDrainControls
import Engine.Proofs.R12b.GitPolicy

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
  | discardReady => exact .discardReady _ _ (by assumption) (by assumption) (by assumption)
  | redeliverReady => contradiction
  | retainReady => exact .retainReady _ _ _ (by assumption) (by assumption)
  | recoverReady =>
    exact .recoverReady _ _ _ _ (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption)
  | retireReady => exact .retireReady _ _ _ (by assumption) (by assumption)
  | applyCarriedWorkerNudge =>
    exact .applyCarriedWorkerNudge { s with merge := other } _ _ _ (by assumption)
  | applyStop => exact .applyStop _ _ (by assumption)
  | expireQueue =>
    exact .expireQueue _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption)
  | workerClock => exact .workerClock _ _ (by assumption) (by assumption) (by assumption)
  | workerDueSource => exact .workerDueSource _ (by assumption) (by assumption)
  | replaceSilent =>
    exact .replaceSilent _ _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption)
  | drain identified move keeps routed duties =>
    cases ‹NativeDrain.Event› <;>
      exact RuleRunner.Step.drain (rules := Original) { s with merge := other } identified move keeps routed duties
  | dutyDrain => exact .dutyDrain _ _ _ _ _ (by assumption)
  | dutyInput move keeps allowed => exact .dutyInput { s with merge := other } move keeps allowed
  | discardDutyInput => exact .discardDutyInput _ _ _ (by assumption)
  | dropChildFailureDuty | gapDropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  | trainInput => exact .trainInput _ (by assumption) (by assumption)
  | duties => exact .duties _ (by assumption) (by assumption) (by assumption)
  | finalization => exact .finalization _ (by assumption) (by assumption) (by assumption)
  | releaseEndInput => exact .releaseEndInput _ _
  | eligibility verdict authorized publish payload applied mode drain =>
    exact .eligibility _ verdict authorized publish payload applied mode drain
  | openChoice =>
    exact .openChoice _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  | queueRelease => exact .queueRelease _ _ _ _ (by assumption) (by assumption) (by assumption)
  | creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  | dropFinalization => contradiction
  | retireOlder => exact .retireOlder _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)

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
      RuleRunner.Step Original before .daemon (.fleet (.send 3)) after ∧
      RuleRunner.Step (gitRules true) before .daemon (.fleet (.send 3)) after ∧
      RuleRunner.Step Original { before with merge := other } .daemon (.fleet (.send 3))
        { after with merge := other } ∧
      (∀ t, ¬ RuleRunner.Step (gitRules true) { before with merge := other } .daemon (.fleet (.send 3)) t) := by
  let merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let other : OpaqueMerge.State := { merge with base := ⟨⟨1⟩, ⟨1⟩⟩ }
  let before := RuleRunner.grantLaunchState merge 5
  let after := RuleRunner.grantLaunchState merge 6
  have good : RuleRunner.Step Original before .daemon (.fleet (.send 3)) after :=
    RuleRunner.grantLaunchStep merge 5 (by decide)
  have bad := gitPolicyAtZero true rfl good
  have different : before.merge.base.revision ≠ other.base.revision := by
    intro same
    exact Nat.noConfusion (congrArg OpaqueMerge.BaseRevision.id same)
  refine ⟨before, after, other, rfl, different, good, bad,
    RuleRunner.daemonFleetDecisionIgnoresGit good other, ?_⟩
  intro t blocked
  exact Nat.noConfusion (congrArg OpaqueMerge.BaseRevision.id (gitReadingSendRequiresZero blocked))

#print axioms configuredGitReadFork
#print axioms originalNoGitRead

end Engine.V7.Proofs.R12b
