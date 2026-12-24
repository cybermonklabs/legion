import Engine.Proofs.Ownership.Mode
import Engine.Proofs.Ownership.GrantHandover

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def ReportWrite (s t : World) (id : Nat) (report : AuthoredReport) : Prop :=
  s.dispatch.recordedReports id = none ∧ t.dispatch.recordedReports id = some report

private def WaitWrite (s t : World) (issue : IssueId) (wait : WaitDeclaration) : Prop :=
  s.daemon.acceptedWaits issue ≠ some wait ∧ t.daemon.acceptedWaits issue = some wait

private theorem stableReport {s t : World} {id report}
    (stable : t.dispatch.recordedReports = s.dispatch.recordedReports) (wrote : ReportWrite s t id report) : False := by
  obtain ⟨missing, added⟩ := wrote
  rw [stable, missing] at added
  cases added

private theorem stableWait {s t : World} {issue wait}
    (stable : t.daemon.acceptedWaits = s.daemon.acceptedWaits) (wrote : WaitWrite s t issue wait) : False :=
  wrote.1 ((congrFun stable issue).symm.trans wrote.2)

private theorem worldReportEvent {s t : World} {p e id report}
    (move : Move s p e t) (wrote : ReportWrite s t id report) :
    e = .reportRecorded id ∧ s.agents.reports id = some report := by
  cases move <;> try exact (stableReport rfl wrote).elim
  case recordReport =>
    expose_names
    by_cases same : id = id_1
    · subst id
      have sameReport : r = report := Option.some.inj (by simpa [put] using wrote.2)
      subst report
      exact ⟨rfl, authored⟩
    · have bad := wrote.2
      simp [put, same, wrote.1] at bad

private theorem worldWaitEvent {s t : World} {p e issue wait}
    (move : Move s p e t) (wrote : WaitWrite s t issue wait) :
    e = .waitAccepted issue ∧ wait.key.issue = issue ∧ s.agents.waitRequests issue = some wait := by
  cases move <;> try exact (stableWait rfl wrote).elim
  case acceptWait =>
    expose_names
    by_cases same : issue = w.key.issue
    · subst issue
      have sameWait : w = wait := by
        have h := wrote.2
        simp only [put] at h
        exact Option.some.inj h
      subst wait
      exact ⟨rfl, rfl, sent⟩
    · have atIssue := wrote.2
      simp only [put, ite_eq_right same] at atIssue
      exact (wrote.1 atIssue).elim

private theorem engineReportEvent {s t : V7.State} {p a id report}
    (move : V7.Step s p a t) (wrote : ReportWrite s.world t.world id report) : a = .engine (.reportRecorded id) := by
  cases move <;> try exact (stableReport rfl wrote).elim
  case engine => exact congrArg V7.Action.engine (worldReportEvent (by assumption) wrote).1

private theorem engineWaitEvent {s t : V7.State} {p a issue wait}
    (move : V7.Step s p a t) (wrote : WaitWrite s.world t.world issue wait) :
    a = .engine (.waitAccepted issue) ∧ wait.key.issue = issue ∧ s.world.agents.waitRequests issue = some wait := by
  cases move <;> try exact (stableWait rfl wrote).elim
  case engine =>
    obtain ⟨event, scope, source⟩ := worldWaitEvent (by assumption) wrote
    exact ⟨congrArg V7.Action.engine event, scope, source⟩

private theorem admissionDoesNotRecord {s t : Admission.State} {p e}
    (move : Admission.Step s p e t) (valid : Fleet.allowAdmission e) :
    t.world.dispatch.recordedReports = s.world.dispatch.recordedReports ∧
    t.world.daemon.acceptedWaits = s.world.daemon.acceptedWaits := by
  cases move <;> try exact ⟨rfl, rfl⟩
  case answer =>
    unfold Admission.State.answer
    split <;> try exact ⟨rfl, rfl⟩
    split <;> try exact ⟨rfl, rfl⟩
    split <;> exact ⟨rfl, rfl⟩
  all_goals exact valid.elim

