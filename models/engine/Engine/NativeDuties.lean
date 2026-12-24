import Engine.NativeFinalization
import Engine.NativeDrain

namespace Engine.V7.NativeDuties

open Engine.V6

inductive Duty where
  | work (id : Nat) | refusal (id : TimedFleet.RefusalAddress) | parent (id : ParentDutyKey)
  deriving DecidableEq, Repr

-- The receipt records that the daemon delivered into the current attempt.
def Duty.owner (_ : Duty) : Part := .daemon

inductive Source where
  | answer (ask : Nat) | check (subject : CheckSubject)
  | finalized (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result)
  | session (attempt : SessionId) (sequence : Nat)
  deriving DecidableEq, Repr

structure Failure where
  key : EscalationKey
  sequence : Nat
  deriving DecidableEq, Repr

structure State where
  reads : Table (Duty × SessionId) EscalationKey := fun _ => none
  sources : Table Nat (Source × EscalationKey) := fun _ => none
  failures : Table SessionId Failure := fun _ => none
  consumedFailures : Table SessionId Nat := fun _ => none
  nextSequence : Nat := 0
  /-- R49: the attempt whose recorded failure exhausted each worker run, with
  its sequence. Only that failure can become the architect's obligation. -/
  exhausting : Table (IssueId × V3.RequestKey) (SessionId × Nat) := fun _ => none

/-- The sequence is allocated on the actual failed-worker edge, not when
    Dispatch processes the failure. Reobservation never changes it. -/
def State.recordWorkerFailure (s : State) (attempt : SessionId) (key : EscalationKey) : State :=
  match s.failures attempt with
  | some _ => s
  | none => { s with
      failures := put s.failures attempt (some ⟨key, s.nextSequence⟩)
      nextSequence := s.nextSequence + 1 }

def failureSequenceAt (s t : State) (attempt : SessionId) : Option Nat :=
  match s.failures attempt with
  | some _ => none
  | none => (t.failures attempt).map Failure.sequence

theorem recordWorkerFailureExactly (s : State) (attempt : SessionId) (key : EscalationKey)
    (fresh : s.failures attempt = none) :
    let t := s.recordWorkerFailure attempt key
    t.failures attempt = some ⟨key, s.nextSequence⟩ ∧
    failureSequenceAt s t attempt = some s.nextSequence ∧
    t.nextSequence = s.nextSequence + 1 ∧
    (∀ other, other ≠ attempt → t.failures other = s.failures other) ∧
    t.sources = s.sources ∧ t.consumedFailures = s.consumedFailures := by
  refine ⟨by simp [State.recordWorkerFailure, fresh, put], ?_, ?_, ?_, ?_, ?_⟩
  · simp [State.recordWorkerFailure, failureSequenceAt, fresh, put]
  · simp [State.recordWorkerFailure, fresh]
  · intro other ne
    simp [State.recordWorkerFailure, fresh, put, ne]
  · simp [State.recordWorkerFailure, fresh]
  · simp [State.recordWorkerFailure, fresh]

theorem recordWorkerFailureReplay (s : State) (attempt : SessionId) (key : EscalationKey)
    (prior : s.failures attempt ≠ none) : s.recordWorkerFailure attempt key = s := by
  cases h : s.failures attempt with
  | none => exact (prior h).elim
  | some _ => simp [State.recordWorkerFailure, h]

abbrev world (s : TimedFleet.State) : World := s.fleet.engine.world

def Open (f : TimedFleet.State) (key : EscalationKey) : Duty → Prop
  | .work id => ∃ d, (world f).dispatch.obligations id = some d ∧ d.key = key ∧
      (world f).dispatch.decided id = none
  | .refusal id => ∃ d, f.refusalDuties id = some d ∧ d.key = key ∧ f.refusalDecisions id = none
  | .parent id => id.parent = key ∧ id.current (world f) ∧
      (∃ d, f.fleet.engine.owed id = some d) ∧ f.fleet.engine.decisions id = none ∧
      f.fleet.engine.cancelledChoices id = none

def Intake (s : State) (f : TimedFleet.State) (duty : Duty) (attempt : SessionId) : Prop :=
  s.reads (duty, attempt) = none ∧
  match duty with
  | .parent id => f.deliveries (id, attempt) = none
  | _ => True

def deliver (f : TimedFleet.State) (duty : Duty) (attempt : SessionId) : TimedFleet.State :=
  match duty with
  | .parent id => { f with deliveries := put f.deliveries (id, attempt) (some ()) }
  | _ => f

theorem deliver_current (f : TimedFleet.State) (duty : Duty) (attempt : SessionId) :
    world (deliver f duty attempt) = world f := by cases duty <;> rfl

private def withDispatch (f : TimedFleet.State) (d : Dispatch) : TimedFleet.State :=
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world :=
    { world f with dispatch := d } } } }

private def withOwed (d : Dispatch) (f : TimedFleet.State) (key : EscalationKey)
    (owed : Nat) : Dispatch :=
  { d with obligations := put d.obligations owed (some ⟨key, f.now, none⟩) }

def openOwed (f : TimedFleet.State) (key : EscalationKey) (owed : Nat) : TimedFleet.State :=
  withDispatch f (withOwed (world f).dispatch f key owed)

def recordAnswer (f : TimedFleet.State) (ask owed : Nat) (a : PersonAsk) : TimedFleet.State :=
  let d := (world f).dispatch
  withDispatch f { withOwed d f a.key owed with
    personAnswers := put d.personAnswers ask (some ()) }

