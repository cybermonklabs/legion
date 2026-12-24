import Engine.Proofs.R9ARecovery.DecisionOrigin
import Engine.Proofs.R9ARecovery.DecisionService
import Engine.Proofs.R9ARecovery.AuthorSlot
import Engine.Proofs.R9ARecovery.FirstFence
import Engine.Proofs.R9A.AttemptDebt

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def FirstDecision (s t : World) (id : Nat) (d : AuthoredDecision) : Prop :=
  s.agents.decisions id = some d ∧ s.dispatch.decided id = none ∧ t.dispatch.decided id = some d.work

private theorem noDecisionFromSameRows {s t : World} {id d} (first : FirstDecision s t id d)
    (same : t.dispatch.decided = s.dispatch.decided) : False := by
  obtain ⟨_, pending, wrote⟩ := first
  rw [same, pending] at wrote
  cases wrote

private theorem coreFirstDecision {s t : World} {p event id d} (move : Move s p event t)
    (first : FirstDecision s t id d) : event = .workCommitted id d := by
  cases move <;> try exact (noDecisionFromSameRows first rfl).elim
  case commitWork =>
    expose_names
    obtain ⟨signed, pending, wrote⟩ := first
    by_cases same : id = id_1
    · subst id_1
      have exactPayload := Option.some.inj (decision.symm.trans signed)
      subst d_1
      rfl
    · have impossible : s.dispatch.decided id = some d.work := by simpa [put, same] using wrote
      rw [pending] at impossible
      cases impossible

private theorem fleetFirstDecision {s t : Fleet.State} {p event id d}
    (move : Fleet.Step s p event t) (first : FirstDecision s.engine.world t.engine.world id d) :
    ∃ transport, event = .work (.answer transport) ∧ s.workRequests transport = some (.commit id d) := by
  cases move <;> try exact (noDecisionFromSameRows first rfl).elim
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    expose_names
    have label := coreFirstDecision move first
    rw [label] at allowed
    exact allowed.elim
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    case answer =>
      apply False.elim
      apply noDecisionFromSameRows first
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try rfl
      split <;> try rfl
      split <;> rfl
    all_goals exact (show False from by assumption).elim
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    case execute =>
      expose_names
      have label := coreFirstDecision commit first
      cases duty with
      | deliver report => cases label
      | commit obligation decision =>
        change V6.Event.workCommitted obligation decision = .workCommitted _ _ at label
        cases label
        exact ⟨_, rfl, sent⟩
    all_goals exact (show False from by assumption).elim
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    case accept => cases ‹TerminalCommit _ _ _› <;> exact (noDecisionFromSameRows first rfl).elim
    all_goals exact (show False from by assumption).elim

private theorem timedFirstDecision {s t : TimedFleet.State} {p event id d}
    (move : TimedFleet.Step s p event t) (first : FirstDecision (NativeDrain.world s) (NativeDrain.world t) id d) :
    ∃ transport, event = .base (.work (.answer transport)) ∧ s.fleet.workRequests transport = some (.commit id d) := by
  obtain ⟨transport, label, request⟩ := fleetFirstDecision (TimedFleet.projectsFleet move) first
  cases event <;> first | exact ⟨transport, congrArg TimedFleet.Event.base label, request⟩ | cases label

