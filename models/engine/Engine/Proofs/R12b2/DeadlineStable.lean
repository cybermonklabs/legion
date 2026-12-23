import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet

private def PreservesOwed (s t : World) : Prop :=
  ∀ id owed, s.dispatch.obligations id = some owed → t.dispatch.obligations id = some owed

private theorem sameOwed {s t : World} (same : t.dispatch.obligations = s.dispatch.obligations) :
    PreservesOwed s t := by
  intro id owed found
  rw [same]
  exact found

private theorem keepsFreshInsert (table : Table Nat OwedRecord) (id : Nat) (new : OwedRecord)
    (fresh : table id = none) (read : Nat) (owed : OwedRecord) (present : table read = some owed) :
    put table id (some new) read = some owed := by
  by_cases atId : read = id
  · subst read
    rw [fresh] at present
    cases present
  · rw [put, ite_eq_right atId]
    exact present

private theorem preservesCoreOwed {s t : World} {p e} (step : Move s p e t) : PreservesOwed s t := by
  cases step <;> try exact sameOwed rfl
  case recordReport =>
    exact keepsFreshInsert _ _ _ (by assumption)
  case answerAsk =>
    exact keepsFreshInsert _ _ _ (by assumption)

private theorem preservesAdmissionOwed {s t : Admission.State} {p e} (step : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : PreservesOwed s.world t.world := by
  cases step <;> try exact sameOwed rfl
  case answer =>
    unfold Admission.State.answer
    split <;> try exact sameOwed rfl
    split <;> try exact sameOwed rfl
    split <;> exact sameOwed rfl
  all_goals exact allowed.elim

private theorem preservesWorkOwed {s t : WorkState} {p e} (step : WorkStep s p e t)
    (allowed : Fleet.allowWork e) : PreservesOwed s.engine.world t.engine.world := by
  cases step <;> try exact sameOwed rfl
  case execute => exact preservesCoreOwed (by assumption)
  all_goals exact allowed.elim

private theorem preservesTerminalOwed {s t : TerminalState} {p e} (step : TerminalStep s p e t)
    (allowed : Fleet.allowTerminal e) : PreservesOwed s.engine.world t.engine.world := by
  cases step <;> try exact sameOwed rfl
  case accept => exact preservesCoreOwed (TerminalCommit.worldMove (by assumption))
  all_goals exact allowed.elim

private theorem preservesFleetOwed {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    PreservesOwed s.engine.world t.engine.world := by
  cases step <;> try exact sameOwed rfl
  case engine => exact preservesCoreOwed (V7.projectsWorldStep (by assumption))
  case admission => exact preservesAdmissionOwed (by assumption) (by assumption)
  case work => exact preservesWorkOwed (by assumption) (by assumption)
  case terminal => exact preservesTerminalOwed (by assumption) (by assumption)

private theorem preservesTimedOwed {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    PreservesOwed (NativeDrain.world s) (NativeDrain.world t) := preservesFleetOwed (TimedFleet.projectsFleet step)

private theorem preservesObservationOwed {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) :
    PreservesOwed (NativeDrain.world s) (NativeDrain.world t) := by
  cases step <;> exact sameOwed rfl

private theorem trainOwedFrame {v s t f next p e} (step : NativeFinalization.StepWith v s f p e t next) :
    (NativeDrain.world next).dispatch.obligations = (NativeDrain.world f).dispatch.obligations := by
  cases step <;> try rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl

private theorem preservesDutyOwed {s t f next z z' p e} (step : NativeDuties.Step s f z p e t next z') :
    PreservesOwed (NativeDrain.world f) (NativeDrain.world next) := by
  cases step
  case delivery => exact sameOwed (congrArg (fun w : World => w.dispatch.obligations) (NativeDuties.deliver_current ..))
  case answer => exact keepsFreshInsert _ _ _ (by exact (by assumption : NativeDuties.FreshOwed _ _ _).2)
  case check => exact keepsFreshInsert _ _ _ (by exact (by assumption : NativeDuties.FreshOwed _ _ _).2)
  case session => exact keepsFreshInsert _ _ _ (by exact (by assumption : NativeDuties.FreshOwed _ _ _).2)
  case finalized =>
    expose_names
    have frame := trainOwedFrame recorded
    intro id owed existing
    exact keepsFreshInsert _ _ _ ((congrFun frame _).trans fresh.2) id owed ((congrFun frame id).trans existing)

private theorem preservesRunnerOwed {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : PreservesOwed (world s) (world t) := by
  cases step <;> try exact sameOwed rfl
  case fleet => exact preservesTimedOwed (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
      first | exact preservesTimedOwed (by assumption) | exact preservesObservationOwed (by assumption) | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact sameOwed rfl | exact preservesTimedOwed (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact preservesTimedOwed actual
    · exact preservesObservationOwed observed
  case acceptReady =>
    have framed := preservesCoreOwed (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact framed
  case recoverReady =>
    have framed := preservesCoreOwed (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact framed
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact sameOwed rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact keepsFreshInsert _ _ _ (by assumption)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;>
      try (first | exact sameOwed rfl | exact preservesTimedOwed (by assumption) | exact keepsFreshInsert _ _ _ (by assumption))
    case cancelWorkerReservation =>
      expose_names
      cases successor with
      | none => exact sameOwed rfl
      | some id =>
        have fresh := allowed.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
        exact keepsFreshInsert _ _ _ fresh
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
      first | exact sameOwed rfl | exact preservesDutyOwed (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with effect | ⟨_, frame⟩
    · exact sameOwed (trainOwedFrame effect)
    · exact sameOwed (congrArg (fun f : TimedFleet.State => (NativeDrain.world f).dispatch.obligations) frame)
  case duties => exact preservesDutyOwed (by assumption)
  case finalization => exact sameOwed (trainOwedFrame (by assumption))
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact preservesTimedOwed (Audit.originalStep publish)
    · exact sameOwed rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case openChoice => exact keepsFreshInsert _ _ _ (by exact (by assumption : NativeDuties.FreshOwed _ _ _).2)

/-- A lawful source may insert its own fresh obligation. No composed original
transition can change the record, including its deadline, once present. -/
theorem originalDeadlineStable (r : Runner Original) : DeadlineStable r := by
  intro n
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact preservesRunnerOwed edge
  | some a =>
    rw [((r.senderMoveAt n a).mp tag).2.1]
    exact sameOwed rfl

#print axioms originalDeadlineStable

end Engine.V7.Proofs.R12b2