def recordCheck (f : TimedFleet.State) (key : EscalationKey) (x : Issue)
    (subject : CheckSubject) (value : Option CheckState) (owed : Nat) : TimedFleet.State :=
  let d := (world f).dispatch
  let basis := { x.closeBasis with results := put x.closeBasis.results subject value }
  withDispatch f { withOwed d f key owed with
    issues := put d.issues key.issue (some { x with closeBasis := basis }) }

def FreshOwed (s : State) (f : TimedFleet.State) (owed : Nat) : Prop :=
  s.sources owed = none ∧ (world f).dispatch.obligations owed = none

def State.markSource (s : State) (src : Source) (key : EscalationKey) (owed : Nat) : State :=
  { s with sources := put s.sources owed (some (src, key)) }

inductive Event where
  | delivery (duty : Duty) (attempt : SessionId)
  | answer (ask owed : Nat)
  | check (key : EscalationKey) (subject : CheckSubject) (value : Option CheckState) (owed : Nat)
  | finalized (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) (owed : Nat)
  | session (attempt : SessionId) (sequence owed : Nat)
  deriving DecidableEq, Repr

def Event.timedEvent : Event → Option TimedFleet.Event
  | .delivery (.parent id) attempt => some (.parentDelivered id attempt)
  | .answer ask _ => some (.base (.engine (.engine (.answerAsk ask))))
  | .check key .. => some (.base (.engine (.engine (.basisRecorded key.issue))))
  | _ => none

def Event.finalizationEvent : Event → Option NativeFinalization.Event
  | .finalized key result _ => some (.record key result)
  | _ => none

def Event.source : Event → Option (Source × Nat)
  | .answer ask owed => some (.answer ask, owed)
  | .check _ subject _ owed => some (.check subject, owed)
  | .finalized key result owed => some (.finalized key result, owed)
  | .session attempt seq owed => some (.session attempt seq, owed)
  | .delivery .. => none

/-- Answer, check and finalization receipts create the real Dispatch owed row
    in the same step. Session handling consumes an already recorded failure. -/
inductive Step : State → TimedFleet.State → NativeFinalization.State → Part → Event →
    State → TimedFleet.State → NativeFinalization.State → Prop where
  | delivery (s : State) (f : TimedFleet.State) (z : NativeFinalization.State)
      (duty : Duty) (attempt : SessionId) (key : EscalationKey)
      (openDuty : Open f key duty) (current : f.current key)
      (reader : (world f).currentArchitect key attempt) (fresh : Intake s f duty attempt) :
      Step s f z duty.owner (.delivery duty attempt)
        { s with reads := put s.reads (duty, attempt) (some key) } (deliver f duty attempt) z
  | answer (s : State) (f : TimedFleet.State) (z : NativeFinalization.State)
      (ask owed : Nat) (a : PersonAsk) (found : (world f).dispatch.personAsks ask = some a)
      (unanswered : (world f).dispatch.personAnswers ask = none) (fresh : FreshOwed s f owed) :
      Step s f z .dispatch (.answer ask owed) (s.markSource (.answer ask) a.key owed)
        (recordAnswer f ask owed a) z
  | check (s : State) (f : TimedFleet.State) (z : NativeFinalization.State)
      (key : EscalationKey) (subject : CheckSubject) (value : Option CheckState) (owed : Nat) (x : Issue)
      (found : (world f).dispatch.issues key.issue = some x) (epoch : key = x.key key.issue)
      (revision : x.closeBasis.issueRevision = x.row.basis.revision)
      (changed : x.closeBasis.results subject ≠ value) (fresh : FreshOwed s f owed) :
      Step s f z .dispatch (.check key subject value owed) (s.markSource (.check subject) key owed)
        (recordCheck f key x subject value owed) z
  | finalized (s : State) (f : TimedFleet.State) (z : NativeFinalization.State)
      (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) (owed : Nat)
      (x : Issue) (t : TimedFleet.State) (next : NativeFinalization.State)
      (found : (world f).dispatch.issues key.issue = some x)
      (recorded : NativeFinalization.Step z f .dispatch (.record key result) next t)
      (fresh : FreshOwed s f owed) :
      Step s f z .dispatch (.finalized key result owed)
        (s.markSource (.finalized key result) (x.key key.issue) owed) (openOwed t (x.key key.issue) owed) next
  -- R49/R62: a failed worker attempt becomes its architect's obligation only
  -- when its failure is the one that exhausted its run (recorded at the
  -- failure edge), and only once.
  | session (s : State) (f : TimedFleet.State) (z : NativeFinalization.State)
      (attempt : SessionId) (seq owed : Nat) (key : EscalationKey) (run : IssueId × V3.RequestKey)
      (failure : s.failures attempt = some ⟨key, seq⟩)
      (unconsumed : s.consumedFailures attempt = none) (current : f.current key)
      (crossing : s.exhausting run = some (attempt, seq))
      (fresh : FreshOwed s f owed) :
      Step s f z .dispatch (.session attempt seq owed)
        { s.markSource (.session attempt seq) key owed with
          consumedFailures := put s.consumedFailures attempt (some owed) } (openOwed f key owed) z

def deliveryReceipt (s t : State) (duty : Duty) (attempt : SessionId) : Prop :=
  s.reads (duty, attempt) = none ∧ (t.reads (duty, attempt)).isSome

def sourceCommit (e : Event) (t : State) : Option (Source × EscalationKey × Nat) :=
  match e.source with
  | none => none
  | some (src, owed) => match t.sources owed with
    | some (stored, key) => if src = stored then some (src, key, owed) else none
    | none => none