private theorem ruleFirstDecision {s t : RuleRunner.State} {p event id d}
    (move : RuleRunner.Step Original s p event t) (first : FirstDecision (world s) (world t) id d) :
    ∃ transport, event.capturedFleet = some (.base (.work (.answer transport))) ∧
      (fleet s).workRequests transport = some (.commit id d) := by
  cases move <;> try exact (noDecisionFromSameRows first rfl).elim
  case fleet =>
    obtain ⟨transport, label, request⟩ := timedFirstDecision (Audit.originalStep (by assumption)) first
    exact ⟨transport, congrArg some label, request⟩
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual =>
      obtain ⟨transport, label, request⟩ := timedFirstDecision actual first
      exact ⟨transport, congrArg some label, request⟩
    | observed actual => cases actual <;> exact (noDecisionFromSameRows first rfl).elim
    | _ => contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact (noDecisionFromSameRows first rfl).elim
    | (obtain ⟨transport, label, request⟩ := timedFirstDecision (‹TimedFleet.Step _ _ _ _›) first;
       exact ⟨transport, congrArg some label, request⟩)
    | contradiction
    | skip
    case retire =>
      obtain ⟨_, impossible, _⟩ := timedFirstDecision
        (‹TimedFleet.Step _ _ (.base (.engine (.engine (.attemptEnded _)))) _›) first
      cases impossible
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · obtain ⟨transport, label, request⟩ := timedFirstDecision actual first
      exact ⟨transport, congrArg some label, request⟩
    · cases observed <;> exact (noDecisionFromSameRows first rfl).elim
  case acceptReady | recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady at first
    split at first <;> exact (noDecisionFromSameRows first rfl).elim
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact (noDecisionFromSameRows first rfl).elim
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact (noDecisionFromSameRows first rfl).elim
  case drain =>
    have identified := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    case fleet => cases identified
    case cancelWorkerReservation =>
      cases ‹Option Nat› <;> exact (noDecisionFromSameRows first rfl).elim
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact (noDecisionFromSameRows first rfl).elim
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · cases actual <;> try exact (noDecisionFromSameRows first rfl).elim
      · unfold NativeFinalization.observeOpenFleet at first; split at first <;> exact (noDecisionFromSameRows first rfl).elim
      · unfold NativeFinalization.recordFleet at first; split at first <;> exact (noDecisionFromSameRows first rfl).elim
    · rw [same] at first; exact (noDecisionFromSameRows first rfl).elim
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    case delivery => contradiction
    case finalized =>
      expose_names
      cases recorded <;> try exact (noDecisionFromSameRows first rfl).elim
      unfold NativeFinalization.recordFleet at first
      split at first <;> exact (noDecisionFromSameRows first rfl).elim
  case finalization =>
    cases ‹NativeFinalization.Step _ _ _ _ _ _› <;> try exact (noDecisionFromSameRows first rfl).elim
    · unfold NativeFinalization.observeOpenFleet at first; split at first <;> exact (noDecisionFromSameRows first rfl).elim
    · unfold NativeFinalization.recordFleet at first; split at first <;> exact (noDecisionFromSameRows first rfl).elim
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · obtain ⟨transport, label, request⟩ := timedFirstDecision (Audit.originalStep (by assumption)) first
      exact ⟨transport, congrArg some label, request⟩
    · exact (noDecisionFromSameRows first rfl).elim
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- An accepted decision and its worker row come from the same exact work
answer and native receipt. This excludes replay and direct rejection. -/
theorem acceptedDecisionHasExactWorkerCapture (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n id : Nat) (d : AuthoredDecision)
    (signed : (world (r.state n)).agents.decisions id = some d)
    (pending : (world (r.state n)).dispatch.decided id = none)
    (committed : (world (r.state (n+1))).dispatch.decided id = some d.work)
    (owed : OwedRecord) (debt : (world (r.state n)).dispatch.obligations id = some owed) :
    ∃ transport, (r.event n).capturedFleet = some (.base (.work (.answer transport))) ∧
      let address : NativeDrain.Addr := (.workDecision, id)
      let stamp : OpaqueModeDrain.Effect := ⟨id, .workDecision, .a2, d.modeEpoch⟩
      ActiveStampWindow (r.state (n+1)) d.key.issue d.modeEpoch .a2 ∧
      ((r.state (n+1)).native.drain.rows d.key.issue).effects address = some stamp ∧
      ((r.state (n+1)).native.drain.rows d.key.issue).receipts address = some d.modeEpoch ∧
      (⟨id, d, owed, (world (r.state n)).daemon.nudged id⟩ : NativeDrain.CommittedWorker) ∈
        (r.state (n+1)).native.drain.committedWorkers := by
  have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
    have valid := r.valid n
    cases sender : r.senderEvent n with
    | none => rw [sender] at valid; simpa [Runner.policy] using valid.1
    | some action =>
      have same := ((r.senderMoveAt n action).mp sender).2.1
      exact (noDecisionFromSameRows ⟨signed, pending, committed⟩
        (congrArg (fun s : RuleRunner.State => (world s).dispatch.decided) same)).elim
  obtain ⟨transport, label, request⟩ := ruleFirstDecision move ⟨signed, pending, committed⟩
  let event : TimedFleet.Event := .base (.work (.answer transport))
  let address : NativeDrain.Addr := (.workDecision, id)
  let stamp : OpaqueModeDrain.Effect := ⟨id, .workDecision, .a2, d.modeEpoch⟩
  have cfg : (r.state n).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
  have captured : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event d.key.issue address = true := by
    change (match (fleet (r.state n)).workRequests transport with
      | some (.commit obligation payload) => decide (obligation = id ∧ payload.key.issue = d.key.issue ∧
          (world (r.state n)).agents.decisions id = some payload ∧ (world (r.state n)).dispatch.decided id = none ∧
          (world (r.state (n+1))).dispatch.decided id = some payload.work)
      | _ => false) = true
    simp [request, signed, pending, committed]
  obtain ⟨origin, earlier, _, _, _, _, _, _, _, atOrigin⟩ := authoredDecisionOpensExactNativeWindow r boot limits
    configured n id d signed
  have originalStamp := R9.queuedEffectPersists r (origin+1) d.key.issue address stamp atOrigin.queued n (by omega)
  have laterStamp := R9.queuedEffectPersists r n d.key.issue address stamp originalStamp (n+1) (by omega)
  obtain ⟨permits, native, _⟩ := move.captureEdge cfg label
  obtain ⟨row, known, active, _, _, _⟩ := (permits.2.2 d.key.issue address captured).1 stamp originalStamp
  have authorActive := active.resolve_right (by intro impossible; cases impossible.1)
  obtain ⟨next, visible, sameEpoch, sameMode⟩ := permits.1 d.key.issue row known
  have mode : NativeDrain.issueMode next = NativeDrain.issueMode row := by simp only [NativeDrain.issueMode, sameMode]
  have window := R9.ordinaryWindow (s := (r.state n).native.drain) (t := (r.state (n+1)).native.drain)
    address known visible sameEpoch mode (by rw [native]; rfl) (by rw [native]; rfl)
  refine ⟨transport, label, ⟨window.1.trans authorActive.2.1, window.2.1.trans authorActive.2.2.1,
    next, visible, sameEpoch.trans authorActive.2.2.2.1, mode.trans authorActive.2.2.2.2⟩, laterStamp, ?_, ?_⟩
  · rw [native]
    change (if NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event d.key.issue address
      then (((r.state n).native.drain.rows d.key.issue).effects address).map OpaqueModeDrain.Effect.epoch
      else ((r.state n).native.drain.rows d.key.issue).receipts address) = some d.modeEpoch
    rw [captured, originalStamp]
    rfl
  · rw [native]
    change _ ∈ (match (match (fleet (r.state n)).workRequests transport with
      | some (.commit obligation payload) =>
        if NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event payload.key.issue (.workDecision, obligation) &&
          decide (((r.state n).native.drain.rows payload.key.issue).effects (.workDecision, obligation) =
            some ⟨obligation, .workDecision, .a2, payload.modeEpoch⟩) then
          ((world (r.state n)).dispatch.obligations obligation).map (fun clock =>
            (⟨obligation, payload, clock, (world (r.state n)).daemon.nudged obligation⟩ : NativeDrain.CommittedWorker))
        else none
      | _ => none) with
      | some worker => worker :: (r.state n).native.drain.committedWorkers
      | none => (r.state n).native.drain.committedWorkers)
    simp [request, captured, originalStamp, debt, stamp, address]