private theorem fleetReportEvent {s t : Fleet.State} {p e id report}
    (move : Fleet.Step s p e t) (wrote : ReportWrite s.engine.world t.engine.world id report) :
    ∃ transport, e = .work (.answer transport) ∧ s.workRequests transport = some (.deliver id) ∧
      s.engine.world.agents.reports id = some report := by
  cases move <;> try exact (stableReport rfl wrote).elim
  case engine =>
    expose_names
    have label := engineReportEvent move wrote
    subst e
    exact allowed.elim
  case admission =>
    exact (stableReport (admissionDoesNotRecord (by assumption) (by assumption)).1 wrote).elim
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact (stableReport rfl wrote).elim <;> try contradiction
    case execute =>
      expose_names
      obtain ⟨label, authored⟩ := worldReportEvent commit wrote
      cases duty <;> simp [DispatchDuty.effect, EngineDuty.action] at label
      subst_vars
      exact ⟨_, rfl, sent, authored⟩
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact (stableReport rfl wrote).elim <;> try contradiction
    case accept =>
      cases ‹TerminalCommit _ _ _› <;> exact (stableReport rfl wrote).elim

    all_goals expose_names; exact (show False from allowed).elim
private theorem fleetWaitEvent {s t : Fleet.State} {p e issue wait}
    (move : Fleet.Step s p e t) (wrote : WaitWrite s.engine.world t.engine.world issue wait) :
    e = .engine (.engine (.waitAccepted issue)) ∧ wait.key.issue = issue ∧
      s.engine.world.agents.waitRequests issue = some wait := by
  cases move <;> try exact (stableWait rfl wrote).elim
  case engine =>
    obtain ⟨event, scope, source⟩ := engineWaitEvent (by assumption) wrote
    exact ⟨congrArg Fleet.Action.engine event, scope, source⟩
  case admission =>
    exact (stableWait (admissionDoesNotRecord (by assumption) (by assumption)).2 wrote).elim
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact (stableWait rfl wrote).elim <;> try contradiction
    case execute =>
      expose_names
      have label := worldWaitEvent commit wrote
      cases duty <;> cases label.1
    all_goals expose_names; exact (show False from allowed).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact (stableWait rfl wrote).elim <;> try contradiction
    case accept => cases ‹TerminalCommit _ _ _› <;> exact (stableWait rfl wrote).elim

    all_goals expose_names; exact (show False from allowed).elim
private theorem fleetGrantEvent {s t : Fleet.State} {p e id grant}
    (move : Fleet.Step s p e t) (fresh : s.grantReplies id = none)
    (written : t.grantReplies id = some (.committed grant)) : e = .admission (.reply id) := by
  cases move <;> try (change s.grantReplies id = some _ at written; rw [fresh] at written; cases written)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;>
      try (change s.grantReplies id = some _ at written; rw [fresh] at written; cases written)
    case answer =>
      expose_names
      by_cases same : id = id_1
      · subst id
        rfl
      · change put s.grantReplies id_1 (some (s.admission.answer r).1) id = some (.committed grant) at written
        rw [put, ite_eq_right same, fresh] at written
        cases written
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedReportEvent {s t : TimedFleet.State} {p e id report}
    (step : TimedFleet.Step s p e t) (wrote : ReportWrite (NativeDrain.world s) (NativeDrain.world t) id report) :
    ∃ transport, e = .base (.work (.answer transport)) ∧ s.fleet.workRequests transport = some (.deliver id) ∧
      (NativeDrain.world s).agents.reports id = some report := by
  obtain ⟨transport, label, request, authored⟩ := fleetReportEvent (TimedFleet.projectsFleet step) wrote
  cases e <;> first | exact ⟨transport, congrArg TimedFleet.Event.base label, request, authored⟩ | cases label

private theorem timedWaitEvent {s t : TimedFleet.State} {p e issue wait}
    (step : TimedFleet.Step s p e t) (wrote : WaitWrite (NativeDrain.world s) (NativeDrain.world t) issue wait) :
    e = .base (.engine (.engine (.waitAccepted issue))) ∧ wait.key.issue = issue ∧
      (NativeDrain.world s).agents.waitRequests issue = some wait := by
  obtain ⟨label, scope, source⟩ := fleetWaitEvent (TimedFleet.projectsFleet step) wrote
  cases e <;> first | exact ⟨congrArg TimedFleet.Event.base label, scope, source⟩ | cases label

