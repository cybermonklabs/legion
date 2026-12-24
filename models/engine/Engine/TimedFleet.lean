import Engine.FleetAdmissionWitness

namespace Engine.V7.TimedFleet

open Engine.V6

structure StartClock where
  key : EscalationKey
  role : Role
  dueAt : Nat
  deriving DecidableEq, Repr

inductive StartResult where
  | running (atTime : Nat)
  | timedOut (atTime : Nat)
  | runtimeRefused (atTime : Nat)
  | obsolete (atTime : Nat)
  | queueExpired (atTime : Nat)
  deriving DecidableEq, Repr

inductive ReleaseActor where
  | operator (person : Nat) | releaseLane (job : Nat)
  deriving DecidableEq, Repr

/-- R64: how a release episode ends: `completed`, `suspended`, `failed` or
`needs_operator`. Each is nonactive; only an active episode pauses starts. -/
inductive ReleaseOutcome where
  | completed | suspended | failed | needsOperator
  deriving DecidableEq, Repr

/-- R64: the committed end of one release episode, with its owner. -/
structure ReleaseEnd where
  owner : ReleaseActor
  outcome : ReleaseOutcome
  deriving DecidableEq, Repr

inductive RefusalAddress where
  | terminal (request : Nat)
  | work (request : Nat)
  deriving DecidableEq, Repr

/-- A refused request's owed duty keeps its key and the time it became owed:
the reply's time (R55 "An obligation keeps its source identity and the time
it became owed"). It has no deadline. -/
structure RefusalDuty where
  key : EscalationKey
  since : Nat
  deriving DecidableEq, Repr

inductive RefusalDecision where
  | retryWithNewRequest | stopInstead | replan
  deriving DecidableEq, Repr

/-- The architect's answer to a refusal, with the attempt that made it, as
every other architect act record names its attempt. -/
structure RecordedRefusal where
  decision : RefusalDecision
  attempt : SessionId
  deriving DecidableEq, Repr

/-- R49/R50: how the runtime reports that an attempt's process ended: it
ended (voluntarily) or it was lost. -/
inductive ExitCause where
  | ended | lost
  deriving DecidableEq, Repr

structure State where
  fleet : Fleet.State
  now : Nat := 0
  startLimit : Nat := 1
  backoffCap : Nat := 1
  /-- R49: a worker run may fail this many attempts; the last failure exhausts it. -/
  workerBudget : Nat := 1
  starts : Table SessionId StartClock := fun _ => none
  sent : Table SessionId Unit := fun _ => none
  results : Table SessionId StartResult := fun _ => none
  releaseActor : Option ReleaseActor := none
  deliveries : Table (ParentDutyKey × SessionId) Unit := fun _ => none
  refusalDuties : Table RefusalAddress RefusalDuty := fun _ => none
  refusalDecisions : Table RefusalAddress RecordedRefusal := fun _ => none
  /-- The runtime's process-exit report for each attempt, recorded as it arrives. -/
  exits : Table SessionId ExitCause := fun _ => none
  /-- R54: typed facts present for each issue, by opaque event kind, recorded
  as the events arrive. A wait registered later is tested against them. -/
  waitFacts : Table (IssueId × Nat) Unit := fun _ => none
  drainReleaseStarts : Bool := true
  /-- Fleet records immediately before the latest actual reboot. Only the
  recovery controls inspect this snapshot. -/
  recoverySnapshot : Option Fleet.State := none

inductive Event where
  | base (event : Fleet.Action) | tick
  | start (key : EscalationKey) (id : SessionId)
  | worker (key : EscalationKey) (id : SessionId)
  | retryWorker (key : EscalationKey) (request : V3.RequestKey) (id : SessionId)
  | send (id : SessionId) | connected (id : SessionId)
  | timeout (id : SessionId) | runtimeRefused (id : SessionId) | retire (id : SessionId)
  | exitedWithoutAct (id : SessionId)
  | processExit (id : SessionId) (cause : ExitCause) | processLost (id : SessionId)
  | beginRelease (episode : Nat) | finishRelease (episode : Nat)
  | parentDelivered (key : ParentDutyKey) (id : SessionId)
  | refusalDecided (id : RefusalAddress)
  | waitFact (issue : IssueId) (kind : Nat)
  deriving DecidableEq, Repr

def Event.project : Event → Fleet.Action
  | .base e => e
  | .tick | .parentDelivered .. | .refusalDecided _ | .processExit .. | .waitFact .. => .clock
  | .start k id => .engine (.retryArchitect k id)
  | .worker k id => .engine (.workerIntent k id)
  | .retryWorker k req id => .engine (.retryWorker k req id)
  | .send id => .engine (.engine (.sendStart id))
  | .connected id => .engine (.engine (.receiveRunning id))
  | .timeout id | .runtimeRefused id | .exitedWithoutAct id | .processLost id => .engine (.failedAttempt id)
  | .retire id => .engine (.engine (.attemptEnded id))
  | .beginRelease episode => .releaseBegan episode
  | .finishRelease episode => .releaseFinished episode

def regular : Fleet.Action → Prop
  | .engine (.retryArchitect ..) | .engine (.workerIntent ..) | .engine (.retryWorker ..)
  | .engine (.failedAttempt _) => False
  | .engine (.engine (.sendStart _)) | .engine (.engine (.receiveRunning _)) => False
  | .engine (.engine (.intent ..)) => False
  | .releaseBegan _ | .releaseFinished _ => False
  | _ => True

def State.current (s : State) (key : EscalationKey) : Prop :=
  ∃ x, s.fleet.engine.world.dispatch.issues key.issue = some x ∧ key = x.key key.issue ∧ x.active

def State.wakeReady (s : State) (issue : IssueId) : Prop :=
  ∃ id ask row,
    s.fleet.engine.world.daemon.personWaits issue = some id ∧
    s.fleet.engine.world.dispatch.personAnswers id = some () ∧
    s.fleet.engine.world.dispatch.personAsks id = some ask ∧
    s.fleet.engine.world.dispatch.issues issue = some row ∧
    ask.key = row.key issue ∧ row.active

/-- R54: the accepted declared wait of the current run whose own deadline has come. -/
def State.declaredWakeDue (s : State) (issue : IssueId) : Prop :=
  ∃ w row,
    s.fleet.engine.world.daemon.acceptedWaits issue = some w ∧ w.deadline ≤ s.now ∧
    s.fleet.engine.world.dispatch.issues issue = some row ∧
    w.key = row.key issue ∧ row.active

