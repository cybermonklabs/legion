import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

def gitRules (reads : Bool) : Rules := { readsGitBeforeSend := reads }

private theorem swapGitRule {s t : RuleRunner.State} {p : Part} {e : RuleRunner.Event} {a b : Bool}
    (allow : ∀ label, (gitRules a).permitsFleetEvent s label → (gitRules b).permitsFleetEvent s label)
    (move : RuleRunner.Step (gitRules a) s p e t) : RuleRunner.Step (gitRules b) s p e t := by
  cases move with
  | fleet step mode gap permits parent native drain =>
    exact .fleet _ step mode gap (allow _ permits) parent native drain
  | admission step mode gap permits parent native drain =>
    exact .admission _ step mode gap (allow _ permits) parent native drain
  | parent step mode gap permits native drain =>
    exact .parent _ step mode gap (allow _ permits) native drain
  | merge => exact .merge _ (by assumption)
  | mode => exact .mode _ (by assumption) (by assumption) (by assumption) (by assumption)
  | gap tracked move keeps _ native drain =>
    cases ‹GapControls.Event› <;>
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
  | applyCarriedWorkerNudge => exact .applyCarriedWorkerNudge _ _ _ _ (by assumption)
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
      exact RuleRunner.Step.drain (rules := gitRules b) s identified move keeps routed duties
  | dutyDrain => exact .dutyDrain _ _ _ _ _ (by assumption)
  | dutyInput move keeps allowed => exact .dutyInput _ move keeps allowed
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
    simp [RuleRunner.Rules.creditsWrongDelivery, gitRules] at fault
  | dropFinalization => contradiction
  | retireOlder => exact .retireOlder _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)

/-- The original admits every edge of the Git-reading runner. -/
theorem gitPolicySubset {reads : Bool} {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step (gitRules reads) s p e t) : RuleRunner.Step Original s p e t :=
  swapGitRule (b := false) (fun e _ => RuleRunner.originalPermitsFleetEvent rfl s e) move

/-- Both policies execute the exact same edge at the revision used in the
common prefix. The alternative revision need not admit that edge. -/
theorem gitPolicyAtZero (reads : Bool) {s t : RuleRunner.State} {p e}
    (revision : s.merge.base.revision = ⟨0⟩) (move : RuleRunner.Step Original s p e t) :
    RuleRunner.Step (gitRules reads) s p e t :=
  swapGitRule (a := false) (fun label _ => by cases label <;> first | exact Or.inr revision | trivial) move

theorem gitReadingSendRequiresZero {s t : RuleRunner.State} {id : SessionId}
    (move : RuleRunner.Step (gitRules true) s .daemon (.fleet (.send id)) t) :
    s.merge.base.revision = ⟨0⟩ := by
  cases move with
  | fleet _ _ _ allows _ _ _ | admission _ _ _ allows _ _ _ | parent _ _ _ allows _ _ =>
    exact allows.resolve_left (by decide)

#print axioms gitPolicySubset
#print axioms gitPolicyAtZero
#print axioms gitReadingSendRequiresZero

end Engine.V7.Proofs.R12b