private theorem timedGrantEvent {s t : TimedFleet.State} {p e id grant}
    (step : TimedFleet.Step s p e t) (fresh : s.fleet.grantReplies id = none)
    (written : t.fleet.grantReplies id = some (.committed grant)) : e = .base (.admission (.reply id)) := by
  have label := fleetGrantEvent (TimedFleet.projectsFleet step) fresh written
  cases e <;> first | exact congrArg TimedFleet.Event.base label | cases label

private structure Origin (s t : TimedFleet.State) (label : Option TimedFleet.Event) : Prop where
  report : ∀ id result, ReportWrite (NativeDrain.world s) (NativeDrain.world t) id result →
    ∃ transport, label = some (.base (.work (.answer transport))) ∧ s.fleet.workRequests transport = some (.deliver id) ∧
      (NativeDrain.world s).agents.reports id = some result
  wait : ∀ issue declaration, WaitWrite (NativeDrain.world s) (NativeDrain.world t) issue declaration →
    label = some (.base (.engine (.engine (.waitAccepted issue)))) ∧ declaration.key.issue = issue ∧
      (NativeDrain.world s).agents.waitRequests issue = some declaration
  grant : ∀ id g, s.fleet.grantReplies id = none → t.fleet.grantReplies id = some (.committed g) →
    label = some (.base (.admission (.reply id)))

private theorem closedOrigin {s t : TimedFleet.State} {label}
    (reports : (NativeDrain.world t).dispatch.recordedReports = (NativeDrain.world s).dispatch.recordedReports)
    (waits : (NativeDrain.world t).daemon.acceptedWaits = (NativeDrain.world s).daemon.acceptedWaits)
    (grants : t.fleet.grantReplies = s.fleet.grantReplies) : Origin s t label := by
  refine ⟨fun _ _ wrote => (stableReport reports wrote).elim, fun _ _ wrote => (stableWait waits wrote).elim, ?_⟩
  intro id g absent set
  rw [grants, absent] at set
  cases set

