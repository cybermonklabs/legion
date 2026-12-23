import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def DurableAuthor (w : World) : Prop :=
  ∀ id d, w.agents.decisions id = some d → ∃ stamp, w.daemon.architectAuthority d.key = some stamp

private theorem coreAuthor {s t : World} {p event} (step : Move s p event t)
    (old : DurableAuthor s) : DurableAuthor t := by
  cases step <;> try exact old
  case decideWork =>
    expose_names
    intro query decision written
    by_cases same : query = id
    · subst query
      have exactDecision : d = decision := Option.some.inj (by simpa [put] using written)
      subst decision
      exact ⟨d.architectAttempt, custody.2.2.2.2.1⟩
    · exact old query decision (by simpa [put, same] using written)
  case receiveRunning =>
    expose_names
    intro query decision known
    obtain ⟨stamp, installed⟩ := old query decision known
    by_cases architect : a.role = .architect
    · by_cases same : decision.key = a.key
      · exact ⟨id, by simp [architect, put, same]⟩
      · exact ⟨stamp, by simp [architect, put, same, installed]⟩
    · exact ⟨stamp, by simp [architect, installed]⟩

private theorem engineAuthor {s t : Engine.V7.State} {p event} (step : Engine.V7.Step s p event t)
    (old : DurableAuthor s.world) : DurableAuthor t.world := by
  cases step <;> first | exact old | exact coreAuthor (by assumption) old

private theorem fleetAuthor {s t : Fleet.State} {p event} (step : Fleet.Step s p event t)
    (old : DurableAuthor s.engine.world) : DurableAuthor t.engine.world := by
  cases step <;> try exact old
  case engine => exact engineAuthor (by assumption) old
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact old
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact old
      split <;> try exact old
      split <;> exact old
    case worldEvent => exact coreAuthor (by assumption) old
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact old
    | contradiction
    | exact engineAuthor (by assumption) old
    | exact coreAuthor (by assumption) old
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact old
    | contradiction
    | exact engineAuthor (by assumption) old
    | exact coreAuthor (TerminalCommit.worldMove (by assumption)) old

private theorem timedAuthor {s t : TimedFleet.State} {p event} (step : TimedFleet.Step s p event t)
    (old : DurableAuthor (NativeDrain.world s)) : DurableAuthor (NativeDrain.world t) :=
  fleetAuthor (projectsFleet step) old

private theorem observedAuthor {s t : TimedFleet.State} {event}
    (step : AdmissionControls.DispatchObservation s event t) (old : DurableAuthor (NativeDrain.world s)) :
    DurableAuthor (NativeDrain.world t) := by
  cases step <;> exact old

private theorem afterReadyAuthor {s : TimedFleet.State} {t : World} {id ticket}
    (move : Move (NativeDrain.world s) .daemon (.receiveRunning id) t)
    (old : DurableAuthor (NativeDrain.world s)) : DurableAuthor (NativeDrain.world (NativeTiming.acceptReady s id ticket t)) := by
  have next := coreAuthor move old
  unfold NativeTiming.acceptReady
  split <;> exact next

private theorem finalAuthor {flag s t f g p event}
    (step : NativeFinalization.StepWith flag s f p event t g) (old : DurableAuthor (NativeDrain.world f)) :
    DurableAuthor (NativeDrain.world g) := by
  cases step <;> try exact old
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact old
  · unfold NativeFinalization.recordFleet
    split <;> exact old

private theorem dutyAuthor {s t f g z z' p event}
    (step : NativeDuties.Step s f z p event t g z') (old : DurableAuthor (NativeDrain.world f)) :
    DurableAuthor (NativeDrain.world g) := by
  cases step <;> try exact old
  case delivery => cases ‹NativeDuties.Duty› <;> exact old
  case finalized =>
    have actual := finalAuthor (‹NativeFinalization.Step _ _ _ _ _ _›) old
    exact actual

private theorem runnerAuthor {s t : RuleRunner.State} {p event}
    (step : RuleRunner.Step Original s p event t) (old : DurableAuthor (world s)) : DurableAuthor (world t) := by
  cases step <;> try exact old
  case fleet => exact timedAuthor (Audit.originalStep (by assumption)) old
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedAuthor (by assumption) old
    | exact observedAuthor (by assumption) old
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact old | exact timedAuthor (by assumption) old | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedAuthor actual old
    · exact observedAuthor observed old
  case acceptReady => exact afterReadyAuthor (by assumption) old
  case recoverReady => exact afterReadyAuthor (by assumption) old
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact old
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact old
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact old
    | exact timedAuthor (by assumption) old
    | (cases ‹Option Nat› <;> exact old)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | exact old | exact dutyAuthor (by assumption) old
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalAuthor actual old
    · rw [same]; exact old
  case duties => exact dutyAuthor (by assumption) old
  case finalization => exact finalAuthor (by assumption) old
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedAuthor (Audit.originalStep (by assumption)) old
    · exact old
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- A stored authored decision never lacks an authority stamp. Departure
may end the old process; replacement may change the stamp but cannot erase it. -/
theorem storedDecisionHasDurableAuthority (r : Runner Original) (boot : Boots r) (n id : Nat)
    (d : AuthoredDecision) (authored : (world (r.state n)).agents.decisions id = some d) :
    ∃ stamp, (world (r.state n)).daemon.architectAuthority d.key = some stamp := by
  have always (m : Nat) : DurableAuthor (world (r.state m)) := by
    induction m with
    | zero =>
      obtain ⟨_, _, _, init⟩ := boot.1
      have initial : world (r.state 0) = {} := congrArg NativeDrain.world init
      rw [initial]
      intro _ _ invalid
      cases invalid
    | succ m ih =>
      have valid := r.valid m
      cases fork : r.senderEvent m with
      | none =>
        rw [fork] at valid
        have step : RuleRunner.Step (r.policy m) (r.state m) (r.owner m) (r.event m) (r.state (m+1)) := valid.1
        have fixed : r.policy m = Original := by simp [Runner.policy]
        rw [fixed] at step
        exact runnerAuthor step ih
      | some action => rw [((r.senderMoveAt m action).mp fork).2.1]; exact ih
  exact always n id d authored

#print axioms storedDecisionHasDurableAuthority

end Engine.V7.Contracts.Proofs.R9ARecovery
