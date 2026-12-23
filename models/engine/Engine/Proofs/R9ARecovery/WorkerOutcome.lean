import Engine.Contracts
import Engine.Proofs.R9ARecovery.IssueFootprint

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem readyKeepsEmittedTurn (f : TimedFleet.State) (attempt : SessionId)
    (ticket : StartClock) (after : World) (turn : WorkerTurn)
    (emitted : after.daemon.workerOutbox = turn :: (NativeDuties.world f).daemon.workerOutbox) :
    (NativeDuties.world (NativeTiming.acceptReady f attempt ticket after)).daemon.workerOutbox =
      turn :: (NativeDuties.world f).daemon.workerOutbox := by
  unfold NativeTiming.acceptReady
  split <;> exact emitted

private theorem readyEdgeEmits {rules : Rules} {s t : RuleRunner.State} {p event id}
    {turn : WorkerTurn} (move : RuleRunner.Step rules s p event t)
    (label : event = .acceptReady id ∨ event = .recoverReady id)
    (pending : (world s).daemon.attempts id = some ⟨turn.key, .worker, .pending⟩)
    (ticket : (world s).daemon.workerTickets id = some turn) :
    (world t).daemon.workerOutbox = turn :: (world s).daemon.workerOutbox := by
  rcases label with rfl | rfl <;> cases move <;>
    exact readyKeepsEmittedTurn _ _ _ _ _ (Move.readyDispatchesWorkerTurn (by assumption) pending ticket)

/-- Accepted or recovered ready emits the work recorded on that exact
worker ticket. A send on its own is not a committed worker action. -/
theorem nativeReadyRecordsWorkerAction (r : Runner Original) (input : InputTrace)
    (n issue attempt : Nat) (request : V3.RequestKey) (turn : WorkerTurn)
    (selected : r.event n = .acceptReady attempt ∨ r.event n = .recoverReady attempt)
    (scope : turn.key = ⟨issue, request.runEpoch⟩) (requestId : turn.request = request)
    (ticket : (world (r.state n)).daemon.workerTickets attempt = some turn)
    (pending : (world (r.state n)).daemon.attempts attempt = some ⟨turn.key, .worker, .pending⟩) :
    DispositionAt r (project r input) n n issue (.worker request) .committed := by
  have projectTurn : (world (r.state (n+1))).daemon.workerOutbox =
      turn :: (world (r.state n)).daemon.workerOutbox := by
    rcases selected with label | label
    · exact readyEdgeEmits (r.nativeStepAt n _ label (by intro a impossible; cases impossible))
        (Or.inl rfl) pending ticket
    · exact readyEdgeEmits (r.nativeStepAt n _ label (by intro a impossible; cases impossible))
        (Or.inr rfl) pending ticket
  exact ⟨turn, scope, requestId, projectTurn⟩

/-- The observed timeout, queue expiry, or refusal is itself the exact worker
outcome. No later availability condition is needed to classify it. -/
theorem observedWorkerFailureIsDisposition {rules : Rules} (r : Runner rules) (b : Boundary)
    (origin n issue attempt : Nat) (request : V3.RequestKey)
    (failed : WorkerFailureAt r b origin n issue request attempt) :
    DispositionAt r b origin n issue (.worker request) .failed := ⟨request, attempt, rfl, failed⟩

#print axioms nativeReadyRecordsWorkerAction
#print axioms observedWorkerFailureIsDisposition

private theorem configuredConnectedSelectsNativeReady {rules : Rules} {s t : RuleRunner.State} {p event id}
    {limits : Limits} (move : RuleRunner.Step rules s p event t)
    (cfg : s.native.limits = some limits) (seen : timedEvent event = some (.connected id)) :
    event = .acceptReady id ∨ event = .recoverReady id := by
  cases event <;> try contradiction
  case acceptReady i =>
    have exactId : i = id := TimedFleet.Event.connected.inj (Option.some.inj seen)
    exact Or.inl (congrArg RuleRunner.Event.acceptReady exactId)
  case recoverReady i =>
    have exactId : i = id := TimedFleet.Event.connected.inj (Option.some.inj seen)
    exact Or.inr (congrArg RuleRunner.Event.recoverReady exactId)
  case fleet e =>
    have label : e = .connected id := Option.some.inj seen
    subst e
    cases move <;> expose_names <;>
      simp [RuleRunner.Rules.permitsNativeFleet, cfg] at native
  case gap e =>
    cases e <;> try contradiction
    have label : ‹TimedFleet.Event› = .connected id := Option.some.inj seen
    cases label
    cases move <;> expose_names <;>
      simp [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, cfg] at native
  case dutyInput duty _ => cases duty <;> cases seen
  case duties e =>
    cases e <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

