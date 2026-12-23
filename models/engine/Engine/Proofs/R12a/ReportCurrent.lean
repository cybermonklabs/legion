import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def CurrentReportEdge (s t : World) : Prop :=
  ∀ id report, s.dispatch.recordedReports id = none → t.dispatch.recordedReports id = some report →
    ∃ x, s.agents.reports id = some report ∧ s.dispatch.issues report.key.issue = some x ∧
      report.key = x.key report.key.issue ∧ s.reportMayCommit id report x

private theorem unchangedReports {s t : World}
    (same : t.dispatch.recordedReports = s.dispatch.recordedReports) : CurrentReportEdge s t := by
  intro id report absent recorded
  rw [same, absent] at recorded
  cases recorded

private theorem workerRedecisionReports (f : TimedFleet.State) (source : NativeDrain.CommittedWorker)
    (successor : Option Nat) :
    CurrentReportEdge (NativeDrain.world f) (NativeDrain.world (NativeDrain.writeWorkerRedecision f source successor)) := by
  cases successor <;> exact unchangedReports rfl

private theorem worldReport {s t : World} {p e} (move : Move s p e t) : CurrentReportEdge s t := by
  cases move <;> try exact unchangedReports rfl
  case recordReport rid now deadline report issue authored found epoch fresh owed allowed =>
    intro id actual empty recorded
    by_cases same : id = rid
    · subst id
      have identified : some report = some actual := by simpa [put] using recorded
      have exactReport := Option.some.inj identified
      subst actual
      exact ⟨issue, authored, found, epoch, allowed⟩
    · have unchanged : s.dispatch.recordedReports id = some actual := by simpa [put, same] using recorded
      rw [empty] at unchanged
      cases unchanged

private theorem engineReport {s t : Engine.V7.State} {p e} (move : Engine.V7.Step s p e t) :
    CurrentReportEdge s.world t.world := by
  cases move <;> first | exact unchangedReports rfl | exact worldReport (by assumption)

private theorem admissionAnswerReport (s : Admission.State) (reservation : Admission.Reservation) :
    (s.answer reservation).2.dispatch.recordedReports = s.world.dispatch.recordedReports := by
  unfold Admission.State.answer
  split
  · rfl
  · split
    · split <;> rfl
    · rfl

private theorem fleetReport {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    CurrentReportEdge s.engine.world t.engine.world := by
  cases move <;> try exact unchangedReports rfl
  case engine => exact engineReport (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first
    | exact unchangedReports rfl
    | contradiction
    | exact unchangedReports (admissionAnswerReport _ _)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact unchangedReports rfl
    | contradiction
    | exact worldReport (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact unchangedReports rfl
    | contradiction
    | exact worldReport ((‹TerminalCommit _ _ _›).worldMove)

private theorem timedReport {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    CurrentReportEdge s.fleet.engine.world t.fleet.engine.world :=
  fleetReport (TimedFleet.projectsFleet move)

private theorem observedReport {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) :
    CurrentReportEdge s.fleet.engine.world t.fleet.engine.world := by
  cases move <;> exact unchangedReports rfl

private theorem trainReport {allowSelfPass : Bool} {s t f next p e}
    (move : NativeFinalization.StepWith allowSelfPass s f p e t next) :
    CurrentReportEdge f.fleet.engine.world next.fleet.engine.world := by
  cases move <;> try exact unchangedReports rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchangedReports rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchangedReports rfl

private theorem dutiesReport {s t f next z z' p e} (move : NativeDuties.Step s f z p e t next z') :
    CurrentReportEdge f.fleet.engine.world next.fleet.engine.world := by
  cases move <;> try exact unchangedReports rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact unchangedReports rfl
  case finalized =>
    have record := ‹NativeFinalization.Step _ _ _ _ _ _›
    have stable := trainReport record
    exact stable

private theorem originalReportStep {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) : CurrentReportEdge (world s) (world t) := by
  cases move <;> try exact unchangedReports rfl
  case fleet => exact timedReport (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedReport (by assumption)
    | exact observedReport (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact unchangedReports rfl
    | exact timedReport (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedReport native
    · exact observedReport observed
  case acceptReady | recoverReady =>
    have received := ‹Move _ _ (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    have stable := worldReport received
    split <;> exact stable
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact unchangedReports rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact unchangedReports rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact unchangedReports rfl
    | exact timedReport (by assumption)
    | exact workerRedecisionReports _ _ _
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact unchangedReports rfl
    | exact dutiesReport (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
    | exact unchangedReports rfl
    | exact trainReport (‹NativeFinalization.Step _ _ _ _ _ _›)
  case duties => exact dutiesReport (by assumption)
  case finalization => exact trainReport (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedReport (Audit.originalStep (by assumption))
    · exact unchangedReports rfl
  case creditWrongDelivery =>
    have fault := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

theorem originalReportCurrent (r : Runner Original) : ReportCurrent r := by
  intro n
  have edge := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at edge
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := edge.1
    rw [original] at move
    exact originalReportStep move
  | some _ =>
    rw [sender] at edge
    exact unchangedReports (congrArg (fun s => (world s).dispatch.recordedReports) edge.2.1.1)

#print axioms originalReportCurrent

end Engine.V7.Contracts.Proofs.R12a
