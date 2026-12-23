import Engine.RuleRunner

/-! Statement targets for the approved stepless design, scoped by INFRA-3570 v168.
Every observation is taken at an index of `RuleRunner.Run`; no fairness or
reachability is inherited from a projection. See `../CONTRACTS.md`. -/
namespace Engine.V7.Contracts

open Engine.V6
open TimedFleet
abbrev Runner := RuleRunner.Run
abbrev Rules := RuleRunner.Rules
abbrev Original : Rules := {}

@[reducible] def timed (s : RuleRunner.State) := s.fleet
@[reducible] def fleet (s : RuleRunner.State) := s.fleet.fleet
@[reducible] def world (s : RuleRunner.State) := s.fleet.fleet.engine.world

-- Mode, transport and replay may be attached at boot, but cannot seed work.
def Boots {rules : Rules} (r : Runner rules) : Prop :=
  let s := r.state 0
  (∃ capacity startLimit backoffCap,
    s.fleet = { fleet := { engine := { world := {}, capacity } }, startLimit, backoffCap }) ∧
  (∃ mode, s.mode = OpaqueModeDrain.initial mode) ∧
  (∀ c, s.gap = some c → c = (GapControls.initial s.fleet).cursor) ∧
  (∀ c, s.request = some c → c = { id := c.id })

-- Recognize both routings of a timed input; neither is a projected run.
def timedEvent : RuleRunner.Event → Option TimedFleet.Event
  | .fleet e | .gap (.fleet e) => some e
  | _ => none

def Seen {rules : Rules} (r : Runner rules) (n : Nat) (e : TimedFleet.Event) : Prop :=
  timedEvent (r.event n) = some e

def Services {rules : Rules} (r : Runner rules) (p : Part) (selects : RuleRunner.Event → Prop) : Prop :=
  ∀ n, (∀ k ≥ n, ∃ m ≥ k, ∃ e t, selects e ∧ RuleRunner.Step rules (r.state m) p e t) →
    ∃ m ≥ n, r.owner m = p ∧ selects (r.event m)

def DaemonHandler : TimedFleet.Event → Prop
  | .worker .. | .send _ | .timeout _ | .retire _
  | .parentDelivered .. | .base (.admission (.reserve _)) | .base (.admission (.release _))
  | .base (.work (.enqueue _)) | .base (.engine (.enqueue _))
  | .base (.engine (.engine (.wakePersonWait _))) | .base (.engine (.engine (.nudgeArchitect _))) => True
  | _ => False

def DispatchHandler : TimedFleet.Event → Prop
  | .base (.admission (.reply _)) | .base (.work (.answer _)) | .base (.terminal (.answer _))
  | .base (.engine (.commit _)) | .base (.engine (.refuseStaleDuty _))
  | .base (.engine (.commitParentChoice _)) | .base (.engine (.commitParentEffect _))
  | .base (.engine (.cancelParentChoice _)) | .base (.engine (.stopForChild _)) => True
  | _ => False

def DaemonService {rules : Rules} (r : Runner rules) : Prop :=
  (∀ e, DaemonHandler e → Services r .daemon fun input => timedEvent input = some e) ∧
  (∀ key, Services r .daemon fun input => ∃ id, timedEvent input = some (.start key id)) ∧
  (∀ id, Services r .daemon (· = .gap (.endObsolete id))) ∧
  (∀ id, Services r .daemon (· = .request (.retry id)))

def DispatchService {rules : Rules} (r : Runner rules) : Prop :=
  ∀ e, DispatchHandler e → Services r .dispatch fun input => timedEvent input = some e

def EnvoyService {rules : Rules} (r : Runner rules) : Prop :=
  (∀ id, Services r .daemon (· = .request (.receive id))) ∧
  (∀ id, Services r .dispatch (· = .request (.publish id))) ∧
  (Services r .daemon fun input => ∃ mark, input = .gap (.reconnect mark))

