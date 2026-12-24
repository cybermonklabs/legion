import Engine.NativeUrgency

/-! Statement targets for the approved stepless design, scoped by INFRA-3570 v168.
Every observation is taken at an index of `RuleRunner.Run`; no fairness or
reachability is inherited from a projection. See `../CONTRACTS.md`. -/
namespace Engine.V7.Contracts

open Engine.V6
open TimedFleet
open RuleRunner (RequestRef SenderAction ReplyPayload DurableReply RequestRecorded
  SenderOwner SenderState SenderStep)
abbrev Rules := RuleRunner.Rules
abbrev Original : Rules := {}

@[reducible] def timed (s : RuleRunner.State) := s.fleet
@[reducible] def fleet (s : RuleRunner.State) := s.fleet.fleet
@[reducible] def world (s : RuleRunner.State) := s.fleet.fleet.engine.world

def ComposedStep (rules : Rules) (before : RuleRunner.State) (sender : SenderState)
    (owner : Part) (event : RuleRunner.Event) (senderEvent : Option SenderAction)
    (after : RuleRunner.State) (senderAfter : SenderState) : Prop :=
  match senderEvent with
  | none => RuleRunner.Step rules before owner event after ∧ senderAfter = sender ∧
      RuleRunner.NativeUrgency.permits rules before event
  | some action => event = .sender action ∧
      RuleRunner.SenderMove before sender owner action after senderAfter ∧
      RuleRunner.NativeUrgency.permits rules before event

/-- Run the same composed step before and after the selected fault. -/
structure Runner (rules : Rules) where
  state : Nat → RuleRunner.State
  owner : Nat → Part
  event : Nat → RuleRunner.Event
  sender : Nat → SenderState
  senderEvent : Nat → Option SenderAction
  originalUntil : Nat := 0
  valid : ∀ n, ComposedStep (if n < originalUntil then Original else rules) (state n) (sender n)
    (owner n) (event n) (senderEvent n) (state (n + 1)) (sender (n + 1))

def Runner.policy {rules : Rules} (r : Runner rules) (n : Nat) : Rules :=
  if n < r.originalUntil then Original else rules

def Runner.limits {rules : Rules} (r : Runner rules) : NativeTiming.Limits :=
  (r.state 0).native.limits.getD {}

theorem Runner.configurationIsImmutable {rules : Rules} (r : Runner rules) (n : Nat) :
    (r.state n).native.limits = (r.state 0).native.limits := by
  induction n with
  | zero => rfl
  | succ n prior =>
    have step := r.valid n
    cases tag : r.senderEvent n with
    | none =>
      rw [tag] at step
      exact (RuleRunner.Step.keepsLimits step.1).trans prior
    | some action =>
      rw [tag] at step
      exact (congrArg (fun s : RuleRunner.State => s.native.limits) step.2.1.1).trans prior

theorem Runner.senderLabelAt {rules : Rules} (r : Runner rules) (n : Nat) (action : SenderAction) :
    r.senderEvent n = some action ↔ r.event n = .sender action := by
  have step := r.valid n
  constructor
  · intro tagged
    rw [tagged] at step
    exact step.1
  · intro tagged
    cases selected : r.senderEvent n with
    | none =>
      rw [selected, tagged] at step
      exact (RuleRunner.Step.notSender step.1).elim
    | some actual =>
      rw [selected] at step
      exact congrArg some (RuleRunner.Event.sender.inj (step.1.symm.trans tagged))

theorem Runner.senderMoveAt {rules : Rules} (r : Runner rules) (n : Nat) (action : SenderAction) :
    r.senderEvent n = some action ↔ r.event n = .sender action ∧
      RuleRunner.SenderMove (r.state n) (r.sender n) (r.owner n) action
        (r.state (n + 1)) (r.sender (n + 1)) := by
  constructor
  · intro tagged
    have step := r.valid n
    rw [tagged] at step
    exact ⟨step.1, step.2.1⟩
  · exact fun h => (r.senderLabelAt n action).mpr h.1

theorem Runner.priorityAt {rules : Rules} (r : Runner rules) (n : Nat) :
    RuleRunner.NativeUrgency.permits (r.policy n) (r.state n) (r.event n) := by
  have step := r.valid n
  cases tag : r.senderEvent n <;> rw [tag] at step <;> exact step.2.2

theorem Runner.originalHandlesBuffered (r : Runner Original) (n : Nat)
    {buffered : RuleRunner.Ingress} {limits : NativeTiming.Limits}
    (configured : (r.state n).native.limits = some limits)
    (waiting : (r.state n).native.pendingInput = some buffered) :
    RuleRunner.NativeUrgency.handles buffered (r.event n) := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  have priority := r.priorityAt n
  rw [policy] at priority
  exact (RuleRunner.NativeUrgency.originalSelectsBuffered configured waiting).mp priority

theorem Runner.senderStepIgnoresGit {rules : Rules} (r : Runner rules) (n : Nat)
    {action : SenderAction} (taken : r.senderEvent n = some action) (other : OpaqueMerge.State) :
    ComposedStep (r.policy n) { r.state n with merge := other } (r.sender n) (r.owner n)
      (r.event n) (r.senderEvent n) { r.state (n + 1) with merge := other } (r.sender (n + 1)) := by
  obtain ⟨tagged, frame, move⟩ := (r.senderMoveAt n action).mp taken
  rw [taken]
  exact ⟨tagged, ⟨congrArg (fun state : RuleRunner.State => { state with merge := other }) frame,
    move.withMerge other⟩, r.priorityAt n⟩

private theorem readRequestMove {rules : Rules} {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step rules s p (.request event) t) :
    ∃ before after, s.request = some before ∧ t.request = some after ∧
      RequestTransport.Step rules.request s.fleet before p event after := by
  cases move
  exact ⟨_, _, by assumption, rfl, by assumption⟩

theorem Runner.requestMoveAt {rules : Rules} (r : Runner rules) (n : Nat) {event : RequestTransport.Event}
    (taken : r.event n = .request event) :
    ∃ before after, (r.state n).request = some before ∧ (r.state (n + 1)).request = some after ∧
      RequestTransport.Step (r.policy n).request (r.state n).fleet before (r.owner n) event after := by
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag, taken] at step
    exact readRequestMove step.1
  | some action =>
    have impossible := ((r.senderLabelAt n action).mp tag).symm.trans taken
    cases impossible

private theorem readSilenceMove {variant : RequestTransport.Variant} {fleet p id before after}
    (move : RequestTransport.Step variant fleet before p (.silence id) after) :
    p = .daemon ∧ before.id = id ∧ before.wire = none ∧ before.receipt = none ∧
      before.timedOut = false ∧ after = { before with timedOut := true } := by
  cases move
  exact ⟨rfl, rfl, by assumption, by assumption, by assumption, rfl⟩

theorem Runner.workSilenceExpires {rules : Rules} (r : Runner rules) (n id : Nat)
    (taken : r.event n = .request (.silence id)) :
    r.owner n = .daemon ∧ ∃ before after, (r.state n).request = some before ∧
      (r.state (n + 1)).request = some after ∧ before.id = id ∧ before.wire = none ∧
      before.receipt = none ∧ before.timedOut = false ∧ after = { before with timedOut := true } := by
  obtain ⟨before, after, found, next, step⟩ := r.requestMoveAt n taken
  obtain ⟨owner, effects⟩ := readSilenceMove step
  exact ⟨owner, before, after, found, next, effects⟩

-- Mode, transport and replay may be attached at boot, but cannot seed work.
def Boots {rules : Rules} (r : Runner rules) : Prop :=
  let s := r.state 0
  (∃ capacity startLimit backoffCap,
    s.fleet = { fleet := { engine := { world := {}, capacity } }, startLimit, backoffCap }) ∧
  (∃ mode, s.mode = OpaqueModeDrain.initial mode) ∧
  (∀ c, s.gap = some c → c = (GapControls.initial s.fleet).cursor) ∧
  (∀ c, s.request = some c → c = { id := c.id }) ∧ r.sender 0 = {} ∧
  s.native = { limits := s.native.limits }

-- Recognize both routings of a timed input; neither is a projected run.
def timedEvent : RuleRunner.Event → Option TimedFleet.Event
  | .duties e => e.timedEvent
  | .dutyInput (.parent id) attempt => some (.parentDelivered id attempt)
  | event => event.capturedFleet

def Seen {rules : Rules} (r : Runner rules) (n : Nat) (e : TimedFleet.Event) : Prop :=
  timedEvent (r.event n) = some e

def Services {rules : Rules} (r : Runner rules) (p : Part) (selects : RuleRunner.Event → Prop) : Prop :=
  ∀ n, (∀ k ≥ n, ∃ m ≥ k, ∃ e t, selects e ∧ RuleRunner.Step (r.policy m) (r.state m) p e t ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e) →
    ∃ m ≥ n, r.owner m = p ∧ selects (r.event m)

def DaemonHandler : TimedFleet.Event → Prop
  | .worker .. | .send _ | .timeout _ | .retire _
  | .base (.admission (.reserve _)) | .base (.admission (.release _))
  | .base (.engine (.enqueue _))
  | .base (.engine (.engine (.wakePersonWait _))) | .base (.engine (.engine (.nudgeArchitect _)))
  | .finishRelease _ => True
  | _ => False

def DispatchHandler : TimedFleet.Event → Prop
  | .base (.admission (.reply _)) | .base (.work (.answer _)) | .base (.terminal (.answer _))
  | .base (.engine (.commit _)) | .base (.engine (.refuseStaleDuty _)) | .base (.engine (.rearmDuty _))
  | .base (.engine (.commitParentChoice _)) | .base (.engine (.commitParentEffect _))
  | .base (.engine (.cancelParentChoice _)) | .base (.engine (.stopForChild _)) => True
  | _ => False

def SenderService {rules : Rules} (r : Runner rules) (p : Part) (action : SenderAction) : Prop :=
  ∀ n, (∀ k ≥ n, ∃ m ≥ k, ∃ next, SenderStep (r.state m) (r.sender m) p action next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.sender action)) →
    ∃ m ≥ n, r.owner m = p ∧ r.senderEvent m = some action

def ActiveDeliveryReader (s : RuleRunner.State) (key : EscalationKey) (attempt : SessionId) : Prop :=
  s.native.limits = none ∨ s.nativeActiveReader key attempt

/-- Only a lawful offered delivery counts as an opportunity. A raw ingress
that can only be ignored does not enable service. -/
def DutyDeliveryEnabled {rules : Rules} (r : Runner rules) (n : Nat)
    (duty : NativeDuties.Duty) (attempt : SessionId) : Prop :=
  let s := r.state n
  (∃ next fleet finalization,
    NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery duty attempt)
      next fleet finalization ∧ s.keepsMode fleet ∧
      (∀ key, next.reads (duty, attempt) = some key → ActiveDeliveryReader s key attempt)) ∧
    RuleRunner.NativeUrgency.permits (r.policy n) s (.dutyInput duty attempt)

def DutyService {rules : Rules} (r : Runner rules) (duty : NativeDuties.Duty) (attempt : SessionId) : Prop :=
  ∀ n, (∀ k ≥ n, ∃ m ≥ k, DutyDeliveryEnabled r m duty attempt) →
    ∃ m ≥ n, r.owner m = .daemon ∧ r.event m = .dutyInput duty attempt ∧
      DutyDeliveryEnabled r m duty attempt

def DaemonService {rules : Rules} (r : Runner rules) : Prop :=
  (∀ e, DaemonHandler e → Services r .daemon fun input => timedEvent input = some e) ∧
  (∀ key, Services r .daemon fun input => ∃ id, timedEvent input = some (.start key id)) ∧
  (∀ id, Services r .daemon (· = .gap (.endObsolete id))) ∧
  (∀ id, Services r .daemon (· = .request (.retry id))) ∧
  (∀ req, SenderService r (SenderOwner req) (.retry req)) ∧
  (∀ id, Services r .daemon (· = .queueExpired id)) ∧
  (∀ attempt since, Services r .daemon (· = .workerClock (.due attempt since))) ∧
  (∀ attempt, Services r .daemon (· = .workerClock (.exhaust attempt))) ∧
  (∀ owed attempt, Services r .daemon (· = .replaceSilent owed attempt)) ∧
  (∀ id attempt, DutyService r (.work id) attempt) ∧
  (∀ id attempt, DutyService r (.refusal id) attempt) ∧
  (∀ duty, Services r .daemon fun input => ∃ id, timedEvent input = some (.base (.work (.enqueue id duty)))) ∧
  (∀ key attempt, DutyService r (.parent key) attempt) ∧
  (∀ issue attempt, Services r .daemon (· = .drain (.cancelStart issue attempt))) ∧
  (∀ attempt, Services r .daemon (· = .retireOlder attempt)) ∧
  (∀ attempt, Services r .daemon (· = .recoverReady attempt)) ∧
  (∀ attempt, Services r .daemon (· = .retireReady attempt)) ∧
  ∀ attempt owed, Services r .daemon (· = .applyCarriedWorkerNudge attempt owed)

/-- Dispatch may finish or abort. Service selects the owning issue and its
active drain epoch, not a preferred conclusion or an assumed successful CAS. -/
def DrainConclusionService {rules : Rules} (r : Runner rules) : Prop :=
  ∀ issue epoch, Services r .dispatch fun event =>
    (∃ target, event = .drain (.finishSwitch issue epoch target)) ∨
    event = .drain (.abortSwitch issue epoch) ∨
    ((r.state 0).modeIssue = some issue ∧
      ((∃ target, event = .mode (.finishSwitch epoch target)) ∨ event = .mode (.abortSwitch epoch)))

def ServicesAt {rules : Rules} (r : Runner rules) (p : Part)
    (selects : RuleRunner.State → RuleRunner.Event → Prop) : Prop :=
  ∀ n, (∀ k ≥ n, ∃ m ≥ k, ∃ e t, selects (r.state m) e ∧
      RuleRunner.Step (r.policy m) (r.state m) p e t ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e) →
    ∃ m ≥ n, r.owner m = p ∧ selects (r.state m) (r.event m)

def NativeDispositionSelects (issue epoch : Nat) (address : NativeDrain.Addr) (source : OpaqueModeDrain.Effect)
    (s : RuleRunner.State) (event : RuleRunner.Event) : Prop :=
  let ledger := s.native.drain.ledger s.fleet issue
  (∃ old target, ledger.phase = .draining old target) ∧ ledger.epoch = epoch ∧
  ledger.effects address = some source ∧ ledger.dispositions address = none ∧
  (event = .drain (.cancel issue address) ∨ event = .drain (.complete issue address) ∨
    ∃ id, event = .drain (.transfer issue address id))

def AttachedDispositionSelects (issue epoch : Nat) (source : OpaqueModeDrain.Effect)
    (s : RuleRunner.State) (event : RuleRunner.Event) : Prop :=
  s.modeIssue = some issue ∧ (∃ old target, s.mode.phase = .draining old target) ∧
  s.mode.epoch = epoch ∧ s.mode.effects source.id = some source ∧ s.mode.dispositions source.id = none ∧
  ∃ disposition, event = .mode (.dispose source.id disposition)

def DutyDispositionSelects (issue epoch : Nat) (duty : NativeDuties.Duty)
    (s : RuleRunner.State) (event : RuleRunner.Event) : Prop :=
  ∃ record, event = .dutyDrain issue epoch duty record ∧ s.dutyDrainMayRecord issue epoch duty record

def PreTicketCancellationSelects (issue attempt : Nat) (source : NativeDrain.CommittedWorker)
    (s : RuleRunner.State) (event : RuleRunner.Event) : Prop :=
  ∃ successor, event = .drain (.cancelWorkerReservation issue attempt source successor) ∧
    s.native.drain.workerCancellationEnabled s.fleet issue attempt source successor
/-- Scope each service opportunity to the actual pending row in the active
drain. Selection says which handler runs, not what it writes. -/
def DrainDispositionService {rules : Rules} (r : Runner rules) : Prop :=
  (∀ issue epoch address source, ServicesAt r .dispatch (NativeDispositionSelects issue epoch address source)) ∧
  (∀ issue epoch source, ServicesAt r .dispatch (AttachedDispositionSelects issue epoch source)) ∧
  (∀ issue epoch duty, ServicesAt r .dispatch (DutyDispositionSelects issue epoch duty)) ∧
  ∀ issue attempt source, ServicesAt r .dispatch (PreTicketCancellationSelects issue attempt source)

def DecisionRejectionSelects (obligation : Nat) (decision : AuthoredDecision)
    (s : RuleRunner.State) (event : RuleRunner.Event) : Prop :=
  (fleet s).work.mayRejectDecision obligation decision ∧
    ∃ transport, timedEvent event = some (.base (.work (.rejectDecision obligation transport)))


def DispatchService {rules : Rules} (r : Runner rules) : Prop :=
  (∀ e, DispatchHandler e → Services r .dispatch fun input => timedEvent input = some e) ∧
  (∀ id, Services r .dispatch (fun e => timedEvent e = some (.base (.engine (.engine (.commitAsk id)))))) ∧
  (∀ attempt sequence, Services r .dispatch (fun e => ∃ owed, e = .duties (.session attempt sequence owed))) ∧
  (∀ attempt since, Services r .dispatch (fun e => ∃ owed, e = .workerDueSource (.commit attempt since owed))) ∧
  (∀ key outcome, Services r .dispatch (fun e => ∃ owed, e = .duties (.finalized key outcome owed))) ∧
  (∀ key outcome, Services r .dispatch (· = .finalization (.publish key outcome))) ∧
  (∀ issue, Services r .dispatch (· = .drain (.boot issue))) ∧
  (∀ issue, (r.state 0).modeIssue = some issue → Services r .dispatch (· = .mode .boot)) ∧
  (∀ key, Services r .dispatch fun e => ∃ owed, e = .openChoice key owed) ∧
  (∀ issue attempt, Services r .dispatch (· = .drain (.authorizeStartCancellation issue attempt))) ∧
  DrainConclusionService r ∧ DrainDispositionService r ∧
  ∀ obligation decision, ServicesAt r .dispatch (DecisionRejectionSelects obligation decision)

def EnvoyService {rules : Rules} (r : Runner rules) : Prop :=
  (∀ id, Services r .daemon (· = .request (.receive id))) ∧
  (∀ id, Services r .dispatch (· = .request (.publish id))) ∧
  (Services r .daemon fun input => ∃ mark, input = .gap (.reconnect mark)) ∧
  (∀ req, SenderService r .dispatch (.offer req) ∧
    SenderService r (SenderOwner req) (.arrive req) ∧ SenderService r (SenderOwner req) (.receive req))

