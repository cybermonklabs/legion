import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def KeepsObligations (s t : World) : Prop :=
  ∀ id owed, s.dispatch.obligations id = some owed → t.dispatch.obligations id = some owed

private theorem freshPutPreserves {tab : Table Nat OwedRecord} {newId : Nat} {written : OwedRecord}
    (fresh : tab newId = none) : ∀ id owed, tab id = some owed → put tab newId (some written) id = some owed := by
  intro id owed known
  by_cases same : id = newId
  · rw [same, fresh] at known
    cases known
  · simpa [put, same] using known

private theorem coreObligations {s t : World} {p e} (move : Move s p e t) : KeepsObligations s t := by
  cases move <;> first | exact fun _ _ old => old | exact freshPutPreserves (by assumption)

private theorem engineObligations {s t : Engine.V7.State} {p e} (move : Engine.V7.Step s p e t) :
    KeepsObligations s.world t.world := by
  cases move <;> first | exact fun _ _ old => old | exact coreObligations (by assumption)

private theorem fleetObligations {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    KeepsObligations s.engine.world t.engine.world := by
  cases move <;> try exact fun _ _ old => old
  case engine => exact engineObligations (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact fun _ _ old => old
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact fun _ _ old => old
      split <;> try exact fun _ _ old => old
      split <;> exact fun _ _ old => old
    case worldEvent => exact coreObligations (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact fun _ _ old => old
    | contradiction
    | exact engineObligations (by assumption)
    | exact coreObligations (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact fun _ _ old => old
    | contradiction
    | exact engineObligations (by assumption)
    | exact coreObligations (TerminalCommit.worldMove (by assumption))

private theorem timedObligations {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    KeepsObligations (NativeDuties.world s) (NativeDuties.world t) :=
  fleetObligations (TimedFleet.projectsFleet move)

private theorem observedObligations {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    KeepsObligations (NativeDuties.world s) (NativeDuties.world t) := by
  cases move <;> exact fun _ _ old => old

private theorem finalizationObligations {flag s t f next p event}
    (move : NativeFinalization.StepWith flag s f p event t next) :
    (NativeDuties.world next).dispatch.obligations = (NativeDuties.world f).dispatch.obligations := by
  cases move <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem dutyObligations {s f z p e next t z'} (move : NativeDuties.Step s f z p e next t z') :
    KeepsObligations (NativeDuties.world f) (NativeDuties.world t) := by
  cases move
  case delivery => cases ‹NativeDuties.Duty› <;> exact fun _ _ old => old
  case finalized =>
    have frame := finalizationObligations (‹NativeFinalization.Step _ _ _ _ _ _›)
    intro id owed known
    refine freshPutPreserves ?_ id owed ?_
    · rw [frame]
      exact (by assumption : NativeDuties.FreshOwed _ _ _).2
    · simpa only [frame] using known
  all_goals exact freshPutPreserves (by exact (by assumption : NativeDuties.FreshOwed _ _ _).2)

private theorem nativeObligations {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    KeepsObligations (world s) (world t) := by
  cases move <;> try exact fun _ _ old => old
  case fleet => exact timedObligations (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedObligations (by assumption)
    | exact observedObligations (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact fun _ _ old => old
    | exact timedObligations (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedObligations actual
    · exact observedObligations observed
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact fun _ _ old => old
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    simp only [world, NativeTiming.acceptReady]
    split <;> exact fun _ _ old => old
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact fun _ _ old => old
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact freshPutPreserves (by assumption)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact timedObligations (by assumption)
    | exact fun _ _ old => old
    | exact freshPutPreserves (by assumption)
    | (expose_names
       cases successor with
       | none => exact fun _ _ old => old
       | some id =>
         obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, fresh⟩ := allowed
         exact freshPutPreserves fresh.2.2.1)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact fun _ _ old => old
    | exact dutyObligations (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, same⟩
    · exact fun id _ old => (congrFun (finalizationObligations accepted) id).trans old
    · rw [same]
      exact fun _ _ old => old
  case duties => exact dutyObligations (by assumption)
  case finalization => exact fun id _ old => (congrFun (finalizationObligations (by assumption)) id).trans old
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedObligations (Audit.originalStep (by assumption))
    · exact fun _ _ old => old
  case openChoice =>
    exact freshPutPreserves (by exact (by assumption : NativeDuties.FreshOwed _ _ _).2)
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- A work obligation keeps both its original opening sample and deadline
across every original transition. Fresh source writes cannot replace it. -/
theorem workDeadlineStable (r : Runner Original) : DeadlineStable r := by
  intro n id owed old
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) :=
      by simpa only [Runner.policy, ite_self] using valid.1
    exact nativeObligations move id owed old
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    rwa [same]

#print axioms workDeadlineStable

end Engine.V7.Contracts.Proofs.R9A
