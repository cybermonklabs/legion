import Engine.FleetRuleControls
import Engine.AdmissionRuleControls
import Engine.GapRuleControls
import Engine.ParentRuleControls
import Engine.OpaqueMerge
import Engine.OpaqueModeDrain
import Engine.RequestTransport
import Engine.ParentCapacityControls
import Engine.NativeTiming
import Engine.WorkerDueSource
import Engine.NativeDrain
import Engine.NativeDuties
import Engine.NativeDutyDrain
import Engine.NativeChoice

namespace Engine.V7.RuleRunner

open TimedFleet

open Engine.V6

inductive Ingress where
  | ready (attempt : SessionId)
  | stopFeed (receipt : StopReceipt)

structure SavedReady where
  ticket : StartClock
  stamp : OpaqueModeDrain.Effect
  arrival : Nat

/-- This issue is owned by the stepless decider at this run and mode epoch.
Process availability is a separate condition, not a test of who owes work. -/
def nativeDeciderOwns (drain : NativeDrain.State) (f : TimedFleet.State) (key : EscalationKey) : Prop :=
  ∃ row, (NativeDrain.world f).dispatch.issues key.issue = some row ∧
    key = row.key key.issue ∧ row.stepless = true ∧
    (drain.ledger f key.issue).phase = .active .a2 ∧
    (drain.ledger f key.issue).epoch = row.modeEpoch

/-- One exact committed request authorizes this worker ID in the current
mode. This does not identify which request disposition an ID answers. -/
def currentWorkerAuthorization (drain : NativeDrain.State) (f : TimedFleet.State)
    (key : EscalationKey) (id : SessionId) : Prop :=
  let w := NativeDrain.world f
  let rows := drain.rows key.issue
  ∃ req work, w.dispatch.work key.issue req = some work ∧ req.runEpoch = key.epoch ∧ work.worker = id ∧
    ∃ row decisionId decision, w.dispatch.issues key.issue = some row ∧
      w.agents.decisions decisionId = some decision ∧
      decision.key = key ∧ decision.modeEpoch = row.modeEpoch ∧ decision.request = req ∧ decision.work = work ∧
      w.dispatch.decided decisionId = some work ∧
      rows.effects (.workDecision, decisionId) = some ⟨decisionId, .workDecision, .a2, row.modeEpoch⟩ ∧
      rows.receipts (.workDecision, decisionId) = some row.modeEpoch

structure ReleaseDebt where
  architect : Nat → EscalationKey → Prop := fun _ _ => False
  worker : Nat → EscalationKey → SessionId → Prop := fun _ _ _ => False
  -- History of IDs that inherited gap protection. Settled IDs cannot pass
  -- the pending/unsent guards on queue expiry and are never reused.
  issued : SessionId → Prop := fun _ => False

structure NativeState where
  readyAt : Table SessionId Nat := fun _ => none
  savedReady : Table SessionId SavedReady := fun _ => none
  stopAt : Table StopReceipt Nat := fun _ => none
  limits : Option NativeTiming.Limits := none
  pendingInput : Option Ingress := none
  spent : SessionId → Nat := fun _ => 0
  workers : NativeWorker.State := {}
  workerSources : WorkerDueSource.State := {}
  drain : NativeDrain.State := {}
  duties : NativeDuties.State := {}
  dutyDrain : NativeDutyDrain.State := {}
  firstDeliveryAt : Table (NativeDuties.Duty × SessionId) Nat := fun _ => none
  finalization : NativeFinalization.State := {}
  releaseEnds : Table Nat Unit := fun _ => none
  releasePending : Table SessionId (Nat × StartClock) := fun _ => none
  blockers : IssueId → List IssueId := fun _ => []
  lastVerdict : Table IssueId Nat := fun _ => none
  releaseDebt : ReleaseDebt := {}
  choice : NativeChoice.State := {}
  pendingRelease : Option (Nat × ReleaseActor) := none

def NativeState.captureDutyInput (s : NativeState) (next : NativeDuties.State)
    (finalization : NativeFinalization.State) (duty : NativeDuties.Duty) (attempt : SessionId)
    (now : Nat) : NativeState :=
  let address := (duty, attempt)
  { s with
    duties := next
    finalization
    firstDeliveryAt := if (s.duties.reads address).isNone && (next.reads address).isSome &&
        (s.firstDeliveryAt address).isNone then
      put s.firstDeliveryAt address (some now) else s.firstDeliveryAt }

def NativeState.recordReleaseEnd (s : NativeState) (release : Fleet.Release) (episode : Nat) : NativeState :=
  if release = .active episode then { s with releaseEnds := put s.releaseEnds episode (some ()) }
  else s

def NativeState.ingest (s : NativeState) (now : Nat) (event : Ingress) : NativeState :=
  let buffered := { s with pendingInput := some event }
  match event with
  | .ready id => { buffered with readyAt := put s.readyAt id ((s.readyAt id).orElse fun _ => some now) }
  | .stopFeed stop => { buffered with stopAt := put s.stopAt stop ((s.stopAt stop).orElse fun _ => some now) }

theorem NativeState.ingestKeepsLimits (s : NativeState) (now : Nat) (event : Ingress) :
    (s.ingest now event).limits = s.limits := by
  cases event <;> rfl

def NativeState.afterFleet (s : NativeState) (before after : TimedFleet.State) : NativeState :=
  { s with
    spent := if s.limits.isSome then NativeTiming.meters before s.spent after.now else s.spent
    pendingRelease := s.pendingRelease.bind fun queued =>
      match before.fleet.release, after.fleet.release with
      | .ready _, .active _ => none
      | _, _ => some queued }

private def NativeState.captureReleasePending (s : NativeState) (before : TimedFleet.State)
    (event : TimedFleet.Event) : Table SessionId (Nat × StartClock) :=
  match s.limits, event with
  | some _, .finishRelease episode => fun id =>
    match before.starts id, before.sent id, before.results id, before.fleet.engine.world.daemon.attempts id with
    | some ticket, none, none, some ⟨key, role, .pending⟩ =>
      if key = ticket.key ∧ role = ticket.role then some (episode, ticket) else none
    | _, _, _, _ => none
  | _, _ => s.releasePending

theorem NativeState.captureReleasePendingQuiet (s : NativeState) (before : TimedFleet.State)
    {event : TimedFleet.Event} (quiet : NativeDrain.NoAuthoring event) :
    s.captureReleasePending before event = s.releasePending := by
  cases quiet <;> cases cfg : s.limits <;> simp [NativeState.captureReleasePending, cfg]

@[simp] theorem NativeState.captureReleasePendingTick (s : NativeState) (before : TimedFleet.State) :
    s.captureReleasePending before .tick = s.releasePending :=
  s.captureReleasePendingQuiet before .tick

private def NativeState.captureReleaseDebt (s : NativeState) (before : TimedFleet.State)
    (event : TimedFleet.Event) : ReleaseDebt :=
  let debt := s.releaseDebt
  match s.limits, event with
  | some _, .finishRelease episode =>
    { debt with
      architect := fun gap key => gap = episode ∧ before.fleet.release = .active episode ∧
        before.fleet.admission.wanted key ∧ ¬ LiveOrReplacing before.fleet.engine.world key ∧
        nativeDeciderOwns s.drain before key
      worker := fun gap key id => gap = episode ∧ before.fleet.release = .active episode ∧
        before.current key ∧ before.fleet.hasAdmittedSlot key ∧
        before.fleet.engine.world.daemon.attempts id = none ∧
        nativeDeciderOwns s.drain before key ∧ currentWorkerAuthorization s.drain before key id }
  | some _, .start key id =>
    { debt with issued := fun j => debt.issued j ∨
      j = id ∧ ∃ gap, before.fleet.release = .ready gap ∧ debt.architect gap key }
  | some _, .worker key id =>
    { debt with issued := fun j => debt.issued j ∨
      j = id ∧ ∃ gap, before.fleet.release = .ready gap ∧ debt.worker gap key id }
  | _, _ => debt

theorem NativeState.captureReleaseDebtQuiet (s : NativeState) (before : TimedFleet.State)
    {event : TimedFleet.Event} (quiet : NativeDrain.NoAuthoring event) :
    s.captureReleaseDebt before event = s.releaseDebt := by
  cases quiet <;> cases cfg : s.limits <;> simp [NativeState.captureReleaseDebt, cfg]

@[simp] theorem NativeState.captureReleaseDebtTick (s : NativeState) (before : TimedFleet.State) :
    s.captureReleaseDebt before .tick = s.releaseDebt :=
  s.captureReleaseDebtQuiet before .tick

def NativeState.captureChoice (s : NativeState) (before after : TimedFleet.State) : NativeChoice.State :=
  if s.limits.isSome then s.choice.capture before after else s.choice

/-- A worker can end before the autonomous exhaustion handler runs. Classify
that actual end using the worker's already accumulated spend and exact run. -/
def NativeState.captureWorkerEnd (s : NativeState) (before after : TimedFleet.State)
    (event : TimedFleet.Event) : NativeWorker.State :=
  match s.limits with
  | none => s.workers
  | some limits =>
    match event with
    | .base (.engine (.engine (.attemptEnded id))) => classify id limits
    | _ => s.workers
where
  classify (id : SessionId) (limits : NativeTiming.Limits) : NativeWorker.State :=
    let w := before.fleet.engine.world
    match w.daemon.attempts id with
    | some ⟨key, .worker, .running⟩ =>
      match w.dispatch.issues key.issue with
      | some row =>
        letI : Decidable row.active := by unfold Issue.active; infer_instance
        if row.active ∧ row.key key.issue = key ∧ limits.workerBudget key.issue ≤ s.spent id ∧
            after.fleet.engine.world.daemon.attempts id = some ⟨key, .worker, .ended⟩ ∧
            s.workers.exhausted id = none then
          s.workers.recordExhaustion id key
        else s.workers
      | none => s.workers
    | _ => s.workers

theorem NativeState.captureWorkerEndQuiet (s : NativeState) (before after : TimedFleet.State)
    {event : TimedFleet.Event} (quiet : NativeDrain.NoAuthoring event) :
    s.captureWorkerEnd before after event = s.workers := by
  unfold captureWorkerEnd
  split <;> cases quiet <;> rfl

@[simp] theorem NativeState.captureWorkerEndTick (s : NativeState) (before after : TimedFleet.State) :
    s.captureWorkerEnd before after .tick = s.workers :=
  s.captureWorkerEndQuiet before after .tick

def NativeState.captureFleet (s : NativeState) (before : TimedFleet.State) (event : TimedFleet.Event)
    (after : TimedFleet.State) : NativeState :=
  { s.afterFleet before after with
    drain := if s.limits.isSome then s.drain.afterFleet before event after else s.drain
    duties := if s.limits.isSome then s.duties.captureFleet before after event else s.duties
    workers := s.captureWorkerEnd before after event
    releasePending := s.captureReleasePending before event
    releaseDebt := s.captureReleaseDebt before event
    choice := if s.limits.isSome && NativeChoice.observesFleet event then s.choice.capture before after else s.choice }

def NativeState.captureGap (s : NativeState) (before : TimedFleet.State) (event : GapControls.Event)
    (after : TimedFleet.State) : NativeState :=
  match s.limits with
  | none => s
  | some _ =>
    match event with
    | .fleet event => s.captureFleet before event after
    | _ => s.afterFleet before after

theorem NativeState.terminalAnswerSupersedesChoice (s : NativeState) (before after : TimedFleet.State)
    (limits : NativeTiming.Limits) (configured : s.limits = some limits)
    (id : Nat) (key : EscalationKey) (since : Nat) (owed : s.choice.candidate key since)
    (invalidated : ¬ NativeChoice.idleScope after key) :
    let ordinary := s.captureFleet before (.base (.terminal (.answer id))) after
    let replayed := s.captureGap before (.fleet (.base (.terminal (.answer id)))) after
    (¬ ordinary.choice.candidate key since ∧ ordinary.choice.superseded key since) ∧
    (¬ replayed.choice.candidate key since ∧ replayed.choice.superseded key since) := by
  have captured := s.choice.captureInvalidatedCandidate before after key since owed invalidated
  simpa [NativeState.captureFleet, NativeState.captureGap, configured, NativeChoice.observesFleet] using
    And.intro captured captured

#print axioms NativeState.terminalAnswerSupersedesChoice

def NativeState.sessionProvenance (s : NativeState) (id : Nat) : Option (SessionId × Nat) :=
  (s.workerSources.sourceFor id).orElse fun _ => s.duties.sourceFor id

theorem NativeState.captureGapKeepsLimits (s : NativeState) (before after : TimedFleet.State)
    (event : GapControls.Event) : (s.captureGap before event after).limits = s.limits := by
  cases configured : s.limits <;> cases event <;>
    simp [NativeState.captureGap, NativeState.captureFleet, NativeState.afterFleet, configured]

noncomputable def NativeState.afterAttachedMode (s : NativeState) (fleet : TimedFleet.State) (issue : IssueId)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) : NativeState :=
  { s with drain := if s.limits.isSome then
      (s.drain.switchAttachedGrants fleet issue next event).followAttached issue next event
    else s.drain }

theorem NativeState.afterAttachedModeDefault (fleet : TimedFleet.State) (issue : IssueId)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ({} : NativeState).afterAttachedMode fleet issue next event = {} := rfl

-- A cutover trace attaches the opaque ledger to one Dispatch issue. The
-- fleet row and the ledger change in the same mode step.
structure State where
  fleet : TimedFleet.State
  merge : OpaqueMerge.State
  mode : OpaqueModeDrain.State
  modeIssue : Option IssueId := none
  gap : Option GapControls.Cursor := none
  request : Option RequestTransport.Cursor := none
  native : NativeState := {}

structure Rules where
  fleet : Audit.Variant := .original
  merge : OpaqueMerge.Variant := .original
  mode : OpaqueModeDrain.Variant := .original
  admission : AdmissionControls.Variant := .original
  gap : GapControls.Variant := .original
  readsGitBeforeSend : Bool := false
  request : RequestTransport.Variant := .original
  parent : ParentCapacityControls.Variant := .original
  replacesUnread : Bool := false
  dropsCrashedReady : Bool := false
  authorsForeignStart : Bool := false
  dropsDutyHandover : Bool := false
  replacesAfterFence : Bool := false
  growsDutyCut : Bool := false
  wakesAfterFence : Bool := false
  authorsWaitAfterFence : Bool := false

def State.pendingInheritedWorkerNudge (s : State) (owed : Nat) : Prop :=
  ∃ attempt record stamp, s.native.drain.workerCancellations attempt = some record ∧
    record.successor = some owed ∧ record.source.nudge = some stamp ∧
    (NativeDrain.world s.fleet).daemon.nudged owed = none

def State.carriedWorkerNudgeEnabled (s : State) (attempt owed stamp : Nat) : Prop :=
  let w := NativeDrain.world s.fleet
  ∃ record, s.native.drain.workerCancellations attempt = some record ∧
    record.successor = some owed ∧ record.source.nudge = some stamp ∧
    w.dispatch.obligations owed = some record.source.clock ∧
    w.dispatch.decided owed = none ∧
    let key := record.source.clock.key
    let installed := s.native.drain.ledger s.fleet key.issue
    s.native.limits.isSome = true ∧ s.fleet.current key ∧ w.daemon.nudged owed = none ∧
    ∃ row, w.dispatch.issues key.issue = some row ∧
      installed.phase = .active (NativeDrain.issueMode row) ∧ installed.epoch = row.modeEpoch ∧
      s.native.dutyDrain.workerNudges (key.issue, owed) =
        some ⟨attempt, record.source, record.fence, some installed.epoch⟩ ∧
      record.fence ≤ installed.epoch

def State.applyCarriedWorkerNudge (s : State) (owed stamp : Nat) : State :=
  { s with fleet := NativeTiming.mapDaemon s.fleet fun d =>
    { d with nudged := put d.nudged owed (some stamp) } }

def State.nativeStampedArchitect (s : State) (key : EscalationKey) (id : SessionId) : Prop :=
  nativeDeciderOwns s.native.drain s.fleet key ∧
    (s.native.drain.rows key.issue).effects (.start, id) =
      some ⟨id, .start, .a2, (s.native.drain.ledger s.fleet key.issue).epoch⟩

def Rules.permitsSilentReplacement (rules : Rules) (s : State) (key : EscalationKey) (id : SessionId) : Prop :=
  s.nativeStampedArchitect key id ∨ rules.replacesAfterFence = true

/-- Waking clears the exact answered registration. Only its current native
decider can make that write; it does not need a live architect. -/
def Rules.permitsWake (rules : Rules) (s : State) (issue : IssueId) : Prop :=
  let w := s.fleet.fleet.engine.world
  ∃ id ask, w.daemon.personWaits issue = some id ∧ w.dispatch.personAsks id = some ask ∧
    w.dispatch.personAnswers id = some () ∧ ask.key.issue = issue ∧ s.fleet.fleet.hasAdmittedSlot ask.key ∧
    (nativeDeciderOwns s.native.drain s.fleet ask.key ∨ rules.wakesAfterFence = true)

/-- Ask and wait authoring use the acting attempt's installed native stamp.
Deferred registration does not reauthorize the old author. -/
def Rules.permitsWaitWriter (rules : Rules) (s : State) (key : EscalationKey) (attempt : SessionId) : Prop :=
  s.nativeStampedArchitect key attempt ∨ rules.authorsWaitAfterFence = true