/-- A configured ready outcome commits the exact worker turn on the actual
acceptance/recovery edge, not on the send or an unrelated running sample. -/
theorem configuredWorkerConnectionCommits (r : Runner Original) (input : InputTrace)
    (origin n issue attempt : Nat) (request : V3.RequestKey) (turn : WorkerTurn)
    {limits : Limits} (cfg : (r.state n).native.limits = some limits)
    (seen : Seen r n (.connected attempt))
    (scope : turn.key = ⟨issue, request.runEpoch⟩) (requestId : turn.request = request)
    (ticket : (world (r.state n)).daemon.workerTickets attempt = some turn)
    (pending : (world (r.state n)).daemon.attempts attempt = some ⟨turn.key, .worker, .pending⟩) :
    DispositionAt r (project r input) origin n issue (.worker request) .committed := by
  have move := r.nativeStepAt n _ rfl (by
    intro a wrong
    change timedEvent (r.event n) = _ at seen
    rw [wrong] at seen
    cases seen)
  exact nativeReadyRecordsWorkerAction r input n issue attempt request turn
    (configuredConnectedSelectsNativeReady move cfg seen) scope requestId ticket pending

#print axioms configuredWorkerConnectionCommits

/-- The exact settlement cut for an issued worker is either a durable action
outcome, or invalidation of the old launch. Invalidating a launch at a mode
fence is not, by itself, a receipt or a completed handoff. -/
theorem exactWorkerSettlementRecordsOutcomeOrInvalidation (r : Runner Original) (input : InputTrace)
    (origin n issue attempt : Nat) (request : V3.RequestKey) (work : V3.WorkRequest) (ticket : StartClock)
    (turn : WorkerTurn) {limits : Limits} (cfg : (r.state n).native.limits = some limits)
    (asked : (world (r.state origin)).dispatch.work issue request = some work)
    (reserved : work.worker = attempt) (ticketKey : ticket.key = ⟨issue, request.runEpoch⟩)
    (role : ticket.role = .worker) (pending : (timed (r.state n)).pending attempt ticket)
    (stamped : (world (r.state n)).daemon.workerTickets attempt = some turn)
    (turnKey : turn.key = ticket.key) (turnRequest : turn.request = request)
    (settled : StartSettled r (project r input) n attempt ticket) :
    (∃ disposition, DispositionAt r (project r input) origin n issue (.worker request) disposition) ∨
      StartNoLongerOwed r (project r input) n attempt ticket.key := by
  rcases settled with ⟨seen, _, _, _⟩ | ⟨closed, notSent⟩ | ⟨_, ended, failure⟩
  · have live : (world (r.state n)).daemon.attempts attempt = some ⟨turn.key, .worker, .pending⟩ :=
      by simpa only [turnKey, role] using pending.2.2
    exact Or.inl ⟨.committed, configuredWorkerConnectionCommits r input origin n issue attempt request turn
      cfg seen (turnKey.trans ticketKey) turnRequest stamped live⟩
  · rcases closed with sent | ⟨notOwed, _⟩ | ⟨_, unsent, due, expired, _, ended⟩
    · exact (notSent sent).elim
    · exact Or.inr notOwed
    · have failed : WorkerFailureAt r (project r input) origin n issue request attempt :=
        ⟨work, ticket, asked, reserved, pending.1, ticketKey, role, pending.2.1,
          by simpa only [role] using ended, Or.inl ⟨expired, unsent, due⟩⟩
      exact Or.inl ⟨.failed, observedWorkerFailureIsDisposition r (project r input) origin n issue attempt request failed⟩
  · have isWorkerEnded : (world (r.state (n+1))).daemon.attempts attempt = some ⟨ticket.key, .worker, .ended⟩ :=
      by simpa only [role] using ended
    have cause :
        (timed (r.state n)).sent attempt = some () ∧
          ((Seen r n (.timeout attempt) ∧ (fleet (r.state (n+1))).engine.failures attempt = some .firstTurnTimedOut) ∨
           (Seen r n (.runtimeRefused attempt) ∧ (fleet (r.state (n+1))).engine.failures attempt = some .runtimeRefused)) := by
      rcases failure with ⟨label, sent, written⟩ | ⟨label, sent, written⟩
      · exact ⟨sent, Or.inl ⟨label, written⟩⟩
      · exact ⟨sent, Or.inr ⟨label, written⟩⟩
    have failed : WorkerFailureAt r (project r input) origin n issue request attempt :=
      ⟨work, ticket, asked, reserved, pending.1, ticketKey, role, pending.2.1, isWorkerEnded, Or.inr cause⟩
    exact Or.inl ⟨.failed, observedWorkerFailureIsDisposition r (project r input) origin n issue attempt request failed⟩

