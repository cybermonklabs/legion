import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts TimedFleet

private def Records (s t : World) : Prop :=
  ∀ id report, s.dispatch.recordedReports id = none → t.dispatch.recordedReports id = some report →
    ∃ row, s.agents.reports id = some report ∧ s.dispatch.issues report.key.issue = some row ∧
      report.key = row.key report.key.issue ∧ s.reportMayCommit id report row

private theorem unchanged {s t : World}
    (frame : t.dispatch.recordedReports = s.dispatch.recordedReports) : Records s t := by
  intro id report fresh wrote
  rw [frame, fresh] at wrote
  cases wrote

private theorem worldRecords {s t : World} {p event} (move : Move s p event t) : Records s t := by
  cases move <;> try exact unchanged rfl
  case recordReport written _ _ data row authored found epoch unused _ allowed =>
    intro id report fresh wrote
    by_cases same : id = written
    · subst id
      have eq : data = report := Option.some.inj (by simpa [put] using wrote)
      subst report
      exact ⟨row, authored, found, epoch, allowed⟩
    · simp [put, same, fresh] at wrote

private theorem admissionRecords {s t : Admission.State} {p e} (move : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : Records s.world t.world := by
  cases move <;> try exact unchanged rfl
  case answer =>
    unfold Admission.State.answer
    split <;> try exact unchanged rfl
    split <;> try exact unchanged rfl
    split <;> exact unchanged rfl
  all_goals exact allowed.elim

private theorem workRecords {s t : WorkState} {p e} (move : WorkStep s p e t) (allowed : Fleet.allowWork e) :
    Records s.engine.world t.engine.world := by
  cases move <;> try exact unchanged rfl
  case execute => exact worldRecords (by assumption)
  all_goals exact allowed.elim

private theorem terminalRecords {s t : TerminalState} {p e} (move : TerminalStep s p e t)
    (allowed : Fleet.allowTerminal e) : Records s.engine.world t.engine.world := by
  cases move <;> try exact unchanged rfl
  case accept => exact worldRecords (TerminalCommit.worldMove (by assumption))
  all_goals exact allowed.elim

private theorem fleetRecords {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    Records s.engine.world t.engine.world := by
  cases move <;> try exact unchanged rfl
  case engine => exact worldRecords (V7.projectsWorldStep (by assumption))
  case admission => exact admissionRecords (by assumption) (by assumption)
  case work => exact workRecords (by assumption) (by assumption)
  case terminal => exact terminalRecords (by assumption) (by assumption)

private theorem timedRecords {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    Records (NativeDrain.world s) (NativeDrain.world t) := fleetRecords (TimedFleet.projectsFleet move)

private theorem observationRecords {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) : Records (NativeDrain.world s) (NativeDrain.world t) := by
  cases move <;> exact unchanged rfl

private theorem trainFrame {v s t f next p e} (move : NativeFinalization.StepWith v s f p e t next) :
    (NativeDrain.world next).dispatch.recordedReports = (NativeDrain.world f).dispatch.recordedReports := by
  cases move <;> try rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl

private theorem dutyRecords {s t f next z z' p e} (move : NativeDuties.Step s f z p e t next z') :
    Records (NativeDrain.world f) (NativeDrain.world next) := by
  cases move <;> try exact unchanged rfl
  case delivery =>
    exact unchanged (congrArg (fun w : World => w.dispatch.recordedReports) (NativeDuties.deliver_current ..))
  case finalized =>
    expose_names
    have frame := trainFrame recorded
    exact unchanged frame

private theorem stepRecords {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) : Records (world s) (world t) := by
  cases move <;> try exact unchanged rfl
  case fleet => exact timedRecords (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
      first | exact timedRecords (by assumption) | exact observationRecords (by assumption) | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact unchanged rfl | exact timedRecords (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedRecords actual
    · exact observationRecords observed
  case acceptReady =>
    have frame := worldRecords (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact frame
  case recoverReady =>
    have frame := worldRecords (‹Move _ _ _ _›)
    unfold world NativeTiming.acceptReady
    split <;> exact frame
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact unchanged rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact unchanged rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try (first | exact unchanged rfl | exact timedRecords (by assumption))
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact unchanged rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
      first | exact unchanged rfl | exact dutyRecords (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with effect | ⟨_, frame⟩
    · exact unchanged (trainFrame effect)
    · exact unchanged (congrArg (fun f : TimedFleet.State => (NativeDrain.world f).dispatch.recordedReports) frame)
  case duties => exact dutyRecords (by assumption)
  case finalization => exact unchanged (trainFrame (by assumption))
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRecords (Audit.originalStep publish)
    · exact unchanged rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

theorem originalReportCurrent (r : Runner Original) : ReportCurrent r := by
  intro n
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact stepRecords edge
  | some a =>
    rw [((r.senderMoveAt n a).mp tag).2.1]
    exact unchanged rfl

#print axioms originalReportCurrent

end Engine.V7.Proofs.R12b2
