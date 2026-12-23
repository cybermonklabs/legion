import Engine.Contracts
import Engine.Proofs.FairContinuation.Scheduler

namespace Engine.V7.Contracts.FairContinuation

open Engine.V6 TimedFleet
open RuleRunner (SenderState SenderAction SenderStep SenderOwner RequestRef)

structure Cut where
  state : RuleRunner.State
  sender : SenderState

structure Choice where
  owner : Part
  event : RuleRunner.Event
  senderEvent : Option SenderAction
  input : Option Input := none

/-- Native service families indexed by their contract selector. In particular,
a service for a start key covers all fresh attempt IDs for that key. -/
inductive NativeNeed : Part → (RuleRunner.Event → Prop) → Prop where
  | daemonTimed (e) (known : DaemonHandler e) : NativeNeed .daemon (fun label => timedEvent label = some e)
  | dispatchTimed (e) (known : DispatchHandler e) : NativeNeed .dispatch (fun label => timedEvent label = some e)
  | start key : NativeNeed .daemon (fun label => ∃ id, timedEvent label = some (.start key id))
  | enqueue duty : NativeNeed .daemon (fun label => ∃ id, timedEvent label = some (.base (.work (.enqueue id duty))))
  | endObsolete id : NativeNeed .daemon (· = .gap (.endObsolete id))
  | retry id : NativeNeed .daemon (· = .request (.retry id))
  | receive id : NativeNeed .daemon (· = .request (.receive id))
  | reconnect : NativeNeed .daemon (fun label => ∃ mark, label = .gap (.reconnect mark))
  | expire id : NativeNeed .daemon (· = .queueExpired id)
  | workerDue id since : NativeNeed .daemon (· = .workerClock (.due id since))
  | workerExhaust id : NativeNeed .daemon (· = .workerClock (.exhaust id))
  | silent owed attempt : NativeNeed .daemon (· = .replaceSilent owed attempt)
  | cancel issue attempt : NativeNeed .daemon (· = .drain (.cancelStart issue attempt))
  | retire attempt : NativeNeed .daemon (· = .retireOlder attempt)
  | commitAsk id : NativeNeed .dispatch (fun label => timedEvent label = some (.base (.engine (.engine (.commitAsk id)))))
  | session attempt seq : NativeNeed .dispatch (fun label => ∃ owed, label = .duties (.session attempt seq owed))
  | workerSource attempt since : NativeNeed .dispatch (fun label => ∃ owed, label = .workerDueSource (.commit attempt since owed))
  | finalized key outcome : NativeNeed .dispatch (fun label => ∃ owed, label = .duties (.finalized key outcome owed))
  | publishFinal key outcome : NativeNeed .dispatch (· = .finalization (.publish key outcome))
  | drainBoot issue : NativeNeed .dispatch (· = .drain (.boot issue))
  | attachedBoot : NativeNeed .dispatch (· = .mode .boot)
  | choice key : NativeNeed .dispatch (fun label => ∃ owed, label = .openChoice key owed)
  | authorizeCancel issue attempt : NativeNeed .dispatch (· = .drain (.authorizeStartCancellation issue attempt))
  | publishReply id : NativeNeed .dispatch (· = .request (.publish id))

inductive SenderNeed : Part → SenderAction → Prop where
  | offer req : SenderNeed .dispatch (.offer req)
  | arrive req : SenderNeed (SenderOwner req) (.arrive req)
  | receive req : SenderNeed (SenderOwner req) (.receive req)
  | retry req : SenderNeed (SenderOwner req) (.retry req)

def NativeOffer (rules : Rules) (cut : Cut) (part : Part) (selects : RuleRunner.Event → Prop) : Prop :=
  ∃ e t, selects e ∧ RuleRunner.Step rules cut.state part e t ∧
    RuleRunner.NativeUrgency.permits rules cut.state e

def SenderOffer (rules : Rules) (cut : Cut) (part : Part) (action : SenderAction) : Prop :=
  ∃ next, SenderStep cut.state cut.sender part action next ∧
    RuleRunner.NativeUrgency.permits rules cut.state (.sender action)

def DutyOffer (rules : Rules) (cut : Cut) (duty : NativeDuties.Duty) (attempt : SessionId) : Prop :=
  (∃ next fleet finalization,
    NativeDuties.Step cut.state.native.duties cut.state.fleet cut.state.native.finalization .daemon
      (.delivery duty attempt) next fleet finalization ∧ cut.state.keepsMode fleet) ∧
    RuleRunner.NativeUrgency.permits rules cut.state (.dutyInput duty attempt)