/-- R54: the accepted declared wait of the current run has this identifier and
names this kind, and a fact of that kind is present. The fact may predate the
registration: the daemon registers the wait before testing current state. -/
def State.declaredWaitNames (s : State) (issue : IssueId) (waitId kind : Nat) : Prop :=
  ∃ w row,
    s.fleet.engine.world.daemon.acceptedWaits issue = some w ∧ w.id = waitId ∧ kind ∈ w.kinds ∧
    s.waitFacts (issue, kind) = some () ∧
    s.fleet.engine.world.dispatch.issues issue = some row ∧
    w.key = row.key issue ∧ row.active

/-- R50: an act recorded by architect attempt `id` of run `key`. Each record
names its acting attempt. A person ask does not, so an open ask on the run with
its declared wait counts: person silence is never an unproductive exit. -/
def State.actedBy (s : State) (id : SessionId) (key : EscalationKey) : Prop :=
  let w := s.fleet.engine.world
  (∃ n d, w.agents.decisions n = some d ∧ d.architectAttempt = id) ∨
  (∃ n r, w.agents.reports n = some r ∧ r.attempt = id) ∨
  (∃ i decl, w.agents.waitRequests i = some decl ∧ decl.attempt = id) ∨
  (∃ k c, s.fleet.engine.parentChoices k = some c ∧ c.authority = id) ∨
  (∃ n req, s.fleet.finalRequests n = some req ∧
    match req with | .close _ _ _ a | .stop _ _ _ a => a = id) ∨
  (∃ a r, s.refusalDecisions a = some r ∧ r.attempt = id) ∨
  (∃ ask p, w.agents.personWaitIntents key.issue = some ask ∧ w.dispatch.personAsks ask = some p ∧
    p.key = key ∧ w.dispatch.personAnswers ask = none)

/-- A process exit of the current run's architect with no act recorded is
the unproductive exit of R50; only `exitedWithoutAct` takes it, so it is
always recorded. A lost process of the current run is failed (R49), so it
never ends as a normal attempt end either. -/
def State.baseGuard (s : State) : Fleet.Action → Prop
  | .engine (.engine (.attemptEnded id)) =>
    ∃ a, s.fleet.engine.world.daemon.attempts id = some a ∧ a.phase = .running ∧
      (a.role = .architect → s.current a.key → s.actedBy id a.key) ∧
      (s.current a.key → s.exits id ≠ some .lost)
  | .engine (.engine (.wakePersonWait i)) => s.wakeReady i
  | .engine (.engine (.wakeDeclaredWait i)) => s.declaredWakeDue i
  | .engine (.engine (.waitEvent i waitId kind)) => s.declaredWaitNames i waitId kind
  | _ => True

def State.pending (s : State) (id : SessionId) (ticket : StartClock) : Prop :=
  s.starts id = some ticket ∧ s.results id = none ∧
    s.fleet.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩

def State.delegatedReleaseWait (s : State) : Prop :=
  ∃ episode actor, s.fleet.release = .active episode ∧ s.releaseActor = some actor

def State.steplessKey (s : State) (key : EscalationKey) : Prop :=
  ∃ row, s.fleet.engine.world.dispatch.issues key.issue = some row ∧
    key = row.key key.issue ∧ row.stepless = true

-- After the first completed release, the daemon drains eligible starts
-- before pausing again. Attempts already sent or obsolete are not owed. A
-- due retry of a worker run that is not exhausted is an owed start (R49).
def State.unsentStartOwed (s : State) : Prop :=
  (∃ id ticket, s.pending id ticket ∧ s.sent id = none ∧ s.current ticket.key) ∨
  (∃ key, s.steplessKey key ∧ s.fleet.admission.wanted key ∧ ¬ LiveOrReplacing s.fleet.engine.world key ∧
    ((s.fleet.engine.retries key).getD {}).nextAt ≤ s.now) ∨
  (∃ key request work, s.steplessKey key ∧ s.current key ∧ s.fleet.hasAdmittedSlot key ∧
    s.fleet.engine.world.dispatch.work key.issue request = some work ∧ request.runEpoch = key.epoch ∧
    s.fleet.engine.world.daemon.attempts work.worker = none) ∨
  (∃ key request, s.steplessKey key ∧ s.current key ∧ s.fleet.hasAdmittedSlot key ∧
    request.runEpoch = key.epoch ∧ s.fleet.engine.world.daemon.workerRetryOf key request ∧
    (∀ other turn, s.fleet.engine.world.daemon.workerTickets other = some turn → turn.key = key →
      turn.request = request → s.fleet.engine.failures other ≠ none) ∧
    ((s.fleet.engine.workerRetries (key.issue, request)).getD {}).consecutive < s.workerBudget ∧
    ((s.fleet.engine.workerRetries (key.issue, request)).getD {}).nextAt ≤ s.now)

def State.canPauseForRelease (s : State) : Prop :=
  s.drainReleaseStarts = false ∨ s.fleet.release = .ready 0 ∨ ¬ s.unsentStartOwed

def State.afterFailure (s : State) (id : SessionId) (ticket : StartClock)
    (why : FailureCause) : Fleet.State :=
  { s.fleet with engine := { s.fleet.engine with
    world := { s.fleet.engine.world with daemon := { s.fleet.engine.world.daemon with
      attempts := put s.fleet.engine.world.daemon.attempts id (some ⟨ticket.key, ticket.role, .ended⟩) } }
    retries := if ticket.role = .architect then
      put s.fleet.engine.retries ticket.key
        (some (((s.fleet.engine.retries ticket.key).getD {}).failed s.now s.backoffCap))
      else s.fleet.engine.retries
    workerRetries := match ticket.role, s.fleet.engine.world.daemon.workerTickets id with
      | .worker, some turn => put s.fleet.engine.workerRetries (turn.key.issue, turn.request)
          (some (((s.fleet.engine.workerRetries (turn.key.issue, turn.request)).getD {}).failed s.now s.backoffCap))
      | _, _ => s.fleet.engine.workerRetries
    failures := put s.fleet.engine.failures id (some why) } }

/-- R49: the run of a worker attempt, read from its ticket. -/
def State.workerRun (s : State) (id : SessionId) : Option (IssueId × V3.RequestKey) :=
  (s.fleet.engine.world.daemon.workerTickets id).map fun turn => (turn.key.issue, turn.request)

/-- R49: the run has failed its whole budget, so it is exhausted. -/
def State.workerRunExhausted (s : State) (run : IssueId × V3.RequestKey) : Prop :=
  s.workerBudget ≤ ((s.fleet.engine.workerRetries run).getD {}).consecutive

