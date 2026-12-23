import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def AtomicReports (s t : World) : Prop :=
  ∀ id report, s.dispatch.recordedReports id = none → t.dispatch.recordedReports id = some report →
    ∃ owed, t.dispatch.obligations report.obligation = some owed ∧ owed.key = report.key

private theorem unchanged {s t : World} (same : t.dispatch.recordedReports = s.dispatch.recordedReports) :
    AtomicReports s t := by
  intro id report absent wrote
  rw [same, absent] at wrote
  cases wrote

private theorem coreAtomic {s t : World} {p e} (move : Move s p e t) : AtomicReports s t := by
  cases move <;> try exact unchanged rfl
  case recordReport s recorded now deadline authored row _ _ _ _ _ _ =>
    intro id report absent wrote
    by_cases same : id = recorded
    · subst id
      have exactReport : authored = report := Option.some.inj (by simpa [put] using wrote)
      subst report
      exact ⟨⟨authored.key, now, deadline⟩, by simp [put], rfl⟩
    · simpa [put, same, absent] using wrote

private theorem engineAtomic {s t : Engine.V7.State} {p e} (step : Engine.V7.Step s p e t) :
    AtomicReports s.world t.world := by
  cases step <;> first | exact unchanged rfl | exact coreAtomic (by assumption)

private theorem fleetAtomic {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    AtomicReports s.engine.world t.engine.world := by
  cases step <;> try exact unchanged rfl
  · exact engineAtomic (by assumption)
  · cases ‹Admission.Step _ _ _ _› <;> first | exact unchanged rfl | contradiction |
      exact coreAtomic (by assumption)
    case answer =>
      simp only [Admission.State.answer]
      split <;> try exact unchanged rfl
      split <;> exact unchanged rfl
  · cases ‹WorkStep _ _ _ _› <;> first | exact unchanged rfl | contradiction |
      exact engineAtomic (by assumption) | exact coreAtomic (by assumption)
  · cases ‹TerminalStep _ _ _ _› <;> first | exact unchanged rfl | contradiction |
      exact engineAtomic (by assumption) | exact coreAtomic (TerminalCommit.worldMove (by assumption))

private theorem timedAtomic {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    AtomicReports s.fleet.engine.world t.fleet.engine.world := fleetAtomic step.projectsFleet

private theorem observedAtomic {s t : TimedFleet.State} {e} (o : AdmissionControls.DispatchObservation s e t) :
    AtomicReports s.fleet.engine.world t.fleet.engine.world := by
  cases o <;> exact unchanged rfl

private theorem nativeAtomic {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    AtomicReports (world s) (world t) := by
  cases step <;> try exact unchanged rfl
  · exact timedAtomic (Audit.originalStep (by assumption))
  · cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedAtomic (by assumption)
    | exact observedAtomic (by assumption)
    | contradiction
  · cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact unchanged rfl
    | exact timedAtomic (by assumption)
    | contradiction
  · rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, m⟩
    · exact timedAtomic m
    · exact observedAtomic m
  · by_cases worker : (‹StartClock›).role = .worker <;>
      simpa [NativeTiming.acceptReady, worker] using coreAtomic (‹Move _ .daemon (.receiveRunning _) _›)
  · exact unchanged rfl
  · exact unchanged rfl
  · cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact unchanged rfl
  · cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact unchanged rfl
  · cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact timedAtomic (by assumption)
    | exact unchanged rfl
  · cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact unchanged rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    apply unchanged
    cases ‹NativeDuties.Duty› <;> rfl
  · cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> try exact unchanged rfl
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> exact unchanged rfl
  · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> first | exact unchanged rfl | contradiction
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    exact unchanged rfl
  · cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> exact unchanged rfl
  · rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedAtomic (Audit.originalStep (by assumption))
    · exact unchanged rfl
  · contradiction
  · contradiction

/-- A newly recorded report and its exact Dispatch obligation are one write. -/
theorem reportAtomic (r : Runner Original) : ReportAtomic r := by
  intro n
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := step.1
    rw [original] at move
    exact nativeAtomic move
  | some action =>
    have same := ((r.senderMoveAt n action).mp tag).2.1
    exact unchanged (congrArg (fun s : RuleRunner.State => (world s).dispatch.recordedReports) same)

#print axioms reportAtomic

end Engine.V7.Contracts.Proofs.R9A
