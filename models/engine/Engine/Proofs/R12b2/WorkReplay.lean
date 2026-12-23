import Engine.Proofs.R12b2.ClockPolicy

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet FairContinuation

inductive WorkFault where
  | duplicate | late | heartbeat | budget | activity | silence

def WorkFault.profile : WorkFault → TimedFleet.Audit.Variant
  | .duplicate => .redeliversWorkerFirstTurn
  | .late => .acceptsUnapprovedLateReport
  | .heartbeat => .restartsWorkerProgressOnHeartbeat
  | .budget => .ignoresSpentWorkerBudget
  | .activity => .restartsDeadlineOnActivity
  | .silence => .dropsSilentReplacement

def WorkFault.rules (fault : WorkFault) : Rules := { fleet := fault.profile }

/-- Only events used by the actual shared work prefix are retagged. The
fault edge itself, and the native urgency gate, are proved separately. -/
inductive CommonWorkEvent : RuleRunner.Event → Prop where
  | fleet (e : TimedFleet.Event) : CommonWorkEvent (.fleet e)
  | eligibility (v : RuleRunner.EligibilityVerdict) : CommonWorkEvent (.eligibility v)
  | ingress (e : RuleRunner.Ingress) : CommonWorkEvent (.ingress e)
  | ready (id : SessionId) : CommonWorkEvent (.acceptReady id)
  | choice (key : EscalationKey) (owed : Nat) : CommonWorkEvent (.openChoice key owed)
  | duties (e : NativeDuties.Event) : CommonWorkEvent (.duties e)
  | dutyInput (duty : NativeDuties.Duty) (id : SessionId) : CommonWorkEvent (.dutyInput duty id)
  | due (attempt : SessionId) (since : Nat) : CommonWorkEvent (.workerClock (.due attempt since))
  | retain (owed : Nat) (record : NativeTiming.RetentionRecord) : CommonWorkEvent (.workerClock (.retain owed record))
  | source (e : WorkerDueSource.Event) : CommonWorkEvent (.workerDueSource e)

private theorem normalRetag (fault : WorkFault) (s : RuleRunner.NativeState)
    (normal : Original.allowsNormal s) : fault.rules.allowsNormal s := by
  cases waiting : s.pendingInput with
  | none => simp [RuleRunner.Rules.allowsNormal, waiting]
  | some input => cases input <;> cases fault <;>
      simp [RuleRunner.Rules.allowsNormal, waiting] at normal

set_option linter.unusedSimpArgs false in
private theorem nativeFleetRetag (fault : WorkFault) {s : RuleRunner.State} {e : TimedFleet.Event} {t}
    (original : Original.permitsNativeFleet s e t) : fault.rules.permitsNativeFleet s e t := by
  cases cfg : s.native.limits with
  | none => cases fault <;> simp [RuleRunner.Rules.permitsNativeFleet, WorkFault.rules, WorkFault.profile, cfg]
  | some _ =>
    simp only [RuleRunner.Rules.permitsNativeFleet, cfg] at original ⊢
    refine ⟨normalRetag fault s.native original.1, ?_⟩
    have action := original.2
    cases fault <;> cases e <;> try
      (simp [WorkFault.rules, WorkFault.profile, Original, RuleRunner.Rules.permitsCompetingStart,
        RuleRunner.Rules.permitsEpoch, RuleRunner.Rules.authorizesStartAction,
        RuleRunner.Rules.permitsReleaseBegin] at action ⊢ <;> exact action)
    all_goals
      rename_i base
      cases base <;> try exact action
      all_goals
        rename_i engine
        cases engine <;> try exact action
        all_goals
          rename_i native
          cases native <;> try exact action
          all_goals simpa [WorkFault.rules, WorkFault.profile, Original] using action

