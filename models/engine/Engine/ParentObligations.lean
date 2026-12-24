import Engine.Authority
import Engine.StartRecovery

namespace Engine.V7

open Engine.V6

/-- Repeated failure of a child architect is the only cause of a parent
obligation (R62). -/
inductive ParentCause where
  | childArchitectFailed
  deriving DecidableEq, Repr

structure ParentDutyKey where
  parent : EscalationKey
  child : EscalationKey
  cause : ParentCause
  linkGeneration : Nat := 0
  deriving DecidableEq, Repr

/-- R62: the parent architect can stop the child or let its retries continue. -/
inductive ParentDecision where
  | stopChild | letRetry
  deriving DecidableEq, Repr

/-- An obligation keeps its owed time and has no deadline. -/
structure ParentDuty where
  owedSince : Nat
  deriving DecidableEq, Repr

structure Retry where
  consecutive : Nat := 0
  nextAt : Nat := 0
  deriving DecidableEq, Repr

def Retry.failed (r : Retry) (now cap : Nat) : Retry :=
  ⟨r.consecutive + 1, now + min cap (r.consecutive + 1)⟩

inductive FailureCause where
  | runtimeRefused | firstTurnTimedOut | endedWithoutAct
  | queueExpired | processLost
  deriving DecidableEq, Repr

/-- R50: Dispatch's durable record of one failed attempt, on its issue: the
run it belonged to, the attempt's role, the cause the daemon reported and, for
a worker, the request of its run. A replacement of the same run reads these
records by its key; the record opens no duty. -/
structure FailureRecord where
  key : EscalationKey
  role : Role
  cause : FailureCause
  request : Option V3.RequestKey
  deriving DecidableEq, Repr

structure ParentChoice where
  actor : Nat
  authority : SessionId
  mode : Nat
  choice : ParentDecision
  deriving DecidableEq, Repr

inductive ParentCancellation where
  | childMoved | staleRun
  deriving DecidableEq, Repr

structure State where
  world : World
  pending : Table ParentDutyKey ParentDuty := fun _ => none
  owed : Table ParentDutyKey ParentDuty := fun _ => none
  decisions : Table ParentDutyKey ParentDecision := fun _ => none
  retries : Table EscalationKey Retry := fun _ => none
  /-- R49: each worker run (its work request) counts failed attempts with the
  architect's capped backoff. -/
  workerRetries : Table (IssueId × V3.RequestKey) Retry := fun _ => none
  failures : Table SessionId FailureCause := fun _ => none
  /-- R50: Dispatch's record of each failed attempt (`FailureRecord`). -/
  failureRecords : Table SessionId FailureRecord := fun _ => none
  refused : Table ParentDutyKey Unit := fun _ => none
  parentChoices : Table ParentDutyKey ParentChoice := fun _ => none
  cancelledChoices : Table ParentDutyKey ParentCancellation := fun _ => none
  /-- R69, R70: a parent disposition that a mode switch fenced before it took
  effect, recorded as transferred: the obligation stays owed for the current
  decider. -/
  fencedChoices : Table ParentDutyKey ParentChoice := fun _ => none
  parentEffects : Table ParentDutyKey ParentDecision := fun _ => none
  capacity : Nat := 1

inductive Action where
  | engine (event : Event)
  | enqueue (key : ParentDutyKey)
  | commit (key : ParentDutyKey)
  | decide (key : ParentDutyKey)
  | failedAttempt (id : SessionId)
  | retryArchitect (key : EscalationKey) (id : SessionId)
  | workerIntent (key : EscalationKey) (id : SessionId)
  | retryWorker (key : EscalationKey) (request : V3.RequestKey) (id : SessionId)
  | recordFailure (id : SessionId)
  | reserveV7 (issue : IssueId)
  | refuseStaleDuty (key : ParentDutyKey)
  | commitParentChoice (key : ParentDutyKey)
  | cancelParentChoice (key : ParentDutyKey)
  | fenceParentChoice (key : ParentDutyKey)
  | commitParentEffect (key : ParentDutyKey) (choice : ParentDecision)
  deriving DecidableEq, Repr

def Action.worldEvent : Action → Event
  | .engine event => event
  | .failedAttempt id => .attemptEnded id
  | .retryArchitect key id | .workerIntent key id | .retryWorker key _ id => .intent key.issue id
  | .reserveV7 i => .reserve i
  | .commitParentEffect key .stopChild => .stopByParent key.child.issue
  | _ => .reboot

def Action.worldOwner (action : Action) (owner : Part) : Part :=
  match action with | .engine _ | .commitParentEffect _ .stopChild => owner | _ => .daemon

