import Engine.Proofs.R9.WakeEndedReader
import Engine.Proofs.R9.WakeRegistrationOrigin

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def Agrees (w : World) (issue : Nat) : Prop :=
  ∀ id, w.daemon.personWaits issue = some id → w.agents.personWaitIntents issue = some id

private def Frame (s t : World) (key : EscalationKey) : Prop :=
  (∀ row, s.dispatch.issues key.issue = some row → row.key key.issue = key) →
  (∀ reader, ¬ s.currentArchitect key reader) → Agrees s key.issue → Agrees t key.issue

private theorem stable {s t : World} {key : EscalationKey}
    (waits : t.daemon.personWaits = s.daemon.personWaits)
    (intents : t.agents.personWaitIntents = s.agents.personWaitIntents) : Frame s t key := by
  intro _ _ same id registered
  rw [waits] at registered
  rw [intents]
  exact same id registered

private theorem authorityFrame {s t : World} {p e} (step : Move s p e t) (key : EscalationKey) : Frame s t key := by
  cases step <;> try exact stable rfl rfl
  case declarePersonWait =>
    expose_names
    intro rowKey noReader agrees id accepted
    by_cases sameIssue : key.issue = ask.key.issue
    · have sameKey : ask.key = key := epoch.trans (by
        rw [sameIssue] at rowKey
        exact rowKey _ found)
      exact (noReader _ (sameKey ▸ current)).elim
    · simpa only [put, ite_eq_right sameIssue] using agrees id accepted
  case acceptPersonWait =>
    expose_names
    intro _ _ agrees ask accepted
    change put s.daemon.personWaits i (some id) key.issue = some ask at accepted
    by_cases sameIssue : key.issue = i
    · rw [sameIssue] at accepted
      have exactId : some id = some ask := by simpa [put] using accepted
      change s.agents.personWaitIntents key.issue = some ask
      rw [sameIssue]
      exact sent.trans exactId
    · exact agrees ask (by simpa [put, sameIssue] using accepted)
  case wakePersonWait =>
    expose_names
    intro _ _ agrees ask accepted
    by_cases sameIssue : key.issue = i
    · simp [sameIssue, put] at accepted
    · exact agrees ask (by simpa only [put, ite_eq_right sameIssue] using accepted)

private theorem fleetFrame {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) (key : EscalationKey) :
    Frame s.engine.world t.engine.world key := by
  cases step <;> try exact stable rfl rfl
  case engine => exact authorityFrame (V7.projectsWorldStep (by assumption)) key
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact stable rfl rfl | contradiction |
      (expose_names; cases duty <;> cases commit <;> exact stable rfl rfl)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact stable rfl rfl | contradiction |
      (cases ‹TerminalCommit _ _ _› <;> exact stable rfl rfl)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact stable rfl rfl | contradiction | skip
    case answer =>
      unfold Admission.State.answer
      split <;> try exact stable rfl rfl
      split <;> try exact stable rfl rfl
      split <;> exact stable rfl rfl

private theorem timedFrame {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) (key : EscalationKey) :
    Frame (NativeDuties.world s) (NativeDuties.world t) key :=
  fleetFrame (TimedFleet.projectsFleet step) key

private theorem observedFrame {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) (key : EscalationKey) :
    Frame (NativeDuties.world s) (NativeDuties.world t) key := by
  cases step <;> exact stable rfl rfl

private theorem finalizationFrame {flag s t f g p e}
    (step : NativeFinalization.StepWith flag s f p e t g) (key : EscalationKey) :
    Frame (NativeDuties.world f) (NativeDuties.world g) key := by
  cases step <;> try exact stable rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact stable rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact stable rfl rfl

private theorem dutyFrame {s t f g z z' p e} (step : NativeDuties.Step s f z p e t g z') (key : EscalationKey) :
    Frame (NativeDuties.world f) (NativeDuties.world g) key := by
  cases step <;> try exact stable rfl rfl
  case delivery => expose_names; cases duty <;> exact stable rfl rfl
  case finalized => expose_names; exact finalizationFrame recorded key