def ClockRuns {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n deadline, ∃ m ≥ n, deadline ≤ (timed (r.state m)).now

-- These are boundary records absent from the pinned runner. They label its
-- inputs and effects, not an alternative transition relation. A proof must
-- build this observation from the owning input or commit, not postulate it.
inductive DutyId where
  | work (id : Nat) | parent (id : ParentDutyKey) | refusal (id : RefusalAddress)
  deriving DecidableEq

inductive TrainResult where
  | landedProtected | landedOutsideProtected | rejected
  deriving DecidableEq

inductive SourceId where
  | report (id : Nat) | answer (ask : Nat) | check (subject : CheckSubject)
  | finalized (pr revision : Nat) (result : TrainResult) | session (attempt : SessionId) (sequence : Nat)
  deriving DecidableEq

inductive ActionId where
  | worker (request : V3.RequestKey) | terminal (request : Nat)
  | ask (request : Nat) | cancel (request : Nat)
  deriving DecidableEq

def TrainResult.native : TrainResult → NativeFinalization.Result
  | .landedProtected => .landedProtected
  | .landedOutsideProtected => .landedOutsideProtected
  | .rejected => .rejected

def TrainResult.ofNative : NativeFinalization.Result → TrainResult
  | .landedProtected => .landedProtected
  | .landedOutsideProtected => .landedOutsideProtected
  | .rejected => .rejected

def DutyId.native : DutyId → NativeDuties.Duty
  | .work id => .work id
  | .refusal id => .refusal id
  | .parent id => .parent id

def ActionId.native : ActionId → NativeDuties.Action
  | .worker k => .worker k
  | .terminal id => .terminal id
  | .ask id => .ask id
  | .cancel id => .cancel id

def SourceId.ofNative : NativeDuties.Source → SourceId
  | .answer id => .answer id
  | .check subject => .check subject
  | .finalized key result => .finalized key.pr key.revision (TrainResult.ofNative result)
  | .session attempt sequence => .session attempt sequence

abbrev RetentionRecord := NativeTiming.RetentionRecord

structure IssueModeLedger where
  phase : OpaqueModeDrain.Phase
  epoch : Nat
  effects : Table (OpaqueModeDrain.Kind × Nat) OpaqueModeDrain.Effect
  receipts : Table (OpaqueModeDrain.Kind × Nat) Nat
  nativeDispositions : Table (OpaqueModeDrain.Kind × Nat) OpaqueModeDrain.Disposition
  dispositions : Table Nat OpaqueModeDrain.Disposition
  landed : Table Nat Unit
  process : OpaqueModeDrain.Process

abbrev VerdictSource := RuleRunner.VerdictSource

structure Boundary where
  blockers : Nat → IssueId → Option (Nat × Bool)
  verdictSource : Nat → IssueId → Option VerdictSource
  creationOrder : IssueId → Nat
  runtimeReady : Nat → SessionId → Prop
  deliveryReceipts : Nat → DutyId → SessionId → Prop
  sourceCommit : Nat → Option (SourceId × EscalationKey × Nat)
  failureSequence : Nat → SessionId → Option Nat
  actionOf : IssueId → Nat → ActionId → Prop
  actionIntent : Nat → IssueId → ActionId → Prop
  actionReceipt : Nat → IssueId → ActionId → Prop
  queueExpired : Nat → SessionId → Prop
  cancelledStart : Nat → SessionId → Prop
  attemptMode : SessionId → Nat
  admissionLimit : IssueId → Nat
  failureLimit : IssueId → Nat
  replaceLimit : IssueId → Nat
  stopLimit : IssueId → Nat
  stopFeedBound : IssueId → Nat
  stopFeedInput : Nat → StopReceipt → Prop
  workerLimit : IssueId → Nat
  workerActivity : Nat → SessionId → Prop
  keepRunning : Nat → SessionId → Prop
  workerBudget : IssueId → Nat
  workerSpent : Nat → SessionId → Nat
  workerExhausted : Nat → SessionId → Prop
  retained : Nat → Nat → Option RetentionRecord
  choiceAction : Nat → EscalationKey → Prop
  stillWorking : Nat → SessionId → Prop
  personAnswer : Nat → Nat → Nat → Prop
  askEscalated : Nat → Nat → Prop
  awaitingChoice : Nat → EscalationKey → Prop
  trainApproved : Nat → IssueId → Nat → Nat → Prop
  deliveryRevision : Nat → IssueId → Nat → Option Nat
  finalizedRecorded : Nat → IssueId → Nat → Nat → TrainResult → Prop
  finalizedPublished : Nat → IssueId → Nat → Nat → TrainResult → Prop
  implementationTask : IssueId → Nat → Nat → Nat → Prop
  taskImplementer : IssueId → Nat → Nat → Nat → Nat → Prop
  taskPass : Nat → IssueId → Nat → Nat → Nat → Nat → Prop
  drainTransfer : Nat → IssueId → (OpaqueModeDrain.Kind × Nat) → Nat → Prop
  modeLedger : Nat → IssueId → IssueModeLedger
  effectAt : Nat → IssueId → OpaqueModeDrain.Effect → Prop
  trainOutcome : Nat → IssueId → Nat → Nat → Option TrainResult
  lostReply : Nat → RequestRef → Prop
  retrySent : Nat → RequestRef → Prop
  replySilence : Nat → RequestRef → Prop
  senderReceipt : Nat → RequestRef → Option ReplyPayload

/-- An admitted architect is owed only if no current attempt is doing or
    starting its job. A running row does not create another start debt. -/
def ArchitectOwed (s : RuleRunner.State) (key : EscalationKey) : Prop :=
  (fleet s).admission.wanted key ∧ ¬ LiveOrReplacing (world s) key ∧
    RuleRunner.nativeDeciderOwns s.native.drain s.fleet key

def OfferedStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (key : EscalationKey) : Prop :=
  ArchitectOwed (r.state n) key ∧ (fleet (r.state n)).startsOpen ∧
    ((fleet (r.state n)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state n)).now ∧
    ∃ x, (world (r.state n)).dispatch.issues key.issue = some x ∧ x.stepless = true ∧
      (∀ id a, (world (r.state n)).daemon.attempts id = some a → a.key = key →
        a.phase ≠ .ended → b.attemptMode id = x.modeEpoch → a.role ≠ .architect)

def WorkerOwed (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : Prop :=
  (timed s).current key ∧ (fleet s).hasAdmittedSlot key ∧
    (world s).daemon.attempts id = none ∧
    RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∧
    RuleRunner.currentWorkerAuthorization s.native.drain s.fleet key id

def StartWritten {rules : Rules} (r : Runner rules) (n : Nat) (id : SessionId) (ticket : StartClock) : Prop :=
  (timed (r.state n)).starts id = none ∧ (timed (r.state (n + 1))).starts id = some ticket ∧
    (world (r.state (n + 1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩

def SubmittedStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (id : SessionId)
    (ticket : StartClock) : Prop :=
  StartWritten r n id ticket ∧
  (ticket.role = .architect ∧ OfferedStart r b n ticket.key ∨
   ticket.role = .worker ∧ (fleet (r.state n)).hasAdmittedSlot ticket.key ∧
     RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) ticket.key ∧
     RuleRunner.currentWorkerAuthorization (r.state n).native.drain (timed (r.state n)) ticket.key id)

def StartNoLongerOwed {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (id : SessionId) (key : EscalationKey) : Prop :=
  ¬ (timed (r.state n)).current key ∨
    (∃ x, (world (r.state n)).dispatch.issues key.issue = some x ∧ x.modeEpoch ≠ b.attemptMode id) ∨
    b.cancelledStart n id

def StartSent {rules : Rules} (r : Runner rules) (n : Nat) (id : SessionId) (key : EscalationKey) : Prop :=
  Seen r n (.send id) ∧ (timed (r.state (n + 1))).sent id = some () ∧
    (world (r.state (n + 1))).daemon.runtimeOutbox id = some key

def StartDisposition {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (id : SessionId) (ticket : StartClock) : Prop :=
  StartSent r n id ticket.key ∨
  (StartNoLongerOwed r b n id ticket.key ∧
    (timed (r.state (n + 1))).results id = some (.obsolete (timed (r.state n)).now)) ∨
  ((fleet (r.state n)).startsOpen ∧ (timed (r.state n)).sent id = none ∧ ticket.dueAt ≤ (timed (r.state n)).now ∧
    b.queueExpired n id ∧ (fleet (r.state (n + 1))).engine.failures id ≠ some .firstTurnTimedOut ∧
    (world (r.state (n + 1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩)

def StartSettled {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (id : SessionId) (ticket : StartClock) : Prop :=
  let s := r.state (n + 1)
  (Seen r n (.connected id) ∧ (timed (r.state n)).sent id = some () ∧
    (timed (r.state n)).results id = none ∧
    (world s).daemon.attempts id = some ⟨ticket.key, ticket.role, .running⟩) ∨
  (StartDisposition r b n id ticket ∧ ¬ StartSent r n id ticket.key) ∨
  ((fleet (r.state n)).engine.failures id = none ∧
    (world s).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ ∧
    ((Seen r n (.timeout id) ∧ (timed (r.state n)).sent id = some () ∧
       (fleet s).engine.failures id = some .firstTurnTimedOut) ∨
     (Seen r n (.runtimeRefused id) ∧ (timed (r.state n)).sent id = some () ∧
       (fleet s).engine.failures id = some .runtimeRefused)))

def IssueReplaced {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  ∃ x, (world (r.state n)).dispatch.issues key.issue = some x ∧ (x.closed = some key ∨
    (∃ stop, x.stopped = some stop ∧ stop.stopped = key) ∨ key ≠ x.key key.issue)

def PendingStart (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) : Prop :=
  (timed s).starts id = some ticket ∧ (timed s).sent id = none ∧ (timed s).results id = none ∧
    (world s).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩

def PausedFrom {rules : Rules} (r : Runner rules) (n : Nat) (kept : RuleRunner.State → Prop) : Prop :=
  ∃ episode, ∀ k ≥ n, (fleet (r.state k)).release = .active episode ∧
    (∃ owner, (timed (r.state k)).releaseActor = some owner) ∧ kept (r.state k)

inductive OwedLaunch where
  | architect (key : EscalationKey)
  | worker (key : EscalationKey) (attempt : SessionId)
  | send (attempt : SessionId) (ticket : StartClock)

def OwedLaunch.key : OwedLaunch → EscalationKey
  | .architect key | .worker key _ => key
  | .send _ ticket => ticket.key

def LaunchRunnable {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) : OwedLaunch → Prop
  | .architect key => OfferedStart r b n key ∧ ¬ (world (r.state n)).openPersonWait key
  | .worker key id => WorkerOwed (r.state n) key id ∧ (fleet (r.state n)).startsOpen
  | .send id ticket => PendingStart (r.state n) id ticket ∧ (fleet (r.state n)).startsOpen ∧
      ¬ StartNoLongerOwed r b n id ticket.key

/-- Reconnect and boot must overlap while this exact launch remains owed and
otherwise runnable. The premise commits no handler, intent, send or receipt. -/
def JointLaunchAvailability {rules : Rules} (r : Runner rules) (b : Boundary) (launch : OwedLaunch) : Prop :=
  ∀ n, (∀ k ≥ n, ∃ m ≥ k, LaunchRunnable r b m launch) →
    ∀ k ≥ n, ∃ m ≥ k, LaunchRunnable r b m launch ∧
      (∀ cursor, (r.state m).gap = some cursor → cursor.connected = true) ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) launch.key.issue).process ≠ .crashed

def ReleaseGap {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n episode id ticket, (fleet (r.state n)).release = .active episode → PendingStart (r.state n) id ticket →
    ¬ StartNoLongerOwed r b n id ticket.key →
    PendingStart (r.state (n + 1)) id ticket ∨
      (StartNoLongerOwed r b (n + 1) id ticket.key ∧
        (timed (r.state (n + 1))).results id = some (.obsolete (timed (r.state n)).now))) ∧
  ∀ n episode, Seen r n (.finishRelease episode) → (fleet (r.state (n + 1))).release = .ready episode →
    let s := r.state (n + 1)
    let inGap := fun m => n < m ∧ ∀ k, n < k → k ≤ m → (fleet (r.state k)).release = .ready episode
    let noLongerOwed := fun m key => IssueReplaced r m key ∨
      ∃ x y, (world s).dispatch.issues key.issue = some x ∧
        (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch
    let eligibleAt := fun due m => due ≤ (timed (r.state m)).now ∧ (fleet (r.state m)).startsOpen
    let clears := fun m key => noLongerOwed m key ∨ (world (r.state m)).openPersonWait key
    let starts := fun begin m key => ∃ before id ticket, begin ≤ before ∧ before < m ∧
      ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r b before id ticket ∧ StartSent r m id key
    (∀ key, ArchitectOwed s key →
      let due := ((fleet s).engine.retries key |>.getD {}).nextAt
      (due ≤ (timed s).now → JointLaunchAvailability r b (.architect key) →
        (∀ id ticket, ticket.key = key → ticket.role = .architect → JointLaunchAvailability r b (.send id ticket)) →
        ∃ m, inGap m ∧ (clears m key ∨ starts (n + 1) m key)) ∧
      ((timed s).now < due →
        (∃ m ≥ n + 1, clears m key ∧ ∀ k, n < k → k < m → ¬ eligibleAt due k) ∨
        ∃ begin ≥ n + 1, ∃ nextEpisode, eligibleAt due begin ∧
          (∀ k, n < k → k < begin → ¬ eligibleAt due k) ∧
          let within := fun m => ∀ k, begin ≤ k → k ≤ m → (fleet (r.state k)).release = .ready nextEpisode
          (JointLaunchAvailability r b (.architect key) →
            (∃ m ≥ begin, within m ∧ clears m key) ∨
            ∃ before ≥ begin, ∃ id ticket, within before ∧ ticket.key = key ∧ ticket.role = .architect ∧
              SubmittedStart r b before id ticket ∧
              (JointLaunchAvailability r b (.send id ticket) →
                ∃ m > before, within m ∧ (clears m key ∨ StartSent r m id key))))) ∧
    (∀ key id, WorkerOwed s key id → JointLaunchAvailability r b (.worker key id) →
      (∃ m, inGap m ∧ (noLongerOwed m key ∨ b.cancelledStart m id)) ∨
      ∃ before ticket, inGap before ∧ ticket.key = key ∧ ticket.role = .worker ∧
        SubmittedStart r b before id ticket ∧
        (JointLaunchAvailability r b (.send id ticket) → ∃ m, before < m ∧ inGap m ∧
          (noLongerOwed m key ∨ b.cancelledStart m id ∨ StartSent r m id key))) ∧
    (∀ id ticket, PendingStart s id ticket → ¬ StartNoLongerOwed r b (n + 1) id ticket.key →
      JointLaunchAvailability r b (.send id ticket) →
      (∃ m, inGap m ∧ StartSent r m id ticket.key) ∨
      ∃ k, inGap k ∧ PendingStart (r.state k) id ticket ∧
        ((¬ StartNoLongerOwed r b k id ticket.key ∧
          (¬ (timed (r.state (k + 1))).current ticket.key ∨
            ∃ x, (world (r.state (k + 1))).dispatch.issues ticket.key.issue = some x ∧
              x.modeEpoch ≠ b.attemptMode id)) ∨
          r.event k = .drain (.cancelStart ticket.key.issue id)) ∧
        ∃ m ≥ k, PendingStart (r.state m) id ticket ∧
          (timed (r.state (m + 1))).results id = some (.obsolete (timed (r.state m)).now))

def StartProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n key, OfferedStart r b n key → JointLaunchAvailability r b (.architect key) → ∃ m ≥ n,
    (∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r b m id ticket) ∨
    IssueReplaced r m key ∨ (world (r.state m)).openPersonWait key ∨ PausedFrom r m (ArchitectOwed · key) ∨
    (∃ x y, (world (r.state n)).dispatch.issues key.issue = some x ∧
       (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch)) ∧
  (∀ n key id, WorkerOwed (r.state n) key id → (fleet (r.state n)).startsOpen →
    JointLaunchAvailability r b (.worker key id) →
    ∃ m ≥ n, (∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r b m id ticket) ∨
      IssueReplaced r m key ∨ b.cancelledStart m id ∨ PausedFrom r m (WorkerOwed · key id) ∨
      (∃ x y, (world (r.state n)).dispatch.issues key.issue = some x ∧
        (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch)) ∧
  (∀ n id ticket, SubmittedStart r b n id ticket → JointLaunchAvailability r b (.send id ticket) →
    ((∃ m > n, StartDisposition r b m id ticket) ∨ ∃ m > n, PausedFrom r m (PendingStart · id ticket)) ∧
    ((∃ m > n, StartSettled r b m id ticket) ∨ ∃ m > n, PausedFrom r m (PendingStart · id ticket))) ∧
  (∀ n id ticket, StartWritten r n id ticket → SubmittedStart r b n id ticket) ∧
  (∀ n id key, (fleet (r.state n)).engine.failures id = none →
    (∃ cause, (fleet (r.state (n + 1))).engine.failures id = some cause) →
    (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .pending⟩ →
    ((fleet (r.state (n + 1))).admission.wanted key →
      (RuleRunner.nativeDeciderOwns (r.state (n + 1)).native.drain (timed (r.state (n + 1))) key →
        ArchitectOwed (r.state (n + 1)) key) ∧ key ∉ (world (r.state (n + 1))).daemon.exhausted ∧
      ∃ retry, (fleet (r.state (n + 1))).engine.retries key = some retry ∧
        retry.nextAt ≤ (timed (r.state n)).now + (timed (r.state n)).backoffCap)) ∧
  (∀ n id ticket, (timed (r.state n)).pending id ticket → (timed (r.state n)).sent id = some () →
    ∃ m ≥ n, StartSettled r b m id ticket)

def DutyOpen (s : RuleRunner.State) (key : EscalationKey) : DutyId → Prop
  | .work id => ∃ d, (world s).dispatch.obligations id = some d ∧ d.key = key ∧
      (world s).dispatch.decided id = none
  | .parent id => id.parent = key ∧ id.current (world s) ∧
      (∃ d, (fleet s).engine.owed id = some d) ∧ (fleet s).engine.decisions id = none ∧
      (fleet s).engine.cancelledChoices id = none
  | .refusal id => ∃ d, (timed s).refusalDuties id = some d ∧ d.key = key ∧
      (timed s).refusalDecisions id = none

/-- Raw exact uptake, which may be a passive read during a fence. -/
def ReadDuty {rules : Rules} (r : Runner rules) (b : Boundary) (m : Nat) (id : DutyId)
    (key : EscalationKey) (attempt : SessionId) : Prop :=
  (world (r.state (m + 1))).currentArchitect key attempt ∧
  (timed (r.state (m + 1))).current key ∧
  (match id with
   | .parent d => (timed (r.state m)).deliveries (d, attempt) = none ∧
       (timed (r.state (m + 1))).deliveries (d, attempt) = some ()
   | _ => b.deliveryReceipts m id attempt)

def AccountableReadDuty {rules : Rules} (r : Runner rules) (b : Boundary) (m : Nat) (duty : DutyId)
    (key : EscalationKey) (attempt : SessionId) : Prop :=
  ReadDuty r b m duty key attempt ∧ ActiveDeliveryReader (r.state m) key attempt

def DutyExecutable (s : RuleRunner.State) (key : EscalationKey) (duty : DutyId) : Prop :=
  DutyOpen s key duty ∧ (timed s).current key ∧ (fleet s).hasAdmittedSlot key ∧
    (¬ (world s).openPersonWait key) ∧
    ((∃ a, (world s).currentArchitect key a) ∨ (fleet s).startsOpen)

def FirstExecutable {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) (duty : DutyId) : Prop :=
  DutyExecutable (r.state n) key duty ∧ ∀ m < n, ¬ DutyExecutable (r.state m) key duty

def DeliveryOutcome {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  (∃ h < n, ∃ attempt, AccountableReadDuty r b h duty key attempt ∧
    (world (r.state n)).currentArchitect key attempt ∧ ActiveDeliveryReader (r.state n) key attempt) ∨
  ∃ m ≥ n, (∃ attempt, DutyOpen (r.state m) key duty ∧ AccountableReadDuty r b m duty key attempt) ∨
    IssueReplaced r m key ∨ ¬ DutyOpen (r.state m) key duty

def CurrentWait (s : RuleRunner.State) (key : EscalationKey) (askId : Nat) : Prop :=
  ∃ ask, (world s).dispatch.personAsks askId = some ask ∧ ask.key = key ∧
    (world s).agents.personAskIntents askId = some ask ∧
    (world s).daemon.personWaits key.issue = some askId ∧
    (world s).agents.personWaitIntents key.issue = some askId ∧ (timed s).current key

/-- The daemon's accepted registration still names the old ask if a newer
intent has been declared but not accepted. -/
def RegisteredWait (s : RuleRunner.State) (key : EscalationKey) (askId : Nat) : Prop :=
  ∃ ask, (world s).dispatch.personAsks askId = some ask ∧ ask.key = key ∧
    (world s).agents.personAskIntents askId = some ask ∧
    (world s).daemon.personWaits key.issue = some askId ∧ (timed s).current key

def DutyClock (s : RuleRunner.State) : DutyId → Option (Nat × Nat)
  | .work id => ((world s).dispatch.obligations id).map fun d => (d.since, d.deadline)
  | .parent id => ((fleet s).engine.owed id).map fun d => (d.owedSince, d.deadline)
  | .refusal id => ((timed s).refusalDuties id).map fun d => (0, d.nextBy)

def IssueDrainPhase (s : RuleRunner.State) (issue : IssueId)
    (owner target : OpaqueModeDrain.Mode) : Prop :=
  (s.native.drain.ledger s.fleet issue).phase = .draining owner target

def IssueFenceEvent {rules : Rules} (r : Runner rules) (issue fence : Nat)
    (target : OpaqueModeDrain.Mode) : Prop :=
  r.event fence = .drain (.fence issue target) ∨
    ((r.state fence).modeIssue = some issue ∧ r.event fence = .mode (.fence target))

def IssueFenceAt {rules : Rules} (r : Runner rules) (issue epoch fence : Nat)
    (owner target : OpaqueModeDrain.Mode) : Prop :=
  let ledger := (r.state fence).native.drain.ledger (r.state fence).fleet issue
  ledger.phase = .active owner ∧ ledger.epoch = epoch ∧ IssueFenceEvent r issue fence target

def DutyFenceAt {rules : Rules} (r : Runner rules) (issue old fence : Nat) : Prop :=
  let s := r.state fence
  let ledger := s.native.drain.ledger s.fleet issue
  ledger.phase = .active .a2 ∧ ledger.epoch = old ∧
  ∃ target, IssueFenceEvent r issue fence target

def DutyDrainAt (s : RuleRunner.State) (issue old : Nat) : Prop :=
  let ledger := s.native.drain.ledger s.fleet issue
  ledger.epoch = old + 1 ∧ ∃ target, IssueDrainPhase s issue .a2 target

def DutyInstallAt {rules : Rules} (r : Runner rules) (issue old m : Nat)
    (owner : OpaqueModeDrain.Mode) (epoch : Nat) : Prop :=
  DutyDrainAt (r.state m) issue old ∧
    ((epoch = old + 1 ∧ (r.event m = .drain (.finishSwitch issue epoch owner) ∨
      ((r.state m).modeIssue = some issue ∧ r.event m = .mode (.finishSwitch epoch owner)))) ∨
     (owner = .a2 ∧ epoch = old + 2 ∧ (r.event m = .drain (.abortSwitch issue (old + 1)) ∨
      ((r.state m).modeIssue = some issue ∧ r.event m = .mode (.abortSwitch (old + 1))))))

def DutyFinalAt {rules : Rules} (r : Runner rules) (m : Nat) (address : NativeDutyDrain.Address)
    (final : NativeDutyDrain.Disposition) : Prop :=
  (r.state m).native.dutyDrain.dispositions address = none ∧
  (r.state (m + 1)).native.dutyDrain.dispositions address = some final

/-- Check the final row at or after the observation cut. A carry proposal
may precede that cut, but only a final disposition settles the old debt. -/
def DutyModeDispositionAt {rules : Rules} (r : Runner rules) (n : Nat)
    (key : EscalationKey) (duty : DutyId) (old fence : Nat) : Prop :=
  DutyFenceAt r key.issue old fence ∧
  ∃ m, fence < m ∧ DutyDrainAt (r.state m) key.issue old ∧ ∃ record,
    r.event m = .dutyDrain key.issue old duty.native record ∧
    record.debt.key = key ∧ DutyClock (r.state n) duty = some (record.debt.since, record.debt.deadline) ∧
    let address : NativeDutyDrain.Address := (key.issue, old, duty.native)
    ((n ≤ m ∧ record.conclusion ≠ .carry ∧ DutyFinalAt r m address record ∧
      (r.state (m + 1)).native.dutyDrain.successors address = none) ∨
     (record.conclusion = .carry ∧
      (r.state m).native.dutyDrain.proposals address = none ∧
      (r.state (m + 1)).native.dutyDrain.proposals address = some record ∧
      ∃ settled > m, n ≤ settled ∧ ∃ final, DutyFinalAt r settled address final ∧
        final.debt.key = key ∧ final.debt.since = record.debt.since ∧ final.debt.deadline = record.debt.deadline ∧
        (∀ stamp, record.debt.nudged = some stamp → final.debt.nudged = some stamp) ∧
        ((final.conclusion ≠ .carry ∧ (r.state (settled + 1)).native.dutyDrain.successors address = none ∧
          (∃ owner epoch, DutyInstallAt r key.issue old settled owner epoch) ∨
          final.conclusion ≠ .carry ∧ DutyDrainAt (r.state settled) key.issue old ∧
            r.event settled = .dutyDrain key.issue old duty.native final ∧
            (r.state (settled + 1)).native.dutyDrain.successors address = none) ∨
         (final.conclusion = .carry ∧ ∃ owner epoch,
          DutyInstallAt r key.issue old settled owner epoch ∧
          (r.state (settled + 1)).native.dutyDrain.successors address = some ⟨final.debt, owner, epoch⟩ ∧
          NativeDutyDrain.source (timed (r.state (settled + 1))) duty.native = some final.debt ∧
          ∃ row, (world (r.state (settled + 1))).dispatch.issues key.issue = some row ∧
            row.key key.issue = key ∧ row.modeEpoch = epoch ∧ NativeDrain.issueMode row = owner))))

def DutyModeDisposition {rules : Rules} (r : Runner rules) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  ∃ old fence, DutyModeDispositionAt r n key duty old fence

/-- The execution grant and the duty are disposed under the same old
mode epoch and exact fence, not merely on the same run key. -/
def SentAttemptModeDisposition {rules : Rules} (r : Runner rules) (send : Nat)
    (key : EscalationKey) (id : SessionId) (old fence : Nat) : Prop :=
  let addr : NativeDrain.Addr := (.executionGrant, id)
  let effect : OpaqueModeDrain.Effect := ⟨id, .executionGrant, .a2, old⟩
  send < fence ∧ DutyFenceAt r key.issue old fence ∧
  ((r.state (send + 1)).native.drain.rows key.issue).effects addr = some effect ∧
  ∃ m > fence, ∃ disposition,
    DutyDrainAt (r.state m) key.issue old ∧
    ((r.state m).native.drain.rows key.issue).effects addr = some effect ∧
    ((r.state m).native.drain.rows key.issue).dispositions addr = none ∧
    ((r.state (m + 1)).native.drain.rows key.issue).dispositions addr = some disposition ∧
    (r.event m = .drain (.cancel key.issue addr) ∨ r.event m = .drain (.complete key.issue addr) ∨
      ∃ successor, r.event m = .drain (.transfer key.issue addr successor))

def DeliveryOpportunity {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey)
    (duty : DutyId) (attempt : SessionId) : Prop :=
  DutyExecutable (r.state n) key duty ∧ (world (r.state n)).currentArchitect key attempt ∧
    NativeDuties.Intake (r.state n).native.duties (timed (r.state n)) duty.native attempt ∧
    ActiveDeliveryReader (r.state n) key attempt ∧
    RuleRunner.NativeUrgency.permits (r.policy n) (r.state n) (.dutyInput duty.native attempt)

/-- A real Dispatch compare-and-set ends the exact issue's drain. The
covered old effects and held-grant handover are checked at that edge. -/
def CutoverConclusion {rules : Rules} (r : Runner rules) (m issue epoch : Nat)
    (old target : OpaqueModeDrain.Mode) (abort : Bool) : Prop :=
  let s := r.state m
  let next := r.state (m + 1)
  let ledger := s.native.drain.ledger s.fleet issue
  let generation := if abort then epoch + 1 else epoch
  let decider := if abort then old else target
  let native := if abort then NativeDrain.Event.abortSwitch issue epoch
    else .finishSwitch issue epoch target
  let attached := if abort then OpaqueModeDrain.Event.abortSwitch epoch
    else .finishSwitch epoch target
  r.owner m = .dispatch ∧
  (r.event m = .drain native ∨ (s.modeIssue = some issue ∧ r.event m = .mode attached)) ∧
  IssueDrainPhase s issue old target ∧ ledger.epoch = epoch ∧
  s.native.drain.coveredAtSwitch s.fleet issue generation ∧
  (next.native.drain.ledger next.fleet issue).phase = .active decider ∧
  (next.native.drain.ledger next.fleet issue).epoch = generation ∧
  (fleet next).occupied = (fleet s).occupied ∧ (fleet next).grants = (fleet s).grants ∧
  (fleet next).grantReplies = (fleet s).grantReplies ∧
  ∀ id, NativeDrain.HeldPendingGrant s.fleet issue id →
    let addr := (OpaqueModeDrain.Kind.admissionGrant generation, id)
    (next.native.drain.rows issue).effects addr = some ⟨id, .admissionGrant generation, decider, generation⟩ ∧
    (next.native.drain.rows issue).receipts addr = none ∧
    (next.native.drain.rows issue).dispositions addr = none ∧
    (next.native.drain.rows issue).dispositions (s.native.drain.oldGrantAddr s.fleet issue id) =
      some (.grantHandedOver generation)

def CutoverRunAt (s : RuleRunner.State) (key : EscalationKey) (epoch : Nat)
    (res : Admission.Reservation) : Prop :=
  (∃ row, (world s).dispatch.issues key.issue = some row ∧ row.key key.issue = key ∧ row.modeEpoch = epoch) ∧
    res ∈ (fleet s).occupied ∧ res.key = key

/-- The actual answer write names the ask and duty. An answer already open
at the native fence has a typed successor or actual handling in that CAS;
a later answer joins the installed decider without changing its source. -/
def LegacyWakeAnswerOrigin {rules : Rules} (r : Runner rules) (fence nativeSwitch m : Nat)
    (key : EscalationKey) (ask owed : Nat) (record : OwedRecord) : Prop :=
  fence < nativeSwitch ∧ ∃ epoch source, source < m ∧
    CutoverConclusion r nativeSwitch key.issue (epoch + 1) .a2 .a1 false ∧
    (r.event fence = .drain (.fence key.issue .a1) ∨
      ((r.state fence).modeIssue = some key.issue ∧ r.event fence = .mode (.fence .a1))) ∧
    ((r.state fence).native.drain.ledger (timed (r.state fence)) key.issue).epoch = epoch ∧
    r.owner source = .dispatch ∧ r.event source = .duties (.answer ask owed) ∧
    (world (r.state source)).dispatch.personAnswers ask = none ∧
    (r.state (source + 1)).native.duties.sources owed = some (.answer ask, key) ∧
    (world (r.state (source + 1))).dispatch.obligations owed = some record ∧
    (((fence < source ∧ source < nativeSwitch ∧
        IssueDrainPhase (r.state source) key.issue .a2 .a1 ∧
        ((r.state source).native.drain.ledger (timed (r.state source)) key.issue).epoch = epoch + 1) ∨
      nativeSwitch < source) ∨
      (world (r.state fence)).dispatch.decided owed ≠ none ∨
      ∃ debt, ((r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed)) = some debt ∧
        debt.key = key ∧ debt.since = record.since ∧ debt.deadline = record.deadline ∧
        ((∃ installed,
          ((r.state (nativeSwitch + 1)).native.dutyDrain.successors (key.issue, epoch, .work owed)) =
            some ⟨installed, .a1, epoch + 1⟩ ∧ installed.key = key ∧
            installed.since = record.since ∧ installed.deadline = record.deadline) ∨
          (∃ disposition,
            ((r.state (nativeSwitch + 1)).native.dutyDrain.dispositions (key.issue, epoch, .work owed)) =
              some disposition ∧ disposition.conclusion = .handled ∧
            disposition.debt.key = key ∧ disposition.debt.since = record.since ∧
            disposition.debt.deadline = record.deadline ∧
            (world (r.state nativeSwitch)).dispatch.decided owed ≠ none)))

/-- An accepted wait may cross the switch, or the daemon can accept an
unchanged intent authorized by the native reader before the exact fence. -/
def LegacyWaitRegistration {rules : Rules} (r : Runner rules) (fence switched n m : Nat)
    (key : EscalationKey) (ask : Nat) (payload : PersonAsk) (res : Admission.Reservation) : Prop :=
  (∀ j, min n switched ≤ j → j ≤ m → CurrentWait (r.state j) key ask ∧
    (world (r.state j)).dispatch.personAsks ask = some payload ∧ res ∈ (fleet (r.state j)).occupied) ∨
  ∃ declared < fence, ∃ accepted < n, ∃ attempt,
    switched < accepted ∧ r.owner declared = .agent ∧
    Seen r declared (.base (.engine (.engine (.declarePersonWait key.issue ask attempt)))) ∧
    (world (r.state declared)).currentArchitect key attempt ∧
    (r.state declared).nativeActiveReader key attempt ∧
    (world (r.state declared)).dispatch.personAsks ask = some payload ∧ payload.key = key ∧
    res ∈ (fleet (r.state declared)).occupied ∧
    (∀ j, declared < j → j ≤ m → (world (r.state j)).agents.personWaitIntents key.issue = some ask ∧
      (world (r.state j)).dispatch.personAsks ask = some payload ∧ res ∈ (fleet (r.state j)).occupied) ∧
    r.owner accepted = .daemon ∧
    Seen r accepted (.base (.engine (.engine (.acceptPersonWait key.issue)))) ∧
    (world (r.state accepted)).daemon.personWaits key.issue = none ∧
    ∀ j, accepted < j → j ≤ m → CurrentWait (r.state j) key ask

/-- A covered CAS to the legacy decider hands off the same registration
and its answer, not a wake or an issue replacement. The unchanged run and
reservation carry the ask throughout; the answer keeps its original ID and
clock. An abort back to A2 does not satisfy this exit. -/
def LegacyWakeHandoff {rules : Rules} (r : Runner rules) (n m : Nat) (key : EscalationKey)
    (ask : Nat) : Prop :=
  ∃ switched < m, ∃ nativeSwitch ≤ switched, ∃ fence epoch old target abort res payload owed record,
    CutoverConclusion r switched key.issue epoch old target abort ∧
    (if abort then old else target) = .a1 ∧
    CutoverRunAt (r.state m) key (if abort then epoch + 1 else epoch) res ∧
    ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).phase = .active .a1 ∧
    ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).epoch =
      (if abort then epoch + 1 else epoch) ∧
    (∀ j, nativeSwitch < j → j ≤ m →
      let phase := ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).phase
      phase = .active .a1 ∨ phase = .draining .a1 .a2) ∧
    LegacyWakeAnswerOrigin r fence nativeSwitch m key ask owed record ∧
    LegacyWaitRegistration r fence nativeSwitch n m key ask payload res ∧
    record.key = key ∧
    ∀ j, n ≤ j → j ≤ m → (r.state j).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state j)).dispatch.obligations owed = some record

/-- The numeric ask may be registered again. A wake belongs to this episode
only if the same registration and reservation were kept up to its cut. -/
def SameWakeRegistration {rules : Rules} (r : Runner rules) (n m : Nat) (key : EscalationKey)
    (ask : Nat) (res : Admission.Reservation) : Prop :=
  res.key = key ∧ ∀ j, n ≤ j → j ≤ m →
    RegisteredWait (r.state j) key ask ∧ res ∈ (fleet (r.state j)).occupied

def WakeRunnable {rules : Rules} (r : Runner rules) (n m : Nat) (key : EscalationKey) (ask : Nat) : Prop :=
  n ≤ m ∧ (∃ res, SameWakeRegistration r n m key ask res) ∧
  (world (r.state m)).dispatch.personAnswers ask = some () ∧
  (fleet (r.state m)).hasAdmittedSlot key ∧ (r.state m).native.pendingInput = none ∧
  ∀ j, n ≤ j → j ≤ m → ¬ LegacyWakeHandoff r n j key ask

/-- The same unsettled, otherwise runnable wake must see its native owner
and the connected replay view together. This promises neither selection
nor clearing the registration. -/
def JointWakeAvailability {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey)
    (ask : Nat) : Prop :=
  ∀ lower ≥ n, (∀ k ≥ lower, ∃ m ≥ k, WakeRunnable r n m key ask) →
    ∀ k ≥ lower, ∃ m ≥ k, WakeRunnable r n m key ask ∧
      RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key ∧
      (∀ cursor, (r.state m).gap = some cursor → cursor.connected = true)

def WakeResponsibilityEnds {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey)
    (ask : Nat) : Prop :=
  ∃ m ≥ n, IssueReplaced r m key ∨ LegacyWakeHandoff r n m key ask

/-- The native event clears the exact registered ask, and leaves the same
admitted reservation in place. -/
def ExactNativeWake {rules : Rules} (r : Runner rules) (n m : Nat) (key : EscalationKey)
    (ask : Nat) : Prop :=
  Seen r m (.base (.engine (.engine (.wakePersonWait key.issue)))) ∧
  RegisteredWait (r.state m) key ask ∧ (world (r.state m)).dispatch.personAnswers ask = some () ∧
  (world (r.state (m + 1))).daemon.personWaits key.issue = none ∧
  (fleet (r.state (m + 1))).hasAdmittedSlot key ∧
  (∃ res, SameWakeRegistration r n m key ask res ∧ res ∈ (fleet (r.state (m + 1))).occupied) ∧
  ∃ owed record, record.key = key ∧ ∀ j, n ≤ j → j ≤ m + 1 →
    (r.state j).native.duties.sources owed = some (.answer ask, key) ∧
    (world (r.state j)).dispatch.obligations owed = some record

/-- A permitted wait delegates the next outside act, not the duty or its
clock. Each matching answer still owes an exact wake until a real handoff
to the legacy decider or replacement of the run. -/
def WaitDeliveryDebt {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  (∀ m ≥ n, DutyOpen (r.state m) key duty →
      DutyClock (r.state m) duty = DutyClock (r.state n) duty) ∧
  (∀ m ≥ n, ∀ ask, DutyOpen (r.state m) key duty → RegisteredWait (r.state m) key ask →
      (world (r.state m)).dispatch.personAnswers ask = some () →
      WakeResponsibilityEnds r m key ask ∨
      (JointWakeAvailability r m key ask → ∃ w ≥ m, ExactNativeWake r m w key ask)) ∧
  ∀ m ≥ n, ∀ attempt,
    (∀ k ≥ m, ∃ j ≥ k, DeliveryOpportunity r j key duty attempt) → DeliveryOutcome r b m key duty

/-- This edge removes the currency of the same reader, regardless of
whether another reader is already running afterwards. -/
def ReaderDepartsAt (before after : RuleRunner.State) (key : EscalationKey) (attempt : SessionId) : Prop :=
  (world before).currentArchitect key attempt ∧ ¬ (world after).currentArchitect key attempt

/-- The first unanswered registration after a departure may follow a
wake that clears an earlier answered registration on the same run. -/
def DeferredDepartureWait {rules : Rules} (r : Runner rules) (b : Boundary) (n departed : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  ∃ accepted > departed, ∃ ask res,
    Seen r accepted (.base (.engine (.engine (.acceptPersonWait key.issue)))) ∧
    (world (r.state accepted)).daemon.personWaits key.issue = none ∧
    RegisteredWait (r.state (accepted + 1)) key ask ∧
    (world (r.state (accepted + 1))).dispatch.personAnswers ask = none ∧ res.key = key ∧
    (∀ k, departed ≤ k → k ≤ accepted + 1 → res ∈ (fleet (r.state k)).occupied) ∧
    (∀ k, departed < k → k ≤ accepted + 1 →
      (timed (r.state k)).current key ∧ DutyOpen (r.state k) key duty ∧
      DutyClock (r.state k) duty = DutyClock (r.state n) duty) ∧
    (∀ k prior, departed < k → k ≤ accepted → RegisteredWait (r.state k) key prior →
      (world (r.state k)).dispatch.personAnswers prior = some () ∧
      ∃ cleared, k ≤ cleared ∧ cleared < accepted ∧
        RegisteredWait (r.state cleared) key prior ∧
        (world (r.state cleared)).dispatch.personAnswers prior = some () ∧
        Seen r cleared (.base (.engine (.engine (.wakePersonWait key.issue)))) ∧
        (world (r.state (cleared + 1))).daemon.personWaits key.issue = none) ∧
    WaitDeliveryDebt r b (accepted + 1) key duty

/-- The exact edge at which this duty last became open, whether its
durable source is new or an existing source becomes eligible again. -/
def LastDutyOpening {rules : Rules} (r : Runner rules) (opened through : Nat)
    (key : EscalationKey) (duty : DutyId) (debt : NativeDutyDrain.Debt) : Prop :=
  opened < through ∧ ¬ DutyOpen (r.state opened) key duty ∧
  NativeDutyDrain.source (timed (r.state (opened + 1))) duty.native = some debt ∧ debt.key = key ∧
  ∀ k, opened < k → k ≤ through →
    DutyOpen (r.state k) key duty ∧ DutyClock (r.state k) duty = some (debt.since, debt.deadline)

/-- The reader's drain returns start responsibility to A2 on a reverse
finish, or on a native abort for a duty that was not open at its fence. -/
def DepartedDutyOwedAtNativeInstall {rules : Rules} (r : Runner rules) (n departed : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  ∃ fence settled old res owner target abort,
    fence < departed ∧ departed ≤ settled ∧
    IssueFenceAt r key.issue old fence owner target ∧
    CutoverRunAt (r.state fence) key old res ∧
    (∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1) ∧
    CutoverConclusion r settled key.issue (old + 1) owner target abort ∧
    ((owner = .a1 ∧ target = .a2 ∧ abort = false) ∨
      (owner = .a2 ∧ target = .a1 ∧ abort = true ∧ ¬ DutyOpen (r.state fence) key duty ∧
        (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, old, duty.native) = none ∧
        ∃ opened debt, fence < opened ∧ opened < n ∧ LastDutyOpening r opened (settled + 1) key duty debt)) ∧
    CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res ∧
    (∀ k, departed < k → k ≤ settled + 1 →
      DutyOpen (r.state k) key duty ∧ DutyClock (r.state k) duty = DutyClock (r.state n) duty) ∧
    ArchitectOwed (r.state (settled + 1)) key

/-- Actual loss of a live reader before its first read of this duty keeps
the same debt and clock with its replacement or its admitted person wait. -/
def DepartedDutyAt {rules : Rules} (r : Runner rules) (b : Boundary) (n m : Nat)
    (key : EscalationKey) (duty : DutyId) (attempt : SessionId) : Prop :=
  ReaderDepartsAt (r.state m) (r.state (m + 1)) key attempt ∧
    (∀ h, n ≤ h → h ≤ m → ¬ ReadDuty r b h duty key attempt) ∧
    DutyOpen (r.state (m + 1)) key duty ∧ DutyClock (r.state (m + 1)) duty = DutyClock (r.state n) duty ∧
    (ArchitectOwed (r.state (m + 1)) key ∨
      (∃ fresh, fresh ≠ attempt ∧ (world (r.state (m + 1))).currentArchitect key fresh) ∨
      ∃ ask, RegisteredWait (r.state (m + 1)) key ask ∧ (world (r.state (m + 1))).dispatch.personAnswers ask = none ∧
        (fleet (r.state (m + 1))).hasAdmittedSlot key ∧ WaitDeliveryDebt r b (m + 1) key duty)

def DepartedDuty {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) (attempt : SessionId) : Prop :=
  ∃ m ≥ n, DepartedDutyAt r b n m key duty attempt

/-- Live delivery can account for a successor that the same debt reaches
after the departure. Fresh delivery and resumed generations use the
immediate departure outcome above. -/
def LiveDepartedDuty {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) (attempt : SessionId) : Prop :=
  DepartedDuty r b n key duty attempt ∨
    ∃ m ≥ n, ReaderDepartsAt (r.state m) (r.state (m + 1)) key attempt ∧
      (∀ h, n ≤ h → h ≤ m → ¬ ReadDuty r b h duty key attempt) ∧
      DutyOpen (r.state (m + 1)) key duty ∧ DutyClock (r.state (m + 1)) duty = DutyClock (r.state n) duty ∧
      (DeferredDepartureWait r b n m key duty ∨ DepartedDutyOwedAtNativeInstall r n m key duty)

def RuntimeAvailable {rules : Rules} (r : Runner rules) (b : Boundary) (send : Nat)
    (id : SessionId) (ticket : StartClock) : Prop :=
  (timed (r.state send)).starts id = some ticket ∧ StartSent r send id ticket.key ∧
  ∃ arrival > send, (timed (r.state arrival)).now < ticket.dueAt ∧ b.runtimeReady arrival id ∧
    (timed (r.state arrival)).results id = none ∧ (timed (r.state arrival)).current ticket.key

def ReadyFrameService {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ send arrival id ticket, (timed (r.state send)).starts id = some ticket →
    StartSent r send id ticket.key → send < arrival → b.runtimeReady arrival id →
    (timed (r.state arrival)).now < ticket.dueAt → (timed (r.state arrival)).results id = none →
    (timed (r.state arrival)).current ticket.key →
    ∃ settled ≥ arrival,
      (Seen r settled (.connected id) ∨ StartNoLongerOwed r b settled id ticket.key) ∧
      ∀ n, arrival ≤ n → n < settled →
        (¬ Seen r n (.timeout id) ∧ ¬ Seen r n (.runtimeRefused id) ∧ ¬ b.queueExpired n id) ∧
        ((timed (r.state n)).now < ticket.dueAt ∨
          ∃ frame, (r.state n).native.savedReady id = some frame ∧ frame.ticket = ticket ∧
            frame.arrival ≤ (timed (r.state arrival)).now)

def FreshDelivery {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key duty, FirstExecutable r n key duty →
    ReadyFrameService r b → ∀ send id ticket, n ≤ send →
      ticket.key = key → ticket.role = .architect →
      (¬ ∃ a, (world (r.state send)).currentArchitect key a) →
      DutyOpen (r.state send) key duty → RuntimeAvailable r b send id ticket →
      DeliveryOutcome r b n key duty ∨
      (∃ old fence, DutyModeDispositionAt r n key duty old fence ∧
        SentAttemptModeDisposition r send key id old fence) ∨
      ∃ accepted > send,
        Seen r accepted (.connected id) ∧ (world (r.state (accepted + 1))).currentArchitect key id ∧
        DutyClock (r.state (accepted + 1)) duty = DutyClock (r.state n) duty ∧
        DepartedDuty r b (accepted + 1) key duty id

def SourceAtomic {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n src key id, b.sourceCommit n = some (src, key, id) →
    ∃ d, (world (r.state (n + 1))).dispatch.obligations id = some d ∧ d.key = key

def ReportAtomic {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n id report, (world (r.state n)).dispatch.recordedReports id = none →
    (world (r.state (n + 1))).dispatch.recordedReports id = some report →
    ∃ d, (world (r.state (n + 1))).dispatch.obligations report.obligation = some d ∧ d.key = report.key

def WorkReplyValid (w : World) (after : World) (duty : DispatchDuty) : WorkReply → Prop
  | .committed => duty.effect.completed after
  | .preconditionFailed => ¬ duty.effect.ready w ∧ ¬ duty.effect.completed w

def OutboxProgress {rules : Rules} (r : Runner rules) : Prop :=
  (∀ n id duty, (fleet (r.state n)).workRequests id = some duty → (fleet (r.state n)).workReplies id = none →
    ∃ m ≥ n, ∃ reply, (fleet (r.state m)).workRequests id = some duty ∧
      (fleet (r.state m)).workReplies id = none ∧ (fleet (r.state (m + 1))).workReplies id = some reply ∧
      WorkReplyValid (world (r.state m)) (world (r.state (m + 1))) duty reply) ∧
  (∀ n k d, (fleet (r.state n)).engine.pending k = some d →
    (fleet (r.state n)).engine.owed k = none → (fleet (r.state n)).engine.refused k = none →
    ∃ m ≥ n, (fleet (r.state (m + 1))).engine.owed k = some d ∨
      ((fleet (r.state (m + 1))).engine.refused k = some () ∧ ¬ k.current (world (r.state m)))) ∧
  (∀ n id res, (fleet (r.state n)).grants id = some res → res.route = .needsGrant →
    (fleet (r.state n)).grantReplies id = none → ∃ m ≥ n,
      (fleet (r.state m)).grantReplies id = none ∧
      (fleet (r.state (m + 1))).grantReplies id = some ((fleet (r.state m)).admission.answer res).1)

def WorkSubmission {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n (duty : DispatchDuty), duty.effect.ready (world (r.state n)) →
    ∃ m ≥ n, (∃ id, (fleet (r.state m)).workRequests id = some duty) ∨
      duty.effect.completed (world (r.state m)) ∨ ¬ duty.effect.ready (world (r.state m))

def Enabled {rules : Rules} (s : RuleRunner.State) (p : Part) (e : TimedFleet.Event) : Prop :=
  ∃ output, RuleRunner.Step rules s p (.fleet e) output ∨ RuleRunner.Step rules s p (.gap (.fleet e)) output

def LiveRelease {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  (ArchitectOwed (r.state n) key ∨ (∃ id, WorkerOwed (r.state n) key id) ∨
    ∃ id ticket, ticket.key = key ∧ PendingStart (r.state n) id ticket) ∧ ∃ m < n, ∃ episode actor,
    Seen r m (.beginRelease episode) ∧
    (fleet (r.state n)).release = .active episode ∧ (timed (r.state n)).releaseActor = some actor ∧
    (∀ k, m < k → k ≤ n → (fleet (r.state k)).release = .active episode)

/-- A tracked attempt need not wait for launch availability after send or
after an observed authorized invalidation of that same ticket. -/
def SettlementDue {rules : Rules} (r : Runner rules) (b : Boundary) (n id : Nat) (ticket : StartClock) : Prop :=
  (timed (r.state n)).sent id = some () ∨
  JointLaunchAvailability r b (.send id ticket) ∨
  ∃ m ≥ n, PendingStart (r.state m) id ticket ∧ StartNoLongerOwed r b m id ticket.key

def Working (s : RuleRunner.State) (key : EscalationKey) : Prop :=
  (fleet s).hasAdmittedSlot key ∨ ∃ res ∈ (fleet s).occupied, res.key = key ∧
    res.route = .needsGrant ∧ (fleet s).grants res.id = some res ∧ (fleet s).grantReplies res.id = none

def NewStop {rules : Rules} (r : Runner rules) (n : Nat) (stop : StopReceipt) : Prop :=
  r.owner n = .dispatch ∧ ∃ before after,
    (world (r.state n)).dispatch.issues stop.stopped.issue = some before ∧
    (world (r.state (n + 1))).dispatch.issues stop.stopped.issue = some after ∧
    before.key stop.stopped.issue = stop.stopped ∧ before.stopped ≠ some stop ∧
    after.stopped = some stop ∧ after.row.basis.epoch = stop.newEpoch

/-- A terminal receipt ends this run rather than transferring its slot.
The ordinary daemon release must remove that exact reservation, and stop
cascade effects use the ordinary typed drain dispositions. -/
def CutoverTerminalExit {rules : Rules} (r : Runner rules) (m : Nat) (key : EscalationKey)
    (epoch : Nat) (res : Admission.Reservation) : Prop :=
  let before := r.state m
  let after := r.state (m + 1)
  let rows := before.native.drain.rows key.issue
  r.owner m = .dispatch ∧
  (∃ row, (world after).dispatch.issues key.issue = some row ∧ row.modeEpoch = epoch ∧
    ((row.row.status = .backlog ∧ ∃ stop, stop.stopped = key ∧ stop.newEpoch = key.epoch + 1 ∧
      row.stopped = some stop ∧ NewStop r m stop) ∨
    (row.row.status = .done ∧ row.closed = some key ∧
      ∃ id actor authority, (fleet before).finalRequests id = some (.close key actor epoch authority) ∧
        Seen r m (.base (.terminal (.answer id))) ∧ (fleet before).finalReplies id = none ∧
        (fleet after).finalReplies id = some .committed))) ∧
  (∃ k > m, r.owner k = .daemon ∧ Seen r k (.base (.admission (.release res.id))) ∧
    res ∈ (fleet (r.state k)).occupied ∧ res ∉ (fleet (r.state (k + 1))).occupied ∧
    ¬ Working (r.state (k + 1)) key) ∧
  ∀ addr effect, rows.effects addr = some effect → rows.dispositions addr = none →
    effect.kind ≠ .mergeAuthorization →
    ∃ k > m, ∃ disposition,
      let ledger := (r.state k).native.drain.ledger (timed (r.state k)) key.issue
      ledger.epoch = epoch ∧ ledger.effects addr = some effect ∧ ledger.dispositions addr = none ∧
      (NativeDispositionSelects key.issue epoch addr effect (r.state k) (r.event k) ∨
        (addr = (.start, effect.id) ∧ r.event k = .drain (.cancelStart key.issue effect.id))) ∧
      ((r.state (k + 1)).native.drain.rows key.issue).dispositions addr = some disposition ∧
      (disposition = .completed → ∃ stamp, rows.receipts addr = some stamp)
/-- The same open answer debt exits an exact active drain through handling,
carry and installation, or a terminal outcome and release of its slot. -/
def WakeAnswerDrainExit {rules : Rules} (r : Runner rules) (k epoch : Nat) (key : EscalationKey)
    (res : Admission.Reservation) (ask owed : Nat) (record : OwedRecord) : Prop :=
  ∃ debt,
    (r.state (k + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt ∧
    debt.key = key ∧ debt.since = record.since ∧ debt.deadline = record.deadline ∧
    ∃ m > k,
      (∀ j, k ≤ j → j ≤ m →
        CutoverRunAt (r.state j) key (epoch + 1) res ∧
        IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 1 ∧
        (r.state j).native.duties.sources owed = some (.answer ask, key) ∧
        (world (r.state j)).dispatch.obligations owed = some record) ∧
      (CutoverTerminalExit r m key (epoch + 1) res ∨
        ∃ abort, CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 abort ∧
          CutoverRunAt (r.state (m + 1)) key (if abort then epoch + 2 else epoch + 1) res ∧
          ((∃ disposition,
            (r.state (m + 1)).native.dutyDrain.dispositions (key.issue, epoch, .work owed) = some disposition ∧
            disposition.debt = debt ∧ disposition.conclusion = .handled ∧
            (world (r.state m)).dispatch.decided owed ≠ none) ∨
            ((r.state (m + 1)).native.dutyDrain.successors (key.issue, epoch, .work owed) =
                some ⟨debt, if abort then .a2 else .a1, if abort then epoch + 2 else epoch + 1⟩ ∧
              (r.state (m + 1)).native.duties.sources owed = some (.answer ask, key) ∧
              (world (r.state (m + 1))).dispatch.obligations owed = some record ∧
              (abort = true → ∃ j > m,
                (∀ t, m < t → t ≤ j → (world (r.state t)).dispatch.obligations owed = some record ∧
                  (r.state t).native.duties.sources owed = some (.answer ask, key) ∧
                  res ∈ (fleet (r.state t)).occupied) ∧
                ((CutoverRunAt (r.state j) key (epoch + 2) res ∧ DutyOpen (r.state j) key (.work owed) ∧
                  ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 2 ∧
                  (ArchitectOwed (r.state j) key ∨
                    (∃ attempt, (world (r.state j)).currentArchitect key attempt ∧ ActiveDeliveryReader (r.state j) key attempt) ∨
                    ∃ wait, RegisteredWait (r.state j) key wait ∧
                      (world (r.state j)).dispatch.personAnswers wait = none)) ∨
                  CutoverTerminalExit r j key (epoch + 2) res)))))

/-- Explicit cancellation settles its exact ticket without losing the answer
debt or introducing an unrelated drain. -/
def WakeCancellationCutover {rules : Rules} (r : Runner rules) (n k : Nat)
    (key : EscalationKey) (id ask owed : Nat) (record : OwedRecord) : Prop :=
  r.owner k = .daemon ∧ r.event k = .drain (.cancelStart key.issue id) ∧
  ∃ epoch res, res ∈ (fleet (r.state n)).occupied ∧ WakeAnswerDrainExit r k epoch key res ask owed record

/-- The actual ended result of this pending ticket does not deliver its
answer. The same answer debt continues through the exact cutover. -/
def WakePendingClockSettlement {rules : Rules} (r : Runner rules) (n k : Nat)
    (key : EscalationKey) (id ask owed : Nat) (ticket : StartClock) (record : OwedRecord) : Prop :=
  let before := r.state k
  let after := r.state (k + 1)
  r.owner k = .daemon ∧ (timed after).starts id = some ticket ∧
  (world after).daemon.attempts id = some ⟨key, .architect, .ended⟩ ∧
  ((r.event k = .queueExpired id ∧ (timed before).sent id = none ∧
    (timed after).results id = some (.queueExpired (timed before).now)) ∨
   (Seen r k (.timeout id) ∧ (timed before).sent id = some () ∧
    (timed after).results id = some (.timedOut (timed before).now)) ∨
   (Seen r k (.runtimeRefused id) ∧ (timed before).sent id = some () ∧
    (timed after).results id = some (.runtimeRefused (timed before).now)) ∨
   ((Seen r k (.retire id) ∨ r.event k = .retireOlder id ∨
     r.event k = .drain (.cancelStart key.issue id) ∨
       ∃ stop, r.event k = .applyStop stop ∧
         NativeTiming.retires ((r.policy k).stopFromView before stop) ⟨ticket.key, ticket.role, .pending⟩) ∧
    (timed after).results id = some (.obsolete (timed before).now))) ∧
  after.native.duties.sources owed = some (.answer ask, key) ∧
  (world after).dispatch.obligations owed = some record ∧ DutyOpen after key (.work owed) ∧
  ∃ res, (res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state n)).grantReplies res.id = some (.committed reply)) ∧
    (∀ j, n ≤ j → j ≤ k + 1 → ∃ epoch, CutoverRunAt (r.state j) key epoch res) ∧
    ((∃ epoch, WakeAnswerDrainExit r k epoch key res ask owed record) ∨
      ∃ fence installed epoch, n ≤ fence ∧ installed ≤ k ∧
        CutoverConclusion r installed key.issue epoch .a2 .a1 false ∧
        LegacyWakeAnswerOrigin r fence installed (k + 1) key ask owed record ∧
        ∀ j, installed < j → j ≤ k + 1 → CutoverRunAt (r.state j) key epoch res ∧
          ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).phase = .active .a1 ∧
          ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch)

def WakePendingStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (ask : Nat) : Prop :=
  ∃ id ticket owed record, (timed (r.state n)).pending id ticket ∧ ticket.key = key ∧
    ticket.role = .architect ∧ (r.state n).native.duties.sources owed = some (.answer ask, key) ∧
    (world (r.state n)).dispatch.obligations owed = some record ∧ record.key = key ∧
    (SettlementDue r b n id ticket → ∃ k ≥ n, (timed (r.state k)).pending id ticket ∧ StartSettled r b k id ticket ∧
      (Seen r k (.connected id) ∨ IssueReplaced r (k + 1) key ∨
        ((world (r.state (k + 1))).dispatch.obligations owed = some record ∧
          ((world (r.state (k + 1))).dispatch.decided owed ≠ none ∨
            (DutyOpen (r.state (k + 1)) key (.work owed) ∧
              (ArchitectOwed (r.state (k + 1)) key ∨
                WakeCancellationCutover r n k key id ask owed record ∨
                ∃ wait, CurrentWait (r.state (k + 1)) key wait ∧
                  (world (r.state (k + 1))).dispatch.personAnswers wait = none)))) ∨
        WakePendingClockSettlement r n k key id ask owed ticket record))

def TerminalEffect (req : TerminalRequest) (w : World) : Prop :=
  match req with
  | .close key _ _ _ => ∃ x, w.dispatch.issues key.issue = some x ∧ x.closed = some key ∧ x.row.status = .done
  | .stop key actor _ _ => ∃ x, w.dispatch.issues key.issue = some x ∧
      x.stopped = some ⟨key, actor, key.epoch + 1⟩ ∧ x.row.status = .backlog

/-- A terminal envelope that was already pending at the wake successor
gets the same-ID terminal service, not an idle choice or a new launch. -/
def WakePendingTerminal {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  (timed (r.state n)).current key ∧
  ∃ id req, (fleet (r.state n)).finalRequests id = some req ∧ req.key = key ∧
    (fleet (r.state n)).finalReplies id = none ∧
    (∃ author < n, Seen r author (.base (.terminal (.submit id))) ∧
      req.submittable (world (r.state author)) ∧ (fleet (r.state (author + 1))).finalRequests id = some req) ∧
    ∃ m ≥ n, Seen r m (.base (.terminal (.answer id))) ∧
      (fleet (r.state m)).finalRequests id = some req ∧ (fleet (r.state m)).finalReplies id = none ∧
      (let ready := req.ready (world (r.state m))
       (ready ∧ (fleet (r.state (m + 1))).finalReplies id = some .committed ∧
        TerminalEffect req (world (r.state (m + 1)))) ∨
       (¬ ready ∧ (fleet (r.state (m + 1))).finalReplies id = some .refused ∧
        (fleet (r.state (m + 1))).refusalActs id = some key.issue ∧
        ((timed (r.state (m + 1))).current key →
          ∃ duty, (timed (r.state (m + 1))).refusalDuties (.terminal id) = some duty ∧ duty.key = key)))

def WakeProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key ask, RegisteredWait (r.state n) key ask →
    (world (r.state n)).dispatch.personAnswers ask = some () →
    WakeResponsibilityEnds r n key ask ∨
    (JointWakeAvailability r n key ask → ∃ m ≥ n, ExactNativeWake r n m key ask ∧
        (ArchitectOwed (r.state (m + 1)) key ∨
          (∃ attempt id, (world (r.state (m + 1))).currentArchitect key attempt ∧
            DutyOpen (r.state (m + 1)) key id) ∨
          (∃ attempt owed since, (world (r.state (m + 1))).currentArchitect key attempt ∧
            (r.state m).native.duties.sources owed = some (.answer ask, key) ∧
            (world (r.state m)).dispatch.decided owed ≠ none ∧
            (r.state (m + 1)).native.choice.candidate key since) ∨
          WakePendingStart r b (m + 1) key ask ∨ WakePendingTerminal r (m + 1) key))

def KeepPersonWait {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key ask, RegisteredWait (r.state n) key ask →
    (world (r.state n)).dispatch.personAnswers ask = none →
    (fleet (r.state n)).hasAdmittedSlot key →
    (¬ ∃ id, Seen r n (.start key id)) ∧ ¬ b.askEscalated n ask ∧
    ((timed (r.state (n + 1))).current key →
      (fleet (r.state (n + 1))).hasAdmittedSlot key ∧
      (world (r.state (n + 1))).daemon.personWaits key.issue = some ask) ∧
    ((world (r.state (n + 1))).dispatch.personAnswers ask = some () →
      ∃ payload, (world (r.state n)).dispatch.personAsks ask = some payload ∧ b.personAnswer n ask payload.recipient)

def PendingGrant {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  let s := r.state n
  ∃ res ∈ (fleet s).occupied, res.key = key ∧ res.route = .needsGrant ∧
    (fleet s).grants res.id = some res ∧ (fleet s).grantReplies res.id = none ∧
    ∃ m ≥ n, Seen r m (.base (.admission (.reply res.id))) ∧
      (fleet (r.state m)).grants res.id = some res ∧ (fleet (r.state m)).grantReplies res.id = none ∧
      (fleet (r.state (m + 1))).grantReplies res.id = some ((fleet (r.state m)).admission.answer res).1

def ChoiceSupersededAt {rules : Rules} (r : Runner rules) (n : Nat)
    (key : EscalationKey) (since : Nat) : Prop :=
  ¬ (r.state (n + 1)).native.choice.candidate key since ∧
  (r.state (n + 1)).native.choice.superseded key since ∧
  (IssueReplaced r (n + 1) key ∨ (∃ ask, CurrentWait (r.state (n + 1)) key ask) ∨
    (∃ duty, DutyOpen (r.state (n + 1)) key duty) ∨
    ∃ id req, (fleet (r.state (n + 1))).finalRequests id = some req ∧ req.key = key ∧
      (fleet (r.state (n + 1))).finalReplies id = none)

def PendingChoice {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  ∃ since, (r.state n).native.choice.candidate key since ∧
    ∃ m ≥ n, (r.state m).native.choice.candidate key since ∧
      ((∃ owed, r.event m = .openChoice key owed ∧
        (world (r.state m)).dispatch.obligations owed = none ∧
        (r.state (m + 1)).native.choice.opened key = some owed ∧
        (world (r.state (m + 1))).dispatch.obligations owed =
          some ⟨key, since, since + r.limits.choice key.issue⟩) ∨ ChoiceSupersededAt r m key since)

/-- An unresolved issue can wait for its exact drain while holding its slot.
Dispatch either concludes that drain on the same run and reservation, or
ends that run and lets the daemon release its slot. No runtime start is
needed to make either exit. -/
def CutoverOwed {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  let s := r.state n
  let ledger := s.native.drain.ledger s.fleet key.issue
  ∃ row old target res, (world s).dispatch.issues key.issue = some row ∧ row.key key.issue = key ∧
    res ∈ (fleet s).occupied ∧ res.key = key ∧
    IssueDrainPhase s key.issue old target ∧ ledger.epoch = row.modeEpoch ∧
    ∃ m ≥ n,
      (∀ k, n ≤ k → k ≤ m →
        CutoverRunAt (r.state k) key row.modeEpoch res ∧
        IssueDrainPhase (r.state k) key.issue old target ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = row.modeEpoch) ∧
      ((∃ abort, CutoverConclusion r m key.issue row.modeEpoch old target abort ∧
        CutoverRunAt (r.state (m + 1)) key (if abort then row.modeEpoch + 1 else row.modeEpoch) res) ∨
      CutoverTerminalExit r m key row.modeEpoch res)

/-- A covered switch to the legacy decider (including abort back to it) is
outside native start responsibility. The historical edge must account for
the old typed effects; a bare issue mode or stale generation is not enough. -/
def LegacyDeciderOwns {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey)
    (authoredAt : Option Nat := none) : Prop :=
  let s := r.state n
  let ledger := s.native.drain.ledger s.fleet key.issue
  ∃ row res, (world s).dispatch.issues key.issue = some row ∧ row.key key.issue = key ∧
    row.stepless = false ∧ res ∈ (fleet s).occupied ∧ res.key = key ∧
    ledger.phase = .active .a1 ∧ ledger.epoch = row.modeEpoch ∧
    ∃ m < n, ∃ epoch old target abort,
      let installed := CutoverConclusion r m key.issue epoch old target abort ∧
        (if abort then old else target) = .a1 ∧
        (if abort then epoch + 1 else epoch) = row.modeEpoch
      match authoredAt with
      | none => installed
      | some source =>
        installed ∧ m < source ∧ source ≤ n ∧
        ∀ k, m < k → k ≤ n →
          CutoverRunAt (r.state k) key row.modeEpoch res ∧
          let ledger := (r.state k).native.drain.ledger (timed (r.state k)) key.issue
          ledger.phase = .active .a1 ∧ ledger.epoch = row.modeEpoch

/-- An architect start owed before a fence can exit through the actual
conclusion of that drain, on the same issue run and reserved slot. -/
def ArchitectCutoverExit {rules : Rules} (r : Runner rules) (n fence : Nat) (key : EscalationKey) : Prop :=
  ∃ res old, DutyFenceAt r key.issue old fence ∧ CutoverOwed r (fence + 1) key ∧
    (res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state n)).grantReplies res.id = some (.committed reply)) ∧
    (∀ j, n ≤ j → j ≤ fence → ∃ epoch, CutoverRunAt (r.state j) key epoch res) ∧
    CutoverRunAt (r.state fence) key old res ∧
    ∃ m > fence, ∃ abort,
      (∀ j, fence < j → j ≤ m → CutoverRunAt (r.state j) key (old + 1) res ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).phase = .draining .a2 .a1 ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = old + 1) ∧
      CutoverConclusion r m key.issue (old + 1) .a2 .a1 abort ∧
      CutoverRunAt (r.state (m + 1)) key (if abort then old + 2 else old + 1) res ∧
      (if abort then
        ∃ j > m, (∀ k, m < k → k ≤ j → CutoverRunAt (r.state k) key (old + 2) res ∧
          ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase = .active .a2 ∧
          ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 2) ∧
          ArchitectOwed (r.state j) key ∧
          (((fleet (r.state j)).engine.retries key).getD {}).nextAt =
            (((fleet (r.state n)).engine.retries key).getD {}).nextAt
      else LegacyDeciderOwns r (m + 1) key)

def ParentDue (s : RuleRunner.State) (b : Boundary) (k : ParentDutyKey) : Prop :=
  k.current (world s) ∧ (fleet s).hasAdmittedSlot k.parent ∧
  (fleet s).engine.firstOrRearmed k (timed s).now ∧
  (match k.cause with
   | .childOverdue => ∃ t, (fleet s).engine.eligibleSince k.child = some t ∧
       t + b.admissionLimit k.child.issue ≤ (timed s).now
   | .childArchitectFailed => ∃ retry, (fleet s).engine.retries k.child = some retry ∧
       0 < b.failureLimit k.child.issue ∧ b.failureLimit k.child.issue ≤ retry.consecutive)

def ParentProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n k, ParentDue (r.state n) b k → (fleet (r.state n)).engine.owed k = none →
    ∃ m ≥ n, (∃ d, (fleet (r.state (m + 1))).engine.owed k = some d) ∨
      ¬ k.current (world (r.state m))

def ParentTimerSafe {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n k, Seen r n (.base (.engine (.enqueue k))) →
    (fleet (r.state n)).engine.pending k = none → (fleet (r.state (n + 1))).engine.pending k ≠ none →
    ParentDue (r.state n) b k

def RetainedOn {rules : Rules} (r : Runner rules) (b : Boundary) (n id : Nat)
    (d : OwedRecord) (attempt : SessionId) : Prop :=
  ∃ record, b.retained n id = some record ∧ record.architect = attempt ∧
    record.deadline = d.deadline ∧ record.reason ≠ "" ∧
    (world (r.state n)).currentArchitect d.key attempt ∧
    (world (r.state n)).daemon.attempts record.worker = some ⟨d.key, .worker, .running⟩ ∧
    (world (r.state n)).dispatch.obligations id = some d ∧ (world (r.state n)).dispatch.decided id = none ∧
    (∃ t, (world (r.state n)).daemon.nudged id = some t) ∧
    (∃ m < n, ∃ seq, b.sourceCommit m = some (.session record.worker seq, d.key, id)) ∧
    b.workerSpent n record.worker < b.workerBudget d.key.issue ∧
    (world (r.state (n + 1))).dispatch.obligations id = some d ∧
    (world (r.state (n + 1))).dispatch.decided id = none ∧
    (world (r.state (n + 1))).daemon.clocks record.worker = (world (r.state n)).daemon.clocks record.worker

def Nudged {rules : Rules} (r : Runner rules) (n id : Nat) : Prop :=
  Seen r n (.base (.engine (.engine (.nudgeArchitect id))))

def WorkerRetention {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n id record, b.retained n id = some record →
    (∃ d, RetainedOn r b n id d record.architect) ∧
    (∀ m other, b.retained m id = some other → record.deadline = other.deadline → n = m)) ∧
  (∀ n m id d e, (world (r.state n)).dispatch.obligations id = some d →
    (world (r.state m)).dispatch.obligations id = some e → d.deadline = e.deadline →
    Nudged r n id → Nudged r m id → n = m)

def AlreadyRetained {rules : Rules} (r : Runner rules) (b : Boundary) (n id : Nat) (d : OwedRecord) : Prop :=
  ∃ m < n, ∃ record, b.retained m id = some record ∧ RetainedOn r b m id d record.architect ∧
    (world (r.state n)).dispatch.obligations id = some d

def PermittedSilentWait {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (id : Nat) (owed : OwedRecord) : Prop :=
  (world (r.state n)).dispatch.obligations id = some owed ∧ owed.key = key ∧
  (world (r.state n)).dispatch.decided id = none ∧
  (fleet (r.state n)).hasAdmittedSlot key ∧ WaitDeliveryDebt r b n key (.work id) ∧
  ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none ∧
    ∀ t, (world (r.state n)).daemon.nudged id = some t →
      ∀ m ≥ n, RegisteredWait (r.state m) key ask → (world (r.state m)).dispatch.personAnswers ask = none →
        (world (r.state m)).daemon.nudged id = some t

/-- Run-key authority is not enough: the attempt that owes a native
decision must be running with a start stamp at the installed mode epoch. -/
def NativeSilentArchitect (s : RuleRunner.State) (key : EscalationKey) (attempt : SessionId) : Prop :=
  (world s).currentArchitect key attempt ∧
  RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∧
  (s.native.drain.rows key.issue).effects (.start, attempt) =
    some ⟨attempt, .start, .a2, (s.native.drain.ledger s.fleet key.issue).epoch⟩

/-- A switch after the native trigger settles only the exact old duty. The
capability to carry is not a disposition; the same compare-and-set must
install the old clock and nudge. An abort returns executable native debt. -/
def SilentDutyCutover {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) (id : Nat)
    (owed : OwedRecord) : Prop :=
  ∃ fence ≥ n, ∃ epoch res debt,
    DutyFenceAt r key.issue epoch fence ∧ CutoverRunAt (r.state fence) key epoch res ∧
    (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work id) = some debt ∧
    debt.key = key ∧ debt.since = owed.since ∧ debt.deadline = owed.deadline ∧
    (∀ stamp, (world (r.state fence)).daemon.nudged id = some stamp → debt.nudged = some stamp) ∧
    ∃ m > fence,
      (∀ j, fence < j → j ≤ m →
        CutoverRunAt (r.state j) key (epoch + 1) res ∧
        IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch + 1 ∧
        (world (r.state j)).dispatch.obligations id = some owed) ∧
      (CutoverTerminalExit r m key (epoch + 1) res ∨
        ∃ abort, CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 abort ∧
          let installed := if abort then epoch + 2 else epoch + 1
          CutoverRunAt (r.state (m + 1)) key installed res ∧
          ((∃ handled,
            (r.state (m + 1)).native.dutyDrain.dispositions (key.issue, epoch, .work id) = some handled ∧
            handled.debt = debt ∧ handled.conclusion = .handled ∧
            (world (r.state m)).dispatch.decided id ≠ none) ∨
            ((r.state (m + 1)).native.dutyDrain.successors (key.issue, epoch, .work id) =
                some ⟨debt, if abort then .a2 else .a1, installed⟩ ∧
              (world (r.state (m + 1))).dispatch.obligations id = some owed ∧
              (abort = true → ∃ j > m,
                (∀ t, m < t → t ≤ j → CutoverRunAt (r.state t) key installed res ∧
                  ((r.state t).native.drain.ledger (timed (r.state t)) key.issue).epoch = installed ∧
                  (world (r.state t)).dispatch.obligations id = some owed ∧
                  (world (r.state t)).dispatch.decided id = none ∧
                  (∀ stamp, debt.nudged = some stamp → (world (r.state t)).daemon.nudged id = some stamp)) ∧
                ((DutyOpen (r.state j) key (.work id) ∧
                  (ArchitectOwed (r.state j) key ∨ ∃ attempt, NativeSilentArchitect (r.state j) key attempt)) ∨
                  (r.owner j = .dispatch ∧ (world (r.state (j + 1))).dispatch.decided id ≠ none) ∨
                  CutoverTerminalExit r j key installed res)))))

/-- Ending this reader for another duty leaves the queried duty with the
replacement. Same-duty silence replacement has its own clock guard. -/
def SilenceDepartureAction (event : RuleRunner.Event) (id : Nat) (attempt : SessionId) : Prop :=
  timedEvent event = some (.base (.engine (.engine (.attemptEnded attempt)))) ∨
  timedEvent event = some (.base (.engine (.failedAttempt attempt))) ∨
  ∃ other, other ≠ id ∧ event = .replaceSilent other attempt

def ArchitectDepartedWithDebt {rules : Rules} (r : Runner rules) (b : Boundary) (n id : Nat)
    (owed : OwedRecord) (attempt : SessionId) : Prop :=
  SilenceDepartureAction (r.event n) id attempt ∧
  ReaderDepartsAt (r.state n) (r.state (n + 1)) owed.key attempt ∧
  NativeSilentArchitect (r.state n) owed.key attempt ∧
  (world (r.state (n + 1))).daemon.attempts attempt = some ⟨owed.key, .architect, .ended⟩ ∧
  (world (r.state n)).dispatch.obligations id = some owed ∧
  (world (r.state (n + 1))).dispatch.obligations id = some owed ∧
  (world (r.state n)).dispatch.decided id = none ∧ (world (r.state (n + 1))).dispatch.decided id = none ∧
  (world (r.state (n + 1))).daemon.nudged id = (world (r.state n)).daemon.nudged id ∧
  (ArchitectOwed (r.state (n + 1)) owed.key ∨ PermittedSilentWait r b (n + 1) owed.key id owed) ∧
  ∃ m > n, IssueReplaced r m owed.key ∨ (world (r.state m)).dispatch.decided id ≠ none ∨
    PermittedSilentWait r b m owed.key id owed ∨ LiveRelease r m owed.key ∨
    SilentDutyCutover r m owed.key id owed ∨
    (JointLaunchAvailability r b (.architect owed.key) →
      ∃ next ticket, next ≠ attempt ∧ ticket.role = .architect ∧ ticket.key = owed.key ∧
        SubmittedStart r b m next ticket)

def SilentReplacement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key id d attempt, (world (r.state n)).dispatch.obligations id = some d → d.key = key →
    (world (r.state n)).dispatch.decided id = none →
    NativeSilentArchitect (r.state n) key attempt → d.deadline ≤ (timed (r.state n)).now →
    AlreadyRetained r b n id d ∨
    ∃ m ≥ n, (world (r.state (m + 1))).dispatch.decided id ≠ none ∨ IssueReplaced r m key ∨
      PermittedSilentWait r b m key id d ∨
      ArchitectDepartedWithDebt r b m id d attempt ∨
      SilentDutyCutover r m key id d ∨
      (∃ t, (world (r.state (m + 1))).daemon.nudged id = some t ∧ t ≤ (timed (r.state m)).now ∧
        ∃ k ≥ m, (world (r.state (k + 1))).dispatch.decided id ≠ none ∨ IssueReplaced r k key ∨
          RetainedOn r b k id d attempt ∨ PermittedSilentWait r b k key id d ∨
          ArchitectDepartedWithDebt r b k id d attempt ∨
          SilentDutyCutover r k key id d ∨
          (t + b.replaceLimit key.issue ≤ (timed (r.state k)).now ∧
            (world (r.state (k + 1))).daemon.attempts attempt = some ⟨key, .architect, .ended⟩ ∧
            (ArchitectOwed (r.state (k + 1)) key ∨
              ∃ next ticket, next ≠ attempt ∧ ticket.key = key ∧ SubmittedStart r b k next ticket)))

def NativeDutyGenerationAt (s : RuleRunner.State) (key : EscalationKey) (generation : Nat)
    (res : Admission.Reservation) : Prop :=
  CutoverRunAt s key generation res ∧
    (s.native.drain.ledger (timed s) key.issue).phase = .active .a2 ∧
    (s.native.drain.ledger (timed s) key.issue).epoch = generation

/-- An actual read or departure settles only at the selected edge of
this installed generation. A later generation cannot supply the event. -/
def ResumedNativeDelivery {rules : Rules} (r : Runner rules) (b : Boundary) (installed n : Nat)
    (key : EscalationKey) (duty : DutyId) (generation : Nat) (res : Admission.Reservation) : Prop :=
  RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key ∧
  ((NativeDutyGenerationAt (r.state (n + 1)) key generation res ∧
    ((∃ attempt, AccountableReadDuty r b n duty key attempt) ∨
     ∃ attempt, ActiveDeliveryReader (r.state n) key attempt ∧ DepartedDutyAt r b installed n key duty attempt)) ∨
    ArchitectOwed (r.state n) key ∨
    ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none ∧
      (fleet (r.state n)).hasAdmittedSlot key ∧ WaitDeliveryDebt r b n key duty)

/-- After A2 installs, the exact open debt stays on the installed run and
reservation until native service resumes or the first onward fence. An
onward fence must actually dispose of or install the same debt. -/
def InstalledNativeDutySettlement {rules : Rules} (r : Runner rules) (b : Boundary) (installed : Nat)
    (key : EscalationKey) (duty : DutyId) (generation : Nat) (res : Admission.Reservation)
    (debt : NativeDutyDrain.Debt) : Prop :=
  ∃ next ≥ installed,
    (∀ k, installed ≤ k → k ≤ next →
      NativeDutyGenerationAt (r.state k) key generation res ∧
      DutyOpen (r.state k) key duty ∧
      DutyClock (r.state k) duty = some (debt.since, debt.deadline)) ∧
    (ResumedNativeDelivery r b installed next key duty generation res ∨
      CutoverTerminalExit r next key generation res ∨
      (∃ snapshot,
        (r.state (next + 1)).native.dutyDrain.snapshots (key.issue, generation, duty.native) = some snapshot ∧
        snapshot.key = key ∧ snapshot.since = debt.since ∧ snapshot.deadline = debt.deadline ∧
        DutyModeDispositionAt r next key duty generation next))

/-- A source written after either fence is not an old duty disposition.
The covered compare-and-set installs the next decider with the same
source clock. A1 takes responsibility; A2 must resume or actually hand
on the same debt. -/
def LateDutyCutover {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  ∃ old fence source settled res debt abort owner target,
    fence < source ∧ source < n ∧ n ≤ settled ∧ IssueFenceAt r key.issue old fence owner target ∧
    CutoverRunAt (r.state fence) key old res ∧
    let address : NativeDutyDrain.Address := (key.issue, old, duty.native)
    let generation := if abort then old + 2 else old + 1
    let decider := if abort then owner else target
    r.owner source = .dispatch ∧ ¬ DutyOpen (r.state source) key duty ∧ debt.key = key ∧
    NativeDutyDrain.source (timed (r.state source)) duty.native = none ∧
    NativeDutyDrain.source (timed (r.state (source + 1))) duty.native = some debt ∧
    (∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧
      IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (r.state k).native.dutyDrain.snapshots address = none ∧
      (r.state k).native.dutyDrain.proposals address = none ∧
      (r.state k).native.dutyDrain.dispositions address = none) ∧
    (∀ k, source < k → k ≤ settled + 1 →
      DutyOpen (r.state k) key duty ∧ DutyClock (r.state k) duty = some (debt.since, debt.deadline)) ∧
    CutoverConclusion r settled key.issue (old + 1) owner target abort ∧
    CutoverRunAt (r.state (settled + 1)) key generation res ∧
    (r.state (settled + 1)).native.dutyDrain.dispositions address = none ∧
    (r.state (settled + 1)).native.dutyDrain.successors address = none ∧
    match decider with
    | .a2 => InstalledNativeDutySettlement r b (settled + 1) key duty generation res debt
    | .a1 => ∃ row, (world (r.state (settled + 1))).dispatch.issues key.issue = some row ∧
        row.key key.issue = key ∧ row.modeEpoch = generation ∧ row.stepless = false

/-- Opening during the drain can assign an untabled duty to the installed
legacy decider. The durable source need not be new. A later native
installation ends this exclusion. -/
def LateSourceInstalledInLegacy {rules : Rules} (r : Runner rules) (source n : Nat)
    (key : EscalationKey) (duty : DutyId) (debt : NativeDutyDrain.Debt) : Prop :=
  ∃ fence settled old owner target abort res, fence < source ∧ source < settled ∧ settled < n ∧
    IssueFenceAt r key.issue old fence owner target ∧ CutoverRunAt (r.state fence) key old res ∧
    let address : NativeDutyDrain.Address := (key.issue, old, duty.native)
    (∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1 ∧
      (r.state k).native.dutyDrain.snapshots address = none ∧
      (r.state k).native.dutyDrain.proposals address = none ∧
      (r.state k).native.dutyDrain.dispositions address = none) ∧
    CutoverConclusion r settled key.issue (old + 1) owner target abort ∧
    (if abort then owner else target) = .a1 ∧
    CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res ∧
    NativeDutyDrain.source (timed (r.state (settled + 1))) duty.native = some debt ∧
    (r.state (settled + 1)).native.dutyDrain.dispositions address = none ∧
    (r.state (settled + 1)).native.dutyDrain.successors address = none ∧
    (∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2) ∧
    LegacyDeciderOwns r n key

/-- Dispatch opens this exact duty under the current legacy decider or
during a drain that installs it. A native fence snapshot uses its
separate exact carry disposition instead. -/
def LegacyDutySource {rules : Rules} (r : Runner rules) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  ∃ source < n, ∃ debt,
    r.owner source = .dispatch ∧ debt.key = key ∧
    NativeDutyDrain.source (timed (r.state source)) duty.native = none ∧
    NativeDutyDrain.source (timed (r.state (source + 1))) duty.native = some debt ∧
    DutyOpen (r.state n) key duty ∧ DutyClock (r.state n) duty = some (debt.since, debt.deadline) ∧
    (LegacyDeciderOwns r n key (some source) ∨ LateSourceInstalledInLegacy r source n key duty debt)

/-- The exact duty carried into A1 stays on the same run and reservation
through the reverse drain. Its conclusion either leaves it with A1 or
restores native service for that duty and clock. -/
def LegacyCarriedReverseDrain {rules : Rules} (r : Runner rules) (b : Boundary) (carried n : Nat)
    (key : EscalationKey) (duty : DutyId) (res : Admission.Reservation) (debt : NativeDutyDrain.Debt) : Prop :=
  ∃ fence settled old abort returned, carried < fence ∧ fence < n ∧ n ≤ settled ∧
    IssueFenceAt r key.issue old fence .a1 .a2 ∧ CutoverRunAt (r.state fence) key old res ∧
    (∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue .a1 .a2 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1) ∧
    (∀ k, n ≤ k → k ≤ settled →
      DutyOpen (r.state k) key duty ∧ DutyClock (r.state k) duty = some (debt.since, debt.deadline)) ∧
    CutoverConclusion r settled key.issue (old + 1) .a1 .a2 abort ∧
    CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res ∧
    DutyOpen (r.state (settled + 1)) key duty ∧
    NativeDutyDrain.source (timed (r.state (settled + 1))) duty.native = some returned ∧
    returned.key = key ∧ returned.since = debt.since ∧ returned.deadline = debt.deadline ∧
    (∀ stamp, debt.nudged = some stamp → returned.nudged = some stamp) ∧
    (if abort then LegacyDeciderOwns r (settled + 1) key
      else InstalledNativeDutySettlement r b (settled + 1) key duty (old + 1) res returned)

/-- The native fence had this open duty. The covered switch installed its
recorded carry under A1 before the observation cut. Native responsibility
has not resumed since then, even if this is the first executable cut. -/
def LegacyCarriedDuty {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  ∃ fence settled old res snapshot debt, fence < settled ∧ settled < n ∧
    IssueFenceAt r key.issue old fence .a2 .a1 ∧ CutoverRunAt (r.state fence) key old res ∧
    let address : NativeDutyDrain.Address := (key.issue, old, duty.native)
    (r.state (fence + 1)).native.dutyDrain.snapshots address = some snapshot ∧
    snapshot.key = key ∧ debt.key = key ∧
    debt.since = snapshot.since ∧ debt.deadline = snapshot.deadline ∧
    (∀ stamp, snapshot.nudged = some stamp → debt.nudged = some stamp) ∧
    (∀ k, fence < k → k ≤ settled →
      CutoverRunAt (r.state k) key (old + 1) res ∧
      IssueDrainPhase (r.state k) key.issue .a2 .a1) ∧
    CutoverConclusion r settled key.issue (old + 1) .a2 .a1 false ∧
    DutyFinalAt r settled address ⟨debt, .carry⟩ ∧
    (r.state (settled + 1)).native.dutyDrain.successors address = some ⟨debt, .a1, old + 1⟩ ∧
    NativeDutyDrain.source (timed (r.state (settled + 1))) duty.native = some debt ∧
    (∀ k, settled < k → k ≤ n →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2) ∧
    DutyClock (r.state n) duty = some (debt.since, debt.deadline) ∧
    (LegacyDeciderOwns r n key ∨ LegacyCarriedReverseDrain r b settled n key duty res debt)

/-- If the observation is in a drain, its actual installing edge
determines ownership. An A1 phase tag by itself is not a handoff. -/
def LegacyDeliveryOwnerCut {rules : Rules} (r : Runner rules) (n owned : Nat)
    (key : EscalationKey) (res : Admission.Reservation) : Prop :=
  LegacyDeciderOwns r owned key ∧
  (owned = n ∨
    ∃ fence settled old owner target abort, fence < n ∧ n ≤ settled ∧ owned = settled + 1 ∧
      IssueFenceAt r key.issue old fence owner target ∧ CutoverRunAt (r.state fence) key old res ∧
      (∀ k, fence < k → k ≤ settled →
        CutoverRunAt (r.state k) key (old + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
        ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = old + 1) ∧
      CutoverConclusion r settled key.issue (old + 1) owner target abort ∧
      (if abort then owner else target) = .a1 ∧
      CutoverRunAt (r.state owned) key (if abort then old + 2 else old + 1) res)

/-- Native delivery excludes an exact open duty assigned to A1 at its
last opening or by an exact covered carry. The actual installing edge
and the same run, reservation and source determine that responsibility. -/
def LegacyOwnsDeliveryDuty {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  ∃ entry owned res debt opened openingDebt, entry ≤ owned ∧ n ≤ owned ∧ opened < min entry n ∧
    LegacyDeciderOwns r entry key ∧ LastDutyOpening r opened owned key duty openingDebt ∧
    (LegacyDeciderOwns r entry key (some opened) ∨
      LateSourceInstalledInLegacy r opened entry key duty openingDebt ∨
      LegacyCarriedDuty r b entry key duty) ∧
    LegacyDeliveryOwnerCut r n owned key res ∧
    NativeDutyDrain.source (timed (r.state n)) duty.native = some debt ∧ debt.key = key ∧ res.key = key ∧
    (∀ k, min entry n ≤ k → k ≤ owned →
      res ∈ (fleet (r.state k)).occupied ∧ (timed (r.state k)).current key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).phase ≠ .active .a2) ∧
    (∃ current, NativeDutyDrain.source (timed (r.state owned)) duty.native = some current ∧
      current.key = key ∧ current.since = debt.since ∧ current.deadline = debt.deadline ∧
      ∀ stamp, debt.nudged = some stamp → current.nudged = some stamp)

def LiveDelivery {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key duty attempt, FirstExecutable r n key duty → (world (r.state n)).currentArchitect key attempt →
    ¬ LegacyOwnsDeliveryDuty r b n key duty →
    DeliveryOutcome r b n key duty ∨ LiveDepartedDuty r b n key duty attempt ∨ DutyModeDisposition r n key duty ∨
      LateDutyCutover r b n key duty ∨ LegacyCarriedDuty r b n key duty

def r9A {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  StartProgress r b ∧ ReleaseGap r b ∧ ReadyFrameService r b ∧ WorkSubmission r ∧ OutboxProgress r ∧
  SourceAtomic r b ∧ ReportAtomic r ∧ LiveDelivery r b ∧ FreshDelivery r b

def ExecutableDuty {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) : Prop :=
  let s := r.state n
  PendingGrant r n key ∨
  (ArchitectOwed s key ∧ ∃ m ≥ n, IssueReplaced r m key ∨ LiveRelease r m key ∨
    (JointLaunchAvailability r b (.architect key) →
      ∃ id ticket, SubmittedStart r b m id ticket ∧ ticket.key = key) ∨
    (∃ ask, CurrentWait (r.state m) key ask ∧ (world (r.state m)).dispatch.personAnswers ask = none) ∨
    ArchitectCutoverExit r n m key) ∨
  (∃ id ticket, (timed s).starts id = some ticket ∧ ticket.key = key ∧ (timed s).results id = none ∧
    (world s).daemon.attempts id = some ⟨key, ticket.role, .pending⟩ ∧
    (SettlementDue r b n id ticket → ∃ m ≥ n, StartSettled r b m id ticket)) ∨
  (∃ ask, RegisteredWait s key ask ∧ (world s).dispatch.personAnswers ask = some () ∧
    (WakeResponsibilityEnds r n key ask ∨
      (JointWakeAvailability r n key ask → ∃ m ≥ n, ExactNativeWake r n m key ask))) ∨
  (∃ id req, (fleet s).finalRequests id = some req ∧ req.key = key ∧ (fleet s).finalReplies id = none ∧
    ∃ m ≥ n, Seen r m (.base (.terminal (.answer id))) ∧
      (fleet (r.state m)).finalRequests id = some req ∧ (fleet (r.state m)).finalReplies id = none ∧
      (fleet (r.state (m + 1))).finalReplies id ≠ none) ∨
  (∃ id req, (fleet s).workRequests id = some req ∧ (fleet s).workReplies id = none ∧
    (match req with
      | .deliver report => ∃ a, (world s).agents.reports report = some a ∧ a.key = key
      | .commit _ decision => decision.key = key) ∧
    ∃ m ≥ n, ∃ reply, Seen r m (.base (.work (.answer id))) ∧
      (fleet (r.state m)).workRequests id = some req ∧ (fleet (r.state m)).workReplies id = none ∧
      (fleet (r.state (m + 1))).workReplies id = some reply ∧
      WorkReplyValid (world (r.state m)) (world (r.state (m + 1))) req reply) ∨
  (∃ attempt, (world s).currentArchitect key attempt ∧
    ((∃ id, DutyOpen s key id ∧
        (DeliveryOutcome r b n key id ∨ DepartedDuty r b n key id attempt ∨
          DutyModeDisposition r n key id ∨ LateDutyCutover r b n key id ∨ LegacyCarriedDuty r b n key id)) ∨
      (b.awaitingChoice n key ∧
      ∃ m ≥ n, b.choiceAction m key ∨ IssueReplaced r m key ∨
        LiveRelease r m key ∨
        (ArchitectOwed (r.state m) key ∧ (JointLaunchAvailability r b (.architect key) →
          ∃ k ≥ m, ∃ id ticket, ticket.key = key ∧ id ≠ attempt ∧ SubmittedStart r b k id ticket)))) ∧
    (timed s).current key) ∨
  (∃ id, WorkerOwed s key id ∧ ∃ m ≥ n, IssueReplaced r m key ∨
    (JointLaunchAvailability r b (.worker key id) →
      ∃ ticket, Seen r m (.worker key id) ∧ SubmittedStart r b m id ticket ∧
        ticket.key = key ∧ ticket.role = .worker)) ∨
  PendingChoice r n key

def r9B {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n key x, Working (r.state n) key → (world (r.state n)).dispatch.issues key.issue = some x →
    x.key key.issue = key → x.row.status ≠ .done → (∀ stop, x.stopped = some stop → stop.stopped ≠ key) →
    ExecutableDuty r b n key ∨ LiveRelease r n key ∨
      (∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) ∨
      CutoverOwed r n key ∨ LegacyDeciderOwns r n key) ∧
  KeepPersonWait r b ∧ WakeProgress r b ∧ ParentProgress r b ∧ SilentReplacement r b ∧ WorkerRetention r b

def FinalClose {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  ∀ m ≥ n, ∀ id decision, (world (r.state m)).agents.decisions id ≠ some decision →
    (world (r.state (m + 1))).agents.decisions id = some decision → decision.key ≠ key

def TerminalSafety {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n id req, (fleet (r.state n)).finalRequests id = some req →
    (fleet (r.state n)).finalReplies id = none → (fleet (r.state (n + 1))).finalReplies id = some .committed →
    req.ready (world (r.state n)) ∧ TerminalEffect req (world (r.state (n + 1)))

def r9C {rules : Rules} (r : Runner rules) : Prop :=
  TerminalSafety r ∧ ∀ n id req, (fleet (r.state n)).finalRequests id = some req →
    (fleet (r.state n)).finalReplies id = none →
    ∃ m ≥ n, Seen r m (.base (.terminal (.answer id))) ∧
      (fleet (r.state m)).finalRequests id = some req ∧ (fleet (r.state m)).finalReplies id = none ∧
      (let ready := req.ready (world (r.state m))
       (ready → (fleet (r.state (m + 1))).finalReplies id = some .committed ∧
        TerminalEffect req (world (r.state (m + 1)))) ∧
      (¬ ready → (fleet (r.state (m + 1))).finalReplies id = some .refused ∧
        (fleet (r.state (m + 1))).refusalActs id = some req.key.issue ∧
        ((timed (r.state (m + 1))).current req.key →
          ∃ duty, (timed (r.state (m + 1))).refusalDuties (.terminal id) = some duty ∧ duty.key = req.key)))

def singleOwnership {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n, let s := r.state n; let t := r.state (n + 1); let p := r.owner n
    (∀ f : FleetFact, p ≠ f.owner → (timed t).read f = (timed s).read f) ∧
    (p ≠ .dispatch → t.mode.phase = s.mode.phase ∧ t.mode.epoch = s.mode.epoch ∧
      t.mode.dispositions = s.mode.dispositions ∧ t.mode.process = s.mode.process) ∧
    (∀ id effect, t.mode.effects id = some effect → s.mode.effects id ≠ some effect →
      p = effect.kind.producer) ∧
    (∀ id effect, s.mode.effects id = some effect → t.mode.receipts id ≠ s.mode.receipts id →
      p = effect.kind.consumer) ∧
    (p ≠ .daemon → (t.gap.map fun c => (c.observed, c.connected, c.acknowledged)) =
      (s.gap.map fun c => (c.observed, c.connected, c.acknowledged)) ∧
      (t.request.map RequestTransport.Cursor.receipt) = (s.request.map RequestTransport.Cursor.receipt) ∧
      (t.request.map RequestTransport.Cursor.timedOut) = (s.request.map RequestTransport.Cursor.timedOut)) ∧
    (p ≠ .dispatch → (t.gap.map GapControls.Cursor.published) = (s.gap.map GapControls.Cursor.published)) ∧
    (∀ c d, s.request = some c → t.request = some d → c.wire ≠ d.wire →
      ((r.event n = .request (.publish c.id) ∨
        ∃ reply, r.event n = .request (.replay c.id reply) ∧ d.wire = some reply) ∧
        p = .dispatch ∧ d.wire = (fleet s).workReplies c.id) ∨
      ((r.event n = .request (.receive c.id) ∨ r.event n = .request (.lose c.id)) ∧
        p = .daemon ∧ d.wire = none ∧ (fleet t).workReplies = (fleet s).workReplies)) ∧
    (t.mode.landed ≠ s.mode.landed → ∃ id, r.event n = .mode (.landAuthorizedMerge id) ∧ p = .agent) ∧
    (t.merge ≠ s.merge → ∃ event, r.event n = .merge event) ∧
    (∀ event, r.event n = .merge event → t.fleet = s.fleet ∧ t.mode = s.mode ∧
      t.gap = s.gap ∧ t.request = s.request) ∧
    t.modeIssue = s.modeIssue ∧ (t.request.map RequestTransport.Cursor.id) = (s.request.map RequestTransport.Cursor.id)

def CurrentVerdict (s : RuleRunner.State) (b : Boundary) (n : Nat) (i : IssueId) (x : Issue) : Prop :=
  (world s).dispatch.issues i = some x ∧ x.row.managed = true ∧
  b.blockers n i = some (x.row.basis.revision, true)

def PublishedVerdict (s : RuleRunner.State) (i : IssueId) (x : Issue) : Prop :=
  (fleet s).eligibility i = some ⟨x.row.basis, true⟩

def Candidate (s : RuleRunner.State) (b : Boundary) (n : Nat) (i : IssueId)
    (x : Issue) (route : Admission.Route) : Prop :=
  CurrentVerdict s b n i x ∧ Admission.Issue.route x route ∧ ∀ q ∈ (fleet s).occupied, q.key.issue ≠ i

def Wins (s : RuleRunner.State) (b : Boundary) (i : IssueId) (route : Admission.Route)
    (j : IssueId) (other : Admission.Route) : Prop :=
  let rank := (world s).dispatch.rank
  match rank i, rank j with
  | some a, some c => a < c ∨ (a = c ∧
      (route.tie < other.tie ∨ route.tie = other.tie ∧ b.creationOrder i ≤ b.creationOrder j))
  | some _, none => True
  | none, some _ => False
  | none, none => b.creationOrder i ≤ b.creationOrder j

def NewReservation {rules : Rules} (r : Runner rules) (n : Nat) (res : Admission.Reservation) : Prop :=
  res ∈ (fleet (r.state (n + 1))).occupied ∧ res ∉ (fleet (r.state n)).occupied

def ReserveSafe {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n res, NewReservation r n res →
    (fleet (r.state n)).occupied.length < (fleet (r.state n)).engine.capacity ∧
    (fleet (r.state (n + 1))).grants res.id = some res ∧ ∃ x,
      Candidate (r.state n) b n res.key.issue x res.route ∧
      PublishedVerdict (r.state n) res.key.issue x ∧ x.key res.key.issue = res.key ∧ x.row.basis = res.basis ∧
      ∀ j y other, Candidate (r.state n) b n j y other → Wins (r.state n) b res.key.issue res.route j other

def GrantSafe {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n, (fleet (r.state n)).occupied.length ≤ (fleet (r.state n)).engine.capacity) ∧
  ∀ n id g, (fleet (r.state n)).grantReplies id = none →
    (fleet (r.state (n + 1))).grantReplies id = some (.committed g) →
    ∃ res x, (fleet (r.state n)).grants id = some res ∧ res ∈ (fleet (r.state n)).occupied ∧
      res.id = id ∧ res.route = .needsGrant ∧ x.row.status = .todo ∧ res.basis = x.row.basis ∧
      res.key = x.key res.key.issue ∧ CurrentVerdict (r.state n) b n res.key.issue x ∧
      PublishedVerdict (r.state n) res.key.issue x

def FirstTurnSafe {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n id key role, (world (r.state n)).daemon.attempts id ≠ some ⟨key, role, .running⟩ →
    (world (r.state (n + 1))).daemon.attempts id = some ⟨key, role, .running⟩ →
    (timed (r.state n)).current key ∧ (fleet (r.state n)).hasAdmittedSlot key

def SlotRetention {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n res, res ∈ (fleet (r.state n)).occupied → res ∉ (fleet (r.state (n + 1))).occupied →
    (∃ why, (fleet (r.state n)).grantReplies res.id = some (.refused why)) ∨
    IssueReplaced r n res.key

def SlotDischarge {rules : Rules} (r : Runner rules) : Prop :=
  (∀ n res before after stop, res ∈ (fleet (r.state n)).occupied →
    (world (r.state n)).dispatch.issues res.key.issue = some before →
    (world (r.state (n + 1))).dispatch.issues res.key.issue = some after →
    res.key = before.key res.key.issue → before.stopped ≠ some stop →
    after.stopped = some stop → stop.stopped = res.key → r.owner n = .dispatch →
    ∃ m > n, ∀ k ≥ m, res ∉ (fleet (r.state k)).occupied) ∧
  (∀ n res, res ∈ (fleet (r.state n)).occupied →
    ((∃ reason, (fleet (r.state n)).grantReplies res.id = some (.refused reason)) ∨
      ∃ x, (world (r.state n)).dispatch.issues res.key.issue = some x ∧
        x.closed = some res.key ∧ x.row.status = .done) →
    ∃ m > n, ∀ k ≥ m, res ∉ (fleet (r.state k)).occupied)

def admission {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ReserveSafe r b ∧ GrantSafe r b ∧ FirstTurnSafe r ∧ SlotRetention r ∧ SlotDischarge r

def EpochSafe {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n key id, (Seen r n (.start key id) ∨ Seen r n (.worker key id) ∨
    ((∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key = key) ∧
      (Seen r n (.send id) ∨ Seen r n (.connected id)))) →
    (timed (r.state n)).current key ∧
    (∀ old a, (world (r.state n)).daemon.attempts old = some a → a.key.issue = key.issue →
      a.key.epoch < key.epoch → a.phase = .ended)

def StopFeedWithinBound {rules : Rules} (r : Runner rules) (b : Boundary)
    (n : Nat) (stop : StopReceipt) (arrival : Nat) : Prop :=
  NewStop r n stop ∧ n < arrival ∧ b.stopFeedInput arrival stop ∧
  r.event arrival = .ingress (.stopFeed stop) ∧
  b.stopFeedBound stop.stopped.issue ≤ b.stopLimit stop.stopped.issue ∧
  (timed (r.state arrival)).now ≤ (timed (r.state (n + 1))).now + b.stopFeedBound stop.stopped.issue

def LocalStopClock {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n stop arrival old a, StopFeedWithinBound r b n stop arrival →
    (world (r.state (n + 1))).daemon.attempts old = some a →
    a.key.issue = stop.stopped.issue → a.key.epoch < stop.newEpoch → a.phase ≠ .ended →
    ∀ k ≥ arrival, (∀ m, n < m → m ≤ k →
      (world (r.state m)).daemon.attempts old ≠ some { a with phase := .ended }) →
      (timed (r.state k)).now ≤ (timed (r.state (n + 1))).now + b.stopLimit stop.stopped.issue

def Retirement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  LocalStopClock r b ∧
  ∀ n stop arrival old a, StopFeedWithinBound r b n stop arrival →
    (world (r.state (n + 1))).daemon.attempts old = some a →
    a.key.issue = stop.stopped.issue → a.key.epoch < stop.newEpoch → a.phase ≠ .ended →
    ∃ m > n, (timed (r.state m)).now ≤ (timed (r.state (n + 1))).now + b.stopLimit stop.stopped.issue ∧
      (world (r.state m)).daemon.attempts old = some { a with phase := .ended }

def ReleaseSafe {rules : Rules} (r : Runner rules) : Prop :=
  (∀ n episode, Seen r n (.finishRelease episode) →
    (fleet (r.state n)).release = .active episode ∧
    (∃ actor, (timed (r.state n)).releaseActor = some actor) ∧
    (fleet (r.state (n + 1))).release = .ready episode) ∧
  (∀ n episode, (fleet (r.state n)).release = .active episode →
    (¬ ∃ id, Seen r n (.send id)) ∧
    (¬ ∃ key id, Seen r n (.start key id) ∨ Seen r n (.worker key id)))

def WorkerRequested {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n key attempt, Seen r n (.worker key attempt) ∨
    ((world (r.state (n + 1))).daemon.attempts attempt = some ⟨key, .worker, .running⟩ ∧
      (world (r.state n)).daemon.attempts attempt ≠ some ⟨key, .worker, .running⟩) →
    ∃ req w, (world (r.state n)).dispatch.work key.issue req = some w ∧
      req.runEpoch = key.epoch ∧ w.worker = attempt

def RetrySafe {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n id, r.event n = .request (.retry id) →
    ∃ c, (r.state n).request = some c ∧ c.id = id ∧ c.receipt = none ∧ c.timedOut = true

def RetryCompletes {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n id c duty, (r.state n).request = some c → c.id = id →
    (fleet (r.state n)).workRequests id = some duty → c.timedOut = true → c.receipt = none →
    ∃ k ≥ n, r.event k = .request (.receive id) ∧
      ∃ reply next, (r.state (k + 1)).request = some next ∧ next.id = id ∧
        next.receipt = some reply ∧ (fleet (r.state k)).workReplies id = some reply ∧
        (fleet (r.state k)).workRequests id = some duty

def ReplaySnapshot {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n mark, r.event n = .gap (.reconnect mark) →
    ∃ before after, (r.state n).gap = some before ∧ (r.state (n + 1)).gap = some after ∧
      mark = before.published ∧ after.acknowledged = mark ∧ after.observed = GapControls.Snapshot.read (timed (r.state n))

def ReportCurrent {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n id a, (world (r.state n)).dispatch.recordedReports id = none →
    (world (r.state (n + 1))).dispatch.recordedReports id = some a →
    ∃ x, (world (r.state n)).agents.reports id = some a ∧
      (world (r.state n)).dispatch.issues a.key.issue = some x ∧
      a.key = x.key a.key.issue ∧ (world (r.state n)).reportMayCommit id a x

inductive ActionDisposition where
  | committed | refused | failed | cancelled | obsolete | drained

def ActionScope (s : RuleRunner.State) (issue : IssueId) (key : EscalationKey) : ActionId → Prop
  | .worker req => key = ⟨issue, req.runEpoch⟩
  | .terminal id => ∃ req, (fleet s).finalRequests id = some req ∧ req.key = key ∧ key.issue = issue
  | .ask id => ∃ ask, (world s).agents.personAskIntents id = some ask ∧ ask.key = key ∧ key.issue = issue
  | .cancel id => ∃ a, (world s).daemon.attempts id = some a ∧ a.key = key ∧ key.issue = issue

def WorkerFailureAt {rules : Rules} (r : Runner rules) (b : Boundary) (origin n : Nat)
    (issue : IssueId) (req : V3.RequestKey) (attempt : SessionId) : Prop :=
  ∃ work ticket, (world (r.state origin)).dispatch.work issue req = some work ∧ work.worker = attempt ∧
    (timed (r.state n)).starts attempt = some ticket ∧ ticket.key = ⟨issue, req.runEpoch⟩ ∧
    ticket.role = .worker ∧ (timed (r.state n)).results attempt = none ∧
    (world (r.state (n + 1))).daemon.attempts attempt = some ⟨ticket.key, .worker, .ended⟩ ∧
    ((b.queueExpired n attempt ∧ (timed (r.state n)).sent attempt = none ∧ ticket.dueAt ≤ (timed (r.state n)).now) ∨
     ((timed (r.state n)).sent attempt = some () ∧
      ((Seen r n (.timeout attempt) ∧ (fleet (r.state (n + 1))).engine.failures attempt = some .firstTurnTimedOut) ∨
       (Seen r n (.runtimeRefused attempt) ∧ (fleet (r.state (n + 1))).engine.failures attempt = some .runtimeRefused))))

/-- The authoritative write at the same typed address and fence, not a
proposal or a different effect with the same numeric ID. -/
def NativeRecoveryDrainRecord (before after : RuleRunner.State) (key : EscalationKey)
    (stamp : OpaqueModeDrain.Effect) (result : OpaqueModeDrain.Disposition) : Prop :=
  let address := NativeDrain.address stamp
  let drain := before.native.drain.ledger before.fleet key.issue
  let next := after.native.drain.ledger after.fleet key.issue
  ∃ row old target,
    (world before).dispatch.issues key.issue = some row ∧ row.key key.issue = key ∧
    row.modeEpoch = drain.epoch ∧ drain.phase = .draining old target ∧ stamp.epoch < drain.epoch ∧
    drain.effects address = some stamp ∧ drain.dispositions address = none ∧
    next.epoch = drain.epoch ∧ next.phase = drain.phase ∧
    next.effects address = some stamp ∧ next.dispositions address = some result ∧
    match result with
    | .completed => ∃ received, drain.receipts address = some received ∧ received < drain.epoch
    | .cancelled => drain.receipts address = none
    | .transferred deadline =>
      let clock := before.native.drain.transferTime before.fleet key stamp
      drain.receipts address = none ∧ deadline = clock.clock ∧
      ∃ owedId owed, owedId ≠ stamp.id ∧
        (before.native.drain.rows key.issue).transfers address = none ∧
        (after.native.drain.rows key.issue).transfers address = some owedId ∧
        (world before).dispatch.obligations owedId = none ∧
        (world after).dispatch.obligations owedId = some owed ∧ owed.key = key ∧
        owed.since = clock.since before.fleet.now ∧ clock.permits owed.deadline
    | .grantHandedOver _ => False

def NativeRecoveryDrainSelected (owner : Part) (event : RuleRunner.Event) (issue : IssueId)
    (stamp : OpaqueModeDrain.Effect) (result : OpaqueModeDrain.Disposition) (after : RuleRunner.State) : Prop :=
  let address := NativeDrain.address stamp
  match result with
  | .completed => owner = .dispatch ∧ event = .drain (.complete issue address)
  | .cancelled =>
    (owner = .dispatch ∧ event = .drain (.cancel issue address)) ∨
    (stamp.kind = .start ∧ owner = .daemon ∧ event = .drain (.cancelStart issue stamp.id))
  | .transferred _ =>
    owner = .dispatch ∧ ∃ owed,
      event = .drain (.transfer issue address owed) ∧
      (after.native.drain.rows issue).transfers address = some owed
  | .grantHandedOver _ => False

def NativeRecoveryDrainAt {rules : Rules} (r : Runner rules) (n : Nat)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (result : OpaqueModeDrain.Disposition) : Prop :=
  NativeRecoveryDrainSelected (r.owner n) (r.event n) key.issue stamp result (r.state (n+1)) ∧
    NativeRecoveryDrainRecord (r.state n) (r.state (n+1)) key stamp result

/-- A transfer record is final only when that exact fence installs the
successor obligation, with its recorded lineage, in the installed mode. -/
def NativeRecoveryTransferInstallAt {rules : Rules} (r : Runner rules) (write install : Nat)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) : Prop :=
  let address := NativeDrain.address stamp
  let fence := ((r.state write).native.drain.ledger (r.state write).fleet key.issue).epoch
  ∃ owed record old target abort, write < install ∧
    CutoverConclusion r install key.issue fence old target abort ∧
    ((r.state (write+1)).native.drain.rows key.issue).transfers address = some owed ∧
    ((r.state install).native.drain.rows key.issue).transfers address = some owed ∧
    ((r.state (install+1)).native.drain.rows key.issue).transfers address = some owed ∧
    (world (r.state (write+1))).dispatch.obligations owed = some record ∧
    (world (r.state (install+1))).dispatch.obligations owed = some record ∧
    (r.state (install+1)).native.dutyDrain.inherited (key.issue, fence - 1, .work owed) =
      some (address, ⟨key, record.since, record.deadline, (world (r.state (write+1))).daemon.nudged owed⟩) ∧
    ∃ row, (world (r.state (install+1))).dispatch.issues key.issue = some row ∧
      row.key key.issue = key ∧ row.modeEpoch = (if abort then fence + 1 else fence) ∧
      NativeDrain.issueMode row = (if abort then old else target)

def NativeRecoverySettledBy {rules : Rules} (r : Runner rules) (write observed : Nat)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (result : OpaqueModeDrain.Disposition) : Prop :=
  match result with
  | .transferred _ => ∃ install < observed, NativeRecoveryTransferInstallAt r write install key stamp
  | _ => write < observed

def WorkDecisionDrainAt {rules : Rules} (r : Runner rules) (origin n id : Nat)
    (d : AuthoredDecision) (stamp : OpaqueModeDrain.Effect) (result : OpaqueModeDrain.Disposition) : Prop :=
  origin ≤ n ∧ (world (r.state origin)).agents.decisions id = some d ∧
    (world (r.state n)).agents.decisions id = some d ∧
    NativeDrain.address stamp = (.workDecision, id) ∧ stamp.epoch = d.modeEpoch ∧
    ((r.state origin).native.drain.rows d.key.issue).effects (.workDecision, id) = some stamp ∧
    NativeRecoveryDrainAt r n d.key stamp result ∧
    (result = .completed → (world (r.state n)).dispatch.decided id = some d.work)

def RetainsWorkDecisionDisposition (written observed : RuleRunner.State) (id : Nat)
    (d : AuthoredDecision) (stamp : OpaqueModeDrain.Effect) (result : OpaqueModeDrain.Disposition) : Prop :=
  let old := written.native.drain.rows d.key.issue
  let current := observed.native.drain.rows d.key.issue
  (world observed).agents.decisions id = some d ∧
  current.effects (.workDecision, id) = some stamp ∧
  current.dispositions (.workDecision, id) = some result ∧
  current.transfers (.workDecision, id) = old.transfers (.workDecision, id)

def WorkDecisionDrainedBy {rules : Rules} (r : Runner rules) (m id : Nat)
    (d : AuthoredDecision) : Prop :=
  ∃ origin k stamp result, k < m ∧ WorkDecisionDrainAt r origin k id d stamp result ∧
    NativeRecoverySettledBy r k m d.key stamp result ∧
    RetainsWorkDecisionDisposition (r.state (k+1)) (r.state m) id d stamp result

def RecoveryActionStamp (origin before : RuleRunner.State) (issue : IssueId) (action : ActionId)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) : Prop :=
  key.issue = issue ∧
  match action with
  | .ask id =>
    ∃ ask row, (world origin).agents.personAskIntents id = some ask ∧
      (world before).agents.personAskIntents id = some ask ∧ ask.key = key ∧
      (world origin).dispatch.issues issue = some row ∧ row.key issue = key ∧
      stamp = ⟨id, .personAsk, NativeDrain.issueMode row, row.modeEpoch⟩ ∧
      (origin.native.drain.rows issue).effects (.personAsk, id) = some stamp
  | .terminal id =>
    ∃ req, (fleet origin).finalRequests id = some req ∧ (fleet before).finalRequests id = some req ∧
      req.key = key ∧ NativeDrain.address stamp = (.terminalRequest, id) ∧
      stamp.epoch = (match req with | .close _ _ epoch _ | .stop _ _ epoch _ => epoch) ∧
      (origin.native.drain.rows issue).effects (.terminalRequest, id) = some stamp
  | .worker req =>
    ∃ work ticket, (world origin).dispatch.work issue req = some work ∧
      (world before).dispatch.work issue req = some work ∧ key.epoch = req.runEpoch ∧
      before.fleet.starts work.worker = some ticket ∧ ticket.key = key ∧ ticket.role = .worker ∧
      stamp.id = work.worker ∧ (stamp.kind = .start ∨ stamp.kind = .executionGrant)
  | .cancel _ => False

/-- The typed worker stamp comes from this request's actual worker ticket.
The distinct first-turn grant comes from a later send of that very ticket. -/
def RecoveryWorkerIssuance {rules : Rules} (r : Runner rules) (origin before issue : Nat)
    (action : ActionId) (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) : Prop :=
  match action with
  | .worker req =>
    ∃ work ticket authored row,
      origin ≤ authored ∧ authored < before ∧
      (world (r.state origin)).dispatch.work issue req = some work ∧
      (world (r.state authored)).dispatch.work issue req = some work ∧
      (world (r.state authored)).dispatch.issues issue = some row ∧ row.key issue = key ∧
      Seen r authored (.worker key work.worker) ∧
      (timed (r.state authored)).starts work.worker = none ∧
      (timed (r.state (authored+1))).starts work.worker = some ticket ∧
      (timed (r.state before)).starts work.worker = some ticket ∧
      ticket.key = key ∧ ticket.role = .worker ∧
      (world (r.state (authored+1))).daemon.workerTickets work.worker =
        some ⟨key, req, work, work.worker, row.modeEpoch⟩ ∧
      let start : OpaqueModeDrain.Effect := ⟨work.worker, .start, NativeDrain.issueMode row, row.modeEpoch⟩
      ((r.state (authored+1)).native.drain.rows issue).effects (.start, work.worker) = some start ∧
      (stamp = start ∨
        ∃ send, authored < send ∧ send < before ∧ Seen r send (.send work.worker) ∧
          (timed (r.state send)).starts work.worker = some ticket ∧
          ((r.state send).native.drain.rows issue).effects (.start, work.worker) = some start ∧
          stamp = { start with kind := .executionGrant } ∧
          NativeDrain.captureQueue (r.state send).native.drain (timed (r.state send))
            (timed (r.state (send+1))) (.send work.worker) issue (.executionGrant, work.worker) = some stamp)
  | _ => True

def RecoveryActionDrainAt {rules : Rules} (r : Runner rules) (b : Boundary) (origin n issue : Nat)
    (action : ActionId) : Prop :=
  ∃ write key stamp result, origin ≤ write ∧ write ≤ n ∧
    RecoveryActionStamp (r.state origin) (r.state write) issue action key stamp ∧
    RecoveryWorkerIssuance r origin write issue action key stamp ∧
    NativeRecoveryDrainAt r write key stamp result ∧
    (match result with
      | .transferred _ => NativeRecoveryTransferInstallAt r write n key stamp
      | _ => write = n) ∧
    (result = .completed → ∃ k, origin ≤ k + 1 ∧ k < write ∧ b.actionReceipt k issue action) ∧
    (result ≠ .completed → match action with
      | .ask id => (world (r.state write)).dispatch.personAsks id = none
      | .terminal id => (fleet (r.state write)).finalReplies id ≠ some .committed
      | .worker _ =>
        r.event write = .drain (.cancelStart issue stamp.id) ∨
          NativeDrain.NoLiveStart (timed (r.state write)) issue (.start, stamp.id)
      | _ => True)

/-- Cancelling an authored ask settles that action without publishing the ask.
The source stamp and the later drain address must name the very same ask. -/
def AskDrainCancellation (origin before after : RuleRunner.State) (issue : IssueId) (id : Nat) : Prop :=
  ∃ ask stamp, (world origin).agents.personAskIntents id = some ask ∧
    RecoveryActionStamp origin before issue (.ask id) ask.key stamp ∧
    (world before).dispatch.personAsks id = none ∧
    NativeRecoveryDrainRecord before after ask.key stamp .cancelled

def AskCancellationAt {rules : Rules} (r : Runner rules) (origin n : Nat) (issue : IssueId) (id : Nat) : Prop :=
  r.owner n = .dispatch ∧ r.event n = .drain (.cancel issue (.personAsk, id)) ∧
  AskDrainCancellation (r.state origin) (r.state n) (r.state (n+1)) issue id

def PreTicketWorkerCancelledAt {rules : Rules} (r : Runner rules) (origin n issue : Nat)
    (req : V3.RequestKey) : Prop :=
  origin ≤ n ∧ r.owner n = .dispatch ∧
  ∃ source successor,
    source.decision.request = req ∧
    (world (r.state origin)).dispatch.work issue req = some source.decision.work ∧
    PreTicketCancellationSelects issue source.decision.work.worker source (r.state n) (r.event n) ∧
    let fence := ((r.state n).native.drain.ledger (r.state n).fleet issue).epoch
    ((r.state (n+1)).native.drain.ledger (r.state (n+1)).fleet issue).epoch = fence ∧
    (r.state (n+1)).native.drain.workerCancellations source.decision.work.worker =
      some ⟨source, fence, successor⟩ ∧
    match successor with
    | none => True
    | some id =>
      (world (r.state (n+1))).dispatch.obligations id = some source.clock ∧
      (r.state (n+1)).native.dutyDrain.inherited (issue, fence - 1, .work id) =
        some ((.workDecision, source.obligation), ⟨source.clock.key, source.clock.since, source.clock.deadline, none⟩) ∧
      (source.nudge.isSome → (r.state (n+1)).native.dutyDrain.workerNudges (issue, id) =
        some ⟨source.decision.work.worker, source, fence, none⟩)

def DispositionAt {rules : Rules} (r : Runner rules) (b : Boundary) (origin n : Nat)
    (issue : IssueId) (action : ActionId) : ActionDisposition → Prop
  | .committed => b.actionReceipt n issue action
  | .refused => ∃ id req, action = .terminal id ∧
      (fleet (r.state origin)).finalRequests id = some req ∧ req.key.issue = issue ∧
      (fleet (r.state n)).finalRequests id = some req ∧ (fleet (r.state n)).finalReplies id = none ∧
      Seen r n (.base (.terminal (.answer id))) ∧ ¬ req.ready (world (r.state n)) ∧
      (fleet (r.state (n + 1))).finalReplies id = some .refused ∧
      ((timed (r.state (n + 1))).current req.key →
        ∃ next, (timed (r.state (n + 1))).refusalDuties (.terminal id) = some next ∧ next.key = req.key)
  | .failed => ∃ req attempt, action = .worker req ∧ WorkerFailureAt r b origin n issue req attempt
  | .cancelled =>
      (∃ req work, action = .worker req ∧
        (world (r.state origin)).dispatch.work issue req = some work ∧ b.cancelledStart n work.worker) ∨
      (∃ id, action = .ask id ∧ AskCancellationAt r origin n issue id) ∨
      ∃ req, action = .worker req ∧ PreTicketWorkerCancelledAt r origin n issue req
  | .obsolete => ∃ key, ActionScope (r.state origin) issue key action ∧ IssueReplaced r n key
  | .drained => RecoveryActionDrainAt r b origin n issue action

/-- Allocation and send use the same per-launch joint recovery condition.
The committed request fixes the reserved attempt, and only its actual
issued ticket supplies the later send condition. -/
def RecoveryActionLaunchAvailable {rules : Rules} (r : Runner rules) (b : Boundary)
    (origin : Nat) (issue : IssueId) : ActionId → Prop
  | .worker req => ∀ work, (world (r.state origin)).dispatch.work issue req = some work →
      let key : EscalationKey := ⟨issue, req.runEpoch⟩
      JointLaunchAvailability r b (.worker key work.worker) ∧
      ∀ m ≥ origin, ∀ ticket, ticket.key = key → ticket.role = .worker →
        Seen r m (.worker key work.worker) →
        (∃ mode, (world (r.state (m+1))).daemon.workerTickets work.worker =
          some ⟨key, req, work, work.worker, mode⟩) →
        SubmittedStart r b m work.worker ticket → JointLaunchAvailability r b (.send work.worker ticket)
  | _ => True

def RecoveryRecords {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  SourceAtomic r b ∧ ReportAtomic r ∧
  (∀ n id key d, (world (r.state n)).dispatch.obligations id = some d → d.key = key →
    (∃ m ≥ n, (world (r.state m)).agents.decisions id ≠ none) →
    ∃ m ≥ n, (world (r.state m)).dispatch.decided id ≠ none ∨ IssueReplaced r m key ∨
      (∃ decision, (world (r.state m)).agents.decisions id = some decision ∧
        ∃ req, ((fleet (r.state m)).workRequests req = some (.commit id decision) ∨
          (world (r.state m)).dispatch.workRejections id = some ⟨req, decision⟩) ∧
        (fleet (r.state m)).workReplies req = some .preconditionFailed ∧
        ∃ refusal, (timed (r.state m)).refusalDuties (.work req) = some refusal ∧ refusal.key = key) ∨
      ∃ decision, decision.key = key ∧ WorkDecisionDrainedBy r m id decision) ∧
  (∀ n i id d action, (world (r.state n)).dispatch.obligations id = some d → d.key.issue = i →
    (world (r.state n)).dispatch.decided id ≠ none → b.actionOf i id action →
    (∃ m < n, b.actionIntent m i action) ∨ ∃ m ≥ n, b.actionIntent m i action ∨ IssueReplaced r m d.key) ∧
  (∀ n i action, b.actionIntent n i action →
    RecoveryActionLaunchAvailable r b (n+1) i action →
    ∃ m ≥ n, ∃ disposition, DispositionAt r b (n + 1) m i action disposition) ∧
  (∀ n i req m attempt, b.actionIntent n i (.worker req) → n ≤ m →
    WorkerFailureAt r b (n + 1) m i req attempt →
    let key : EscalationKey := ⟨i, req.runEpoch⟩
    ∃ k ≥ m, IssueReplaced r k key ∨
      ∃ seq id owed, b.failureSequence m attempt = some seq ∧
        b.sourceCommit k = some (.session attempt seq, key, id) ∧
        (world (r.state (k + 1))).dispatch.obligations id = some owed ∧ owed.key = key)

def ParentCurrency {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n key, let s := (fleet (r.state n)).engine; let t := (fleet (r.state (n + 1))).engine
    ((t.owed key ≠ s.owed key ∨ t.decisions key ≠ s.decisions key ∨
      t.parentEffects key ≠ s.parentEffects key) → key.current s.world) ∧
    (t.decisions key = some .stopParent → s.decisions key = none →
      t.parentEffects key = some .stopParent ∧
      ∃ x, t.world.dispatch.issues key.parent.issue = some x ∧
        ∃ receipt, x.stopped = some receipt ∧ receipt.stopped = key.parent) ∧
    (∀ why, t.cancelledChoices key = some why → s.cancelledChoices key = none →
      ¬ key.current s.world ∧ why.matches key s.world)

def ParentReconcile {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ParentProgress r b ∧
  (∀ n key d, (fleet (r.state n)).engine.owed key = some d →
    (fleet (r.state n)).engine.cancelledChoices key = none → (fleet (r.state n)).engine.parentEffects key = none →
    (∀ m ≥ n, ¬ key.current (world (r.state m))) →
    ∃ m ≥ n, ∃ why, (fleet (r.state (m + 1))).engine.cancelledChoices key = some why ∧
      why.matches key (world (r.state m)) ∧
      (∀ current, current.child = key.child → current.parent.issue ≠ key.parent.issue →
        ParentDue (r.state (m + 1)) b current →
        ∃ k > m, (fleet (r.state (k + 1))).engine.owed current ≠ none ∨ ¬ current.current (world (r.state k)))) ∧
  (∀ n key choice, (fleet (r.state n)).engine.decisions key = some choice → key.current (world (r.state n)) →
    ∃ m ≥ n, (fleet (r.state (m + 1))).engine.parentEffects key = some choice ∨
      (∃ why, (fleet (r.state (m + 1))).engine.cancelledChoices key = some why ∧
        why.matches key (world (r.state m))))

def DeadlineStable {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n id d, (world (r.state n)).dispatch.obligations id = some d →
    (world (r.state (n + 1))).dispatch.obligations id = some d

/-- The daemon records receipt of the ordinary end. Distinct terminal,
retire, timeout and autonomous exhaustion edges cannot supply this label. -/
def OrdinaryWorkerEnd {rules : Rules} (r : Runner rules) (b : Boundary) (m id : Nat)
    (key : EscalationKey) (since : Nat) : Prop :=
  (r.event m).capturedFleet = some (.base (.engine (.engine (.attemptEnded id)))) ∧
  r.owner m = .daemon ∧
  (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
  (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩ ∧
  (world (r.state m)).daemon.clocks id = some since ∧
  (world (r.state (m + 1))).daemon.clocks id = (world (r.state m)).daemon.clocks id ∧
  b.workerSpent m id < b.workerBudget key.issue

/-- Credit only the stale-attempt retirement transition of this live worker. -/
def StaleWorkerRetirement {rules : Rules} (r : Runner rules) (m id : Nat) (key : EscalationKey) : Prop :=
  r.event m = .retireOlder id ∧
  (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
  (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩

def WorkerDeadline {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n id key since, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    (world (r.state n)).daemon.clocks id = some since →
    since + b.workerLimit key.issue ≤ (timed (r.state n)).now →
    (∃ m ≥ n, (b.workerActivity m id ∧ ¬ b.stillWorking m id ∧ ¬ b.keepRunning m id) ∨
      IssueReplaced r m key ∨ b.workerExhausted m id ∨ OrdinaryWorkerEnd r b m id key since ∨
      StaleWorkerRetirement r m id key) ∨
    ∃ m obligation, b.sourceCommit m = some (.session id since, key, obligation) ∧
      DutyOpen (r.state (m + 1)) key (.work obligation)) ∧
  (∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerBudget key.issue ≤ b.workerSpent n id →
    ∃ m ≥ n, IssueReplaced r m key ∨
      (b.workerExhausted m id ∧
       (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩) ∨
      StaleWorkerRetirement r m id key) ∧
  (∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerSpent n id ≤ b.workerSpent (n + 1) id ∧
    ((b.stillWorking n id ∨ b.keepRunning n id) → ¬ b.workerActivity n id ∧
      (world (r.state (n + 1))).daemon.clocks id = (world (r.state n)).daemon.clocks id))

def OncePerAction {rules : Rules} (_r : Runner rules) (b : Boundary) : Prop :=
  ∀ n m i a, b.actionReceipt n i a → b.actionReceipt m i a → n = m

def NoticeAt {rules : Rules} (r : Runner rules) (n : Nat) (k : ParentDutyKey)
    (recipient : Part) (target : Option IssueId) : Prop :=
  Seen r n (.base (.engine (.enqueue k))) ∧
    let before := (fleet (r.state n)).engine
    let after := (fleet (r.state (n + 1))).engine
    (recipient = .agent ∧ target = some k.parent.issue ∧ before.pending k = none ∧ after.pending k ≠ none) ∨
    (recipient = .controller ∧ target = none ∧
      after.world.daemon.exhausted = k.child :: before.world.daemon.exhausted)

def RouteNotice {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n k recipient target, NoticeAt r n k recipient target →
    recipient = .agent ∧ target = some k.parent.issue ∧ k.current (world (r.state n))

def Runner.stepWithMerge {rules : Rules} (r : Runner rules) (n : Nat) (other : OpaqueMerge.State) : Prop :=
  ComposedStep (r.policy n) { r.state n with merge := other } (r.sender n)
    (r.owner n) (r.event n) (r.senderEvent n) { r.state (n + 1) with merge := other } (r.sender (n + 1))

-- Compare the full successors on the same runner, including gap, request and
-- mode paths. An external Git observation can vary; Dispatch input cannot.
def NoGitRead {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n, r.owner n = .daemon → (∀ e, r.event n ≠ .merge e) →
    ∀ other, r.stepWithMerge n other

def ParentStop {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n p a stopped, (world (r.state n)).dispatch.issues p = some a →
    (world (r.state (n + 1))).dispatch.issues p = some stopped → stopped.stopped ≠ a.stopped →
    ∀ child row actor, child ≠ p → Descendant (world (r.state n)).dispatch.parents child p →
      (world (r.state n)).dispatch.issues child = some row → row.row.status ≠ .done →
      stopped.stopped = some ⟨a.key p, actor, (a.key p).epoch + 1⟩ →
      (world (r.state (n + 1))).dispatch.issues child = some (row.withStop (row.key child) actor)

def AppliedFleetEffect {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId)
    (id : Nat) (kind : OpaqueModeDrain.Kind) : Prop :=
  let s := r.state n
  let t := r.state (n + 1)
  (kind = .start ∧ ∃ a, (world s).daemon.attempts id = some a ∧ a.key.issue = issue ∧ Seen r n (.send id)) ∨
  (kind = .executionGrant ∧
    ∃ a, (world s).daemon.attempts id = some a ∧ a.key.issue = issue ∧ Seen r n (.connected id)) ∨
  (∃ generation, kind = .admissionGrant generation ∧
    ∃ res grant x, (fleet s).grants id = some res ∧ res.key.issue = issue ∧
      (world s).dispatch.issues issue = some x ∧ x.modeEpoch = generation ∧
      (fleet s).grantReplies id = none ∧ (fleet t).grantReplies id = some (.committed grant)) ∨
  (kind = .reportAcceptance ∧ ∃ report, (world s).dispatch.recordedReports id = none ∧
    (world t).dispatch.recordedReports id = some report ∧ report.key.issue = issue) ∨
  (kind = .workDecision ∧
    ∃ decision transport, (world s).agents.decisions id = some decision ∧ decision.key.issue = issue ∧
      (r.event n).capturedFleet = some (.base (.work (.answer transport))) ∧
      (fleet s).workRequests transport = some (.commit id decision) ∧
      (world s).dispatch.decided id = none ∧ (world t).dispatch.decided id = some decision.work) ∨
  (kind = .terminalRequest ∧
    ∃ req, (fleet s).finalRequests id = some req ∧ req.key.issue = issue ∧
      (r.event n).capturedFleet = some (.base (.terminal (.answer id))) ∧
      (fleet s).finalReplies id = none ∧ (fleet t).finalReplies id = some .committed) ∨
  (kind = .personAsk ∧
    ∃ ask, (world s).dispatch.personAsks id = none ∧
      (world t).dispatch.personAsks id = some ask ∧ ask.key.issue = issue ∧
      (r.event n).capturedFleet = some (.base (.engine (.engine (.commitAsk id))))) ∨
  (∃ wait, kind = .wait wait.deadline ∧ wait.id = id ∧
    (world s).daemon.acceptedWaits issue ≠ some wait ∧ (world t).daemon.acceptedWaits issue = some wait)

/-- A native application is classified at its durable effect address,
not the Work transport request's number or the legacy opaque request kind. -/
theorem appliedTypedReceiptHasCapture {rules : Rules} (r : Runner rules) (n issue id : Nat)
    (kind : OpaqueModeDrain.Kind)
    (typed : kind = .workDecision ∨ kind = .terminalRequest ∨ kind = .personAsk)
    (applied : AppliedFleetEffect r n issue id kind) :
    ∃ event, (r.event n).capturedFleet = some event ∧
      NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue (kind, id) = true := by
  rcases typed with rfl | rfl | rfl
  · simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at applied
    obtain ⟨d, transport, known, scope, label, request, fresh, decided⟩ := applied
    exact ⟨_, label, by simp [NativeDrain.captureCommit, NativeDrain.world, request, known, scope, fresh, decided]⟩
  · simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at applied
    obtain ⟨req, known, scope, label, fresh, committed⟩ := applied
    exact ⟨_, label, by simp [NativeDrain.captureCommit, known, scope, fresh, committed]⟩
  · simp only [AppliedFleetEffect, reduceCtorEq, false_and, true_and, false_or, or_false, exists_false] at applied
    obtain ⟨ask, fresh, committed, scope, label⟩ := applied
    exact ⟨_, label, by simp [NativeDrain.captureCommit, NativeDrain.world, fresh, committed, scope]⟩

#print axioms appliedTypedReceiptHasCapture

/-- The mode compare-and-set passes one outstanding grant generation to the
new decider. It carries the same reservation and canonical reply identity. -/
def GrantHandoverAt {rules : Rules} (r : Runner rules) (n issue id old new : Nat) : Prop :=
  let s := r.state n
  let t := r.state (n + 1)
  r.owner n = .dispatch ∧
  ((∃ epoch target, r.event n = .drain (.finishSwitch issue epoch target) ∧ new = epoch) ∨
    (∃ epoch, r.event n = .drain (.abortSwitch issue epoch) ∧ new = epoch + 1) ∨
    (s.modeIssue = some issue ∧
      ((∃ epoch target, r.event n = .mode (.finishSwitch epoch target) ∧ new = epoch) ∨
       (∃ epoch, r.event n = .mode (.abortSwitch epoch) ∧ new = epoch + 1)))) ∧
  NativeDrain.HeldPendingGrant (timed s) issue id ∧
  (fleet t).occupied = (fleet s).occupied ∧ (world t).daemon.slots = (world s).daemon.slots ∧
  (fleet t).grants id = (fleet s).grants id ∧ (fleet t).grantReplies id = none ∧ old < new ∧
  ((s.native.drain.rows issue).effects (.admissionGrant old, id)).isSome = true ∧
  (s.native.drain.rows issue).receipts (.admissionGrant old, id) = none ∧
  (s.native.drain.rows issue).dispositions (.admissionGrant old, id) = none ∧
  (t.native.drain.rows issue).dispositions (.admissionGrant old, id) = some (.grantHandedOver new) ∧
  (s.native.drain.rows issue).effects (.admissionGrant new, id) = none ∧
  ∃ x, (world t).dispatch.issues issue = some x ∧ x.modeEpoch = new ∧
    (t.native.drain.rows issue).effects (.admissionGrant new, id) =
      some ⟨id, .admissionGrant new, NativeDrain.issueMode x, new⟩

def ModeFence {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n effect, r.event n = .mode (.commit effect) → effect.kind ≠ .mergeAuthorization →
    ∃ issue x, (r.state n).modeIssue = some issue ∧ (world (r.state n)).dispatch.issues issue = some x ∧
      effect.epoch = x.modeEpoch ∧ (r.state n).mode.phase = .active effect.mode ∧
      (r.state (n + 1)).mode.receipts effect.id = some effect.epoch) ∧
  (∀ n epoch target, r.event n = .mode (.finishSwitch epoch target) →
    ∀ id effect, (r.state n).mode.effects id = some effect → effect.kind ≠ .mergeAuthorization →
    ∃ d, (r.state n).mode.dispositions id = some d ∧ (r.state (n + 1)).mode.dispositions id = some d) ∧
  (∀ n id d, r.event n = .mode (.dispose id d) →
    ∃ effect, (r.state n).mode.effects id = some effect ∧
      (effect.kind ≠ .mergeAuthorization → (r.state n).mode.dispositions id = none ∧
        (r.state n).mode.mayDispose effect d ∧ (r.state (n + 1)).mode.dispositions id = some d)) ∧
  (∀ n id a, (Seen r n (.send id) ∨ Seen r n (.connected id)) →
    (world (r.state n)).daemon.attempts id = some a →
    ∃ x, (world (r.state n)).dispatch.issues a.key.issue = some x ∧
      x.stepless = true ∧ x.modeEpoch = b.attemptMode id) ∧
  (∀ n issue effect, b.effectAt n issue effect → effect.kind ≠ .mergeAuthorization →
    ∃ x, (world (r.state n)).dispatch.issues issue = some x ∧
      (b.modeLedger n issue).effects (effect.kind, effect.id) = some effect ∧ effect.epoch = x.modeEpoch ∧
      (b.modeLedger n issue).phase = .active effect.mode ∧
      (b.modeLedger (n + 1) issue).receipts (effect.kind, effect.id) = some effect.epoch) ∧
  (∀ n issue id kind, AppliedFleetEffect r n issue id kind →
    ∃ effect, b.effectAt n issue effect ∧ effect.id = id ∧ effect.kind = kind) ∧
  (∀ n issue a c, (world (r.state n)).dispatch.issues issue = some a →
    (world (r.state (n + 1))).dispatch.issues issue = some c →
    (a.modeEpoch ≠ c.modeEpoch ∨ a.stepless ≠ c.stepless ∨
      ((r.state n).modeIssue = some issue ∧ ∃ epoch target, r.event n = .mode (.finishSwitch epoch target))) →
    (∀ old target, (b.modeLedger (n + 1) issue).phase ≠ .draining old target) →
    ∀ addr effect, (b.modeLedger n issue).effects addr = some effect → effect.kind ≠ .mergeAuthorization →
    (∃ d, (b.modeLedger n issue).nativeDispositions addr = some d ∧
      (b.modeLedger (n + 1) issue).nativeDispositions addr = some d) ∨
    ∃ old new, addr = (.admissionGrant old, effect.id) ∧ GrantHandoverAt r n issue effect.id old new) ∧
  (∀ n issue addr d, (b.modeLedger (n + 1) issue).nativeDispositions addr = some d →
    (b.modeLedger n issue).nativeDispositions addr ≠ some d →
    (b.modeLedger n issue).nativeDispositions addr = none ∧
    ∃ effect, (b.modeLedger n issue).effects addr = some effect ∧
      (match d with
      | .completed => ∃ stamp, (b.modeLedger n issue).receipts addr = some stamp ∧ stamp < (b.modeLedger n issue).epoch
      | .cancelled => (b.modeLedger n issue).receipts addr = none ∧
          (effect.kind = .start →
            (∃ id ticket, id = effect.id ∧ PendingStart (r.state n) id ticket ∧ ticket.key.issue = issue) →
            b.cancelledStart n effect.id)
      | .transferred dl => (b.modeLedger n issue).receipts addr = none ∧
          ∃ obligation owed, b.drainTransfer n issue addr obligation ∧
            (world (r.state n)).dispatch.obligations obligation = none ∧
            (world (r.state (n + 1))).dispatch.obligations obligation = some owed ∧ owed.key.issue = issue ∧
            dl = ((r.state n).native.drain.transferTime (timed (r.state n)) owed.key effect).clock ∧
            (∀ deadline, dl = some deadline → owed.deadline = deadline)
      | .grantHandedOver new => ∃ old, addr = (.admissionGrant old, effect.id) ∧
          GrantHandoverAt r n issue effect.id old new)) ∧
  (∀ n issue id, b.cancelledStart n id →
    (∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key.issue = issue) →
    ∃ x effect, (world (r.state n)).dispatch.issues issue = some x ∧
      (b.modeLedger n issue).effects (.start, id) = some effect ∧
      ((effect.epoch = x.modeEpoch ∧ (b.modeLedger n issue).phase = .active effect.mode) ∨
       (b.modeLedger (n + 1) issue).nativeDispositions (.start, id) = some .cancelled))

def IndependentPass (b : Boundary) : Prop :=
  ∀ n issue pr revision, b.trainApproved n issue pr revision →
    (∃ task, b.implementationTask issue pr revision task) ∧
    ∀ task, b.implementationTask issue pr revision task →
      ∃ verifier, b.taskPass n issue pr revision task verifier ∧
        ¬ b.taskImplementer issue pr revision task verifier

def TrainAvailable (b : Boundary) : Prop :=
  ∀ n issue pr rev, b.trainApproved n issue pr rev →
    ∃ m ≥ n, ∃ result, b.trainOutcome m issue pr rev = some result

def FinalizedDelivery {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n issue before after pr, (world (r.state n)).dispatch.issues issue = some before →
    (world (r.state (n + 1))).dispatch.issues issue = some after →
    before.closeBasis.deliveryResults pr ≠ some .mergedIntoProtectedBase →
    after.closeBasis.deliveryResults pr = some .mergedIntoProtectedBase →
    ∃ m ≤ n, ∃ rev, b.deliveryRevision n issue pr = some rev ∧
      b.finalizedRecorded m issue pr rev .landedProtected ∧
      ∃ k ≤ m, b.trainOutcome k issue pr rev = some .landedProtected

def OpaqueTrain {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  IndependentPass b ∧ FinalizedDelivery r b ∧
  (TrainAvailable b → ∀ n issue pr rev, b.trainApproved n issue pr rev →
    ∃ m ≥ n, ∃ result, b.finalizedRecorded m issue pr rev result ∧
      (∃ k, n ≤ k ∧ k ≤ m ∧ b.trainOutcome k issue pr rev = some result) ∧
      ∃ published ≥ m, b.finalizedPublished published issue pr rev result)

abbrev Scenario (rules : Rules) := Runner rules → Boundary → Prop

def ReleaseOperatorService {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n episode, (fleet (r.state n)).release = .active episode →
    (r.state n).native.releaseEnds episode = none →
    ∃ m ≥ n, (fleet (r.state m)).release = .active episode ∧
      r.event m = .releaseEndInput episode

def Temporal {rules : Rules} (r : Runner rules) : Prop :=
  DaemonService r ∧ DispatchService r ∧ EnvoyService r ∧ ClockRuns r ∧ ReleaseOperatorService r

inductive Input where
  | ready (attempt : SessionId)
  | personAnswer (ask recipient : Nat)
  | dutyTaken (duty : DutyId) (attempt : SessionId)
  | stopFeed (receipt : StopReceipt)
  | trainResult (issue : IssueId) (pr revision : Nat) (result : TrainResult)
  | eligibility (verdict : RuleRunner.EligibilityVerdict)
  | pass (issue : IssueId) (pr revision task verifier : Nat)
  | retract (issue : IssueId) (pr revision task verifier : Nat)
  | trainCandidate (issue : IssueId) (pr revision check : Nat)
  | selectedDelivery (issue : IssueId) (pr revision : Nat)
  | observedOpenDelivery (issue : IssueId) (pr revision : Nat)
  | heartbeat (attempt : SessionId)
  | implementation (issue : IssueId) (pr revision task author : Nat)
  | releaseBegin (episode : Nat) | releaseEnd (episode : Nat)
  | releaseQueued (episode : Nat) (actor : ReleaseActor)
  | wireLoss (request : Nat)
  | workReplyReplay (request : Nat) (reply : WorkReply)
  | replyLoss (request : RequestRef)
  | senderAccepted (request : RequestRef)
  | silence (request : RequestRef)
  | retain (obligation : Nat) (record : RetentionRecord)
  | cancel (issue : IssueId) (attempt : SessionId)
  | agent (event : TimedFleet.Event)
  | controller (event : TimedFleet.Event)
  | disconnect
  | dispatch (event : TimedFleet.Event)

abbrev Limits := NativeTiming.Limits

structure InputTrace where
  script : Nat → Option Input
  arrival : Nat → Option Nat
  limits : Limits
def InputTrace.at (input : InputTrace) (n : Nat) : Option Input :=
  (input.arrival n).bind input.script

/- Invalid and repeated intake has the same raw label as successful intake.
The after-state, not this label, records whether the event took effect. -/
def nativeInputAt : RuleRunner.Event → Option Input
  | .queueRelease episode actor => some (.releaseQueued episode actor)
  | .request (.replay id reply) => some (.workReplyReplay id reply)
  | .dutyInput (.work id) attempt | .discardDutyInput (.work id) attempt => some (.dutyTaken (.work id) attempt)
  | .dutyInput (.refusal id) attempt | .discardDutyInput (.refusal id) attempt => some (.dutyTaken (.refusal id) attempt)
  | .dutyInput (.parent id) attempt | .discardDutyInput (.parent id) attempt => some (.dutyTaken (.parent id) attempt)
  | .trainInput (.outcome key result) =>
      some (.trainResult key.issue key.pr key.revision (TrainResult.ofNative result))
  | .trainInput (.implementation key task author) =>
      some (.implementation key.issue key.pr key.revision task author)
  | .trainInput (.pass key task verifier) => some (.pass key.issue key.pr key.revision task verifier)
  | .trainInput (.retract key task verifier) => some (.retract key.issue key.pr key.revision task verifier)
  | .trainInput (.candidate key check) => some (.trainCandidate key.issue key.pr key.revision check)
  | .trainInput (.select key) => some (.selectedDelivery key.issue key.pr key.revision)
  | .trainInput (.observeOpen key) => some (.observedOpenDelivery key.issue key.pr key.revision)
  | .eligibility verdict => some (.eligibility verdict)
  | _ => none

def Input.isNativeIntake : Input → Prop
  | .dutyTaken .. | .trainResult .. | .implementation .. | .pass .. | .retract ..
  | .trainCandidate .. | .selectedDelivery .. | .observedOpenDelivery ..
  | .releaseQueued .. | .workReplyReplay .. | .eligibility .. => True
  | _ => False

def NativeInputsFit {rules : Rules} (r : Runner rules) (input : InputTrace) : Prop :=
  (∀ n entry, nativeInputAt (r.event n) = some entry → input.at n = some entry) ∧
  (∀ n entry, entry.isNativeIntake → input.at n = some entry → nativeInputAt (r.event n) = some entry)

def ResponseInput : Input → Prop
  | .ready _ | .senderAccepted _ | .dutyTaken .. | .stopFeed _ => True
  | _ => False

def DispatchCommand : TimedFleet.Event → Prop
  | .base (.engine (.engine (.create _))) | .base (.engine (.engine (.reparented _)))
  | .base (.engine (.engine (.resumed _))) | .base (.engine (.engine (.modeFenced _))) => True
  | .base (.admission (.stopWaiting _)) => True
  | _ => False

def FitsInputs {rules : Rules} (r : Runner rules) (input : InputTrace) : Prop :=
  NativeInputsFit r input ∧
  (∀ n id, input.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
  (∀ n stop, input.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
  (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, input.at k = some (.ready id)) ∧
  (∀ n ask, Seen r n (.base (.engine (.engine (.answerAsk ask)))) →
    ∃ a, (world (r.state n)).dispatch.personAsks ask = some a ∧ input.at n = some (.personAnswer ask a.recipient)) ∧
  (∀ n e, Seen r n (.beginRelease e) → input.at n = some (.releaseBegin e) ∨
    ∃ m < n, ∃ actor, input.at m = some (.releaseQueued e actor) ∧
      (r.state n).native.pendingRelease = some (e, actor) ∧
      (timed (r.state (n + 1))).releaseActor = some actor) ∧
  (∀ n e, input.at n = some (.releaseEnd e) ↔ r.event n = .releaseEndInput e) ∧
  (∀ n id, r.event n = .request (.lose id) → input.at n = some (.wireLoss id)) ∧
  (∀ n, r.event n = .gap .disconnect → input.at n = some .disconnect) ∧
  (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e → input.at n = some (.agent e)) ∧
  (∀ n req, r.senderEvent n = some (.arrive req) → input.at n = some (.senderAccepted req)) ∧
  (∀ n req, r.senderEvent n = some (.lose req) → input.at n = some (.replyLoss req)) ∧
  (∀ n req, r.senderEvent n = some (.silence req) → input.at n = some (.silence req)) ∧
  (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e → input.at n = some (.controller e)) ∧
  (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → input.at n = some (.dispatch e)) ∧
  (∀ index command, input.script index = some command → ¬ ResponseInput command →
    ∃ n, input.arrival n = some index) ∧
  (∀ n index, input.arrival n = some index → input.script index ≠ none) ∧
  (∀ n m i j, n < m → input.arrival n = some i → input.arrival m = some j → i < j) ∧
  (r.state 0).native.limits = some input.limits

private def configuredIdle (limits : Limits) (merge : OpaqueMerge.State) : Runner Original where
  state n := {
    fleet := { fleet := { engine := { world := {} } }, now := n }
    merge
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some limits } }
  owner _ := .daemon
  event _ := .fleet .tick
  sender _ := {}
  senderEvent _ := none
  valid n := by
    let s : RuleRunner.State := {
      fleet := { fleet := { engine := { world := {} } }, now := n }
      merge
      mode := OpaqueModeDrain.initial .a2
      native := { limits := some limits } }
    let t := { s.fleet with now := s.fleet.now + 1 }
    have move : RuleRunner.Step Original s .daemon (.fleet .tick) { s with
        fleet := t
        native := s.native.captureFleet s.fleet .tick t } :=
      .fleet _ (.native (.tick _)) (by intro _ impossible; cases impossible)
        rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩
        (NativeDrain.permitsBlank .tick (fun _ x found => ⟨x, found, rfl, rfl⟩))
    have idleMeter : NativeTiming.meters { fleet := { engine := { world := {} } }, now := n }
        (fun _ => 0) (n + 1) = fun _ => 0 := by
      funext id
      rfl
    refine ⟨?_, rfl, Or.inr (Or.inl trivial)⟩
    simpa [s, t, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet,
      NativeDrain.captureBlank (e := .tick) .tick, NativeDuties.State.captureFleet,
      NativeChoice.observesFleet, idleMeter] using move

theorem everyConfigurationCanBoot (limits : Limits) (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, ∃ input, Boots r ∧ FitsInputs r input ∧ r.limits = limits := by
  refine ⟨configuredIdle limits merge, ⟨fun _ => none, fun _ => none, limits⟩, ?_, ?_, rfl⟩
  · refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    · simp [configuredIdle]
    · simp [configuredIdle]
  · simp [FitsInputs, NativeInputsFit, nativeInputAt, configuredIdle, InputTrace.at, Seen,
      timedEvent, RuleRunner.Event.capturedFleet]

-- A script cannot attach a ready frame to an unrelated fleet event.
example {rules : Rules} {r : Runner rules} {input : InputTrace} {n id}
    (fits : FitsInputs r input) (ready : input.at n = some (.ready id)) :
    timedEvent (r.event n) = none := by
  rw [(fits.2.1 n id).mp ready]
  rfl

theorem fittedNativeIntake {rules : Rules} (r : Runner rules) (input : InputTrace)
    (fits : FitsInputs r input) (n : Nat) (entry : Input) (typed : entry.isNativeIntake) :
    input.at n = some entry ↔ nativeInputAt (r.event n) = some entry :=
  ⟨fits.1.2 n entry typed, fits.1.1 n entry⟩

theorem fittedEligibility {rules : Rules} (r : Runner rules) (input : InputTrace)
    (fits : FitsInputs r input) (n : Nat) (verdict : RuleRunner.EligibilityVerdict) :
    input.at n = some (.eligibility verdict) ↔ r.event n = .eligibility verdict := by
  rw [fittedNativeIntake r input fits n (.eligibility verdict) trivial]
  generalize r.event n = event
  cases event <;> simp [nativeInputAt]
  case dutyInput duty _ => cases duty <;> simp
  case discardDutyInput duty _ => cases duty <;> simp
  case trainInput event => cases event <;> simp
  case request event => cases event <;> simp

theorem fittedWorkReplyReplay {rules : Rules} (r : Runner rules) (input : InputTrace)
    (fits : FitsInputs r input) (n id : Nat) (reply : WorkReply) :
    input.at n = some (.workReplyReplay id reply) ↔ r.event n = .request (.replay id reply) := by
  rw [fittedNativeIntake r input fits n (.workReplyReplay id reply) trivial]
  generalize r.event n = event
  cases event <;> simp [nativeInputAt]
  case dutyInput duty _ => cases duty <;> simp
  case discardDutyInput duty _ => cases duty <;> simp
  case trainInput event => cases event <;> simp
  case request event => cases event <;> simp

#print axioms fittedWorkReplyReplay

theorem Runner.ingressAt {rules : Rules} (r : Runner rules) (n : Nat) (event : RuleRunner.Ingress)
    (taken : r.event n = .ingress event) :
    RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (.ingress event) (r.state (n + 1)) := by
  have step := r.valid n
  cases selected : r.senderEvent n with
  | none =>
    rw [selected, taken] at step
    exact step.1
  | some action =>
    have impossible := ((r.senderLabelAt n action).mp selected).symm.trans taken
    cases impossible

def ActualSenderReceipt {rules : Rules} (r : Runner rules) (n : Nat) (req : RequestRef) : Option ReplyPayload :=
  match req with
  | .work id =>
    match r.event n, (r.state (n + 1)).request with
    | .request (.receive got), some c =>
      if got = id ∧ c.id = id then c.receipt.map .work else none
    | _, _ => none
  | _ => if r.senderEvent n = some (.receive req) then (r.sender (n + 1)).reply req else none

theorem actualNonWorkReceipt {rules : Rules} (r : Runner rules) (n : Nat)
    (req : RequestRef) (reply : ReplyPayload) (nonWork : ∀ id, req ≠ .work id) :
    ActualSenderReceipt r n req = some reply ↔ r.event n = .sender (.receive req) ∧
      DurableReply (r.state n) req = some reply := by
  have projection : ActualSenderReceipt r n req =
      if r.senderEvent n = some (.receive req) then (r.sender (n + 1)).reply req else none := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | grant _ | terminal _ | parent _ => rfl
  rw [projection]
  by_cases tagged : r.senderEvent n = some (.receive req)
  · obtain ⟨event, _, step⟩ := (r.senderMoveAt n (.receive req)).mp tagged
    rw [ite_eq_left tagged, step.receivesDurable.2.2.1]
    simp [event]
  · rw [ite_eq_right tagged]
    constructor
    · intro h
      cases h
    · rintro ⟨event, _⟩
      exact (tagged ((r.senderLabelAt n (.receive req)).mpr event)).elim

private noncomputable def selectObserved {α : Type} (p : α → Prop) : Option α := by
  classical
  exact if h : ∃ a, p a then some (Classical.choose h) else none

private def latest {α : Type} (atStep : Nat → Option α) : Nat → Option α
  | 0 => none
  | n + 1 => (atStep n).orElse fun _ => latest atStep n
def IssueMode (x : Issue) : OpaqueModeDrain.Mode := if x.stepless then .a2 else .a1

/-- A native queue row is observed from the author, not stamped from issue
    mode at consumption. Starts and admission use their first durable row. -/
def NativeModeQueue {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId)
    (effect : OpaqueModeDrain.Effect) : Prop :=
  let s := r.state n
  let t := r.state (n + 1)
  let id := effect.id
  ∃ x, (world s).dispatch.issues issue = some x ∧ effect.mode = IssueMode x ∧
    (match effect.kind with
     | .start => effect.epoch = x.modeEpoch ∧
         ∃ ticket, StartWritten r n id ticket ∧ ticket.key.issue = issue
     | .admissionGrant generation =>
         effect.epoch = x.modeEpoch ∧ generation = effect.epoch ∧
           ∃ res, (fleet s).grants id = none ∧ (fleet t).grants id = some res ∧ res.key.issue = issue
     | .executionGrant =>
         ∃ a before ticket, (world s).daemon.attempts id = some a ∧ a.key.issue = issue ∧
           StartSent r n id a.key ∧ before < n ∧ StartWritten r before id ticket ∧
           ∃ author, (world (r.state before)).dispatch.issues issue = some author ∧
             effect.mode = IssueMode author ∧ effect.epoch = author.modeEpoch
     | .reportAcceptance => ∃ a, (world s).agents.reports id = none ∧ (world t).agents.reports id = some a ∧
         a.key.issue = issue ∧ effect.epoch = a.modeEpoch
     | .workDecision =>
         ∃ a, (r.event n).capturedFleet = some (.base (.engine (.engine (.workDecided id)))) ∧
           (world s).agents.decisions id = none ∧ (world t).agents.decisions id = some a ∧
           a.key.issue = issue ∧ effect.epoch = a.modeEpoch
     | .personAsk =>
         effect.epoch = x.modeEpoch ∧ ∃ ask actor,
           (r.event n).capturedFleet = some (.base (.engine (.engine (.authorAsk id actor)))) ∧
           (world s).agents.personAskIntents id = none ∧ (world t).agents.personAskIntents id = some ask ∧
           ask.key.issue = issue ∧ ask.key = x.key issue
     | .terminalRequest =>
         ∃ req, (r.event n).capturedFleet = some (.base (.terminal (.submit id))) ∧
           (fleet s).finalRequests id = none ∧ (fleet t).finalRequests id = some req ∧
           req.key.issue = issue ∧ effect.epoch = (match req with
             | .close _ _ epoch _ | .stop _ _ epoch _ => epoch)
     | .wait deadline => effect.epoch = x.modeEpoch ∧ ∃ w,
         w.id = id ∧ w.key.issue = issue ∧ w.deadline = deadline ∧
         (world s).agents.waitRequests issue ≠ some w ∧ (world t).agents.waitRequests issue = some w
     | .request | .mergeAuthorization => False)

def ModeQueueAt {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId)
    (effect : OpaqueModeDrain.Effect) : Prop :=
  NativeModeQueue r n issue effect ∨
  (∃ old new x, GrantHandoverAt r n issue effect.id old new ∧
    (world (r.state (n + 1))).dispatch.issues issue = some x ∧
    effect = ⟨effect.id, .admissionGrant new, NativeDrain.issueMode x, new⟩) ∨
    ((r.state n).modeIssue = some issue ∧ r.event n = .mode (.queue effect))

def ModeCommitAt {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId)
    (effect : OpaqueModeDrain.Effect) : Prop :=
  ((r.state n).modeIssue = some issue ∧ r.event n = .mode (.commit effect)) ∨
  (AppliedFleetEffect r n issue effect.id effect.kind ∧
    ∃ m < n, ModeQueueAt r m issue effect ∧
      ∀ k later, m < k → k < n → ModeQueueAt r k issue later →
        later.id ≠ effect.id ∨ later.kind ≠ effect.kind)

def CapturedModeCommit {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId)
    (effect : OpaqueModeDrain.Effect) : Prop :=
  let before := (r.state n).native.drain.rows issue
  let after := (r.state (n + 1)).native.drain.rows issue
  let addr := NativeDrain.address effect
  (∃ e, (r.event n).capturedFleet = some e ∧
    NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n + 1))) e issue addr = true) ∧
  before.effects addr = some effect ∧ before.receipts addr = none ∧ after.receipts addr = some effect.epoch

noncomputable def ProjectedModeLedger {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId) : IssueModeLedger :=
  let s := r.state n
  let attached := s.modeIssue == some issue
  let row := (world s).dispatch.issues issue
  let native := s.native.drain.ledger s.fleet issue
  if s.native.limits.isSome then {
    phase := native.phase
    epoch := native.epoch
    process := native.process
    dispositions := if attached then s.mode.dispositions else fun _ => none
    landed := if attached then s.mode.landed else fun _ => none
    effects := native.effects
    receipts := native.receipts
    nativeDispositions := native.dispositions }
  else
  { phase := if attached then s.mode.phase else .active ((row.map IssueMode).getD .a2)
    epoch := if attached then s.mode.epoch else (row.map Issue.modeEpoch).getD 0
    process := if attached then s.mode.process else .running
    dispositions := if attached then s.mode.dispositions else fun _ => none
    landed := if attached then s.mode.landed else fun _ => none
    effects := fun (kind, id) => latest (fun k =>
      selectObserved fun effect => effect.id = id ∧ effect.kind = kind ∧ ModeQueueAt r k issue effect) n
    nativeDispositions := fun (kind, id) => latest (fun k =>
      match r.event k, (r.state k).mode.effects id with
      | .mode (.dispose got d), some effect =>
        if (r.state k).modeIssue = some issue ∧ got = id ∧ effect.kind = kind then some d else none
      | _, _ => none) n
    receipts := fun (kind, id) => latest (fun k =>
      (selectObserved fun effect => effect.id = id ∧ effect.kind = kind ∧ ModeCommitAt r k issue effect).bind
        fun _ => ((world (r.state k)).dispatch.issues issue).map Issue.modeEpoch) n }

/-- Exhaustion is the fresh durable disposition of this exact running worker.
Either the autonomous handler or the worker's actual end may write it. -/
def WorkerExhaustedAt {rules : Rules} (r : Runner rules) (n id : Nat) : Prop :=
  ∃ key, (r.state n).native.workers.exhausted id = none ∧
    (r.state (n + 1)).native.workers.exhausted id = some key ∧
    (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
    (world (r.state (n + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩

def ActualReport {rules : Rules} (r : Runner rules) (n id : Nat) (key : EscalationKey) (owed : Nat) : Prop :=
  ∃ a : AuthoredReport, (world (r.state n)).dispatch.recordedReports id = none ∧
    (world (r.state (n + 1))).dispatch.recordedReports id = some a ∧ a.key = key ∧ a.obligation = owed

def ActualCommit {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId) : ActionId → Prop
  | .worker req => (world (r.state n)).workerDispatchAt (world (r.state (n + 1))) issue req
  | .terminal id => ∃ req, (fleet (r.state n)).finalRequests id = some req ∧ req.key.issue = issue ∧
      Seen r n (.base (.terminal (.answer id))) ∧ (fleet (r.state n)).finalReplies id = none ∧
      (fleet (r.state (n + 1))).finalReplies id = some .committed ∧ TerminalEffect req (world (r.state (n + 1)))
  | .ask id => ∃ ask, (world (r.state n)).dispatch.personAsks id = none ∧
      (world (r.state (n + 1))).dispatch.personAsks id = some ask ∧ ask.key.issue = issue
  | .cancel _ => False

def BasisWritten {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  r.owner n = .dispatch ∧ Seen r n (.base (.engine (.engine (.basisRecorded key.issue)))) ∧
    ∃ x, (world (r.state (n + 1))).dispatch.issues key.issue = some x ∧ x.key key.issue = key

def CommitTrainApproval {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (issue : IssueId) (pr rev : Nat) : Prop :=
  ∃ m ≤ n, ∃ check before after, input.at m = some (.trainCandidate issue pr rev check) ∧
    (world (r.state n)).dispatch.issues issue = some before ∧
    (world (r.state (n + 1))).dispatch.issues issue = some after ∧ BasisWritten r n (before.key issue) ∧
    before.closeBasis.results ⟨check, rev⟩ ≠ some .holds ∧ after.closeBasis.results ⟨check, rev⟩ = some .holds

def CausalInputs {rules : Rules} (r : Runner rules) (input : InputTrace) : Prop :=
  FitsInputs r input ∧
  (∀ n id, r.event n = .ingress (.ready id) → ∃ m < n, ∃ key, StartSent r m id key) ∧
  (∀ n stop, r.event n = .ingress (.stopFeed stop) → ∃ m < n, NewStop r m stop) ∧
  (∀ n req, input.at n = some (.senderAccepted req) → ∃ m ≤ n, DurableReply (r.state m) req ≠ none)

def ActionIntentAt {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId) : ActionId → Prop
  | .worker req => (world (r.state n)).dispatch.work issue req = none ∧
      (world (r.state (n + 1))).dispatch.work issue req ≠ none
  | .terminal id => (fleet (r.state n)).finalRequests id = none ∧
      ∃ req, (fleet (r.state (n + 1))).finalRequests id = some req ∧ req.key.issue = issue
  | .ask id => (world (r.state n)).agents.personAskIntents id = none ∧
      ∃ ask, (world (r.state (n + 1))).agents.personAskIntents id = some ask ∧ ask.key.issue = issue
  | .cancel _ => False

def CancelledStartAt {rules : Rules} (r : Runner rules) (n : Nat) (id : SessionId) : Prop :=
  r.event n = .mode (.dispose id .cancelled) ∧
    ∃ issue effect ticket, (r.state n).modeIssue = some issue ∧
      (r.state n).mode.effects id = some effect ∧ effect.kind = .start ∧
      (timed (r.state n)).starts id = some ticket ∧ ticket.key.issue = issue ∧
      (timed (r.state n)).pending id ticket ∧
      (r.state (n + 1)).mode.dispositions id = some .cancelled ∧
      (world (r.state (n + 1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩

/-- Every field is fixed by the inputs and the composed execution.
    Absent native effects are not supplied by the theorem's caller. -/
noncomputable def project {rules : Rules} (r : Runner rules) (input : InputTrace) : Boundary := by
  classical
  let eligibility := fun n issue => latest (fun m => match input.at m with
    | some (.eligibility verdict) => if verdict.issue = issue then
        some ((verdict.eligibility.basis.revision, verdict.eligibility.blockersHold), verdict.source) else none
    | _ => none) (n + 1)
  let author := fun issue pr rev task who => ∃ n,
    (r.state n).native.finalization.isImplementer ⟨issue, pr, rev⟩ task who
  exact {
    blockers := fun n i => (eligibility n i).map Prod.fst
    verdictSource := fun n i => (eligibility n i).map Prod.snd
    creationOrder := fun i => (selectObserved fun ordinal => ∃ n,
      Seen r n (.base (.engine (.engine (.create i)))) ∧
      (world (r.state (n + 1))).dispatch.creationOrdinals i = some ordinal).getD 0
    runtimeReady := fun n id => r.event n = .ingress (.ready id)
    deliveryReceipts := fun n duty attempt =>
      r.event n = .dutyInput duty.native attempt ∧
      NativeDuties.deliveryReceipt (r.state n).native.duties (r.state (n + 1)).native.duties duty.native attempt
    sourceCommit := fun n => match r.event n with
      | .workerDueSource event =>
        (WorkerDueSource.sourceCommit event (r.state (n + 1)).native.workerSources).map
          fun ((attempt, sequence), key, id) => (.session attempt sequence, key, id)
      | .duties event =>
        (NativeDuties.sourceCommit event (r.state (n + 1)).native.duties).map
          fun (source, key, id) => (SourceId.ofNative source, key, id)
      | _ => selectObserved fun (source, key, owed) =>
        ∃ report, source = .report report ∧ ActualReport r n report key owed
    failureSequence := fun n id =>
      NativeDuties.failureSequenceAt (r.state n).native.duties (r.state (n + 1)).native.duties id
    actionOf := fun i id act => ∃ n, NativeDuties.ActionOf (timed (r.state n)) i id act.native
    actionIntent := ActionIntentAt r
    actionReceipt := ActualCommit r
    queueExpired := fun n id => r.event n = .queueExpired id
    cancelledStart := fun n id => ∃ issue, r.event n = .drain (.cancelStart issue id)
    attemptMode := fun id => (selectObserved fun epoch => ∃ n ticket x, StartWritten r n id ticket ∧
      (world (r.state n)).dispatch.issues ticket.key.issue = some x ∧ x.modeEpoch = epoch).getD 0
    admissionLimit := r.limits.admission
    failureLimit := r.limits.failure
    replaceLimit := r.limits.replace
    stopLimit := r.limits.stop
    stopFeedBound := r.limits.stopFeed
    stopFeedInput := fun n s => r.event n = .ingress (.stopFeed s)
    workerLimit := r.limits.worker
    workerActivity := fun n id => (world (r.state n)).daemon.clocks id ≠ (world (r.state (n + 1))).daemon.clocks id
    keepRunning := fun n id => ∃ obligation record,
      r.event n = .workerClock (.retain obligation record) ∧ record.worker = id
    workerBudget := r.limits.workerBudget
    workerSpent := fun n id => (r.state n).native.spent id
    workerExhausted := WorkerExhaustedAt r
    retained := fun n id => match r.event n with
      | .workerClock (.retain owed record) => if id = owed then some record else none
      | _ => none
    choiceAction := fun n key => ∃ id decision, (world (r.state n)).agents.decisions id ≠ some decision ∧
      (world (r.state (n + 1))).agents.decisions id = some decision ∧ decision.key = key
    stillWorking := fun n id => r.event n = .workerClock (.heartbeat id)
    personAnswer := fun n ask person => ∃ owed intent,
      r.event n = .duties (.answer ask owed) ∧ (world (r.state n)).dispatch.personAsks ask = some intent ∧
      intent.recipient = person ∧ (world (r.state (n + 1))).dispatch.personAnswers ask = some ()
    askEscalated := fun n ask => r.owner n = .daemon ∧
      (world (r.state n)).dispatch.personAsks ask = none ∧
      (world (r.state (n + 1))).dispatch.personAsks ask ≠ none
    awaitingChoice := fun n key =>
      ∃ id, (r.state n).native.choice.opened key = some id ∧ DutyOpen (r.state n) key (.work id)
    trainApproved := fun n issue pr rev => ∃ check,
      r.event n = .finalization (.approve ⟨issue, pr, rev⟩ check) ∧
      NativeFinalization.ApprovalAt (r.state n).native.finalization
        (r.state (n + 1)).native.finalization ⟨issue, pr, rev⟩ check
    deliveryRevision := fun n issue pr => (r.state (n + 1)).native.finalization.selected (issue, pr)
    finalizedRecorded := fun n issue pr rev result => ∃ owed,
      r.event n = .duties (.finalized ⟨issue, pr, rev⟩ result.native owed) ∧
      NativeFinalization.RecordedAt (r.state n).native.finalization
        (r.state (n + 1)).native.finalization ⟨issue, pr, rev⟩ result.native
    finalizedPublished := fun n issue pr rev result =>
      r.event n = .finalization (.publish ⟨issue, pr, rev⟩ result.native) ∧
      NativeFinalization.PublishedAt (r.state n).native.finalization
        (r.state (n + 1)).native.finalization ⟨issue, pr, rev⟩ result.native
    implementationTask := fun i pr rev task => ∃ who, author i pr rev task who
    taskImplementer := author
    taskPass := fun n i pr rev task who =>
      (r.state (n + 1)).native.finalization.hasPass ⟨i, pr, rev⟩ task who
    drainTransfer := fun n i addr owed => r.event n = .drain (.transfer i addr owed)
    modeLedger := ProjectedModeLedger r
    effectAt := fun n i e => if (r.state n).native.limits.isSome then
      CapturedModeCommit r n i e else ModeCommitAt r n i e
    trainOutcome := fun n issue pr rev => match r.event n with
      | .trainInput (.outcome key _) =>
        if key = ⟨issue, pr, rev⟩ ∧ (r.state n).native.finalization.outcomes key = none then
          ((r.state (n + 1)).native.finalization.outcomes key).map TrainResult.ofNative
        else none
      | _ => none
    lostReply := fun n req => r.senderEvent n = some (.lose req) ∨
      ∃ id, req = .work id ∧ r.event n = .request (.lose id)
    retrySent := fun n req => (∃ id, req = .work id ∧ r.event n = .request (.retry id)) ∨
      r.senderEvent n = some (.retry req)
    replySilence := fun n req => r.senderEvent n = some (.silence req) ∨
      ∃ id, req = .work id ∧ r.event n = .request (.silence id)
    senderReceipt := ActualSenderReceipt r }

example {rules : Rules} (r : Runner rules) (i j : InputTrace) :
    (project r i).admissionLimit = (project r j).admissionLimit := rfl

theorem projectedIngress {rules : Rules} (r : Runner rules) (input : InputTrace) (n : Nat)
    (fits : FitsInputs r input) :
    (∀ id, (project r input).runtimeReady n id ↔ input.at n = some (.ready id)) ∧
    (∀ stop, (project r input).stopFeedInput n stop ↔ input.at n = some (.stopFeed stop)) :=
  ⟨fun id => (fits.2.1 n id).symm, fun stop => (fits.2.2.1 n stop).symm⟩

/-- No clock tick or guessed identity can count as a transport effect. These
labels witness the applicable native transition by `senderMoveAt` or `requestMoveAt`. -/
theorem projectedReplyEffects {rules : Rules} (r : Runner rules) (input : InputTrace) (n : Nat) (req : RequestRef) :
    ((project r input).lostReply n req ↔ r.event n = .sender (.lose req) ∨
      ∃ id, req = .work id ∧ r.event n = .request (.lose id)) ∧
    ((project r input).retrySent n req ↔ r.event n = .sender (.retry req) ∨
      ∃ id, req = .work id ∧ r.event n = .request (.retry id)) ∧
    ((project r input).replySilence n req ↔ r.event n = .sender (.silence req) ∨
      ∃ id, req = .work id ∧ r.event n = .request (.silence id)) := by
  change (_ ∨ _ ↔ _) ∧ (_ ∨ _ ↔ _) ∧ (_ ∨ _ ↔ _)
  rw [r.senderLabelAt n (.lose req), r.senderLabelAt n (.retry req), r.senderLabelAt n (.silence req)]
  exact ⟨Iff.rfl, or_comm, Iff.rfl⟩

theorem Runner.nativeStepAt {rules : Rules} (r : Runner rules) (n : Nat) (e : RuleRunner.Event)
    (taken : r.event n = e) (different : ∀ a, e ≠ .sender a) :
    RuleRunner.Step (r.policy n) (r.state n) (r.owner n) e (r.state (n + 1)) := by
  have step := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag, taken] at step
    exact step.1
  | some action =>
    exact (different action (taken.symm.trans ((r.senderLabelAt n action).mp tag))).elim

/-- Reconciliation of an exact attempt is scheduled by its handler label.
The settlement is derived from the selected native edge, not assumed by
the service premise. -/
theorem Runner.retireWhenRecurring {rules : Rules} (r : Runner rules) (n id : Nat)
    (service : DaemonService r)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, ∃ t,
      RuleRunner.Step (r.policy m) (r.state m) .daemon (.retireOlder id) t ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.retireOlder id)) :
    ∃ m ≥ n, r.event m = .retireOlder id ∧ ∃ attempt,
      (world (r.state m)).daemon.attempts id = some attempt ∧
      (world (r.state (m + 1))).daemon.attempts id = some {attempt with phase := .ended} := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, handler, _⟩ := service
  obtain ⟨m, later, _, fired⟩ := handler id n (by
    intro k bound
    obtain ⟨m, after, t, step, urgent⟩ := recurs k bound
    exact ⟨m, after, _, t, rfl, step, urgent⟩)
  have step := r.nativeStepAt m _ fired (by intro action impossible; cases impossible)
  obtain ⟨_, attempt, _, found, _, _, _, settled⟩ := step.retireOlderEffect
  refine ⟨m, later, fired, attempt, found, ?_⟩
  change (r.state (m + 1)).fleet.fleet.engine.world.daemon.attempts id = _
  rw [settled]
  exact (NativeTiming.retireOlderExactly _ _ _).1

#print axioms Runner.retireWhenRecurring

theorem Runner.retireOlderWhenRecurring {rules : Rules} (r : Runner rules) (n id : Nat)
    (service : DaemonService r)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, ∃ attempt row,
      (world (r.state m)).daemon.attempts id = some attempt ∧
      (world (r.state m)).dispatch.issues attempt.key.issue = some row ∧
      attempt.key.epoch < row.row.basis.epoch ∧ attempt.phase ≠ .ended ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.retireOlder id)) :
    ∃ m ≥ n, r.event m = .retireOlder id ∧ ∃ attempt,
      (world (r.state m)).daemon.attempts id = some attempt ∧
      (world (r.state (m+1))).daemon.attempts id = some { attempt with phase := .ended } := by
  apply r.retireWhenRecurring n id service
  intro k bound
  obtain ⟨m, after, attempt, row, found, current, older, live, urgent⟩ := recurs k bound
  exact ⟨m, after, _, .retireOlder _ _ attempt row found current (Or.inl older) live, urgent⟩

theorem projectedModeReceipt {rules : Rules} (r : Runner rules) (input : InputTrace) (n i : Nat)
    (e : TimedFleet.Event) (effect : OpaqueModeDrain.Effect)
    (configured : (r.state n).native.limits.isSome = true) (label : (r.event n).capturedFleet = some e) :
    (project r input).effectAt n i effect ↔
      ((r.state n).native.drain.rows i).effects (NativeDrain.address effect) = some effect ∧
      NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n + 1))) e i
        (NativeDrain.address effect) = true := by
  have step := r.nativeStepAt n _ rfl (by
    intro action tag
    rw [tag] at label
    cases label)
  obtain ⟨gate, snapshot, _⟩ := step.captureEdge configured label
  change (if (r.state n).native.limits.isSome then CapturedModeCommit r n i effect
    else ModeCommitAt r n i effect) ↔ _
  rw [ite_eq_left configured]
  constructor
  · rintro ⟨⟨other, seen, wrote⟩, saved, _, _⟩
    have exactLabel := Option.some.inj (seen.symm.trans label)
    exact ⟨saved, exactLabel ▸ wrote⟩
  · rintro ⟨saved, fired⟩
    obtain ⟨_, _, _, fresh, _, _⟩ := (gate.2.2 i _ fired).1 effect saved
    exact ⟨⟨e, label, fired⟩, saved, fresh, by
      rw [snapshot]
      simp [NativeDrain.State.afterFleet, fired, saved]⟩

theorem projectedAppliedCancellation {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n id : Nat) :
    (project r input).cancelledStart n id ↔ ∃ i, r.event n = .drain (.cancelStart i id) ∧
      r.owner n = .daemon ∧ ∃ ticket, (timed (r.state n)).pending id ticket ∧
        ticket.key.issue = i ∧ (world (r.state (n + 1))).daemon.attempts id =
          some ⟨ticket.key, ticket.role, .ended⟩ := by
  change (∃ i, r.event n = .drain (.cancelStart i id)) ↔ _
  constructor
  · rintro ⟨i, event⟩
    have step := r.nativeStepAt n _ event (by intro a impossible; cases impossible)
    obtain ⟨owner, _, _, _, ⟨ticket, pending, issue, _, ended⟩, _, _⟩ :=
      step.drainEffect.cancelledStartExactly
    exact ⟨i, event, owner, ticket, pending, issue, ended⟩
  · rintro ⟨i, event, _⟩
    exact ⟨i, event⟩

theorem projectedDrainTransfer {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n issue owed : Nat) (addr : NativeDrain.Addr) :
    (project r input).drainTransfer n issue addr owed ↔
      r.event n = .drain (.transfer issue addr owed) ∧
      (world (r.state n)).dispatch.obligations owed = none ∧
      ((r.state (n + 1)).native.drain.rows issue).transfers addr = some owed ∧
      ∃ effect obligation, ((r.state n).native.drain.rows issue).effects addr = some effect ∧
        (world (r.state (n + 1))).dispatch.obligations owed = some obligation ∧ obligation.key.issue = issue ∧
        ∀ deadline, effect.kind.deadline = some deadline → obligation.deadline = deadline := by
  change r.event n = .drain (.transfer issue addr owed) ↔ _
  constructor
  · intro event
    have step := r.nativeStepAt n _ event (by intro a impossible; cases impossible)
    obtain ⟨_, fresh, row, _, effect, obligation, opened, _, _, record, scope, deadline⟩ :=
      step.drainEffect.transferredExactly
    exact ⟨event, fresh, row, effect, obligation, opened.1.1, record, scope, deadline⟩
  · exact And.left

theorem projectedQueueExpiry {rules : Rules} (r : Runner rules) (input : InputTrace) (n id : Nat) :
    (project r input).queueExpired n id ↔ r.event n = .queueExpired id ∧
      RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (.queueExpired id) (r.state (n + 1)) :=
  ⟨fun taken => ⟨taken, r.nativeStepAt n _ taken (by intro a impossible; cases impossible)⟩,
    And.left⟩

theorem projectedWorkerExhaustion {rules : Rules} (r : Runner rules)
    (input : InputTrace) (n id : Nat) :
    (project r input).workerExhausted n id ↔ WorkerExhaustedAt r n id := Iff.rfl

theorem projectedAutonomousWorkerExhaustion {rules : Rules} (r : Runner rules)
    (input : InputTrace) (n id : Nat) (label : r.event n = .workerClock (.exhaust id))
    (fresh : (r.state n).native.workers.exhausted id = none) : (project r input).workerExhausted n id := by
  have step := r.nativeStepAt n _ label (by intro a impossible; cases impossible)
  obtain ⟨_, _, _, clock, frame⟩ := step.workerClockEffect
  obtain ⟨_, key, running, _, _, recorded, _, ended⟩ := clock.exhaustExactly
  exact ⟨key, fresh, recorded, running, by
    change (r.state (n + 1)).fleet.fleet.engine.world.daemon.attempts id = some ⟨key, .worker, .ended⟩
    rw [frame]
    exact ended⟩

theorem projectedRetention {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n id : Nat) (record : RetentionRecord) :
    (project r input).retained n id = some record ↔ r.event n = .workerClock (.retain id record) := by
  change (match r.event n with
    | .workerClock (.retain owed actual) => if id = owed then some actual else none
    | _ => none) = some record ↔ _
  cases r.event n with
  | workerClock event =>
    cases event with
    | retain owed actual =>
      by_cases same : id = owed
      · subst owed
        simp
      · simp [same, Ne.symm same]
    | _ => simp
  | _ => simp

theorem projectedRunningWorkerSource {rules : Rules} (r : Runner rules)
    (input : InputTrace) (n : Nat) (event : WorkerDueSource.Event) (attempt sequence owed : Nat)
    (key : EscalationKey) (taken : r.event n = .workerDueSource event)
    (seen : WorkerDueSource.sourceCommit event (r.state (n + 1)).native.workerSources =
      some ((attempt, sequence), key, owed)) :
    (project r input).sourceCommit n = some (.session attempt sequence, key, owed) ∧
    ∃ duty, (world (r.state (n + 1))).dispatch.obligations owed = some duty ∧ duty.key = key := by
  have move := r.nativeStepAt n _ taken (by intro a impossible; cases impossible)
  refine ⟨?_, move.workerDueEffect.sourceAtomic seen⟩
  simp only [project, taken, seen, Option.map]

theorem projectedDutyIntake {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (duty : DutyId) (attempt : SessionId) :
    (project r input).deliveryReceipts n duty attempt ↔
      r.event n = .dutyInput duty.native attempt ∧
      NativeDuties.Step (r.state n).native.duties (r.state n).fleet
        (r.state n).native.finalization (r.owner n) (.delivery duty.native attempt)
        (r.state (n + 1)).native.duties (r.state (n + 1)).fleet (r.state (n + 1)).native.finalization := by
  change (r.event n = .dutyInput duty.native attempt ∧ _) ↔ _
  constructor
  · rintro ⟨label, receipt⟩
    have move := (r.nativeStepAt n _ label (by intro a bad; cases bad)).dutyInputEffect
    exact ⟨label, move.receiptExactly.mp receipt⟩
  · rintro ⟨label, landed⟩
    have move := (r.nativeStepAt n _ label (by intro a bad; cases bad)).dutyInputEffect
    exact ⟨label, move.receiptExactly.mpr landed⟩

theorem projectedNativeSource {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (e : NativeDuties.Event) (label : r.event n = .duties e) :
    (project r input).sourceCommit n =
      (NativeDuties.sourceCommit e (r.state (n + 1)).native.duties).map
        (fun (source, key, id) => (SourceId.ofNative source, key, id)) ∧
    ∀ source key id, NativeDuties.sourceCommit e (r.state (n + 1)).native.duties =
      some (source, key, id) →
      ∃ owed, (world (r.state (n + 1))).dispatch.obligations id = some owed ∧ owed.key = key := by
  have move := r.nativeStepAt n _ label (by intro a bad; cases bad)
  refine ⟨by simp only [project, label], ?_⟩
  intro src key id commit
  exact move.dutySourceAtomic commit

theorem projectedPersonAnswer {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n ask person : Nat) :
    (project r input).personAnswer n ask person ↔
      ∃ owed intent, r.event n = .duties (.answer ask owed) ∧
        (world (r.state n)).dispatch.personAsks ask = some intent ∧ intent.recipient = person ∧
        Move (world (r.state n)) .dispatch (.answerAsk ask) (world (r.state (n + 1))) := by
  constructor
  · rintro ⟨owed, intent, label, found, recipient, _⟩
    have step := (r.nativeStepAt n _ label (by intro a bad; cases bad)).dutyEffect (Or.inr rfl)
    obtain ⟨_, _, _, _, _, answer⟩ := step.answerExactly
    exact ⟨owed, intent, label, found, recipient, answer⟩
  · rintro ⟨owed, intent, label, found, recipient, _⟩
    have step := (r.nativeStepAt n _ label (by intro a bad; cases bad)).dutyEffect (Or.inr rfl)
    exact ⟨owed, intent, label, found, recipient, step.answerExactly.2.2.1⟩

theorem projectedQueueFailureSequence {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n id seq : Nat) (label : r.event n = .queueExpired id) :
    (project r input).failureSequence n id = some seq ↔
      ∃ key, NativeDuties.failedWorker (timed (r.state n)) (timed (r.state (n + 1))) .queueExpiry id =
        some key ∧ (r.state n).native.duties.failures id = none ∧ seq = (r.state n).native.duties.nextSequence := by
  have move := r.nativeStepAt n _ label (by intro a bad; cases bad)
  change NativeDuties.failureSequenceAt (r.state n).native.duties (r.state (n + 1)).native.duties id =
    some seq ↔ _
  rw [move.expiryFailureRecord]
  exact NativeDuties.captureFailedWorkerExactly _ _ _ _ _ _

theorem projectedSentFailureSequence {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n id seq : Nat) (e : TimedFleet.Event) (edge : NativeDuties.FailureEdge)
    (configured : (r.state n).native.limits.isSome = true) (label : (r.event n).capturedFleet = some e)
    (kind : (e = .timeout id ∧ edge = .timeout) ∨ (e = .runtimeRefused id ∧ edge = .runtimeRefusal)) :
    (project r input).failureSequence n id = some seq ↔
      ∃ key, NativeDuties.failedWorker (timed (r.state n)) (timed (r.state (n + 1))) edge id =
        some key ∧ (r.state n).native.duties.failures id = none ∧ seq = (r.state n).native.duties.nextSequence := by
  have move := r.nativeStepAt n _ rfl (by
    intro action bad
    rw [bad] at label
    cases label)
  obtain ⟨_, _, snapshot⟩ := move.captureEdge configured label
  change NativeDuties.failureSequenceAt (r.state n).native.duties (r.state (n + 1)).native.duties id =
    some seq ↔ _
  rw [snapshot]
  rcases kind with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ <;>
    exact NativeDuties.captureFailedWorkerExactly _ _ _ _ _ _

theorem projectedFinalizationRecord {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (key : NativeFinalization.DeliveryKey) (result : TrainResult) :
    (project r input).finalizedRecorded n key.issue key.pr key.revision result ↔
      ∃ owed, r.event n = .duties (.finalized key result.native owed) ∧
        ∃ committed, NativeFinalization.Step (r.state n).native.finalization (r.state n).fleet
          .dispatch (.record key result.native) (r.state (n + 1)).native.finalization committed := by
  cases key
  change (∃ owed, r.event n = .duties (.finalized _ result.native owed) ∧ _) ↔ _
  constructor
  · rintro ⟨owed, label, recorded⟩
    have move := r.nativeStepAt n _ label (by intro a bad; cases bad)
    exact ⟨owed, label, move.finalizedEffect recorded⟩
  · rintro ⟨owed, label, _, recorded⟩
    exact ⟨owed, label, (recorded.recordedAt_iff _ _).mpr rfl⟩

theorem projectedFinalizationPublication {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (key : NativeFinalization.DeliveryKey) (result : TrainResult) :
    (project r input).finalizedPublished n key.issue key.pr key.revision result ↔
      r.event n = .finalization (.publish key result.native) ∧
      NativeFinalization.StepWith (decide ((r.policy n).fleet = .acceptsSelfPass))
        (r.state n).native.finalization (r.state n).fleet
        (r.owner n) (.publish key result.native) (r.state (n + 1)).native.finalization (r.state (n + 1)).fleet := by
  cases key
  change (r.event n = .finalization (.publish _ result.native) ∧ _) ↔ _
  constructor
  · rintro ⟨label, _⟩
    exact ⟨label, (r.nativeStepAt n _ label (by intro a bad; cases bad)).finalizationEffect⟩
  · rintro ⟨label, move⟩
    exact ⟨label, (move.publishedAt_iff _ _).mpr rfl⟩

theorem projectedActionEffects {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (issue : IssueId) (action : ActionId) :
    ((project r input).actionIntent n issue action ↔
       NativeDuties.IntentAt (timed (r.state n)) (timed (r.state (n + 1))) issue action.native) ∧
    ((project r input).actionReceipt n issue action ↔
       NativeDuties.CommitAt (timed (r.state n)) (timed (r.state (n + 1))) (timedEvent (r.event n))
         issue action.native) := by
  cases action <;> exact ⟨Iff.rfl, Iff.rfl⟩

theorem projectedTrainApproval {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (key : NativeFinalization.DeliveryKey) :
    (project r input).trainApproved n key.issue key.pr key.revision ↔
      ∃ check, r.event n = .finalization (.approve key check) ∧
        NativeFinalization.StepWith (decide ((r.policy n).fleet = .acceptsSelfPass))
          (r.state n).native.finalization (r.state n).fleet
          (r.owner n) (.approve key check) (r.state (n + 1)).native.finalization (r.state (n + 1)).fleet := by
  cases key
  constructor
  · rintro ⟨check, label, _⟩
    exact ⟨check, label, (r.nativeStepAt n _ label (by intro a bad; cases bad)).finalizationEffect⟩
  · rintro ⟨check, label, move⟩
    exact ⟨check, label, (move.approvalAt_iff _ _).mpr rfl⟩

theorem projectedTrainOutcome {rules : Rules} (r : Runner rules) (input : InputTrace)
    (n : Nat) (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result)
    (label : r.event n = .trainInput (.outcome key result)) :
    (project r input).trainOutcome n key.issue key.pr key.revision = some (TrainResult.ofNative result) ↔
      NativeFinalization.OutcomeAt (r.state n).native.finalization (r.state (n + 1)).native.finalization
        key result := by
  have roundtrip : (⟨key.issue, key.pr, key.revision⟩ : NativeFinalization.DeliveryKey) = key := by
    cases key
    rfl
  have intake := (r.nativeStepAt n _ label (by intro a bad; cases bad)).trainIntakeEffect
  rcases intake.effectOrUnchanged with recorded | ⟨unchanged, _⟩
  · have wrote := (recorded.outcomeAt_iff _ _).mpr rfl
    exact ⟨fun _ => wrote, by
      rintro ⟨fresh, found⟩
      simp [project, label, roundtrip, fresh, found]⟩
  · have absent : (project r input).trainOutcome n key.issue key.pr key.revision = none := by
      by_cases fresh : (r.state n).native.finalization.outcomes key = none <;>
        simp [project, label, roundtrip, unchanged, fresh]
    rw [absent]
    constructor
    · intro impossible
      cases impossible
    · rintro ⟨fresh, wrote⟩
      rw [unchanged, fresh] at wrote
      cases wrote

def CertifiedOriginal (premise : Runner Original → Prop) (property : Scenario Original) : Prop :=
  ∀ (r : Runner Original) input, Boots r → CausalInputs r input → premise r → property r (project r input)


def R9A : Prop := CertifiedOriginal Temporal (fun r b => r9A r b ∧ ReleaseSafe r ∧ RecoveryRecords r b)
def R9B : Prop := CertifiedOriginal Temporal (fun r b => r9B r b ∧ ParentTimerSafe r b)
def R9C : Prop := CertifiedOriginal (fun r => DispatchService r ∧ EnvoyService r) (fun r _ => r9C r)
def R9Ownership : Prop := CertifiedOriginal (fun _ => True) (fun r _ => singleOwnership r)

def RootAlwaysFails (r : Runner Original) (b : Boundary) : Prop :=
  Boots r ∧ Temporal r ∧ StartProgress r b ∧ ∃ n key,
    (∀ m ≥ n, (world (r.state m)).dispatch.parents key.issue = none ∧
      (fleet (r.state m)).admission.wanted key ∧
      (∀ id, (world (r.state m)).daemon.attempts id ≠ some ⟨key, .architect, .running⟩) ∧
      (∀ duty p target, duty.child = key → ¬ NoticeAt r m duty p target)) ∧
    (∀ k ≥ n, ∃ m ≥ k, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧
      SubmittedStart r b m id ticket ∧ ∃ h > m, StartSent r h id key ∧
        ∃ l > h, ∃ cause, (fleet (r.state (l + 1))).engine.failures id = some cause ∧
          ArchitectOwed (r.state (l + 1)) key)

def SameInputs (a b : Boundary) : Prop :=
  a.creationOrder = b.creationOrder ∧
  a.admissionLimit = b.admissionLimit ∧ a.failureLimit = b.failureLimit ∧
  a.replaceLimit = b.replaceLimit ∧ a.stopLimit = b.stopLimit ∧ a.stopFeedBound = b.stopFeedBound ∧
  a.workerLimit = b.workerLimit ∧ a.workerBudget = b.workerBudget

private def ExactlyOne : List Prop → Prop
  | [] => False
  | p :: ps => (p ∧ ∀ q ∈ ps, ¬ q) ∨ (¬ p ∧ ExactlyOne ps)

def SingleFault (m : Rules) : Prop :=
  ExactlyOne [m.fleet ≠ Original.fleet, m.merge ≠ Original.merge, m.mode ≠ Original.mode,
    m.admission ≠ Original.admission, m.gap ≠ Original.gap, m.readsGitBeforeSend ≠ Original.readsGitBeforeSend,
    m.request ≠ Original.request, m.parent ≠ Original.parent, m.replacesUnread ≠ Original.replacesUnread,
    m.dropsCrashedReady ≠ Original.dropsCrashedReady, m.authorsForeignStart ≠ Original.authorsForeignStart,
    m.dropsDutyHandover ≠ Original.dropsDutyHandover, m.replacesAfterFence ≠ Original.replacesAfterFence,
    m.growsDutyCut ≠ Original.growsDutyCut, m.wakesAfterFence ≠ Original.wakesAfterFence,
    m.authorsWaitAfterFence ≠ Original.authorsWaitAfterFence]

def MatchedArrivals (i j : InputTrace) (n : Nat) (temporal : Bool) : Prop :=
  i.script = j.script ∧ i.limits = j.limits ∧ (∀ m ≤ n, i.arrival m = j.arrival m) ∧
  (temporal = true → ∀ m index entry, i.script index = some entry → ¬ ResponseInput entry →
    (i.arrival m = some index ↔ j.arrival m = some index))

def DutyIntakeOffered {rules : Rules} (r : Runner rules) (n : Nat) (duty : DutyId) (attempt : SessionId) : Prop :=
  ∃ key, (world (r.state n)).currentArchitect key attempt ∧ (timed (r.state n)).current key ∧
    DutyOpen (r.state n) key duty

def CausalArrivals {left right : Rules} (a : Runner left) (b : Runner right) (i j : InputTrace) : Prop :=
  (∀ n id, i.at n = some (.ready id) → (∃ m < n, ∃ key, StartSent b m id key) → j.at n = i.at n) ∧
  (∀ n id, j.at n = some (.ready id) → (∃ m < n, ∃ key, StartSent a m id key) → i.at n = j.at n) ∧
  (∀ n req, i.at n = some (.senderAccepted req) → (∃ m ≤ n, DurableReply (b.state m) req ≠ none) →
    j.at n = i.at n) ∧
  (∀ n req, j.at n = some (.senderAccepted req) → (∃ m ≤ n, DurableReply (a.state m) req ≠ none) →
    i.at n = j.at n) ∧
  (∀ n stop, i.at n = some (.stopFeed stop) → (∃ m < n, NewStop b m stop) → j.at n = i.at n) ∧
  (∀ n stop, j.at n = some (.stopFeed stop) → (∃ m < n, NewStop a m stop) → i.at n = j.at n) ∧
  (∀ n duty id, i.at n = some (.dutyTaken duty id) → DutyIntakeOffered b n duty id → j.at n = i.at n) ∧
  (∀ n duty id, j.at n = some (.dutyTaken duty id) → DutyIntakeOffered a n duty id → i.at n = j.at n)

def ExactControl {Witness : Type} (mutant : Rules) (property : ∀ {rules}, Scenario rules) (temporal : Bool)
    (trigger goodOutcome badOutcome : ∀ {rules}, Runner rules → Boundary → Nat → Witness → Prop) : Prop :=
  SingleFault mutant ∧ CertifiedOriginal Temporal property ∧
  ∃ (good : Runner Original) (bad : Runner mutant) (i j : InputTrace) (n : Nat) (w : Witness),
    let g := project good i
    let b := project bad j
    Boots good ∧ Boots bad ∧ CausalInputs good i ∧ CausalInputs bad j ∧
    bad.originalUntil = 0 ∧ MatchedArrivals i j n temporal ∧ CausalArrivals good bad i j ∧
    (∀ m ≤ n, good.state m = bad.state m ∧ good.sender m = bad.sender m) ∧
    (∀ m < n, good.owner m = bad.owner m ∧ good.event m = bad.event m ∧ good.senderEvent m = bad.senderEvent m) ∧
    Temporal good ∧ Temporal bad ∧
    trigger good g n w ∧ trigger bad b n w ∧ goodOutcome good g n w ∧ badOutcome bad b n w ∧
    property good g ∧ ¬ property bad b

def MissedOwedStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (key : EscalationKey) : Prop :=
  OfferedStart r b n key ∧ ∀ m ≥ n, (fleet (r.state m)).startsOpen ∧ ¬ IssueReplaced r m key ∧
    (¬ ∃ ask, CurrentWait (r.state m) key ask) ∧
    (∀ x y, (world (r.state n)).dispatch.issues key.issue = some x →
      (world (r.state m)).dispatch.issues key.issue = some y → x.modeEpoch = y.modeEpoch) ∧
    ¬ ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r b m id ticket

def SentArchitect {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (key : EscalationKey) : Prop :=
  ∃ m ≥ n, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r b m id ticket ∧
    ∃ k > m, StartSent r k id key

def r12_01_startOwed : Prop :=
  ExactControl { fleet := .skipsArchitectRecovery } r9A true
    (fun r b n key => OfferedStart r b n key) SentArchitect MissedOwedStart
def r12_01_grantCrash : Prop :=
  ExactControl { fleet := .skipsArchitectRecovery } r9A true
    (fun r b n (res : Admission.Reservation) => Seen r n (.base (.engine (.engine .reboot))) ∧
      res ∈ (fleet (r.state n)).occupied ∧ res.route = .needsGrant ∧ OfferedStart r b n res.key ∧
      ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (fun r b n res => SentArchitect r b n res.key)
    (fun r b n res => MissedOwedStart r b n res.key)

def PersonCase {rules : Rules} (r : Runner rules) (n : Nat) (w : EscalationKey × Nat) (answered : Bool) : Prop :=
  CurrentWait (r.state n) w.1 w.2 ∧ (fleet (r.state n)).hasAdmittedSlot w.1 ∧
    (world (r.state n)).dispatch.personAnswers w.2 = (if answered then some () else none)

def WakeOn {rules : Rules} (r : Runner rules) (m : Nat) (w : EscalationKey × Nat) : Prop :=
  (world (r.state m)).daemon.personWaits w.1.issue = some w.2 ∧
  Seen r m (.base (.engine (.engine (.wakePersonWait w.1.issue)))) ∧
  (world (r.state (m + 1))).daemon.personWaits w.1.issue = none ∧ (fleet (r.state (m + 1))).hasAdmittedSlot w.1

def r12_02_answerWithoutArchitect : Prop :=
  ExactControl { fleet := .dropsWake } r9B true
    (fun r _ n w => PersonCase r n w true ∧ ¬ LiveOrReplacing (world (r.state n)) w.1)
    (fun r _ n w => ∃ m ≥ n, WakeOn r m w)
    (fun r _ n w => ∀ m ≥ n, ¬ IssueReplaced r m w.1 ∧ ¬ WakeOn r m w)
def r12_02_replaceDuringWait (mutant : Rules) : Prop :=
  ExactControl mutant r9B true (fun r _ n w => PersonCase r n w false)
    (fun r _ n w => ¬ ∃ id, Seen r n (.start w.1 id))
    (fun r _ n w => ∃ id, Seen r n (.start w.1 id))
def r12_02_dropWaitSlot (mutant : Rules) : Prop :=
  ExactControl mutant r9B true (fun r _ n w => PersonCase r n w false)
    (fun r _ n w => (fleet (r.state (n + 1))).hasAdmittedSlot w.1)
    (fun r _ n w => (timed (r.state (n + 1))).current w.1 ∧ ¬ (fleet (r.state (n + 1))).hasAdmittedSlot w.1)

def r12_03_forceRefusal : Prop :=
  ExactControl { fleet := .refusesReadyClose } (fun r _ => r9C r) true
    (fun r _ n (w : Nat × TerminalRequest) =>
      (match w.2 with | .close .. => True | _ => False) ∧
      (fleet (r.state n)).finalRequests w.1 = some w.2 ∧ (fleet (r.state n)).finalReplies w.1 = none ∧
      w.2.ready (world (r.state n)) ∧ FinalClose r n w.2.key)
    (fun r _ n w => ∃ m ≥ n, (fleet (r.state (m + 1))).finalReplies w.1 = some .committed ∧
      TerminalEffect w.2 (world (r.state (m + 1))))
    (fun r _ n w => Seen r n (.base (.terminal (.answer w.1))) ∧
      (fleet (r.state (n + 1))).finalReplies w.1 = some .refused ∧
      ∀ m ≥ n, ¬ TerminalEffect w.2 (world (r.state m)))

def RankWriteControl (property : ∀ {rules}, Scenario rules) : Prop :=
  ExactControl { fleet := .writesForeignRank } property false
    (fun r _ n (w : IssueId × Nat) => (world (r.state n)).controller.proposedRank w.1 = some w.2 ∧
      (world (r.state n)).dispatch.rank w.1 ≠ some w.2)
    (fun r _ n w => ∃ m ≥ n, r.owner m = .dispatch ∧ (world (r.state (m + 1))).dispatch.rank w.1 = some w.2)
    (fun r _ n w => r.owner n ≠ .dispatch ∧ (world (r.state (n + 1))).dispatch.rank w.1 = some w.2)

def r12_04_foreignFact : Prop := RankWriteControl (fun r _ => singleOwnership r)

structure TrainProbe where
  issue : IssueId
  request : Nat
  revision : Nat

def Credited {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (w : TrainProbe) : Prop :=
  (∃ x, (world (r.state (n + 1))).dispatch.issues w.issue = some x ∧
    x.closeBasis.deliveryResults w.request = some .mergedIntoProtectedBase) ∧
  b.deliveryRevision n w.issue w.request = some w.revision

def r12_05_selfPass (mutant : Rules) : Prop :=
  ExactControl mutant OpaqueTrain false
    (fun _ b n (a : TrainProbe × Nat) => b.implementationTask a.1.issue a.1.request a.1.revision a.2 ∧
      (∃ who, b.taskPass n a.1.issue a.1.request a.1.revision a.2 who) ∧
      (∀ who, b.taskPass n a.1.issue a.1.request a.1.revision a.2 who →
        b.taskImplementer a.1.issue a.1.request a.1.revision a.2 who))
    (fun _ b n a => ¬ b.trainApproved n a.1.issue a.1.request a.1.revision)
    (fun _ b n a => b.trainApproved n a.1.issue a.1.request a.1.revision)

def WrongTrainCredit (mutant : Rules) (result : TrainResult) (wrongRevision : Bool) : Prop :=
  ExactControl mutant OpaqueTrain false
    (fun r b n (w : TrainProbe) =>
      (∃ x, (world (r.state n)).dispatch.issues w.issue = some x ∧
        x.closeBasis.deliveryResults w.request ≠ some .mergedIntoProtectedBase) ∧
      (∃ m ≤ n, ∃ rev, b.trainOutcome m w.issue w.request rev = some result ∧
        (if wrongRevision then rev ≠ w.revision else rev = w.revision)) ∧
      (∀ m ≤ n, b.trainOutcome m w.issue w.request w.revision ≠ some .landedProtected))
    (fun r b n w => ¬ Credited r b n w)
    Credited

def r12_05_falseDelivery (mutant : Rules) : Prop := WrongTrainCredit mutant .rejected false
def r12_05_wrongBase (mutant : Rules) : Prop := WrongTrainCredit mutant .landedOutsideProtected false
def r12_05_wrongRevision (mutant : Rules) : Prop := WrongTrainCredit mutant .landedProtected true
def r12_05_lostFinalization (mutant : Rules) : Prop :=
  ExactControl mutant OpaqueTrain true
    (fun _ b n (w : TrainProbe) => TrainAvailable b ∧ b.trainApproved n w.issue w.request w.revision)
    (fun _ b n w => ∃ m ≥ n, ∃ result, b.finalizedRecorded m w.issue w.request w.revision result ∧
      ∃ k ≥ m, b.finalizedPublished k w.issue w.request w.revision result)
    (fun _ b n w => ∀ m ≥ n, ∀ result, ¬ b.finalizedRecorded m w.issue w.request w.revision result ∨
      ∀ k ≥ m, ¬ b.finalizedPublished k w.issue w.request w.revision result)

def robustness {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9B r b ∧ ReportCurrent r ∧ ReleaseSafe r ∧ ParentCurrency r

def LateReportControl (property : ∀ {rules}, Scenario rules) : Prop :=
  ExactControl { fleet := .acceptsUnapprovedLateReport } property false
    (fun r _ n (w : Nat × AuthoredReport) =>
      (world (r.state n)).agents.reports w.1 = some w.2 ∧
      (world (r.state n)).dispatch.recordedReports w.1 = none ∧
      (world (r.state n)).daemon.attempts w.2.attempt = some ⟨w.2.key, .worker, .ended⟩ ∧
      (world (r.state n)).dispatch.acceptedLate w.1 ≠ some w.2)
    (fun r _ n w => (world (r.state (n + 1))).dispatch.recordedReports w.1 = none)
    (fun r _ n w => (world (r.state (n + 1))).dispatch.recordedReports w.1 = some w.2)

def StaleReleaseControl (property : ∀ {rules}, Scenario rules) : Prop :=
  ExactControl { fleet := .staleReleaseCompletion } property false
    (fun r _ n (w : Nat × Nat) => (fleet (r.state n)).release = .active w.1 ∧ w.2 < w.1)
    (fun r _ n w => ¬ Seen r n (.finishRelease w.2) ∧ (fleet (r.state (n + 1))).release = .active w.1)
    (fun r _ n w => Seen r n (.finishRelease w.2) ∧ (fleet (r.state (n + 1))).startsOpen)

def ParentEffectAfterMove (mutant : Rules) (property : ∀ {rules}, Scenario rules) : Prop :=
  ExactControl mutant property false
    (fun r _ n (w : ParentDutyKey × ParentDecision) =>
      (fleet (r.state n)).engine.decisions w.1 = some w.2 ∧
      (fleet (r.state n)).engine.parentEffects w.1 = none ∧
      (world (r.state n)).dispatch.parents w.1.child.issue ≠ some w.1.parent.issue)
    (fun r _ n w => (fleet (r.state (n + 1))).engine.parentEffects w.1 = none)
    (fun r _ n w => (fleet (r.state (n + 1))).engine.parentEffects w.1 = some w.2)

def r12_06_oldReport : Prop := LateReportControl robustness
def r12_06_oldRelease : Prop := StaleReleaseControl robustness
def r12_06_oldParent (mutant : Rules) : Prop := ParentEffectAfterMove mutant robustness

def identity {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  singleOwnership r ∧ StartProgress r b ∧ EpochSafe r ∧ Retirement r b
structure EpochProbe where
  stop : StopReceipt
  older : SessionId
  oldAttempt : Attempt
  current : EscalationKey
  next : SessionId

def AfterStopResume {rules : Rules} (r : Runner rules) (n : Nat) (w : EpochProbe) : Prop :=
  w.oldAttempt.key = w.stop.stopped ∧ w.current.issue = w.stop.stopped.issue ∧
  w.stop.newEpoch = w.current.epoch ∧ w.older ≠ w.next ∧
  (world (r.state n)).daemon.attempts w.older = some w.oldAttempt ∧ w.oldAttempt.phase = .running ∧
  (∃ x, (world (r.state n)).dispatch.issues w.current.issue = some x ∧ x.key w.current.issue = w.current) ∧
  ∃ stop resume, stop < resume ∧ resume < n ∧ NewStop r stop w.stop ∧
    (world (r.state (stop + 1))).daemon.attempts w.older = some w.oldAttempt ∧
    Seen r resume (.base (.engine (.engine (.resumed w.current.issue))))

def r12_07_earlyNewAct : Prop :=
  ExactControl { gap := .countsActBeforeRetirement } identity false
    (fun r _ n w => AfterStopResume r n w)
    (fun r _ n w => ∃ m ≥ n, Seen r m (.start w.current w.next) ∧
      (world (r.state m)).daemon.attempts w.older = some { w.oldAttempt with phase := .ended })
    (fun r _ n w => Seen r n (.start w.current w.next) ∧
      (world (r.state (n + 1))).daemon.attempts w.older = some w.oldAttempt)
def r12_07_stopResume : Prop :=
  ExactControl { gap := .losesGapSnapshot } identity true
    (fun r b n w => AfterStopResume r n w ∧
      (∃ stop < n, ∃ arrival, StopFeedWithinBound r b stop w.stop arrival) ∧
      ∃ c, (r.state n).gap = some c ∧ c.connected = false)
    (fun r b n w => ∃ m ≥ n, ∃ stop < n, NewStop r stop w.stop ∧
      (timed (r.state (m + 1))).now ≤ (timed (r.state (stop + 1))).now + b.stopLimit w.current.issue ∧
      (world (r.state (m + 1))).daemon.attempts w.older = some { w.oldAttempt with phase := .ended })
    (fun r b n w => ∃ stop < n, NewStop r stop w.stop ∧
      ∀ m > stop, (timed (r.state (m + 1))).now ≤ (timed (r.state (stop + 1))).now + b.stopLimit w.current.issue →
        (world (r.state (m + 1))).daemon.attempts w.older ≠ some { w.oldAttempt with phase := .ended })

structure CloseProbe where
  request : Nat
  key : EscalationKey
  actor : Nat
  mode : Nat
  attempt : SessionId
  pullRequest : Nat

def CloseProbe.payload (w : CloseProbe) : TerminalRequest := .close w.key w.actor w.mode w.attempt

def AtUndelivered {rules : Rules} (r : Runner rules) (n : Nat) (result : DeliveryResult) (w : CloseProbe) : Prop :=
  ∃ x v set pr, (fleet (r.state n)).finalRequests w.request = some w.payload ∧
    (fleet (r.state n)).finalReplies w.request = none ∧
    (world (r.state n)).dispatch.issues w.key.issue = some x ∧ x.key w.key.issue = w.key ∧
    x.active ∧ w.actor = x.custody.architect ∧ x.modeEpoch = w.mode ∧ x.stepless = true ∧
    (world (r.state n)).currentArchitect w.key w.attempt ∧
    x.closeBasis.verification = some v ∧ v.delivery = .repository set ∧ pr ∈ set ∧ pr.id = w.pullRequest ∧
    x.closeBasis.deliveryResults pr.id = some result ∧ (∀ c ∈ v.agreed, x.closeBasis.results c = some .holds)

def UndeliveredCloseControl (result : DeliveryResult) : Prop :=
  ExactControl { fleet := .acceptsUndelivered } (fun r _ => r9C r) true
    (fun r _ n w => AtUndelivered r n result w)
    (fun r _ n w => Seen r n (.base (.terminal (.answer w.request))) ∧
      (fleet (r.state (n + 1))).finalReplies w.request = some .refused)
    (fun r _ n w => Seen r n (.base (.terminal (.answer w.request))) ∧
      (fleet (r.state (n + 1))).finalReplies w.request = some .committed ∧
      TerminalEffect w.payload (world (r.state (n + 1))))

def r12_08_openPullRequest : Prop := UndeliveredCloseControl .open
def r12_08_intermediateOnly : Prop := UndeliveredCloseControl .mergedOutsideProtectedBase

def GrantProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9B r b ∧ GrantSafe r b
def StaleGrantControl (mutant : Rules) (property : ∀ {rules}, Scenario rules)
    (stale : Admission.Reservation → Issue → Prop) : Prop :=
  ExactControl mutant property false
    (fun r _ n res => (fleet (r.state n)).grants res.id = some res ∧
      (fleet (r.state n)).grantReplies res.id = none ∧ res.route = .needsGrant ∧
      ∃ x, (world (r.state n)).dispatch.issues res.key.issue = some x ∧ stale res x)
    (fun r _ n res => Seen r n (.base (.admission (.reply res.id))) ∧
      ∃ why, (fleet (r.state (n + 1))).grantReplies res.id = some (.refused why))
    (fun r _ n res => Seen r n (.base (.admission (.reply res.id))) ∧
      ∃ grant, (fleet (r.state (n + 1))).grantReplies res.id = some (.committed grant))

def r12_09_staleGrant (mutant : Rules) : Prop :=
  StaleGrantControl mutant GrantProgress (fun r x => r.basis ≠ x.row.basis)
def r12_09_lastSlot : Prop :=
  ExactControl { fleet := .oversubscribes } GrantProgress false
    (fun r _ n (w : Admission.Reservation × Admission.Reservation) =>
      (fleet (r.state n)).engine.capacity = 1 ∧ w.1.id ≠ w.2.id ∧ w.1.key.issue ≠ w.2.key.issue ∧
      (fleet (r.state n)).occupied = [] ∧ w.1.route = .needsGrant ∧ w.2.route = .needsGrant)
    (fun r _ n w => ∃ m ≥ n, w.1 ∈ (fleet (r.state m)).occupied ∧
      (∃ g, (fleet (r.state m)).grantReplies w.1.id = some (.committed g)) ∧ w.2 ∉ (fleet (r.state m)).occupied)
    (fun r _ n w => ∃ m ≥ n, w.1 ∈ (fleet (r.state m)).occupied ∧ w.2 ∈ (fleet (r.state m)).occupied ∧
      (∀ res ∈ [w.1, w.2], ∃ g, (fleet (r.state m)).grantReplies res.id = some (.committed g)))

def DirectWorking {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ FirstTurnSafe r
def FirstArchitectTurn {rules : Rules} (r : Runner rules) (m : Nat) (w : EscalationKey × SessionId) : Prop :=
  (world (r.state m)).daemon.attempts w.2 ≠ some ⟨w.1, .architect, .running⟩ ∧
  (world (r.state (m + 1))).daemon.attempts w.2 = some ⟨w.1, .architect, .running⟩

def UnreservedTurn (property : ∀ {rules}, Scenario rules) : Prop :=
  ExactControl { admission := .startsWithoutReservation } property false
    (fun r _ n (w : EscalationKey × SessionId) => (timed (r.state n)).current w.1 ∧
      ¬ Working (r.state n) w.1 ∧ (world (r.state n)).daemon.attempts w.2 = none ∧
      ∃ before < n, ∃ x,
        (world (r.state before)).dispatch.issues w.1.issue = some x ∧ ¬ x.active ∧
        (timed (r.state (before + 1))).current w.1 ∧
        ¬ (fleet (r.state (before + 1))).hasAdmittedSlot w.1)
    (fun r _ n w => ∃ m ≥ n, FirstArchitectTurn r m w ∧
      ∃ res ∈ (fleet (r.state m)).occupied, res.key = w.1 ∧ res.route = .alreadyWorking)
    (fun r _ n w => ∃ m ≥ n, FirstArchitectTurn r m w ∧
      ¬ (fleet (r.state m)).hasAdmittedSlot w.1)

def r12_10_directWorking : Prop := UnreservedTurn DirectWorking

def SessionRecovery {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  StartProgress r b ∧ ReleaseGap r b ∧ ReadyFrameService r b ∧ ParentProgress r b ∧ LiveDelivery r b ∧ FreshDelivery r b
def r12_11_exhaustedArchitect : Prop :=
  ExactControl { fleet := .skipsArchitectRecovery } SessionRecovery true
    (fun r b n (w : EscalationKey × SessionId) => OfferedStart r b n w.1 ∧
      (fleet (r.state n)).engine.failures w.2 ≠ none ∧
      (world (r.state n)).daemon.attempts w.2 = some ⟨w.1, .architect, .ended⟩)
    (fun r b n w => SentArchitect r b n w.1)
    (fun r b n w => MissedOwedStart r b n w.1)
def r12_11_childFailure (mutant : Rules) : Prop :=
  ExactControl mutant SessionRecovery true
    (fun r b n k => k.cause = .childArchitectFailed ∧ ParentDue (r.state n) b k ∧
      (fleet (r.state n)).engine.owed k = none)
    (fun r b n k => ∃ m ≥ n, (fleet (r.state m)).engine.owed k ≠ none ∧
      ∃ k' ≥ m, ∃ a, ReadDuty r b k' (.parent k) k.parent a)
    (fun r _ n k => ∀ m ≥ n, k.current (world (r.state m)) ∧ (fleet (r.state m)).engine.owed k = none)

def r12_11_readyThenTimeout (mutant : Rules) : Prop :=
  ExactControl mutant SessionRecovery true
    (fun r b n (w : SessionId × StartClock) => b.runtimeReady n w.1 ∧
      (timed (r.state n)).now + 1 = w.2.dueAt ∧ (timed (r.state n)).results w.1 = none ∧
      (timed (r.state n)).current w.2.key ∧ ∃ send < n,
        (timed (r.state send)).starts w.1 = some w.2 ∧ StartSent r send w.1 w.2.key)
    (fun r _ n w => ∃ m ≥ n, Seen r m (.connected w.1) ∧ (timed (r.state m)).now < w.2.dueAt)
    (fun r b n w => ∃ m ≥ n, Seen r m (.timeout w.1) ∧
      ∀ k, n ≤ k → k ≤ m → ¬ Seen r k (.connected w.1) ∧ ¬ StartNoLongerOwed r b k w.1 w.2.key)

def r12_12_olderSubject : Prop :=
  ExactControl { fleet := .creditsOldCheck } (fun r _ => r9C r) true
    (fun r _ n (w : CloseProbe × CheckSubject × CheckSubject) =>
      (fleet (r.state n)).finalRequests w.1.request = some w.1.payload ∧
      (fleet (r.state n)).finalReplies w.1.request = none ∧
      ∃ x v, (world (r.state n)).dispatch.issues w.1.key.issue = some x ∧
        x.closeBasis.verification = some v ∧ w.2.1 ∈ v.agreed ∧
        w.2.1.check = w.2.2.check ∧ w.2.1.subject ≠ w.2.2.subject ∧
        x.closeBasis.results w.2.2 = some .holds ∧ x.closeBasis.results w.2.1 ≠ some .holds)
    (fun r _ n w => Seen r n (.base (.terminal (.answer w.1.request))) ∧
      (fleet (r.state (n + 1))).finalReplies w.1.request = some .refused)
    (fun r _ n w => Seen r n (.base (.terminal (.answer w.1.request))) ∧
      (fleet (r.state (n + 1))).finalReplies w.1.request = some .committed ∧
      TerminalEffect w.1.payload (world (r.state (n + 1))))

def ReleaseProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ ReleaseSafe r ∧ ReleaseGap r b ∧ StartProgress r b
def r12_13_staleCompletion : Prop := StaleReleaseControl ReleaseProgress
def r12_13_undrainedPause (mutant : Rules) : Prop :=
  ExactControl mutant ReleaseProgress true
    (fun r b n (w : Nat × SessionId × StartClock) => Seen r n (.finishRelease w.1) ∧
      PendingStart (r.state (n + 1)) w.2.1 w.2.2 ∧ ¬ StartNoLongerOwed r b (n + 1) w.2.1 w.2.2.key)
    (fun r _ n w => ∃ m > n, StartSent r m w.2.1 w.2.2.key ∧
      ∀ k, n < k → k ≤ m → (fleet (r.state k)).release = .ready w.1)
    (fun r b n w => ∃ m > n, (∃ next, Seen r m (.beginRelease next)) ∧
      ∀ k, n < k → k ≤ m → PendingStart (r.state k) w.2.1 w.2.2 ∧
        ¬ StartSent r k w.2.1 w.2.2.key ∧ ¬ StartNoLongerOwed r b k w.2.1 w.2.2.key)
def r12_13_repeatedRelease (mutant : Rules) : Prop :=
  ExactControl mutant ReleaseProgress true
    (fun r b n (w : Nat × SessionId × StartClock) => Seen r n (.finishRelease w.1) ∧
      PendingStart (r.state (n + 1)) w.2.1 w.2.2 ∧
      ¬ StartNoLongerOwed r b (n + 1) w.2.1 w.2.2.key ∧
      ∀ k ≥ n, ∃ m ≥ k, ∃ ep, Seen r m (.finishRelease ep))
    (fun r _ n w => ∃ m > n, StartSent r m w.2.1 w.2.2.key ∧
      ∀ k, n < k → k ≤ m → (fleet (r.state k)).release = .ready w.1)
    (fun r b n w => ∀ m > n, ¬ StartSent r m w.2.1 w.2.2.key ∧
      ¬ StartNoLongerOwed r b m w.2.1 w.2.2.key)

def r12_14_unsolicitedWorker : Prop :=
  ExactControl { fleet := .startsUnrequestedWorker } (fun r b => r9B r b ∧ WorkerRequested r) false
    (fun r _ n (w : EscalationKey × SessionId) => (timed (r.state n)).current w.1 ∧
      (fleet (r.state n)).hasAdmittedSlot w.1 ∧ (world (r.state n)).daemon.attempts w.2 = none ∧
      ∀ req work, req.runEpoch = w.1.epoch →
        (world (r.state n)).dispatch.work w.1.issue req = some work → work.worker ≠ w.2)
    (fun r _ n w => ¬ Seen r n (.worker w.1 w.2))
    (fun r _ n w => Seen r n (.worker w.1 w.2) ∧ ∃ m ≥ n,
      (world (r.state (m + 1))).daemon.attempts w.2 = some ⟨w.1, .worker, .running⟩)

/-- A historical request row is not by itself an outstanding reply obligation. -/
def ReplyDischarged {rules : Rules} (r : Runner rules) (n m : Nat) : RequestRef → Prop
  | .work id =>
    (∃ report authored, (fleet (r.state n)).workRequests id = some (.deliver report) ∧
      (world (r.state n)).agents.reports report = some authored ∧ IssueReplaced r m authored.key) ∨
    (∃ owed decision, (fleet (r.state n)).workRequests id = some (.commit owed decision) ∧
      IssueReplaced r m decision.key)
  | .grant id =>
    ∃ res, (fleet (r.state n)).grants id = some res ∧
      (res.route = .alreadyWorking ∨ res ∉ (fleet (r.state m)).occupied ∨ IssueReplaced r m res.key)
  | .terminal id =>
    ∃ request, (fleet (r.state n)).finalRequests id = some request ∧ IssueReplaced r m request.key
  | .parent key => IssueReplaced r m key.parent ∨ IssueReplaced r m key.child

def AllReplyTransport {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n req reply, b.senderReceipt n req = some reply → DurableReply (r.state n) req = some reply) ∧
  (∀ n req, b.retrySent n req → ∃ expired < n, (b.lostReply expired req ∨ b.replySilence expired req) ∧
    ∀ m ≤ n, b.senderReceipt m req = none) ∧
  (∀ n req, b.lostReply n req ∨ b.replySilence n req → RequestRecorded (r.state n) req →
    (∀ m < n, b.senderReceipt m req = none) →
    ∃ k ≥ n, (∃ reply, b.senderReceipt k req = some reply ∧ DurableReply (r.state k) req = some reply) ∨
      ReplyDischarged r n k req)

def Requests {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9C r ∧ RetrySafe r ∧ RetryCompletes r ∧ AllReplyTransport r b ∧ OncePerAction r b
def r12_15_replayedRefusal : Prop :=
  ExactControl { request := .removesRetryContract } Requests true
    (fun r _ n (id : Nat) => ∃ c, (r.state n).request = some c ∧ c.id = id ∧ c.receipt = some .preconditionFailed)
    (fun r _ n id => ∀ m ≥ n, r.event m ≠ .request (.retry id))
    (fun r _ n id => r.event n = .request (.retry id))

def LostReplyAt {rules : Rules} (r : Runner rules) (n original : Nat) : Prop :=
  (∃ c, (r.state n).request = some c ∧ c.id = original ∧ c.timedOut = true ∧ c.receipt = none) ∧
  ∃ m < n, r.event m = .request (.lose original) ∧ (fleet (r.state m)).workReplies original ≠ none

def RecoveredReply {rules : Rules} (r : Runner rules) (n original : Nat) : Prop :=
  ∃ m ≥ n, r.event m = .request (.retry original) ∧ ∃ k ≥ m, ∃ c reply,
    (r.state (k + 1)).request = some c ∧ c.id = original ∧
    c.receipt = some reply ∧ (fleet (r.state k)).workReplies original = some reply

def r12_15_lostAnswerWrongId : Prop :=
  ExactControl { request := .removesRetryContract } Requests true
    (fun r _ n id => LostReplyAt r n id)
    (fun r _ n id => RecoveredReply r n id)
    (fun r _ n id => ∃ wrong, wrong ≠ id ∧ r.event n = .request (.retry wrong))
def r12_15_lostAnswerNoRetry (mutant : Rules) : Prop :=
  ExactControl mutant Requests true
    (fun r _ n id => LostReplyAt r n id)
    (fun r _ n id => RecoveredReply r n id)
    (fun r _ n id => ∀ m ≥ n, r.event m ≠ .request (.retry id) ∧ r.event m ≠ .request (.receive id))

def ReplyRecoveredWithoutRetry (r : Runner Original) (n id : Nat) : Prop :=
  LostReplyAt r n id ∧ ∃ m ≥ n, r.event m = .request (.receive id) ∧
    (∀ k, n ≤ k → k ≤ m → r.event k ≠ .request (.retry id)) ∧
    ∃ c reply, (r.state (m + 1)).request = some c ∧ c.id = id ∧ c.receipt = some reply ∧
      (fleet (r.state m)).workReplies id = some reply

def r12_16_wrongWinner : Prop :=
  ExactControl { admission := .missesProtectedVerdict } admission false
    (fun r b n (w : Admission.Reservation × Admission.Reservation × IssueId × Nat) =>
      ∃ high low blocker, w.1.key.issue ≠ w.2.1.key.issue ∧
        (world (r.state n)).dispatch.issues w.2.2.1 = some blocker ∧
        blocker.row.status ≠ .done ∧ blocker.closeBasis.issueRevision = blocker.row.basis.revision ∧
        blocker.closeBasis.deliveryResults w.2.2.2 = some .mergedIntoProtectedBase ∧
        b.verdictSource n w.1.key.issue = some (.protectedDelivery w.2.2.1 w.2.2.2) ∧
        Candidate (r.state n) b n w.1.key.issue high w.1.route ∧
        Candidate (r.state n) b n w.2.1.key.issue low w.2.1.route ∧
        (fleet (r.state n)).eligibility w.1.key.issue = some ⟨high.row.basis, false⟩ ∧
        ¬ Wins (r.state n) b w.2.1.key.issue w.2.1.route w.1.key.issue w.1.route ∧
        (fleet (r.state n)).occupied.length + 1 = (fleet (r.state n)).engine.capacity)
    (fun r _ n w => Seen r n (.base (.admission (.eligibility w.1.key.issue))) ∧
      ∃ m > n, NewReservation r m w.1)
    (fun r b n w => Seen r n (.base (.admission (.eligibility w.1.key.issue))) ∧
      ∃ m > n, NewReservation r m w.2.1 ∧ ¬ NewReservation r m w.1 ∧
        ∃ high, Candidate (r.state m) b m w.1.key.issue high w.1.route ∧
          ¬ Wins (r.state m) b w.2.1.key.issue w.2.1.route w.1.key.issue w.1.route)

private def falseVerdictStands {rules : Rules} (r : Runner rules) (b : Boundary)
    (n m : Nat) (verdict : RuleRunner.EligibilityVerdict) : Prop :=
  (∀ k, n ≤ k → k ≤ m →
    b.blockers k verdict.issue = some (verdict.eligibility.basis.revision, false) ∧
    ∃ row, (world (r.state k)).dispatch.issues verdict.issue = some row ∧
      row.row.basis = verdict.eligibility.basis) ∧
  (r.state m).native.lastVerdict verdict.issue = some verdict.ordinal ∧
  ∀ k, n < k → k ≤ m → ∀ other : RuleRunner.EligibilityVerdict,
    r.event k = .eligibility other → other.issue ≠ verdict.issue

def r12_16_blockerOnlyChange (mutant : Rules) : Prop :=
  ExactControl mutant admission false
    (fun r b n (w : Admission.Reservation × RuleRunner.EligibilityVerdict) =>
      let (res, verdict) := w
      r.event n = .eligibility verdict ∧ verdict.issue = res.key.issue ∧
      verdict.eligibility = ⟨res.basis, false⟩ ∧
      ∃ x earlier blocker, earlier < n ∧
        verdict.source = .blockerEdit blocker ∧ verdict.edit = some .add ∧
        (world (r.state n)).dispatch.issues res.key.issue = some x ∧
        b.verdictSource n res.key.issue = some (.blockerEdit blocker) ∧
        PublishedVerdict (r.state n) res.key.issue x ∧ ¬ CurrentVerdict (r.state n) b n res.key.issue x ∧
        (world (r.state earlier)).dispatch.issues res.key.issue = some x ∧
        CurrentVerdict (r.state earlier) b earlier res.key.issue x)
    (fun r b n w => ∀ m > n, falseVerdictStands r b n m w.2 →
      ∀ res, res.key.issue = w.2.issue → ¬ NewReservation r m res)
    (fun r b n w => ∃ m > n, falseVerdictStands r b n m w.2 ∧
      (fleet (r.state m)).occupied.length < (fleet (r.state m)).engine.capacity ∧
      (fleet (r.state m)).eligibility w.1.key.issue = some ⟨w.1.basis, true⟩ ∧
      NewReservation r m w.1)
def r12_16_noReservation : Prop := UnreservedTurn admission
def r12_16_uncommittedGrant (mutant : Rules) : Prop :=
  ExactControl mutant admission false
    (fun r _ n (w : Admission.Reservation × SessionId) =>
      w.1 ∈ (fleet (r.state n)).occupied ∧ w.1.route = .needsGrant ∧
      (fleet (r.state n)).grants w.1.id = some w.1 ∧ (fleet (r.state n)).grantReplies w.1.id = none ∧
      (world (r.state n)).daemon.attempts w.2 = none ∧
      (timed (r.state n)).starts w.2 = none ∧ (timed (r.state n)).sent w.2 = none)
    (fun r _ n w => ∃ m ≥ n, FirstArchitectTurn r m (w.1.key, w.2) ∧
      ∃ reply, (fleet (r.state m)).grantReplies w.1.id = some (.committed reply))
    (fun r _ n w => ∃ m > n, FirstArchitectTurn r m (w.1.key, w.2) ∧
      w.1 ∈ (fleet (r.state m)).occupied ∧ r.event m = .acceptReady w.2 ∧
      (∃ ticket, (timed (r.state m)).pending w.2 ticket ∧ ticket.key = w.1.key ∧
        ticket.role = .architect) ∧
      ∃ send arrival, n ≤ send ∧ send < arrival ∧ arrival < m ∧
        StartSent r send w.2 w.1.key ∧ r.event arrival = .ingress (.ready w.2) ∧
        ∀ k, send ≤ k → k ≤ m → (fleet (r.state k)).grantReplies w.1.id = none)
def r12_16_stopRace (mutant : Rules) : Prop :=
  StaleGrantControl mutant admission (fun r x => ∃ stop, x.stopped = some stop ∧
    stop.stopped = r.key ∧ x.key r.key.issue ≠ r.key)
def r12_16_lostRelease (mutant : Rules) : Prop :=
  ExactControl mutant admission true
    (fun r _ n (w : Admission.Reservation × StopReceipt) =>
      w.1 ∈ (fleet (r.state n)).occupied ∧ w.2.stopped = w.1.key ∧ (fleet (r.state n)).grantReplies w.1.id = none)
    (fun r _ n w => NewStop r n w.2 ∧ ∃ m > n, ∀ k ≥ m, w.1 ∉ (fleet (r.state k)).occupied)
    (fun r _ n w => NewStop r n w.2 ∧ ∀ m ≥ n, w.1 ∈ (fleet (r.state m)).occupied)
def r12_16_prematureSlotRelease (mutant : Rules) : Prop :=
  ExactControl mutant admission false
    (fun r _ n (w : Admission.Reservation × Nat) => PersonCase r n (w.1.key, w.2) false ∧
      w.1 ∈ (fleet (r.state n)).occupied ∧ ∀ why, (fleet (r.state n)).grantReplies w.1.id ≠ some (.refused why))
    (fun r _ n w => w.1 ∈ (fleet (r.state (n + 1))).occupied)
    (fun r _ n w => (timed (r.state (n + 1))).current w.1.key ∧
      w.1 ∉ (fleet (r.state (n + 1))).occupied)

def r12_17_foreignMove : Prop := r12_04_foreignFact

def replay {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ ReplaySnapshot r ∧ EpochSafe r ∧ Retirement r b
def r12_18_earlyAnswer (mutant : Rules) : Prop :=
  ExactControl mutant replay true
    (fun r _ n (w : EscalationKey × Nat) => (world (r.state n)).dispatch.personAnswers w.2 = some () ∧
      (world (r.state n)).agents.personWaitIntents w.1.issue = some w.2 ∧
      (world (r.state n)).daemon.personWaits w.1.issue = none)
    (fun r _ n w => ∃ m ≥ n, WakeOn r m w)
    (fun r _ n w => (∃ m ≥ n, PersonCase r m w true) ∧
      ∀ m ≥ n, ¬ IssueReplaced r m w.1 ∧ ¬ WakeOn r m w)
def r12_18_stopResume : Prop :=
  ExactControl { gap := .losesGapSnapshot } replay true
    (fun r _ n w => AfterStopResume r n w ∧ ∃ c, (r.state n).gap = some c ∧ c.connected = false ∧
      ∃ status epoch, c.observed.issues w.current.issue = some (status, epoch) ∧ epoch < w.current.epoch)
    (fun r _ n w => ∃ mark c, r.event n = .gap (.reconnect mark) ∧
      (r.state (n + 1)).gap = some c ∧
      c.observed.issues w.current.issue = (GapControls.Snapshot.read (timed (r.state n))).issues w.current.issue)
    (fun r _ n w => ∃ mark c, r.event n = .gap (.reconnect mark) ∧ (r.state (n + 1)).gap = some c ∧
      c.observed.issues w.current.issue ≠ (GapControls.Snapshot.read (timed (r.state n))).issues w.current.issue)

def DurableLife {rules : Rules} (r : Runner rules) (b : Boundary) : Prop := r9A r b ∧ RecoveryRecords r b
def AtReboot {rules : Rules} (r : Runner rules) (n : Nat) : Prop :=
  Seen r n (.base (.engine (.engine .reboot)))

structure ReportProbe where
  request : Nat
  id : Nat
  report : AuthoredReport

def ReportObligationControl (atSource : ∀ {rules}, Runner rules → Nat → ReportProbe → Prop) : Prop :=
  ExactControl { fleet := .dropsReportObligation } DurableLife true
    (fun r _ n w => atSource r n w ∧ (fleet (r.state n)).workRequests w.request = some (.deliver w.id) ∧
      (fleet (r.state n)).workReplies w.request = none ∧ (world (r.state n)).agents.reports w.id = some w.report ∧
      (world (r.state n)).dispatch.recordedReports w.id = none)
    (fun r _ n w => ∃ m ≥ n, Seen r m (.base (.work (.answer w.request))) ∧
      (world (r.state (m + 1))).dispatch.recordedReports w.id = some w.report ∧
      ∃ duty, (world (r.state (m + 1))).dispatch.obligations w.report.obligation = some duty ∧ duty.key = w.report.key)
    (fun r _ n w => ∃ m ≥ n, Seen r m (.base (.work (.answer w.request))) ∧
      (world (r.state m)).dispatch.recordedReports w.id = none ∧
      (world (r.state (m + 1))).dispatch.recordedReports w.id = some w.report ∧
      (world (r.state (m + 1))).dispatch.obligations w.report.obligation = none)

def r12_19_sourceObligation : Prop := ReportObligationControl (fun r n _ => AtReboot r n)
def r12_19_obligationDecision (mutant : Rules) : Prop :=
  ExactControl mutant DurableLife true
    (fun r _ n (w : Nat × OwedRecord × AuthoredDecision) => AtReboot r n ∧
      (world (r.state n)).dispatch.obligations w.1 = some w.2.1 ∧
      (world (r.state n)).agents.decisions w.1 = some w.2.2 ∧
      w.2.2.key = w.2.1.key ∧ (world (r.state n)).dispatch.decided w.1 = none)
    (fun r _ n w => ∃ m ≥ n, (world (r.state m)).dispatch.decided w.1 = some w.2.2.work)
    (fun r _ n w => ∀ m ≥ n, ¬ IssueReplaced r m w.2.1.key ∧
      (world (r.state m)).dispatch.decided w.1 = none ∧
      ∀ req, (fleet (r.state m)).workRequests req = some (.commit w.1 w.2.2) →
        (fleet (r.state m)).workReplies req ≠ some .preconditionFailed)
structure DecisionIntentProbe where
  transport : Nat
  obligation : Nat
  clock : OwedRecord
  decision : AuthoredDecision

def DecisionIntentProbe.pending (w : DecisionIntentProbe) (s : RuleRunner.State) : Prop :=
  (fleet s).workRequests w.transport = some (.commit w.obligation w.decision) ∧
  (fleet s).workReplies w.transport = none ∧
  (world s).dispatch.obligations w.obligation = some w.clock ∧ w.clock.key = w.decision.key ∧
  (world s).agents.decisions w.obligation = some w.decision ∧
  (world s).dispatch.decided w.obligation = none ∧
  (world s).dispatch.work w.decision.key.issue w.decision.request = none

def r12_19_decisionIntent (mutant : Rules) : Prop :=
  ExactControl mutant DurableLife true
    (fun r b n (w : DecisionIntentProbe) =>
      (∃ reboot < n, AtReboot r reboot ∧ ∀ m, reboot ≤ m → m ≤ n → w.pending (r.state m)) ∧
      (DispatchDuty.commit w.obligation w.decision).effect.ready (world (r.state n)) ∧
      ∀ m < n, ¬ b.actionIntent m w.decision.key.issue (.worker w.decision.request))
    (fun r b n w => Seen r n (.base (.work (.answer w.transport))) ∧
      (world (r.state (n + 1))).dispatch.decided w.obligation = some w.decision.work ∧
      (fleet (r.state (n + 1))).workReplies w.transport = some .committed ∧
      b.actionIntent n w.decision.key.issue (.worker w.decision.request))
    (fun r b n w => Seen r n (.base (.work (.answer w.transport))) ∧
      (world (r.state (n + 1))).dispatch.decided w.obligation = some w.decision.work ∧
      (fleet (r.state (n + 1))).workReplies w.transport = some .committed ∧
      (world (r.state (n + 1))).dispatch.work w.decision.key.issue w.decision.request = none ∧
      b.actionOf w.decision.key.issue w.obligation (.worker w.decision.request) ∧
      ∀ m ≥ n, ¬ IssueReplaced r m w.decision.key ∧
        ¬ b.actionIntent m w.decision.key.issue (.worker w.decision.request))
/-- Positive scenario: a final refusal completes the old intent, not the issue. -/
def RefusedCloseKeepsEpoch (r : Runner Original) (input : InputTrace) (n : Nat)
    (id : Nat) (key : EscalationKey) : Prop :=
  ActionIntentAt r n key.issue (.terminal id) ∧
    (∃ req, (fleet (r.state (n + 1))).finalRequests id = some req ∧ req.key = key ∧
      match req with | .close .. => True | .stop .. => False) ∧
    ∃ m > n, DispositionAt r (project r input) (n + 1) m key.issue (.terminal id) .refused ∧
      (timed (r.state (m + 1))).current key ∧ ¬ ActualCommit r m key.issue (.terminal id)

def r12_19_intentReceipt (mutant : Rules) : Prop :=
  ExactControl mutant DurableLife true
    (fun r b n (w : OwedRecord × Nat × ActionId) => AtReboot r n ∧
      (world (r.state n)).dispatch.obligations w.2.1 = some w.1 ∧
      ∃ m < n, ActionScope (r.state (m + 1)) w.1.key.issue w.1.key w.2.2 ∧
      b.actionIntent m w.1.key.issue w.2.2 ∧
      ∀ h, m ≤ h → h < n → ∀ outcome, ¬ DispositionAt r b (m + 1) h w.1.key.issue w.2.2 outcome)
    (fun r b n w => ∃ m < n, b.actionIntent m w.1.key.issue w.2.2 ∧
      ∃ h ≥ n, ∃ outcome, DispositionAt r b (m + 1) h w.1.key.issue w.2.2 outcome)
    (fun r b n w => ∀ m < n, b.actionIntent m w.1.key.issue w.2.2 →
      ∀ h ≥ n, ∀ outcome, ¬ DispositionAt r b (m + 1) h w.1.key.issue w.2.2 outcome)
def r12_19_reportAfterArchitectEnd : Prop :=
  ReportObligationControl (fun r n w => ¬ LiveOrReplacing (world (r.state n)) w.report.key)

def ParentRemedy {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ ParentCurrency r ∧ ParentReconcile r b ∧ ParentTimerSafe r b

def AtCapacity {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (k : ParentDutyKey) : Prop :=
  (fleet (r.state n)).engine.capacity = 1 ∧ (fleet (r.state n)).occupied.length = 1 ∧
    k.cause = .childOverdue ∧ ParentDue (r.state n) b k ∧ (fleet (r.state n)).engine.owed k = none

def ParentCapacityControl {Witness : Type}
    (key : Witness → ParentDutyKey)
    (scenario : ∀ {rules}, Runner rules → Boundary → Nat → Witness → Prop) : Prop :=
  ExactControl { parent := .dropsOverdueChildDuty } ParentRemedy true
    (fun r b n w => AtCapacity r b n (key w) ∧ scenario r b n w)
    (fun r _ n w => ∃ m ≥ n, (fleet (r.state m)).engine.owed (key w) ≠ none)
    (fun r _ n w => ∀ m ≥ n, (key w).current (world (r.state m)) ∧
      (fleet (r.state m)).engine.owed (key w) = none)

def r12_20_oneSlot : Prop :=
  ParentCapacityControl id (fun r _ n (k : ParentDutyKey) =>
    ∃ wait, (world (r.state n)).daemon.acceptedWaits k.parent.issue = some wait ∧
      wait.key = k.parent ∧ wait.child = k.child.issue)
def r12_20_twoWakingParents : Prop :=
  ParentCapacityControl (fun w : ParentDutyKey × (EscalationKey × Nat) × Nat => w.1)
    (fun r _ n w => w.2.1.1.issue ≠ w.1.parent.issue ∧
      ∃ m k, m < k ∧ k < n ∧ WakeOn r m w.2.1 ∧ WakeOn r k (w.1.parent, w.2.2) ∧
        (world (r.state m)).dispatch.issues w.1.child.issue = none)
def r12_20_productiveHolder : Prop :=
  ExactControl { parent := .dropsOverdueChildDuty } ParentRemedy true
    (fun r b n (w : ParentDutyKey × Admission.Reservation × Admission.Reservation) =>
      let (k, parentSlot, otherSlot) := w
      (fleet (r.state n)).engine.capacity = 2 ∧ parentSlot.key = k.parent ∧ otherSlot.key ≠ k.parent ∧
      parentSlot ∈ (fleet (r.state n)).occupied ∧ otherSlot ∈ (fleet (r.state n)).occupied ∧
      (fleet (r.state n)).occupied.length = 2 ∧ k.cause = .childOverdue ∧ ParentDue (r.state n) b k ∧
      (fleet (r.state n)).engine.owed k = none ∧
      (∀ m ≥ n, otherSlot ∈ (fleet (r.state m)).occupied) ∧
      (∀ k' ≥ n, ∃ m ≥ k', ∃ id d, (world (r.state m)).dispatch.obligations id = some d ∧
        d.key = otherSlot.key ∧ (world (r.state m)).dispatch.decided id = none ∧
        (world (r.state (m + 1))).dispatch.decided id ≠ none))
    (fun r _ n w => ∃ m ≥ n, (fleet (r.state m)).engine.owed w.1 ≠ none)
    (fun r _ n w => ∀ m ≥ n, w.1.current (world (r.state m)) ∧ (fleet (r.state m)).engine.owed w.1 = none)
def r12_20_rearm : Prop :=
  CertifiedOriginal Temporal ParentRemedy ∧
  ∃ (good : Runner Original) (bad : Runner { parent := .dropsOverdueChildDuty })
    (i j : InputTrace) (n : Nat) (key : ParentDutyKey) (deadline : Nat),
    let g := project good i
    let b := project bad j
    Boots good ∧ Boots bad ∧ Temporal good ∧ Temporal bad ∧ CausalInputs good i ∧ CausalInputs bad j ∧
    MatchedArrivals i j n true ∧ CausalArrivals good bad i j ∧
    bad.originalUntil = n ∧ (∀ m ≤ n, good.state m = bad.state m ∧ good.sender m = bad.sender m) ∧
    (∀ m < n, good.owner m = bad.owner m ∧ good.event m = bad.event m ∧ good.senderEvent m = bad.senderEvent m) ∧
    key.cause = .childOverdue ∧ key.episode = 1 ∧
    (fleet (good.state n)).engine.decisions { key with episode := 0 } = some (.waitUntil deadline) ∧
    deadline ≤ (timed (good.state n)).now ∧ ParentDue (good.state n) g key ∧ ParentDue (bad.state n) b key ∧
    (∀ m ≥ n, (match bad.senderEvent m with
       | none => RuleRunner.Step Original (bad.state m) (bad.owner m) (bad.event m) (bad.state (m + 1))
       | some e => SenderStep (bad.state m) (bad.sender m) (bad.owner m) e (bad.sender (m + 1))) ∨
      (bad.senderEvent m = none ∧ bad.owner m = .daemon ∧
       Seen bad m (.base (.engine (.enqueue key))) ∧ bad.state (m + 1) = bad.state m)) ∧
    (∃ k ≥ n, (fleet (good.state k)).engine.owed key ≠ none) ∧
    (∀ k ≥ n, key.current (world (bad.state k)) ∧ (fleet (bad.state k)).engine.owed key = none) ∧
    ¬ ParentProgress bad b
def r12_20_childAdmitted (mutant : Rules) : Prop :=
  ExactControl mutant ParentRemedy false
    (fun r _ n k => k.cause = .childOverdue ∧ (fleet (r.state n)).hasAdmittedSlot k.child ∧
      (fleet (r.state n)).engine.parentEffects k = none ∧
      ∃ choice, (fleet (r.state n)).engine.parentChoices k = some choice ∧ choice.choice = .stopParent)
    (fun r _ n k => (fleet (r.state (n + 1))).engine.parentEffects k = none)
    (fun r _ n k => (fleet (r.state (n + 1))).engine.parentEffects k = some .stopParent)
def r12_20_childMoved (mutant : Rules) : Prop :=
  ExactControl mutant ParentRemedy true
    (fun r b n (w : ParentDutyKey × ParentDutyKey) => w.1.child = w.2.child ∧
      w.1.parent.issue ≠ w.2.parent.issue ∧ (fleet (r.state n)).engine.owed w.1 ≠ none ∧
      (fleet (r.state n)).engine.cancelledChoices w.1 = none ∧
      (fleet (r.state n)).engine.parentEffects w.1 = none ∧ ParentDue (r.state n) b w.2)
    (fun r _ n w => ∃ m ≥ n, (fleet (r.state m)).engine.cancelledChoices w.1 = some .childMoved ∧
      ∃ k ≥ m, (fleet (r.state k)).engine.owed w.2 ≠ none)
    (fun r _ n w => ∀ m ≥ n, ¬ w.1.current (world (r.state m)) ∧ w.2.current (world (r.state m)) ∧
      (fleet (r.state m)).engine.cancelledChoices w.1 = none ∧ (fleet (r.state m)).engine.owed w.2 = none)
def r12_20_stopNotAtomic (mutant : Rules) : Prop :=
  ExactControl mutant ParentRemedy false
    (fun r _ n (w : ParentDutyKey × StopReceipt) => w.2.stopped = w.1.parent ∧
      (fleet (r.state n)).engine.decisions w.1 = none ∧ w.1.current (world (r.state n)) ∧
      ∃ a, (fleet (r.state n)).engine.parentChoices w.1 = some a ∧
        a.choice = .stopParent ∧ w.2.actor = .architect a.actor)
    (fun r _ n w => (fleet (r.state (n + 1))).engine.decisions w.1 = some .stopParent ∧ NewStop r n w.2)
    (fun r _ n w => (fleet (r.state (n + 1))).engine.decisions w.1 = some .stopParent ∧
      (world (r.state n)).dispatch.issues w.1.parent.issue = (world (r.state (n + 1))).dispatch.issues w.1.parent.issue)

def Deadlines {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9B r b ∧ DeadlineStable r ∧ WorkerDeadline r b
structure ClockProbe where
  obligation : Nat
  duty : OwedRecord
  attempt : SessionId

def r12_21_silentArchitect (mutant : Rules) : Prop :=
  ExactControl mutant Deadlines true
    (fun r b n (w : ClockProbe) => (world (r.state n)).dispatch.obligations w.obligation = some w.duty ∧
      (world (r.state n)).currentArchitect w.duty.key w.attempt ∧
      w.duty.deadline ≤ (timed (r.state n)).now ∧ (world (r.state n)).dispatch.decided w.obligation = none ∧
      ¬ AlreadyRetained r b n w.obligation w.duty)
    (fun r b n w => ∃ m ≥ n, ∃ t, Nudged r m w.obligation ∧
      (world (r.state (m + 1))).daemon.nudged w.obligation = some t ∧
      ∃ k ≥ m, t + b.replaceLimit w.duty.key.issue ≤ (timed (r.state k)).now ∧
        (world (r.state (k + 1))).daemon.attempts w.attempt = some ⟨w.duty.key, .architect, .ended⟩)
    (fun r b n w => (∃ m ≥ n, Nudged r m w.obligation) ∧ ∀ m ≥ n,
      (world (r.state m)).currentArchitect w.duty.key w.attempt ∧
      (world (r.state m)).dispatch.decided w.obligation = none ∧
      ¬ RetainedOn r b m w.obligation w.duty w.attempt ∧ ¬ IssueReplaced r m w.duty.key)
def r12_21_unrelatedActivity : Prop :=
  ExactControl { fleet := .restartsDeadlineOnActivity } Deadlines false
    (fun r _ n (w : Nat × OwedRecord) => (world (r.state n)).dispatch.obligations w.1 = some w.2 ∧
      w.2.deadline ≤ (timed (r.state n)).now)
    (fun r _ n w => Seen r n (.base (.admission (.eligibility w.2.key.issue))) ∧
      (world (r.state (n + 1))).dispatch.obligations w.1 = some w.2)
    (fun r _ n w => Seen r n (.base (.admission (.eligibility w.2.key.issue))) ∧
      ∃ d, (world (r.state (n + 1))).dispatch.obligations w.1 = some d ∧ w.2.deadline < d.deadline)
def r12_21_stillWorking (mutant : Rules) : Prop :=
  ExactControl mutant Deadlines true
    (fun r b n (w : EscalationKey × SessionId × Nat) =>
      (world (r.state n)).daemon.attempts w.2.1 = some ⟨w.1, .worker, .running⟩ ∧
      (world (r.state n)).daemon.clocks w.2.1 = some w.2.2 ∧ b.stillWorking n w.2.1)
    (fun r _ n w => (world (r.state (n + 1))).daemon.clocks w.2.1 = some w.2.2)
    (fun r _ n w => ∃ clock, (world (r.state (n + 1))).daemon.clocks w.2.1 = some clock ∧ w.2.2 < clock)
def r12_21_keepRunning (mutant : Rules) : Prop :=
  ExactControl mutant Deadlines true
    (fun r b n (w : Nat × OwedRecord × RetentionRecord) =>
      (world (r.state n)).dispatch.obligations w.1 = some w.2.1 ∧ RetainedOn r b n w.1 w.2.1 w.2.2.architect ∧
      b.retained n w.1 = some w.2.2)
    (fun r b n w => ∀ m > n, ¬ (Nudged r m w.1 ∧
      (world (r.state m)).dispatch.obligations w.1 = some w.2.1) ∧ b.retained m w.1 ≠ some w.2.2)
    (fun r b n w => ∃ m > n, (Nudged r m w.1 ∧
      (world (r.state m)).dispatch.obligations w.1 = some w.2.1) ∨ b.retained m w.1 = some w.2.2)

def r12_21_spentWorkerBudget (mutant : Rules) : Prop :=
  ExactControl mutant Deadlines true
    (fun r b n (w : EscalationKey × SessionId) =>
      (world (r.state n)).daemon.attempts w.2 = some ⟨w.1, .worker, .running⟩ ∧
      b.workerBudget w.1.issue ≤ b.workerSpent n w.2)
    (fun r b n w => ∃ m ≥ n, b.workerExhausted m w.2 ∧
      (world (r.state (m + 1))).daemon.attempts w.2 = some ⟨w.1, .worker, .ended⟩)
    (fun r b n w => ∀ m ≥ n, ¬ IssueReplaced r m w.1 ∧ ¬ b.workerExhausted m w.2 ∧
      (world (r.state m)).daemon.attempts w.2 = some ⟨w.1, .worker, .running⟩)

def WorkRecord {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9C r ∧ OncePerAction r b ∧ ReportCurrent r
def r12_22_doubleAction (mutant : Rules) : Prop :=
  ExactControl mutant WorkRecord false
    (fun r b n (w : IssueId × Nat × ActionId) => (world (r.state n)).dispatch.decided w.2.1 ≠ none ∧
      b.actionOf w.1 w.2.1 w.2.2)
    (fun _ b n w => ∃ m ≥ n, b.actionReceipt m w.1 w.2.2 ∧
      ∀ k, b.actionReceipt k w.1 w.2.2 → k = m)
    (fun _ b n w => ∃ m ≥ n, ∃ k > m, b.actionReceipt m w.1 w.2.2 ∧ b.actionReceipt k w.1 w.2.2)
def r12_22_lateUnapproved : Prop := LateReportControl WorkRecord

def r12_23_controllerInstead : Prop :=
  ExactControl { fleet := .sendsIssueNoticeToController } (fun r b => r9B r b ∧ RouteNotice r) true
    (fun r b n (k : ParentDutyKey) => ParentDue (r.state n) b k)
    (fun r _ n k => ∃ m ≥ n, NoticeAt r m k .agent (some k.parent.issue))
    (fun r _ n k => NoticeAt r n k .controller none)

def r12_24_readsGit : Prop :=
  ExactControl { readsGitBeforeSend := true } (fun r _ => NoGitRead r) false
    (fun r _ n (w : SessionId × StartClock × OpaqueMerge.State) =>
      PendingStart (r.state n) w.1 w.2.1 ∧ (r.state n).merge.base.revision ≠ w.2.2.base.revision)
    (fun r _ n w => StartSent r n w.1 w.2.1.key ∧ r.stepWithMerge n w.2.2)
    (fun r _ n w => StartSent r n w.1 w.2.1.key ∧ ¬ r.stepWithMerge n w.2.2)

structure CascadeProbe where
  stop : StopReceipt
  child : IssueId
  row : Issue
  attempt : SessionId

def r12_25_parentLeavesChild : Prop :=
  ExactControl { fleet := .stopsParentOnly } (fun r b => singleOwnership r ∧ r9B r b ∧ ParentStop r ∧ Retirement r b)
    true
    (fun r _ n (w : CascadeProbe) =>
      w.child ≠ w.stop.stopped.issue ∧ (world (r.state n)).dispatch.parents w.child = some w.stop.stopped.issue ∧
      (world (r.state n)).dispatch.issues w.child = some w.row ∧ w.row.row.status ≠ .done ∧
      (world (r.state n)).daemon.attempts w.attempt = some ⟨w.row.key w.child, .architect, .running⟩)
    (fun r _ n w => NewStop r n w.stop ∧
      (world (r.state (n + 1))).dispatch.issues w.child = some (w.row.withStop (w.row.key w.child) w.stop.actor) ∧
      ∃ m > n, (world (r.state m)).daemon.attempts w.attempt = some ⟨w.row.key w.child, .architect, .ended⟩)
    (fun r _ n w => NewStop r n w.stop ∧
      (world (r.state (n + 1))).dispatch.issues w.child = some w.row ∧
      (world (r.state (n + 1))).daemon.attempts w.attempt = some ⟨w.row.key w.child, .architect, .running⟩)

def CascadeProbe.childStop (w : CascadeProbe) : StopReceipt :=
  ⟨w.row.key w.child, w.stop.actor, (w.row.key w.child).epoch + 1⟩

def r12_25_timelyCascadeRetirement (mutant : Rules) : Prop :=
  ExactControl mutant (fun r b => ParentStop r ∧ Retirement r b) true
    (fun r _ n (w : CascadeProbe × Nat) =>
      (world (r.state n)).dispatch.parents w.1.child = some w.1.stop.stopped.issue ∧
      (world (r.state n)).dispatch.issues w.1.child = some w.1.row ∧
      (world (r.state n)).daemon.attempts w.1.attempt = some ⟨w.1.row.key w.1.child, .architect, .running⟩)
    (fun r b n w => NewStop r n w.1.stop ∧ StopFeedWithinBound r b n w.1.childStop w.2 ∧
      ∃ m > n, (timed (r.state m)).now ≤ (timed (r.state (n + 1))).now + b.stopLimit w.1.child ∧
       (world (r.state m)).daemon.attempts w.1.attempt = some ⟨w.1.row.key w.1.child, .architect, .ended⟩)
    (fun r b n w => NewStop r n w.1.stop ∧ StopFeedWithinBound r b n w.1.childStop w.2 ∧
      (world (r.state (n + 1))).daemon.attempts w.1.attempt = some ⟨w.1.row.key w.1.child, .architect, .running⟩ ∧
      ∀ m > n, (timed (r.state m)).now ≤ (timed (r.state (n + 1))).now + b.stopLimit w.1.child →
       (world (r.state m)).daemon.attempts w.1.attempt ≠ some ⟨w.1.row.key w.1.child, .architect, .ended⟩)
def r12_26_oldQueuedStart : Prop :=
  ExactControl { mode := .uncheckedEpoch } ModeFence false
    (fun r _ n (w : IssueId × OpaqueModeDrain.Effect) => (r.state n).modeIssue = some w.1 ∧
      (r.state n).mode.effects w.2.id = some w.2 ∧ w.2.kind = .start ∧ w.2.epoch < (r.state n).mode.epoch)
    (fun r _ n w => ¬ (r.event n = .mode (.commit w.2)))
    (fun r _ n w => r.event n = .mode (.commit w.2) ∧
      (r.state (n + 1)).mode.receipts w.2.id = some (r.state n).mode.epoch)
def r12_26_crashSkipsDrain : Prop :=
  ExactControl { mode := .uncheckedRecoveryDrain } ModeFence false
    (fun r _ n (w : IssueId × OpaqueModeDrain.Effect × OpaqueModeDrain.Mode) =>
      (r.state n).modeIssue = some w.1 ∧ (r.state n).mode.process = .recovered ∧
      (r.state n).mode.effects w.2.1.id = some w.2.1 ∧ w.2.1.kind ≠ .mergeAuthorization ∧
      (r.state n).mode.dispositions w.2.1.id = none ∧
      ∃ crash boot, crash < boot ∧ boot < n ∧ r.event crash = .mode .crash ∧ r.event boot = .mode .boot)
    (fun r _ n w => ∃ m ≥ n, ∃ ep, r.event m = .mode (.finishSwitch ep w.2.2) ∧
      (r.state m).mode.dispositions w.2.1.id ≠ none)
    (fun r _ n w => r.event n = .mode (.finishSwitch (r.state n).mode.epoch w.2.2) ∧
      (r.state (n + 1)).mode.dispositions w.2.1.id = none)

def r12_26_oldFleetEffect (mutant : Rules) : Prop :=
  ExactControl mutant ModeFence false
    (fun r b n (w : IssueId × OpaqueModeDrain.Effect) =>
      (b.modeLedger n w.1).effects (w.2.kind, w.2.id) = some w.2 ∧ w.2.kind = .start ∧
      ∃ x, (world (r.state n)).dispatch.issues w.1 = some x ∧ w.2.epoch < x.modeEpoch)
    (fun r _ n w => ¬ AppliedFleetEffect r n w.1 w.2.id w.2.kind)
    (fun r b n w => AppliedFleetEffect r n w.1 w.2.id w.2.kind ∧ b.effectAt n w.1 w.2)

def r12_26_nativeDrain (mutant : Rules) : Prop :=
  ExactControl mutant ModeFence false
    (fun r b n (w : IssueId × OpaqueModeDrain.Effect × OpaqueModeDrain.Mode) =>
      (r.state n).modeIssue = some w.1 ∧ w.2.1.kind ≠ .mergeAuthorization ∧
      (r.state n).mode.effects w.2.1.id = none ∧
      (b.modeLedger n w.1).effects (w.2.1.kind, w.2.1.id) = some w.2.1 ∧
      (b.modeLedger n w.1).nativeDispositions (w.2.1.kind, w.2.1.id) = none)
    (fun r b n w => ∃ m ≥ n, ∃ epoch, r.event m = .mode (.finishSwitch epoch w.2.2) ∧
      (b.modeLedger m w.1).nativeDispositions (w.2.1.kind, w.2.1.id) ≠ none)
    (fun r b n w => r.event n = .mode (.finishSwitch (r.state n).mode.epoch w.2.2) ∧
      (b.modeLedger (n + 1) w.1).nativeDispositions (w.2.1.kind, w.2.1.id) = none)

-- Sender traffic is not a fleet or timer event, even with a replay cursor.
example {r : Runner Original} {n : Nat} {action : SenderAction}
    (sender : r.senderEvent n = some action) : timedEvent (r.event n) = none := by
  have step := r.valid n
  rw [sender] at step
  rw [step.1]
  rfl

end Engine.V7.Contracts
