import Engine.RuleRunner

namespace Engine.V7.RuleRunner.NativeUrgency

def handles : Ingress → Event → Prop
  | .ready id, e => e = .acceptReady id ∨ e = .discardReady id ∨ e = .retainReady id
  | .stopFeed stop, e => e = .applyStop stop

theorem nativeReadyExit {rules : Rules} (s : State) (id : SessionId)
    (buffered : s.native.pendingInput = some (.ready id)) :
    ∃ event t, handles (.ready id) event ∧ Step rules s .daemon event t ∧
      t.native.pendingInput = none ∧ t.fleet.now = s.fleet.now := by
  classical
  by_cases actionable : rules.readyPermitted s id
  · obtain ⟨ticket, next, pending, sent, current, timely, work, mode, drain⟩ := actionable
    exact ⟨_, _, Or.inl rfl, .acceptReady _ _ ticket next buffered pending sent current timely work mode drain,
      rfl, rfl⟩
  · by_cases deferred : ∃ frame, rules.deferReady s id frame
    · obtain ⟨frame, openFrame⟩ := deferred
      exact ⟨_, _, Or.inr (Or.inr rfl), .retainReady _ _ frame buffered openFrame, rfl, rfl⟩
    · exact ⟨_, _, Or.inr (Or.inl rfl), .discardReady _ _ buffered actionable deferred, rfl, rfl⟩

def permits (rules : Rules) (s : State) (event : Event) : Prop :=
  let ordinary := s.native.limits = none ∨ rules.allowsNormal s.native ∨
    ∃ buffered, s.native.pendingInput = some buffered ∧ handles buffered event
  if rules.fleet = .redeliversWorkerFirstTurn then
    match event with
    | .redeliverReady id => s.native.pendingInput = some (.ready id)
    | _ => ordinary
  else ordinary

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
    (selected : s.native.pendingInput = some buffer) :
    ∃ event t, handles buffer event ∧ Step rules s .daemon event t ∧
      t.native.pendingInput = none ∧ t.fleet.now = s.fleet.now := by
  cases buffer with
  | ready id => exact nativeReadyExit (rules := rules) s id selected
  | stopFeed stop =>
    exact ⟨_, _, rfl, .applyStop _ _ selected, rfl, rfl⟩

/-- Insert the urgent local microstep between either order of co-sampled inputs.
This does not measure physical handler latency. The first edge leaves the
fleet and its outbox alone, and the urgent edge returns the buffer to empty. -/
theorem serializePair {rules : Rules} (s : State) (first second : Ingress)
    (empty : s.native.pendingInput = none) :
    ∃ buffered drained final event,
      Step rules s .daemon (.ingress first) buffered ∧ handles first event ∧
      Step rules buffered .daemon event drained ∧ Step rules drained .daemon (.ingress second) final ∧
      buffered.fleet.now = s.fleet.now ∧ drained.fleet.now = s.fleet.now ∧ final.fleet.now = s.fleet.now := by
  let buffered := { s with native := s.native.ingest s.fleet.now first }
  have seen : buffered.native.pendingInput = some first := by
    cases first <;> rfl
  obtain ⟨e, drained, exactItem, handling, clear, remains⟩ :=
    sameItemExit (rules := rules) buffered first seen
  exact ⟨buffered, drained, _, e, .ingress _ _ empty, exactItem, handling,
    .ingress _ _ clear, rfl, remains, remains⟩

/-- Every item in a finite, ordered batch is taken and handled at the same
sample. In particular neither order of a stop and a ready frame is lost. -/
inductive SameSampleBatch (rules : Rules) : State → List Ingress → State → Prop where
  | empty (s : State) : SameSampleBatch rules s [] s
  | next {s received drained final item items event}
      (intake : Step rules s .daemon (.ingress item) received)
      (selected : handles item event)
      (service : Step rules received .daemon event drained)
      (clock : drained.fleet.now = s.fleet.now)
      (rest : SameSampleBatch rules drained items final) : SameSampleBatch rules s (item :: items) final

theorem serializeBatch {rules : Rules} (items : List Ingress) (s : State)
    (empty : s.native.pendingInput = none) :
    ∃ final, SameSampleBatch rules s items final ∧
      final.native.pendingInput = none ∧ final.fleet.now = s.fleet.now := by
  induction items generalizing s with
  | nil => exact ⟨s, .empty s, empty, rfl⟩
  | cons item items ih =>
    let received := { s with native := s.native.ingest s.fleet.now item }
    have marked : received.native.pendingInput = some item := by cases item <;> rfl
    obtain ⟨event, drained, selected, service, clear, clock⟩ := sameItemExit (rules := rules) received item marked
    obtain ⟨final, rest, complete, last⟩ := ih drained clear
    exact ⟨final, .next (.ingress _ _ empty) selected service clock rest, complete, last.trans clock⟩

end Engine.V7.RuleRunner.NativeUrgency