def ParentDutyKey.current (key : ParentDutyKey) (s : World) : Prop :=
  s.dispatch.parents key.child.issue = some key.parent.issue ∧
    ∃ parent child,
      s.dispatch.issues key.parent.issue = some parent ∧
      s.dispatch.issues key.child.issue = some child ∧
      parent.key key.parent.issue = key.parent ∧ child.key key.child.issue = key.child ∧ parent.active ∧
      key.linkGeneration = s.dispatch.parentLinkGeneration key.child.issue

def ParentCancellation.matches (reason : ParentCancellation) (key : ParentDutyKey) (s : World) : Prop :=
  match reason with
  | .childMoved => s.dispatch.parents key.child.issue ≠ some key.parent.issue ∨
      key.linkGeneration ≠ s.dispatch.parentLinkGeneration key.child.issue
  | .staleRun => key.current s → False

/-- The old key becomes stale even when the same parent is again named. -/
theorem ParentDutyKey.notCurrentOfDifferentLinkGeneration {key : ParentDutyKey} {s : World}
    (changed : key.linkGeneration ≠ s.dispatch.parentLinkGeneration key.child.issue) :
    ¬ key.current s := by
  rintro ⟨_, _, _, _, _, _, _, _, generation⟩
  exact changed generation

theorem ParentDutyKey.differentLinkGeneration {a b : ParentDutyKey}
    (changed : a.linkGeneration ≠ b.linkGeneration) : a ≠ b :=
  fun same => changed (congrArg ParentDutyKey.linkGeneration same)

/-- A cancelled incarnation cannot acquire a newly current parent link by
returning to its previous parent. -/
theorem ParentDutyKey.historicalAfterReturn (key : ParentDutyKey) (before : Dispatch) (away : IssueId)
    (outward returned : Issue)
    (linked : before.parents key.child.issue = some key.parent.issue)
    (generation : key.linkGeneration = before.parentLinkGeneration key.child.issue)
    (different : away ≠ key.parent.issue) :
    let detached := before.reparentIssue key.child.issue away outward
    let back := detached.reparentIssue key.child.issue key.parent.issue returned
    key.linkGeneration ≠ back.parentLinkGeneration key.child.issue := by
  dsimp only
  let child := key.child.issue
  let detached := before.reparentIssue child away outward
  have leaving : before.parents child ≠ some away := by
    intro h
    exact different (Option.some.inj (h.symm.trans linked))
  have returning : detached.parents child ≠ some key.parent.issue := by
    simpa [detached, Dispatch.reparentIssue, put] using different
  change key.linkGeneration ≠ (detached.reparentIssue child key.parent.issue returned).parentLinkGeneration child
  rw [Dispatch.changedParentLinkAdvances _ _ _ _ returning]
  change key.linkGeneration ≠ (before.reparentIssue child away outward).parentLinkGeneration child + 1
  rw [Dispatch.changedParentLinkAdvances _ _ _ _ leaving, generation]
  change before.parentLinkGeneration child ≠ before.parentLinkGeneration child + 1 + 1
  omega

#print axioms ParentDutyKey.notCurrentOfDifferentLinkGeneration
#print axioms ParentDutyKey.differentLinkGeneration
#print axioms ParentDutyKey.historicalAfterReturn

def Event.currentV7 : Event → Bool
  | .replacementFailed _ | .sampleDeadlock _ | .intent .. | .reserve _ => false
  | _ => true