/-- R49: a retry of the named request's run that is not exhausted, once its
capped backoff has passed; the new ticket must record that request. -/
def State.workerRetryDue (s : State) (key : EscalationKey) (request : V3.RequestKey) (id : SessionId)
    (next : Fleet.State) : Prop :=
  (∃ turn, next.engine.world.daemon.workerTickets id = some turn ∧ turn.key = key ∧ turn.request = request) ∧
    ¬ s.workerRunExhausted (key.issue, request) ∧
    ((s.fleet.engine.workerRetries (key.issue, request)).getD {}).nextAt ≤ s.now

private theorem failureProjects (s : State) (id : SessionId) (ticket : StartClock)
    (why : FailureCause) (pending : s.pending id ticket) :
    Fleet.Step s.fleet .daemon (.engine (.failedAttempt id)) (s.afterFailure id ticket why) :=
  .engine _ _ _ _ (.failAttempt _ id ⟨ticket.key, ticket.role, .pending⟩ s.now s.backoffCap
    why pending.2.2 (by decide : AttemptPhase.pending ≠ .ended)) trivial trivial

private theorem exitProjects (s : State) (id : SessionId) (key : EscalationKey)
    (running : s.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .running⟩) :
    Fleet.Step s.fleet .daemon (.engine (.failedAttempt id))
      (s.afterFailure id ⟨key, .architect, s.now⟩ .endedWithoutAct) :=
  .engine _ _ _ _ (.failAttempt _ id ⟨key, .architect, .running⟩ s.now s.backoffCap
    .endedWithoutAct running (by decide : AttemptPhase.running ≠ .ended)) trivial trivial

private theorem lostProjects (s : State) (id : SessionId) (a : Attempt)
    (found : s.fleet.engine.world.daemon.attempts id = some a) (running : a.phase = .running) :
    Fleet.Step s.fleet .daemon (.engine (.failedAttempt id))
      (s.afterFailure id ⟨a.key, a.role, s.now⟩ .processLost) :=
  .engine _ _ _ _ (.failAttempt _ id a s.now s.backoffCap .processLost found
    (by rw [running]; decide)) trivial trivial

private def workRefusalKey (next : Fleet.State) (key : EscalationKey) : Option EscalationKey :=
  match next.engine.world.dispatch.issues key.issue with
  | none => none
  | some row =>
    haveI : Decidable row.active := by unfold Issue.active; infer_instance
    if row.key key.issue = key ∧ row.active ∧ row.stepless = true then some key else none

@[simp] def newRefusal (e : Fleet.Action) (next : Fleet.State) : Option (RefusalAddress × EscalationKey) :=
  match e with
  | .terminal (.answer id) =>
    match next.finalReplies id, next.refusalActs id with
    | some .refused, some issue =>
      (next.engine.world.dispatch.issues issue).map fun row => (.terminal id, row.key issue)
    | _, _ => none
  | .work (.answer id) =>
    match next.workReplies id, next.workRequests id with
    | some .preconditionFailed, some (.commit _ decision) =>
      (workRefusalKey next decision.key).map fun key => (.work id, key)
    | _, _ => none
  | .work (.rejectDecision obligation id) =>
    match next.engine.world.dispatch.workRejections obligation with
    | some envelope => (workRefusalKey next envelope.decision.key).map fun key => (.work id, key)
    | none => none
  | _ => none

private def State.recoveryAfter (s : State) : Fleet.Action → Option Fleet.State
  | .engine (.engine .reboot) => some s.fleet
  | _ => s.recoverySnapshot

def State.afterBase (s : State) (e : Fleet.Action) (next : Fleet.State) : State :=
  match newRefusal e next with
  | some (address, key) =>
    { s with fleet := next
             refusalDuties := put s.refusalDuties address (some ⟨key, s.now⟩)
             recoverySnapshot := s.recoveryAfter e }
  | none => { s with fleet := next, recoverySnapshot := s.recoveryAfter e }

theorem afterBaseFleet (s : State) (e : Fleet.Action) (next : Fleet.State) :
    (s.afterBase e next).fleet = next := by
  unfold State.afterBase
  split <;> rfl

def State.eraseRecovery (s : State) : State :=
  { s with recoverySnapshot := none }

@[simp] theorem afterBaseRebootSnapshot (s : State) (next : Fleet.State) :
    (s.afterBase (.engine (.engine .reboot)) next).recoverySnapshot = some s.fleet := rfl

theorem afterBaseEngine (s : State) (action : V7.Action) (next : Fleet.State)
    (notReboot : action ≠ .engine .reboot) :
    s.afterBase (.engine action) next = { s with fleet := next } := by
  cases action <;> try rfl
  case engine e =>
    cases e <;> first | rfl | exact (notReboot rfl).elim

theorem eraseAfterBaseRebase (s : State) (snapshot : Option Fleet.State) (e : Fleet.Action) (next : Fleet.State) :
    (State.afterBase {s with recoverySnapshot := snapshot} e next).eraseRecovery =
      (s.afterBase e next).eraseRecovery := by
  unfold State.afterBase
  split <;> rfl

theorem afterBaseClockAndStarts (s : State) (e : Fleet.Action) (next : Fleet.State) :
    (s.afterBase e next).now = s.now ∧ (s.afterBase e next).starts = s.starts := by
  unfold State.afterBase
  split <;> exact ⟨rfl, rfl⟩
theorem afterBaseResults (s : State) (e : Fleet.Action) (next : Fleet.State) :
    (s.afterBase e next).results = s.results := by
  unfold State.afterBase
  split <;> rfl


