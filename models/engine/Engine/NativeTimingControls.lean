import Engine.RuleRunner

namespace Engine.V7.RuleRunner.TimingControls

open Engine.V6

private def config : NativeTiming.Limits := {
  admission := fun _ => 3
  stop := fun _ => 2
  stopFeed := fun _ => 1 }

private def wrap (merge : OpaqueMerge.State) (fleet : TimedFleet.State) : State :=
  { fleet, merge, mode := OpaqueModeDrain.initial .a2, native := { limits := some config } }

private def ingest (s : State) (e : Ingress) : State :=
  { s with native := s.native.ingest s.fleet.now e }

private def ticked (s : State) : State :=
  let fleet := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet, native := s.native.afterFleet s.fleet fleet }

private theorem tickStep {rules : Rules} (s : State) (gap : s.gap = none)
    (unattached : s.modeIssue = none)
    (allowed : rules.permitsNativeFleet s .tick (ticked s).fleet) :
    Step rules s .daemon (.fleet .tick) (ticked s) :=
  .fleet _ (.native (.tick _)) (by simp [State.keepsMode, unattached]) gap trivial
    (Or.inr (by simp [TimedFleet.ParentCapacityControls.removedRule])) allowed

private theorem noTickWhileReady {s t : State} {id : SessionId} {limits : NativeTiming.Limits}
    (configured : s.native.limits = some limits) (buffered : s.native.pendingInput = some (.ready id)) :
    ¬ Step {} s .daemon (.fleet .tick) t := by
  intro move
  cases move
  all_goals
    obtain ⟨next, guard⟩ : ∃ next, ({} : Rules).permitsNativeFleet s .tick next := ⟨_, by assumption⟩
    have normal : ({} : Rules).allowsNormal s.native :=
      (show (({} : Rules).allowsNormal s.native) ∧ True from by
        simpa only [Rules.permitsNativeFleet, configured] using guard).1
    simp [Rules.allowsNormal, buffered] at normal

