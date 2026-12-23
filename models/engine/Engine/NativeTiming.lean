import Engine.TimedFleet
import Engine.TimingConfig

namespace Engine.V7.NativeTiming

open Engine.V6 TimedFleet

structure RetentionRecord where
  architect : SessionId
  worker : SessionId
  deadline : Nat
  reason : String
  deriving DecidableEq

/-- Retirement uses the epoch of this Dispatch receipt, even if the issue
    resumed again before the feed reached the daemon. -/
def retires (stop : StopReceipt) (attempt : Attempt) : Prop :=
  attempt.key.issue = stop.stopped.issue ∧ attempt.key.epoch < stop.newEpoch

instance (stop : StopReceipt) (attempt : Attempt) : Decidable (retires stop attempt) :=
  inferInstanceAs (Decidable (attempt.key.issue = stop.stopped.issue ∧ attempt.key.epoch < stop.newEpoch))

def mapDaemon (s : TimedFleet.State) (update : Daemon → Daemon) : TimedFleet.State :=
  { s with
    fleet := { s.fleet with
      engine := { s.fleet.engine with
        world := { s.fleet.engine.world with daemon := update s.fleet.engine.world.daemon } } } }

/-- Unlike a stop-feed handler, this path reads the durable issue row when
the daemon reconciles a particular older attempt. -/
def retireOlder (s : TimedFleet.State) (id : SessionId) (attempt : Attempt) : TimedFleet.State :=
  { mapDaemon s (fun d => { d with attempts := put d.attempts id (some { attempt with phase := .ended }) }) with
    results := if attempt.phase = .pending then put s.results id (some (.obsolete s.now)) else s.results }

theorem retireOlderExactly (s : TimedFleet.State) (id : SessionId) (attempt : Attempt) :
    (retireOlder s id attempt).fleet.engine.world.daemon.attempts id = some { attempt with phase := .ended } ∧
    ((retireOlder s id attempt).results id =
      if attempt.phase = .pending then some (.obsolete s.now) else s.results id) ∧
    (retireOlder s id attempt).fleet.engine.world.dispatch = s.fleet.engine.world.dispatch ∧
    (retireOlder s id attempt).fleet.occupied = s.fleet.occupied ∧
    (retireOlder s id attempt).fleet.grants = s.fleet.grants ∧
    (retireOlder s id attempt).fleet.engine.world.daemon.runtimeOutbox = s.fleet.engine.world.daemon.runtimeOutbox ∧
    ∀ other, other ≠ id →
      (retireOlder s id attempt).fleet.engine.world.daemon.attempts other = s.fleet.engine.world.daemon.attempts other := by
  refine ⟨by simp [retireOlder, mapDaemon, put], ?_, rfl, rfl, rfl, rfl, ?_⟩
  · by_cases pending : attempt.phase = .pending <;> simp [retireOlder, pending, put]
  · intro other different
    simp [retireOlder, mapDaemon, put, different]

def applyStop (s : TimedFleet.State) (stop : StopReceipt) : TimedFleet.State :=
  let retired := mapDaemon s fun d =>
    { d with attempts := fun id =>
      (d.attempts id).map fun a => if retires stop a then { a with phase := .ended } else a }
  { retired with
    results := fun id =>
      match s.fleet.engine.world.daemon.attempts id with
      | some a => if retires stop a ∧ a.phase = .pending then some (.obsolete s.now) else s.results id
      | none => s.results id }

theorem applyStopExactly (s : TimedFleet.State) (stop : StopReceipt) (id : SessionId)
    (attempt : Attempt) (found : s.fleet.engine.world.daemon.attempts id = some attempt) :
    (applyStop s stop).fleet.engine.world.daemon.attempts id =
      some (if retires stop attempt then { attempt with phase := .ended } else attempt) := by
  simp [applyStop, mapDaemon, found]

theorem applyStopFramesDispatch (s : TimedFleet.State) (stop : StopReceipt) :
    (applyStop s stop).fleet.engine.world.dispatch = s.fleet.engine.world.dispatch ∧
    (applyStop s stop).now = s.now := ⟨rfl, rfl⟩

def expireQueue (s : TimedFleet.State) (id : SessionId) (ticket : StartClock) : TimedFleet.State :=
  { s with
    fleet := s.afterFailure id ticket .queueExpired
    results := put s.results id (some (.queueExpired s.now)) }

theorem queueExpiryEffects (s : TimedFleet.State) (id : SessionId) (ticket : StartClock) :
    (expireQueue s id ticket).results id = some (.queueExpired s.now) ∧
    (expireQueue s id ticket).fleet.engine.failures id = some .queueExpired ∧
    (expireQueue s id ticket).fleet.engine.world.daemon.attempts id =
      some ⟨ticket.key, ticket.role, .ended⟩ := by
  simp [expireQueue, TimedFleet.State.afterFailure, put]

def parentDue (limits : Limits) (s : TimedFleet.State) (k : ParentDutyKey) : Prop :=
  k.current s.fleet.engine.world ∧ s.fleet.hasAdmittedSlot k.parent ∧
  s.fleet.engine.firstOrRearmed k s.now ∧
  match k.cause with
  | .childOverdue => ∃ entered, s.fleet.engine.eligibleSince k.child = some entered ∧
      entered + limits.admission k.child.issue ≤ s.now
  | .childArchitectFailed => ∃ retry, s.fleet.engine.retries k.child = some retry ∧
      0 < limits.failure k.child.issue ∧ limits.failure k.child.issue ≤ retry.consecutive

def parentEnvelope (before after : TimedFleet.State) (key : ParentDutyKey) (limits : Limits) : Prop :=
  ∀ entry, before.fleet.engine.pending key = none → after.fleet.engine.pending key = some entry →
    parentDue limits before key ∧ entry.owedSince = before.now ∧
      entry.deadline = before.now + limits.replace key.parent.issue

def timelyReady (s : TimedFleet.State) (id : SessionId) : Prop :=
  ∃ ticket, s.pending id ticket ∧ s.sent id = some () ∧ s.current ticket.key ∧ s.now < ticket.dueAt

theorem lateReadyIsNotActionable {s : TimedFleet.State} {id : SessionId} {ticket : StartClock}
    (clock : s.starts id = some ticket) (late : ticket.dueAt ≤ s.now) :
    ¬ timelyReady s id := by
  rintro ⟨other, pending, _, _, timely⟩
  have same : ticket = other := Option.some.inj (clock.symm.trans pending.1)
  subst other
  exact (Nat.not_lt_of_ge late) timely

def acceptReady (s : TimedFleet.State) (id : SessionId) (ticket : StartClock)
    (next : World) : TimedFleet.State :=
  let next := if ticket.role = .worker then
      { next with daemon := { next.daemon with clocks := put next.daemon.clocks id (some s.now) } }
    else next
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := next } }
    results := put s.results id (some (.running s.now)) }

def meters (s : TimedFleet.State) (spent : SessionId → Nat) (targetTime : Nat) (id : SessionId) : Nat :=
  spent id + (match s.fleet.engine.world.daemon.attempts id with
    | some ⟨_, .worker, .running⟩ => targetTime - s.now
    | _ => 0)

theorem metersRunningWorker (s : TimedFleet.State) (spent : SessionId → Nat) (targetTime : Nat)
    (id : SessionId) (key : EscalationKey)
    (running : s.fleet.engine.world.daemon.attempts id = some ⟨key, .worker, .running⟩) :
    meters s spent targetTime id = spent id + (targetTime - s.now) := by
  simp [meters, running]

end Engine.V7.NativeTiming