inductive Step : State → Part → Event → State → Prop where
  | base (s : State) (p : Part) (e : Fleet.Action) (next : Fleet.State)
      (move : Fleet.Step s.fleet p e next) (allowed : regular e) (guard : s.baseGuard e) :
      Step s p (.base e) (s.afterBase e next)
  | tick (s : State) : Step s .daemon .tick { s with now := s.now + 1 }
  | start (s : State) (key : EscalationKey) (id : SessionId) (next : Fleet.State)
      (move : Fleet.Step s.fleet .daemon (.engine (.retryArchitect key id)) next)
      (retryDue : ((s.fleet.engine.retries key).getD {}).nextAt ≤ s.now)
      (unique : ¬ LiveOrReplacing s.fleet.engine.world key) (fresh : s.starts id = none)
      (unanswered : s.results id = none) :
      Step s .daemon (.start key id) { s with
        fleet := next, starts := put s.starts id (some ⟨key, .architect, s.now + s.startLimit⟩) }
  | worker (s : State) (key : EscalationKey) (id : SessionId) (next : Fleet.State)
      (move : Fleet.Step s.fleet .daemon (.engine (.workerIntent key id)) next)
      (fresh : s.starts id = none) (unanswered : s.results id = none) :
      Step s .daemon (.worker key id) { s with
        fleet := next, starts := put s.starts id (some ⟨key, .worker, s.now + s.startLimit⟩) }
  | retryWorker (s : State) (key : EscalationKey) (request : V3.RequestKey) (id : SessionId) (next : Fleet.State)
      (move : Fleet.Step s.fleet .daemon (.engine (.retryWorker key request id)) next)
      (due : s.workerRetryDue key request id next)
      (fresh : s.starts id = none) (unanswered : s.results id = none) :
      Step s .daemon (.retryWorker key request id) { s with
        fleet := next, starts := put s.starts id (some ⟨key, .worker, s.now + s.startLimit⟩) }
  | send (s : State) (id : SessionId) (ticket : StartClock) (next : Fleet.State)
      (pending : s.pending id ticket)
      (move : Fleet.Step s.fleet .daemon (.engine (.engine (.sendStart id))) next) :
      Step s .daemon (.send id) { s with fleet := next, sent := put s.sent id (some ()) }
  | connected (s : State) (id : SessionId) (ticket : StartClock) (next : Fleet.State)
      (pending : s.pending id ticket) (sent : s.sent id = some ())
      (move : Fleet.Step s.fleet .daemon (.engine (.engine (.receiveRunning id))) next) :
      Step s .daemon (.connected id) { s with
        fleet := next
        results := put s.results id (some (.running s.now))
        deliveries := fun (key, reader) =>
          if reader = id ∧ ticket.role = .architect ∧ key.parent = ticket.key ∧
              (s.fleet.engine.owed key).isSome then some () else s.deliveries (key, reader) }
  | timeout (s : State) (id : SessionId) (ticket : StartClock)
      (pending : s.pending id ticket) (due : ticket.dueAt ≤ s.now) :
      Step s .daemon (.timeout id) { s with
        fleet := s.afterFailure id ticket .firstTurnTimedOut
        results := put s.results id (some (.timedOut s.now)) }
  | runtimeRefused (s : State) (id : SessionId) (ticket : StartClock)
      (pending : s.pending id ticket) (sent : s.sent id = some ()) :
      Step s .daemon (.runtimeRefused id) { s with
        fleet := s.afterFailure id ticket .runtimeRefused
        results := put s.results id (some (.runtimeRefused s.now)) }
  | retire (s : State) (id : SessionId) (ticket : StartClock) (next : Fleet.State)
      (pending : s.pending id ticket) (obsolete : ¬ s.current ticket.key)
      (move : Fleet.Step s.fleet .daemon (.engine (.engine (.attemptEnded id))) next) :
      Step s .daemon (.retire id) { s with
        fleet := next, results := put s.results id (some (.obsolete s.now)) }
  -- R50: the runtime reports that the current run's architect's process ended,
  -- and no act of that attempt is recorded. Dispatch records the failure.
  | exitedWithoutAct (s : State) (id : SessionId) (key : EscalationKey)
      (running : s.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .running⟩)
      (current : s.current key) (idle : ¬ s.actedBy id key) (exited : s.exits id = some .ended) :
      Step s .daemon (.exitedWithoutAct id) { s with
        fleet := s.afterFailure id ⟨key, .architect, s.now⟩ .endedWithoutAct }
  -- R49/R50: the runtime's report that a running attempt's process ended or
  -- was lost, bound to that exact attempt and recorded once.
  | processExit (s : State) (id : SessionId) (cause : ExitCause) (a : Attempt)
      (found : s.fleet.engine.world.daemon.attempts id = some a) (running : a.phase = .running)
      (fresh : s.exits id = none) :
      Step s .daemon (.processExit id cause) { s with exits := put s.exits id (some cause) }
  -- R49: "A missed start limit or lost process makes it `failed`", also after
  -- its start receipt, which stays as it was.
  | processLost (s : State) (id : SessionId) (a : Attempt)
      (found : s.fleet.engine.world.daemon.attempts id = some a) (running : a.phase = .running)
      (lost : s.exits id = some .lost) :
      Step s .daemon (.processLost id) { s with
        fleet := s.afterFailure id ⟨a.key, a.role, s.now⟩ .processLost }
  | beginRelease (s : State) (episode : Nat) (actor : ReleaseActor) (next : Fleet.State)
      (drained : s.canPauseForRelease)
      (move : Fleet.Step s.fleet .daemon (.releaseBegan episode) next) :
      Step s .daemon (.beginRelease episode) { s with fleet := next, releaseActor := some actor }
  | finishRelease (s : State) (episode : Nat) (actor : ReleaseActor) (next : Fleet.State)
      (recorded : s.releaseActor = some actor)
      (move : Fleet.Step s.fleet .daemon (.releaseFinished episode) next) :
      Step s .daemon (.finishRelease episode) { s with fleet := next, releaseActor := none }
  | parentDelivered (s : State) (key : ParentDutyKey) (id : SessionId) (duty : ParentDuty)
      (recorded : s.fleet.engine.owed key = some duty)
      (live : s.fleet.engine.world.daemon.attempts id = some ⟨key.parent, .architect, .running⟩)
      (fresh : s.deliveries (key, id) = none) :
      Step s .daemon (.parentDelivered key id) { s with deliveries := put s.deliveries (key, id) (some ()) }
  | refusalDecided (s : State) (id : RefusalAddress) (actor : Nat) (architect : SessionId)
      (duty : RefusalDuty) (issue : Issue) (decision : RefusalDecision)
      (owed : s.refusalDuties id = some duty) (undecided : s.refusalDecisions id = none)
      (found : s.fleet.engine.world.dispatch.issues duty.key.issue = some issue)
      (epoch : duty.key = issue.key duty.key.issue) (custody : actor = issue.custody.architect)
      (live : s.fleet.engine.world.daemon.attempts architect = some ⟨duty.key, .architect, .running⟩) :
      Step s .agent (.refusalDecided id) { s with
        refusalDecisions := put s.refusalDecisions id (some ⟨decision, architect⟩) }
  -- R54: a typed event arrives; its fact is recorded for the issue whether or
  -- not a wait names it yet.
  | waitFact (s : State) (i : IssueId) (kind : Nat) :
      Step s .daemon (.waitFact i kind) { s with waitFacts := put s.waitFacts (i, kind) (some ()) }

def Event.projectOwner (e : Event) (owner : Part) : Part :=
  match e with | .refusalDecided _ => .daemon | _ => owner

-- Projected clock and delivery events are observation ticks of the core.
theorem projectsFleet {s t : State} {p : Part} {e : Event} (step : Step s p e t) :
    Fleet.Step s.fleet (e.projectOwner p) e.project t.fleet := by
  cases step <;> first
  | exact (by simpa only [afterBaseFleet] using (by assumption : Fleet.Step _ _ _ _))
  | assumption
  | exact .clock _
  | exact failureProjects _ _ _ _ (by assumption)
  | exact exitProjects _ _ _ (by assumption)
  | exact lostProjects _ _ _ (by assumption) (by assumption)