private theorem sharedWorkStep (fault : WorkFault) {s t : RuleRunner.State} {part event}
    (common : CommonWorkEvent event) (edge : RuleRunner.Step Original s part event t) :
    RuleRunner.Step fault.rules s part event t := by
  cases common with
  | fleet label =>
    cases edge with
    | fleet actual mode gap allowed parent native drain =>
      exact .fleet _ (.native (Audit.originalStep actual)) mode gap allowed parent (nativeFleetRetag fault native) drain
    | admission actual mode gap allowed parent native drain =>
      exact .admission _ actual mode gap allowed parent (nativeFleetRetag fault native) drain
    | parent actual mode gap allowed native drain =>
      exact .parent _ actual mode gap allowed (nativeFleetRetag fault native) drain
    | dropChildFailureDuty =>
      cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  | eligibility verdict =>
    cases edge
    expose_names
    have still : (¬ fault.rules.losesVerdict verdict ∧ next = intended) ∨
        (fault.rules.losesVerdict verdict ∧ next = s.fleet) := by
      cases fault <;> simpa [RuleRunner.Rules.losesVerdict, WorkFault.rules, WorkFault.profile, Original] using applied
    exact .eligibility s verdict authorized (.native (Audit.originalStep publish)) payload still keepsMode drain
  | ingress input =>
    cases edge
    exact .ingress _ _ (by assumption)
  | ready id =>
    cases edge
    expose_names
    have allowed : fault.rules.authorizesReady s ticket := by
      cases fault <;> simpa [RuleRunner.Rules.authorizesReady, RuleRunner.Rules.authorizesStartAction,
        RuleRunner.Rules.permitsEpoch, WorkFault.rules, WorkFault.profile, Original] using current
    exact .acceptReady s id ticket next buffered pending sent allowed timely receives keepsMode drain
  | choice key owed =>
    cases edge
    exact .openChoice _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  | duties e =>
    cases edge with
    | duties internal move keepsMode => exact .duties _ internal move keepsMode
    | creditWrongDelivery =>
      simp [RuleRunner.Rules.creditsWrongDelivery] at *
    | dropFinalization =>
      cases ‹Original.fleet = .dropsFinalizationRecord›
  | dutyInput duty id =>
    cases edge with
    | dutyInput move keepsMode allowed => cases fault <;> exact .dutyInput _ move keepsMode allowed
  | due attempt since =>
    cases edge with
    | workerClock limits configured actual keepsMode _ =>
      cases fault <;> exact .workerClock _ limits configured actual keepsMode
  | retain owed record =>
    cases edge with
    | workerClock limits configured actual keepsMode _ =>
      cases fault <;> exact .workerClock _ limits configured actual keepsMode
  | source e =>
    cases edge with
    | workerDueSource actual keepsMode => exact .workerDueSource _ actual keepsMode

private theorem commonWorkUrgency (fault : WorkFault) {s : RuleRunner.State} {event}
    (common : CommonWorkEvent event) (original : RuleRunner.NativeUrgency.permits Original s event) :
    RuleRunner.NativeUrgency.permits fault.rules s event := by
  change s.native.limits = none ∨ Original.allowsNormal s.native ∨
    (∃ input, s.native.pendingInput = some input ∧ RuleRunner.NativeUrgency.handles input event) at original
  have later : s.native.limits = none ∨ fault.rules.allowsNormal s.native ∨
      (∃ input, s.native.pendingInput = some input ∧ RuleRunner.NativeUrgency.handles input event) := by
    rcases original with absent | normal | input
    · exact Or.inl absent
    · exact Or.inr (Or.inl (normalRetag fault s.native normal))
    · exact Or.inr (Or.inr input)
  cases common <;> cases fault <;> exact later

/-- The shared original edges remain real steps under either Row 22 fault.
No step is introduced by profile relabeling alone. -/
def replaySharedWorkPrefix {cut : Nat} (fault : WorkFault) (base : Prefix Original cut)
    (native : ∀ n < cut, base.senderEvent n = none)
    (common : ∀ n < cut, CommonWorkEvent (base.event n)) : Prefix fault.rules cut where
  state := base.state
  sender := base.sender
  owner := base.owner
  event := base.event
  senderEvent := base.senderEvent
  valid n early := by
    have step := base.valid n early
    rw [native n early] at step ⊢
    exact ⟨sharedWorkStep fault (common n early) step.1, step.2.1,
      commonWorkUrgency fault (common n early) step.2.2⟩

#print axioms replaySharedWorkPrefix

end Engine.V7.Proofs.R12b2