/-- A caller can restrict allowed effects, not the contract's notion of an
opportunity. Coverage must offer an allowed choice for every such original
opportunity at an admitted cut. Clock progress and pending release inputs
are constructive local obligations of the policy. -/
structure Policy (rules : Rules) (Node : Type) where
  view : Node → Cut
  scheduler : Schedule Node Choice
  sound : ∀ s a t, scheduler.legal s a t →
    ComposedStep rules (view s).state (view s).sender a.owner a.event a.senderEvent (view t).state (view t).sender
  native : ∀ {part selects}, NativeNeed part selects →
    ∃ id, (∀ s, NativeOffer rules (view s) part selects → scheduler.Enabled s id) ∧
      (∀ s a t, scheduler.serves id s a t → a.owner = part ∧ selects a.event)
  sender : ∀ {part action}, SenderNeed part action →
    ∃ id, (∀ s, SenderOffer rules (view s) part action → scheduler.Enabled s id) ∧
      (∀ s a t, scheduler.serves id s a t → a.owner = part ∧ a.senderEvent = some action)
  duty : ∀ duty attempt,
    ∃ id, (∀ s, DutyOffer rules (view s) duty attempt → scheduler.Enabled s id) ∧
      (∀ s a t, scheduler.serves id s a t → a.owner = .daemon ∧ a.event = .dutyInput duty attempt ∧
        DutyOffer rules (view s) duty attempt)
  clock : ∃ id, (∀ s, scheduler.Enabled s id) ∧
      ∀ s a t, scheduler.serves id s a t → (timed (view s).state).now < (timed (view t).state).now
  clockFrame : ∀ s a t, scheduler.legal s a t → (timed (view s).state).now ≤ (timed (view t).state).now
  release : ∀ episode,
    ∃ id, (∀ s, (fleet (view s).state).release = .active episode →
        (view s).state.native.releaseEnds episode = none → scheduler.Enabled s id) ∧
      (∀ s a t, scheduler.serves id s a t → (fleet (view s).state).release = .active episode ∧
        a.event = .releaseEndInput episode)
  carryRelease : ∀ episode s a t, scheduler.legal s a t →
    (fleet (view s).state).release = .active episode → (view s).state.native.releaseEnds episode = none →
    a.event ≠ .releaseEndInput episode →
    (fleet (view t).state).release = .active episode ∧ (view t).state.native.releaseEnds episode = none

private theorem assembleTemporal {rules : Rules} {r : Runner rules}
    (native : ∀ {p selects}, NativeNeed p selects → Services r p selects)
    (sender : ∀ {p action}, SenderNeed p action → SenderService r p action)
    (duty : ∀ kind attempt, DutyService r kind attempt)
    (clock : ClockRuns r) (release : ReleaseOperatorService r) : Temporal r := by
  refine ⟨?_, ?_, ?_, clock, release⟩
  · exact ⟨fun e h => native (.daemonTimed e h), fun key => native (.start key),
      fun id => native (.endObsolete id), fun id => native (.retry id), fun req => sender (.retry req),
      fun id => native (.expire id), fun id since => native (.workerDue id since),
      fun id => native (.workerExhaust id), fun owed attempt => native (.silent owed attempt),
      fun id attempt => duty (.work id) attempt, fun id attempt => duty (.refusal id) attempt,
      fun d => native (.enqueue d), fun key attempt => duty (.parent key) attempt,
      fun issue attempt => native (.cancel issue attempt), fun id => native (.retire id)⟩
  · exact ⟨fun e h => native (.dispatchTimed e h), fun id => native (.commitAsk id),
      fun attempt seq => native (.session attempt seq), fun attempt since => native (.workerSource attempt since),
      fun key outcome => native (.finalized key outcome), fun key outcome => native (.publishFinal key outcome),
      fun i => native (.drainBoot i), fun _ _ => native .attachedBoot, fun key => native (.choice key),
      fun i a => native (.authorizeCancel i a)⟩
  · exact ⟨fun id => native (.receive id), fun id => native (.publishReply id), native .reconnect,
      fun req => ⟨sender (.offer req), sender (.arrive req), sender (.receive req)⟩⟩