/-- R49: no timed step writes the worker retry budget read at boot. -/
theorem Step.keepsWorkerBudget {s t : State} {p : Part} {e : Event} (step : Step s p e t) :
    t.workerBudget = s.workerBudget := by
  cases step <;> try (unfold State.afterBase; split)
  all_goals rfl

#print axioms Step.keepsWorkerBudget

/-- No ordinary timed guard or result other than the snapshot depends on
the input snapshot. The owner and event stay fixed. -/
theorem Step.rebaseRecovery {s t : State} {p : Part} {e : Event} (move : Step s p e t)
    (snapshot : Option Fleet.State) :
    ∃ next, Step { s with recoverySnapshot := snapshot } p e next ∧ next.eraseRecovery = t.eraseRecovery := by
  cases move
  case base =>
    exact ⟨_, .base _ _ _ _ (by assumption) (by assumption) (by assumption), eraseAfterBaseRebase _ snapshot _ _⟩
  case tick => exact ⟨_, .tick _, rfl⟩
  case start => exact ⟨_, .start _ _ _ _ (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption), rfl⟩
  case worker => exact ⟨_, .worker _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case retryWorker => exact ⟨_, .retryWorker _ _ _ _ _ (by assumption) (by assumption) (by assumption)
    (by assumption), rfl⟩
  case send => exact ⟨_, .send _ _ _ _ (by assumption) (by assumption), rfl⟩
  case connected => exact ⟨_, .connected _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case timeout => exact ⟨_, .timeout _ _ _ (by assumption) (by assumption), rfl⟩
  case runtimeRefused => exact ⟨_, .runtimeRefused _ _ _ (by assumption) (by assumption), rfl⟩
  case retire => exact ⟨_, .retire _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case exitedWithoutAct => exact ⟨_, .exitedWithoutAct _ _ _ (by assumption) (by assumption) (by assumption)
    (by assumption), rfl⟩
  case processExit => exact ⟨_, .processExit _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case processLost => exact ⟨_, .processLost _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case beginRelease => exact ⟨_, .beginRelease _ _ _ _ (by assumption) (by assumption), rfl⟩
  case finishRelease => exact ⟨_, .finishRelease _ _ _ _ (by assumption) (by assumption), rfl⟩
  case parentDelivered => exact ⟨_, .parentDelivered _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case refusalDecided => exact ⟨_, .refusalDecided _ _ _ _ _ _ _ (by assumption) (by assumption)
    (by assumption) (by assumption) (by assumption) (by assumption), rfl⟩
  case waitFact => exact ⟨_, .waitFact _ _ _, rfl⟩

theorem Step.recoveryEnabled {s : State} {p : Part} {e : Event} (snapshot : Option Fleet.State) :
    (∃ next, Step { s with recoverySnapshot := snapshot } p e next) ↔ ∃ next, Step s p e next := by
  constructor
  · rintro ⟨_, move⟩
    obtain ⟨next, step, _⟩ := move.rebaseRecovery s.recoverySnapshot
    cases s
    exact ⟨next, step⟩
  · rintro ⟨_, move⟩
    obtain ⟨next, step, _⟩ := move.rebaseRecovery snapshot
    exact ⟨next, step⟩

#print axioms Step.rebaseRecovery
#print axioms Step.recoveryEnabled

private theorem afterBaseRebudget (s : State) (b : Nat) (e : Fleet.Action) (next : Fleet.State) :
    ({ s with workerBudget := b }).afterBase e next = { s.afterBase e next with workerBudget := b } := by
  unfold State.afterBase
  split <;> rfl

/-- R49: the worker budget is read only by a retry (its run must not be
exhausted) and by a release pause (an owed retry is a start it must not
overtake). A larger budget keeps every other step and every retry. -/
theorem Step.rebudgetExists {s t : State} {p : Part} {e : Event} (move : Step s p e t) (b : Nat)
    (more : s.workerBudget ≤ b) (noPause : ∀ episode, e ≠ .beginRelease episode) :
    ∃ next, Step { s with workerBudget := b } p e next ∧ next = { t with workerBudget := b } := by
  cases move
  case base =>
    exact ⟨_, .base _ _ _ _ (by assumption) (by assumption) (by assumption), afterBaseRebudget _ _ _ _⟩
  case tick => exact ⟨_, .tick _, rfl⟩
  case start => exact ⟨_, .start _ _ _ _ (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption), rfl⟩
  case worker => exact ⟨_, .worker _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case retryWorker key request id next move due fresh unanswered =>
    obtain ⟨ticket, notExhausted, backoff⟩ := due
    exact ⟨_, .retryWorker _ key request id next move
      ⟨ticket, fun exhausted => notExhausted (Nat.le_trans more exhausted), backoff⟩ fresh unanswered, rfl⟩
  case send => exact ⟨_, .send _ _ _ _ (by assumption) (by assumption), rfl⟩
  case connected => exact ⟨_, .connected _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case timeout => exact ⟨_, .timeout _ _ _ (by assumption) (by assumption), rfl⟩
  case runtimeRefused => exact ⟨_, .runtimeRefused _ _ _ (by assumption) (by assumption), rfl⟩
  case retire => exact ⟨_, .retire _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case exitedWithoutAct => exact ⟨_, .exitedWithoutAct _ _ _ (by assumption) (by assumption) (by assumption)
    (by assumption), rfl⟩
  case processExit => exact ⟨_, .processExit _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case processLost => exact ⟨_, .processLost _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case beginRelease episode _ _ _ _ => exact absurd rfl (noPause episode)
  case finishRelease => exact ⟨_, .finishRelease _ _ _ _ (by assumption) (by assumption), rfl⟩
  case parentDelivered => exact ⟨_, .parentDelivered _ _ _ _ (by assumption) (by assumption) (by assumption), rfl⟩
  case refusalDecided => exact ⟨_, .refusalDecided _ _ _ _ _ _ _ (by assumption) (by assumption)
    (by assumption) (by assumption) (by assumption) (by assumption), rfl⟩
  case waitFact => exact ⟨_, .waitFact _ _ _, rfl⟩

theorem Step.rebudget {s t : State} {p : Part} {e : Event} (move : Step s p e t) (b : Nat)
    (more : s.workerBudget ≤ b) (noPause : ∀ episode, e ≠ .beginRelease episode) :
    Step { s with workerBudget := b } p e { t with workerBudget := b } := by
  obtain ⟨next, step, same⟩ := move.rebudgetExists b more noPause
  exact same ▸ step