/-- A planted fault makes dispatching an owed start depend on the protected head.
    The correct engine receives only the recorded start intent. -/
def Rules.permitsFleetEvent (rules : Rules) (s : State) : TimedFleet.Event → Prop
  | .send _ => rules.readsGitBeforeSend = false ∨ s.merge.base.revision = ⟨0⟩
  | _ => True

def Rules.allowsNormal (rules : Rules) (native : NativeState) : Prop :=
  match native.pendingInput with
  | none => True
  | some (.ready _) => rules.fleet = .ignoresReadyPriority
  | some (.stopFeed _) => rules.fleet = .delaysStopIntake

def Rules.permitsCompetingStart (rules : Rules) (s : State) : Prop :=
  if rules.fleet = .skipsReleaseDrain then s.native.pendingRelease = none else True

def Rules.permitsReleaseBegin (rules : Rules) (s : State) (episode : Nat) (t : TimedFleet.State) : Prop :=
  (s.native.pendingRelease = none ∧ (rules.fleet ≠ .skipsReleaseDrain ∨ s.fleet.canPauseForRelease)) ∨
  ∃ actor, s.native.pendingRelease = some (episode, actor) ∧ t.releaseActor = some actor

def Rules.permitsEpoch (rules : Rules) (s : TimedFleet.State) (key : EscalationKey) : Prop :=
  (∀ id attempt, s.fleet.engine.world.daemon.attempts id = some attempt →
    attempt.key.issue = key.issue → attempt.key.epoch < key.epoch → attempt.phase = .ended) ∨
    rules.gap = .countsActBeforeRetirement

theorem Rules.permitsEpochZero (rules : Rules) (s : TimedFleet.State) (key : EscalationKey)
    (zero : key.epoch = 0) : rules.permitsEpoch s key := by
  refine Or.inl fun _ _ _ _ earlier => ?_
  omega

def Rules.authorizesStartAction (rules : Rules) (s : TimedFleet.State) (key : EscalationKey)
    (role : Role) : Prop :=
  s.current key ∨ (rules.fleet = .startsBeforeGrant ∧ role = .architect ∧ s.grantInFlight key ∧
    ∃ row, s.fleet.engine.world.dispatch.issues key.issue = some row ∧ row.row.status = .todo)

def State.validReady (s : State) (id : SessionId) (frame : SavedReady) : Prop :=
  let key := frame.ticket.key
  let ledger := s.native.drain.ledger s.fleet key.issue
  s.fleet.pending id frame.ticket ∧ s.fleet.sent id = some () ∧
  s.fleet.fleet.engine.world.daemon.runtimeOutbox id = some key ∧
  frame.arrival < frame.ticket.dueAt ∧
  ledger.effects (.executionGrant, id) = some frame.stamp ∧
  frame.stamp.id = id ∧ frame.stamp.kind = .executionGrant ∧
  ledger.phase = .active frame.stamp.mode ∧ ledger.epoch = frame.stamp.epoch ∧
  ledger.receipts (.executionGrant, id) = none ∧ ledger.dispositions (.executionGrant, id) = none ∧
  ∃ row, s.fleet.fleet.engine.world.dispatch.issues key.issue = some row ∧
    key = row.key key.issue ∧ row.active ∧ row.stepless = true ∧
    row.modeEpoch = frame.stamp.epoch ∧ NativeDrain.issueMode row = frame.stamp.mode

def State.protectedReady (s : State) (id : SessionId) : Prop :=
  ∃ frame, s.native.savedReady id = some frame ∧ s.validReady id frame

def Rules.deferReady (rules : Rules) (s : State) (id : SessionId) (frame : SavedReady) : Prop :=
  rules.dropsCrashedReady = false ∧ s.native.limits.isSome = true ∧
  s.native.savedReady id = none ∧ frame.arrival = s.fleet.now ∧ s.validReady id frame ∧
  (s.native.drain.ledger s.fleet frame.ticket.key.issue).process = .crashed

@[simp] theorem State.noProtectedReady {s : State} {id : SessionId} (missing : s.native.savedReady id = none) :
    ¬ s.protectedReady id := by
  rintro ⟨frame, found, _⟩
  rw [missing] at found
  cases found

private def RetainedNudge (s : State) (limits : NativeTiming.Limits) (id : Nat) : Prop :=
  let w := s.fleet.fleet.engine.world
  ∃ owed record, w.dispatch.obligations id = some owed ∧ w.dispatch.decided id = none ∧
    s.native.workers.retained (id, owed.deadline) = some record ∧ record.deadline = owed.deadline ∧
    w.daemon.nudged id = some owed.deadline ∧
    w.currentArchitect owed.key record.architect ∧
    s.fleet.current owed.key ∧
    w.daemon.attempts record.worker = some ⟨owed.key, .worker, .running⟩ ∧
    s.native.spent record.worker < limits.workerBudget owed.key.issue

/-- A stuttering moved-parent handler must still have a genuinely enabled
configured enqueue. Checking the stuttering poststate alone cannot establish
the lost write's admission deadline and clock. -/
def Rules.permitsMovedParentReconciliation (rules : Rules) (s : State) (limits : NativeTiming.Limits)
    (event : TimedFleet.Event) : Prop :=
  match rules.fleet with
  | .skipsMovedParentReconciliation old new =>
    (event = .base (.engine (.cancelParentChoice old)) ∨ event = .base (.engine (.enqueue new))) →
      Audit.MovedParentReconciliation s.fleet old new →
      ∃ next, TimedFleet.Step s.fleet .daemon (.base (.engine (.enqueue new))) next ∧
        NativeTiming.parentEnvelope s.fleet next new limits
  | _ => True

def Rules.permitsNativeFleet (rules : Rules) (s : State) (e : TimedFleet.Event) (t : TimedFleet.State) : Prop :=
  match s.native.limits with
  | none => if rules.fleet = .renudgesAfterRetention then
      match e with
      | .base (.engine (.engine (.nudgeArchitect id))) => s.fleet.fleet.engine.world.daemon.nudged id = none
      | _ => True
    else True
  | some limits =>
    rules.allowsNormal s.native ∧
    match e with
    | .connected _ => False
    | .start key id =>
      rules.permitsCompetingStart s ∧ rules.permitsEpoch s.fleet key ∧
      (nativeDeciderOwns s.native.drain s.fleet key ∨ rules.authorsForeignStart = true) ∧
      s.fleet.fleet.engine.world.workerIdUnclaimed id
    | .worker key id =>
      rules.permitsCompetingStart s ∧ rules.permitsEpoch s.fleet key ∧
      (nativeDeciderOwns s.native.drain s.fleet key ∨ rules.authorsForeignStart = true) ∧
      (currentWorkerAuthorization s.native.drain s.fleet key id ∨ rules.fleet = .startsUnrequestedWorker)
    | .send id =>
      rules.permitsCompetingStart s ∧
      ∀ attempt, s.fleet.fleet.engine.world.daemon.attempts id = some attempt →
        rules.authorizesStartAction s.fleet attempt.key attempt.role ∧ rules.permitsEpoch s.fleet attempt.key
    | .timeout id => s.fleet.sent id = some () ∧ ¬ s.protectedReady id
    | .runtimeRefused id => ¬ s.protectedReady id
    | .beginRelease ep => rules.permitsReleaseBegin s ep t
    | .base (.engine (.enqueue key)) =>
      match rules.fleet with
      | .skipsMovedParentReconciliation .. =>
        NativeTiming.parentEnvelope s.fleet t key limits ∧
          rules.permitsMovedParentReconciliation s limits (.base (.engine (.enqueue key)))
      | _ => NativeTiming.parentEnvelope s.fleet t key limits
    | .base (.engine (.cancelParentChoice key)) =>
      rules.permitsMovedParentReconciliation s limits (.base (.engine (.cancelParentChoice key)))
    | .base (.admission (.release id)) =>
      if rules.admission = .dropsStoppedSlotRelease then
        ¬ ∃ res row stop,
          s.fleet.fleet.grants id = some res ∧ res ∈ s.fleet.fleet.occupied ∧
          s.fleet.fleet.engine.world.dispatch.issues res.key.issue = some row ∧
          row.stopped = some stop ∧ stop.stopped = res.key
      else True
    | .finishRelease episode => s.native.releaseEnds episode = some ()
    | .base (.engine (.engine (.authorAsk id attempt))) =>
      ∃ ask, t.fleet.engine.world.agents.personAskIntents id = some ask ∧
        s.fleet.current ask.key ∧ s.fleet.fleet.hasAdmittedSlot ask.key ∧
        s.fleet.fleet.engine.world.currentArchitect ask.key attempt ∧ rules.permitsWaitWriter s ask.key attempt
    | .base (.engine (.engine (.declarePersonWait issue id attempt))) =>
      ∃ ask, s.fleet.fleet.engine.world.dispatch.personAsks id = some ask ∧ ask.key.issue = issue ∧
        s.fleet.current ask.key ∧ s.fleet.fleet.hasAdmittedSlot ask.key ∧
        s.fleet.fleet.engine.world.currentArchitect ask.key attempt ∧ rules.permitsWaitWriter s ask.key attempt
    | .base (.engine (.engine (.acceptPersonWait issue))) =>
      ∃ id ask, s.fleet.fleet.engine.world.agents.personWaitIntents issue = some id ∧
        s.fleet.fleet.engine.world.dispatch.personAsks id = some ask ∧ ask.key.issue = issue ∧
        t.fleet.engine.world.daemon.personWaits issue = some id ∧
        s.fleet.current ask.key ∧ s.fleet.fleet.hasAdmittedSlot ask.key
    | .base (.engine (.engine (.wakePersonWait issue))) => rules.permitsWake s issue
    | .base (.engine (.engine (.nudgeArchitect id))) =>
      let w := s.fleet.fleet.engine.world
      (∃ owed attempt, w.dispatch.obligations id = some owed ∧ w.dispatch.decided id = none ∧
        s.fleet.current owed.key ∧ w.currentArchitect owed.key attempt ∧
        s.nativeStampedArchitect owed.key attempt) ∧
      (NativeDrain.world t).daemon.nudged id = some s.fleet.now ∧
      ¬ s.pendingInheritedWorkerNudge id ∧
      (if rules.fleet = .renudgesAfterRetention then
        w.daemon.nudged id = none ∨ RetainedNudge s limits id
      else True)
    | .base (.engine (.engine (.answerAsk _))) | .parentDelivered .. => False
    | .base (.admission (.eligibility _)) => False
    | .base (.work (.rejectDecision obligation _)) =>
      ∃ d, s.fleet.fleet.engine.world.agents.decisions obligation = some d ∧
        nativeDeciderOwns s.native.drain s.fleet d.key ∧
        (s.native.drain.ledger s.fleet d.key.issue).process ≠ .crashed ∧
        (s.native.drain.rows d.key.issue).dispositions (.workDecision, obligation) = none
    | .base (.engine (.engine (.basisRecorded issue))) =>
      ∀ x y, s.fleet.fleet.engine.world.dispatch.issues issue = some x →
        t.fleet.engine.world.dispatch.issues issue = some y →
        y.closeBasis.results = x.closeBasis.results ∧
          y.closeBasis.deliveryResults = x.closeBasis.deliveryResults
    | _ => True

private theorem unconfiguredNativeFleet {rules : Rules} {s : State} {e : TimedFleet.Event}
    {t : TimedFleet.State} (limits : s.native.limits = none)
    (noRenudge : rules.fleet ≠ .renudgesAfterRetention) : rules.permitsNativeFleet s e t := by
  simp [Rules.permitsNativeFleet, limits, noRenudge]

def Rules.permitsNativeGap (rules : Rules) (s : State) (e : GapControls.Event) (t : TimedFleet.State) : Prop :=
  match s.native.limits with
  | none => True
  | some _ =>
    match e with
    | .fleet actual => rules.permitsNativeFleet s actual t
    | _ => True

def Rules.permitsDrainFleet (rules : Rules) (s : State) (event : TimedFleet.Event)
    (after : TimedFleet.State) : Prop :=
  match s.native.limits with
  | none => True
  | some _ => s.native.drain.permitsFleet s.fleet event after rules.mode

def Rules.permitsDrainGap (rules : Rules) (s : State) (event : GapControls.Event)
    (after : TimedFleet.State) : Prop :=
  match s.native.limits with
  | none => True
  | some _ =>
    match event with
    | .fleet actual => rules.permitsDrainFleet s actual after
    | _ => True

def State.attachedControlAgrees (s : State) (issue : IssueId) : Prop :=
  let native := s.native.drain.ledger s.fleet issue
  native.phase = s.mode.phase ∧ native.epoch = s.mode.epoch ∧ native.process = s.mode.process

def State.routesNativeDrain (s : State) (issue : IssueId) (event : NativeDrain.Event) : Prop :=
  s.native.limits = none ∨ event.writesControl = false ∨ s.modeIssue ≠ some issue

def Rules.permitsAttachedMode (rules : Rules) (s : State) (issue : IssueId) (event : OpaqueModeDrain.Event) : Prop :=
  match s.native.limits with
  | none => True
  | some _ =>
    s.native.drain.permitsAttached s.fleet issue rules.mode event ∧
      (NativeDrain.mirrorsControl event = true → s.attachedControlAgrees issue)

def Rules.permitsDutyConclusion (rules : Rules) (s : State) (i : IssueId)
    (phase : OpaqueModeDrain.Phase) (epoch : Nat) : Prop :=
  s.native.limits = none ∨ rules.dropsDutyHandover = true ∨
    match phase with
    | .active _ => True
    | .draining old _ => s.native.dutyDrain.covered s.fleet i old (epoch - 1)

def Rules.permitsNativeDutyDrain (rules : Rules) (s : State) (i : IssueId) : NativeDrain.Event → Prop
  | .finishSwitch .. | .abortSwitch .. =>
    let ledger := s.native.drain.ledger s.fleet i
    rules.permitsDutyConclusion s i ledger.phase ledger.epoch
  | _ => True

def Rules.permitsAttachedDutyDrain (rules : Rules) (s : State) (i : IssueId) : OpaqueModeDrain.Event → Prop
  | .finishSwitch .. | .abortSwitch .. => rules.permitsDutyConclusion s i s.mode.phase s.mode.epoch
  | _ => True

noncomputable def Rules.afterDutyDrain (rules : Rules) (s : State) (i : IssueId)
    (phase : OpaqueModeDrain.Phase) (epoch : Nat) (action : Option (Option OpaqueModeDrain.Mode)) :
    NativeDutyDrain.State :=
  if s.native.limits.isNone || rules.dropsDutyHandover then s.native.dutyDrain else
    match phase, action with
    | .active old, some none => s.native.dutyDrain.fence s.fleet i old epoch rules.growsDutyCut
    | .draining old _, some (some target) =>
      let decided := s.native.dutyDrain.conclude s.fleet i old (epoch - 1) target epoch
      s.native.dutyDrain.installWorkerNudges decided s.fleet i epoch epoch
    | .draining old _, some none =>
      let decided := s.native.dutyDrain.conclude s.fleet i old (epoch - 1) old (epoch + 1)
      s.native.dutyDrain.installWorkerNudges decided s.fleet i epoch (epoch + 1)
    | _, _ => s.native.dutyDrain

noncomputable def Rules.afterNativeDutyDrain (rules : Rules) (s : State) (i : IssueId)
    (next : TimedFleet.State) : NativeDrain.Event → NativeDutyDrain.State
  | .fence .. | .abortSwitch .. =>
    let ledger := s.native.drain.ledger s.fleet i
    rules.afterDutyDrain s i ledger.phase ledger.epoch (some none)
  | .finishSwitch _ _ target =>
    let ledger := s.native.drain.ledger s.fleet i
    rules.afterDutyDrain s i ledger.phase ledger.epoch (some (some target))
  | .transfer _ address id =>
    if s.native.limits.isNone || rules.dropsDutyHandover then s.native.dutyDrain else
      s.native.dutyDrain.inherit next i ((s.native.drain.ledger s.fleet i).epoch - 1) id address
  | .cancelWorkerReservation _ attempt source (some id) =>
    if s.native.limits.isNone || rules.dropsDutyHandover then s.native.dutyDrain else
      let fence := (s.native.drain.ledger s.fleet i).epoch
      let inherited := s.native.dutyDrain.inherit next i (fence - 1) id (.workDecision, source.obligation)
      inherited.seedWorkerNudge i attempt id fence source
  | _ => s.native.dutyDrain

noncomputable def Rules.afterAttachedDutyDrain (rules : Rules) (s : State) (i : IssueId) :
    OpaqueModeDrain.Event → NativeDutyDrain.State
  | .fence .. | .abortSwitch .. => rules.afterDutyDrain s i s.mode.phase s.mode.epoch (some none)
  | .finishSwitch _ target => rules.afterDutyDrain s i s.mode.phase s.mode.epoch (some (some target))
  | _ => s.native.dutyDrain