#print axioms acceptedDecisionHasExactWorkerCapture

/-- The worker obligation begins at the actual accepted decision. Its
admitted slot is inherited from the authoring run, and its attempt is
still reserved without a ticket or allocation. -/
theorem workerIntentOpensExactOwedRun (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (n issue : Nat) (request : V3.RequestKey)
    (intent : (project r input).actionIntent n issue (.worker request)) :
    ∃ source : NativeDrain.CommittedWorker,
      source.decision.key = ⟨issue, request.runEpoch⟩ ∧ source.decision.request = request ∧
      (world (r.state (n+1))).dispatch.work issue request = some source.decision.work ∧
      source ∈ (r.state (n+1)).native.drain.committedWorkers ∧
      (world (r.state n)).workerIdUnclaimed source.decision.work.worker ∧
      ActiveStampWindow (r.state (n+1)) issue source.decision.modeEpoch .a2 ∧
      (timed (r.state (n+1))).starts source.decision.work.worker = none ∧
      WorkerOwed (r.state (n+1)) ⟨issue, request.runEpoch⟩ source.decision.work.worker := by
  obtain ⟨id, d, signed, kept, sameKey, exactRequest, free, committed, worker, vacant, pending, owed, debt, _⟩ :=
    workerIntentHasFreshDecisionCapture r input n issue request intent
  let source : NativeDrain.CommittedWorker := ⟨id, d, owed, (world (r.state n)).daemon.nudged id⟩
  obtain ⟨_, _, captured, stamp, receipt, member⟩ := acceptedDecisionHasExactWorkerCapture r boot limits configured
    n id d signed pending committed owed debt
  have exactIssue : d.key.issue = issue := congrArg EscalationKey.issue sameKey
  rw [exactIssue] at captured stamp receipt
  obtain ⟨origin, before, _, writer, _, _, _, _, atWriter, authority⟩ := storedDecisionHasExactAuthoredDebt r boot n id d signed
  obtain ⟨wasCurrent, wasAdmitted⟩ := authorHasCurrentAdmittedRun r boot origin d.architectAttempt d.key writer
    atWriter authority.1.symm authority.2.2.2.2
  have active := writtenWorkerRequestStartsCurrent r input n issue request intent
  have currentAtCommit : (timed (r.state (n+1))).current d.key := by simpa only [sameKey] using active
  have slot := survivingRunRetainsAdmittedSlot r boot origin (n+1) d.key (by omega) wasAdmitted
    (sameRunRemainsCurrentBetween r origin (n+1) d.key wasCurrent currentAtCommit)
  have noTicket : (timed (r.state (n+1))).starts d.work.worker = none := by
    cases present : (timed (r.state (n+1))).starts d.work.worker with
    | none => rfl
    | some ticket =>
      obtain ⟨attempt, actual, _, _⟩ := R9A.storedStartHasExactAttempt r boot (n+1) d.work.worker ticket present
      rw [vacant] at actual
      cases actual
  refine ⟨source, sameKey, exactRequest, worker, member, free.2.2, captured, noTicket, active,
    (by simpa only [sameKey] using slot), vacant, ?_, ?_⟩
  · obtain ⟨phase, epoch, row, known, rowEpoch, mode⟩ := captured
    obtain ⟨actual, found, scope, _⟩ := active
    have same := Option.some.inj (found.symm.trans known)
    subst actual
    have a2 : row.stepless = true := by cases flag : row.stepless <;> simp [NativeDrain.issueMode, flag] at mode ⊢
    exact ⟨row, known, scope, a2, phase, epoch.trans rowEpoch.symm⟩
  · obtain ⟨_, _, row, known, epoch, _⟩ := captured
    exact ⟨request, d.work, worker, rfl, rfl, row, id, d, known, kept, sameKey, epoch.symm, exactRequest,
      rfl, committed, by simpa only [epoch] using stamp, by simpa only [epoch] using receipt⟩

#print axioms workerIntentOpensExactOwedRun

end Engine.V7.Contracts.Proofs.R9ARecovery