#print axioms Step.rebudget

/-- R49: timed-fleet states reachable from the record `Boots` fixes, with a
configured worker budget. -/
inductive BootedAt (budget : Nat) : State → Prop where
  | initial (capacity startLimit backoffCap : Nat) :
      BootedAt budget
        { fleet := { engine := { world := {}, capacity := capacity } }, startLimit := startLimit,
          backoffCap := backoffCap, workerBudget := budget }
  | next {s t : State} {p : Part} {e : Event} : BootedAt budget s → Step s p e t → BootedAt budget t

structure Run where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, Step (state n) (owner n) (event n) (state (n + 1))

def Run.fleetView (r : Run) : Fleet.Run where
  state n := (r.state n).fleet
  owner n := (r.event n).projectOwner (r.owner n)
  event n := (r.event n).project
  valid n := projectsFleet (r.valid n)

def Run.terminalHandlersFair (run : Run) : Prop :=
  ∀ id n, (∀ m ≥ n, ∃ t, Step (run.state m) .dispatch (.base (.terminal (.answer id))) t) →
    ∃ m ≥ n, run.event m = .base (.terminal (.answer id))

theorem r9C_finalRequestHandled (run : Run) (fair : run.terminalHandlersFair) (id n : Nat)
    (req : TerminalRequest) (sent : (run.state n).fleet.finalRequests id = some req)
    (pending : (run.state n).fleet.finalReplies id = none) :
    ∃ m ≥ n, run.event m = .base (.terminal (.answer id)) ∧
      (req.ready (run.state m).fleet.engine.world →
        (run.state (m + 1)).fleet.finalReplies id = some .committed ∧
        TerminalCommit req (run.state m).fleet.engine.world (run.state (m + 1)).fleet.engine.world) := by
  let view := run.fleetView.terminal
  have dispatch : view.dispatchAvailable := by
    intro id n enabled
    obtain ⟨m, later, fired⟩ := fair id n (fun m later => by
      obtain ⟨next, answer⟩ := enabled m later
      have move : Fleet.Step (run.state m).fleet .dispatch (.terminal (.answer id)) _ :=
        .terminal _ _ _ next answer trivial
      exact ⟨_, .base _ _ _ _ move trivial trivial⟩)
    exact ⟨m, later, by simp [view, Fleet.Run.terminal, Run.fleetView, fired, Event.project, Fleet.Action.terminalView]⟩
  obtain ⟨m, later, projected, payload⟩ := r9C_correlatedTerminalAnswer view id n req sent pending dispatch
  have handled : run.event m = .base (.terminal (.answer id)) := by
    change (run.event m).project.terminalView = .answer id at projected
    cases h : run.event m <;> simp_all [Event.project, Fleet.Action.terminalView]
    case base e => cases e <;> simp_all
  refine ⟨m, later, handled, fun ready => ?_⟩
  have step := view.valid m
  have event : view.action m = .answer id := projected
  rw [event] at step
  exact authorizedTerminalAnswerCommitsExactPayload step payload ready

def Run.daemonFair (r : Run) : Prop :=
  ∀ e n, (∀ m ≥ n, ∃ t, Step (r.state m) .daemon e t) → ∃ m ≥ n, r.event m = e

def Run.releaseEventuallyEnds (r : Run) : Prop :=
  ∀ n episode, (r.state n).fleet.release = .active episode →
    ∃ m ≥ n, r.event m = .finishRelease episode

inductive StartHandler where
  | recordIntent (key : EscalationKey)
  | sendIntent (attempt : SessionId)

def StartHandler.handles : StartHandler → Event → Prop
  | .recordIntent key, .start k _ => k = key
  | .sendIntent id, .send a => a = id
  | _, _ => False

def StartHandler.enabled (h : StartHandler) (s : State) : Prop :=
  ∃ e t, Step s .daemon e t ∧ h.handles e

def Run.weakStartFair (run : Run) (h : StartHandler) : Prop :=
  ∀ n, (∀ m ≥ n, h.enabled (run.state m)) → ∃ m ≥ n, h.handles (run.event m)

/-- Implementation obligation, not a promise of an indefinitely open release
    window: an action eligible in arbitrarily late gaps must be selected. -/
def Run.daemonStartStrongFair (run : Run) (h : StartHandler) : Prop :=
  ∀ n, (∀ j ≥ n, ∃ m ≥ j, h.enabled (run.state m)) → ∃ m ≥ n, h.handles (run.event m)

theorem r9A_startSendAtReleaseGaps (run : Run) (id : SessionId) (n : Nat)
    (implementation : run.daemonStartStrongFair (.sendIntent id))
    (gaps : ∀ j ≥ n, ∃ m ≥ j, (StartHandler.sendIntent id).enabled (run.state m)) :
    ∃ m ≥ n, run.event m = .send id := by
  obtain ⟨m, later, served⟩ := implementation n gaps
  have equals (e : Event) (selected : (StartHandler.sendIntent id).handles e) :
      e = .send id := by
    cases e <;> simp_all [StartHandler.handles]
  exact ⟨m, later, equals _ served⟩

private def mayTouch (id : SessionId) : V6.Event → Prop
  | .intent _ target | .receiveRunning target | .attemptEnded target => target = id
  | _ => False

private theorem moveFramesAttempt {s t : World} {p : Part} {e : V6.Event} {id : SessionId}
    (move : Move s p e t) (untouched : ¬ mayTouch id e) :
    t.daemon.attempts id = s.daemon.attempts id := by
  cases move <;> try rfl
  all_goals
    simp [mayTouch] at untouched
    simp [put, Ne.symm untouched]

def fleetTouch (id : SessionId) : Fleet.Action → Prop
  | .engine e => mayTouch id e.worldEvent
  | _ => False

