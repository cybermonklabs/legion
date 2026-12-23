import Engine.RuleRunner

namespace Engine.V7.RuleRunner.NativeUrgency

open Engine.V6

/-- A sent ticket is still backed by the exact daemon outbox entry. This is
local durable evidence, not a promise of a runtime response. -/
def DurableSend (s : State) : Prop :=
  ∀ id ticket, s.fleet.pending id ticket → s.fleet.sent id = some () →
    s.fleet.fleet.engine.world.daemon.runtimeOutbox id = some ticket.key

private def completeReady (w : World) (id : SessionId) (ticket : TimedFleet.StartClock) : World :=
  { w with
    daemon := { w.daemon with
      attempts := put w.daemon.attempts id (some ⟨ticket.key, ticket.role, .running⟩)
      architectAuthority := if ticket.role = .architect then
        put w.daemon.architectAuthority ticket.key (some id) else w.daemon.architectAuthority } }

theorem nativeReadyExit {rules : Rules} (s : State) (id : SessionId)
    (buffered : s.native.pendingInput = some (.ready id)) (outbox : DurableSend s)
    (attachment : s.keepsMode s.fleet) :
    ∃ t, (Step rules s .daemon (.acceptReady id) t ∨ Step rules s .daemon (.discardReady id) t) ∧
      t.native.pendingInput = none ∧ t.fleet.now = s.fleet.now := by
  classical
  by_cases actionable : NativeTiming.timelyReady s.fleet id
  · obtain ⟨ticket, pending, sent, current, timely⟩ := actionable
    obtain ⟨row, found, epoch, active⟩ := current
    let w := s.fleet.fleet.engine.world
    let next := completeReady w id ticket
    have receives : Move w .daemon (.receiveRunning id) next :=
      .receiveRunning w id ⟨ticket.key, ticket.role, .pending⟩ row pending.2.2 rfl
        (outbox id ticket pending sent) found epoch
    have keeps : s.keepsMode (NativeTiming.acceptReady s.fleet id ticket next) := by
      intro i attached
      have old := attachment i attached
      by_cases worker : ticket.role = .worker <;>
        simpa [NativeTiming.acceptReady, worker, next, completeReady, w, observeMode] using old
    exact ⟨_, Or.inl (.acceptReady _ _ _ _ buffered pending sent ⟨row, found, epoch, active⟩ timely receives keeps), rfl, rfl⟩
  · exact ⟨_, Or.inr (.discardReady _ _ buffered actionable), rfl, rfl⟩

def handles : Ingress → Event → Prop
  | .ready id, e => e = .acceptReady id ∨ e = .discardReady id
  | .stopFeed stop, e => e = .applyStop stop

def permits (rules : Rules) (s : State) (event : Event) : Prop :=
  s.native.limits = none ∨ rules.allowsNormal s.native ∨
    ∃ buffered, s.native.pendingInput = some buffered ∧ handles buffered event

theorem originalSelectsBuffered {s : State} {buffered : Ingress} {limits : NativeTiming.Limits}
    {event : Event} (configured : s.native.limits = some limits)
    (waiting : s.native.pendingInput = some buffered) :
    permits {} s event ↔ handles buffered event := by
  constructor
  · rintro (absent | normal | ⟨other, selected, serves⟩)
    · rw [configured] at absent
      cases absent
    · cases buffered <;> simp [Rules.allowsNormal, waiting] at normal
    · have exactBuffer := Option.some.inj (waiting.symm.trans selected)
      subst other
      exact serves
  · exact fun service => Or.inr (Or.inr ⟨_, waiting, service⟩)

theorem sameItemExit {rules : Rules} (s : State) (buffer : Ingress)
    (selected : s.native.pendingInput = some buffer) (durable : DurableSend s)
    (attachment : s.keepsMode s.fleet) :
    ∃ event t, handles buffer event ∧ Step rules s .daemon event t ∧
      t.native.pendingInput = none ∧ t.fleet.now = s.fleet.now := by
  cases buffer with
  | ready id =>
    obtain ⟨t, edge, empty, clock⟩ := nativeReadyExit (rules := rules) s id selected durable attachment
    rcases edge with accept | discard
    · exact ⟨_, t, Or.inl rfl, accept, empty, clock⟩
    · exact ⟨_, t, Or.inr rfl, discard, empty, clock⟩
  | stopFeed stop =>
    exact ⟨_, _, rfl, .applyStop _ _ selected, rfl, rfl⟩

/-- Insert the urgent local microstep between either order of co-sampled inputs.
This does not measure physical handler latency. The first edge leaves the
fleet and its outbox alone, and the urgent edge returns the buffer to empty. -/
theorem serializePair {rules : Rules} (s : State) (first second : Ingress)
    (empty : s.native.pendingInput = none) (durable : DurableSend s)
    (attachment : s.keepsMode s.fleet) :
    ∃ buffered drained final event,
      Step rules s .daemon (.ingress first) buffered ∧ handles first event ∧
      Step rules buffered .daemon event drained ∧ Step rules drained .daemon (.ingress second) final ∧
      buffered.fleet.now = s.fleet.now ∧ drained.fleet.now = s.fleet.now ∧ final.fleet.now = s.fleet.now := by
  let buffered := { s with native := s.native.ingest s.fleet.now first }
  have seen : buffered.native.pendingInput = some first := by
    cases first <;> rfl
  obtain ⟨e, drained, exactItem, handling, clear, remains⟩ :=
    sameItemExit (rules := rules) buffered first seen durable attachment
  exact ⟨buffered, drained, _, e, .ingress _ _ empty, exactItem, handling,
    .ingress _ _ clear, rfl, remains, remains⟩

end Engine.V7.RuleRunner.NativeUrgency
