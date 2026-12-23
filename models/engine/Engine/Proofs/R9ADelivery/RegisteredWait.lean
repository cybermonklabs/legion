import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def AuthoredAsks (w : World) : Prop :=
  ∀ id ask, w.dispatch.personAsks id = some ask → w.agents.personAskIntents id = some ask

private theorem coreAsks {s t : World} {p e} (move : Move s p e t) (prior : AuthoredAsks s) :
    AuthoredAsks t := by
  cases move <;> try exact prior
  case authorAsk =>
    expose_names
    intro j payload found
    have before := prior j payload found
    by_cases same : j = id
    · subst j
      cases fresh.symm.trans before
    · simpa [put, same] using before
  case commitAsk =>
    expose_names
    intro j payload found
    by_cases same : j = id
    · subst j
      have equal : ask = payload := Option.some.inj (by simpa [put] using found)
      subst payload
      exact authored
    · exact prior j payload (by simpa [put, same] using found)

private theorem engineAsks {s t : Engine.V7.State} {p e} (move : Engine.V7.Step s p e t)
    (prior : AuthoredAsks s.world) : AuthoredAsks t.world := by
  cases move <;> first | exact prior | exact coreAsks (by assumption) prior

private theorem fleetAsks {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (prior : AuthoredAsks s.engine.world) : AuthoredAsks t.engine.world := by
  cases move <;> try exact prior
  case engine => exact engineAsks (by assumption) prior
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact prior
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact prior
      split <;> try exact prior
      split <;> exact prior
    case worldEvent => exact coreAsks (by assumption) prior
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact prior | contradiction | exact engineAsks (by assumption) prior |
      exact coreAsks (by assumption) prior
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact prior | contradiction | exact engineAsks (by assumption) prior |
      exact coreAsks (TerminalCommit.worldMove (by assumption)) prior

private theorem timedAsks {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (prior : AuthoredAsks (NativeDrain.world s)) : AuthoredAsks (NativeDrain.world t) :=
  fleetAsks (TimedFleet.projectsFleet move) prior

private theorem terminalEvidenceAsks {s t : NativeFinalization.State} {f g p e flag}
    (move : NativeFinalization.StepWith flag s f p e t g)
    (prior : AuthoredAsks (NativeDrain.world f)) : AuthoredAsks (NativeDrain.world g) := by
  cases move <;> try exact prior
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact prior
  case record => unfold NativeFinalization.recordFleet; split <;> exact prior

private theorem nativeDutyAsks {s t : NativeDuties.State} {f g z z' p e}
    (move : NativeDuties.Step s f z p e t g z')
    (prior : AuthoredAsks (NativeDrain.world f)) : AuthoredAsks (NativeDrain.world g) := by
  cases move <;> try exact prior
  case delivery => cases ‹NativeDuties.Duty› <;> exact prior
  case finalized =>
    expose_names
    have frame := terminalEvidenceAsks recorded prior
    exact frame

private theorem observedAsks {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t)
    (prior : AuthoredAsks (NativeDrain.world s)) : AuthoredAsks (NativeDrain.world t) := by
  cases move <;> exact prior

private theorem composedAsks {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (prior : AuthoredAsks (world s)) : AuthoredAsks (world t) := by
  cases move <;> try exact prior
  case fleet => exact timedAsks (Audit.originalStep (by assumption)) prior
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedAsks (by assumption) prior
    | exact observedAsks (by assumption) prior
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact prior | exact timedAsks (by assumption) prior | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedAsks actual prior
    · exact observedAsks observed prior
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold world NativeTiming.acceptReady
    split <;> exact prior
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold world NativeTiming.acceptReady
    split <;> exact prior
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact prior
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact prior
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try first | exact prior | exact timedAsks (by assumption) prior
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact prior
  case dutyInput => cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
    first | exact prior | exact nativeDutyAsks (by assumption) prior
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, same⟩
    · exact terminalEvidenceAsks accepted prior
    · rw [show world _ = NativeDrain.world s.fleet from congrArg NativeDrain.world same]
      exact prior
  case duties => exact nativeDutyAsks (by assumption) prior
  case finalization => exact terminalEvidenceAsks (by assumption) prior
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedAsks (Audit.originalStep (by assumption)) prior
    · exact prior
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem authoredAsksPersist (r : Runner Original) (boot : Boots r) (n : Nat) : AuthoredAsks (world (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, stored⟩ := boot.1
    intro id ask found
    change (r.state 0).fleet.fleet.engine.world.dispatch.personAsks id = some ask at found
    rw [stored] at found
    cases found
  | succ n prior =>
    have valid := r.valid n
    cases sender : r.senderEvent n with
    | none =>
      rw [sender] at valid
      exact composedAsks (by simpa only [Runner.policy, ite_self] using valid.1) prior
    | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact prior

/-- The hold that blocks release or retry identifies the durably accepted,
unanswered ask even when a different declaration is now present. -/
theorem openPersonWaitHasRegisteredAsk (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (waiting : (world (r.state n)).openPersonWait key) :
    ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none := by
  obtain ⟨id, ask, registration, committed, same, unanswered⟩ := waiting
  exact ⟨id, ⟨ask, committed, same, authoredAsksPersist r boot n id ask committed, registration, current⟩, unanswered⟩

/-- On the exact current native run and admitted slot, a vacant architect
seat owes a retry unless an accepted unanswered registration holds it. -/
theorem vacantNativeIssueOwesOrWaits (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (native : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (vacant : ¬ LiveOrReplacing (world (r.state n)) key) :
    ArchitectOwed (r.state n) key ∨
      ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none := by
  by_cases waiting : (world (r.state n)).openPersonWait key
  · exact Or.inr (openPersonWaitHasRegisteredAsk r boot n key current waiting)
  obtain ⟨row, found, same, active⟩ := current
  obtain ⟨res, passed, exactKey, granted⟩ := admitted
  exact Or.inl ⟨⟨row, res, passed, exactKey, found, same.symm, active, waiting, granted⟩, vacant, native⟩

#print axioms openPersonWaitHasRegisteredAsk
#print axioms vacantNativeIssueOwesOrWaits

end Engine.V7.Contracts.Proofs.R9ADelivery