def State.dutyDrainMayRecord (s : State) (i : IssueId) (epoch : Nat) (duty : NativeDuties.Duty)
    (record : NativeDutyDrain.Disposition) : Prop :=
  let ledger := s.native.drain.ledger s.fleet i
  s.native.limits.isSome ∧ ledger.process ≠ .crashed ∧ ledger.epoch = epoch + 1 ∧
  s.native.dutyDrain.dispositions (i, epoch, duty) = none ∧
  ∃ target, ledger.phase = .draining .a2 target ∧
    ((s.native.dutyDrain.proposals (i, epoch, duty) = none ∧
      NativeDutyDrain.CanRecord s.native.dutyDrain s.fleet i .a2 epoch duty record) ∨
     (∃ prior, s.native.dutyDrain.proposals (i, epoch, duty) = some prior ∧
       prior.conclusion = .carry ∧ record.conclusion ≠ .carry ∧
       s.native.dutyDrain.resolve s.fleet i epoch duty = some record))

def State.nativeActiveReader (s : State) (key : EscalationKey) (id : SessionId) : Prop :=
  let epoch := (s.native.drain.ledger s.fleet key.issue).epoch
  let intent := (s.native.drain.rows key.issue).effects (.start, id)
  nativeDeciderOwns s.native.drain s.fleet key ∧
    (intent = some ⟨id, .start, .a2, epoch⟩ ∨ epoch = 0 ∧ intent = none)