/-- A ready frame one unit before the deadline wins in the original. Removing
priority permits the same input to be followed by a clock tick and timeout. -/
theorem readyBeforeDeadlineControl (merge : OpaqueMerge.State) :
    ∃ before sent ready received bumped timedOut : State, ∃ ticket : TimedFleet.StartClock,
      Step {} before .daemon (.fleet (.send 8)) sent ∧
      Step {} sent .daemon (.ingress (.ready 8)) ready ∧
      Step { fleet := .ignoresReadyPriority } sent .daemon (.ingress (.ready 8)) ready ∧
      sent.fleet.now + 1 = ticket.dueAt ∧
      (∀ t, ¬ Step {} ready .daemon (.fleet .tick) t) ∧
      Step {} ready .daemon (.acceptReady 8) received ∧
      received.fleet.results 8 = some (.running sent.fleet.now) ∧
      Step { fleet := .ignoresReadyPriority } ready .daemon (.fleet .tick) bumped ∧
      Step { fleet := .ignoresReadyPriority } bumped .daemon (.fleet (.timeout 8)) timedOut ∧
      timedOut.fleet.results 8 = some (.timedOut ticket.dueAt) := by
  obtain ⟨before, after, ticket, next, reached, send, pending, sent, current, due, receive⟩ :=
    TimedFleet.Audit.sentReceiptFixture
  let begin := wrap merge before
  let live := { begin with fleet := after, native := begin.native.afterFleet before after }
  let ready := ingest live (.ready 8)
  have sendEdge : Step {} begin .daemon (.fleet (.send 8)) live :=
    .fleet _ (.native send) (by simp [begin, wrap, State.keepsMode]) rfl (Or.inl rfl) (Or.inl rfl) ⟨trivial, trivial⟩
  have onTime : ready.fleet.now < ticket.dueAt := by
    change after.now < ticket.dueAt
    omega
  let recorded := NativeTiming.acceptReady ready.fleet 8 ticket next
  have connect : Step {} ready .daemon (.acceptReady 8)
      { ready with fleet := recorded, native := { ready.native with pendingInput := none } } :=
    .acceptReady _ _ _ _ rfl pending sent current onTime receive (by simp [ready, ingest, live, begin, wrap, State.keepsMode])
  have received : recorded.results 8 = some (.running live.fleet.now) := by
    change put ready.fleet.results 8 (some (TimedFleet.StartResult.running after.now)) 8 =
      some (TimedFleet.StartResult.running after.now)
    exact ite_eq_left (rfl : (8 : Nat) = 8)
  let bumped := ticked ready
  have later : Step { fleet := .ignoresReadyPriority } ready .daemon (.fleet .tick) bumped :=
    tickStep _ rfl rfl ⟨rfl, trivial⟩
  have expires : ticket.dueAt ≤ bumped.fleet.now := by
    change ticket.dueAt ≤ after.now + 1
    omega
  have timeout := TimedFleet.Step.timeout bumped.fleet 8 ticket pending expires
  have failed : put bumped.fleet.results 8 (some (.timedOut bumped.fleet.now)) 8 =
      some (.timedOut ticket.dueAt) := by
    have atSample : put bumped.fleet.results 8 (some (TimedFleet.StartResult.timedOut bumped.fleet.now)) 8 =
        some (TimedFleet.StartResult.timedOut bumped.fleet.now) := ite_eq_left (rfl : (8 : Nat) = 8)
    exact atSample.trans (congrArg (fun now => some (TimedFleet.StartResult.timedOut now)) due)
  exact ⟨begin, live, ready, _, bumped, _, ticket, sendEdge, .ingress _ _, .ingress _ _, due,
    fun _ => noTickWhileReady rfl rfl, connect, received, later,
    .fleet _ (.native timeout) (by simp [bumped, ticked, ready, ingest, live, begin, wrap, State.keepsMode])
      rfl trivial (Or.inl rfl) ⟨rfl, sent⟩, failed⟩

/-- An expired ready frame still reaches intake. Discard does not manufacture
an architect's running receipt. The clock then takes another normal tick. -/
theorem lateReadyIntake (merge : OpaqueMerge.State) :
    ∃ before sent late buffered discarded advanced : State, ∃ ticket : TimedFleet.StartClock,
      Step {} before .daemon (.fleet (.send 8)) sent ∧
      Step {} sent .daemon (.fleet .tick) late ∧ ticket.dueAt ≤ late.fleet.now ∧
      Step {} late .daemon (.ingress (.ready 8)) buffered ∧
      Step {} buffered .daemon (.discardReady 8) discarded ∧
      discarded.fleet.results 8 = none ∧
      Step {} discarded .daemon (.fleet .tick) advanced := by
  obtain ⟨before, after, ticket, _, _, send, pending, _, _, due, _⟩ := TimedFleet.Audit.sentReceiptFixture
  let begin := wrap merge before
  let sent := { begin with fleet := after, native := begin.native.afterFleet before after }
  let late := ticked sent
  let buffered := ingest late (.ready 8)
  let discarded := { buffered with native := { buffered.native with pendingInput := none } }
  have expired : ticket.dueAt ≤ late.fleet.now := by
    change ticket.dueAt ≤ after.now + 1
    omega
  exact ⟨begin, sent, late, buffered, discarded, _, ticket,
    .fleet _ (.native send) (by simp [begin, wrap, State.keepsMode]) rfl (Or.inl rfl) (Or.inl rfl) ⟨trivial, trivial⟩,
    tickStep _ rfl rfl ⟨trivial, trivial⟩, expired, .ingress _ _,
    .discardReady _ _ rfl (NativeTiming.lateReadyIsNotActionable pending.1 expired),
    pending.2.1, tickStep _ rfl rfl ⟨trivial, trivial⟩⟩