private theorem nativeFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (key : EscalationKey) : Frame (world s) (world t) key := by
  cases step <;> try exact stable rfl rfl
  case fleet => exact timedFrame (Audit.originalStep (by assumption)) key
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedFrame (by assumption) key
      | exact observedFrame (by assumption) key
      | (expose_names; cases mutant)
  case gap => expose_names; cases move <;> first | exact stable rfl rfl | exact timedFrame (by assumption) key
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedFrame actual key
    · exact observedFrame observed key
  case workerClock => expose_names; cases move <;> exact stable rfl rfl
  case workerDueSource => expose_names; cases move <;> exact stable rfl rfl
  case drain =>
    expose_names
    cases move <;> first | exact stable rfl rfl | contradiction | skip
    case cancelWorkerReservation => unfold NativeDrain.writeWorkerRedecision; split <;> exact stable rfl rfl
  case acceptReady | recoverReady =>
    expose_names
    cases receives
    change Frame (NativeDuties.world s.fleet) (NativeDuties.world (NativeTiming.acceptReady s.fleet _ _ _)) key
    unfold NativeDuties.world NativeTiming.acceptReady
    split <;> exact stable rfl rfl
  case dutyInput => expose_names; cases move <;> first | exact stable rfl rfl | exact dutyFrame (by assumption) key
  case trainInput => expose_names; cases move <;> first | exact stable rfl rfl | exact finalizationFrame (by assumption) key
  case duties => exact dutyFrame (by assumption) key
  case finalization => exact finalizationFrame (by assumption) key
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedFrame (Audit.originalStep publish) key
    · exact stable rfl rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem frameAt (r : Runner Original) (n : Nat) (key : EscalationKey) :
    Frame (world (r.state n)) (world (r.state (n + 1))) key := by
  cases sender : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact nativeFrame step key
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact stable rfl rfl

/-- Once the wake clears the registration, any registration accepted by
settlement still matches its intent. During the same pending ticket there
is no reader of the same current run who could overwrite that intent. -/
theorem pendingWakeWaitIsCurrent (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits) (wake settlement id : Nat)
    (key : EscalationKey) (later : wake + 1 ≤ settlement)
    (cleared : (world (r.state (wake + 1))).daemon.personWaits key.issue = none)
    (live : ∀ j, wake + 1 ≤ j → j ≤ settlement + 1 → (timed (r.state j)).current key)
    (pending : ∀ j, wake + 1 ≤ j → j ≤ settlement →
      (world (r.state j)).daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (waiting : (world (r.state (settlement + 1))).openPersonWait key) :
    ∃ ask, CurrentWait (r.state (settlement + 1)) key ask ∧
      (world (r.state (settlement + 1))).dispatch.personAnswers ask = none := by
  have through (d : Nat) : wake + 1 + d ≤ settlement + 1 → Agrees (world (r.state (wake + 1 + d))) key.issue := by
    induction d with
    | zero =>
      intro _ id registered
      rw [Nat.add_zero, cleared] at registered
      cases registered
    | succ d previous =>
      intro upper
      have first : wake + 1 ≤ wake + 1 + d := by omega
      have last : wake + 1 + d ≤ settlement := by omega
      have atCut := live _ first (Nat.le_trans last (Nat.le_succ _))
      refine frameAt r (wake + 1 + d) key ?_ ?_ (previous (by omega))
      · intro row found
        obtain ⟨actual, stored, same, _⟩ := atCut
        cases Option.some.inj (found.symm.trans stored)
        exact same.symm
      · intro reader
        exact pendingArchitectExcludesReader r input boot config _ id reader key (pending _ first last)
  obtain ⟨d, atSettlement⟩ := Nat.exists_eq_add_of_le (show wake + 1 ≤ settlement + 1 by omega)
  have agrees : Agrees (world (r.state (settlement + 1))) key.issue := by
    rw [atSettlement]
    exact through d (by omega)
  obtain ⟨ask, payload, registered, committed, belongs, unanswered⟩ := waiting
  exact ⟨ask, ⟨payload, committed, belongs, committedAskIsAuthored r boot _ ask payload committed,
    registered, agrees ask registered, live _ (by omega) (Nat.le_refl _)⟩, unanswered⟩

#print axioms pendingWakeWaitIsCurrent

end Engine.V7.Contracts.Proofs.R9