/-- After A2 installs a new generation, the daemon can retire the exact
running native attempt from an older generation of the same issue run.
Pending tickets still need the ordinary start settlement protocol. -/
def State.staleNativeIncumbent (s : State) (id : SessionId) (attempt : Attempt) : Prop :=
  s.native.limits.isSome ∧ attempt.phase = .running ∧
    nativeDeciderOwns s.native.drain s.fleet attempt.key ∧
    ∃ ticket old, s.fleet.starts id = some ticket ∧ ticket.key = attempt.key ∧ ticket.role = attempt.role ∧
      (s.native.drain.rows attempt.key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩ ∧
      old < (s.native.drain.ledger s.fleet attempt.key.issue).epoch

/-- An old session can passively read only a duty already addressed to it
at the fence. Its attempt stamp cannot count as the next decider's receipt. -/
def State.nativeDutyReader (s : State) (key : EscalationKey) (duty : NativeDuties.Duty)
    (id : SessionId) : Prop :=
  let ledger := s.native.drain.ledger s.fleet key.issue
  let intent := (s.native.drain.rows key.issue).effects (.start, id)
  let stamped := fun epoch => intent = some ⟨id, .start, .a2, epoch⟩
  s.nativeActiveReader key id ∨
  ∃ target epoch debt, ledger.phase = .draining .a2 target ∧ ledger.epoch = epoch + 1 ∧ stamped epoch ∧
    s.native.dutyDrain.snapshots (key.issue, epoch, duty) = some debt ∧ debt.key = key ∧
    s.native.dutyDrain.readers (key.issue, epoch, duty) = some id ∧
    s.native.dutyDrain.dispositions (key.issue, epoch, duty) = none

def State.permitsDutyIntake (s : State) (duty : NativeDuties.Duty) (attempt : SessionId)
    (next : NativeDuties.State) : Prop :=
  s.native.limits = none ∨
    (∀ key, next.reads (duty, attempt) = some key →
      s.native.duties.reads (duty, attempt) = none → s.nativeDutyReader key duty attempt)

theorem State.unchangedDutyIntake (s : State) (duty : NativeDuties.Duty) (attempt : SessionId) :
    s.permitsDutyIntake duty attempt s.native.duties :=
  Or.inr (fun _ recorded absent => by rw [absent] at recorded; cases recorded)

theorem State.intakeOfReader (s : State) (duty : NativeDuties.Duty) (attempt : SessionId) (key : EscalationKey)
    (reader : s.nativeDutyReader key duty attempt) :
    s.permitsDutyIntake duty attempt
      { s.native.duties with reads := put s.native.duties.reads (duty, attempt) (some key) } := by
  apply Or.inr
  intro actual received _
  have same : key = actual := Option.some.inj (by simpa [put] using received)
  subst actual
  exact reader

theorem Rules.afterAttachedDutyDrainUnconfigured (rules : Rules) (s : State) (issue : IssueId)
    (e : OpaqueModeDrain.Event) (unconfigured : s.native.limits = none) :
    rules.afterAttachedDutyDrain s issue e = s.native.dutyDrain := by
  cases e <;> simp [Rules.afterAttachedDutyDrain, Rules.afterDutyDrain, unconfigured]

theorem Rules.permitsAttachedDutyDrainUnconfigured (rules : Rules) (s : State) (issue : IssueId)
    (e : OpaqueModeDrain.Event) (unconfigured : s.native.limits = none) :
    rules.permitsAttachedDutyDrain s issue e := by
  cases e <;> first | trivial | exact Or.inl unconfigured

theorem originalPermitsFleetEvent {rules : Rules} (clean : rules.readsGitBeforeSend = false)
    (s : State) (e : TimedFleet.Event) : rules.permitsFleetEvent s e := by
  cases e <;> first | exact Or.inl clean | trivial

inductive RequestRef where
  | work (id : Nat) | grant (id : Nat) | terminal (id : Nat) | parent (id : ParentDutyKey)
  deriving DecidableEq

inductive SenderAction where
  | offer (request : RequestRef)
  | arrive (request : RequestRef)
  | lose (request : RequestRef)
  | silence (request : RequestRef)
  | receive (request : RequestRef)
  | retry (request : RequestRef)
  deriving DecidableEq

inductive ReplyPayload where
  | work (reply : WorkReply) | grant (reply : Admission.Reply) | terminal (reply : TerminalReply)
  | parentCommitted (duty : ParentDuty) | parentRefused

def DurableReply (s : State) : RequestRef → Option ReplyPayload
  | .work id => (s.fleet.fleet.workReplies id).map .work
  | .grant id => (s.fleet.fleet.grantReplies id).map .grant
  | .terminal id => (s.fleet.fleet.finalReplies id).map .terminal
  | .parent id => match s.fleet.fleet.engine.refused id with
    | some () => some .parentRefused
    | none => (s.fleet.fleet.engine.owed id).map .parentCommitted

def RequestRecorded (s : State) : RequestRef → Prop
  | .work id => s.fleet.fleet.workRequests id ≠ none
  | .grant id => s.fleet.fleet.grants id ≠ none
  | .terminal id => s.fleet.fleet.finalRequests id ≠ none
  | .parent id => s.fleet.fleet.engine.pending id ≠ none

def SenderOwner : RequestRef → Part
  | .terminal _ => .agent
  | _ => .daemon

structure SenderState where
  reply : Table RequestRef ReplyPayload := fun _ => none
  offered : Table RequestRef Unit := fun _ => none
  arrived : Table RequestRef Unit := fun _ => none
  expired : Table RequestRef Unit := fun _ => none
  retryCount : RequestRef → Nat := fun _ => 0

/-- A non-work receipt is a state transition, not a label on a daemon tick.
    The event has no answer field: the receiver records Dispatch's durable answer. -/
inductive SenderStep (s : State) : SenderState → Part → SenderAction → SenderState → Prop where
  | offer (before : SenderState) (req : RequestRef)
      (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
      (durable : DurableReply s req ≠ none) (fresh : before.reply req = none)
      (notOffered : before.offered req = none) :
      SenderStep s before .dispatch (.offer req) { before with offered := put before.offered req (some ()) }
  | arrive (before : SenderState) (req : RequestRef)
      (nonWork : ∀ id, req ≠ .work id) (offered : before.offered req = some ())
      (unseen : before.arrived req = none) (fresh : before.reply req = none) :
      SenderStep s before (SenderOwner req) (.arrive req) { before with arrived := put before.arrived req (some ()) }
  | lose (before : SenderState) (req : RequestRef)
      (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
      (offered : before.offered req = some ()) (fresh : before.reply req = none) :
      SenderStep s before (SenderOwner req) (.lose req) { before with
        offered := put before.offered req none, arrived := put before.arrived req none,
        expired := put before.expired req (some ()) }
  | silence (before : SenderState) (req : RequestRef)
      (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
      (quiet : before.offered req = none) (fresh : before.reply req = none) :
      SenderStep s before (SenderOwner req) (.silence req) { before with expired := put before.expired req (some ()) }
  | receive (before : SenderState) (req : RequestRef) (reply : ReplyPayload)
      (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
      (fromAuthority : DurableReply s req = some reply) (fresh : before.reply req = none)
      (offered : before.offered req = some ()) (arrived : before.arrived req = some ()) :
      SenderStep s before (SenderOwner req) (.receive req) { before with
        reply := put before.reply req (some reply), offered := put before.offered req none,
        arrived := put before.arrived req none, expired := put before.expired req none }
  | retry (before : SenderState) (req : RequestRef)
      (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
      (fresh : before.reply req = none) (expired : before.expired req = some ()) :
      SenderStep s before (SenderOwner req) (.retry req) { before with
        expired := put before.expired req none,
        retryCount := fun id => if id = req then before.retryCount id + 1 else before.retryCount id }

/-- The sender is a separate owner lane. A sender action changes its transport
state, never the fleet, timer, merge, replay or work-cursor state. -/
def SenderMove (before : State) (sender : SenderState)
    (owner : Part) (action : SenderAction) (after : State) (senderAfter : SenderState) : Prop :=
  after = before ∧ SenderStep before sender owner action senderAfter

theorem SenderStep.receivesDurable {s : State} {sender next p req}
    (step : SenderStep s sender p (.receive req) next) :
    p = SenderOwner req ∧ sender.arrived req = some () ∧ next.reply req = DurableReply s req ∧
      next.offered req = none ∧ next.arrived req = none := by
  cases step with
  | receive before reply nonWork recorded durable fresh offered arrived =>
    exact ⟨rfl, arrived, by simpa [put] using durable.symm, by simp [put], by simp [put]⟩

theorem SenderStep.lossConsumesArrival {s : State} {sender next p req}
    (step : SenderStep s sender p (.lose req) next) :
    p = SenderOwner req ∧ next.offered req = none ∧ next.arrived req = none ∧
      next.expired req = some () := by
  cases step
  simp [put]

theorem SenderStep.retryRequiresExpiration {s : State} {sender next p req}
    (step : SenderStep s sender p (.retry req) next) :
    p = SenderOwner req ∧ RequestRecorded s req ∧ sender.reply req = none ∧
      sender.expired req = some () ∧ next.expired req = none ∧
      next.retryCount req = sender.retryCount req + 1 := by
  cases step with
  | retry before nonWork recorded fresh expired =>
    exact ⟨rfl, recorded, fresh, expired, by simp [put], by simp⟩

theorem SenderStep.withMerge {s : State} {sender next p e}
    (step : SenderStep s sender p e next) (merge : OpaqueMerge.State) :
    SenderStep { s with merge } sender p e next := by
  cases step with
  | offer req nonWork rec durable fresh quiet => exact .offer _ _ nonWork rec durable fresh quiet
  | arrive req nonWork offered unseen fresh => exact .arrive _ _ nonWork offered unseen fresh
  | lose req nonWork rec offered fresh => exact .lose _ _ nonWork rec offered fresh
  | silence req nonWork rec quiet fresh => exact .silence _ _ nonWork rec quiet fresh
  | receive req reply nonWork rec durable fresh offered arrived =>
    exact .receive _ _ _ nonWork rec durable fresh offered arrived
  | retry req nonWork rec fresh expired => exact .retry _ _ nonWork rec fresh expired

/-- Dispatch may recover a lost copy without a retry, but the republished
copy must arrive again before the sender can record its durable answer. -/
theorem senderRecoversWithoutRetry (s : State) (req : RequestRef) (reply : ReplyPayload)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
    (durable : DurableReply s req = some reply) :
    ∃ first observed lost republished arrived received : SenderState,
      SenderStep s {} .dispatch (.offer req) first ∧
      SenderStep s first (SenderOwner req) (.arrive req) observed ∧
      SenderStep s observed (SenderOwner req) (.lose req) lost ∧
      SenderStep s lost .dispatch (.offer req) republished ∧
      (∀ p next, ¬ SenderStep s republished p (.receive req) next) ∧
      SenderStep s republished (SenderOwner req) (.arrive req) arrived ∧
      SenderStep s arrived (SenderOwner req) (.receive req) received ∧
      received.reply req = some reply ∧ received.retryCount req = 0 ∧
      (∀ p next, ¬ SenderStep s received p (.retry req) next) := by
  let initial : SenderState := {}
  let first := { initial with offered := put initial.offered req (some ()) }
  let observed := { first with arrived := put first.arrived req (some ()) }
  let lost := { observed with
    offered := put observed.offered req none
    arrived := put observed.arrived req none
    expired := put observed.expired req (some ()) }
  let republished := { lost with offered := put lost.offered req (some ()) }
  let arrived := { republished with arrived := put republished.arrived req (some ()) }
  have answer : DurableReply s req ≠ none := by simp [durable]
  have arrival : SenderStep s republished (SenderOwner req) (.arrive req) arrived :=
    .arrive _ _ nonWork (by simp [republished, put]) (by simp [republished, lost, put]) rfl
  have receipt := SenderStep.receive (s := s) arrived req reply nonWork recorded durable rfl
    (by simp [arrived, republished, put]) (by simp [arrived, put])
  refine ⟨first, observed, lost, republished, arrived, _, .offer _ _ nonWork recorded answer rfl rfl,
    .arrive _ _ nonWork (by simp [first, put]) rfl rfl,
    .lose _ _ nonWork recorded (by simp [observed, first, put]) rfl,
    .offer _ _ nonWork recorded answer rfl (by simp [lost, put]),
    ?_, arrival, receipt, by simp [put], rfl, ?_⟩
  · intro p next move
    have h := (move.receivesDurable).2.1
    simp [republished, lost, put] at h
  · intro p next move
    have h := (move.retryRequiresExpiration).2.2.1
    simp [put] at h

inductive VerdictSource where
  | protectedDelivery (blocker : IssueId) (pullRequest : Nat)
  | blockerEdit (blocker : IssueId)
  | other
  deriving DecidableEq

inductive BlockerEdit where
  | add | remove
  deriving DecidableEq

structure EligibilityVerdict where
  issue : IssueId
  eligibility : Admission.Eligibility
  source : VerdictSource
  ordinal : Nat
  edit : Option BlockerEdit := none
  deriving DecidableEq

def EligibilityVerdict.event (verdict : EligibilityVerdict) : TimedFleet.Event :=
  .base (.admission (.eligibility verdict.issue))

def EligibilityVerdict.nextBlockers (s : State) (verdict : EligibilityVerdict) : List IssueId :=
  let old := s.native.blockers verdict.issue
  match verdict.source, verdict.edit with
  | .blockerEdit blocker, some .add => blocker :: old
  | .blockerEdit blocker, some .remove => old.filter (· != blocker)
  | _, _ => old

private def recordedProtectedDelivery (s : State) (blocker pr : Nat) (b : Issue) : Prop :=
  b.closeBasis.issueRevision = b.row.basis.revision ∧
  b.closeBasis.deliveryResults pr = some .mergedIntoProtectedBase ∧
  ∃ revision, s.native.finalization.Selected ⟨blocker, pr, revision⟩ ∧
    s.native.finalization.recorded ⟨blocker, pr, revision⟩ = some .landedProtected

private def blockerResolved (s : State) (blocker : IssueId) : Prop :=
  ∃ b, s.fleet.fleet.engine.world.dispatch.issues blocker = some b ∧
    (b.row.status = .done ∨ ∃ pr, recordedProtectedDelivery s blocker pr b)

/-- The authoritative relation lives at Dispatch. A reserve sees only the
published eligibility bit, never this relation or the delivery records. -/
def EligibilityVerdict.authorized (s : State) (verdict : EligibilityVerdict) : Prop :=
  verdict.ordinal = (s.native.lastVerdict verdict.issue).getD 0 + 1 ∧
  (verdict.eligibility.blockersHold = true ↔ ∀ blocker ∈ verdict.nextBlockers s, blockerResolved s blocker) ∧
  ∃ issue, s.fleet.fleet.engine.world.dispatch.issues verdict.issue = some issue ∧
    issue.row.basis = verdict.eligibility.basis ∧
    match verdict.source, verdict.edit with
    | .other, none => True
    | .blockerEdit blocker, some .add =>
      verdict.issue ≠ blocker ∧ blocker ∉ s.native.blockers verdict.issue ∧
      s.fleet.fleet.engine.world.dispatch.issues blocker ≠ none
    | .blockerEdit blocker, some .remove => blocker ∈ s.native.blockers verdict.issue
    | .protectedDelivery blocker pr, none =>
      blocker ∈ s.native.blockers verdict.issue ∧ verdict.eligibility.blockersHold = true ∧
      ∃ b, s.fleet.fleet.engine.world.dispatch.issues blocker = some b ∧
        b.row.status ≠ .done ∧ recordedProtectedDelivery s blocker pr b
    | _, _ => False

def Rules.losesVerdict (rules : Rules) (verdict : EligibilityVerdict) : Prop :=
  match verdict.source with
  | .protectedDelivery .. => rules.admission = .missesProtectedVerdict
  | .blockerEdit _ => rules.admission = .usesStaleBlockerVerdict
  | .other => False

def Rules.creditsWrongDelivery (rules : Rules) (s : State)
    (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) : Prop :=
  (rules.fleet = .creditsRejectedDelivery ∧ result = .rejected ∧ s.native.finalization.Selected key) ∨
  (rules.fleet = .creditsOutsideDelivery ∧ result = .landedOutsideProtected ∧ s.native.finalization.Selected key) ∨
  (rules.fleet = .creditsOldDelivery ∧ result = .landedProtected ∧
    ∃ revision, s.native.finalization.selected (key.issue, key.pr) = some revision ∧ revision ≠ key.revision)

inductive Event where
  | fleet (event : TimedFleet.Event)
  | merge (event : OpaqueMerge.Event)
  | mode (event : OpaqueModeDrain.Event)
  | gap (event : GapControls.Event)
  | request (event : RequestTransport.Event)
  | sender (action : SenderAction)
  | ingress (event : Ingress)
  | acceptReady (attempt : SessionId)
  | discardReady (attempt : SessionId)
  | redeliverReady (attempt : SessionId)
  | retainReady (attempt : SessionId)
  | recoverReady (attempt : SessionId)
  | retireReady (attempt : SessionId)
  | applyStop (receipt : StopReceipt)
  | queueExpired (attempt : SessionId)
  | workerClock (event : NativeWorker.Event)
  | workerDueSource (event : WorkerDueSource.Event)
  | replaceSilent (obligation : Nat) (attempt : SessionId)
  | applyCarriedWorkerNudge (attempt : SessionId) (obligation : Nat)
  | drain (event : NativeDrain.Event)
  | dutyDrain (issue : IssueId) (epoch : Nat) (duty : NativeDuties.Duty)
      (disposition : NativeDutyDrain.Disposition)
  | dutyInput (duty : NativeDuties.Duty) (attempt : SessionId)
  | discardDutyInput (duty : NativeDuties.Duty) (attempt : SessionId)
  | trainInput (input : NativeFinalization.Event)
  | duties (event : NativeDuties.Event)
  | finalization (event : NativeFinalization.Event)
  | releaseEndInput (episode : Nat)
  | eligibility (verdict : EligibilityVerdict)
  | openChoice (key : EscalationKey) (owed : Nat)
  | queueRelease (episode : Nat) (actor : ReleaseActor)
  | retireOlder (attempt : SessionId)

def Event.capturedFleet : Event → Option TimedFleet.Event
  | .fleet event | .gap (.fleet event) => some event
  | .acceptReady id | .recoverReady id => some (.connected id)
  | .eligibility verdict => some verdict.event
  | _ => none

def Event.isFleetTick : Event → Bool
  | .fleet .tick | .gap (.fleet .tick) => true
  | _ => false

def modeIsA2 (mode : OpaqueModeDrain.State) : Bool :=
  match mode.phase with
  | .active .a2 => true
  | _ => false

def observeMode (fleet : TimedFleet.State) (issue : IssueId) (mode : OpaqueModeDrain.State) : Prop :=
  ∃ row, fleet.fleet.engine.world.dispatch.issues issue = some row ∧
    row.modeEpoch = mode.epoch ∧ row.stepless = modeIsA2 mode

private def reflectIssueModes (issues : Table IssueId Issue) (issue : IssueId)
    (mode : OpaqueModeDrain.State) : Table IssueId Issue :=
  put issues issue ((issues issue).map fun row =>
    { row with modeEpoch := mode.epoch, stepless := modeIsA2 mode })

private def replaceIssues (fleet : TimedFleet.State) (issues : Table IssueId Issue) : TimedFleet.State :=
  let world := fleet.fleet.engine.world
  let dispatch := { world.dispatch with issues }
  { fleet with fleet := { fleet.fleet with engine := { fleet.fleet.engine with world := { world with dispatch } } } }

def reflectMode (fleet : TimedFleet.State) (issue : IssueId) (mode : OpaqueModeDrain.State) :
    TimedFleet.State :=
  replaceIssues fleet (reflectIssueModes fleet.fleet.engine.world.dispatch.issues issue mode)

private theorem reflectModeObserves {fleet : TimedFleet.State} {issue : IssueId}
    (available : ∃ row, fleet.fleet.engine.world.dispatch.issues issue = some row)
    (mode : OpaqueModeDrain.State) : observeMode (reflectMode fleet issue mode) issue mode := by
  obtain ⟨row, found⟩ := available
  exact ⟨{ row with modeEpoch := mode.epoch, stepless := modeIsA2 mode },
    by simp [reflectMode, replaceIssues, reflectIssueModes, put, found], rfl, rfl⟩

private theorem overwriteMode (fleet : TimedFleet.State) (issue : IssueId)
    (a b : OpaqueModeDrain.State) : reflectMode (reflectMode fleet issue a) issue b = reflectMode fleet issue b := by
  let rows := fleet.fleet.engine.world.dispatch.issues
  change replaceIssues fleet (reflectIssueModes (reflectIssueModes rows issue a) issue b) =
    replaceIssues fleet (reflectIssueModes rows issue b)
  apply congrArg (replaceIssues fleet)
  funext i
  by_cases same : i = issue
  · subst i
    cases h : rows issue <;> simp [reflectIssueModes, put, h]
  · simp [reflectIssueModes, put, same]

def attachMode (fleet : TimedFleet.State) (merge : OpaqueMerge.State) (issue : IssueId)
    (mode : OpaqueModeDrain.State) : State :=
  ⟨reflectMode fleet issue mode, merge, mode, some issue, none, none, {}⟩

def State.keepsMode (s : State) (next : TimedFleet.State) : Prop :=
  ∀ issue, s.modeIssue = some issue → observeMode next issue s.mode

/-- Before the attached issue is created, a clock sample has no issue-mode
row to preserve. Every other event still needs ordinary mode agreement. -/
def State.keepsModeAt (s : State) (event : Event) (next : TimedFleet.State) : Prop :=
  ∀ issue, s.modeIssue = some issue →
    if event.isFleetTick then
      observeMode next issue s.mode ∨
        s.fleet.fleet.engine.world.dispatch.issues issue = none ∧
        next.fleet.engine.world.dispatch.issues issue = none
    else observeMode next issue s.mode

theorem State.keepsModeAtOfKeepsMode {s : State} {next : TimedFleet.State} {event : Event}
    (kept : s.keepsMode next) : s.keepsModeAt event next := by
  intro issue attached
  split
  · exact Or.inl (kept issue attached)
  · exact kept issue attached

theorem State.keepsModeAtPreserves {s : State} {next : TimedFleet.State} {event : Event}
    (step : s.keepsModeAt event next) (before : s.keepsMode s.fleet) : s.keepsMode next := by
  intro issue attached
  have checked := step issue attached
  split at checked
  · rcases checked with observed | ⟨missing, _⟩
    · exact observed
    · obtain ⟨x, found, _, _⟩ := before issue attached
      rw [missing] at found
      cases found
  · exact checked

private theorem keepsReflectedMode (s : State) (i : IssueId) (next : OpaqueModeDrain.State)
    (bound : s.modeIssue = some i) (before : observeMode s.fleet i s.mode) (j : IssueId)
    (tracked : s.modeIssue = some j) : observeMode (reflectMode s.fleet i next) j next := by
  have same := Option.some.inj (bound.symm.trans tracked)
  subst j
  obtain ⟨row, found, _, _⟩ := before
  exact reflectModeObserves ⟨row, found⟩ _

/-- A buffered stop may reconnect and reconcile at the same runner sample.
Only the snapshot-loss fault acknowledges without reading current facts. -/
def Rules.stopGap (rules : Rules) (s : State) : Option GapControls.Cursor :=
  s.gap.map fun cursor =>
    if cursor.connected then cursor
    else if rules.gap = .losesGapSnapshot then
      { cursor with connected := true, acknowledged := cursor.published }
    else (cursor.withFleet s.fleet).reconcile.cursor

/-- The original applies the exact Dispatch receipt. The faulty replay knows
only the older issue epoch in its stale view, so it cannot retire the newly
obsolete attempts that a full read would expose. -/
def Rules.stopFromView (rules : Rules) (s : State) (stop : StopReceipt) : StopReceipt :=
  if rules.gap = .losesGapSnapshot then
    match rules.stopGap s with
    | none => stop
    | some cursor =>
      let seen := (cursor.observed.issues stop.stopped.issue).map Prod.snd
      { stop with newEpoch := min stop.newEpoch (seen.getD 0) }
  else stop

def Rules.authorizesReady (rules : Rules) (s : State) (ticket : StartClock) : Prop :=
  rules.authorizesStartAction s.fleet ticket.key ticket.role ∧
    (s.native.limits = none ∨ rules.permitsEpoch s.fleet ticket.key)

def Rules.canRedeliverWorker (rules : Rules) (s : State) (id : SessionId) (turn : WorkerTurn) : Prop :=
  let w := s.fleet.fleet.engine.world
  let ledger := s.native.drain.ledger s.fleet turn.key.issue
  turn.attempt = id ∧ turn.request.runEpoch = turn.key.epoch ∧ turn.work.worker = id ∧
  s.native.limits.isSome = true ∧
  w.daemon.workerTickets id = some turn ∧ turn ∈ w.daemon.workerOutbox ∧
  w.dispatch.work turn.key.issue turn.request = some turn.work ∧
  w.daemon.attempts id = some ⟨turn.key, .worker, .running⟩ ∧
  w.daemon.runtimeOutbox id = some turn.key ∧ s.fleet.sent id = some () ∧
  (∃ row, w.dispatch.issues turn.key.issue = some row ∧ row.stepless = true ∧ row.modeEpoch = turn.modeEpoch) ∧
  ledger.process ≠ .crashed ∧ ledger.phase = .active .a2 ∧ ledger.epoch = turn.modeEpoch ∧
  ledger.effects (.executionGrant, id) = some ⟨id, .executionGrant, .a2, turn.modeEpoch⟩ ∧
  ledger.receipts (.executionGrant, id) = some turn.modeEpoch ∧
  ledger.dispositions (.executionGrant, id) = none ∧
  ∃ ticket atFirst,
    s.fleet.starts id = some ticket ∧ ticket.key = turn.key ∧ ticket.role = .worker ∧
    s.fleet.results id = some (.running atFirst) ∧ rules.authorizesReady s ticket ∧ s.fleet.now < ticket.dueAt

/-- An ordinary ready frame can immediately consume the stamped execution
grant. A crash can instead park that exact frame outside the global buffer. -/
def Rules.readyPermitted (rules : Rules) (s : State) (id : SessionId) : Prop :=
  ∃ ticket next, s.fleet.pending id ticket ∧ s.fleet.sent id = some () ∧
    rules.authorizesReady s ticket ∧ s.fleet.now < ticket.dueAt ∧
    Move s.fleet.fleet.engine.world .daemon (.receiveRunning id) next ∧
    s.keepsMode (NativeTiming.acceptReady s.fleet id ticket next) ∧
    rules.permitsDrainFleet s (.connected id) (NativeTiming.acceptReady s.fleet id ticket next)

private def expireQueueState (s : State) (id : SessionId) (ticket : StartClock) : State :=
  let fleet := NativeTiming.expireQueue s.fleet id ticket
  let duties := s.native.duties.captureFailedWorker s.fleet fleet .queueExpiry id
  { s with fleet, native := { s.native with duties } }

-- A heartbeat is not progress. The control resets just the reported
-- attempt's progress clock; it does not refund its accumulated budget.
def Rules.afterWorkerClock (rules : Rules) (next : TimedFleet.State)
    (event : NativeWorker.Event) : TimedFleet.State :=
  match event with
  | .heartbeat id =>
    if rules.fleet = .restartsWorkerProgressOnHeartbeat then
      NativeTiming.mapDaemon next fun d => { d with clocks := put d.clocks id (some next.now) }
    else next
  | _ => next

/-- A dropped child-failure enqueue must satisfy the configured guards on
the state the normal enqueue would produce, not on the retained prestate. -/
structure ChildFailureDrop (rules : Rules) (s : State) (key : ParentDutyKey)
    (label : Event) (next : TimedFleet.State) : Prop where
  fault : rules.parent = .dropsChildFailureDuty
  cause : key.cause = .childArchitectFailed
  configured : s.native.limits.isSome = true
  keepsMode : s.keepsModeAt label next
  permits : rules.permitsFleetEvent s (ParentCapacityControls.enqueueEvent key)
  native : rules.permitsNativeFleet s (ParentCapacityControls.enqueueEvent key) next
  drain : rules.permitsDrainFleet s (ParentCapacityControls.enqueueEvent key) next

inductive Step (rules : Rules) : State → Part → Event → State → Prop where
  | fleet (s : State) {p e t} (move : Audit.MoveWith rules.fleet s.fleet p e t)
      (keepsMode : s.keepsModeAt (.fleet e) t) (untracked : s.gap = none)
      (permits : rules.permitsFleetEvent s e)
      (parent : rules.parent.keeps e := by exact Or.inl rfl)
      (native : rules.permitsNativeFleet s e t := by trivial)
      (drain : rules.permitsDrainFleet s e t := by trivial) :
      Step rules s p (.fleet e) { s with fleet := t, native := s.native.captureFleet s.fleet e t }
  | merge (s : State) {p e t} (move : OpaqueMerge.Step rules.merge s.merge p e t) :
      Step rules s p (.merge e) { s with merge := t }
  | mode (s : State) {p e t issue} (move : OpaqueModeDrain.Step rules.mode s.mode p e t)
      (bound : s.modeIssue = some issue) (observes : observeMode s.fleet issue s.mode)
      (drain : rules.permitsAttachedMode s issue e := by trivial)
      (duties : rules.permitsAttachedDutyDrain s issue e := by first | trivial | exact Or.inl rfl) :
      Step rules s p (.mode e) { s with
        fleet := reflectMode s.fleet issue t
        mode := t
        gap := s.gap.map fun cursor =>
          { cursor with published := if p = .dispatch then cursor.published + 1 else cursor.published }
        native := { s.native.afterAttachedMode s.fleet issue t e with
          dutyDrain := rules.afterAttachedDutyDrain s issue e } }
  | admission (s : State) {p e t} (move : AdmissionControls.MoveWith rules.admission s.fleet p e t)
      (keepsMode : s.keepsMode t) (untracked : s.gap = none)
      (permits : rules.permitsFleetEvent s e)
      (parent : rules.parent.keeps e := by exact Or.inl rfl)
      (native : rules.permitsNativeFleet s e t := by trivial)
      (drain : rules.permitsDrainFleet s e t := by trivial) :
      Step rules s p (.fleet e) { s with fleet := t, native := s.native.captureFleet s.fleet e t }
  | gap (s : State) {p e t cursor} (tracked : s.gap = some cursor)
      (move : GapControls.Step rules.gap (cursor.withFleet s.fleet) p e t)
      (keepsMode : s.keepsModeAt (.gap e) t.fleet)
      (parent : match e with | .fleet action => rules.parent.keeps action | _ => True)
      (native : rules.permitsNativeGap s e t.fleet := by trivial)
      (drain : rules.permitsDrainGap s e t.fleet := by trivial) :
      Step rules s p (.gap e) { s with
        fleet := t.fleet
        gap := some t.cursor
        native := s.native.captureGap s.fleet e t.fleet }
  | request (s : State) {p e cursor next} (tracked : s.request = some cursor)
      (move : RequestTransport.Step rules.request s.fleet cursor p e next) :
      Step rules s p (.request e) { s with request := some next }
  | parent (s : State) {p e t} (move : ParentCapacityControls.MoveWith rules.parent s.fleet p e t)
      (keepsMode : s.keepsMode t) (untracked : s.gap = none)
      (permits : rules.permitsFleetEvent s e)
      (native : rules.permitsNativeFleet s e t := by trivial)
      (drain : rules.permitsDrainFleet s e t := by trivial) :
      Step rules s p (.fleet e) { s with fleet := t, native := s.native.captureFleet s.fleet e t }
  | dropChildFailureDuty (s : State) (key : ParentDutyKey) {next}
      (untracked : s.gap = none)
      (actual : TimedFleet.Step s.fleet .daemon (ParentCapacityControls.enqueueEvent key) next)
      (lawful : ChildFailureDrop rules s key (.fleet (ParentCapacityControls.enqueueEvent key)) next) :
      Step rules s .daemon (.fleet (ParentCapacityControls.enqueueEvent key)) s
  | gapDropChildFailureDuty (s : State) (key : ParentDutyKey) {cursor after}
      (tracked : s.gap = some cursor)
      (actual : GapControls.Step rules.gap (cursor.withFleet s.fleet) .daemon
        (.fleet (ParentCapacityControls.enqueueEvent key)) after)
      (lawful : ChildFailureDrop rules s key (.gap (.fleet (ParentCapacityControls.enqueueEvent key))) after.fleet) :
      Step rules s .daemon (.gap (.fleet (ParentCapacityControls.enqueueEvent key))) s
  | ingress (s : State) (event : Ingress) (unbuffered : s.native.pendingInput = none := by rfl) :
      Step rules s .daemon (.ingress event) { s with native := s.native.ingest s.fleet.now event }
  | acceptReady (s : State) (id : SessionId) (ticket : StartClock) (next : World)
      (buffered : s.native.pendingInput = some (.ready id))
      (pending : s.fleet.pending id ticket) (sent : s.fleet.sent id = some ())
      (current : rules.authorizesReady s ticket) (timely : s.fleet.now < ticket.dueAt)
      (receives : Move s.fleet.fleet.engine.world .daemon (.receiveRunning id) next)
      (keepsMode : s.keepsMode (NativeTiming.acceptReady s.fleet id ticket next))
      (drain : rules.permitsDrainFleet s (.connected id) (NativeTiming.acceptReady s.fleet id ticket next)
        := by trivial) :
      Step rules s .daemon (.acceptReady id) { s with
        fleet := NativeTiming.acceptReady s.fleet id ticket next
        native := { s.native.captureFleet s.fleet (.connected id) (NativeTiming.acceptReady s.fleet id ticket next) with
          pendingInput := none } }
  | discardReady (s : State) (id : SessionId)
      (buffered : s.native.pendingInput = some (.ready id))
      (inactive : ¬ rules.readyPermitted s id)
      (notDeferred : ¬ ∃ frame, rules.deferReady s id frame) :
      Step rules s .daemon (.discardReady id) { s with native := { s.native with pendingInput := none } }
  | redeliverReady (s : State) (id : SessionId) (turn : WorkerTurn)
      (fault : rules.fleet = .redeliversWorkerFirstTurn)
      (buffered : s.native.pendingInput = some (.ready id))
      (ready : rules.canRedeliverWorker s id turn) :
      Step rules s .daemon (.redeliverReady id) { s with
        fleet := NativeTiming.mapDaemon s.fleet fun d => { d with workerOutbox := turn :: d.workerOutbox }
        native := { s.native with pendingInput := none } }
  | retainReady (s : State) (id : SessionId) (frame : SavedReady)
      (buffered : s.native.pendingInput = some (.ready id))
      (retain : rules.deferReady s id frame) :
      Step rules s .daemon (.retainReady id) { s with native := { s.native with
        pendingInput := none
        savedReady := put s.native.savedReady id (some frame) } }
  | recoverReady (s : State) (id : SessionId) (frame : SavedReady) (next : World)
      (saved : s.native.savedReady id = some frame) (live : s.validReady id frame)
      (current : rules.authorizesReady s frame.ticket)
      (receives : Move s.fleet.fleet.engine.world .daemon (.receiveRunning id) next)
      (keepsMode : s.keepsMode (NativeTiming.acceptReady s.fleet id frame.ticket next))
      (drain : rules.permitsDrainFleet s (.connected id) (NativeTiming.acceptReady s.fleet id frame.ticket next)) :
      Step rules s .daemon (.recoverReady id) { s with
        fleet := NativeTiming.acceptReady s.fleet id frame.ticket next
        native := { s.native.captureFleet s.fleet (.connected id)
          (NativeTiming.acceptReady s.fleet id frame.ticket next) with
          savedReady := put s.native.savedReady id none } }
  | retireReady (s : State) (id : SessionId) (frame : SavedReady)
      (saved : s.native.savedReady id = some frame) (obsolete : ¬ s.validReady id frame) :
      Step rules s .daemon (.retireReady id) { s with native := { s.native with
        savedReady := put s.native.savedReady id none } }
  | applyStop (s : State) (stop : StopReceipt)
      (buffered : s.native.pendingInput = some (.stopFeed stop)) :
      Step rules s .daemon (.applyStop stop) { s with
        fleet := NativeTiming.applyStop s.fleet (rules.stopFromView s stop)
        gap := rules.stopGap s
        native := { s.native with pendingInput := none } }
  | expireQueue (s : State) (id : SessionId) (ticket : StartClock)
      (priority : rules.allowsNormal s.native) (openRelease : s.fleet.fleet.startsOpen)
      (pending : s.fleet.pending id ticket) (unsent : s.fleet.sent id = none)
      (outsideOrderedGap : s.native.releasePending id = none ∧ ¬ s.native.releaseDebt.issued id)
      (current : s.fleet.current ticket.key) (due : ticket.dueAt ≤ s.fleet.now) :
      Step rules s .daemon (.queueExpired id) (expireQueueState s id ticket)
  | workerClock (s : State) {p event workers next} (limits : NativeTiming.Limits)
      (configured : s.native.limits = some limits)
      (move : NativeWorker.Step limits s.native.spent s.native.sessionProvenance
        s.native.workers s.fleet p event workers next)
      (keepsMode : s.keepsMode (rules.afterWorkerClock next event))
      (enabled : (if rules.fleet = .ignoresSpentWorkerBudget then
        match event with | .exhaust _ => False | _ => True
        else True) := by trivial) :
      Step rules s p (.workerClock event) {
        s with fleet := rules.afterWorkerClock next event, native := { s.native with workers } }
  | workerDueSource (s : State) {p event source next}
      (move : WorkerDueSource.Step s.native.workers s.native.workerSources s.fleet p event source next)
      (keepsMode : s.keepsMode next) :
      Step rules s p (.workerDueSource event) { s with
        fleet := next
        native := { s.native with workerSources := source, choice := s.native.captureChoice s.fleet next } }
  | applyCarriedWorkerNudge (s : State) (attempt owed stamp : Nat)
      (allowed : s.carriedWorkerNudgeEnabled attempt owed stamp) :
      Step rules s .daemon (.applyCarriedWorkerNudge attempt owed) (s.applyCarriedWorkerNudge owed stamp)
  | replaceSilent (s : State) (id : Nat) (attempt : SessionId) (owed : OwedRecord)
      (limits : NativeTiming.Limits) (nudge : Nat)
      (configured : s.native.limits = some limits)
      (duty : s.fleet.fleet.engine.world.dispatch.obligations id = some owed)
      (openDuty : s.fleet.fleet.engine.world.dispatch.decided id = none)
      (current : s.fleet.current owed.key)
      (architect : s.fleet.fleet.engine.world.currentArchitect owed.key attempt)
      (nudged : s.fleet.fleet.engine.world.daemon.nudged id = some nudge)
      (noPersonWait : ¬ s.fleet.fleet.engine.world.openPersonWait owed.key)
      (due : if rules.fleet = .dropsSilentReplacement then False else
        (∃ delivered, s.native.duties.reads (.work id, attempt) = some owed.key ∧
          s.native.firstDeliveryAt (.work id, attempt) = some delivered ∧
          max nudge delivered + limits.replace owed.key.issue ≤ s.fleet.now) ∨
        (rules.replacesUnread = true ∧ nudge + limits.replace owed.key.issue ≤ s.fleet.now))
      (notRetained : s.native.workers.retained (id, owed.deadline) = none)
      (ownership : rules.permitsSilentReplacement s owed.key attempt)
      (inherited : ¬ s.pendingInheritedWorkerNudge id := by rintro ⟨_, _, _, missing, _⟩; cases missing) :
      Step rules s .daemon (.replaceSilent id attempt) { s with
        fleet := { s.fleet with
          fleet := s.fleet.afterFailure attempt ⟨owed.key, .architect, s.fleet.now⟩ .endedWithoutAct } }
  | drain (s : State) {p e next fleet issue}
      (identified : e.cutoverIssue = some issue)
      (move : NativeDrain.Step s.native.drain s.fleet p e next fleet)
      (keepsMode : s.keepsMode fleet)
      (routed : s.routesNativeDrain issue e := by first | exact Or.inl rfl | exact Or.inr (Or.inl rfl) |
        exact Or.inr (Or.inr (by decide)))
      (duties : rules.permitsNativeDutyDrain s issue e := by first | trivial | exact Or.inl rfl) :
      Step rules s p (.drain e) { s with
        fleet
        native := { s.native with
          drain := next
          dutyDrain := rules.afterNativeDutyDrain s issue fleet e
          choice := match e with
            | .transfer .. | .cancelWorkerReservation .. => s.native.captureChoice s.fleet fleet
            | _ => s.native.choice }
        gap := s.gap.map fun cursor =>
          { cursor with published := if p = .dispatch then cursor.published + 1 else cursor.published } }
  | dutyDrain (s : State) (i epoch : Nat) (duty : NativeDuties.Duty)
      (disposition : NativeDutyDrain.Disposition) (allowed : s.dutyDrainMayRecord i epoch duty disposition) :
      Step rules s .dispatch (.dutyDrain i epoch duty disposition) { s with
        native := { s.native with dutyDrain := s.native.dutyDrain.record i epoch duty disposition } }
  | dutyInput (s : State) {p duty attempt next fleet finalization}
      (move : NativeDuties.DutyIntake (decide (rules.fleet = .dropsDutyReceipt))
        s.native.duties s.fleet s.native.finalization p duty attempt next fleet finalization)
      (keepsMode : s.keepsMode fleet)
      (allowed : s.permitsDutyIntake duty attempt next := by first | exact Or.inl rfl | exact s.unchangedDutyIntake _ _) :
      Step rules s p (.dutyInput duty attempt) { s with
        fleet
        native := s.native.captureDutyInput next finalization duty attempt s.fleet.now }
  | discardDutyInput (s : State) (duty : NativeDuties.Duty) (attempt : SessionId)
      (unaddressed : ∃ key, NativeDuties.Open s.fleet key duty ∧ s.fleet.current key ∧
        (NativeDuties.world s.fleet).currentArchitect key attempt ∧
        NativeDuties.Intake s.native.duties s.fleet duty attempt ∧
        s.native.limits.isSome ∧ ¬ s.nativeDutyReader key duty attempt) :
      Step rules s duty.owner (.discardDutyInput duty attempt) s
  | trainInput (s : State) {p event next fleet}
      (move : NativeFinalization.Intake s.native.finalization s.fleet p event next fleet)
      (keepsMode : s.keepsMode fleet) :
      Step rules s p (.trainInput event) { s with fleet, native := { s.native with finalization := next } }
  | duties (s : State) {p event next fleet finalization}
      (internal : match event with | .delivery .. => False | _ => True)
      (move : NativeDuties.Step s.native.duties s.fleet s.native.finalization p event next fleet finalization)
      (keepsMode : s.keepsMode fleet) :
      Step rules s p (.duties event) { s with
        fleet
        native := { s.native with duties := next, finalization, choice := s.native.captureChoice s.fleet fleet } }
  | finalization (s : State) {p event next fleet}
      (internal : match event with | .approve .. | .publish .. => True | _ => False)
      (move : NativeFinalization.StepWith (decide (rules.fleet = .acceptsSelfPass))
        s.native.finalization s.fleet p event next fleet)
      (keepsMode : s.keepsMode fleet) :
      Step rules s p (.finalization event) { s with fleet, native := { s.native with finalization := next } }
  | releaseEndInput (s : State) (episode : Nat) :
      Step rules s .daemon (.releaseEndInput episode) { s with
        native := s.native.recordReleaseEnd s.fleet.fleet.release episode }
  | eligibility (s : State) (verdict : EligibilityVerdict) {intended next : TimedFleet.State}
      (authorized : verdict.authorized s)
      (publish : Audit.MoveWith rules.fleet s.fleet .dispatch verdict.event intended)
      (payload : intended.fleet.eligibility verdict.issue = some verdict.eligibility)
      (applied : (¬ rules.losesVerdict verdict ∧ next = intended) ∨
        (rules.losesVerdict verdict ∧ next = s.fleet))
      (keepsMode : s.keepsMode next)
      (drain : rules.permitsDrainFleet s verdict.event next) :
      Step rules s .dispatch (.eligibility verdict) { s with
        fleet := next
        gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 }
        native := { s.native.captureFleet s.fleet verdict.event next with
          blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
          lastVerdict := put s.native.lastVerdict verdict.issue (some verdict.ordinal) } }
  | openChoice (s : State) (key : EscalationKey) (owed since : Nat) (limits : NativeTiming.Limits)
      (configured : s.native.limits = some limits)
      (candidate : s.native.choice.candidate key since) (idle : NativeChoice.idleScope s.fleet key)
      (fresh : NativeDuties.FreshOwed s.native.duties s.fleet owed)
      (undecided : s.fleet.fleet.engine.world.dispatch.decided owed = none) :
      Step rules s .dispatch (.openChoice key owed) { s with
        fleet := NativeChoice.openOwed s.fleet key owed since (limits.choice key.issue)
        native := { s.native with choice := s.native.choice.openChoice key owed } }
  | queueRelease (s : State) (last episode : Nat) (actor : ReleaseActor)
      (active : s.fleet.fleet.release = .active last) (newer : last < episode)
      (empty : s.native.pendingRelease = none) :
      Step rules s .daemon (.queueRelease episode actor) { s with
        native := { s.native with pendingRelease := some (episode, actor) } }
  | creditWrongDelivery (s : State) (key : NativeFinalization.DeliveryKey)
      (result : NativeFinalization.Result) (owed : Nat) {next fleet finalization} (issue : Issue)
      (fault : rules.creditsWrongDelivery s key result)
      (move : NativeDuties.Step s.native.duties s.fleet s.native.finalization .dispatch
        (.finalized key result owed) next fleet finalization)
      (found : NativeFinalization.issueAt fleet key.issue = some issue)
      (keepsMode : s.keepsMode (NativeFinalization.withDelivery fleet key issue (some .landedProtected))) :
      Step rules s .dispatch (.duties (.finalized key result owed)) { s with
        fleet := NativeFinalization.withDelivery fleet key issue (some .landedProtected)
        native := { s.native with
          duties := next
          finalization
          choice := s.native.captureChoice s.fleet
            (NativeFinalization.withDelivery fleet key issue (some .landedProtected)) } }
  | dropFinalization (s : State) (key : NativeFinalization.DeliveryKey)
      (result : NativeFinalization.Result) (owed : Nat) {next fleet finalization}
      (fault : rules.fleet = .dropsFinalizationRecord)
      (enabled : NativeDuties.Step s.native.duties s.fleet s.native.finalization .dispatch
        (.finalized key result owed) next fleet finalization) :
      Step rules s .dispatch (.duties (.finalized key result owed)) s
  | retireOlder (s : State) (id : SessionId) (attempt : Attempt) (row : Issue)
      (found : s.fleet.fleet.engine.world.daemon.attempts id = some attempt)
      (current : s.fleet.fleet.engine.world.dispatch.issues attempt.key.issue = some row)
      (older : attempt.key.epoch < row.row.basis.epoch ∨ s.staleNativeIncumbent id attempt)
      (live : attempt.phase ≠ .ended) :
      Step rules s .daemon (.retireOlder id) { s with fleet := NativeTiming.retireOlder s.fleet id attempt }

theorem Step.replacedDeliveredDuty {s t : State} {p id attempt}
    (step : Step {} s p (.replaceSilent id attempt) t) :
    ∃ owed limit nudged delivered, s.native.limits = some limit ∧
      (NativeDuties.world s.fleet).dispatch.obligations id = some owed ∧
      (NativeDuties.world t.fleet).dispatch.obligations id = some owed ∧
      (NativeDuties.world s.fleet).daemon.nudged id = some nudged ∧
      (NativeDuties.world t.fleet).daemon.nudged id = some nudged ∧
      s.native.duties.reads (.work id, attempt) = some owed.key ∧
      s.native.firstDeliveryAt (.work id, attempt) = some delivered ∧
      max nudged delivered + limit.replace owed.key.issue ≤ s.fleet.now := by
  cases step with
  | replaceSilent _ _ owed limit nudge configured duty _ _ _ nudged _ due _ _ =>
    rcases due with ⟨delivered, read, sample, elapsed⟩ | ⟨impossible, _⟩
    · exact ⟨owed, limit, nudge, delivered, configured, duty, duty, nudged, nudged, read, sample, elapsed⟩
    · cases impossible

#print axioms Step.replacedDeliveredDuty

theorem Step.replacementKeepsNativeOwnership {s t : State} {p id attempt}
    (step : Step {} s p (.replaceSilent id attempt) t) :
    ∃ owed, (NativeDuties.world s.fleet).dispatch.obligations id = some owed ∧
      nativeDeciderOwns s.native.drain s.fleet owed.key ∧
      (s.native.drain.rows owed.key.issue).effects (.start, attempt) =
        some ⟨attempt, .start, .a2, (s.native.drain.ledger s.fleet owed.key.issue).epoch⟩ := by
  cases step with
  | replaceSilent _ _ owed _ _ _ duty _ _ _ _ _ _ _ ownership =>
    rcases ownership with permitted | fault
    · exact ⟨owed, duty, permitted⟩
    · cases fault

#print axioms Step.replacementKeepsNativeOwnership

theorem Step.droppedChildFailureStutters {rules : Rules} {s t : State} {p : Part} {key : ParentDutyKey}
    (fault : rules.parent = .dropsChildFailureDuty) (cause : key.cause = .childArchitectFailed)
    (step : Step rules s p (.fleet (ParentCapacityControls.enqueueEvent key)) t) : t = s := by
  have removed : ¬ rules.parent.keeps (ParentCapacityControls.enqueueEvent key) := by
    rw [fault, ParentCapacityControls.childFailureKeepsExactlyOtherEvents]
    exact fun kept => kept cause
  cases step
  case fleet => exact (removed (by assumption)).elim
  case admission => exact (removed (by assumption)).elim
  case parent =>
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› with
    | native _ kept => exact (removed kept).elim
    | observed observation => cases observation
    | dropsOverdueChildDuty =>
      have overdue : key.cause = .childOverdue := by assumption
      cases overdue.symm.trans cause
  case dropChildFailureDuty => rfl

theorem Step.droppedTrackedChildFailureStutters {rules : Rules} {s t : State} {p : Part} {key : ParentDutyKey}
    (fault : rules.parent = .dropsChildFailureDuty) (cause : key.cause = .childArchitectFailed)
    (step : Step rules s p (.gap (.fleet (ParentCapacityControls.enqueueEvent key))) t) : t = s := by
  have removed : ¬ rules.parent.keeps (ParentCapacityControls.enqueueEvent key) := by
    rw [fault, ParentCapacityControls.childFailureKeepsExactlyOtherEvents]
    exact fun kept => kept cause
  cases step
  case gap => exact (removed (by assumption)).elim
  case gapDropChildFailureDuty => rfl

/-- An ordinary daemon enqueue does not publish or acknowledge a snapshot.
Thus the tracked fault retains the exact cursor the lawful move would. -/
theorem childFailureEnqueueKeepsCursor {v : GapControls.Variant} {cursor : GapControls.Cursor}
    {s : TimedFleet.State} {key : ParentDutyKey} {after : GapControls.State}
    (actual : GapControls.Step v (cursor.withFleet s) .daemon
      (.fleet (ParentCapacityControls.enqueueEvent key)) after) :
    after.cursor = cursor := by
  cases actual
  cases cursor
  rfl

#print axioms Step.droppedChildFailureStutters
#print axioms Step.droppedTrackedChildFailureStutters
#print axioms childFailureEnqueueKeepsCursor

theorem Step.retireOlderEffect {rules : Rules} {s t : State} {p id}
    (step : Step rules s p (.retireOlder id) t) :
    p = .daemon ∧ ∃ attempt row, s.fleet.fleet.engine.world.daemon.attempts id = some attempt ∧
      s.fleet.fleet.engine.world.dispatch.issues attempt.key.issue = some row ∧
      (attempt.key.epoch < row.row.basis.epoch ∨ s.staleNativeIncumbent id attempt) ∧ attempt.phase ≠ .ended ∧
      t.fleet = NativeTiming.retireOlder s.fleet id attempt := by
  cases step
  exact ⟨rfl, _, _, by assumption, by assumption, by assumption, by assumption, rfl⟩

/-- Ending a running incumbent changes that attempt, not its settled
ticket, receipt history, or the issue's reservation and open work. -/
theorem Step.runningRetirementFrame {rules : Rules} {s t : State} {p id attempt}
    (step : Step rules s p (.retireOlder id) t)
    (found : (NativeDrain.world s.fleet).daemon.attempts id = some attempt)
    (running : attempt.phase = .running) :
    (NativeDrain.world t.fleet).daemon.attempts id = some {attempt with phase := .ended} ∧
    t.fleet.results = s.fleet.results ∧ t.fleet.now = s.fleet.now ∧ t.native = s.native ∧
    t.fleet.fleet.occupied = s.fleet.fleet.occupied ∧ t.fleet.fleet.grantReplies = s.fleet.fleet.grantReplies ∧
    (NativeDrain.world t.fleet).dispatch = (NativeDrain.world s.fleet).dispatch ∧
    (NativeDrain.world t.fleet).daemon.architectAuthority = (NativeDrain.world s.fleet).daemon.architectAuthority ∧
    (NativeDrain.world t.fleet).daemon.nudged = (NativeDrain.world s.fleet).daemon.nudged := by
  obtain ⟨_, actual, _, stored, _, _, _, fleetEq⟩ := step.retireOlderEffect
  have same := Option.some.inj (stored.symm.trans found)
  subst actual
  have sameNative : t.native = s.native := by cases step; rfl
  rw [fleetEq, sameNative]
  exact ⟨(NativeTiming.retireOlderExactly _ _ _).1,
    by simp [NativeTiming.retireOlder, NativeTiming.mapDaemon, running],
    rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Step.dutyInputEffect {rules : Rules} {s t : State} {p duty attempt}
    (step : Step rules s p (.dutyInput duty attempt) t) :
    NativeDuties.DutyIntake (decide (rules.fleet = .dropsDutyReceipt)) s.native.duties s.fleet
      s.native.finalization p duty attempt t.native.duties t.fleet t.native.finalization := by
  cases step
  assumption

theorem Step.dutyEffect {rules : Rules} {s t : State} {p event}
    (step : Step rules s p (.duties event) t)
    (original : rules.fleet = .original ∨ event.finalizationEvent = none := by exact Or.inl rfl) :
    NativeDuties.Step s.native.duties s.fleet s.native.finalization p event
      t.native.duties t.fleet t.native.finalization := by
  cases step
  · assumption
  · rcases original with original | notFinalized
    · have fault := ‹rules.creditsWrongDelivery _ _ _›
      simp [Rules.creditsWrongDelivery, original] at fault
    · cases notFinalized
  · rcases original with original | notFinalized
    · have fault : rules.fleet = .dropsFinalizationRecord := by assumption
      rw [original] at fault
      cases fault
    · cases notFinalized

theorem Step.dutySourceAtomic {rules : Rules} {s t : State} {p e src key owed}
    (step : Step rules s p (.duties e) t)
    (source : NativeDuties.sourceCommit e t.native.duties = some (src, key, owed)) :
    ∃ d, t.fleet.fleet.engine.world.dispatch.obligations owed = some d ∧ d.key = key := by
  cases step
  · exact (‹NativeDuties.Step _ _ _ _ _ _ _ _›).sourceAtomic source
  · have recorded := ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    exact recorded.sourceAtomic source
  · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    have fresh := ‹NativeDuties.FreshOwed _ _ _›
    simp [NativeDuties.sourceCommit, NativeDuties.Event.source, fresh.1] at source

theorem Step.finalizedEffect {rules : Rules} {s t : State} {p key result owed}
    (step : Step rules s p (.duties (.finalized key result owed)) t)
    (recorded : NativeFinalization.RecordedAt s.native.finalization t.native.finalization key result) :
    ∃ committed, NativeFinalization.Step s.native.finalization s.fleet .dispatch (.record key result)
      t.native.finalization committed := by
  cases step
  · obtain ⟨_, _, committed, _, record, _⟩ :=
      (‹NativeDuties.Step _ _ _ _ _ _ _ _›).finalizationExactly
    exact ⟨committed, record⟩
  · obtain ⟨_, _, committed, _, record, _⟩ :=
      (‹NativeDuties.Step _ _ _ _ _ _ _ _›).finalizationExactly
    exact ⟨committed, record⟩
  · cases (recorded.1.symm.trans recorded.2)

theorem Step.trainIntakeEffect {rules : Rules} {s t : State} {p event}
    (step : Step rules s p (.trainInput event) t) :
    NativeFinalization.Intake s.native.finalization s.fleet p event t.native.finalization t.fleet := by
  cases step
  assumption

theorem Step.finalizationEffect {rules : Rules} {s t : State} {p event}
    (step : Step rules s p (.finalization event) t) :
    NativeFinalization.StepWith (decide (rules.fleet = .acceptsSelfPass))
      s.native.finalization s.fleet p event t.native.finalization t.fleet := by
  cases step
  assumption

theorem Step.drainEffect {rules : Rules} {s t : State} {p event}
    (step : Step rules s p (.drain event) t) :
    NativeDrain.Step s.native.drain s.fleet p event t.native.drain t.fleet := by
  cases step
  assumption

private theorem unchangedEnqueueCapture (s : State) (key : ParentDutyKey)
    (mode : OpaqueModeDrain.Variant) :
    let e := ParentCapacityControls.enqueueEvent key
    s.native.drain.permitsFleet s.fleet e s.fleet mode ∧
      s.native.drain = s.native.drain.afterFleet s.fleet e s.fleet ∧
      s.native.duties = s.native.duties.captureFleet s.fleet s.fleet e := by
  let e := ParentCapacityControls.enqueueEvent key
  have noQueue (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureQueue s.native.drain s.fleet s.fleet e i a = none := by
    obtain ⟨kind, id⟩ := a
    cases kind <;> rfl
  have noCommit (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureCommit s.fleet s.fleet e i a = false := by
    obtain ⟨kind, id⟩ := a
    cases kind <;> rfl
  refine ⟨⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩, ?_, rfl⟩
  · intro i a _ written
    rw [noQueue] at written
    cases written
  · intro i a written
    rw [noCommit] at written
    cases written
  · exact (NativeDrain.afterFleetUnchanged (fun i a => ⟨noQueue i a, noCommit i a⟩)).symm

theorem Step.captureEdge {rules : Rules} {s t : State} {p event e}
    (step : Step rules s p event t) (configured : s.native.limits.isSome = true)
    (captured : event.capturedFleet = some e) :
    s.native.drain.permitsFleet s.fleet e t.fleet rules.mode ∧
      t.native.drain = s.native.drain.afterFleet s.fleet e t.fleet ∧
      t.native.duties = s.native.duties.captureFleet s.fleet t.fleet e := by
  cases step <;> simp [Event.capturedFleet] at captured
  case gap =>
    cases ‹GapControls.Event› <;> simp at captured
    subst e
    cases chosen : s.native.limits with
    | none => simp [chosen] at configured
    | some limits =>
      expose_names
      exact ⟨by simpa [Rules.permitsDrainGap, Rules.permitsDrainFleet, chosen] using drain,
        by simp [NativeState.captureGap, NativeState.captureFleet, chosen],
        by simp [NativeState.captureGap, NativeState.captureFleet, chosen]⟩
  case dropChildFailureDuty =>
    subst e
    exact unchangedEnqueueCapture _ _ _
  case gapDropChildFailureDuty =>
    subst e
    exact unchangedEnqueueCapture _ _ _
  all_goals
    subst e
    cases chosen : s.native.limits with
    | none => simp [chosen] at configured
    | some limits =>
      expose_names
      exact ⟨by simpa [Rules.permitsDrainFleet, chosen] using drain,
        by simp [NativeState.captureFleet, chosen],
        by simp [NativeState.captureFleet, chosen]⟩

theorem Step.expiryFailureRecord {rules : Rules} {s t : State} {p id}
    (move : Step rules s p (.queueExpired id) t) :
    t.native.duties = s.native.duties.captureFailedWorker s.fleet t.fleet .queueExpiry id := by
  cases move
  rfl

theorem Step.queueExpiry {rules : Rules} {s t : State} {p id}
    (move : Step rules s p (.queueExpired id) t) :
    p = .daemon ∧ ∃ ticket, s.fleet.pending id ticket ∧ s.fleet.sent id = none ∧
      ticket.dueAt ≤ s.fleet.now ∧ t.fleet = NativeTiming.expireQueue s.fleet id ticket := by
  cases move
  exact ⟨rfl, _, by assumption, by assumption, by assumption, rfl⟩

theorem Step.readyReceipt {rules : Rules} {s t : State} {p id}
    (move : Step rules s p (.acceptReady id) t) :
    p = .daemon ∧ s.native.pendingInput = some (.ready id) ∧
      (∃ ticket, s.fleet.pending id ticket ∧ s.fleet.sent id = some () ∧
        rules.authorizesReady s ticket ∧ s.fleet.now < ticket.dueAt) ∧
      t.fleet.results id = some (.running s.fleet.now) := by
  cases move
  exact ⟨rfl, by assumption, ⟨_, by assumption, by assumption, by assumption, by assumption⟩,
    by simp [NativeTiming.acceptReady, put]⟩

private theorem receiptReadsOutbox {w next : World} {id : SessionId}
    (move : Move w .daemon (.receiveRunning id) next) :
    ∃ attempt, w.daemon.attempts id = some attempt ∧ w.daemon.runtimeOutbox id = some attempt.key := by
  cases move
  exact ⟨_, by assumption, by assumption⟩

theorem Step.readyReceiptUsesSend {rules : Rules} {s t : State} {p id}
    (move : Step rules s p (.acceptReady id) t) :
    ∃ ticket, s.fleet.pending id ticket ∧ s.fleet.sent id = some () ∧
      s.fleet.fleet.engine.world.daemon.runtimeOutbox id = some ticket.key := by
  cases move
  expose_names
  obtain ⟨attempt, known, requested⟩ := receiptReadsOutbox receives
  have exactAttempt := Option.some.inj (known.symm.trans pending.2.2)
  subst attempt
  exact ⟨ticket, pending, sent, requested⟩

theorem Step.appliesObservedStop {rules : Rules} {s t : State} {p stop}
    (move : Step rules s p (.applyStop stop) t) :
    p = .daemon ∧ s.native.pendingInput = some (.stopFeed stop) ∧
      t.fleet = NativeTiming.applyStop s.fleet (rules.stopFromView s stop) ∧
      t.gap = rules.stopGap s ∧ t.native.pendingInput = none := by
  cases move
  exact ⟨rfl, by assumption, rfl, rfl, rfl⟩

theorem Step.appliesStopReceipt {rules : Rules} {s t : State} {p stop}
    (move : Step rules s p (.applyStop stop) t)
    (original : rules.gap ≠ .losesGapSnapshot := by decide) :
    p = .daemon ∧ s.native.pendingInput = some (.stopFeed stop) ∧
      t.fleet = NativeTiming.applyStop s.fleet stop ∧ t.native.pendingInput = none := by
  obtain ⟨owner, buffered, applied, _, consumed⟩ := move.appliesObservedStop
  exact ⟨owner, buffered, by simpa [Rules.stopFromView, original] using applied, consumed⟩

theorem Step.workerClockEffect {rules : Rules} {s t : State} {p e}
    (move : Step rules s p (.workerClock e) t) :
    ∃ limits next, s.native.limits = some limits ∧
      NativeWorker.Step limits s.native.spent s.native.sessionProvenance
        s.native.workers s.fleet p e t.native.workers next ∧ t.fleet = rules.afterWorkerClock next e := by
  cases move
  exact ⟨_, _, by assumption, by assumption, rfl⟩

theorem originalHeartbeatLeavesFleet {s t : State} {p id}
    (step : Step {} s p (.workerClock (.heartbeat id)) t) : t.fleet = s.fleet := by
  obtain ⟨_, _, _, heartbeat, after⟩ := step.workerClockEffect
  exact after.trans heartbeat.heartbeatExactly.2.2.1

theorem resetHeartbeatChangesOnlyClock {s t : State} {p id}
    (step : Step { fleet := .restartsWorkerProgressOnHeartbeat } s p (.workerClock (.heartbeat id)) t) :
    t.fleet = NativeTiming.mapDaemon s.fleet (fun d =>
      { d with clocks := put d.clocks id (some s.fleet.now) }) ∧ t.native.spent = s.native.spent := by
  obtain ⟨_, _, _, heartbeat, after⟩ := step.workerClockEffect
  refine ⟨?_, ?_⟩
  · rw [after, heartbeat.heartbeatExactly.2.2.1]
    rfl
  · cases step
    rfl

theorem Step.workerDueEffect {rules : Rules} {s t : State} {p e}
    (move : Step rules s p (.workerDueSource e) t) :
    WorkerDueSource.Step s.native.workers s.native.workerSources s.fleet p e t.native.workerSources t.fleet := by
  cases move
  assumption

/-- Both configured architect launch routes check the same durable worker
address. The cursor cannot bypass the check. -/
theorem Step.architectStartHasUnclaimedId {rules : Rules} {s t : State} {key : EscalationKey}
    {id : SessionId} {limits : NativeTiming.Limits} (configured : s.native.limits = some limits)
    (start : Step rules s .daemon (.fleet (.start key id)) t ∨
      Step rules s .daemon (.gap (.fleet (.start key id))) t) :
    s.fleet.fleet.engine.world.workerIdUnclaimed id := by
  have allowed {next} (gate : rules.permitsNativeFleet s (.start key id) next) :
      s.fleet.fleet.engine.world.workerIdUnclaimed id := by
    have h : rules.allowsNormal s.native ∧ rules.permitsCompetingStart s ∧
        rules.permitsEpoch s.fleet key ∧ (nativeDeciderOwns s.native.drain s.fleet key ∨ rules.authorsForeignStart = true) ∧
        s.fleet.fleet.engine.world.workerIdUnclaimed id := by
      simpa only [Rules.permitsNativeFleet, configured] using gate
    exact h.2.2.2.2
  rcases start with plain | tracked
  · cases plain <;> exact allowed (by assumption)
  · cases tracked
    apply allowed
    simpa only [Rules.permitsNativeGap, configured] using
      (by assumption : rules.permitsNativeGap s (.fleet (.start key id)) _)

#print axioms Step.architectStartHasUnclaimedId

theorem Step.keepsLimits {rules : Rules} {s t : State} {p e} (move : Step rules s p e t) :
    t.native.limits = s.native.limits := by
  cases move <;> first
  | rfl
  | exact NativeState.ingestKeepsLimits _ _ _
  | exact NativeState.captureGapKeepsLimits _ _ _ _
  | unfold NativeState.recordReleaseEnd; split <;> rfl

/-- Intake records the arrival at the wall-clock sample already in the runner.
It does not claim that the connection or retirement has happened. -/
theorem Step.ingressEffects {rules : Rules} {s t : State} {p event}
    (move : Step rules s p (.ingress event) t) :
    p = .daemon ∧ t = { s with native := s.native.ingest s.fleet.now event } := by
  cases move
  exact ⟨rfl, rfl⟩

theorem Step.ingressIgnoresGit {rules : Rules} {s t : State} {p event}
    (move : Step rules s p (.ingress event) t) (other : OpaqueMerge.State) :
    Step rules { s with merge := other } p (.ingress event) { t with merge := other } := by
  cases move
  exact .ingress _ _ (by assumption)

theorem Step.notSender {rules : Rules} {s t : State} {owner action} :
    ¬ Step rules s owner (.sender action) t := by
  intro move
  cases move

/-- Changing the merge lane's entire observation leaves a daemon fleet decision
    and its exact successor unchanged, except for that external observation. -/
theorem daemonFleetDecisionIgnoresGit {s t : State} {e : TimedFleet.Event}
    (step : Step {} s .daemon (.fleet e) t) (other : OpaqueMerge.State) :
    Step {} { s with merge := other } .daemon (.fleet e) { t with merge := other } := by
  cases step with
  | fleet move mode gap _ parent native drain =>
    exact .fleet _ move mode gap (originalPermitsFleetEvent (rules := {}) rfl _ _) parent native drain
  | admission move mode gap _ parent native drain =>
    exact .admission _ move mode gap (originalPermitsFleetEvent (rules := {}) rfl _ _) parent native drain
  | parent move mode gap _ native drain =>
    exact .parent _ move mode gap (originalPermitsFleetEvent (rules := {}) rfl _ _) native drain
  | dropChildFailureDuty =>
    have impossible := (‹ChildFailureDrop _ _ _ _ _›).fault
    cases impossible

theorem Step.preservesModeAttachment {rules : Rules} {s t : State} {p : Part} {event : Event}
    (step : Step rules s p event t) :
    t.modeIssue = s.modeIssue ∧ (s.keepsMode s.fleet → t.keepsMode t.fleet) := by
  cases step
  case redeliverReady => exact ⟨rfl, id⟩
  case retainReady => exact ⟨rfl, id⟩
  case recoverReady => exact ⟨rfl, fun _ => by assumption⟩
  case retireReady => exact ⟨rfl, id⟩
  case dutyDrain => exact ⟨rfl, id⟩
  case discardDutyInput => exact ⟨rfl, id⟩
  case dropChildFailureDuty => exact ⟨rfl, id⟩
  case gapDropChildFailureDuty => exact ⟨rfl, id⟩
  · expose_names
    exact ⟨rfl, State.keepsModeAtPreserves keepsMode⟩
  · exact ⟨rfl, id⟩
  · exact ⟨rfl, fun _ issue tracked => keepsReflectedMode s _ _ (by assumption) (by assumption) issue tracked⟩
  · exact ⟨rfl, fun _ => by assumption⟩
  · expose_names
    exact ⟨rfl, State.keepsModeAtPreserves keepsMode⟩
  · exact ⟨rfl, id⟩
  · exact ⟨rfl, fun _ => by assumption⟩
  · exact ⟨rfl, id⟩
  · exact ⟨rfl, fun _ => by assumption⟩
  · exact ⟨rfl, id⟩
  · exact ⟨rfl, id⟩
  · exact ⟨rfl, id⟩
  · exact ⟨rfl, fun _ => by assumption⟩
  · exact ⟨rfl, fun _ => by assumption⟩
  · exact ⟨rfl, id⟩
  · exact ⟨rfl, fun _ => by assumption⟩
  case releaseEndInput => exact ⟨rfl, id⟩
  case openChoice => exact ⟨rfl, id⟩
  case queueRelease => exact ⟨rfl, id⟩
  case dropFinalization => exact ⟨rfl, id⟩
  all_goals exact ⟨rfl, fun kept => by first | exact kept | assumption⟩

/-- In configured operation an attached issue has exactly the mirrored phase
writer. Native per-effect edges still run for that issue. -/
theorem Step.configuredNativeControlUnattached {rules : Rules} {s t : State} {p e i limits}
    (step : Step rules s p (.drain e) t) (configured : s.native.limits = some limits)
    (identifiedIssue : e.cutoverIssue = some i) (phaseEvent : e.writesControl = true) :
    s.modeIssue ≠ some i := by
  cases step
  expose_names
  have equal := Option.some.inj (identified.symm.trans identifiedIssue)
  subst i
  rcases routed with legacy | perEffect | unattached
  · rw [configured] at legacy
    cases legacy
  · rw [phaseEvent] at perEffect
    cases perEffect
  · exact unattached

/-- Each mirrored phase edge checks coherence before the copy; stale attached
state cannot overwrite a different native phase or process. -/
theorem Step.attachedControlAgreesAtPhaseEdge {rules : Rules} {s t : State} {p e i limits}
    (step : Step rules s p (.mode e) t) (configured : s.native.limits = some limits)
    (attached : s.modeIssue = some i) (phaseEvent : NativeDrain.mirrorsControl e = true) :
    s.attachedControlAgrees i := by
  cases step
  expose_names
  have equal := Option.some.inj (bound.symm.trans attached)
  subst i
  have guard : s.native.drain.permitsAttached s.fleet issue rules.mode e ∧
      (NativeDrain.mirrorsControl e = true → s.attachedControlAgrees issue) := by
    simpa only [Rules.permitsAttachedMode, configured] using drain
  exact guard.2 phaseEvent

theorem Step.attachedControlAgreesAfterPhaseEdge {rules : Rules} {s t : State} {p e i limits}
    (step : Step rules s p (.mode e) t) (configured : s.native.limits = some limits)
    (attached : s.modeIssue = some i) (phaseEvent : NativeDrain.mirrorsControl e = true) :
    t.attachedControlAgrees i := by
  cases step
  expose_names
  have equal := Option.some.inj (bound.symm.trans attached)
  subst i
  simp [State.attachedControlAgrees, NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
    NativeDrain.State.setControl, NativeDrain.State.ledger, phaseEvent, put]

abbrev Path (rules : Rules) := Fleet.Path (Step rules)

theorem fleetTraceEmbeds {rules : Rules} {a b : TimedFleet.State}
    (trace : Fleet.Path (Audit.MoveWith rules.fleet) a b)
    (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (clean : rules.readsGitBeforeSend = false := by rfl)
    (parent : rules.parent = .original := by rfl)
    (noRenudge : rules.fleet ≠ .renudgesAfterRetention := by decide) :
    Path rules ⟨a, merge, mode, none, none, none, {}⟩ ⟨b, merge, mode, none, none, none, {}⟩ := by
  induction trace with
  | initial => exact .initial
  | next _ move ih =>
    exact .next ih (.fleet _ move (by intro _ impossible; cases impossible) rfl
      (originalPermitsFleetEvent clean _ _) (Or.inl parent) (unconfiguredNativeFleet rfl noRenudge))

theorem admissionTraceEmbeds {rules : Rules} {a b : TimedFleet.State}
    (trace : Fleet.Path (AdmissionControls.MoveWith rules.admission) a b)
    (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (clean : rules.readsGitBeforeSend = false := by rfl)
    (parent : rules.parent = .original := by rfl)
    (noRenudge : rules.fleet ≠ .renudgesAfterRetention := by decide) :
    Path rules ⟨a, merge, mode, none, none, none, {}⟩ ⟨b, merge, mode, none, none, none, {}⟩ := by
  induction trace with
  | initial => exact .initial
  | next _ move ih =>
    exact .next ih (.admission _ move (by intro _ impossible; cases impossible) rfl
      (originalPermitsFleetEvent clean _ _) (Or.inl parent) (unconfiguredNativeFleet rfl noRenudge))

def attachGap (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) (gap : GapControls.State) : State :=
  ⟨gap.fleet, merge, mode, none, some gap.cursor, none, {}⟩

private theorem gapStepEmbeds {rules : Rules} {a b : GapControls.State} {p : Part} {e : GapControls.Event}
    (step : GapControls.Step rules.gap a p e b) (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (parent : rules.parent = .original := by rfl) :
    Step rules (attachGap merge mode a) p (.gap e) (attachGap merge mode b) := by
  exact .gap (attachGap merge mode a) rfl
    (by simpa only [attachGap, GapControls.Cursor.roundTrip] using step)
    (by intro _ impossible; cases impossible)
    (by cases e <;> first | exact Or.inl parent | trivial)

theorem gapTraceEmbeds {rules : Rules} {a b : GapControls.State}
    (trace : GapControls.Path rules.gap a b) (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (parent : rules.parent = .original := by rfl) :
    Path rules (attachGap merge mode a) (attachGap merge mode b) := by
  induction trace with
  | initial => exact .initial
  | next _ move ih => exact .next ih (gapStepEmbeds move merge mode parent)

/-- Merge observations leave the issue and its mode unchanged. -/
theorem mergeTraceEmbeds {rules : Rules} {a b : OpaqueMerge.State}
    (trace : OpaqueMerge.Trace rules.merge a b) (fleet : TimedFleet.State) (mode : OpaqueModeDrain.State) :
    Path rules ⟨fleet, a, mode, none, none, none, {}⟩ ⟨fleet, b, mode, none, none, none, {}⟩ := by
  induction trace with
  | initial => exact .initial
  | next _ move ih => exact .next ih (.merge _ move)

private theorem attachModeStep {rules : Rules} {a b : OpaqueModeDrain.State}
    {p : Part} {e : OpaqueModeDrain.Event} {fleet : TimedFleet.State} (merge : OpaqueMerge.State)
    (issue : IssueId) (available : ∃ row, fleet.fleet.engine.world.dispatch.issues issue = some row)
    (move : OpaqueModeDrain.Step rules.mode a p e b) :
    Step rules (attachMode fleet merge issue a) p (.mode e) (attachMode fleet merge issue b) := by
  let s := attachMode fleet merge issue a
  have allowed := rules.permitsAttachedDutyDrainUnconfigured s issue e rfl
  have after := rules.afterAttachedDutyDrainUnconfigured s issue e rfl
  have step := Step.mode (rules := rules) s move rfl (reflectModeObserves available a) (duties := allowed)
  simp only [after] at step
  simpa only [s, attachMode, overwriteMode, Option.map_none, NativeState.afterAttachedModeDefault] using step

theorem modeTraceEmbeds {rules : Rules} {a b : OpaqueModeDrain.State}
    (trace : OpaqueModeDrain.Path rules.mode a b) {fleet : TimedFleet.State} (merge : OpaqueMerge.State)
    (issue : IssueId) (available : ∃ row, fleet.fleet.engine.world.dispatch.issues issue = some row) :
    Path rules (attachMode fleet merge issue a) (attachMode fleet merge issue b) := by
  induction trace with
  | initial => exact .initial
  | next _ move ih => exact .next ih (attachModeStep merge issue available move)

theorem mergeTraceProjects {rules : Rules} {a b : State} (trace : Path rules a b) :
    OpaqueMerge.Trace rules.merge a.merge b.merge := by
  induction trace with
  | initial => exact .initial
  | next _ move ih =>
    cases move
    · exact ih
    · exact .next ih (by assumption)
    · exact ih
    · exact ih
    · exact ih
    · exact ih
    · exact ih
    · exact ih
    all_goals exact ih

theorem modeTraceProjects {rules : Rules} {a b : State} (trace : Path rules a b) :
    OpaqueModeDrain.Path rules.mode a.mode b.mode := by
  induction trace with
  | initial => exact .initial
  | next _ move ih =>
    cases move
    · exact ih
    · exact ih
    · exact .next ih (by assumption)
    · exact ih
    · exact ih
    · exact ih
    · exact ih
    · exact ih
    all_goals exact ih

theorem protectedMergeSafe {a b : State} {base : OpaqueMerge.Base} {policy : OpaqueMerge.Policy}
    {landing : OpaqueMerge.Landing} (initial : a.merge = OpaqueMerge.initial base policy)
    (trace : Path {} a b) (landed : b.merge.phase = .landed landing) : landing.safe := by
  have seen := mergeTraceProjects trace
  rw [initial] at seen
  exact OpaqueMerge.mergeSafety seen landed

theorem modeStepSafe {a b c : State} {mode : OpaqueModeDrain.Mode} {owner : Part} {event : OpaqueModeDrain.Event}
    (initial : a.mode = OpaqueModeDrain.initial mode) (trace : Path {} a b)
    (step : Step {} b owner (.mode event) c) : OpaqueModeDrain.OneDeciderStep b.mode event c.mode := by
  have seen := modeTraceProjects trace
  rw [initial] at seen
  cases step
  exact OpaqueModeDrain.original_step_safe seen (by assumption)

theorem modeCommitUsesIssueEpoch {a b c : State} {mode : OpaqueModeDrain.Mode}
    {owner : Part} {effect : OpaqueModeDrain.Effect}
    (initial : a.mode = OpaqueModeDrain.initial mode) (trace : Path {} a b)
    (step : Step {} b owner (.mode (.commit effect)) c) :
    ∃ issue row, b.modeIssue = some issue ∧ b.fleet.fleet.engine.world.dispatch.issues issue = some row ∧
      effect.epoch = row.modeEpoch ∧ c.mode.receipts effect.id = some row.modeEpoch := by
  have safety := modeStepSafe initial trace step
  cases step
  obtain ⟨row, found, epoch, _⟩ := (by assumption : observeMode _ _ _)
  exact ⟨_, row, by assumption, found, safety.1.trans epoch.symm, epoch ▸ safety.2.2⟩

structure Run (rules : Rules) where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, Step rules (state n) (owner n) (event n) (state (n + 1))

def embedFleetRun {rules : Rules} (run : Audit.Run rules.fleet) (merge : OpaqueMerge.State)
    (mode : OpaqueModeDrain.State) (clean : rules.readsGitBeforeSend = false := by rfl)
    (parent : rules.parent = .original := by rfl)
    (noRenudge : rules.fleet ≠ .renudgesAfterRetention := by decide) : Run rules where
  state n := ⟨run.state n, merge, mode, none, none, none, {}⟩
  owner := run.owner
  event n := .fleet (run.event n)
  valid n := .fleet _ (run.valid n) (by intro _ impossible; cases impossible) rfl
    (originalPermitsFleetEvent clean _ _) (Or.inl parent) (unconfiguredNativeFleet rfl noRenudge)

def embedGapRun {rules : Rules} (run : GapControls.Run rules.gap) (merge : OpaqueMerge.State)
    (mode : OpaqueModeDrain.State) (parent : rules.parent = .original := by rfl) : Run rules where
  state n := attachGap merge mode (run.state n)
  owner := run.owner
  event n := .gap (run.event n)
  valid n := gapStepEmbeds (run.valid n) merge mode parent

private theorem parentCapacityStep {rules : Rules} {a b : TimedFleet.State} {p e}
    (move : ParentCapacityControls.MoveWith rules.parent a p e b)
    (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) (clean : rules.readsGitBeforeSend = false)
    (noRenudge : rules.fleet ≠ .renudgesAfterRetention) :
    Step rules ⟨a, merge, mode, none, none, none, {}⟩ p (.fleet e) ⟨b, merge, mode, none, none, none, {}⟩ :=
  .parent _ move (by intro _ impossible; cases impossible) rfl (originalPermitsFleetEvent clean _ _)
    (unconfiguredNativeFleet rfl noRenudge)

theorem parentCapacityTraceEmbeds {rules : Rules} {a b : TimedFleet.State}
    (trace : Fleet.Path (ParentCapacityControls.MoveWith rules.parent) a b)
    (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (clean : rules.readsGitBeforeSend = false := by rfl)
    (noRenudge : rules.fleet ≠ .renudgesAfterRetention := by decide) :
    Path rules ⟨a, merge, mode, none, none, none, {}⟩ ⟨b, merge, mode, none, none, none, {}⟩ := by
  induction trace with
  | initial => exact .initial
  | next _ move ih => exact .next ih (parentCapacityStep move merge mode clean noRenudge)

def embedParentCapacityRun {rules : Rules} (run : ParentCapacityControls.Run rules.parent)
    (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (clean : rules.readsGitBeforeSend = false := by rfl)
    (noRenudge : rules.fleet ≠ .renudgesAfterRetention := by decide) : Run rules where
  state n := ⟨run.state n, merge, mode, none, none, none, {}⟩
  owner := run.owner
  event n := .fleet (run.event n)
  valid n := parentCapacityStep (run.valid n) merge mode clean noRenudge

def MergeControl (mutation : OpaqueMerge.Variant) (fleet : TimedFleet.State)
    (mode : OpaqueModeDrain.State) : Prop :=
  ∃ before good bad : State, ∃ reason : OpaqueMerge.Refusal, ∃ landing : OpaqueMerge.Landing,
    before.fleet = fleet ∧ before.mode = mode ∧
    Path {} before good ∧ Path { merge := mutation } before bad ∧
    good.merge.phase = .refused reason ∧ bad.merge.phase = .landed landing ∧ ¬ landing.safe

private theorem embedMergeControl {mutation : OpaqueMerge.Variant} {start good bad : OpaqueMerge.State}
    {reason : OpaqueMerge.Refusal} {landing : OpaqueMerge.Landing}
    (fleet : TimedFleet.State) (mode : OpaqueModeDrain.State)
    (original : OpaqueMerge.Trace .original start good) (mutant : OpaqueMerge.Trace mutation start bad)
    (refused : good.phase = .refused reason) (landed : bad.phase = .landed landing)
    (violation : ¬ landing.safe) : MergeControl mutation fleet mode :=
  ⟨_, _, _, reason, landing, rfl, rfl, mergeTraceEmbeds original fleet mode,
    mergeTraceEmbeds mutant fleet mode, refused, landed, violation⟩

theorem protectedMergeControls (fleet : TimedFleet.State) (mode : OpaqueModeDrain.State) :
    MergeControl .ignoresTestedBase fleet mode ∧
    MergeControl .skipsCompareAndSet fleet mode ∧ MergeControl .ignoresRetraction fleet mode := by
  obtain ⟨staleGood, staleBad, _, _, staleViolation⟩ := OpaqueMerge.staleTestedBaseControl
  obtain ⟨movedGood, movedBad, _, _, movedViolation⟩ := OpaqueMerge.skippedCompareAndSetControl
  obtain ⟨retractedGood, retractedBad, _, retractedViolation⟩ := OpaqueMerge.retractedBeforeAuthorizationControl
  exact ⟨embedMergeControl fleet mode staleGood staleBad rfl rfl staleViolation,
    embedMergeControl fleet mode movedGood movedBad rfl rfl movedViolation,
    embedMergeControl fleet mode retractedGood retractedBad rfl rfl retractedViolation⟩

def ModeControl (mutation : OpaqueModeDrain.Variant) (fleet : TimedFleet.State)
    (merge : OpaqueMerge.State) (issue : IssueId) : Prop :=
  ∃ start before after : State, ∃ owner event,
    start = attachMode fleet merge issue (OpaqueModeDrain.initial .a1) ∧
    Path {} start before ∧ Path { mode := mutation } start after ∧
    observeMode before.fleet issue before.mode ∧ observeMode after.fleet issue after.mode ∧
    Step { mode := mutation } before owner (.mode event) after ∧
    ¬ OpaqueModeDrain.OneDeciderStep before.mode event after.mode

private theorem embedModeControl {mutation : OpaqueModeDrain.Variant} {before after : OpaqueModeDrain.State}
    {owner : Part} {event : OpaqueModeDrain.Event}
    {fleet : TimedFleet.State} (merge : OpaqueMerge.State) (issue : IssueId)
    (available : ∃ row, fleet.fleet.engine.world.dispatch.issues issue = some row)
    (original : OpaqueModeDrain.Path .original (OpaqueModeDrain.initial .a1) before)
    (mutant : OpaqueModeDrain.Path mutation (OpaqueModeDrain.initial .a1) after)
    (step : OpaqueModeDrain.Step mutation before owner event after)
    (violation : ¬ OpaqueModeDrain.OneDeciderStep before event after) : ModeControl mutation fleet merge issue :=
  ⟨_, _, _, owner, event, rfl, modeTraceEmbeds original merge issue available,
    modeTraceEmbeds mutant merge issue available, reflectModeObserves available before,
    reflectModeObserves available after, attachModeStep (rules := { mode := mutation }) merge issue available step,
    violation⟩

theorem opaqueModeControls (merge : OpaqueMerge.State) :
    let fleet : TimedFleet.State := { fleet := Fleet.AdmissionFixture.granted }
    ModeControl .uncheckedEpoch fleet merge 0 ∧ ModeControl .uncheckedRecoveryDrain fleet merge 0 := by
  obtain ⟨epochGood, epochBad, epochStep, epochViolation⟩ := OpaqueModeDrain.uncheckedEpoch_lateA1Start
  obtain ⟨drainGood, drainBad, drainStep, drainViolation⟩ :=
    OpaqueModeDrain.uncheckedRecoveryDrain_switchesWithoutDisposition
  exact ⟨embedModeControl merge 0 ⟨_, rfl⟩ epochGood epochBad epochStep epochViolation,
    embedModeControl merge 0 ⟨_, rfl⟩ drainGood drainBad drainStep drainViolation⟩

private theorem appendNative {v : AdmissionControls.Variant} {a b c : TimedFleet.State}
    (first : Fleet.Path (AdmissionControls.MoveWith v) a b) (suffix : Fleet.Path TimedFleet.Step b c) :
    Fleet.Path (AdmissionControls.MoveWith v) a c := by
  induction suffix with
  | initial => exact first
  | next _ move ih => exact .next ih (.native move)

private def inRunner (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (fleet : TimedFleet.State) : State := ⟨fleet, merge, mode, none, none, none, {}⟩

theorem protectedDeliveryControl (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    ∃ start good bad : State, Path {} start good ∧ Path { admission := .missesProtectedVerdict } start bad ∧
      good.fleet.fleet.engine.world.daemon.slots = [0] ∧ bad.fleet.fleet.engine.world.daemon.slots = [1] := by
  obtain ⟨a, b, _, _, _, good, bad, _, intake, ranked, delivery, _, current, missed, _, _, high, low,
    highSlots, lowSlots, _, _⟩ := AdmissionControls.protectedDeliveryRankBypassControl
  have initialPath (v : AdmissionControls.Variant) : Fleet.Path (AdmissionControls.MoveWith v) a _ :=
    .next (appendNative (.next .initial (.observed intake)) ranked) (.native delivery)
  exact ⟨inRunner merge mode a, inRunner merge mode good, inRunner merge mode bad,
    admissionTraceEmbeds (.next (.next (initialPath _) current) high) merge mode,
    admissionTraceEmbeds (.next (.next (initialPath _) missed) low) merge mode, highSlots, lowSlots⟩

theorem staleAdmissionControl (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    ∃ start good bad : State, Path {} start good ∧ Path { admission := .ignoresGrantRevision } start bad ∧
      good.fleet.fleet.grantReplies 3 = some (.refused .staleRevisionOrStatus) ∧
      bad.fleet.fleet.grantReplies 3 = some (.committed ⟨0, 3⟩) := by
  obtain ⟨start, _, _, good, bad, _, _, reparent, update, _, refuse, grant, refused, _, _, granted, _, _, _⟩ :=
    AdmissionControls.staleEligibleAdmissionControl
  exact ⟨inRunner merge mode start, inRunner merge mode good, inRunner merge mode bad,
    admissionTraceEmbeds (.next (.next (.next .initial (.native reparent)) (.native update)) refuse) merge mode,
    admissionTraceEmbeds (.next (.next (.next .initial (.native reparent)) (.native update)) grant) merge mode,
    refused, granted⟩

theorem directWorkingControl (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    ∃ start good bad : State, Path {} start good ∧ Path { admission := .startsWithoutReservation } start bad ∧
      (∃ r ∈ good.fleet.fleet.occupied, r.key = ⟨0, 0⟩) ∧ good.fleet.results 8 = some (.running 0) ∧
      bad.fleet.fleet.occupied = [] ∧ bad.fleet.results 8 = some (.running 0) := by
  obtain ⟨start, _, _, _, _, _, good, _, _, bad, _, _, direct, publish, _, reserve, stage, request, run,
    normalReceipt, heldSlot, sameSlots, _, early, earlySend, earlyRun, earlyReceipt, emptySlots, _, _, _⟩ :=
    AdmissionControls.directWorkingFirstTurnBeforeReservationControl
  have runningHasSlot : ∃ r ∈ good.fleet.occupied, r.key = ⟨0, 0⟩ := by
    obtain ⟨r, member, key, _⟩ := heldSlot
    exact ⟨r, by rw [sameSlots]; exact member, key⟩
  have initialPath (v : AdmissionControls.Variant) : Fleet.Path (AdmissionControls.MoveWith v) start _ :=
    .next (.next .initial (.observed direct)) (.native publish)
  exact ⟨inRunner merge mode start, inRunner merge mode good, inRunner merge mode bad,
    admissionTraceEmbeds (.next (.next (.next (.next (initialPath _) reserve) stage) request) run) merge mode,
    admissionTraceEmbeds (.next (.next (.next (initialPath _) early) earlySend) earlyRun) merge mode,
    runningHasSlot, normalReceipt, emptySlots, earlyReceipt⟩

theorem stopResumeGapControl (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    ∃ start stopped : State, Path {} start stopped ∧
      (stopped.fleet.fleet.engine.world.daemon.attempts 5).map (·.phase) = some .ended ∧
      ∃ mutant : Run { gap := .losesGapSnapshot }, Path { gap := .losesGapSnapshot } start (mutant.state 0) ∧
        ∀ n, (GapControls.Snapshot.read (mutant.state n).fleet).issues 0 = some (.todo, 1) ∧
          ((mutant.state n).gap.map fun c => c.observed.issues 0) = some (some (.in_progress, 0)) ∧
          (∃ attempt, (mutant.state n).fleet.fleet.engine.world.daemon.attempts 5 = some attempt ∧
            attempt.phase = .running ∧ attempt.key.epoch = 0) := by
  obtain ⟨ended, original, phase, mutant, badPath, _, wrong⟩ := GapControls.stopResumeAcrossGapControl
  refine ⟨_, _, gapTraceEmbeds original merge mode, phase, embedGapRun mutant merge mode,
    gapTraceEmbeds badPath merge mode, ?_⟩
  intro n
  obtain ⟨latest, stale, live⟩ := wrong n
  exact ⟨latest, congrArg some stale, _, live, rfl, rfl⟩

theorem epochRetirementControl (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    ∃ start viewed ended premature : State,
      Path {} start viewed ∧ Step {} viewed .daemon (.gap (.endObsolete 5)) ended ∧
      (ended.fleet.fleet.engine.world.daemon.attempts 5).map (·.phase) = some .ended ∧
      Path { gap := .countsActBeforeRetirement } start premature ∧
      Step { gap := .countsActBeforeRetirement } viewed .daemon (.gap (.fleet (.start ⟨0, 1⟩ 8))) premature ∧
      premature.fleet.fleet.engine.world.daemon.attempts 8 = some ⟨⟨0, 1⟩, .architect, .pending⟩ ∧
      ∃ cursor, viewed.gap = some cursor ∧ ¬ (cursor.withFleet viewed.fleet).beforeNewAct ⟨0, 1⟩ := by
  obtain ⟨original, ⟨_, endMove, ended⟩, premature, mutant, startMove, pending, owed⟩ :=
    GapControls.nextEpochActBeforeRetirementControl
  exact ⟨_, _, _, attachGap merge mode premature, gapTraceEmbeds original merge mode,
    gapStepEmbeds endMove merge mode, ended, gapTraceEmbeds mutant merge mode,
    gapStepEmbeds startMove merge mode, pending, _, rfl,
    by
      simp only [attachGap, GapControls.Cursor.roundTrip]
      exact owed⟩

theorem parentStopCascadeControl (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    ∃ start ended missed : State,
      Path {} start ended ∧ (ended.fleet.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 1 ∧
      (ended.fleet.fleet.engine.world.daemon.attempts 6).map (·.phase) = some .ended ∧
      Path { fleet := .stopsParentOnly } start missed ∧
      (missed.fleet.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 0 ∧
      (missed.fleet.fleet.engine.world.daemon.attempts 6).map (·.phase) = some .running := by
  obtain ⟨stopped, ended, _, original, advanced, finish, retired, mutant, _, unchanged, running⟩ :=
    ParentControls.parentStopCascadesControl
  have rows : ended.fleet.engine.world.dispatch.issues = stopped.fleet.engine.world.dispatch.issues :=
    writesOnlyOwnedFacts finish (.core .issue) (by decide)
  have childEpoch := congrArg (fun table => (table 1).map (fun (row : Issue) => row.row.basis.epoch)) rows
  have phase := congrArg (Option.map (fun (attempt : Attempt) => attempt.phase)) running
  exact ⟨_, _, _, fleetTraceEmbeds (.next original (.native finish)) merge mode, childEpoch.trans advanced,
    retired, fleetTraceEmbeds mutant merge mode, unchanged, phase⟩

/-- The same recorded intent is sent at both revisions in the original.
    The Git-reading mutant sends at revision zero, but not after the base moves. -/
theorem daemonGitReadControl (mode : OpaqueModeDrain.State) :
    ∃ before after : State, ∃ id,
      Step {} before .daemon (.fleet (.send id)) after ∧
      Step { readsGitBeforeSend := true } before .daemon (.fleet (.send id)) after ∧
      ∃ other : OpaqueMerge.State,
        Path {} before { after with merge := other } ∧
        Path { readsGitBeforeSend := true } before { before with merge := other } ∧
        (∀ t, ¬ Step { readsGitBeforeSend := true } { before with merge := other }
          .daemon (.fleet (.send id)) t) := by
  have sample : ∃ a b, TimedFleet.Step a .daemon (.send 8) b :=
    ⟨_, _, Audit.releaseDrainControl.2.2.2.1⟩
  obtain ⟨before, after, send⟩ := sample
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let other : OpaqueMerge.State := { merge with base := ⟨⟨1⟩, ⟨1⟩⟩ }
  let start := inRunner merge mode before
  have moveBase : OpaqueMerge.Step .original merge .agent (.baseMoved ⟨1⟩) other :=
    OpaqueMerge.Step.moveBase merge other.base (by decide)
  have good : Step {} start .daemon (.fleet (.send 8)) (inRunner merge mode after) :=
    .fleet _ (.native send) (by intro _ impossible; cases impossible) rfl (Or.inl rfl)
  have yes : Step { readsGitBeforeSend := true } start .daemon (.fleet (.send 8))
      (inRunner merge mode after) :=
    .fleet _ (.native send) (by intro _ impossible; cases impossible) rfl (Or.inr rfl)
  have moved : ∀ rules : Rules, rules.merge = .original →
      Step rules start .agent (.merge (.baseMoved ⟨1⟩)) { start with merge := other } :=
    fun _ same => .merge _ (same.symm ▸ moveBase)
  refine ⟨start, _, 8, good, yes, other,
    .next (.next .initial (moved _ rfl)) (daemonFleetDecisionIgnoresGit good other),
    .next .initial (moved _ rfl), ?_⟩
  intro t blocked
  cases blocked with
  | fleet _ _ _ permits _ _ _ | admission _ _ _ permits _ _ _ | parent _ _ _ permits _ _ =>
    exact permits.elim (by decide) (fun mismatch => Nat.noConfusion (congrArg OpaqueMerge.BaseRevision.id mismatch))

def attachRequest (fleet : TimedFleet.State) (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State)
    (cursor : RequestTransport.Cursor) : State :=
  { inRunner merge mode fleet with request := some cursor }

theorem requestRetryUsesUnansweredSameId {before after : State} {id : Nat} {p : Part}
    (move : Step {} before p (.request (.retry id)) after) :
    ∃ cursor, before.request = some cursor ∧ cursor.retryValid id := by
  cases move
  exact ⟨_, by assumption, RequestTransport.originalRetryUsesUnansweredSameId (by assumption)⟩

theorem requestControl (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    let badRules : Rules := { request := .removesRetryContract }
    let ready := attachRequest RequestTransport.accepted merge mode
    let refused := attachRequest RequestTransport.refused merge mode
    let pending := RequestTransport.pending
    let lost := RequestTransport.lost
    let refusedSeen := RequestTransport.seen .preconditionFailed
    (Path {} (ready pending) (ready (RequestTransport.seen .committed)) ∧
      Path badRules (ready pending) (ready lost) ∧
      Step badRules (ready lost) .daemon (.request (.retry 6)) (ready RequestTransport.retried) ∧
        ¬ lost.retryValid 6) ∧
    (Path {} (refused pending) (refused refusedSeen) ∧
      Path badRules (refused pending) (refused refusedSeen) ∧
      Step badRules (refused refusedSeen) .daemon (.request (.retry 5)) (refused refusedSeen) ∧
      ¬ refusedSeen.retryValid 5) := by
  obtain ⟨publish, lose, retry, republish, receive, badPublish, badLose, badRetry, wrongId⟩ :=
    RequestTransport.lostAnswerRetriesSameId
  obtain ⟨refuse, refused, badRefuse, badRefused, replay, invalid⟩ := RequestTransport.refusalIsNotReplayed
  refine ⟨⟨?_, .next (.next .initial (.request _ rfl badPublish)) (.request _ rfl badLose),
    .request _ rfl badRetry, wrongId⟩, ⟨.next (.next .initial (.request _ rfl refuse)) (.request _ rfl refused),
    .next (.next .initial (.request _ rfl badRefuse)) (.request _ rfl badRefused), .request _ rfl replay, invalid⟩⟩
  exact .next (.next (.next (.next (.next .initial (.request _ rfl publish)) (.request _ rfl lose))
    (.request _ rfl retry)) (.request _ rfl republish)) (.request _ rfl receive)

/-- Independent replay transfers the same retained work reply back onto the
wire. The cursor is still timed out until the ordinary receive step. -/
theorem retainedWorkReplyReplays (merge : OpaqueMerge.State) (mode : OpaqueModeDrain.State) :
    let ready := attachRequest RequestTransport.accepted merge mode
    Step {} (ready (RequestTransport.onWire .committed)) .daemon (.request (.lose 5))
      (ready RequestTransport.lost) ∧
    Step {} (ready RequestTransport.lost) .dispatch (.request (.replay 5 .committed))
      (ready RequestTransport.replayed) ∧
    Step {} (ready RequestTransport.replayed) .daemon (.request (.receive 5))
      (ready (RequestTransport.seen .committed)) := by
  obtain ⟨lose, replay, receive⟩ := RequestTransport.lostAnswerReplaysRetained
  exact ⟨.request _ rfl lose, .request _ rfl replay, .request _ rfl receive⟩

#print axioms retainedWorkReplyReplays

end Engine.V7.RuleRunner
