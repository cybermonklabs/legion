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

private theorem permitOnBlank {rules : Rules} {s : State} {e : TimedFleet.Event} {t : TimedFleet.State}
    (blank : s.native.drain = {}) (quiet : NativeDrain.NoAuthoring e)
    (modes : ∀ i x, (NativeDrain.world s.fleet).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    rules.permitsDrainFleet s e t := by
  unfold Rules.permitsDrainFleet
  split
  · trivial
  · rw [blank]
    exact NativeDrain.permitsBlank quiet modes

private theorem captureOnBlank {s : State} {e : TimedFleet.Event} {t : TimedFleet.State}
    (blank : s.native.drain = {}) (quiet : NativeDrain.NoAuthoring e)
    (dutiesStable : s.native.duties.captureFleet s.fleet t e = s.native.duties)
    (choiceStable : NativeChoice.observesFleet e = false) :
    s.native.captureFleet s.fleet e t = s.native.afterFleet s.fleet t := by
  unfold NativeState.captureFleet
  rw [blank, NativeState.captureReleasePendingQuiet _ _ quiet, NativeState.captureReleaseDebtQuiet _ _ quiet]
  cases limits : s.native.limits <;>
    simp [NativeState.afterFleet, limits, blank, NativeDrain.captureBlank quiet, dutiesStable, choiceStable]

private theorem daemonKeepsModes {s t : TimedFleet.State} {e : TimedFleet.Event}
    (move : TimedFleet.Step s .daemon e t) (i : IssueId) (row : Issue)
    (found : (NativeDrain.world s).dispatch.issues i = some row) :
    ∃ after, (NativeDrain.world t).dispatch.issues i = some after ∧
      after.modeEpoch = row.modeEpoch ∧ after.stepless = row.stepless := by
  have reads := TimedFleet.writesOnlyOwnedFacts move (.core .issue) (by decide)
  exact ⟨row, (congrFun reads i).trans found, rfl, rfl⟩

private theorem readyKeepsModes {s : TimedFleet.State} {id : SessionId} {ticket : TimedFleet.StartClock}
    {next : World} (move : Move s.fleet.engine.world .daemon (.receiveRunning id) next)
    (i : IssueId) (row : Issue) (found : (NativeDrain.world s).dispatch.issues i = some row) :
    ∃ after, (NativeDrain.world (NativeTiming.acceptReady s id ticket next)).dispatch.issues i = some after ∧
      after.modeEpoch = row.modeEpoch ∧ after.stepless = row.stepless := by
  have same : next.dispatch = s.fleet.engine.world.dispatch := by
    generalize consistent : s.fleet.engine.world = before at move ⊢
    cases move
    rfl
  refine ⟨row, ?_, rfl, rfl⟩
  by_cases worker : ticket.role = .worker <;>
    simpa [NativeDrain.world, NativeTiming.acceptReady, worker, same] using found

private theorem quietFleetStep {rules : Rules} {s : State} {p : Part} {e : TimedFleet.Event}
    {t : TimedFleet.State} (move : TimedFleet.Audit.MoveWith rules.fleet s.fleet p e t)
    (mode : s.modeIssue = none) (gap : s.gap = none) (permits : rules.permitsFleetEvent s e)
    (parent : rules.parent.keeps e) (schedule : rules.permitsNativeFleet s e t)
    (blank : s.native.drain = {}) (quiet : NativeDrain.NoAuthoring e)
    (modes : ∀ i x, (NativeDrain.world s.fleet).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless)
    (dutiesStable : s.native.duties.captureFleet s.fleet t e = s.native.duties := by rfl)
    (choiceStable : NativeChoice.observesFleet e = false := by rfl) :
    Step rules s p (.fleet e) { s with fleet := t, native := s.native.afterFleet s.fleet t } := by
  have actual : Step rules s p (.fleet e) { s with fleet := t, native := s.native.captureFleet s.fleet e t } :=
    .fleet _ move (by simp [State.keepsMode, mode]) gap permits parent schedule (permitOnBlank blank quiet modes)
  simpa only [captureOnBlank blank quiet dutiesStable choiceStable] using actual

private theorem tickStep {rules : Rules} (s : State) (gap : s.gap = none) (unattached : s.modeIssue = none)
    (allowed : rules.permitsNativeFleet s .tick (ticked s).fleet) (blank : s.native.drain = {}) :
    Step rules s .daemon (.fleet .tick) (ticked s) :=
  quietFleetStep (.native (.tick _)) unattached gap trivial
    (Or.inr (by simp [TimedFleet.ParentCapacityControls.removedRule])) allowed blank .tick
    (daemonKeepsModes (.tick _))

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
  obtain ⟨before, after, ticket, next, _, send, pending, sent, current, due, role, receive⟩ :=
    TimedFleet.Audit.sentReceiptFixture
  let begin := wrap merge before
  let live := { begin with fleet := after, native := begin.native.afterFleet before after }
  let ready := ingest live (.ready 8)
  have sendEdge : Step {} begin .daemon (.fleet (.send 8)) live :=
    quietFleetStep (.native send) rfl rfl (Or.inl rfl) (Or.inl rfl) ⟨trivial, trivial⟩
      rfl (.send _) (daemonKeepsModes send)
  have onTime : ready.fleet.now < ticket.dueAt := by
    change after.now < ticket.dueAt
    omega
  let recorded := NativeTiming.acceptReady ready.fleet 8 ticket next
  have connect : Step {} ready .daemon (.acceptReady 8) { ready with
    fleet := recorded
    native := { ready.native.captureFleet ready.fleet (.connected 8) recorded with pendingInput := none } } :=
    .acceptReady _ _ _ _ rfl pending sent (Or.inl current) onTime receive
      (by simp [ready, ingest, live, begin, wrap, State.keepsMode])
      (permitOnBlank rfl (.connected _) (readyKeepsModes receive))
  have received : recorded.results 8 = some (TimedFleet.StartResult.running after.now) := by
    change put ready.fleet.results 8 (some (TimedFleet.StartResult.running after.now)) 8 =
      some (TimedFleet.StartResult.running after.now)
    exact ite_eq_left (rfl : (8 : Nat) = 8)
  let bumped := ticked ready
  have later : Step { fleet := .ignoresReadyPriority } ready .daemon (.fleet .tick) bumped :=
    tickStep _ rfl rfl ⟨rfl, trivial⟩ rfl
  have expires : ticket.dueAt ≤ bumped.fleet.now := by
    change ticket.dueAt ≤ after.now + 1
    omega
  have timeout := TimedFleet.Step.timeout bumped.fleet 8 ticket pending expires
  have atSample : put bumped.fleet.results 8 (some (TimedFleet.StartResult.timedOut bumped.fleet.now)) 8 =
      some (TimedFleet.StartResult.timedOut bumped.fleet.now) := ite_eq_left (rfl : (8 : Nat) = 8)
  have failed := atSample.trans (congrArg (fun now => some (TimedFleet.StartResult.timedOut now)) due)
  exact ⟨begin, live, ready, _, bumped, _, ticket, sendEdge, .ingress _ _, .ingress _ _, due,
    fun _ => noTickWhileReady rfl rfl, connect, received, later,
    quietFleetStep (.native timeout) rfl rfl trivial (Or.inl rfl) ⟨rfl, sent⟩ rfl
      (.timeout _) (daemonKeepsModes timeout) (by
        have clock : bumped.fleet.starts 8 = some ticket := pending.1
        simp [NativeDuties.State.captureFleet, NativeDuties.State.captureFailedWorker,
          NativeDuties.failedWorker, clock, role]), failed⟩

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
  obtain ⟨before, after, ticket, _, _, send, pending, _, _, due, _, _⟩ := TimedFleet.Audit.sentReceiptFixture
  let begin := wrap merge before
  let sent := { begin with fleet := after, native := begin.native.afterFleet before after }
  let late := ticked sent
  let buffered := ingest late (.ready 8)
  let discarded := { buffered with native := { buffered.native with pendingInput := none } }
  have expired : ticket.dueAt ≤ late.fleet.now := by
    change ticket.dueAt ≤ after.now + 1
    omega
  exact ⟨begin, sent, late, buffered, discarded, _, ticket,
    quietFleetStep (.native send) rfl rfl (Or.inl rfl) (Or.inl rfl) ⟨trivial, trivial⟩
      rfl (.send _) (daemonKeepsModes send),
    tickStep _ rfl rfl ⟨trivial, trivial⟩ rfl, expired, .ingress _ _,
    .discardReady _ _ rfl (by
      rintro ⟨t, _, exactPending, _, _, onTime, _⟩
      have same : ticket = t := Option.some.inj (pending.1.symm.trans exactPending.1)
      subst t
      exact (Nat.not_lt_of_ge expired) onTime),
    pending.2.1, tickStep _ rfl rfl ⟨trivial, trivial⟩ rfl⟩

/-- The fault allows the same keyed ready frame to finish an actual sent
attempt while the held grant is unanswered. A bare connection cannot do so. -/
theorem uncommittedGrantReadyControl (merge : OpaqueMerge.State) :
    ∃ before sent buffered running : State, ∃ ticket : TimedFleet.StartClock,
      Step { fleet := .startsBeforeGrant } before .daemon (.fleet (.send 8)) sent ∧
      sent.fleet.fleet.engine.world.daemon.runtimeOutbox 8 = some ticket.key ∧
      Step { fleet := .startsBeforeGrant } sent .daemon (.ingress (.ready 8)) buffered ∧
      Step { fleet := .startsBeforeGrant } buffered .daemon (.acceptReady 8) running ∧
      buffered.fleet.pending 8 ticket ∧ ticket.role = .architect ∧
      running.fleet.fleet.engine.world.daemon.attempts 8 = some ⟨ticket.key, .architect, .running⟩ ∧
      (∀ s ∈ [before, sent, buffered], s.fleet.fleet.grantReplies 3 = none) := by
  obtain ⟨fork, pending, wire, ticket, next, _, _, _launch, send, waiting, sent, due, key, role,
    actualOutbox, inFlight, noReply, receive, ran⟩ := TimedFleet.Audit.uncommittedGrantSendControl
  let before := wrap merge pending
  let sentState := { before with fleet := wire, native := before.native.afterFleet pending wire }
  let buffered := ingest sentState (.ready 8)
  let accepted := NativeTiming.acceptReady buffered.fleet 8 ticket next
  have current : ({ fleet := .startsBeforeGrant } : Rules).authorizesReady buffered ticket :=
    Or.inr ⟨rfl, role, by
      change wire.grantInFlight ticket.key
      rw [key]
      exact inFlight⟩
  have sendEdge : Step { fleet := .startsBeforeGrant } before .daemon (.fleet (.send 8)) sentState :=
    quietFleetStep (.native send) rfl rfl (Or.inl rfl) (Or.inl rfl) ⟨trivial, trivial⟩
      rfl (.send _) (daemonKeepsModes send)
  have handles : Step { fleet := .startsBeforeGrant } buffered .daemon (.acceptReady 8) { buffered with
    fleet := accepted
    native := { buffered.native.captureFleet buffered.fleet (.connected 8) accepted with pendingInput := none } } :=
    .acceptReady _ _ _ _ rfl waiting sent current due receive
      (by simp [buffered, ingest, sentState, before, wrap, State.keepsMode])
      (permitOnBlank rfl (.connected _) (readyKeepsModes receive))
  have ranExact : accepted.fleet.engine.world.daemon.attempts 8 = some ⟨ticket.key, .architect, .running⟩ := by
    simpa [accepted, NativeTiming.acceptReady, role, key] using ran
  have beforeReply : pending.fleet.grantReplies 3 = none := by
    have frame := TimedFleet.writesOnlyOwnedFacts send .grantReplies (by decide)
    exact (congrFun frame 3).symm.trans noReply
  refine ⟨before, sentState, buffered, _, ticket, sendEdge, key.symm ▸ actualOutbox,
    .ingress _ _, handles, waiting, role, ranExact, ?_⟩
  intro state member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl
  · exact beforeReply
  · exact noReply
  · exact noReply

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
  obtain ⟨before, after, receipt, attempt, commit, _, present, issue, older, _, modes⟩ :=
    TimedFleet.GapControls.committedStopFixture
  let begin := wrap merge before
  let stopped := { begin with fleet := after, native := begin.native.afterFleet before after }
  let once := ticked stopped
  let twice := ticked once
  let thrice := ticked twice
  have one : Step {} stopped .daemon (.fleet .tick) once := tickStep _ rfl rfl ⟨trivial, trivial⟩ rfl
  have two : Step {} once .daemon (.fleet .tick) twice := tickStep _ rfl rfl ⟨trivial, trivial⟩ rfl
  have three : Step {} twice .daemon (.fleet .tick) thrice := tickStep _ rfl rfl ⟨trivial, trivial⟩ rfl
  refine ⟨begin, stopped, receipt,
    quietFleetStep (.native commit) rfl rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩
      rfl (.terminalAnswer _) modes,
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
      gap := ({} : Rules).stopGap buffered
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