private theorem timedOrigin {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    Origin s t (some e) := by
  refine ⟨?_, ?_, ?_⟩
  · intro id report wrote
    obtain ⟨transport, event, request, authored⟩ := timedReportEvent step wrote
    exact ⟨transport, congrArg some event, request, authored⟩
  · intro _ _ wrote
    obtain ⟨label, scope, source⟩ := timedWaitEvent step wrote
    exact ⟨congrArg some label, scope, source⟩
  · exact fun _ _ absent set => congrArg some (timedGrantEvent step absent set)

private theorem noOriginOnObsolete {s t : TimedFleet.State} {id}
    (step : TimedFleet.Step s .daemon (.base (.engine (.engine (.attemptEnded id)))) t) :
    Origin s t none := by
  have causes := timedOrigin step
  refine ⟨?_, ?_, ?_⟩
  · intro id report wrote
    obtain ⟨_, bad, _⟩ := causes.report id report wrote
    cases bad
  · intro i wait wrote
    cases (causes.wait i wait wrote).1
  · intro id g absent set
    cases causes.grant id g absent set

private theorem trainNoNewReceipt {flag s t f next p e label}
    (step : NativeFinalization.StepWith flag s f p e t next) : Origin f next label := by
  cases step <;> try exact closedOrigin rfl rfl rfl
  case record =>
    unfold NativeFinalization.recordFleet
    split <;> exact closedOrigin rfl rfl rfl
  case observeOpen =>
    unfold NativeFinalization.observeOpenFleet
    split <;> exact closedOrigin rfl rfl rfl

private theorem observedNoNewReceipt {s t : TimedFleet.State} {e label}
    (observe : AdmissionControls.DispatchObservation s e t) : Origin s t label := by
  cases observe <;> exact closedOrigin rfl rfl rfl

private theorem readyNoNewReceipt {s : TimedFleet.State} {id : SessionId} {ticket : StartClock}
    {w : World} {label} (receive : Move s.fleet.engine.world .daemon (.receiveRunning id) w) :
    Origin s (NativeTiming.acceptReady s id ticket w) label := by
  cases receive
  unfold NativeTiming.acceptReady
  split <;> exact closedOrigin rfl rfl rfl

private theorem nativeOrigin {s t : RuleRunner.State} {p event} (step : RuleRunner.Step Original s p event t) :
    Origin s.fleet t.fleet event.capturedFleet := by
  cases step <;> try exact closedOrigin rfl rfl rfl
  case fleet => exact timedOrigin (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;>
      first | exact timedOrigin (by assumption) | exact observedNoNewReceipt (by assumption) | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;>
      first | exact closedOrigin rfl rfl rfl | exact timedOrigin (by assumption) |
        exact noOriginOnObsolete (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedOrigin actual
    · exact observedNoNewReceipt observed
  case acceptReady => exact readyNoNewReceipt (by assumption)
  case recoverReady => exact readyNoNewReceipt (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact closedOrigin rfl rfl rfl
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact closedOrigin rfl rfl rfl
  case drain =>
    have addressed := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;>
      try solve | exact closedOrigin rfl rfl rfl | cases addressed
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact closedOrigin rfl rfl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact closedOrigin rfl rfl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact closedOrigin rfl rfl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with effect | ⟨_, same⟩
    · exact trainNoNewReceipt effect
    · rw [same]; exact closedOrigin rfl rfl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact closedOrigin rfl rfl rfl
    case delivery => cases ‹False›
    case finalized =>
      expose_names
      cases recorded
      unfold NativeFinalization.recordFleet
      split <;> exact closedOrigin rfl rfl rfl
  case finalization => exact trainNoNewReceipt (by assumption)
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedOrigin (Audit.originalStep publish)
    · exact closedOrigin rfl rfl rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem originAt (r : Runner Original) (n : Nat) :
    Origin (timed (r.state n)) (timed (r.state (n+1))) (r.event n).capturedFleet := by
  cases tag : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp tag).2.1]; exact closedOrigin rfl rfl rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeOrigin (by simpa only [Runner.policy, ite_self] using valid.1)
theorem appliedReportHasAuthor (r : Runner Original) (n issue id : Nat)
    (applied : AppliedFleetEffect r n issue id .reportAcceptance) :
    ∃ report, (world (r.state n)).agents.reports id = some report ∧ report.key.issue = issue := by
  have h := applied
  simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at h
  obtain ⟨report, missing, wrote, scope⟩ := h
  exact ⟨report, ((originAt r n).report id report ⟨missing, wrote⟩).elim
    (fun _ found => found.2.2), scope⟩

#print axioms appliedReportHasAuthor


theorem reportAppliedHasCapture (r : Runner Original) (n issue id : Nat)
    (applied : AppliedFleetEffect r n issue id .reportAcceptance) :
    ∃ event, (r.event n).capturedFleet = some event ∧
      NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue (.reportAcceptance, id) = true := by
  have h := applied
  simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at h
  obtain ⟨report, missing, wrote, exactIssue⟩ := h
  obtain ⟨transport, label, request, _⟩ := (originAt r n).report id report ⟨missing, wrote⟩
  exact ⟨_, label, by simp [NativeDrain.captureCommit, NativeDrain.world, request, missing, wrote, exactIssue]⟩

theorem appliedWaitHasAuthor (r : Runner Original) (n issue id deadline : Nat)
    (applied : AppliedFleetEffect r n issue id (.wait deadline)) :
    ∃ wait, (world (r.state n)).agents.waitRequests issue = some wait ∧
      wait.id = id ∧ wait.key.issue = issue ∧ wait.deadline = deadline := by
  have h := applied
  simp only [AppliedFleetEffect, reduceCtorEq, false_and, false_or, exists_false] at h
  obtain ⟨wait, exactDeadline, exactId, absent, stored⟩ := h
  obtain ⟨_, scope, source⟩ := (originAt r n).wait issue wait ⟨absent, stored⟩
  exact ⟨wait, source, exactId, scope, (OpaqueModeDrain.Kind.wait.inj exactDeadline).symm⟩

#print axioms appliedWaitHasAuthor

theorem waitAppliedHasCapture (r : Runner Original) (n issue id deadline : Nat)
    (applied : AppliedFleetEffect r n issue id (.wait deadline)) :
    ∃ event, (r.event n).capturedFleet = some event ∧
      NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue (.wait deadline, id) = true := by
  have h := applied
  simp only [AppliedFleetEffect, reduceCtorEq, false_and, false_or, exists_false] at h
  obtain ⟨wait, exactDeadline, exactId, absent, stored⟩ := h
  obtain ⟨label, exactIssue, _⟩ := (originAt r n).wait issue wait ⟨absent, stored⟩
  have sameDeadline := OpaqueModeDrain.Kind.wait.inj exactDeadline
  subst deadline
  exact ⟨_, label, by simp [NativeDrain.captureCommit, NativeDrain.world, stored, exactId, exactIssue, absent]⟩

theorem admissionAppliedHasCapture (r : Runner Original) (n issue id generation : Nat)
    (applied : AppliedFleetEffect r n issue id (.admissionGrant generation)) :
    ∃ event, (r.event n).capturedFleet = some event ∧
      NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue (.admissionGrant generation, id) = true := by
  have h := applied
  simp only [AppliedFleetEffect, reduceCtorEq, false_and, false_or, or_false, exists_false] at h
  obtain ⟨other, exactGen, res, g, x, request, scope, observed, epoch, unanswered, committed⟩ := h
  subst other
  have epoch := (OpaqueModeDrain.Kind.admissionGrant.inj exactGen).symm
  have label := (originAt r n).grant id g unanswered committed
  exact ⟨_, label, by simp [NativeDrain.captureCommit, NativeDrain.world, request, scope, observed,
    epoch, unanswered, committed]⟩

theorem appliedFleetEffectHasCapture (r : Runner Original) (n issue id : Nat)
    (kind : OpaqueModeDrain.Kind) (configured : (r.state n).native.limits = some limits)
    (applied : AppliedFleetEffect r n issue id kind) :
    ∃ event, (r.event n).capturedFleet = some event ∧
      NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue (kind, id) = true := by
  have evidence := applied
  unfold AppliedFleetEffect at evidence
  rcases evidence with ⟨rfl, attempt, loaded, scope, seen⟩ | ⟨rfl, attempt, loaded, scope, seen⟩ |
    ⟨_, rfl, _⟩ | ⟨rfl, _⟩ | ⟨rfl, _⟩ | ⟨rfl, _⟩ | ⟨rfl, _⟩ | ⟨wait, rfl, _⟩
  · exact ⟨_, observedSendCaptured r n id seen, sendAppliedHasCapture r n issue id seen ⟨attempt, loaded, scope⟩⟩
  · exact ⟨_, observedReadyCaptured r n id seen, readyAppliedHasCapture r n issue id configured seen ⟨attempt, loaded, scope⟩⟩
  · exact admissionAppliedHasCapture r n issue id _ applied
  · exact reportAppliedHasCapture r n issue id applied
  · exact appliedTypedReceiptHasCapture r n issue id .workDecision (Or.inl rfl) applied
  · exact appliedTypedReceiptHasCapture r n issue id .terminalRequest (Or.inr (Or.inl rfl)) applied
  · exact appliedTypedReceiptHasCapture r n issue id .personAsk (Or.inr (Or.inr rfl)) applied
  · exact waitAppliedHasCapture r n issue id wait.deadline applied

theorem appliedFleetReceiptOnControlledIssue (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n issue id : Nat) (kind : OpaqueModeDrain.Kind) (configured : (r.state n).native.limits = some limits)
    (controlled : (r.state n).native.drain.control issue ≠ none)
    (applied : AppliedFleetEffect r n issue id kind) :
    ∃ effect, (project r input).effectAt n issue effect ∧ effect.id = id ∧ effect.kind = kind := by
  obtain ⟨event, label, consumed⟩ := appliedFleetEffectHasCapture r n issue id kind configured applied
  have enabled : (r.state n).native.limits.isSome = true := by rw [configured]; rfl
  obtain ⟨effect, stored, addr⟩ := capturedReceiptAfterControl r input n issue (kind,id) event enabled label consumed
    controlled (fun effect found => effectRowHasExactAddress r boot n issue (kind,id) effect found)
  exact ⟨effect, stored, congrArg Prod.snd addr, congrArg Prod.fst addr⟩

#print axioms appliedFleetEffectHasCapture
#print axioms appliedFleetReceiptOnControlledIssue

#print axioms reportAppliedHasCapture
#print axioms waitAppliedHasCapture
#print axioms admissionAppliedHasCapture

end Engine.V7.Contracts.Ownership