/-- The model run uses the restricted policy's actual edges. This theorem
adds no premise to `Temporal` or to an exact control: its obligations are
conditions to prove of a proposed scheduling policy. -/
theorem Policy.fairRun {rules : Rules} {Node : Type} (policy : Policy rules Node) (initial : Node) :
    ∃ (r : Runner rules) (states : Nat → Node) (actions : Nat → Choice),
      r.originalUntil = 0 ∧ states 0 = initial ∧
      (∀ n, r.state n = (policy.view (states n)).state ∧ r.sender n = (policy.view (states n)).sender ∧
        r.owner n = (actions n).owner ∧ r.event n = (actions n).event ∧ r.senderEvent n = (actions n).senderEvent ∧
        policy.scheduler.legal (states n) (actions n) (states (n + 1))) ∧ Temporal r := by
  obtain ⟨states, actions, first, legal, recurrence⟩ := policy.scheduler.recurrentFairRun initial
  let r : Runner rules := {
    state := fun n => (policy.view (states n)).state
    sender := fun n => (policy.view (states n)).sender
    owner := fun n => (actions n).owner
    event := fun n => (actions n).event
    senderEvent := fun n => (actions n).senderEvent
    valid n := by simpa only [Nat.not_lt_zero, ite_false] using policy.sound _ _ _ (legal n) }
  refine ⟨r, states, actions, rfl, first, fun n => ⟨rfl, rfl, rfl, rfl, rfl, legal n⟩,
    assembleTemporal ?_ ?_ ?_ ?_ ?_⟩
  · intro part selects needed n recurrent
    obtain ⟨id, covers, selected⟩ := policy.native needed
    obtain ⟨m, later, served⟩ := recurrence n id fun k after => by
      obtain ⟨m, past, e, t, wanted, edge, urgent⟩ := recurrent k after
      exact ⟨m, past, covers _ ⟨e, t, wanted, edge, urgent⟩⟩
    exact ⟨m, later, selected _ _ _ served⟩
  · intro part action needed n recurrent
    obtain ⟨id, covers, selected⟩ := policy.sender needed
    obtain ⟨m, later, served⟩ := recurrence n id fun k after => by
      obtain ⟨m, past, offered⟩ := recurrent k after
      exact ⟨m, past, covers _ offered⟩
    exact ⟨m, later, selected _ _ _ served⟩
  · intro duty attempt n recurrent
    obtain ⟨id, covers, selected⟩ := policy.duty duty attempt
    obtain ⟨m, later, served⟩ := recurrence n id fun k after => by
      obtain ⟨m, past, offered⟩ := recurrent k after
      exact ⟨m, past, covers _ offered⟩
    exact ⟨m, later, selected _ _ _ served⟩
  · intro n deadline
    have clockMonotone (m k : Nat) (after : m ≤ k) : (timed (r.state m)).now ≤ (timed (r.state k)).now := by
      induction k with
      | zero =>
        have same : m = 0 := Nat.eq_zero_of_le_zero after
        subst m
        exact Nat.le_refl _
      | succ k ih =>
        by_cases same : m = k + 1
        · subst m; exact Nat.le_refl _
        · exact Nat.le_trans (ih (by omega)) (policy.clockFrame _ _ _ (legal k))
    obtain ⟨id, covers, selected⟩ := policy.clock
    induction deadline with
    | zero => exact ⟨n, Nat.le_refl _, Nat.zero_le _⟩
    | succ deadline ih =>
      obtain ⟨m, past, elapsed⟩ := ih
      obtain ⟨k, later, tick⟩ := recurrence m id (fun q _ => ⟨q, Nat.le_refl _, covers _⟩)
      have prior := Nat.le_trans elapsed (clockMonotone m k later)
      have next : (timed (r.state k)).now < (timed (r.state (k + 1))).now :=
        selected _ _ _ tick
      exact ⟨k + 1, by omega, by omega⟩
  · intro n episode active unended
    classical
    apply Classical.byContradiction
    intro never
    have waiting (m : Nat) (later : n ≤ m) :
        (fleet (r.state m)).release = .active episode ∧ (r.state m).native.releaseEnds episode = none := by
      induction m with
      | zero =>
        have same : n = 0 := Nat.eq_zero_of_le_zero later
        subst n
        exact ⟨active, unended⟩
      | succ m ih =>
        by_cases same : n = m + 1
        · subst n; exact ⟨active, unended⟩
        · have before : n ≤ m := by omega
          have known := ih before
          have noEnd : (actions m).event ≠ .releaseEndInput episode := fun chosen =>
            never ⟨m, before, known.1, chosen⟩
          exact policy.carryRelease episode _ _ _ (legal m) known.1 known.2 noEnd
    obtain ⟨id, covers, selected⟩ := policy.release episode
    obtain ⟨m, later, served⟩ := recurrence n id fun k after =>
      ⟨k, Nat.le_refl _, covers _ (waiting k after).1 (waiting k after).2⟩
    exact never ⟨m, later, selected _ _ _ served⟩

#print axioms Policy.fairRun

end Engine.V7.Contracts.FairContinuation
