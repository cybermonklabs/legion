import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeLabel (issue : IssueId) : TimedFleet.Event :=
  .base (.engine (.engine (.wakePersonWait issue)))

private def RetainsRegistration (s t : World) (issue ask : Nat) (wakes : Prop) : Prop :=
  s.daemon.personWaits issue = some ask →
    (s.dispatch.personAnswers ask = none ∨ ¬ wakes) → t.daemon.personWaits issue = some ask

private theorem unchangedRegistration {s t : World} {issue ask : Nat} {wakes : Prop}
    (same : t.daemon.personWaits issue = s.daemon.personWaits issue) : RetainsRegistration s t issue ask wakes :=
  fun registered _ => same.trans registered

private theorem routesRegistration {s t : World} {issue ask : Nat} {a b : Prop}
    (route : a → b) (frame : RetainsRegistration s t issue ask a) : RetainsRegistration s t issue ask b :=
  fun waiting stable => frame waiting (stable.imp id (fun excluded possible => excluded (route possible)))

private theorem moveRetainsRegistration {s t : World} {p e} (step : Move s p e t) (issue ask : Nat) :
    RetainsRegistration s t issue ask (e = .wakePersonWait issue) := by
  intro registered stable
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
      rcases stable with unanswered | notWake
      · rw [unanswered] at answered
        cases answered
      · exact (notWake rfl).elim
    · simpa only [put, ite_eq_right same] using registered

private theorem worldWakeProjects {e : V7.Action} {issue : Nat}
    (wake : e.worldEvent = .wakePersonWait issue) : e = .engine (.wakePersonWait issue) := by
  cases e <;> cases wake <;> rfl

private theorem fleetRetainsRegistration {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) (issue ask : Nat) :
    RetainsRegistration s.engine.world t.engine.world issue ask (e = .engine (.engine (.wakePersonWait issue))) := by
  cases step <;> try exact unchangedRegistration rfl
  case engine =>
    exact routesRegistration (fun wake => congrArg Fleet.Action.engine (worldWakeProjects wake))
      (moveRetainsRegistration (V7.projectsWorldStep (by assumption)) issue ask)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
      | exact unchangedRegistration rfl
      | contradiction
      | (expose_names; cases duty <;> cases commit <;> exact unchangedRegistration rfl)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
      | exact unchangedRegistration rfl
      | contradiction
      | (cases ‹TerminalCommit _ _ _› <;> exact unchangedRegistration rfl)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact unchangedRegistration rfl | contradiction | skip
    case answer =>
      expose_names
      unfold Admission.State.answer
      split <;> try exact unchangedRegistration rfl
      split <;> try exact unchangedRegistration rfl
      split <;> exact unchangedRegistration rfl

private theorem timedRetainsRegistration {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (issue ask : Nat) : RetainsRegistration (NativeDuties.world s) (NativeDuties.world t) issue ask
      (e = wakeLabel issue) := by
  apply routesRegistration (frame := fleetRetainsRegistration (TimedFleet.projectsFleet step) issue ask)
  intro wake
  cases e <;> cases wake <;> rfl

private theorem observedRetainsRegistration {s t : TimedFleet.State} {e wakes}
    (step : AdmissionControls.DispatchObservation s e t) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world s) (NativeDuties.world t) issue ask wakes := by
  cases step <;> exact unchangedRegistration rfl

private theorem finalizedRetainsRegistration {rules} {s t : NativeFinalization.State} {f next p e wakes}
    (step : NativeFinalization.StepWith rules s f p e t next) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world f) (NativeDuties.world next) issue ask wakes := by
  cases step <;> try exact unchangedRegistration rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchangedRegistration rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchangedRegistration rfl

private theorem dutyRetainsRegistration {s t : NativeDuties.State} {f next zi zt p e wakes}
    (move : NativeDuties.Step s f zi p e t next zt) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world f) (NativeDuties.world next) issue ask wakes := by
  cases move <;> try exact unchangedRegistration rfl
  case delivery => expose_names; cases duty <;> exact unchangedRegistration rfl
  case finalized =>
    expose_names
    exact finalizedRetainsRegistration (wakes := wakes) recorded issue ask

private theorem ordinaryRegistrationRoute {s t : TimedFleet.State} {p e}
    (step : TimedFleet.Step s p e t) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world s) (NativeDuties.world t) issue ask
      (timedEvent (.fleet e) = some (wakeLabel issue)) :=
  routesRegistration (congrArg (fun event => timedEvent (.fleet event))) (timedRetainsRegistration step issue ask)

private theorem gapRegistrationRoute {s t : TimedFleet.State} {p e}
    (step : TimedFleet.Step s p e t) (issue ask : Nat) :
    RetainsRegistration (NativeDuties.world s) (NativeDuties.world t) issue ask
      (timedEvent (.gap (.fleet e)) = some (wakeLabel issue)) :=
  routesRegistration (congrArg (fun event => timedEvent (.gap (.fleet event)))) (timedRetainsRegistration step issue ask)

private theorem nativeRetainsRegistration {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (issue ask : Nat) :
    RetainsRegistration (world s) (world t) issue ask (timedEvent e = some (wakeLabel issue)) := by
  cases step <;> try exact unchangedRegistration rfl
  case fleet =>
    exact ordinaryRegistrationRoute (Audit.originalStep (by assumption)) issue ask
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact ordinaryRegistrationRoute (by assumption) issue ask
      | exact observedRetainsRegistration (by assumption) issue ask
      | (expose_names; cases mutant)
  case gap =>
    expose_names
    cases move with
    | native actual _ _ => exact gapRegistrationRoute actual issue ask
    | retire i id t online older actual =>
      exact routesRegistration (b := timedEvent (.gap (.endObsolete id)) = some (wakeLabel issue))
        (by intro impossible; cases impossible) (timedRetainsRegistration actual issue ask)
    | _ => exact unchangedRegistration rfl
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact ordinaryRegistrationRoute actual issue ask
    · exact observedRetainsRegistration observed issue ask
  case workerClock => expose_names; cases move <;> exact unchangedRegistration rfl
  case workerDueSource => expose_names; cases move <;> exact unchangedRegistration rfl
  case drain =>
    expose_names
    cases move <;> first | exact unchangedRegistration rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact unchangedRegistration rfl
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
    · exact routesRegistration (by intro impossible; cases impossible) (timedRetainsRegistration (Audit.originalStep publish) issue ask)
    · exact unchangedRegistration rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- Only the actual wake of this issue can clear its accepted registration;
preparing another ask neither clears nor replaces it. -/
theorem registrationStaysWithoutWake (r : Runner Original) (n issue ask : Nat)
    (registered : (world (r.state n)).daemon.personWaits issue = some ask)
    (noWake : ¬ Seen r n (wakeLabel issue)) :
    (world (r.state (n + 1))).daemon.personWaits issue = some ask := by
  cases sender : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact nativeRetainsRegistration step issue ask registered (Or.inr noWake)
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact registered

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
    exact nativeRetainsRegistration move issue ask registered (Or.inl unanswered)
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact registered

#print axioms unansweredRegistrationStays
#print axioms registrationStaysWithoutWake

end Engine.V7.Contracts.Proofs.R9