/-- Dispatch commits the exact stop. A zero-time local handler records the
retirement at the arrival sample in both runs: inside the feed allowance
and strictly after the whole stop allowance. -/
theorem stopFeedTimingControl (merge : OpaqueMerge.State) :
    ∃ before committed : State, ∃ receipt : StopReceipt,
      Step {} before .dispatch (.fleet (.base (.terminal (.answer 2)))) committed ∧
      ∀ extra : Bool, ∃ arrival buffered applied : State,
        Path {} committed arrival ∧
        arrival.fleet.now = committed.fleet.now + (if extra then 3 else 1) ∧
        Step {} arrival .daemon (.ingress (.stopFeed receipt)) buffered ∧
        Step {} buffered .daemon (.applyStop receipt) applied ∧
        applied.fleet.now = arrival.fleet.now ∧
        ∃ old : Attempt, applied.fleet.fleet.engine.world.daemon.attempts 5 = some { old with phase := .ended } ∧
          old.key.issue = receipt.stopped.issue ∧ old.key.epoch < receipt.newEpoch := by
  obtain ⟨before, after, receipt, attempt, commit, _, present, issue, older, _⟩ :=
    TimedFleet.GapControls.committedStopFixture
  let begin := wrap merge before
  let stopped := { begin with fleet := after, native := begin.native.afterFleet before after }
  let once := ticked stopped
  let twice := ticked once
  let thrice := ticked twice
  have one : Step {} stopped .daemon (.fleet .tick) once := tickStep _ rfl rfl ⟨trivial, trivial⟩
  have two : Step {} once .daemon (.fleet .tick) twice := tickStep _ rfl rfl ⟨trivial, trivial⟩
  have three : Step {} twice .daemon (.fleet .tick) thrice := tickStep _ rfl rfl ⟨trivial, trivial⟩
  refine ⟨begin, stopped, receipt,
    .fleet _ (.native commit) (by simp [begin, wrap, State.keepsMode]) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩,
    fun extra => ?_⟩
  have finish (arrival : State)
      (unbuffered : arrival.native.pendingInput = none)
      (path : Path {} stopped arrival)
      (time : arrival.fleet.now = stopped.fleet.now + (if extra then 3 else 1))
      (found : arrival.fleet.fleet.engine.world.daemon.attempts 5 = some attempt) :
      ∃ buffered applied : State, Path {} stopped arrival ∧
        arrival.fleet.now = stopped.fleet.now + (if extra then 3 else 1) ∧
        Step {} arrival .daemon (.ingress (.stopFeed receipt)) buffered ∧
        Step {} buffered .daemon (.applyStop receipt) applied ∧ applied.fleet.now = arrival.fleet.now ∧
        ∃ old : Attempt, applied.fleet.fleet.engine.world.daemon.attempts 5 = some { old with phase := .ended } ∧
          old.key.issue = receipt.stopped.issue ∧ old.key.epoch < receipt.newEpoch := by
    let buffered := ingest arrival (.stopFeed receipt)
    let applied := { buffered with
      fleet := NativeTiming.applyStop buffered.fleet receipt
      native := { buffered.native with pendingInput := none } }
    refine ⟨buffered, applied, path, time, .ingress _ _ unbuffered, .applyStop _ _ rfl,
      rfl, attempt, ?_, issue, older⟩
    exact (NativeTiming.applyStopExactly arrival.fleet receipt 5 attempt found).trans
      (congrArg some (ite_eq_left (show NativeTiming.retires receipt attempt from ⟨issue, older⟩)))
  cases extra
  · exact ⟨once, finish once rfl (.next .initial one) rfl present⟩
  · exact ⟨thrice, finish thrice rfl (.next (.next (.next .initial one) two) three)
      (by change ((after.now + 1) + 1) + 1 = after.now + 3; omega) present⟩

end Engine.V7.RuleRunner.TimingControls
