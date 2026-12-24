import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet

private def KeepsAsks (s t : World) : Prop :=
  ∀ id ask, s.dispatch.personAsks id = some ask → t.dispatch.personAsks id = some ask

private theorem asksFrame {s t : World} (same : t.dispatch.personAsks = s.dispatch.personAsks) : KeepsAsks s t := by
  intro id ask found
  rw [same]
  exact found

private theorem worldKeepsAsks {s t : World} {p e} (step : Move s p e t) : KeepsAsks s t := by
  cases step <;> try exact asksFrame rfl
  case commitAsk =>
    expose_names
    intro query old found
    by_cases atId : query = id
    · subst query
      rw [fresh] at found
      cases found
    · change put s.dispatch.personAsks id (some ask) query = some old
      rw [put, ite_eq_right atId]
      exact found

private theorem admissionKeepsAsks {s t : Admission.State} {p e} (step : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : KeepsAsks s.world t.world := by
  cases step <;> try exact asksFrame rfl
  case answer =>
    unfold Admission.State.answer
    split <;> try exact asksFrame rfl
    split <;> try exact asksFrame rfl
    split <;> exact asksFrame rfl
  all_goals exact allowed.elim

private theorem workKeepsAsks {s t : WorkState} {p e} (step : WorkStep s p e t)
    (allowed : Fleet.allowWork e) : KeepsAsks s.engine.world t.engine.world := by
  cases step <;> try exact asksFrame rfl
  case execute => exact worldKeepsAsks (by assumption)
  all_goals exact allowed.elim

private theorem terminalKeepsAsks {s t : TerminalState} {p e} (step : TerminalStep s p e t)
    (allowed : Fleet.allowTerminal e) : KeepsAsks s.engine.world t.engine.world := by
  cases step <;> try exact asksFrame rfl
  case accept => exact worldKeepsAsks (TerminalCommit.worldMove (by assumption))
  all_goals exact allowed.elim

private theorem fleetKeepsAsks {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    KeepsAsks s.engine.world t.engine.world := by
  cases step <;> try exact asksFrame rfl
  case engine => exact worldKeepsAsks (V7.projectsWorldStep (by assumption))
  case admission => exact admissionKeepsAsks (by assumption) (by assumption)
  case work => exact workKeepsAsks (by assumption) (by assumption)
  case terminal => exact terminalKeepsAsks (by assumption) (by assumption)

private theorem timedKeepsAsks {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    KeepsAsks (NativeDrain.world s) (NativeDrain.world t) := fleetKeepsAsks (TimedFleet.projectsFleet step)

private theorem dispatchKeepsAsks {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) : KeepsAsks (NativeDrain.world s) (NativeDrain.world t) := by
  cases step <;> exact asksFrame rfl

private theorem trainAsksFrame {v s t f next p e} (step : NativeFinalization.StepWith v s f p e t next) :
    (NativeDrain.world next).dispatch.personAsks = (NativeDrain.world f).dispatch.personAsks := by
  cases step <;> try rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl

private theorem dutyKeepsAsks {s t f next z z' p e} (step : NativeDuties.Step s f z p e t next z') :
    KeepsAsks (NativeDrain.world f) (NativeDrain.world next) := by
  cases step <;> try exact asksFrame rfl
  case delivery => exact asksFrame (congrArg (fun w : World => w.dispatch.personAsks) (NativeDuties.deliver_current ..))
  case finalized =>
    expose_names
    have frame := trainAsksFrame recorded
    exact asksFrame frame

private theorem stepKeepsAsks {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : KeepsAsks (world s) (world t) := by
  cases step <;> try exact asksFrame rfl
  case fleet => exact timedKeepsAsks (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
      first | exact timedKeepsAsks (by assumption) | exact dispatchKeepsAsks (by assumption) | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact asksFrame rfl | exact timedKeepsAsks (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedKeepsAsks actual
    · exact dispatchKeepsAsks observed
  case acceptReady =>
    have same := worldKeepsAsks (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact same
  case recoverReady =>
    have same := worldKeepsAsks (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact same
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact asksFrame rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact asksFrame rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try (first | exact asksFrame rfl | exact timedKeepsAsks (by assumption))
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact asksFrame rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
      first | exact asksFrame rfl | exact dutyKeepsAsks (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with effect | ⟨_, frame⟩
    · exact asksFrame (trainAsksFrame effect)
    · exact asksFrame (congrArg (fun f : TimedFleet.State => (NativeDrain.world f).dispatch.personAsks) frame)
  case duties => exact dutyKeepsAsks (by assumption)
  case finalization => exact asksFrame (trainAsksFrame (by assumption))
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsAsks (Audit.originalStep publish)
    · exact asksFrame rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem composedKeepsAsks (r : Runner Original) (n : Nat) :
    KeepsAsks (world (r.state n)) (world (r.state (n + 1))) := by
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact stepKeepsAsks edge
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact asksFrame rfl

private theorem personAskPersists (r : Runner Original) {n id ask}
    (known : (world (r.state n)).dispatch.personAsks id = some ask) :
    ∀ m ≥ n, (world (r.state m)).dispatch.personAsks id = some ask := by
  have persists (k : Nat) : (world (r.state (n + k))).dispatch.personAsks id = some ask := by
    induction k with
    | zero => exact known
    | succ k previous => exact composedKeepsAsks r (n + k) id ask previous
  intro m after
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  exact persists k

theorem originalAskActionOnce (r : Runner Original) (input : InputTrace) {n m issue id}
    (one : (project r input).actionReceipt n issue (.ask id))
    (two : (project r input).actionReceipt m issue (.ask id)) : n = m := by
  have before {j k} (later : j < k) (first : ActualCommit r j issue (.ask id))
      (second : ActualCommit r k issue (.ask id)) : False := by
    obtain ⟨ask, _, wrote, _⟩ := first
    obtain ⟨_, fresh, _, _⟩ := second
    have retained := personAskPersists r wrote k later
    rw [fresh] at retained
    cases retained
  rcases Nat.lt_trichotomy n m with earlier | same | later
  · exact (before earlier one two).elim
  · exact same
  · exact (before later two one).elim

#print axioms originalAskActionOnce

end Engine.V7.Proofs.R12b2