theorem fleetFramesAttempt {s t : Fleet.State} {p : Part} {e : Fleet.Action} {id : SessionId}
    (move : Fleet.Step s p e t) (untouched : ¬ fleetTouch id e) :
    t.engine.world.daemon.attempts id = s.engine.world.daemon.attempts id := by
  cases move with
  | engine _ _ _ step _ _ => exact moveFramesAttempt (projectsWorldStep step) untouched
  | admission _ _ _ step allowed =>
    have frame {s t : Admission.State} {p : Part} {e : Admission.Action}
        (admit : Admission.Step s p e t) (native : Fleet.allowAdmission e) :
        t.world.daemon.attempts = s.world.daemon.attempts := by
      cases admit <;> try solve | rfl | contradiction
      exact (Admission.admissionPreservesOtherOwners
        (Admission.Step.answer _ _ _ (by assumption) (by assumption) (by assumption))).1
        .attempt (by decide : Part.dispatch ≠ .daemon)
    exact congrFun (frame step allowed) id
  | work _ _ _ step allowed =>
    have frame {s t : WorkState} {p : Part} {e : WorkAction} (nativeStep : WorkStep s p e t)
        (native : Fleet.allowWork e) : t.engine.world.daemon.attempts = s.engine.world.daemon.attempts := by
      cases nativeStep <;> try solve | rfl | contradiction
      exact everyWriteUsesFactOwner (by assumption) .attempt (by decide : Part.dispatch ≠ .daemon)
    exact congrFun (frame step allowed) id
  | terminal _ _ _ step allowed =>
    have frame {s t : TerminalState} {p : Part} {e : TerminalAction} (nativeStep : TerminalStep s p e t)
        (native : Fleet.allowTerminal e) : t.engine.world.daemon.attempts = s.engine.world.daemon.attempts := by
      cases nativeStep <;> try solve | rfl | contradiction
      exact everyWriteUsesFactOwner (TerminalCommit.worldMove (by assumption)) .attempt (by decide : Part.dispatch ≠ .daemon)
    exact congrFun (frame step allowed) id
  | releaseBegan | releaseFinished | clock => rfl

def createdAttemptBy : V6.Event → Prop
  | .intent .. => True
  | _ => False

def fleetCreatesAttempt : Fleet.Action → Prop
  | .engine task => createdAttemptBy task.worldEvent
  | _ => False

private theorem corePendingBefore {s t : World} {p : Part} {e : V6.Event} {id : SessionId} {a : Attempt}
    (move : Move s p e t) (noNew : ¬ createdAttemptBy e)
    (row : t.daemon.attempts id = some a) (pending : a.phase = .pending) :
    s.daemon.attempts id = some a := by
  cases move <;> try exact row
  · exact False.elim (noNew trivial)
  · exact False.elim (noNew trivial)
  all_goals
    simp only [put] at row
    split at row
    · have same := Option.some.inj row
      subst a
      cases pending
    · exact row

theorem fleetPendingBefore {s t : Fleet.State} {p : Part} {e : Fleet.Action} {id : SessionId} {a : Attempt}
    (step : Fleet.Step s p e t) (noNew : ¬ fleetCreatesAttempt e)
    (row : t.engine.world.daemon.attempts id = some a) (pending : a.phase = .pending) :
    s.engine.world.daemon.attempts id = some a := by
  by_cases changed : fleetTouch id e
  · cases e <;> try exact False.elim changed
    cases step
    exact corePendingBefore (projectsWorldStep (by assumption)) noNew row pending
  · exact (fleetFramesAttempt step changed).symm.trans row

private theorem regularUntouched {s : State} {e : Fleet.Action} {id : SessionId} {ticket : StartClock}
    (ok : regular e) (endAllowed : s.baseGuard e) (pending : s.pending id ticket) :
    ¬ fleetTouch id e := by
  cases e with
  | engine action =>
    cases action <;> try exact (fun h => h)
    case failedAttempt => exact False.elim (show False from ok)
    case retryArchitect => exact False.elim (show False from ok)
    case workerIntent => exact False.elim (show False from ok)
    case retryWorker => exact False.elim (show False from ok)
    case commitParentEffect _ choice => cases choice <;> exact (fun h => h)
    case engine event =>
      cases event <;> try exact (fun h => h)
      case intent => exact False.elim (show False from ok)
      case receiveRunning => exact False.elim (show False from ok)
      case attemptEnded target =>
        intro eq
        change target = id at eq
        subst target
        obtain ⟨a, found, live, _⟩ := endAllowed
        have same := Option.some.inj (found.symm.trans pending.2.2)
        rw [same] at live
        cases live
  | _ => exact fun h => h

private theorem pendingCarries {s t : State} {p : Part} {e : Event} {id : SessionId} {ticket : StartClock}
    (step : Step s p e t) (before : s.pending id ticket) (still : t.results id = none) :
    t.pending id ticket := by
  have unchanged {next : Fleet.State} {event : Fleet.Action} {p : Part}
      (move : Fleet.Step s.fleet p event next) (untouched : ¬ fleetTouch id event) :
      next.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ :=
    (fleetFramesAttempt move untouched).trans before.2.2
  cases step <;> try exact before
  case base =>
    have frame {next : Fleet.State} {event : Fleet.Action} {owner : Part}
        (move : Fleet.Step s.fleet owner event next) (ok : regular event) (ends : s.baseGuard event) :
        next.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ :=
      unchanged move (regularUntouched ok ends before)
    simp only [State.pending, afterBaseFleet, (afterBaseClockAndStarts _ _ _).2]
    exact ⟨before.1, still, frame (by assumption) (by assumption) (by assumption)⟩
  case start key target next move due unique fresh unanswered =>
    have other : id ≠ target := by
      intro same
      subst target
      have registered := before.1
      rw [fresh] at registered
      cases registered
    exact ⟨by simpa [put, other] using before.1, still, unchanged move (Ne.symm other)⟩
  case worker key target next move fresh unanswered =>
    have other : id ≠ target := by
      intro same
      subst target
      have registered := before.1
      rw [fresh] at registered
      cases registered
    exact ⟨by simpa [put, other] using before.1, still, unchanged move (Ne.symm other)⟩
  case retryWorker key request target next move due fresh unanswered =>
    have other : id ≠ target := by
      intro same
      subst target
      have registered := before.1
      rw [fresh] at registered
      cases registered
    exact ⟨by simpa [put, other] using before.1, still, unchanged move (Ne.symm other)⟩
  case send target clock next pending move =>
    exact ⟨before.1, still, unchanged move (fun h => h)⟩
  case connected target clock next pending sent move =>
    have other : id ≠ target := by intro same; subst target; simp [put] at still
    exact ⟨before.1, still, unchanged move (Ne.symm other)⟩
  case timeout target clock pending due =>
    have other : id ≠ target := by intro same; subst target; simp [put] at still
    exact ⟨before.1, still, by simpa [State.afterFailure, put, other] using before.2.2⟩
  case runtimeRefused target clock pending sent =>
    have other : id ≠ target := by intro same; subst target; simp [put] at still
    exact ⟨before.1, still, by simpa [State.afterFailure, put, other] using before.2.2⟩
  case retire target clock next pending obsolete move =>
    have other : id ≠ target := by intro same; subst target; simp [put] at still
    exact ⟨before.1, still, unchanged move (Ne.symm other)⟩
  case exitedWithoutAct target key running _ _ _ =>
    have other : id ≠ target := by
      intro same
      subst target
      have clash := Option.some.inj (before.2.2.symm.trans running)
      cases congrArg Attempt.phase clash
    exact ⟨before.1, still, by simpa [State.afterFailure, put, other] using before.2.2⟩
  case processLost target a found running _ =>
    have other : id ≠ target := by
      intro same
      subst target
      have clash := Option.some.inj (before.2.2.symm.trans found)
      rw [← clash] at running
      cases running
    exact ⟨before.1, still, by simpa [State.afterFailure, put, other] using before.2.2⟩
  case beginRelease _ _ _ _ move => exact ⟨before.1, still, unchanged move (fun h => h)⟩
  case finishRelease _ _ _ _ move => exact ⟨before.1, still, unchanged move (fun h => h)⟩