-- This layer keeps the v6 slot/status primitives but does not expose the old
-- controller notice or exhaustion effects. A parent duty has a daemon outbox,
-- a Dispatch receipt, and a decision authored by the parent's architect.
inductive Step : State → Part → Action → State → Prop where
  | engine (s : State) (p : Part) (e : Event) (after : World)
      (move : Move s.world p e after) (current : Event.currentV7 e = true) :
      Step s p (.engine e) { s with world := after }
  | reserve (s : State) (i : IssueId) (x : Issue) (ranked : Nat)
      (found : s.world.dispatch.issues i = some x) (todo : x.row.status = .todo)
      (managed : x.row.managed = true) (unheld : i ∉ s.world.daemon.slots)
      (free : s.world.daemon.slots.length < s.capacity)
      (rank : ranked = (s.world.dispatch.rank i).getD i)
      (first : ∀ j y, s.world.dispatch.issues j = some y → y.row.status = .todo →
        y.row.managed = true → j ∉ s.world.daemon.slots → ranked ≤ (s.world.dispatch.rank j).getD j) :
      Step s .daemon (.reserveV7 i) { s with world := { s.world with daemon :=
        { s.world.daemon with slots := i :: s.world.daemon.slots } } }
  | reportRepeatedFailure (s : State) (key : ParentDutyKey) (now limit : Nat) (r : Retry)
      (cause : key.cause = .childArchitectFailed) (current : key.current s.world)
      (recorded : s.retries key.child = some r) (failed : limit ≤ r.consecutive)
      (new : s.pending key = none) :
      Step s .daemon (.enqueue key) { s with pending := put s.pending key (some ⟨now⟩) }
  | commitDuty (s : State) (key : ParentDutyKey) (duty : ParentDuty)
      (sent : s.pending key = some duty) (current : key.current s.world) (fresh : s.owed key = none)
      (unanswered : s.refused key = none) :
      Step s .dispatch (.commit key) { s with owed := put s.owed key (some duty) }
  | refuseStaleDuty (s : State) (key : ParentDutyKey) (duty : ParentDuty)
      (sent : s.pending key = some duty) (stale : ¬ key.current s.world) (fresh : s.owed key = none)
      (unanswered : s.refused key = none) :
      Step s .dispatch (.refuseStaleDuty key) { s with refused := put s.refused key (some ()) }
  | parentDecides (s : State) (key : ParentDutyKey) (duty : ParentDuty)
      (parent : Issue) (choice : ParentChoice)
      (recorded : s.owed key = some duty) (current : key.current s.world)
      (found : s.world.dispatch.issues key.parent.issue = some parent)
      (custody : choice.actor = parent.custody.architect) (mode : choice.mode = parent.modeEpoch)
      (session : s.world.currentArchitect key.parent choice.authority)
      (fresh : s.parentChoices key = none ∨ s.parentChoices key = s.fencedChoices key) :
      Step s .agent (.decide key) { s with parentChoices := put s.parentChoices key (some choice) }
  | commitParentChoice (s : State) (key : ParentDutyKey) (choice : ParentChoice) (parent : Issue)
      (sent : s.parentChoices key = some choice) (current : key.current s.world)
      (found : s.world.dispatch.issues key.parent.issue = some parent)
      (custody : choice.actor = parent.custody.architect) (mode : choice.mode = parent.modeEpoch)
      (session : s.world.currentArchitect key.parent choice.authority)
      (fresh : s.decisions key = none) (notCancelled : s.cancelledChoices key = none) :
      Step s .dispatch (.commitParentChoice key) { s with decisions := put s.decisions key (some choice.choice) }
  | cancelParentChoice (s : State) (key : ParentDutyKey)
      (reason : ParentCancellation) (received : (s.owed key).isSome)
      (stale : ¬ key.current s.world) (because : reason.matches key s.world)
      (notApplied : s.parentEffects key = none) (notCancelled : s.cancelledChoices key = none) :
      Step s .dispatch (.cancelParentChoice key) { s with
        cancelledChoices := put s.cancelledChoices key (some reason) }
  -- R69, R70: a parent disposition carries the mode epoch that created it.
  -- After the parent's mode switch it can no longer take effect; Dispatch
  -- records it as fenced, and the obligation, still owed and current, goes
  -- to the current decider, which can author a new disposition.
  | fenceParentChoice (s : State) (key : ParentDutyKey) (choice : ParentChoice) (parent : Issue)
      (authored : s.parentChoices key = some choice) (current : key.current s.world)
      (foundParent : s.world.dispatch.issues key.parent.issue = some parent)
      (moved : choice.mode ≠ parent.modeEpoch) (unfenced : s.fencedChoices key ≠ some choice)
      (unapplied : s.parentEffects key = none) (notCancelled : s.cancelledChoices key = none) :
      Step s .dispatch (.fenceParentChoice key) { s with
        decisions := put s.decisions key none
        fencedChoices := put s.fencedChoices key (some choice) }
  -- R62: the disposition takes effect at its own commit, which rechecks the
  -- premise and, as for every queued workflow action (R69), the mode epoch
  -- that created it. `stopChild` is the managing parent architect's stop of
  -- the child's current run (R35, R36): the ordinary stop write, which raises
  -- the child's run epoch and stops its open descendants in the same commit.
  | commitParentStop (s : State) (key : ParentDutyKey) (choice : ParentChoice) (parent child : Issue)
      (authored : s.parentChoices key = some choice) (chosen : choice.choice = .stopChild)
      (decided : s.decisions key = some .stopChild) (current : key.current s.world)
      (foundParent : s.world.dispatch.issues key.parent.issue = some parent)
      (custody : choice.actor = parent.custody.architect) (mode : choice.mode = parent.modeEpoch)
      (foundChild : s.world.dispatch.issues key.child.issue = some child) (active : child.active)
      (unapplied : s.parentEffects key = none) (notCancelled : s.cancelledChoices key = none) :
      Step s .dispatch (.commitParentEffect key .stopChild) { s with
        world := s.world.stopFamily key.child child (.managingArchitect choice.actor)
        parentEffects := put s.parentEffects key (some .stopChild) }
  -- `letRetry` commits the continuation: the child's run and its retry record
  -- stay as they are, and its architect's retries go on with R49's capped backoff.
  | commitParentRetry (s : State) (key : ParentDutyKey) (choice : ParentChoice) (parent : Issue)
      (authored : s.parentChoices key = some choice) (chosen : choice.choice = .letRetry)
      (decided : s.decisions key = some .letRetry) (current : key.current s.world)
      (foundParent : s.world.dispatch.issues key.parent.issue = some parent)
      (custody : choice.actor = parent.custody.architect) (mode : choice.mode = parent.modeEpoch)
      (unapplied : s.parentEffects key = none) (notCancelled : s.cancelledChoices key = none) :
      Step s .dispatch (.commitParentEffect key .letRetry) { s with
        parentEffects := put s.parentEffects key (some .letRetry) }
  | failAttempt (s : State) (id : SessionId) (a : Attempt) (now cap : Nat) (why : FailureCause)
      (found : s.world.daemon.attempts id = some a) (live : a.phase ≠ .ended) :
      Step s .daemon (.failedAttempt id) { s with
        world := { s.world with daemon := { s.world.daemon with
          attempts := put s.world.daemon.attempts id (some { a with phase := .ended }) } }
        retries := if a.role = .architect then
          put s.retries a.key (some (((s.retries a.key).getD {}).failed now cap)) else s.retries
        workerRetries := match a.role, s.world.daemon.workerTickets id with
          | .worker, some turn => put s.workerRetries (turn.key.issue, turn.request)
              (some (((s.workerRetries (turn.key.issue, turn.request)).getD {}).failed now cap))
          | _, _ => s.workerRetries
        failures := put s.failures id (some why) }
  -- R50: "A failed or unproductive exit is recorded in Dispatch." Dispatch
  -- commits the daemon's exact runtime evidence for one failed attempt, once.
  -- No launch availability is needed, and no duty is opened.
  | recordFailure (s : State) (id : SessionId) (a : Attempt) (why : FailureCause)
      (found : s.world.daemon.attempts id = some a) (failed : s.failures id = some why)
      (fresh : s.failureRecords id = none) :
      Step s .dispatch (.recordFailure id) { s with
        failureRecords := put s.failureRecords id
          (some ⟨a.key, a.role, why, (s.world.daemon.workerTickets id).map (·.request)⟩) }
  | retryArchitect (s : State) (key : EscalationKey) (id : SessionId) (x : Issue) (now : Nat)
      (found : s.world.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
      (active : x.active) (held : key.issue ∈ s.world.daemon.slots)
      (available : s.world.daemon.attempts id = none) (noWait : ¬ s.world.openPersonWait key)
      (due : ((s.retries key).getD {}).nextAt ≤ now) :
      Step s .daemon (.retryArchitect key id) { s with world := { s.world with daemon := { s.world.daemon with
        attempts := put s.world.daemon.attempts id (some ⟨key, .architect, .pending⟩) } } }
  | workerIntent (s : State) (key : EscalationKey) (id : SessionId) (x : Issue)
      (request : V3.RequestKey) (work : V3.WorkRequest)
      (found : s.world.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
      (active : x.active) (held : key.issue ∈ s.world.daemon.slots)
      (committed : s.world.dispatch.work key.issue request = some work)
      (runEpoch : request.runEpoch = key.epoch) (attemptId : work.worker = id)
      (available : s.world.daemon.attempts id = none) :
      Step s .daemon (.workerIntent key id) { s with world := { s.world with daemon := { s.world.daemon with
        attempts := put s.world.daemon.attempts id (some ⟨key, .worker, .pending⟩)
        workerTickets := put s.world.daemon.workerTickets id (some ⟨key, request, work, id, x.modeEpoch⟩) } } }
  -- R49: a failed worker run retries in a fresh attempt for the same request.
  -- Every earlier attempt of the run has a recorded failure, so none is live.
  | retryWorker (s : State) (key : EscalationKey) (request : V3.RequestKey) (id : SessionId) (x : Issue)
      (work : V3.WorkRequest)
      (found : s.world.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
      (active : x.active) (held : key.issue ∈ s.world.daemon.slots)
      (committed : s.world.dispatch.work key.issue request = some work)
      (runEpoch : request.runEpoch = key.epoch)
      (retryOf : s.world.daemon.workerRetryOf key request)
      (settled : ∀ other turn, s.world.daemon.workerTickets other = some turn → turn.key = key →
        turn.request = request → s.failures other ≠ none)
      (available : s.world.daemon.attempts id = none) :
      Step s .daemon (.retryWorker key request id) { s with world := { s.world with daemon := { s.world.daemon with
        attempts := put s.world.daemon.attempts id (some ⟨key, .worker, .pending⟩)
        workerTickets := put s.world.daemon.workerTickets id (some ⟨key, request, work, id, x.modeEpoch⟩) } } }

/-- R49: a retry's ticket records exactly the request its event names, so one
request's retry cannot serve another on the same run key. -/
theorem Step.retryWorkerTicket {s t : State} {key : EscalationKey} {request : V3.RequestKey} {id : SessionId}
    (step : Step s .daemon (.retryWorker key request id) t) :
    ∃ work mode, s.world.dispatch.work key.issue request = some work ∧
      s.world.daemon.attempts id = none ∧
      t.world.daemon.workerTickets id = some ⟨key, request, work, id, mode⟩ ∧
      t.world.daemon.attempts id = some ⟨key, .worker, .pending⟩ := by
  cases step with
  | retryWorker _ _ _ x work _ _ _ _ committed _ _ _ available =>
    exact ⟨work, x.modeEpoch, committed, available, by simp [put], by simp [put]⟩

#print axioms Step.retryWorkerTicket

theorem Step.workerIntentStampsTurn {s t : State} {key : EscalationKey} {id : SessionId}
    (step : Step s .daemon (.workerIntent key id) t) :
    ∃ x req work, s.world.dispatch.issues key.issue = some x ∧
      s.world.dispatch.work key.issue req = some work ∧ req.runEpoch = key.epoch ∧
      work.worker = id ∧ t.world.daemon.workerTickets id = some ⟨key, req, work, id, x.modeEpoch⟩ := by
  cases step
  exact ⟨_, _, _, by assumption, by assumption, by assumption, by assumption, by simp [put]⟩

#print axioms Step.workerIntentStampsTurn

/-- R50: Dispatch's record is exactly the daemon's evidence for that attempt,
written once: its run, role, cause and the request of a worker's run. -/
theorem Step.recordFailureExact {s t : State} {p : Part} {id : SessionId}
    (step : Step s p (.recordFailure id) t) :
    p = .dispatch ∧ s.failureRecords id = none ∧ ∃ a why, s.world.daemon.attempts id = some a ∧
      s.failures id = some why ∧
      t.failureRecords id = some ⟨a.key, a.role, why, (s.world.daemon.workerTickets id).map (·.request)⟩ := by
  cases step with
  | recordFailure _ a why found failed fresh =>
    exact ⟨rfl, fresh, a, why, found, failed, by simp [put]⟩

/-- R50: recording a failure opens no duty. It changes no world fact (so no
Dispatch obligation), no pending or owed parent duty, no decision and no retry
record; only the failure record is written. -/
theorem Step.recordFailureOpensNoDuty {s t : State} {p : Part} {id : SessionId}
    (step : Step s p (.recordFailure id) t) :
    t.world = s.world ∧ t.pending = s.pending ∧ t.owed = s.owed ∧ t.decisions = s.decisions ∧
      t.retries = s.retries ∧ t.workerRetries = s.workerRetries ∧ t.failures = s.failures := by
  cases step
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

#print axioms Step.recordFailureExact
#print axioms Step.recordFailureOpensNoDuty

theorem backoffIsCapped (r : Retry) (now cap : Nat) :
    (r.failed now cap).nextAt ≤ now + cap := by
  change now + min cap (r.consecutive + 1) ≤ now + cap
  exact Nat.add_le_add_left (Nat.min_le_left cap (r.consecutive + 1)) now
private theorem allowedCoreDoesNotNotify {s t : World} {p : Part} {e : Event}
    (move : Move s p e t) (allowed : Event.currentV7 e = true) :
    t.daemon.exhausted = s.daemon.exhausted ∧ t.daemon.deadlock = s.daemon.deadlock := by
  cases move <;> first | exact ⟨rfl, rfl⟩ | contradiction


/-- A root failure records a retry and does not send an outage or recovery notice. -/
theorem noControllerObligation {s t : State} {p : Part} {e : Action} (step : Step s p e t) :
    t.world.daemon.exhausted = s.world.daemon.exhausted ∧
    t.world.daemon.deadlock = s.world.daemon.deadlock := by
  cases step <;> try exact ⟨rfl, rfl⟩
  exact allowedCoreDoesNotNotify (by assumption) (by assumption)

private theorem worldIntentAtKey (s : World) (key : EscalationKey) (id : SessionId) (x : Issue) (role : Role)
    (found : s.dispatch.issues key.issue = some x) (current : key = x.key key.issue)
    (active : x.active) (held : key.issue ∈ s.daemon.slots) (fresh : s.daemon.attempts id = none) :
    Move s .daemon (.intent key.issue id) { s with daemon := { s.daemon with
      attempts := put s.daemon.attempts id (some ⟨key, role, .pending⟩) } } := by
  have move := Move.intent s key.issue x id role found active held fresh
  rw [← current] at move
  exact move

theorem projectsWorldStep {s t : State} {p : Part} {e : Action} (step : Step s p e t) :
    Move s.world (e.worldOwner p) e.worldEvent t.world := by
  cases step
  case commitParentStop key choice parent child _ _ _ current foundParent custody _ foundChild active _ _ =>
    obtain ⟨linked, _, child', _, found', _, run, _, _⟩ := current
    have same : child' = child := Option.some.inj (found'.symm.trans foundChild)
    subst same
    exact .stopByParent _ key.child.issue key.parent.issue child' parent choice.actor key.child
      foundChild run.symm linked foundParent custody active
  all_goals first
  | assumption
  | exact .reboot _
  | exact .endAttempt _ _ _ (by assumption) (by assumption)
  | exact .reserve _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
  | exact worldIntentAtKey _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  | exact .intentWorker _ _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (Or.inl (by assumption)) (by assumption)
  | exact .intentWorker _ _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (Or.inr (by assumption)) (by assumption)

theorem v7PreservesOtherOwners {s t : State} {p : Part} {e : Action} (step : Step s p e t) :
    (∀ f : Fact, p ≠ f.owner → t.world.read f = s.world.read f) ∧
    (p ≠ .daemon → t.pending = s.pending ∧ t.retries = s.retries ∧
      t.failures = s.failures) ∧
    (p ≠ .dispatch → t.owed = s.owed ∧ t.refused = s.refused ∧
      t.decisions = s.decisions ∧ t.cancelledChoices = s.cancelledChoices ∧ t.parentEffects = s.parentEffects ∧
      t.fencedChoices = s.fencedChoices) ∧
    (p ≠ .agent → t.parentChoices = s.parentChoices) := by
  cases step <;> refine ⟨?_, ?_, ?_, ?_⟩
  all_goals first
  | intro f other; exact everyWriteUsesFactOwner (by assumption) f other
  | intro f other; cases f <;> first | rfl | exact (other rfl).elim
  | intro other; exact (other rfl).elim
  | intro; exact ⟨rfl, rfl, rfl⟩
  | intro; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  | intro; exact ⟨rfl, rfl⟩
  | intro; rfl

/-- Currency is checked on the source of each committing transition. -/
def ParentCommitCurrent (s : State) (action : Action) (t : State) : Prop :=
  match action with
  | .commit key | .commitParentChoice key | .commitParentEffect key _ | .fenceParentChoice key =>
      key.current s.world
  | .cancelParentChoice key => ¬ key.current s.world ∧
      ∃ reason, t.cancelledChoices key = some reason ∧ reason.matches key s.world
  | _ => True

theorem parentCommitsUseCurrentPremise {s t : State} {owner : Part} {action : Action}
    (step : Step s owner action t) : ParentCommitCurrent s action t := by
  cases step <;> simp only [ParentCommitCurrent] <;> try assumption
  case cancelParentChoice key reason _ stale evidence _ _ =>
    exact ⟨stale, reason, by simp [put], evidence⟩

/-- R62, R69: a committed `stopChild` stops the child's current run in the
same commit, as the managing parent architect's stop, and only while the
choice's mode epoch is the parent's. -/
theorem Step.parentStopStopsChild {s t : State} {key : ParentDutyKey}
    (step : Step s .dispatch (.commitParentEffect key .stopChild) t) :
    ∃ choice parent child, s.parentChoices key = some choice ∧
      s.world.dispatch.issues key.parent.issue = some parent ∧ choice.mode = parent.modeEpoch ∧
      choice.actor = parent.custody.architect ∧
      s.world.dispatch.issues key.child.issue = some child ∧ child.active ∧
      t.world.dispatch.issues key.child.issue =
        some (child.withStop key.child (.managingArchitect choice.actor)) ∧
      t.parentEffects key = some .stopChild := by
  cases step
  exact ⟨_, _, _, by assumption, by assumption, by assumption, by assumption, by assumption, by assumption,
    by simp [World.stopFamily, put], by simp [put]⟩

/-- R62, R69: a committed `letRetry` leaves the child's run and its retry
record as they were, so the child's architect keeps its capped-backoff
retries; it commits only while the choice's mode epoch is the parent's. -/
theorem Step.parentRetryContinues {s t : State} {key : ParentDutyKey}
    (step : Step s .dispatch (.commitParentEffect key .letRetry) t) :
    (∃ choice parent, s.parentChoices key = some choice ∧
      s.world.dispatch.issues key.parent.issue = some parent ∧ choice.mode = parent.modeEpoch) ∧
    t.world = s.world ∧ t.retries = s.retries ∧ t.parentEffects key = some .letRetry := by
  cases step
  exact ⟨⟨_, _, by assumption, by assumption, by assumption⟩, rfl, rfl, by simp [put]⟩

/-- R69, R70: a parent disposition fenced by the parent's mode switch is
recorded as fenced, its decision no longer counts, and the obligation stays
owed and current with no effect, so the current decider can author a new
disposition. -/
theorem Step.parentFenceTransfers {s t : State} {key : ParentDutyKey}
    (step : Step s .dispatch (.fenceParentChoice key) t) :
    ∃ choice parent, s.parentChoices key = some choice ∧
      s.world.dispatch.issues key.parent.issue = some parent ∧ choice.mode ≠ parent.modeEpoch ∧
      key.current s.world ∧ t.world = s.world ∧ t.owed = s.owed ∧ t.decisions key = none ∧
      t.parentEffects key = none ∧ t.fencedChoices key = t.parentChoices key := by
  cases step
  exact ⟨_, _, by assumption, by assumption, by assumption, by assumption, rfl, rfl, by simp [put],
    by assumption, by simp [put, *]⟩

#print axioms Step.parentStopStopsChild
#print axioms Step.parentRetryContinues
#print axioms Step.parentFenceTransfers

structure Run where
  state : Nat → State
  owner : Nat → Part
  action : Nat → Action
  valid : ∀ n, Step (state n) (owner n) (action n) (state (n + 1))

def Run.worldRun (run : Run) : FleetRun where
  state n := (run.state n).world
  owner n := (run.action n).worldOwner (run.owner n)
  event n := (run.action n).worldEvent
  valid n := projectsWorldStep (run.valid n)

def Run.weakFair (run : Run) (handles : Action → Prop) : Prop :=
  ∀ n, (∀ m ≥ n, ∃ p e after, Step (run.state m) p e after ∧ handles e) →
    ∃ m ≥ n, handles (run.action m)

def ParentDutyKey.answer (key : ParentDutyKey) : Action → Prop
  | .commit k | .refuseStaleDuty k => k = key
  | _ => False

def State.parentRequestAnswered (s : State) (key : ParentDutyKey) (duty : ParentDuty) : Prop :=
  s.owed key = some duty ∨ s.refused key = some ()

private theorem putFreshPreserves {K V : Type} [DecidableEq K] {tab : Table K V}
    {i j : K} {v w : V} (present : tab i = some v) (fresh : tab j = none) :
    put tab j (some w) i = some v := by
  by_cases eq : i = j
  · subst j
    rw [fresh] at present
    cases present
  · simpa [put, eq] using present

private theorem pendingParentPersists {s t : State} {p : Part} {e : Action}
    (step : Step s p e t) {key : ParentDutyKey} {duty : ParentDuty} (pending : s.pending key = some duty) :
    t.pending key = some duty := by
  cases step <;> first | exact pending | exact putFreshPreserves pending (by assumption)

private theorem parentAnswerEnabled (s : State) (key : ParentDutyKey) (duty : ParentDuty)
    (pending : s.pending key = some duty) (unanswered : ¬ s.parentRequestAnswered key duty)
    (consistent : s.owed key = none ∨ s.owed key = some duty) :
    ∃ p e t, Step s p e t ∧ key.answer e := by
  have fresh : s.owed key = none := consistent.resolve_right (fun h => unanswered (Or.inl h))
  have noRefusal : s.refused key = none := by
    cases yes : s.refused key with
    | none => rfl
    | some value =>
      cases value
      exact (unanswered (Or.inr yes)).elim
  by_cases current : key.current s.world
  · exact ⟨_, _, _, .commitDuty s key duty pending current fresh noRefusal, rfl⟩
  · exact ⟨_, _, _, .refuseStaleDuty s key duty pending current fresh noRefusal, rfl⟩

private theorem answerWritesDisposition {s t : State} {p : Part} {e : Action} {key : ParentDutyKey}
    {duty : ParentDuty} (step : Step s p e t) (pending : s.pending key = some duty)
    (answer : key.answer e) : t.parentRequestAnswered key duty := by
  cases step <;> try simp [ParentDutyKey.answer] at answer
  case commitDuty k recorded resulting current fresh unanswered =>
    subst k
    have eq := Option.some.inj (resulting.symm.trans pending)
    subst recorded
    exact Or.inl (by simp [put])
  case refuseStaleDuty k recorded resulting current fresh unanswered =>
    subst k
    exact Or.inr (by simp [put])

private theorem owedParentConsistent {s t : State} {p : Part} {e : Action} {key : ParentDutyKey}
    {duty : ParentDuty} (step : Step s p e t) (pending : s.pending key = some duty)
    (consistent : s.owed key = none ∨ s.owed key = some duty) :
    t.owed key = none ∨ t.owed key = some duty := by
  cases step <;> try exact consistent
  case commitDuty k recorded sent _ _ _ =>
    by_cases same : key = k
    · subst k
      have eq := Option.some.inj (sent.symm.trans pending)
      subst recorded
      exact Or.inr (by simp [put])
    · simpa [put, same] using consistent

theorem Step.parentOwedSticks {s t : State} {p : Part} {e : Action} {key : ParentDutyKey}
    {duty : ParentDuty} (step : Step s p e t) (held : s.owed key = some duty) :
    t.owed key = some duty := by
  cases step <;> try exact held
  case commitDuty k _ _ _ fresh _ =>
    by_cases same : key = k
    · subst k
      rw [fresh] at held
      cases held
    · simpa [put, same] using held

/-- An answered stale envelope never acquires an owed row. -/
theorem Step.refusedParentNeverOwed {s t : State} {p : Part} {e : Action}
    {key : ParentDutyKey} (step : Step s p e t) (refused : s.refused key = some ())
    (fresh : s.owed key = none) : t.owed key = none := by
  cases step <;> try exact fresh
  case commitDuty k _ _ _ _ unanswered =>
    by_cases same : key = k
    · subst k
      rw [refused] at unanswered
      cases unanswered
    · simpa [put, same] using fresh

#print axioms Step.parentOwedSticks
#print axioms Step.refusedParentNeverOwed

/-- A parent notice is a durable daemon request. Until it is answered, the
    receiver can always commit the current obligation or refuse the stale key.
    Dispatch availability schedules that answer; it does not assume a reply. -/
theorem r9A_parentDutyReceivesDisposition (run : Run) (n : Nat) (key : ParentDutyKey)
    (duty : ParentDuty) (pending : (run.state n).pending key = some duty)
    (notCommitted : (run.state n).owed key = none) (dispatchAvailable : run.weakFair key.answer) :
    ∃ m ≥ n, (run.state m).parentRequestAnswered key duty := by
  apply Classical.byContradiction
  intro never
  have stays (k : Nat) : (run.state (n + k)).pending key = some duty ∧
      ((run.state (n + k)).owed key = none ∨ (run.state (n + k)).owed key = some duty) := by
    induction k with
    | zero => exact ⟨pending, Or.inl notCommitted⟩
    | succ k ih => exact ⟨pendingParentPersists (run.valid (n + k)) ih.1,
        owedParentConsistent (run.valid (n + k)) ih.1 ih.2⟩
  obtain ⟨m, later, answered⟩ := dispatchAvailable n (fun m later => by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact parentAnswerEnabled _ key duty (stays k).1 (fun h => never ⟨n + k, by omega, h⟩) (stays k).2)
  have pendingAtM : (run.state m).pending key = some duty := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact (stays k).1
  exact never ⟨m + 1, by omega, answerWritesDisposition (run.valid m) pendingAtM answered⟩

def State.liveArchitect (s : State) (key : EscalationKey) : Prop :=
  ∃ id, s.world.daemon.attempts id = some ⟨key, .architect, .running⟩

def State.wantedArchitect (s : State) (key : EscalationKey) : Prop :=
  ∃ x, s.world.dispatch.issues key.issue = some x ∧ x.key key.issue = key ∧
    x.active ∧ ¬ s.world.openPersonWait key

/-- Operational reading of runtime availability for successful delivery.
    Recorded failure or retirement is sufficient for the separate attempt
    theorem; delivery to a live architect needs an actual running receipt. -/
def RuntimeEventuallyStartsFresh (run : Run) : Prop :=
  ∀ key n, (∀ m ≥ n, (run.state m).wantedArchitect key) →
    ∃ m ≥ n, (run.state m).liveArchitect key

theorem committedParentPersists {s t : State} {p : Part} {e : Action}
    (step : Step s p e t) {key : ParentDutyKey} {duty : ParentDuty} (owed : s.owed key = some duty) :
    t.owed key = some duty := by
  cases step <;> first | exact owed | exact putFreshPreserves owed (by assumption)

theorem r9A_deliverToLiveArchitect (run : Run) (n : Nat) (key : ParentDutyKey) (duty : ParentDuty)
    (owed : (run.state n).owed key = some duty)
    (wanted : ∀ m ≥ n, (run.state m).wantedArchitect key.parent)
    (runtimeAvailable : RuntimeEventuallyStartsFresh run) :
    ∃ m ≥ n, (run.state m).liveArchitect key.parent ∧ (run.state m).owed key = some duty := by
  obtain ⟨m, later, connected⟩ := runtimeAvailable key.parent n wanted
  refine ⟨m, later, connected, ?_⟩
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later connected
  induction k with
  | zero => exact owed
  | succ k ih => exact committedParentPersists (run.valid (n + k)) ih

end Engine.V7