theorem Step.deliveryExactly {s f z p duty attempt next t z'}
    (step : Step s f z p (.delivery duty attempt) next t z') :
    p = duty.owner ∧ z' = z ∧
    ∃ key, Open f key duty ∧ t.current key ∧ (world t).currentArchitect key attempt ∧
      Intake s f duty attempt ∧ next = { s with reads := put s.reads (duty, attempt) (some key) } ∧
      t = deliver f duty attempt ∧ deliveryReceipt s next duty attempt := by
  cases step
  expose_names
  have fresh : Intake s f duty attempt := by assumption
  refine ⟨rfl, rfl, key, by assumption, ?_, ?_, fresh, rfl, rfl, fresh.1, ?_⟩
  · change ∃ x, (world (deliver f duty attempt)).dispatch.issues key.issue = some x ∧
        key = x.key key.issue ∧ x.active
    rw [deliver_current]
    assumption
  · rw [deliver_current]
    assumption
  · simp [put]

theorem Step.parentDeliveryExactly {s f z p id attempt next t z'}
    (step : Step s f z p (.delivery (.parent id) attempt) next t z') :
    f.deliveries (id, attempt) = none ∧ t.deliveries (id, attempt) = some () := by
  obtain ⟨_, _, _, _, _, _, fresh, _, rfl, _⟩ := step.deliveryExactly
  exact ⟨fresh.2, by simp [deliver, put]⟩

theorem Step.answerExactly {s f z p ask owed next t z'}
    (step : Step s f z p (.answer ask owed) next t z') :
    p = .dispatch ∧ z' = z ∧ (world t).dispatch.personAnswers ask = some () ∧
    ∃ a, (world f).dispatch.personAsks ask = some a ∧
      Move (world f) .dispatch (.answerAsk ask) (world t) := by
  cases step
  rename_i a found unanswered fresh
  exact ⟨rfl, rfl, by simp [recordAnswer, withDispatch, put], a, found,
    .answerAsk _ _ _ _ a found unanswered fresh.2⟩

theorem Step.checkExactly {s f z p key subject value owed next t z'}
    (step : Step s f z p (.check key subject value owed) next t z') :
    p = .dispatch ∧ z' = z ∧ ∃ x y,
      (world f).dispatch.issues key.issue = some x ∧ key = x.key key.issue ∧
      (world t).dispatch.issues key.issue = some y ∧ y.key key.issue = x.key key.issue ∧
      x.closeBasis.results subject ≠ value ∧ y.closeBasis.results subject = value ∧
      (∀ other, other ≠ subject → y.closeBasis.results other = x.closeBasis.results other) := by
  cases step
  expose_names
  let y : Issue := { x with closeBasis := { x.closeBasis with
    results := put x.closeBasis.results subject value } }
  refine ⟨rfl, rfl, x, y, by assumption, by assumption, ?_, rfl, by assumption, ?_, ?_⟩
  · simp [recordCheck, withDispatch, put, y]
  · simp [put, y]
  · intro other ne
    simp [put, y, ne]

theorem Step.finalizationExactly {s f z p key result owed next t z'}
    (step : Step s f z p (.finalized key result owed) next t z') :
    p = .dispatch ∧ ∃ x committed, (world f).dispatch.issues key.issue = some x ∧
      NativeFinalization.Step z f .dispatch (.record key result) z' committed ∧
      t = openOwed committed (x.key key.issue) owed := by
  cases step
  exact ⟨rfl, _, _, by assumption, by assumption, rfl⟩

theorem Step.sessionExactly {s f z p attempt seq owed next t z'}
    (step : Step s f z p (.session attempt seq owed) next t z') :
    p = .dispatch ∧ z' = z ∧ s.consumedFailures attempt = none ∧
    next.consumedFailures attempt = some owed ∧
    ∃ key, s.failures attempt = some ⟨key, seq⟩ ∧ f.current key ∧ t = openOwed f key owed := by
  cases step
  exact ⟨rfl, rfl, by assumption, by simp [put], _, by assumption, by assumption, rfl⟩

/-- R49 and the owner's condition (2026-12-24 14:41Z): opening the
architect's obligation for an exhausted run needs no launch availability.
Its exhausting failure, unconsumed, for a current run, with a fresh
obligation ID, is enough. -/
theorem sessionEnabledAtExhaustion {s : State} {f : TimedFleet.State} {z : NativeFinalization.State}
    {run : IssueId × V3.RequestKey} {attempt : SessionId} {seq owed : Nat} {key : EscalationKey}
    (crossing : s.exhausting run = some (attempt, seq)) (failure : s.failures attempt = some ⟨key, seq⟩)
    (unconsumed : s.consumedFailures attempt = none) (current : f.current key) (fresh : FreshOwed s f owed) :
    ∃ next t, Step s f z .dispatch (.session attempt seq owed) next t z :=
  ⟨_, _, .session s f z attempt seq owed key run failure unconsumed current crossing fresh⟩

#print axioms sessionEnabledAtExhaustion

private theorem openedOwed (f : TimedFleet.State) (key : EscalationKey) (owed : Nat) :
    ∃ d, (world (openOwed f key owed)).dispatch.obligations owed = some d ∧ d.key = key :=
  ⟨⟨key, f.now, none⟩, by simp [openOwed, withDispatch, withOwed, put], rfl⟩

private theorem answeredOwed (f : TimedFleet.State) (ask owed : Nat) (a : PersonAsk) :
    ∃ d, (world (recordAnswer f ask owed a)).dispatch.obligations owed = some d ∧ d.key = a.key :=
  ⟨⟨a.key, f.now, none⟩, by simp [recordAnswer, withDispatch, withOwed, put], rfl⟩

private theorem checkedOwed (f : TimedFleet.State) (key : EscalationKey) (x : Issue)
    (subject : CheckSubject) (value : Option CheckState) (owed : Nat) :
    ∃ d, (world (recordCheck f key x subject value owed)).dispatch.obligations owed =
      some d ∧ d.key = key :=
  ⟨⟨key, f.now, none⟩, by simp [recordCheck, withDispatch, withOwed, put], rfl⟩

theorem Step.sourceAtomic {s f z p e next t z' src key owed}
    (step : Step s f z p e next t z') (source : sourceCommit e next = some (src, key, owed)) :
    ∃ d, (world t).dispatch.obligations owed = some d ∧ d.key = key := by
  cases step <;>
    simp [sourceCommit, Event.source, State.markSource, put] at source
  all_goals
    obtain ⟨_, rfl, rfl⟩ := source
    first | exact answeredOwed _ _ _ _ | exact checkedOwed _ _ _ _ _ _ | exact openedOwed _ _ _

/- The stable action identity is in the existing outbox or committed work
   row. These are observations of the transition, not second effect records. -/
inductive Action where
  | worker (request : V3.RequestKey) | terminal (id : Nat) | ask (id : Nat) | cancel (attempt : SessionId)
  deriving DecidableEq, Repr

def ActionOf (f : TimedFleet.State) (issue : IssueId) (owed : Nat) : Action → Prop
  | .worker req => ∃ d, (world f).agents.decisions owed = some d ∧ d.key.issue = issue ∧ d.request = req
  | .ask id => ∃ a, (world f).agents.personAskIntents id = some a ∧
      a.key.issue = issue ∧ a.act = .workDecision owed
  | _ => False

def IntentAt (f t : TimedFleet.State) (issue : IssueId) : Action → Prop
  | .worker req => (world f).dispatch.work issue req = none ∧ (world t).dispatch.work issue req ≠ none
  | .terminal id => f.fleet.finalRequests id = none ∧
      ∃ req, t.fleet.finalRequests id = some req ∧ req.key.issue = issue
  | .ask id => (world f).agents.personAskIntents id = none ∧
      ∃ ask, (world t).agents.personAskIntents id = some ask ∧ ask.key.issue = issue
  | .cancel _ => False

def TerminalEffect (req : TerminalRequest) (s : World) : Prop :=
  match req with
  | .close key _ _ _ => ∃ x, s.dispatch.issues key.issue = some x ∧
      x.closed = some key ∧ x.row.status = .done
  | .stop key actor _ _ => ∃ x, s.dispatch.issues key.issue = some x ∧
      x.stopped = some ⟨key, actor, key.epoch + 1⟩ ∧ x.row.status = .backlog

theorem terminalEffectOfCommit {req : TerminalRequest} {s t : World}
    (commit : TerminalCommit req s t) : TerminalEffect req t := by
  cases commit <;> simp [TerminalEffect, World.stopFamily, Issue.withStop, V3.IssueRow.edit, put]

/- The start result, durable failure and exact ended attempt occur together.
   The caller runs this observation on the actual timed edge. -/
def SentWorkerFailureAt (f t : TimedFleet.State) (event : TimedFleet.Event)
    (attempt : SessionId) (key : EscalationKey) : Prop :=
  ∃ ticket, f.starts attempt = some ticket ∧ f.results attempt = none ∧
    ticket.key = key ∧ ticket.role = .worker ∧ f.sent attempt = some () ∧
    (world t).daemon.attempts attempt = some ⟨key, .worker, .ended⟩ ∧
    ((event = .timeout attempt ∧ t.fleet.engine.failures attempt = some .firstTurnTimedOut) ∨
     (event = .runtimeRefused attempt ∧ t.fleet.engine.failures attempt = some .runtimeRefused))

theorem timeoutWorkerFailure {f t : TimedFleet.State} {attempt : SessionId}
    (step : TimedFleet.Step f .daemon (.timeout attempt) t)
    (sent : f.sent attempt = some ()) (key : EscalationKey)
    (worker : ∃ ticket, f.starts attempt = some ticket ∧ ticket.key = key ∧ ticket.role = .worker) :
    SentWorkerFailureAt f t (.timeout attempt) attempt key := by
  cases step
  expose_names
  have pending : f.pending attempt ticket := by assumption
  obtain ⟨other, found, atKey, role⟩ := worker
  have same : ticket = other := Option.some.inj (pending.1.symm.trans found)
  subst other
  exact ⟨ticket, pending.1, pending.2.1, atKey, role, sent,
    by simp [TimedFleet.State.afterFailure, put, atKey, role], .inl ⟨rfl, by
      simp [TimedFleet.State.afterFailure, put]⟩⟩

theorem refusedWorkerFailure {f t : TimedFleet.State} {attempt : SessionId}
    (step : TimedFleet.Step f .daemon (.runtimeRefused attempt) t) (key : EscalationKey)
    (worker : ∃ ticket, f.starts attempt = some ticket ∧ ticket.key = key ∧ ticket.role = .worker) :
    SentWorkerFailureAt f t (.runtimeRefused attempt) attempt key := by
  cases step
  rename_i ticket pending sent
  obtain ⟨other, found, atKey, role⟩ := worker
  have same : ticket = other := Option.some.inj (pending.1.symm.trans found)
  subst other
  exact ⟨ticket, pending.1, pending.2.1, atKey, role, sent,
    by simp [TimedFleet.State.afterFailure, put, atKey, role], .inr ⟨rfl, by
      simp [TimedFleet.State.afterFailure, put]⟩⟩

inductive FailureEdge where
  | timeout | runtimeRefusal | queueExpiry

def FailureEdge.cause : FailureEdge → FailureCause
  | .timeout => .firstTurnTimedOut
  | .runtimeRefusal => .runtimeRefused
  | .queueExpiry => .queueExpired

def FailureEdge.receipt (cause : FailureEdge) (now : Nat) : TimedFleet.StartResult :=
  match cause with
  | .timeout => .timedOut now
  | .runtimeRefusal => .runtimeRefused now
  | .queueExpiry => .queueExpired now

def FailureEdge.sent : FailureEdge → Option Unit
  | .queueExpiry => none
  | _ => some ()

/-- Read the failed edge itself. A label without the actual first attempt
result, or a repeat of a durable result, cannot allocate a failure sequence. -/
def failedWorker (before after : TimedFleet.State) (edge : FailureEdge) (id : SessionId) :
    Option EscalationKey :=
  match before.starts id with
  | none => none
  | some ticket =>
    if ticket.role = .worker ∧ before.results id = none ∧ before.sent id = edge.sent ∧
        (world before).daemon.attempts id = some ⟨ticket.key, .worker, .pending⟩ ∧
        (world after).daemon.attempts id = some ⟨ticket.key, .worker, .ended⟩ ∧
        after.results id = some (edge.receipt before.now) ∧
        after.fleet.engine.failures id = some edge.cause then some ticket.key
    else none

/-- R49: the failure that takes its run's count to the budget at this very
edge is the run's exhausting source. At most one is recorded per run. -/
def State.recordExhaustion (s : State) (before after : TimedFleet.State) (id : SessionId) : State :=
  match after.workerRun id, s.failures id with
  | some run, some failure =>
    if ((before.fleet.engine.workerRetries run).getD {}).consecutive < before.workerBudget ∧
        after.workerBudget ≤ ((after.fleet.engine.workerRetries run).getD {}).consecutive ∧
        s.exhausting run = none then
      { s with exhausting := put s.exhausting run (some (id, failure.sequence)) }
    else s
  | _, _ => s

@[simp] theorem State.recordExhaustionFailures (s : State) (before after : TimedFleet.State) (id : SessionId) :
    (s.recordExhaustion before after id).failures = s.failures := by
  unfold State.recordExhaustion
  split
  · split <;> rfl
  · rfl

@[simp] theorem State.recordExhaustionConsumed (s : State) (before after : TimedFleet.State) (id : SessionId) :
    (s.recordExhaustion before after id).consumedFailures = s.consumedFailures := by
  unfold State.recordExhaustion
  split
  · split <;> rfl
  · rfl

@[simp] theorem State.recordExhaustionSources (s : State) (before after : TimedFleet.State) (id : SessionId) :
    (s.recordExhaustion before after id).sources = s.sources := by
  unfold State.recordExhaustion
  split
  · split <;> rfl
  · rfl

@[simp] theorem State.recordExhaustionReads (s : State) (before after : TimedFleet.State) (id : SessionId) :
    (s.recordExhaustion before after id).reads = s.reads := by
  unfold State.recordExhaustion
  split
  · split <;> rfl
  · rfl

def State.captureFailedWorker (s : State) (before after : TimedFleet.State) (edge : FailureEdge)
    (id : SessionId) : State :=
  match failedWorker before after edge id with
  | some key => (s.recordWorkerFailure id key).recordExhaustion before after id
  | none => s

/-- R49: a worker whose running process was lost failed at this edge; the
failure is read from the edge itself, after the start receipt. -/
def lostWorker (before after : TimedFleet.State) (id : SessionId) : Option EscalationKey :=
  match (world before).daemon.attempts id with
  | some a =>
    if a.role = .worker ∧ a.phase = .running ∧ before.exits id = some .lost ∧
        (world after).daemon.attempts id = some ⟨a.key, .worker, .ended⟩ ∧
        after.fleet.engine.failures id = some .processLost then some a.key
    else none
  | none => none

def State.captureLostWorker (s : State) (before after : TimedFleet.State) (id : SessionId) : State :=
  match lostWorker before after id with
  | some key => (s.recordWorkerFailure id key).recordExhaustion before after id
  | none => s

def State.captureFleet (s : State) (before after : TimedFleet.State) : TimedFleet.Event → State
  | .timeout id => s.captureFailedWorker before after .timeout id
  | .runtimeRefused id => s.captureFailedWorker before after .runtimeRefusal id
  | .processLost id => s.captureLostWorker before after id
  | _ => s

theorem captureFailedWorkerExactly (s : State) (before after : TimedFleet.State)
    (edge : FailureEdge) (id : SessionId) (seq : Nat) :
    failureSequenceAt s (s.captureFailedWorker before after edge id) id = some seq ↔
      ∃ key, failedWorker before after edge id = some key ∧ s.failures id = none ∧
        seq = s.nextSequence := by
  cases captured : failedWorker before after edge id with
  | none =>
    cases prior : s.failures id <;> simp [State.captureFailedWorker, failureSequenceAt, captured, prior]
  | some key =>
    cases prior : s.failures id with
    | none => simp [State.captureFailedWorker, captured, failureSequenceAt, State.recordWorkerFailure,
        prior, put, eq_comm]
    | some _ => simp [failureSequenceAt, prior]

def CommitAt (f t : TimedFleet.State) (event : Option TimedFleet.Event) (issue : IssueId) : Action → Prop
  | .worker req => (world f).requestExecutedAt (world t) issue req
  | .terminal id => ∃ req, f.fleet.finalRequests id = some req ∧ req.key.issue = issue ∧
      event = some (.base (.terminal (.answer id))) ∧ f.fleet.finalReplies id = none ∧
      t.fleet.finalReplies id = some .committed ∧ TerminalEffect req (world t)
  | .ask id => ∃ ask, (world f).dispatch.personAsks id = none ∧
      (world t).dispatch.personAsks id = some ask ∧ ask.key.issue = issue
  | .cancel _ => False

def TerminalRefusedAt (origin f t : TimedFleet.State) (event : Option TimedFleet.Event)
    (issue : IssueId) (id : Nat) : Prop :=
  ∃ req, origin.fleet.finalRequests id = some req ∧ req.key.issue = issue ∧
    f.fleet.finalRequests id = some req ∧ f.fleet.finalReplies id = none ∧
    event = some (.base (.terminal (.answer id))) ∧ ¬ req.ready (world f) ∧
    t.fleet.finalReplies id = some .refused ∧
    (t.current req.key → ∃ duty, t.refusalDuties (.terminal id) = some duty ∧ duty.key = req.key)

theorem TerminalRefusedAt.notCommitted {origin f t event issue id}
    (refused : TerminalRefusedAt origin f t event issue id) : ¬ CommitAt f t event issue (.terminal id) := by
  rintro ⟨_, _, _, _, _, committed, _⟩
  obtain ⟨_, _, _, _, _, _, _, rejected, _⟩ := refused
  cases committed.symm.trans rejected

/-- Use with the applied cancellation observation, never mere authorization. -/
def WorkerCancelledAt (origin : TimedFleet.State) (cancelled : SessionId → Prop)
    (issue : IssueId) (req : V3.RequestKey) : Prop :=
  ∃ work, (world origin).dispatch.work issue req = some work ∧ cancelled work.worker

theorem workerCancelledByDrain {origin f t : TimedFleet.State} {s next : NativeDrain.State}
    {issue : IssueId} {req : V3.RequestKey} {work : V3.WorkRequest}
    (found : (world origin).dispatch.work issue req = some work)
    (step : NativeDrain.Step s f .daemon (.cancelStart issue work.worker) next t) :
    WorkerCancelledAt origin (fun attempt =>
      ∃ ticket, f.pending attempt ticket ∧ ticket.key.issue = issue ∧
        (world t).daemon.attempts attempt = some ⟨ticket.key, ticket.role, .ended⟩) issue req := by
  obtain ⟨_, _, _, _, ⟨ticket, pending, sameIssue, _, ended⟩, _, _⟩ := step.cancelledStartExactly
  exact ⟨work, found, ticket, pending, sameIssue, ended⟩

/-- A recipient can receive stale or duplicate intake. Only the matching
open, current duty writes a new receipt. The fault variant takes the same
input with a legal uptake available but loses its receipt. -/
inductive DutyIntake (dropsReceipt : Bool) :
    State → TimedFleet.State → NativeFinalization.State → Part → Duty → SessionId →
    State → TimedFleet.State → NativeFinalization.State → Prop where
  | deliver {s f z duty id next t z'}
      (move : Step s f z duty.owner (.delivery duty id) next t z') :
      DutyIntake dropsReceipt s f z duty.owner duty id next t z'
  | ignore (s : State) (f : TimedFleet.State) (z : NativeFinalization.State)
      (duty : Duty) (id : SessionId)
      (unavailable : ¬ ∃ next t z', Step s f z duty.owner (.delivery duty id) next t z') :
      DutyIntake dropsReceipt s f z duty.owner duty id s f z
  | drop (s : State) (f : TimedFleet.State) (z : NativeFinalization.State)
      (duty : Duty) (id : SessionId) (fault : dropsReceipt = true)
      (enabled : ∃ next t z', Step s f z duty.owner (.delivery duty id) next t z') :
      DutyIntake dropsReceipt s f z duty.owner duty id s f z

theorem noDuplicateReceipt (s : State) (duty : Duty) (id : SessionId) :
    ¬ deliveryReceipt s s duty id := by
  rintro ⟨fresh, observed⟩
  simp [fresh] at observed

theorem DutyIntake.receiptExactly {fault s f z p duty id next t z'}
    (move : DutyIntake fault s f z p duty id next t z') :
    deliveryReceipt s next duty id ↔ Step s f z p (.delivery duty id) next t z' := by
  constructor
  · intro received
    cases move
    · assumption
    · exact (noDuplicateReceipt _ _ _ received).elim
    · exact (noDuplicateReceipt _ _ _ received).elim
  · intro accepted
    obtain ⟨_, _, _, _, _, _, _, _, _, receipt⟩ := accepted.deliveryExactly
    exact receipt

namespace Controls

private def key : EscalationKey := ⟨0, 0⟩
private def issue : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def ticket : TimedFleet.StartClock := ⟨key, .worker, 3⟩
private def pendingFleet : TimedFleet.State := {
  fleet := { engine := { world := {
    dispatch := { issues := put (fun _ => none) 0 (some issue) }
    daemon := {
      attempts := put (put (fun _ => none) 1 (some ⟨key, .architect, .running⟩)) 5
        (some ⟨key, .worker, .pending⟩)
      architectAuthority := put (fun _ => none) key (some 1)
      workerTickets := put (fun _ => none) 5 (some ⟨key, ⟨0, 2⟩, ⟨2, 5⟩, 5, 0⟩) } } } }
  now := 3
  starts := put (fun _ => none) 5 (some ticket)
  sent := put (fun _ => none) 5 (some ()) }

private def failedFleet : TimedFleet.State := { pendingFleet with
  fleet := pendingFleet.afterFailure 5 ticket .firstTurnTimedOut
  results := put pendingFleet.results 5 (some (.timedOut 3)) }

private def recordedFailure : State := ({} : State).captureFleet pendingFleet failedFleet (.timeout 5)
private def obligationState : State :=
  { recordedFailure.markSource (.session 5 0) key 4 with
    consumedFailures := put recordedFailure.consumedFailures 5 (some 4) }
private def obligationFleet := openOwed failedFleet key 4
private def received : State := { obligationState with
  reads := put obligationState.reads (.work 4, 1) (some key) }

theorem exactWorkerFailureAndDuty :
    TimedFleet.Step pendingFleet .daemon (.timeout 5) failedFleet ∧
    failureSequenceAt {} recordedFailure 5 = some 0 ∧
    Step recordedFailure failedFleet {} .dispatch (.session 5 0 4) obligationState obligationFleet {} ∧
    sourceCommit (.session 5 0 4) obligationState = some (.session 5 0, key, 4) ∧
    (world obligationFleet).dispatch.obligations 4 = some ⟨key, 3, none⟩ ∧
    DutyIntake false obligationState obligationFleet {} .daemon (.work 4) 1 received obligationFleet {} ∧
    DutyIntake true obligationState obligationFleet {} .daemon (.work 4) 1 obligationState obligationFleet {} ∧
    deliveryReceipt obligationState received (.work 4) 1 ∧
    ¬ deliveryReceipt obligationState obligationState (.work 4) 1 := by
  have timed : TimedFleet.Step pendingFleet .daemon (.timeout 5) failedFleet :=
    .timeout _ _ ticket ⟨rfl, rfl, rfl⟩ (by decide)
  have opened : Step recordedFailure failedFleet {} .dispatch (.session 5 0 4) obligationState obligationFleet {} :=
    .session _ _ _ _ _ _ key (0, ⟨0, 2⟩) rfl rfl ⟨issue, rfl, rfl, Or.inl rfl⟩ rfl ⟨rfl, rfl⟩
  have delivery : Step obligationState obligationFleet {} .daemon (.delivery (.work 4) 1)
      received obligationFleet {} :=
    .delivery _ _ _ _ _ key ⟨_, rfl, rfl, rfl⟩ ⟨issue, rfl, rfl, Or.inl rfl⟩
      ⟨rfl, rfl⟩ ⟨rfl, trivial⟩
  exact ⟨timed, rfl, opened, rfl, rfl, .deliver delivery, .drop _ _ _ _ _ rfl ⟨_, _, _, delivery⟩,
    ⟨rfl, rfl⟩, noDuplicateReceipt _ _ _⟩

/-! ### R49: a budget-two worker run composed from actual steps

The budget is read at boot (`Boots`), so these states differ from the
budget-one fixture above only by the configured count and the slot and
request the retry needs. Failure 1 is recorded and opens no obligation; the
capped backoff then passes; a fresh attempt of the same request starts and is
sent; failure 2 exhausts the run, so it is recorded as the run's exhausting
source. Only that source opens the architect's obligation, once: the older
failure 1 cannot open it, even out of order. `exactWorkerFailureAndDuty` is the
budget-one run. -/

private def req : V3.RequestKey := ⟨0, 2⟩
private def work : V3.WorkRequest := ⟨2, 5⟩
private def two : TimedFleet.State := { pendingFleet with
  fleet := { pendingFleet.fleet with
    occupied := [⟨0, key, issue.row.basis, .alreadyWorking⟩]
    engine := { pendingFleet.fleet.engine with world := { pendingFleet.fleet.engine.world with
      dispatch := { pendingFleet.fleet.engine.world.dispatch with
        work := fun i => if i = 0 then put (fun _ => none) req (some work) else fun _ => none }
      daemon := { pendingFleet.fleet.engine.world.daemon with slots := [0] } } } }
  workerBudget := 2 }
private def twoFailed : TimedFleet.State := { two with
  fleet := two.afterFailure 5 ticket .firstTurnTimedOut
  results := put two.results 5 (some (.timedOut 3)) }
private def twoTicked : TimedFleet.State := { twoFailed with now := 4 }
private def retryTicket : TimedFleet.StartClock := ⟨key, .worker, 5⟩
private def twoRetriedFleet : Fleet.State := { twoTicked.fleet with engine := { twoTicked.fleet.engine with
  world := { twoTicked.fleet.engine.world with daemon := { twoTicked.fleet.engine.world.daemon with
    attempts := put twoTicked.fleet.engine.world.daemon.attempts 6 (some ⟨key, .worker, .pending⟩)
    workerTickets := put twoTicked.fleet.engine.world.daemon.workerTickets 6
      (some ⟨key, req, work, 6, 0⟩) } } } }
private def twoRetried : TimedFleet.State := { twoTicked with
  fleet := twoRetriedFleet, starts := put twoTicked.starts 6 (some retryTicket) }
private def twoSentFleet : Fleet.State := { twoRetriedFleet with engine := { twoRetriedFleet.engine with
  world := { twoRetriedFleet.engine.world with daemon := { twoRetriedFleet.engine.world.daemon with
    runtimeOutbox := put twoRetriedFleet.engine.world.daemon.runtimeOutbox 6 (some key) } } } }
private def twoSent : TimedFleet.State := { twoRetried with
  fleet := twoSentFleet, sent := put twoRetried.sent 6 (some ()) }
private def twoLate : TimedFleet.State := { twoSent with now := 5 }
private def twoFailed2 : TimedFleet.State := { twoLate with
  fleet := twoLate.afterFailure 6 retryTicket .firstTurnTimedOut
  results := put twoLate.results 6 (some (.timedOut 5)) }
private def twoRecorded1 : State := ({} : State).captureFleet two twoFailed (.timeout 5)
private def twoRecorded2 : State := twoRecorded1.captureFleet twoLate twoFailed2 (.timeout 6)
private def twoOwed : State :=
  { twoRecorded2.markSource (.session 6 1) key 4 with
    consumedFailures := put twoRecorded2.consumedFailures 6 (some 4) }

theorem budgetTwoWorkerRun :
    TimedFleet.Step two .daemon (.timeout 5) twoFailed ∧
    failureSequenceAt {} twoRecorded1 5 = some 0 ∧
    (∀ owed next t z', ¬ Step twoRecorded1 twoFailed {} .dispatch (.session 5 0 owed) next t z') ∧
    ¬ twoFailed.workerRetryDue key req 6 twoRetriedFleet ∧
    TimedFleet.Step twoFailed .daemon .tick twoTicked ∧
    TimedFleet.Step twoTicked .daemon (.retryWorker key req 6) twoRetried ∧
    twoRetried.fleet.engine.world.daemon.workerTickets 6 = some ⟨key, req, work, 6, 0⟩ ∧
    TimedFleet.Step twoRetried .daemon (.send 6) twoSent ∧
    TimedFleet.Step twoSent .daemon .tick twoLate ∧
    TimedFleet.Step twoLate .daemon (.timeout 6) twoFailed2 ∧
    failureSequenceAt twoRecorded1 twoRecorded2 6 = some 1 ∧
    twoFailed2.workerRunExhausted (0, req) ∧
    twoRecorded2.exhausting (0, req) = some (6, 1) ∧
    (∀ owed next t z', ¬ Step twoRecorded2 twoFailed2 {} .dispatch (.session 5 0 owed) next t z') ∧
    Step twoRecorded2 twoFailed2 {} .dispatch (.session 6 1 4) twoOwed (openOwed twoFailed2 key 4) {} ∧
    (∀ attempt seq owed next t z',
      ¬ Step twoOwed (openOwed twoFailed2 key 4) {} .dispatch (.session attempt seq owed) next t z') := by
  have exhausting : twoRecorded2.exhausting = put (fun _ => none) (0, req) (some (6, 1)) := rfl
  have tickets : twoTicked.fleet.engine.world.daemon.workerTickets =
      put (fun _ => none) 5 (some ⟨key, req, work, 5, 0⟩) := rfl
  have settled : ∀ other turn, twoTicked.fleet.engine.world.daemon.workerTickets other = some turn →
      turn.key = key → turn.request = req → twoTicked.fleet.engine.failures other ≠ none := by
    intro other turn found _ _
    by_cases same : other = 5
    · subst same
      exact fun h => absurd h (by decide)
    · rw [tickets] at found
      simp [put, same] at found
  have v7 : V7.Step twoTicked.fleet.engine .daemon (.retryWorker key req 6) twoRetriedFleet.engine :=
    .retryWorker _ key req 6 issue work rfl rfl (Or.inl rfl) (List.mem_cons_self ..) rfl rfl
      ⟨5, ⟨key, req, work, 5, 0⟩, rfl, rfl, rfl, rfl⟩ settled rfl
  have retryMove : Fleet.Step twoTicked.fleet .daemon (.engine (.retryWorker key req 6)) twoRetriedFleet :=
    .engine _ _ _ _ v7 trivial ⟨⟨0, rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inl rfl⟩⟩
  have due : twoTicked.workerRetryDue key req 6 twoRetriedFleet :=
    ⟨⟨⟨key, req, work, 6, 0⟩, rfl, rfl, rfl⟩, by unfold TimedFleet.State.workerRunExhausted; decide, by decide⟩
  have sendMove : Fleet.Step twoRetried.fleet .daemon (.engine (.engine (.sendStart 6))) twoSentFleet :=
    .engine _ _ _ _ (.engine _ _ _ _ (.sendStart _ 6 ⟨key, .worker, .pending⟩ issue rfl rfl rfl rfl) rfl)
      trivial ⟨0, rfl⟩
  refine ⟨.timeout _ _ ticket ⟨rfl, rfl, rfl⟩ (by decide), rfl, ?_, ?_, .tick _,
    .retryWorker _ _ _ _ _ retryMove due rfl rfl, rfl,
    .send _ 6 retryTicket _ ⟨rfl, rfl, rfl⟩ sendMove, .tick _,
    .timeout _ _ retryTicket ⟨rfl, rfl, rfl⟩ (by decide), rfl,
    by unfold TimedFleet.State.workerRunExhausted; decide, rfl, ?_,
    .session _ _ _ _ _ _ key (0, req) rfl rfl ⟨issue, rfl, rfl, Or.inl rfl⟩ rfl ⟨rfl, rfl⟩, ?_⟩
  · intro owed next t z' step
    cases step with
    | session _ _ _ _ run _ _ _ crossing _ =>
      have none : twoRecorded1.exhausting = fun _ => none := rfl
      rw [none] at crossing
      exact absurd crossing (by simp)
  · rintro ⟨_, _, late⟩
    revert late
    decide
  · intro owed next t z' step
    cases step with
    | session _ _ _ _ run _ _ _ crossing _ =>
      rw [exhausting] at crossing
      by_cases same : run = (0, req)
      · subst same
        simp [put] at crossing
      · simp [put, same] at crossing
  · intro attempt seq owed next t z' step
    cases step with
    | session _ _ _ _ run _ unconsumed _ crossing _ =>
      have ex : twoOwed.exhausting = put (fun _ => none) (0, req) (some (6, 1)) := rfl
      rw [ex] at crossing
      by_cases same : run = (0, req)
      · subst same
        simp [put] at crossing
        obtain ⟨rfl, rfl⟩ := crossing
        exact absurd unconsumed (by decide)
      · simp [put, same] at crossing

#print axioms exactWorkerFailureAndDuty
#print axioms budgetTwoWorkerRun

end Controls

end Engine.V7.NativeDuties