#print axioms exactWorkerSettlementRecordsOutcomeOrInvalidation

private theorem workerTimedStep {s t : RuleRunner.State} {p e key id}
    (move : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (.worker key id)) :
    TimedFleet.Step s.fleet p (.worker key id) t.fleet := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case fleet =>
    subst_vars
    exact Audit.originalStep (by assumption)
  case admission =>
    subst_vars
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual => exact actual
    | observed actual => cases actual
    | _ => contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp at seen
    subst_vars
    assumption
  case parent =>
    subst_vars
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact actual
    · cases observed
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at seen
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.timedEvent] at seen
    cases ‹NativeDuties.Duty› <;> simp at seen
  case eligibility => simp [RuleRunner.EligibilityVerdict.event] at seen
  case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem timedWorkerWritesTurn {f g : TimedFleet.State} {p key id}
    (move : TimedFleet.Step f p (.worker key id) g) :
    ∃ row req work, (NativeDrain.world f).dispatch.issues key.issue = some row ∧
      (NativeDrain.world f).dispatch.work key.issue req = some work ∧ req.runEpoch = key.epoch ∧
      work.worker = id ∧ (NativeDrain.world g).daemon.workerTickets id =
        some ⟨key, req, work, id, row.modeEpoch⟩ := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  exact Engine.V7.Step.workerIntentStampsTurn (‹Engine.V7.Step _ _ _ _›)

/-- The actual allocation edge records its request-bound worker turn.
The numeric attempt ID and issue epoch alone do not identify a send. -/
theorem workerAllocationWritesExactTurn (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (seen : Seen r n (.worker key id)) :
    ∃ row req work, (world (r.state n)).dispatch.issues key.issue = some row ∧
      (world (r.state n)).dispatch.work key.issue req = some work ∧ req.runEpoch = key.epoch ∧
      work.worker = id ∧ (world (r.state (n+1))).daemon.workerTickets id =
        some ⟨key, req, work, id, row.modeEpoch⟩ := by
  have move := r.nativeStepAt n _ rfl (by
    intro a wrong
    change timedEvent (r.event n) = _ at seen
    rw [wrong] at seen
    cases seen)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  exact timedWorkerWritesTurn (workerTimedStep move seen)

#print axioms workerAllocationWritesExactTurn

/-- Of the start-level invalidation cases, run replacement and exact
authorized cancellation already settle the worker's action. A same-run
mode change still needs its authoritative typed outcome. -/
theorem workerInvalidationHasDispositionOrModeChanged (r : Runner Original) (b : Boundary)
    (origin n issue attempt : Nat) (request : V3.RequestKey) (work : V3.WorkRequest)
    (later : origin ≤ n) (initial : (timed (r.state origin)).current ⟨issue, request.runEpoch⟩)
    (stored : (world (r.state origin)).dispatch.work issue request = some work)
    (reserved : work.worker = attempt)
    (cleared : StartNoLongerOwed r b n attempt ⟨issue, request.runEpoch⟩) :
    (∃ disposition, DispositionAt r b origin n issue (.worker request) disposition) ∨
    ∃ row, (world (r.state n)).dispatch.issues issue = some row ∧ row.modeEpoch ≠ b.attemptMode attempt := by
  rcases cleared with notCurrent | modeChanged | cancelled
  · rcases currentRunHasCurrentOrReplacement r origin n ⟨issue, request.runEpoch⟩ later initial with current | replaced
    · exact (notCurrent current).elim
    · exact Or.inl ⟨.obsolete, ⟨issue, request.runEpoch⟩, rfl, replaced⟩
  · exact Or.inr modeChanged
  · have exactCancelled : b.cancelledStart n work.worker := reserved.symm ▸ cancelled
    have ordinaryCancellation : ∃ req value, ActionId.worker request = .worker req ∧
        (world (r.state origin)).dispatch.work issue req = some value ∧ b.cancelledStart n value.worker :=
      ⟨request, work, rfl, stored, exactCancelled⟩
    exact Or.inl ⟨.cancelled, Or.inl ordinaryCancellation⟩

#print axioms workerInvalidationHasDispositionOrModeChanged

end Engine.V7.Contracts.Proofs.R9ARecovery