def ClockRuns {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n deadline, ∃ m ≥ n, deadline ≤ (timed (r.state m)).now

-- These are boundary records absent from the pinned runner. They label its
-- inputs and effects, not an alternative transition relation. A proof must
-- build this observation from the owning input or commit, not postulate it.
inductive DutyId where
  | work (id : Nat) | parent (id : ParentDutyKey) | refusal (id : Nat)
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

structure RetentionRecord where
  architect : SessionId
  worker : SessionId
  deadline : Nat
  reason : String

inductive RequestRef where
  | work (id : Nat) | grant (id : Nat) | terminal (id : Nat) | parent (id : ParentDutyKey)
  deriving DecidableEq

inductive ReplyPayload where
  | work (reply : WorkReply) | grant (reply : Admission.Reply) | terminal (reply : TerminalReply)
  | parentCommitted (duty : ParentDuty) | parentRefused

structure Boundary where
  blockers : Nat → IssueId → Option (Nat × Bool)
  creationOrder : IssueId → Nat
  runtimeReady : Nat → SessionId → Prop
  deliveryReceipts : Nat → DutyId → SessionId → Prop
  sourceCommit : Nat → Option (SourceId × EscalationKey × Nat)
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
  notice : Nat → IssueId → Part → Option IssueId → Prop
  trainApproved : Nat → IssueId → Nat → Nat → Prop
  deliveryRevision : Nat → IssueId → Nat → Option Nat
  implementationTask : IssueId → Nat → Nat → Nat → Prop
  taskImplementer : IssueId → Nat → Nat → Nat → Nat → Prop
  taskPass : Nat → IssueId → Nat → Nat → Nat → Nat → Prop
  modeLedger : Nat → IssueId → OpaqueModeDrain.State
  effectAt : Nat → IssueId → OpaqueModeDrain.Effect → Prop
  trainOutcome : Nat → IssueId → Nat → Nat → Option TrainResult
  lostReply : Nat → RequestRef → Prop
  retrySent : Nat → RequestRef → Prop
  senderReceipt : Nat → RequestRef → Option ReplyPayload

/-- An admitted architect is owed only if no current attempt is doing or
    starting its job. A running row does not create another start debt. -/
def ArchitectOwed (s : RuleRunner.State) (key : EscalationKey) : Prop :=
  (fleet s).admission.wanted key ∧ ¬ LiveOrReplacing (world s) key

def OfferedStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (key : EscalationKey) : Prop :=
  ArchitectOwed (r.state n) key ∧ (fleet (r.state n)).startsOpen ∧
    ((fleet (r.state n)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state n)).now ∧
    ∃ x, (world (r.state n)).dispatch.issues key.issue = some x ∧ x.stepless = true ∧
      (∀ id a, (world (r.state n)).daemon.attempts id = some a → a.key = key →
        a.phase ≠ .ended → b.attemptMode id = x.modeEpoch → a.role ≠ .architect)

def WorkerOwed (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : Prop :=
  (timed s).current key ∧ (fleet s).hasAdmittedSlot key ∧
    (world s).daemon.attempts id = none ∧
    ∃ req work, (world s).dispatch.work key.issue req = some work ∧
      req.runEpoch = key.epoch ∧ work.worker = id

def StartWritten {rules : Rules} (r : Runner rules) (n : Nat) (id : SessionId) (ticket : StartClock) : Prop :=
  (timed (r.state n)).starts id = none ∧ (timed (r.state (n + 1))).starts id = some ticket ∧
    (world (r.state (n + 1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩

def SubmittedStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (id : SessionId)
    (ticket : StartClock) : Prop :=
  StartWritten r n id ticket ∧
  (ticket.role = .architect ∧ OfferedStart r b n ticket.key ∨
   ticket.role = .worker ∧ (fleet (r.state n)).hasAdmittedSlot ticket.key ∧
     ∃ req work, (world (r.state n)).dispatch.work ticket.key.issue req = some work ∧
       req.runEpoch = ticket.key.epoch ∧ work.worker = id)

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
    (∀ key, ArchitectOwed s key →
      ∃ m, inGap m ∧ (noLongerOwed m key ∨ (world (r.state m)).openPersonWait key ∨
        ∃ before id ticket, n < before ∧ before < m ∧ ticket.key = key ∧ ticket.role = .architect ∧
          SubmittedStart r b before id ticket ∧ StartSent r m id key)) ∧
    (∀ key id, WorkerOwed s key id →
      ∃ m, inGap m ∧ (noLongerOwed m key ∨ b.cancelledStart m id ∨
        ∃ before ticket, n < before ∧ before < m ∧ ticket.key = key ∧ ticket.role = .worker ∧
          SubmittedStart r b before id ticket ∧ StartSent r m id key)) ∧
    (∀ id ticket, PendingStart s id ticket → ¬ StartNoLongerOwed r b (n + 1) id ticket.key →
      ∃ m, inGap m ∧ (StartSent r m id ticket.key ∨ (StartNoLongerOwed r b m id ticket.key ∧
        (timed (r.state (m + 1))).results id = some (.obsolete (timed (r.state m)).now))))

def StartProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n key, OfferedStart r b n key → ∃ m ≥ n,
    (∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r b m id ticket) ∨
    IssueReplaced r m key ∨ (world (r.state m)).openPersonWait key ∨ PausedFrom r m (ArchitectOwed · key) ∨
    (∃ x y, (world (r.state n)).dispatch.issues key.issue = some x ∧
       (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch)) ∧
  (∀ n key id, WorkerOwed (r.state n) key id → (fleet (r.state n)).startsOpen →
    ∃ m ≥ n, (∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r b m id ticket) ∨
      IssueReplaced r m key ∨ b.cancelledStart m id ∨ PausedFrom r m (WorkerOwed · key id)) ∧
  (∀ n id ticket, SubmittedStart r b n id ticket →
    ((∃ m > n, StartDisposition r b m id ticket) ∨ ∃ m > n, PausedFrom r m (PendingStart · id ticket)) ∧
    ((∃ m > n, StartSettled r b m id ticket) ∨ ∃ m > n, PausedFrom r m (PendingStart · id ticket))) ∧
  (∀ n id ticket, StartWritten r n id ticket → SubmittedStart r b n id ticket) ∧
  (∀ n id key, (fleet (r.state n)).engine.failures id = none →
    (∃ cause, (fleet (r.state (n + 1))).engine.failures id = some cause) →
    (world (r.state n)).daemon.attempts id = some ⟨key, .architect, .pending⟩ →
    ((fleet (r.state (n + 1))).admission.wanted key →
      ArchitectOwed (r.state (n + 1)) key ∧ key ∉ (world (r.state (n + 1))).daemon.exhausted ∧
      ∃ retry, (fleet (r.state (n + 1))).engine.retries key = some retry ∧
        retry.nextAt ≤ (timed (r.state n)).now + (timed (r.state n)).backoffCap))

def DutyOpen (s : RuleRunner.State) (key : EscalationKey) : DutyId → Prop
  | .work id => ∃ d, (world s).dispatch.obligations id = some d ∧ d.key = key ∧
      (world s).dispatch.decided id = none
  | .parent id => id.parent = key ∧ id.current (world s) ∧
      (∃ d, (fleet s).engine.owed id = some d) ∧ (fleet s).engine.decisions id = none ∧
      (fleet s).engine.cancelledChoices id = none
  | .refusal id => ∃ d, (timed s).refusalDuties id = some d ∧ d.key = key ∧
      (timed s).refusalDecisions id = none

def ReadDuty {rules : Rules} (r : Runner rules) (b : Boundary) (m : Nat) (id : DutyId)
    (key : EscalationKey) (attempt : SessionId) : Prop :=
  (world (r.state (m + 1))).currentArchitect key attempt ∧
  (timed (r.state (m + 1))).current key ∧
  (match id with
   | .parent d => (timed (r.state m)).deliveries (d, attempt) = none ∧
       (timed (r.state (m + 1))).deliveries (d, attempt) = some ()
   | _ => b.deliveryReceipts m id attempt)

def DutyExecutable (s : RuleRunner.State) (key : EscalationKey) (duty : DutyId) : Prop :=
  DutyOpen s key duty ∧ (timed s).current key ∧ (fleet s).hasAdmittedSlot key ∧
    (¬ (world s).openPersonWait key) ∧
    ((∃ a, (world s).currentArchitect key a) ∨ (fleet s).startsOpen)

def FirstExecutable {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) (duty : DutyId) : Prop :=
  DutyExecutable (r.state n) key duty ∧ ∀ m < n, ¬ DutyExecutable (r.state m) key duty

def DeliveryOutcome {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) (duty : DutyId) : Prop :=
  (∃ h < n, ∃ attempt, ReadDuty r b h duty key attempt ∧ (world (r.state n)).currentArchitect key attempt) ∨
  ∃ m ≥ n, (∃ attempt, DutyOpen (r.state m) key duty ∧ ReadDuty r b m duty key attempt) ∨
    IssueReplaced r m key ∨ ¬ DutyOpen (r.state m) key duty

def LiveDelivery {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key duty attempt, FirstExecutable r n key duty → (world (r.state n)).currentArchitect key attempt →
    DeliveryOutcome r b n key duty
    ∨ ∃ m ≥ n, ¬ (world (r.state m)).currentArchitect key attempt ∧
      (DutyOpen (r.state m) key duty → ArchitectOwed (r.state m) key ∨
        ∃ fresh, fresh ≠ attempt ∧ (world (r.state m)).currentArchitect key fresh)

def RuntimeAvailable {rules : Rules} (r : Runner rules) (b : Boundary) (send : Nat)
    (id : SessionId) (ticket : StartClock) : Prop :=
  (timed (r.state send)).starts id = some ticket ∧ StartSent r send id ticket.key ∧
  ∃ arrival > send, (timed (r.state arrival)).now < ticket.dueAt ∧ b.runtimeReady arrival id ∧
    (timed (r.state arrival)).results id = none ∧ (timed (r.state arrival)).current ticket.key

def ReadyFrameService {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ id n,
    (∀ k ≥ n, ∃ m ≥ k, (∃ h ≤ m, b.runtimeReady h id) ∧
      ∃ e t, timedEvent e = some (.connected id) ∧ RuleRunner.Step rules (r.state m) .daemon e t) →
    ∃ m ≥ n, r.owner m = .daemon ∧ Seen r m (.connected id)

def FreshDelivery {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key duty, FirstExecutable r n key duty →
    ReadyFrameService r b →
    (∃ send ≥ n, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧
      ¬ (∃ a, (world (r.state send)).currentArchitect key a) ∧
      DutyOpen (r.state send) key duty ∧ RuntimeAvailable r b send id ticket) →
    DeliveryOutcome r b n key duty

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

def r9A {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  StartProgress r b ∧ ReleaseGap r b ∧ WorkSubmission r ∧ OutboxProgress r ∧ SourceAtomic r b ∧ ReportAtomic r ∧ LiveDelivery r b ∧
  FreshDelivery r b

def Enabled {rules : Rules} (s : RuleRunner.State) (p : Part) (e : TimedFleet.Event) : Prop :=
  ∃ output, RuleRunner.Step rules s p (.fleet e) output ∨ RuleRunner.Step rules s p (.gap (.fleet e)) output

def CurrentWait (s : RuleRunner.State) (key : EscalationKey) (askId : Nat) : Prop :=
  ∃ ask, (world s).dispatch.personAsks askId = some ask ∧ ask.key = key ∧
    (world s).agents.personAskIntents askId = some ask ∧
    (world s).daemon.personWaits key.issue = some askId ∧
    (world s).agents.personWaitIntents key.issue = some askId ∧ (timed s).current key

def LiveRelease {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  (ArchitectOwed (r.state n) key ∨ (∃ id, WorkerOwed (r.state n) key id) ∨
    ∃ id ticket, ticket.key = key ∧ PendingStart (r.state n) id ticket) ∧ ∃ m < n, ∃ episode actor,
    Seen r m (.beginRelease episode) ∧
    (fleet (r.state n)).release = .active episode ∧ (timed (r.state n)).releaseActor = some actor ∧
    (∀ k, m < k → k ≤ n → (fleet (r.state k)).release = .active episode)

def WakeProgress {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n key ask, CurrentWait (r.state n) key ask →
    (world (r.state n)).dispatch.personAnswers ask = some () →
    ∃ m ≥ n, IssueReplaced r m key ∨
      (Seen r m (.base (.engine (.engine (.wakePersonWait key.issue)))) ∧
        (world (r.state (m + 1))).daemon.personWaits key.issue = none ∧
        (fleet (r.state (m + 1))).hasAdmittedSlot key ∧
        (ArchitectOwed (r.state (m + 1)) key ∨
          ∃ attempt id, (world (r.state (m + 1))).currentArchitect key attempt ∧
            DutyOpen (r.state (m + 1)) key id))

def KeepPersonWait {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key ask, CurrentWait (r.state n) key ask →
    (world (r.state n)).dispatch.personAnswers ask = none →
    (fleet (r.state n)).hasAdmittedSlot key →
    (¬ ∃ id, Seen r n (.start key id)) ∧ ¬ b.askEscalated n ask ∧
    ((timed (r.state (n + 1))).current key →
      (fleet (r.state (n + 1))).hasAdmittedSlot key ∧
      (world (r.state (n + 1))).daemon.personWaits key.issue = some ask) ∧
    ((world (r.state (n + 1))).dispatch.personAnswers ask = some () →
      ∃ payload, (world (r.state n)).dispatch.personAsks ask = some payload ∧ b.personAnswer n ask payload.recipient)

def Working (s : RuleRunner.State) (key : EscalationKey) : Prop :=
  (fleet s).hasAdmittedSlot key ∨ ∃ res ∈ (fleet s).occupied, res.key = key ∧
    res.route = .needsGrant ∧ (fleet s).grants res.id = some res ∧ (fleet s).grantReplies res.id = none

def PendingGrant {rules : Rules} (s : RuleRunner.State) (key : EscalationKey) : Prop :=
  ∃ res ∈ (fleet s).occupied, res.key = key ∧ res.route = .needsGrant ∧
    (fleet s).grants res.id = some res ∧ (fleet s).grantReplies res.id = none ∧
    Enabled (rules := rules) s .dispatch (.base (.admission (.reply res.id)))

def ExecutableDuty {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat)
    (key : EscalationKey) : Prop :=
  let s := r.state n
  PendingGrant (rules := rules) s key ∨
  (ArchitectOwed s key ∧ ∃ m ≥ n, IssueReplaced r m key ∨ LiveRelease r m key ∨
    (∃ id ticket, SubmittedStart r b m id ticket ∧ ticket.key = key) ∨
    (∃ ask, CurrentWait (r.state m) key ask ∧ (world (r.state m)).dispatch.personAnswers ask = none)) ∨
  (∃ id ticket, (timed s).starts id = some ticket ∧ ticket.key = key ∧ (timed s).results id = none ∧
    (world s).daemon.attempts id = some ⟨key, ticket.role, .pending⟩ ∧
    ∃ m ≥ n, StartSettled r b m id ticket) ∨
  (∃ ask, CurrentWait s key ask ∧ (world s).dispatch.personAnswers ask = some () ∧
    ∃ m ≥ n, IssueReplaced r m key ∨
      (Seen r m (.base (.engine (.engine (.wakePersonWait key.issue)))) ∧
       (world (r.state m)).daemon.personWaits key.issue = some ask ∧
       (world (r.state (m + 1))).daemon.personWaits key.issue = none)) ∨
  (∃ id req, (fleet s).finalRequests id = some req ∧ req.key = key ∧ (fleet s).finalReplies id = none ∧
    Enabled (rules := rules) s .dispatch (.base (.terminal (.answer id)))) ∨
  (∃ id req, (fleet s).workRequests id = some req ∧ (fleet s).workReplies id = none ∧
    (match req with
      | .deliver report => ∃ a, (world s).agents.reports report = some a ∧ a.key = key
      | .commit issue req => issue = key.issue ∧ req.runEpoch = key.epoch) ∧
    Enabled (rules := rules) s .dispatch (.base (.work (.answer id)))) ∨
  (∃ attempt, (world s).currentArchitect key attempt ∧
    ((∃ id, DutyOpen s key id ∧ DeliveryOutcome r b n key id) ∨ (b.awaitingChoice n key ∧
      ∃ m ≥ n, b.choiceAction m key ∨ IssueReplaced r m key ∨
        LiveRelease r m key ∨
        (ArchitectOwed (r.state m) key ∧ ∃ k ≥ m, ∃ id ticket,
          ticket.key = key ∧ id ≠ attempt ∧ SubmittedStart r b k id ticket))) ∧ (timed s).current key) ∨
  (∃ id, WorkerOwed s key id ∧ Enabled (rules := rules) s .daemon (.worker key id))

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

def SilentReplacement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n key id d attempt, (world (r.state n)).dispatch.obligations id = some d → d.key = key →
    (world (r.state n)).dispatch.decided id = none →
    (world (r.state n)).currentArchitect key attempt → d.deadline ≤ (timed (r.state n)).now →
    ∃ m ≥ n, (world (r.state (m + 1))).dispatch.decided id ≠ none ∨ IssueReplaced r m key ∨
      (∃ t, (world (r.state (m + 1))).daemon.nudged id = some t ∧ t ≤ (timed (r.state m)).now ∧
        ∃ k ≥ m, (world (r.state (k + 1))).dispatch.decided id ≠ none ∨ IssueReplaced r k key ∨
          RetainedOn r b k id d attempt ∨
          (t + b.replaceLimit key.issue ≤ (timed (r.state k)).now ∧
            (world (r.state (k + 1))).daemon.attempts attempt = some ⟨key, .architect, .ended⟩ ∧
            (ArchitectOwed (r.state (k + 1)) key ∨
              ∃ next ticket, next ≠ attempt ∧ ticket.key = key ∧ SubmittedStart r b k next ticket)))

def r9B {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n key x, Working (r.state n) key → (world (r.state n)).dispatch.issues key.issue = some x →
    x.key key.issue = key → x.row.status ≠ .done → (∀ stop, x.stopped = some stop → stop.stopped ≠ key) →
    ExecutableDuty r b n key ∨ LiveRelease r n key ∨
      ∃ ask, CurrentWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) ∧
  KeepPersonWait r b ∧ WakeProgress r ∧ ParentProgress r b ∧ SilentReplacement r b ∧ WorkerRetention r b

def FinalClose {rules : Rules} (r : Runner rules) (n : Nat) (key : EscalationKey) : Prop :=
  ∀ m ≥ n, ∀ id decision, (world (r.state m)).agents.decisions id ≠ some decision →
    (world (r.state (m + 1))).agents.decisions id = some decision → decision.key ≠ key

def TerminalEffect (req : TerminalRequest) (w : World) : Prop :=
  match req with
  | .close key _ _ _ => ∃ x, w.dispatch.issues key.issue = some x ∧ x.closed = some key ∧ x.row.status = .done
  | .stop key actor _ _ => ∃ x, w.dispatch.issues key.issue = some x ∧
      x.stopped = some ⟨key, actor, key.epoch + 1⟩ ∧ x.row.status = .backlog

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
          ∃ duty, (timed (r.state (m + 1))).refusalDuties id = some duty ∧ duty.key = req.key)))

def singleOwnership {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n, let s := r.state n; let t := r.state (n + 1); let p := r.owner n
    (∀ f : FleetFact, p ≠ f.owner → (timed t).read f = (timed s).read f) ∧
    (p ≠ .dispatch → t.mode.phase = s.mode.phase ∧ t.mode.epoch = s.mode.epoch ∧
      t.mode.dispositions = s.mode.dispositions ∧ t.mode.process = s.mode.process) ∧
    (∀ id effect, t.mode.effects id = some effect → s.mode.effects id ≠ some effect →
      p = effect.kind.consumer) ∧
    (∀ id effect, s.mode.effects id = some effect → t.mode.receipts id ≠ s.mode.receipts id →
      p = effect.kind.consumer) ∧
    (p ≠ .daemon → (t.gap.map fun c => (c.observed, c.connected, c.acknowledged)) =
      (s.gap.map fun c => (c.observed, c.connected, c.acknowledged)) ∧
      (t.request.map RequestTransport.Cursor.receipt) = (s.request.map RequestTransport.Cursor.receipt) ∧
      (t.request.map RequestTransport.Cursor.timedOut) = (s.request.map RequestTransport.Cursor.timedOut)) ∧
    (p ≠ .dispatch → (t.gap.map GapControls.Cursor.published) = (s.gap.map GapControls.Cursor.published)) ∧
    (∀ c d, s.request = some c → t.request = some d → c.wire ≠ d.wire →
      (r.event n = .request (.publish c.id) ∧ p = .dispatch ∧ d.wire = (fleet s).workReplies c.id) ∨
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
  ∀ n res before after stop, res ∈ (fleet (r.state n)).occupied →
    (world (r.state n)).dispatch.issues res.key.issue = some before →
    (world (r.state (n + 1))).dispatch.issues res.key.issue = some after →
    res.key = before.key res.key.issue → before.stopped ≠ some stop →
    after.stopped = some stop → stop.stopped = res.key → r.owner n = .dispatch →
    ∃ m > n, ∀ k ≥ m, res ∉ (fleet (r.state k)).occupied

def admission {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ReserveSafe r b ∧ GrantSafe r b ∧ FirstTurnSafe r ∧ SlotRetention r ∧ SlotDischarge r

def EpochSafe {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n key id, (Seen r n (.start key id) ∨ Seen r n (.worker key id) ∨
    ((∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key = key) ∧
      (Seen r n (.send id) ∨ Seen r n (.connected id)))) →
    (timed (r.state n)).current key ∧
    (∀ old a, (world (r.state n)).daemon.attempts old = some a → a.key.issue = key.issue →
      a.key.epoch < key.epoch → a.phase = .ended)

def NewStop {rules : Rules} (r : Runner rules) (n : Nat) (stop : StopReceipt) : Prop :=
  r.owner n = .dispatch ∧ ∃ before after,
    (world (r.state n)).dispatch.issues stop.stopped.issue = some before ∧
    (world (r.state (n + 1))).dispatch.issues stop.stopped.issue = some after ∧
    before.key stop.stopped.issue = stop.stopped ∧ before.stopped ≠ some stop ∧
    after.stopped = some stop ∧ after.row.basis.epoch = stop.newEpoch

def StopFeedWithinBound {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n stop, NewStop r n stop →
    b.stopFeedBound stop.stopped.issue ≤ b.stopLimit stop.stopped.issue ∧
    ∃ k > n, b.stopFeedInput k stop ∧
      (timed (r.state k)).now ≤ (timed (r.state (n + 1))).now + b.stopFeedBound stop.stopped.issue

def Retirement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  StopFeedWithinBound r b →
  ∀ n stop old a, NewStop r n stop → (world (r.state (n + 1))).daemon.attempts old = some a →
    a.key.issue = stop.stopped.issue → a.key.epoch < stop.newEpoch → a.phase ≠ .ended →
    ∃ m > n, (timed (r.state (m + 1))).now ≤ (timed (r.state (n + 1))).now + b.stopLimit stop.stopped.issue ∧
      (world (r.state (m + 1))).daemon.attempts old = some { a with phase := .ended }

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
    ∃ m ≥ n, r.event m = .request (.retry id) ∧
      ∃ k ≥ m, ∃ reply next, (r.state (k + 1)).request = some next ∧ next.id = id ∧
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

def RecoveryRecords {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  SourceAtomic r b ∧ ReportAtomic r ∧
  (∀ n id key d, (world (r.state n)).dispatch.obligations id = some d → d.key = key →
    (∃ m ≥ n, (world (r.state m)).agents.decisions id ≠ none) →
    ∃ m ≥ n, (world (r.state m)).dispatch.decided id ≠ none ∨ IssueReplaced r m key ∨
      ∃ decision, (world (r.state m)).agents.decisions id = some decision ∧
        ∃ req, (fleet (r.state m)).workRequests req = some (.commit key.issue decision.request) ∧
          (fleet (r.state m)).workReplies req = some .preconditionFailed) ∧
  (∀ n i id d action, (world (r.state n)).dispatch.obligations id = some d → d.key.issue = i →
    (world (r.state n)).dispatch.decided id ≠ none → b.actionOf i id action →
    ∃ m ≥ n, b.actionIntent m i action ∨ IssueReplaced r m d.key) ∧
  (∀ n i action, b.actionIntent n i action →
    ∃ m ≥ n, b.actionReceipt m i action ∨
      (∃ d id, b.actionOf i id action ∧ (world (r.state n)).dispatch.obligations id = some d ∧
        d.key.issue = i ∧ IssueReplaced r m d.key))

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

def WorkerDeadline {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n id key since, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    (world (r.state n)).daemon.clocks id = some since →
    since + b.workerLimit key.issue ≤ (timed (r.state n)).now →
    ∃ m ≥ n, (b.workerActivity m id ∧ ¬ b.stillWorking m id ∧ ¬ b.keepRunning m id) ∨
      IssueReplaced r m key ∨ b.workerExhausted m id ∨
      ∃ obligation, b.sourceCommit m = some (.session id since, key, obligation) ∧
        DutyOpen (r.state (m + 1)) key (.work obligation)) ∧
  (∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerBudget key.issue ≤ b.workerSpent n id →
    ∃ m ≥ n, IssueReplaced r m key ∨
      (b.workerExhausted m id ∧
       (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩)) ∧
  (∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerSpent n id ≤ b.workerSpent (n + 1) id ∧
    ((b.stillWorking n id ∨ b.keepRunning n id) → ¬ b.workerActivity n id ∧
      (world (r.state (n + 1))).daemon.clocks id = (world (r.state n)).daemon.clocks id))

def OncePerAction {rules : Rules} (_r : Runner rules) (b : Boundary) : Prop :=
  ∀ n m i a, b.actionReceipt n i a → b.actionReceipt m i a → n = m

def RouteNotice {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n issue recipient target, b.notice n issue recipient target →
    recipient = .agent ∧ (target = some issue ∨
      (∃ k, k.child.issue = issue ∧ target = some k.parent.issue ∧ ParentDue (r.state n) b k))

-- Compare the full successors on the same runner, including gap, request and
-- mode paths. An external Git observation can vary; Dispatch input cannot.
def NoGitRead {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n, r.owner n = .daemon → (∀ e, r.event n ≠ .merge e) →
    ∀ other, RuleRunner.Step rules { r.state n with merge := other } .daemon (r.event n)
      { r.state (n + 1) with merge := other }

def ParentStop {rules : Rules} (r : Runner rules) : Prop :=
  ∀ n p a stopped, (world (r.state n)).dispatch.issues p = some a →
    (world (r.state (n + 1))).dispatch.issues p = some stopped → stopped.stopped ≠ a.stopped →
    ∀ child row actor, child ≠ p → (world (r.state n)).dispatch.parents child = some p →
      (world (r.state n)).dispatch.issues child = some row → row.row.status ≠ .done →
      stopped.stopped = some ⟨a.key p, actor, (a.key p).epoch + 1⟩ →
      (world (r.state (n + 1))).dispatch.issues child = some (row.withStop (row.key child) actor)

def AppliedFleetEffect {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId)
    (id : Nat) (kind : OpaqueModeDrain.Kind) : Prop :=
  let s := r.state n
  let t := r.state (n + 1)
  (kind = .start ∧ ((∃ key, key.issue = issue ∧ (Seen r n (.start key id) ∨ Seen r n (.worker key id))) ∨
    (∃ a, (world s).daemon.attempts id = some a ∧ a.key.issue = issue ∧ Seen r n (.send id)))) ∨
  (kind = .executionGrant ∧
    ((∃ a, (world s).daemon.attempts id = some a ∧ a.key.issue = issue ∧ Seen r n (.connected id)) ∨
     (∃ res grant, (fleet s).grants id = some res ∧ res.key.issue = issue ∧
      (fleet s).grantReplies id = none ∧ (fleet t).grantReplies id = some (.committed grant)))) ∨
  (kind = .reportAcceptance ∧ ∃ report, (world s).dispatch.recordedReports id = none ∧
    (world t).dispatch.recordedReports id = some report ∧ report.key.issue = issue) ∨
  (kind = .request ∧
    ((∃ decision, (world s).agents.decisions id = some decision ∧ decision.key.issue = issue ∧
      (world s).dispatch.decided id = none ∧ (world t).dispatch.decided id = some decision.work) ∨
     (∃ req, (fleet s).finalRequests id = some req ∧ req.key.issue = issue ∧
      (fleet s).finalReplies id = none ∧ (fleet t).finalReplies id = some .committed))) ∨
  (∃ wait, kind = .wait wait.deadline ∧ wait.id = id ∧
    (world s).daemon.acceptedWaits issue ≠ some wait ∧ (world t).daemon.acceptedWaits issue = some wait)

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
      (b.modeLedger n issue).effects effect.id = some effect ∧ effect.epoch = x.modeEpoch ∧
      (b.modeLedger n issue).phase = .active effect.mode ∧
      (b.modeLedger (n + 1) issue).receipts effect.id = some effect.epoch) ∧
  (∀ n issue id kind, AppliedFleetEffect r n issue id kind →
    ∃ effect, b.effectAt n issue effect ∧ effect.id = id ∧ effect.kind = kind)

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
    ∃ m ≤ n, ∃ rev key id, key.issue = issue ∧ b.deliveryRevision n issue pr = some rev ∧
      b.sourceCommit m = some (.finalized pr rev .landedProtected, key, id) ∧
      ∃ k ≤ m, b.trainOutcome k issue pr rev = some .landedProtected

def OpaqueTrain {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  IndependentPass b ∧ FinalizedDelivery r b ∧
  (TrainAvailable b → ∀ n issue pr rev, b.trainApproved n issue pr rev →
    ∃ m ≥ n, ∃ key id result, key.issue = issue ∧
      b.sourceCommit m = some (.finalized pr rev result, key, id) ∧
      ∃ k, n ≤ k ∧ k ≤ m ∧ b.trainOutcome k issue pr rev = some result)

abbrev Scenario (rules : Rules) := Runner rules → Boundary → Prop

def Temporal {rules : Rules} (r : Runner rules) : Prop :=
  DaemonService r ∧ DispatchService r ∧ EnvoyService r ∧ ClockRuns r

inductive Input where
  | ready (attempt : SessionId)
  | personAnswer (ask recipient : Nat)
  | stopFeed (receipt : StopReceipt)
  | trainResult (issue : IssueId) (pr revision : Nat) (result : TrainResult)
  | pass (issue : IssueId) (pr revision task verifier : Nat)
  | implementation (issue : IssueId) (pr revision task author : Nat)
  | releaseBegin (episode : Nat) | releaseEnd (episode : Nat)
  | wireLoss (request : Nat)
  | replyLoss (request : RequestRef)
  | agent (event : TimedFleet.Event)
  | controller (event : TimedFleet.Event)
  | disconnect
  | dispatch (event : TimedFleet.Event)

structure InputTrace where
  script : Nat → Option Input
  arrival : Nat → Option Nat

def InputTrace.at (input : InputTrace) (n : Nat) : Option Input :=
  (input.arrival n).bind input.script

def FitsInputs {rules : Rules} (r : Runner rules) (input : InputTrace) : Prop :=
  (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, input.at k = some (.ready id)) ∧
  (∀ n ask, Seen r n (.base (.engine (.engine (.answerAsk ask)))) →
    ∃ a, (world (r.state n)).dispatch.personAsks ask = some a ∧ input.at n = some (.personAnswer ask a.recipient)) ∧
  (∀ n e, Seen r n (.beginRelease e) → input.at n = some (.releaseBegin e)) ∧
  (∀ n e, Seen r n (.finishRelease e) → ∃ requested, input.at n = some (.releaseEnd requested) ∧ requested = e) ∧
  (∀ n id, r.event n = .request (.lose id) → input.at n = some (.wireLoss id)) ∧
  (∀ n, r.event n = .gap .disconnect → input.at n = some .disconnect) ∧
  (∀ n e, r.owner n = .agent → timedEvent (r.event n) = some e → input.at n = some (.agent e)) ∧
  (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e → input.at n = some (.controller e)) ∧
  (∀ index command, input.script index = some command →
    (∀ id, command ≠ .ready id) → ∃ n, input.arrival n = some index) ∧
  (∀ n index, input.arrival n = some index → input.script index ≠ none) ∧
  (∀ n m i j, n < m → input.arrival n = some i → input.arrival m = some j → i < j)

def ActualReport {rules : Rules} (r : Runner rules) (n id : Nat) (key : EscalationKey) (owed : Nat) : Prop :=
  ∃ a : AuthoredReport, (world (r.state n)).dispatch.recordedReports id = none ∧
    (world (r.state (n + 1))).dispatch.recordedReports id = some a ∧ a.key = key ∧ a.obligation = owed

def ActualCommit {rules : Rules} (r : Runner rules) (n : Nat) (issue : IssueId) : ActionId → Prop
  | .worker req => ∃ work attempt, (world (r.state n)).dispatch.work issue req = some work ∧
      Seen r n (.connected work.worker) ∧ (world (r.state (n + 1))).daemon.attempts work.worker = some attempt ∧
      attempt.key = ⟨issue, req.runEpoch⟩ ∧ attempt.phase = .running
  | .terminal id => ∃ req, (fleet (r.state n)).finalRequests id = some req ∧ req.key.issue = issue ∧
      (fleet (r.state n)).finalReplies id = none ∧ (fleet (r.state (n + 1))).finalReplies id = some .committed
  | .ask id => ∃ ask, (world (r.state n)).dispatch.personAsks id = none ∧
      (world (r.state (n + 1))).dispatch.personAsks id = some ask ∧ ask.key.issue = issue
  | .cancel id => ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key.issue = issue ∧
      a.phase ≠ .ended ∧ (world (r.state (n + 1))).daemon.attempts id = some { a with phase := .ended }

/-- The producer must derive both directions from this runner's input and
    write boundaries. Neither the original theorem nor a mutant can choose
    to hide a duplicate action or an atomic report failure in its observer. -/
def Observed {rules : Rules} (r : Runner rules) (input : InputTrace) (b : Boundary) : Prop :=
  (∀ n req, b.lostReply n req ↔
    (input.at n = some (.replyLoss req) ∨ ∃ id, req = .work id ∧ input.at n = some (.wireLoss id))) ∧
  (∀ n id, b.retrySent n (.work id) ↔ r.event n = .request (.retry id)) ∧
  (∀ n id reply, b.senderReceipt n (.work id) = some (.work reply) ↔
    r.event n = .request (.receive id) ∧ ∃ c, (r.state (n + 1)).request = some c ∧
      c.id = id ∧ c.receipt = some reply) ∧
  (∀ n id, b.runtimeReady n id ↔ input.at n = some (.ready id)) ∧
  (∀ n ask person, b.personAnswer n ask person ↔ input.at n = some (.personAnswer ask person)) ∧
  (∀ n receipt, b.stopFeedInput n receipt ↔ input.at n = some (.stopFeed receipt)) ∧
  (∀ n issue pr rev result, b.trainOutcome n issue pr rev = some result ↔
    input.at n = some (.trainResult issue pr rev result)) ∧
  (∀ n issue pr rev task who, b.taskPass n issue pr rev task who ↔
    ∃ m ≤ n, input.at m = some (.pass issue pr rev task who)) ∧
  (∀ issue pr rev task who, b.taskImplementer issue pr rev task who ↔
    ∃ index, input.script index = some (.implementation issue pr rev task who)) ∧
  (∀ issue pr rev task, b.implementationTask issue pr rev task ↔
    ∃ who, b.taskImplementer issue pr rev task who) ∧
  (∀ n id key owed, b.sourceCommit n = some (.report id, key, owed) ↔ ActualReport r n id key owed) ∧
  (∀ n ask, (world (r.state n)).dispatch.personAnswers ask = none →
    (world (r.state (n + 1))).dispatch.personAnswers ask = some () →
    ∃ record id, (world (r.state n)).dispatch.personAsks ask = some record ∧
      b.sourceCommit n = some (.answer ask, record.key, id) ∧ b.personAnswer n ask record.recipient) ∧
  (∀ n ask key id, b.sourceCommit n = some (.answer ask, key, id) →
    ∃ record, (world (r.state n)).dispatch.personAsks ask = some record ∧ record.key = key ∧
      (world (r.state n)).dispatch.personAnswers ask = none ∧
      (world (r.state (n + 1))).dispatch.personAnswers ask = some ()) ∧
  (∀ n issue action, b.actionReceipt n issue action ↔ ActualCommit r n issue action) ∧
  (∀ n, ∀ issue, (r.state n).modeIssue = some issue → b.modeLedger n issue = (r.state n).mode) ∧
  (∀ n id ticket, StartWritten r n id ticket →
    ∃ x, (world (r.state n)).dispatch.issues ticket.key.issue = some x ∧ b.attemptMode id = x.modeEpoch) ∧
  (∀ n pr rev result key id, b.sourceCommit n = some (.finalized pr rev result, key, id) →
    r.owner n = .dispatch ∧ Seen r n (.base (.engine (.engine (.basisRecorded key.issue)))) ∧
    ∃ k ≤ n, input.at k = some (.trainResult key.issue pr rev result))

def CertifiedOriginal (premise : Runner Original → Prop) (property : Scenario Original) : Prop :=
  (∀ (r : Runner Original) input, Boots r → FitsInputs r input → ∃ b, Observed r input b) ∧
  (∀ (r : Runner Original) input b, Boots r → FitsInputs r input → Observed r input b → premise r → property r b)

def R9A : Prop := CertifiedOriginal Temporal r9A
def R9B : Prop := CertifiedOriginal Temporal r9B
def R9C : Prop := CertifiedOriginal (fun r => DispatchService r ∧ EnvoyService r) (fun r _ => r9C r)
def R9Ownership : Prop := CertifiedOriginal (fun _ => True) (fun r _ => singleOwnership r)

def RootAlwaysFails (r : Runner Original) (b : Boundary) : Prop :=
  Boots r ∧ Temporal r ∧ StartProgress r b ∧ ∃ n key,
    (∀ m ≥ n, (world (r.state m)).dispatch.parents key.issue = none ∧
      (fleet (r.state m)).admission.wanted key ∧
      (∀ id, (world (r.state m)).daemon.attempts id ≠ some ⟨key, .architect, .running⟩) ∧
      (∀ p target, ¬ b.notice m key.issue p target)) ∧
    (∀ k ≥ n, ∃ m ≥ k, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧
      SubmittedStart r b m id ticket ∧ ∃ h > m, StartSent r h id key ∧
        ∃ l > h, ∃ cause, (fleet (r.state (l + 1))).engine.failures id = some cause ∧
          ArchitectOwed (r.state (l + 1)) key)

def SameInputs (a b : Boundary) : Prop :=
  a.creationOrder = b.creationOrder ∧
  a.admissionLimit = b.admissionLimit ∧ a.failureLimit = b.failureLimit ∧
  a.replaceLimit = b.replaceLimit ∧ a.stopLimit = b.stopLimit ∧ a.stopFeedBound = b.stopFeedBound ∧
  a.workerLimit = b.workerLimit ∧ a.workerBudget = b.workerBudget

structure Anchor where
  step : Nat
  issue : Option EscalationKey := none
  request : Option Nat := none
  attempt : Option SessionId := none
  parent : Option ParentDutyKey := none
  deadline : Option Nat := none

def Anchor.matches {rules : Rules} (r : Runner rules) (a : Anchor) : Prop :=
  (a.issue ≠ none ∨ a.request ≠ none ∨ a.attempt ≠ none ∨ a.parent ≠ none) ∧
  (∀ key, a.issue = some key → ∃ x, (world (r.state a.step)).dispatch.issues key.issue = some x ∧ x.key key.issue = key) ∧
  (∀ id, a.request = some id → (fleet (r.state a.step)).grants id ≠ none ∨
    (fleet (r.state a.step)).finalRequests id ≠ none ∨ (fleet (r.state a.step)).workRequests id ≠ none) ∧
  (∀ id, a.attempt = some id → ∃ attempt, (world (r.state a.step)).daemon.attempts id = some attempt ∧
    (∀ key, a.issue = some key → attempt.key = key)) ∧
  (∀ key, a.parent = some key → (world (r.state a.step)).dispatch.parents key.child.issue = some key.parent.issue) ∧
  (∀ d, a.deadline = some d → ∃ key, a.parent = some key ∧
    (fleet (r.state a.step)).engine.decisions { key with episode := key.episode - 1 } = some (.waitUntil d))

private def ExactlyOne : List Prop → Prop
  | [] => False
  | p :: ps => (p ∧ ∀ q ∈ ps, ¬ q) ∨ (¬ p ∧ ExactlyOne ps)

def SingleFault (m : Rules) : Prop :=
  ExactlyOne [m.fleet ≠ Original.fleet, m.merge ≠ Original.merge, m.mode ≠ Original.mode,
    m.admission ≠ Original.admission, m.gap ≠ Original.gap, m.readsGitBeforeSend ≠ Original.readsGitBeforeSend,
    m.request ≠ Original.request, m.parent ≠ Original.parent]

-- `stem` is the number of steps before the fault can change the execution.
-- `caseAt` names independently observable inputs at that boundary; `failsAt`
-- pins the failed arm, so a second unrelated error cannot certify the case.
def Control (mutant : Rules) (property : ∀ {rules}, Scenario rules) (_localFailure : Bool)
    (caseAt failsAt : ∀ {rules}, Runner rules → Boundary → Nat → Prop) : Prop :=
  SingleFault mutant ∧ CertifiedOriginal Temporal property ∧
  ∃ (good : Runner Original) (bad : Runner mutant) (g b : Boundary) (i j : InputTrace) (a : Anchor),
    Boots good ∧ Boots bad ∧
    FitsInputs good i ∧ FitsInputs bad j ∧ Observed good i g ∧ Observed bad j b ∧
    i.script = j.script ∧ Anchor.matches good a ∧ Anchor.matches bad a ∧
    (∀ n ≤ a.step, good.state n = bad.state n) ∧
    (∀ n < a.step, good.owner n = bad.owner n ∧ good.event n = bad.event n) ∧
    SameInputs g b ∧
    Temporal good ∧ Temporal bad ∧
    caseAt good g a.step ∧ caseAt bad b a.step ∧ property good g ∧ ¬ property bad b ∧ failsAt bad b a.step

def ExactControl {Witness : Type} (mutant : Rules) (property : ∀ {rules}, Scenario rules) (_localFailure : Bool)
    (trigger goodOutcome badOutcome : ∀ {rules}, Runner rules → Boundary → Nat → Witness → Prop) : Prop :=
  SingleFault mutant ∧ CertifiedOriginal Temporal property ∧
  ∃ (good : Runner Original) (bad : Runner mutant) (g b : Boundary) (i j : InputTrace) (n : Nat) (w : Witness),
    Boots good ∧ Boots bad ∧ FitsInputs good i ∧ FitsInputs bad j ∧ Observed good i g ∧ Observed bad j b ∧
    i.script = j.script ∧ SameInputs g b ∧
    (∀ m ≤ n, good.state m = bad.state m) ∧
    (∀ m < n, good.owner m = bad.owner m ∧ good.event m = bad.event m) ∧
    Temporal good ∧ Temporal bad ∧
    trigger good g n w ∧ trigger bad b n w ∧ goodOutcome good g n w ∧ badOutcome bad b n w ∧
    property good g ∧ ¬ property bad b

def AnyCase {rules : Rules} (_ : Runner rules) (_ : Boundary) (_ : Nat) : Prop := True

def AtOwed {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) : Prop :=
  ∃ key, OfferedStart r b n key

def AtGrantCrash {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) : Prop :=
  AtOwed r b n ∧ Seen r n (.base (.engine (.engine .reboot))) ∧
    ∃ res ∈ (fleet (r.state n)).occupied, res.route = .needsGrant ∧
      OfferedStart r b n res.key ∧ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant)

def MissedOwedStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (key : EscalationKey) : Prop :=
  OfferedStart r b n key ∧ ∀ m ≥ n, (fleet (r.state m)).startsOpen ∧ ¬ IssueReplaced r m key ∧
    (¬ ∃ ask, CurrentWait (r.state m) key ask) ∧
    (∀ x y, (world (r.state n)).dispatch.issues key.issue = some x →
      (world (r.state m)).dispatch.issues key.issue = some y → x.modeEpoch = y.modeEpoch) ∧
    ¬ ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r b m id ticket

def NoOwedStart {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) : Prop :=
  ∃ key, MissedOwedStart r b n key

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

def AtAnsweredWithoutArchitect {rules : Rules} (r : Runner rules) (_ : Boundary) (n : Nat) : Prop :=
  ∃ key ask, CurrentWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = some () ∧
    ¬ LiveOrReplacing (world (r.state n)) key

def AtPersonSilence {rules : Rules} (r : Runner rules) (_ : Boundary) (n : Nat) : Prop :=
  ∃ key ask, CurrentWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none ∧
    (fleet (r.state n)).hasAdmittedSlot key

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

def r12_04_foreignFact : Prop :=
  Control { fleet := .writesForeignRank } (fun r _ => singleOwnership r) false AnyCase
    (fun r _ n => r.owner n ≠ .dispatch ∧ (world (r.state n)).dispatch.rank ≠ (world (r.state (n + 1))).dispatch.rank)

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
    (fun _ b n w => ∃ m ≥ n, ∃ key id result, key.issue = w.issue ∧
      b.sourceCommit m = some (.finalized w.request w.revision result, key, id))
    (fun _ b n w => ∀ m ≥ n, ∀ (key : EscalationKey) id result, key.issue = w.issue →
      b.sourceCommit m ≠ some (.finalized w.request w.revision result, key, id))

def robustness {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9B r b ∧ ReportCurrent r ∧ ReleaseSafe r ∧ ParentCurrency r

def r12_06_oldReport : Prop :=
  Control { fleet := .acceptsUnapprovedLateReport } robustness false AnyCase fun r _ _ => ¬ ReportCurrent r
def r12_06_oldRelease : Prop :=
  Control { fleet := .staleReleaseCompletion } robustness false AnyCase fun r _ _ => ¬ ReleaseSafe r
def r12_06_oldParent (mutant : Rules) : Prop :=
  Control mutant robustness false AnyCase fun r _ _ => ¬ ParentCurrency r

def identity {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  singleOwnership r ∧ StartProgress r b ∧ EpochSafe r ∧ Retirement r b
def r12_07_earlyNewAct : Prop :=
  Control { gap := .countsActBeforeRetirement } identity false AnyCase fun r _ _ => ¬ EpochSafe r
def r12_07_stopResume : Prop :=
  Control { gap := .losesGapSnapshot } identity true
    (fun r b _ => StopFeedWithinBound r b) fun r b _ => ¬ Retirement r b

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
def r12_09_staleGrant (mutant : Rules) : Prop :=
  Control mutant GrantProgress false AnyCase fun r b n => ¬ GrantSafe r b ∧
    ∃ id res x, (fleet (r.state n)).grants id = some res ∧
      (world (r.state n)).dispatch.issues res.key.issue = some x ∧ res.basis ≠ x.row.basis ∧
      ∃ grant, (fleet (r.state (n + 1))).grantReplies id = some (.committed grant)
def r12_09_lastSlot : Prop :=
  Control { fleet := .oversubscribes } GrantProgress false AnyCase fun r _ n =>
    (fleet (r.state (n + 1))).occupied.length > (fleet (r.state n)).engine.capacity ∧
    ∃ id other g h, id ≠ other ∧ (fleet (r.state (n + 1))).grantReplies id = some (.committed g) ∧
      ∃ m ≥ n, (fleet (r.state m)).grantReplies other = some (.committed h)

def DirectWorking {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ FirstTurnSafe r
def r12_10_directWorking : Prop :=
  Control { admission := .startsWithoutReservation } DirectWorking false
    (fun r _ n => ∃ i x, (world (r.state n)).dispatch.issues i = some x ∧ x.active ∧
      ¬ Working (r.state n) (x.key i))
    (fun r _ _ => ¬ FirstTurnSafe r)

def SessionRecovery {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  StartProgress r b ∧ ParentProgress r b ∧ LiveDelivery r b ∧ FreshDelivery r b
def r12_11_exhaustedArchitect : Prop :=
  Control { fleet := .skipsArchitectRecovery } SessionRecovery true
    (fun r b n => ∃ key retry, OfferedStart r b n key ∧ (fleet (r.state n)).engine.retries key = some retry ∧
      0 < retry.consecutive) NoOwedStart
def r12_11_childFailure (mutant : Rules) : Prop :=
  Control mutant SessionRecovery true
    (fun r b n => ∃ k, k.cause = .childArchitectFailed ∧ ParentDue (r.state n) b k)
    (fun r b _ => ¬ ParentProgress r b ∨ ¬ LiveDelivery r b ∨ ¬ FreshDelivery r b)

def r12_12_olderSubject : Prop :=
  Control { fleet := .creditsOldCheck } (fun r _ => r9C r) true AnyCase fun r _ n =>
    ¬ TerminalSafety r ∧ ∃ i x v required old, (world (r.state n)).dispatch.issues i = some x ∧
      x.closeBasis.verification = some v ∧ required ∈ v.agreed ∧ old.check = required.check ∧
      old.subject ≠ required.subject ∧ x.closeBasis.results old = some .holds ∧
      x.closeBasis.results required ≠ some .holds

def ReleaseProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ ReleaseSafe r ∧ ReleaseGap r b ∧ StartProgress r b
def r12_13_staleCompletion : Prop :=
  ExactControl { fleet := .staleReleaseCompletion } ReleaseProgress false
    (fun r _ n (w : Nat × Nat) => (fleet (r.state n)).release = .active w.1 ∧ w.2 < w.1)
    (fun r _ n w => ¬ Seen r n (.finishRelease w.2))
    (fun r _ n w => Seen r n (.finishRelease w.2) ∧ (fleet (r.state (n + 1))).startsOpen)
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
  Control mutant ReleaseProgress true
    (fun r _ n => ∀ k ≥ n, ∃ m ≥ k, ∃ ep, Seen r m (.finishRelease ep))
    (fun r b _ => ¬ ReleaseGap r b)

def r12_14_unsolicitedWorker : Prop :=
  Control { fleet := .startsUnrequestedWorker } (fun r b => r9B r b ∧ WorkerRequested r) false AnyCase
    fun r _ _ => ¬ WorkerRequested r

def DurableReply (s : RuleRunner.State) : RequestRef → Option ReplyPayload
  | .work id => ((fleet s).workReplies id).map .work
  | .grant id => ((fleet s).grantReplies id).map .grant
  | .terminal id => ((fleet s).finalReplies id).map .terminal
  | .parent id => match (fleet s).engine.owed id with
    | some d => some (.parentCommitted d)
    | none => ((fleet s).engine.refused id).map fun _ => .parentRefused

def AllReplyTransport {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n req reply, b.senderReceipt n req = some reply → DurableReply (r.state n) req = some reply) ∧
  (∀ n req, b.retrySent n req → ∃ lost < n, b.lostReply lost req ∧
    ∀ m < n, b.senderReceipt m req = none) ∧
  (∀ n req reply, b.lostReply n req → DurableReply (r.state n) req = some reply →
    (∀ m ≤ n, b.senderReceipt m req = none) →
    ∃ m > n, b.retrySent m req ∧ ∃ k ≥ m, b.senderReceipt k req = some reply)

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
    (fun r _ n id => (∀ m ≥ n, r.event m ≠ .request (.retry id)) ∧ ¬ RecoveredReply r n id)

def r12_16_wrongWinner : Prop :=
  Control { admission := .missesProtectedVerdict } admission false AnyCase fun r b _ => ¬ ReserveSafe r b
def r12_16_blockerOnlyChange (mutant : Rules) : Prop :=
  Control mutant admission false AnyCase fun r b n => ¬ ReserveSafe r b ∧
    ∃ res x, NewReservation r n res ∧ (world (r.state n)).dispatch.issues res.key.issue = some x ∧
      PublishedVerdict (r.state n) res.key.issue x ∧ ¬ CurrentVerdict (r.state n) b n res.key.issue x
def r12_16_noReservation : Prop :=
  Control { admission := .startsWithoutReservation } admission false AnyCase fun r _ _ => ¬ FirstTurnSafe r
def r12_16_uncommittedGrant (mutant : Rules) : Prop :=
  Control mutant admission false AnyCase fun r _ n => ¬ FirstTurnSafe r ∧
    ∃ res ∈ (fleet (r.state n)).occupied, res.route = .needsGrant ∧
      (fleet (r.state n)).grantReplies res.id = none ∧ ∃ id,
      (world (r.state (n + 1))).daemon.attempts id = some ⟨res.key, .architect, .running⟩
def r12_16_stopRace (mutant : Rules) : Prop :=
  Control mutant admission false AnyCase fun r b n => ¬ GrantSafe r b ∧ ∃ res x,
    (fleet (r.state n)).grants res.id = some res ∧ (world (r.state n)).dispatch.issues res.key.issue = some x ∧
    x.key res.key.issue ≠ res.key ∧ ∃ grant, (fleet (r.state (n + 1))).grantReplies res.id = some (.committed grant)
def r12_16_lostRelease (mutant : Rules) : Prop :=
  ExactControl mutant admission true
    (fun r _ n (w : Admission.Reservation × StopReceipt) =>
      w.1 ∈ (fleet (r.state n)).occupied ∧ w.2.stopped = w.1.key ∧ (fleet (r.state n)).grantReplies w.1.id = none)
    (fun r _ n w => NewStop r n w.2 ∧ ∃ m > n, ∀ k ≥ m, w.1 ∉ (fleet (r.state k)).occupied)
    (fun r _ n w => NewStop r n w.2 ∧ ∀ m ≥ n, w.1 ∈ (fleet (r.state m)).occupied)
def r12_16_prematureSlotRelease (mutant : Rules) : Prop :=
  Control mutant admission false AtPersonSilence fun r _ _ => ¬ SlotRetention r

def r12_17_foreignMove : Prop := r12_04_foreignFact

def replay {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ ReplaySnapshot r ∧ EpochSafe r ∧ Retirement r b
def r12_18_earlyAnswer (mutant : Rules) : Prop :=
  Control mutant replay true
    (fun r _ n => ∃ (key : EscalationKey) (ask : Nat), (world (r.state n)).dispatch.personAnswers ask = some () ∧
      (world (r.state n)).agents.personWaitIntents key.issue = some ask ∧
      (world (r.state n)).daemon.personWaits key.issue = none)
    (fun r _ _ => ¬ WakeProgress r)
def r12_18_stopResume : Prop :=
  Control { gap := .losesGapSnapshot } replay true AnyCase fun r _ _ => ¬ ReplaySnapshot r

def DurableLife {rules : Rules} (r : Runner rules) (b : Boundary) : Prop := r9A r b ∧ RecoveryRecords r b
def AtReboot {rules : Rules} (r : Runner rules) (n : Nat) : Prop :=
  Seen r n (.base (.engine (.engine .reboot)))

def r12_19_sourceObligation : Prop :=
  Control { fleet := .dropsReportObligation } DurableLife true
    (fun r _ n => AtReboot r n ∧ ∃ req report, (fleet (r.state n)).workRequests req = some (.deliver report) ∧
      (fleet (r.state n)).workReplies req = none)
    (fun r _ _ => ¬ ReportAtomic r)
def r12_19_obligationDecision (mutant : Rules) : Prop :=
  Control mutant DurableLife true
    (fun r _ n => AtReboot r n ∧ ∃ id d, (world (r.state n)).dispatch.obligations id = some d ∧
      (world (r.state n)).agents.decisions id ≠ none ∧ (world (r.state n)).dispatch.decided id = none)
    (fun r b _ => ¬ RecoveryRecords r b)
def r12_19_decisionIntent (mutant : Rules) : Prop :=
  Control mutant DurableLife true
    (fun r b n => AtReboot r n ∧ ∃ id k a, (world (r.state n)).dispatch.decided id ≠ none ∧
      b.actionOf k id a ∧ ∀ m < n, ¬ b.actionIntent m k a)
    (fun r b _ => ¬ RecoveryRecords r b)
def r12_19_intentReceipt (mutant : Rules) : Prop :=
  Control mutant DurableLife true
    (fun r b n => AtReboot r n ∧ ∃ k a m, m < n ∧ b.actionIntent m k a ∧
      ∀ h, m ≤ h → h < n → ¬ b.actionReceipt h k a)
    (fun r b _ => ¬ RecoveryRecords r b)
def r12_19_reportAfterArchitectEnd : Prop :=
  Control { fleet := .dropsReportObligation } DurableLife true
    (fun r _ n => ∃ req report a, (fleet (r.state n)).workRequests req = some (.deliver report) ∧
      (world (r.state n)).agents.reports report = some a ∧ ¬ LiveOrReplacing (world (r.state n)) a.key)
    (fun r _ _ => ¬ ReportAtomic r)

def ParentRemedy {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9B r b ∧ ParentCurrency r ∧ ParentReconcile r b

def AtCapacity {rules : Rules} (r : Runner rules) (b : Boundary) (n : Nat) (slots : Nat) : Prop :=
  (fleet (r.state n)).engine.capacity = slots ∧ (fleet (r.state n)).occupied.length = slots ∧
    ∃ k, k.cause = .childOverdue ∧ ParentDue (r.state n) b k
def r12_20_oneSlot : Prop :=
  Control { parent := .dropsOverdueChildDuty } ParentRemedy true
    (fun r b n => AtCapacity r b n 1) (fun r b _ => ¬ ParentProgress r b)
def r12_20_twoWakingParents : Prop :=
  Control { parent := .dropsOverdueChildDuty } ParentRemedy true
    (fun r b n => AtCapacity r b n 1 ∧ ∃ p q ap aq m,
      m < n ∧ p.issue ≠ q.issue ∧ CurrentWait (r.state m) p ap ∧ CurrentWait (r.state n) q aq ∧
      (world (r.state m)).dispatch.personAnswers ap = some () ∧
      (world (r.state n)).dispatch.personAnswers aq = some ())
    (fun r b _ => ¬ ParentProgress r b)
def r12_20_productiveHolder : Prop :=
  Control { parent := .dropsOverdueChildDuty } ParentRemedy true
    (fun r b n => AtCapacity r b n 1 ∧ ∃ i who,
      (world (r.state n)).currentArchitect i who ∧
      ∀ k ≥ n, ∃ m ≥ k, ∃ id, DutyOpen (r.state m) i (.work id) ∧
        (world (r.state (m + 1))).dispatch.decided id ≠ none)
    (fun r b _ => ¬ ParentProgress r b)
def r12_20_rearm : Prop :=
  CertifiedOriginal Temporal ParentRemedy ∧
  ∃ (good : Runner Original) (bad : Runner { parent := .dropsOverdueChildDuty })
    (g b : Boundary) (i j : InputTrace) (n : Nat) (key : ParentDutyKey) (deadline : Nat),
    Boots good ∧ Temporal good ∧ Temporal bad ∧ FitsInputs good i ∧ FitsInputs bad j ∧
    Observed good i g ∧ Observed bad j b ∧ i.script = j.script ∧ SameInputs g b ∧
    good.state n = bad.state 0 ∧ key.cause = .childOverdue ∧ key.episode = 1 ∧
    (fleet (good.state n)).engine.decisions { key with episode := 0 } = some (.waitUntil deadline) ∧
    deadline ≤ (timed (good.state n)).now ∧ ParentDue (good.state n) g key ∧ ParentDue (bad.state 0) b key ∧
    (∀ m, RuleRunner.Step Original (bad.state m) (bad.owner m) (bad.event m) (bad.state (m + 1)) ∨
      (bad.owner m = .daemon ∧ Seen bad m (.base (.engine (.enqueue key))) ∧ bad.state (m + 1) = bad.state m)) ∧
    (∃ k ≥ n, (fleet (good.state k)).engine.owed key ≠ none) ∧
    (∀ k, key.current (world (bad.state k)) ∧ (fleet (bad.state k)).engine.owed key = none) ∧
    ¬ ParentProgress bad b
def r12_20_childAdmitted (mutant : Rules) : Prop :=
  Control mutant ParentRemedy false AnyCase fun r _ n => ¬ ParentCurrency r ∧
    ∃ k, k.cause = .childOverdue ∧ k.child.issue ∈ (world (r.state n)).daemon.slots ∧
      (fleet (r.state (n + 1))).engine.parentEffects k ≠ (fleet (r.state n)).engine.parentEffects k
def r12_20_childMoved (mutant : Rules) : Prop :=
  Control mutant ParentRemedy true AnyCase fun r b n => ¬ ParentReconcile r b ∧
    ∃ k d, (fleet (r.state n)).engine.owed k = some d ∧
      (world (r.state n)).dispatch.parents k.child.issue ≠ some k.parent.issue
def r12_20_stopNotAtomic (mutant : Rules) : Prop :=
  Control mutant ParentRemedy false AnyCase fun r _ n => ¬ ParentCurrency r ∧
    ∃ k, (fleet (r.state n)).engine.decisions k = none ∧
      (fleet (r.state (n + 1))).engine.decisions k = some .stopParent ∧
      (world (r.state n)).dispatch.issues k.parent.issue = (world (r.state (n + 1))).dispatch.issues k.parent.issue

def Deadlines {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9B r b ∧ DeadlineStable r ∧ WorkerDeadline r b
def r12_21_silentArchitect (mutant : Rules) : Prop :=
  Control mutant Deadlines true AnyCase fun r b _ => ¬ SilentReplacement r b
def r12_21_unrelatedActivity : Prop :=
  Control { fleet := .restartsDeadlineOnActivity } Deadlines false AnyCase fun r _ _ => ¬ DeadlineStable r
def r12_21_stillWorking (mutant : Rules) : Prop :=
  Control mutant Deadlines true
    (fun _ b n => ∃ id, ∀ m ≥ n, ∃ k ≥ m, b.stillWorking k id)
    (fun r b _ => ¬ WorkerDeadline r b)
def r12_21_keepRunning (mutant : Rules) : Prop :=
  Control mutant Deadlines true
    (fun r b n => ∃ id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
      b.keepRunning n id)
    (fun r b _ => ¬ WorkerRetention r b ∨ ¬ WorkerDeadline r b)

def WorkRecord {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9C r ∧ OncePerAction r b ∧ ReportCurrent r
def r12_22_doubleAction (mutant : Rules) : Prop :=
  Control mutant WorkRecord false AnyCase fun r b _ => ¬ OncePerAction r b
def r12_22_lateUnapproved : Prop :=
  Control { fleet := .acceptsUnapprovedLateReport } WorkRecord false AnyCase fun r _ _ => ¬ ReportCurrent r

def r12_23_controllerInstead : Prop :=
  Control { fleet := .sendsIssueNoticeToController } (fun r b => r9B r b ∧ RouteNotice r b) true
    AnyCase fun _ b n => ∃ i dest, b.notice n i .controller dest
def r12_24_readsGit : Prop :=
  Control { readsGitBeforeSend := true } (fun r _ => NoGitRead r) false AnyCase fun r _ _ => ¬ NoGitRead r
def r12_25_parentLeavesChild : Prop :=
  Control { fleet := .stopsParentOnly } (fun r b => singleOwnership r ∧ r9B r b ∧ ParentStop r ∧ Retirement r b)
    true AnyCase fun r _ _ => ¬ ParentStop r
def r12_26_oldQueuedStart : Prop :=
  Control { mode := .uncheckedEpoch } ModeFence false AnyCase fun r _ n =>
    ∃ effect, r.event n = .mode (.commit effect) ∧ effect.kind = .start ∧ effect.epoch < (r.state n).mode.epoch
def r12_26_crashSkipsDrain : Prop :=
  Control { mode := .uncheckedRecoveryDrain } ModeFence false AnyCase fun r _ n =>
    (r.state n).mode.process = .recovered ∧ ∃ ep mode id e,
      r.event n = .mode (.finishSwitch ep mode) ∧ (r.state n).mode.effects id = some e ∧
      e.kind ≠ .mergeAuthorization ∧ (r.state n).mode.dispositions id = none

def r12_26_oldFleetEffect (mutant : Rules) : Prop :=
  ExactControl mutant ModeFence false
    (fun r b n (w : IssueId × OpaqueModeDrain.Effect) =>
      (b.modeLedger n w.1).effects w.2.id = some w.2 ∧ w.2.kind = .start ∧
      ∃ x, (world (r.state n)).dispatch.issues w.1 = some x ∧ w.2.epoch < x.modeEpoch)
    (fun r _ n w => ¬ AppliedFleetEffect r n w.1 w.2.id w.2.kind)
    (fun r b n w => AppliedFleetEffect r n w.1 w.2.id w.2.kind ∧ b.effectAt n w.1 w.2)

end Engine.V7.Contracts