private theorem stepTimeMonotone {s t : State} {p : Part} {e : Event} (step : Step s p e t) :
    s.now ≤ t.now := by
  cases step <;> first
  | exact Nat.le_refl _
  | exact Nat.le_succ _
  | rw [(afterBaseClockAndStarts _ _ _).1]; exact Nat.le_refl _

private theorem timeMonotone (run : Run) {n m : Nat} (later : n ≤ m) :
    (run.state n).now ≤ (run.state m).now := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact Nat.le_refl _
  | succ k ih => exact Nat.le_trans ih (stepTimeMonotone (run.valid (n + k)))

private theorem tickMovesTime {s t : State} {p : Part} (step : Step s p .tick t) :
    t.now = s.now + 1 := by
  cases step
  rfl

theorem clockReachesDeadline (run : Run) (fair : run.daemonFair) (n deadline : Nat) :
    ∃ m ≥ n, deadline ≤ (run.state m).now := by
  induction deadline with
  | zero => exact ⟨n, Nat.le_refl _, Nat.zero_le _⟩
  | succ d ih =>
    obtain ⟨j, afterStart, time⟩ := ih
    obtain ⟨m, afterJ, tick⟩ := fair .tick j (fun _ _ => ⟨_, .tick _⟩)
    have move := run.valid m
    rw [tick] at move
    have bound := timeMonotone run afterJ
    have increment := tickMovesTime move
    exact ⟨m + 1, by omega, by omega⟩

private theorem timeoutRecordsResult {s t : State} {p : Part} {id : SessionId}
    (step : Step s p (.timeout id) t) : t.results id = some (.timedOut s.now) := by
  cases step
  simp [put]

/-- Per-attempt progress needs fair daemon clocks and handlers, not runtime
    success or response. Send+receipt, timed-out failure and epoch retirement
    all leave a durable, id-specific disposition. -/
theorem r9A_timedAttemptSettles (run : Run) (fair : run.daemonFair) (n : Nat) (id : SessionId)
    (ticket : StartClock) (pending : (run.state n).pending id ticket) :
    ∃ m > n, ∃ disposition, (run.state m).results id = some disposition := by
  apply Classical.byContradiction
  intro never
  have remains (k : Nat) : (run.state (n + k)).pending id ticket := by
    induction k with
    | zero => exact pending
    | succ k ih =>
      refine pendingCarries (run.valid (n + k)) ih ?_
      cases stored : (run.state (n + (k + 1))).results id with
      | none => rfl
      | some result => exact (never ⟨_, by omega, result, stored⟩).elim
  obtain ⟨j, afterStart, due⟩ := clockReachesDeadline run fair n ticket.dueAt
  obtain ⟨m, later, fires⟩ := fair (.timeout id) j (fun m later => by
    have after : n ≤ m := Nat.le_trans afterStart later
    have pendingAt : (run.state m).pending id ticket := by
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
      exact remains k
    exact ⟨_, .timeout _ id ticket pendingAt (Nat.le_trans due (timeMonotone run later))⟩)
  have move := run.valid m
  rw [fires] at move
  exact never ⟨m + 1, by omega, .timedOut _, timeoutRecordsResult move⟩

private theorem fleetKeepsOwed {s t : Fleet.State} {p : Part} {e : Fleet.Action}
    (move : Fleet.Step s p e t) {key : ParentDutyKey} {duty : ParentDuty}
    (owed : s.engine.owed key = some duty) : t.engine.owed key = some duty := by
  cases move with
  | engine _ _ _ step _ _ => exact committedParentPersists step owed
  | admission => exact owed
  | work _ _ _ step allowed => cases step <;> first | exact owed | contradiction
  | terminal _ _ _ step allowed => cases step <;> first | exact owed | contradiction
  | releaseBegan | releaseFinished | clock => exact owed

private theorem successWritesDelivery {s t : State} {p : Part} {id : SessionId}
    (move : Step s p (.connected id) t) {key : ParentDutyKey} {duty : ParentDuty}
    (owed : s.fleet.engine.owed key = some duty)
    (started : ∃ ticket, s.starts id = some ticket ∧ ticket.role = .architect ∧ ticket.key = key.parent) :
    t.deliveries (key, id) = some () ∧ t.results id = some (.running s.now) := by
  obtain ⟨ticket, known, role, sameKey⟩ := started
  cases move
  rename_i actual _ pending _ _
  have same : actual = ticket := Option.some.inj (pending.1.symm.trans known)
  subst actual
  simp [role, sameKey, owed, put]

-- This premise speaks only about a matching session's successful first
-- connection. The delivery record itself is written by the transition.
def Run.runtimeStartsFresh (run : Run) : Prop :=
  ∀ key n, (∀ m ≥ n, (run.state m).fleet.admission.wanted key) →
    ∃ m ≥ n, ∃ id ticket,
      run.event m = .connected id ∧ (run.state m).starts id = some ticket ∧
      ticket.role = .architect ∧ ticket.key = key

theorem r9A_liveDeliveryHasReceipt (run : Run) (runtime : run.runtimeStartsFresh)
    (key : ParentDutyKey) (duty : ParentDuty) (n : Nat)
    (owed : (run.state n).fleet.engine.owed key = some duty)
    (wanted : ∀ m ≥ n, (run.state m).fleet.admission.wanted key.parent) :
    ∃ m > n, ∃ id, (run.state m).deliveries (key, id) = some () := by
  obtain ⟨m, later, id, ticket, connected, clock, role, same⟩ := runtime key.parent n wanted
  have stillOwed : (run.state m).fleet.engine.owed key = some duty := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later connected clock
    induction k with
    | zero => exact owed
    | succ k ih => exact fleetKeepsOwed (projectsFleet (run.valid (n + k))) ih
  have step := run.valid m
  rw [connected] at step
  exact ⟨m + 1, by omega, id, (successWritesDelivery step stillOwed ⟨ticket, clock, role, same⟩).1⟩

end Engine.V7.TimedFleet
