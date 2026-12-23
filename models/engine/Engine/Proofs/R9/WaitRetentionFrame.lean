import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def RetainsRegistration (s t : World) (issue ask : Nat) : Prop :=
  s.daemon.personWaits issue = some ask → s.dispatch.personAnswers ask = none →
    t.daemon.personWaits issue = some ask

private theorem unchangedRegistration {s t : World} {issue ask : Nat}
    (same : t.daemon.personWaits issue = s.daemon.personWaits issue) : RetainsRegistration s t issue ask :=
  fun registered _ => same.trans registered

private theorem moveRetainsRegistration {s t : World} {p e} (step : Move s p e t) (issue ask : Nat) :
    RetainsRegistration s t issue ask := by
  intro registered unanswered
  cases step <;> try exact registered
  case acceptPersonWait i id sent unregistered =>
    by_cases same : issue = i
    · subst i
      rw [unregistered] at registered
      cases registered
    · simpa only [put, ite_eq_right same] using registered
  case wakePersonWait i id waiting answered =>
    by_cases same : issue = i
    · subst i
      have exactAsk := Option.some.inj (waiting.symm.trans registered)
      subst ask
      rw [unanswered] at answered
      cases answered
    · simpa only [put, ite_eq_right same] using registered

private theorem fleetRetainsRegistration {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) (issue ask : Nat) :
    RetainsRegistration s.engine.world t.engine.world issue ask := by
  cases step <;> try exact unchangedRegistration rfl
  case engine => exact moveRetainsRegistration (V7.projectsWorldStep (by assumption)) issue ask
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
      | exact unchangedRegistration rfl
      | contradiction
      | exact moveRetainsRegistration (by assumption) issue ask
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
      | exact unchangedRegistration rfl
      | contradiction
      | exact moveRetainsRegistration (TerminalCommit.worldMove (by assumption)) issue ask
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact unchangedRegistration rfl | contradiction | skip
    case answer =>
      expose_names
      unfold Admission.State.answer
      split <;> try exact unchangedRegistration rfl
      split <;> try exact unchangedRegistration rfl
      split <;> exact unchangedRegistration rfl

private theorem timedRetainsRegistration {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (issue ask : Nat) : RetainsRegistration (NativeDuties.world s) (NativeDuties.world t) issue ask :=
  fleetRetainsRegistration (TimedFleet.projectsFleet step) issue ask

private theorem observedRetainsRegistration {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world s) (NativeDuties.world t) issue ask := by
  cases step <;> exact unchangedRegistration rfl

private theorem finalizedRetainsRegistration {rules} {s t : NativeFinalization.State} {f next p e}
    (step : NativeFinalization.StepWith rules s f p e t next) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world f) (NativeDuties.world next) issue ask := by
  cases step <;> try exact unchangedRegistration rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchangedRegistration rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchangedRegistration rfl

private theorem dutyRetainsRegistration {s t : NativeDuties.State} {f next zi zt p e}
    (move : NativeDuties.Step s f zi p e t next zt) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world f) (NativeDuties.world next) issue ask := by
  cases move <;> try exact unchangedRegistration rfl
  case delivery => expose_names; cases duty <;> exact unchangedRegistration rfl
  case finalized =>
    expose_names
    have frame := finalizedRetainsRegistration recorded issue ask
    exact frame

private theorem nativeRetainsRegistration {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (issue ask : Nat) : RetainsRegistration (world s) (world t) issue ask := by
  cases step <;> try exact unchangedRegistration rfl
  case fleet => exact timedRetainsRegistration (Audit.originalStep (by assumption)) issue ask
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedRetainsRegistration (by assumption) issue ask
      | exact observedRetainsRegistration (by assumption) issue ask
      | (expose_names; cases mutant)
  case gap =>
    expose_names
    cases move <;> first | exact unchangedRegistration rfl | exact timedRetainsRegistration (by assumption) issue ask
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedRetainsRegistration actual issue ask
    · exact observedRetainsRegistration observed issue ask
  case workerClock => expose_names; cases move <;> exact unchangedRegistration rfl
  case workerDueSource => expose_names; cases move <;> exact unchangedRegistration rfl
  case drain => expose_names; cases move <;> first | exact unchangedRegistration rfl | contradiction
  case acceptReady | recoverReady =>
    expose_names
    cases receives
    intro registered _
    change (NativeDuties.world (NativeTiming.acceptReady s.fleet _ _ _)).daemon.personWaits issue = some ask
    unfold NativeDuties.world NativeTiming.acceptReady
    split <;> exact registered
  case dutyInput =>
    expose_names
    cases move <;> first | exact unchangedRegistration rfl | exact dutyRetainsRegistration (by assumption) issue ask
  case trainInput =>
    expose_names
    cases move <;> first | exact unchangedRegistration rfl | exact finalizedRetainsRegistration (by assumption) issue ask
  case duties => exact dutyRetainsRegistration (by assumption) issue ask
  case finalization => exact finalizedRetainsRegistration (by assumption) issue ask
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRetainsRegistration (Audit.originalStep publish) issue ask
    · exact unchangedRegistration rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- The exact recorded registration survives a step while unanswered.
A mode fence, daemon reboot, or architect departure does not clear it. -/
theorem unansweredRegistrationStays (r : Runner Original) (n issue ask : Nat)
    (registered : (world (r.state n)).daemon.personWaits issue = some ask)
    (unanswered : (world (r.state n)).dispatch.personAnswers ask = none) :
    (world (r.state (n + 1))).daemon.personWaits issue = some ask := by
  cases sender : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact nativeRetainsRegistration move issue ask registered unanswered
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact registered

#print axioms unansweredRegistrationStays

end Engine.V7.Contracts.Proofs.R9
