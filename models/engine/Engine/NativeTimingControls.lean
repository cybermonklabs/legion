import Engine.RuleRunner
import Engine.SilentDeliveryControl
import Engine.ReadyRecoveryControl
import Engine.RetentionNudgeControl
import Engine.WorkerAuthoringControl
import Engine.DutyDrainControl
import Engine.WorkerRedeliveryControl
import Engine.ParentRearmPrefix
import Engine.WakeCutoverControl
import Engine.AdmissionReleaseControl
import Engine.NativeAdmissionStopRace
import Engine.SentStartDrainControl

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
  rw [blank, NativeState.captureReleasePendingQuiet _ _ quiet, NativeState.captureReleaseDebtQuiet _ _ quiet,
    NativeState.captureWorkerEndQuiet _ _ _ quiet]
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
    .fleet _ move (by simp [State.keepsModeAt, mode]) gap permits parent schedule (permitOnBlank blank quiet modes)
  simpa only [captureOnBlank blank quiet dutiesStable choiceStable] using actual

private theorem tickStep {rules : Rules} (s : State) (gap : s.gap = none) (unattached : s.modeIssue = none)
    (allowed : rules.permitsNativeFleet s .tick (ticked s).fleet) (blank : s.native.drain = {}) :
    Step rules s .daemon (.fleet .tick) (ticked s) :=
  quietFleetStep (.native (.tick _)) unattached gap trivial
    (Or.inr (by cases rules.parent <;> simp [TimedFleet.ParentCapacityControls.removedRule])) allowed blank .tick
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

private theorem pendingBeforeSend {s t : TimedFleet.State} {id : SessionId}
    {ticket : TimedFleet.StartClock} (send : TimedFleet.Step s .daemon (.send id) t)
    (pending : t.pending id ticket) : s.pending id ticket := by
  cases send
  rename_i written _ prior _
  have same := Option.some.inj (prior.1.symm.trans pending.1)
  subst ticket
  exact prior

private theorem sendAtEpochZero {rules : Rules} {s t : TimedFleet.State} {id : SessionId}
    {ticket : TimedFleet.StartClock} (send : TimedFleet.Step s .daemon (.send id) t)
    (pending : t.pending id ticket) (zero : ticket.key.epoch = 0)
    (authorized : rules.authorizesStartAction s ticket.key ticket.role) :
    ∀ attempt, s.fleet.engine.world.daemon.attempts id = some attempt →
      rules.authorizesStartAction s attempt.key attempt.role ∧ rules.permitsEpoch s attempt.key := by
  intro attempt found
  have prior := pendingBeforeSend send pending
  have exactAttempt := Option.some.inj (prior.2.2.symm.trans found)
  subst attempt
  exact ⟨authorized, rules.permitsEpochZero s _ zero⟩

private theorem currentBeforeSend {s t : TimedFleet.State} {id : SessionId} {key : EscalationKey}
    (send : TimedFleet.Step s .daemon (.send id) t) (active : t.current key) : s.current key := by
  have frame := TimedFleet.writesOnlyOwnedFacts send (.core .issue) (by decide)
  obtain ⟨row, found, epoch, live⟩ := active
  exact ⟨row, (congrFun frame key.issue).symm.trans found, epoch, live⟩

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
  obtain ⟨before, after, ticket, next, _, send, pending, sent, current, due, role, zero, receive⟩ :=
    TimedFleet.Audit.sentReceiptFixture
  let begin := wrap merge before
  let live := { begin with fleet := after, native := begin.native.afterFleet before after }
  let ready := ingest live (.ready 8)
  have sendEdge : Step {} begin .daemon (.fleet (.send 8)) live :=
    quietFleetStep (.native send) rfl rfl (Or.inl rfl) (Or.inl rfl)
      ⟨trivial, trivial, sendAtEpochZero send pending zero (Or.inl (currentBeforeSend send current))⟩
      rfl (.send _) (daemonKeepsModes send)
  have onTime : ready.fleet.now < ticket.dueAt := by
    change after.now < ticket.dueAt
    omega
  let recorded := NativeTiming.acceptReady ready.fleet 8 ticket next
  have connect : Step {} ready .daemon (.acceptReady 8) { ready with
    fleet := recorded
    native := { ready.native.captureFleet ready.fleet (.connected 8) recorded with pendingInput := none } } :=
    .acceptReady _ _ _ _ rfl pending sent
      ⟨Or.inl current, Or.inr (Rules.permitsEpochZero {} _ _ zero)⟩ onTime receive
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
    quietFleetStep (.native timeout) rfl rfl trivial (Or.inl rfl)
      ⟨rfl, sent, State.noProtectedReady rfl⟩ rfl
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
  obtain ⟨before, after, ticket, _, _, send, pending, _, current, due, _, zero, _⟩ := TimedFleet.Audit.sentReceiptFixture
  let begin := wrap merge before
  let sent := { begin with fleet := after, native := begin.native.afterFleet before after }
  let late := ticked sent
  let buffered := ingest late (.ready 8)
  let discarded := { buffered with native := { buffered.native with pendingInput := none } }
  have expired : ticket.dueAt ≤ late.fleet.now := by
    change ticket.dueAt ≤ after.now + 1
    omega
  exact ⟨begin, sent, late, buffered, discarded, _, ticket,
    quietFleetStep (.native send) rfl rfl (Or.inl rfl) (Or.inl rfl)
      ⟨trivial, trivial, sendAtEpochZero send pending zero (Or.inl (currentBeforeSend send current))⟩
      rfl (.send _) (daemonKeepsModes send),
    tickStep _ rfl rfl ⟨trivial, trivial⟩ rfl, expired, .ingress _ _,
    .discardReady _ _ rfl (by
      rintro ⟨t, _, exactPending, _, _, onTime, _⟩
      have same : ticket = t := Option.some.inj (pending.1.symm.trans exactPending.1)
      subst t
      exact (Nat.not_lt_of_ge expired) onTime) (by
      rintro ⟨frame, deferred⟩
      have live := deferred.2.2.2.2.1
      have same : ticket = frame.ticket := Option.some.inj (pending.1.symm.trans live.1.1)
      have timely := live.2.2.2.1
      rw [deferred.2.2.2.1, ← same] at timely
      exact (Nat.not_lt_of_ge expired) timely), pending.2.1, tickStep _ rfl rfl ⟨trivial, trivial⟩ rfl⟩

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
    actualOutbox, inFlight, noReply, receive, ran, pendingGrant, todoBefore, todoAfter⟩ :=
    TimedFleet.Audit.uncommittedGrantSendControl
  let before := wrap merge pending
  let sentState := { before with fleet := wire, native := before.native.afterFleet pending wire }
  let buffered := ingest sentState (.ready 8)
  let accepted := NativeTiming.acceptReady buffered.fleet 8 ticket next
  have zero : ticket.key.epoch = 0 := congrArg EscalationKey.epoch key
  have current : ({ fleet := .startsBeforeGrant } : Rules).authorizesReady buffered ticket :=
    ⟨Or.inr ⟨rfl, role, key.symm ▸ inFlight, todoAfter⟩, Or.inr (Rules.permitsEpochZero _ _ _ zero)⟩
  have sendEdge : Step { fleet := .startsBeforeGrant } before .daemon (.fleet (.send 8)) sentState :=
    quietFleetStep (.native send) rfl rfl (Or.inl rfl) (Or.inl rfl)
      ⟨trivial, trivial, sendAtEpochZero send waiting zero (Or.inr ⟨rfl, role, pendingGrant, todoBefore⟩)⟩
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

/-- A pre-grant ticket is not an original send, and its ordinary obsolete
handler can end the pending attempt without a ready frame. -/
theorem nonActiveSendRetires (merge : OpaqueMerge.State) :
    ∃ before retired : State, ∃ ticket : TimedFleet.StartClock,
      before.fleet.pending 8 ticket ∧
      (∀ t, ¬ Step {} before .daemon (.fleet (.send 8)) t) ∧
      Step {} before .daemon (.fleet (.retire 8)) retired ∧
      retired.fleet.results 8 = some (.obsolete before.fleet.now) := by
  obtain ⟨_, f, _, ticket, _, _, _, _, send, pending, _, _, _, _, _, _, _, _, _, _, todo, _⟩ :=
    TimedFleet.Audit.uncommittedGrantSendControl
  have before := pendingBeforeSend send pending
  have inactive : ¬ f.current ticket.key := by
    obtain ⟨row, found, status⟩ := todo
    rintro ⟨other, otherAt, _, active⟩
    cases Option.some.inj (otherAt.symm.trans found)
    rw [Issue.active, status] at active
    rcases active with bad | bad | bad | bad <;> cases bad
  let initial := wrap merge f
  have noSend : ∀ t, ¬ Step {} initial .daemon (.fleet (.send 8)) t := by
    intro t edge
    have readGuard {s u : State} (step : Step {} s .daemon (.fleet (.send 8)) u) :
        ∃ next, ({} : Rules).permitsNativeFleet s (.send 8) next := by
      cases step <;> exact ⟨_, by assumption⟩
    obtain ⟨_, guard⟩ := readGuard edge
    have status := (guard.2.2 _ before.2.2).1
    exact inactive (status.resolve_right (by intro h; cases h.1))
  let a : Attempt := ⟨ticket.key, ticket.role, .pending⟩
  have endAttempt := Move.endAttempt f.fleet.engine.world 8 a before.2.2 (by decide : AttemptPhase.pending ≠ .ended)
  have retirement : TimedFleet.Step f .daemon (.retire 8) _ :=
    .retire _ _ ticket _ before inactive (.engine _ _ _ _ (.engine _ _ _ _ endAttempt rfl) trivial trivial)
  have edge := quietFleetStep (s := initial) (rules := {}) (.native retirement) rfl rfl trivial
    (Or.inl rfl) ⟨trivial, trivial⟩ rfl (.retire _) (daemonKeepsModes retirement)
  exact ⟨_, _, ticket, before, noSend, edge, rfl⟩

#print axioms nonActiveSendRetires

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
  let event : TimedFleet.Event := .base (.terminal (.answer 2))
  let stopped := { begin with fleet := after, native := begin.native.captureFleet before event after }
  let once := ticked stopped
  let twice := ticked once
  let thrice := ticked twice
  have blank : stopped.native.drain = {} := NativeDrain.captureBlank (.terminalAnswer 2)
  have one : Step {} stopped .daemon (.fleet .tick) once := tickStep _ rfl rfl ⟨trivial, trivial⟩ blank
  have two : Step {} once .daemon (.fleet .tick) twice := tickStep _ rfl rfl ⟨trivial, trivial⟩ blank
  have three : Step {} twice .daemon (.fleet .tick) thrice := tickStep _ rfl rfl ⟨trivial, trivial⟩ blank
  refine ⟨begin, stopped, receipt,
    .fleet begin (.native commit) (by intro _ unattached; cases unattached) rfl trivial
      (Or.inl rfl) ⟨trivial, trivial⟩ (permitOnBlank rfl (.terminalAnswer _) modes),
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

private theorem startAfterReadingEpoch (merge : OpaqueMerge.State) {rules : Rules} {f t : TimedFleet.State}
    {key : EscalationKey} {id : SessionId} (launch : TimedFleet.Step f .daemon (.start key id) t)
    (fence : rules.permitsEpoch f key) (decider : nativeDeciderOwns {} f key)
    (unclaimed : f.fleet.engine.world.workerIdUnclaimed id) :
    Step rules (wrap merge f) .daemon (.fleet (.start key id))
      { wrap merge f with fleet := t, native := (wrap merge f).native.captureFleet f (.start key id) t } :=
  .fleet _ (.native launch) (by simp [wrap, State.keepsModeAt]) rfl trivial
    (Or.inr (by cases rules.parent <;> simp [TimedFleet.ParentCapacityControls.removedRule]))
    ⟨trivial, by simp [Rules.permitsCompetingStart, wrap], fence, Or.inl decider, unclaimed⟩
    (NativeDrain.permitsBlankIntent (daemonKeepsModes launch))

private theorem startUsesEpochGuard {s t : State} {rules : Rules} {key : EscalationKey} {id : SessionId}
    (configured : s.native.limits = some config)
    (step : Step rules s .daemon (.fleet (.start key id)) t) : rules.permitsEpoch s.fleet key := by
  cases step <;>
    (obtain ⟨next, allowed⟩ : ∃ next, rules.permitsNativeFleet s (.start key id) next := ⟨_, by assumption⟩
     exact (show rules.allowsNormal s.native ∧ rules.permitsCompetingStart s ∧ rules.permitsEpoch s.fleet key ∧
        (nativeDeciderOwns s.native.drain s.fleet key ∨ rules.authorsForeignStart = true) ∧
        s.fleet.fleet.engine.world.workerIdUnclaimed id from
       by simpa only [Rules.permitsNativeFleet, configured] using allowed).2.2.1)

/-- The native fork has no replay cursor or stop-feed input. Original
execution ends the old attempt before starting; the selected fault starts
the same next epoch while the old attempt still runs. -/
theorem configuredReadmissionRejectsLiveOldAttempt (merge : OpaqueMerge.State) :
    ∃ seed : TimedFleet.State, ∃ fork retired good bad : State,
      Fleet.Path TimedFleet.Step seed fork.fleet ∧
      fork.native.limits = some config ∧ fork.native.pendingInput = none ∧ fork.gap = none ∧
      fork.fleet.fleet.engine.world.daemon.attempts 5 = some ⟨⟨0, 0⟩, .architect, .running⟩ ∧
      (∀ t, ¬ Step {} fork .daemon (.fleet (.start ⟨0, 1⟩ 8)) t) ∧
      Step {} fork .daemon (.retireOlder 5) retired ∧
      retired.fleet.fleet.engine.world.daemon.attempts 5 = some ⟨⟨0, 0⟩, .architect, .ended⟩ ∧
      Step {} retired .daemon (.fleet (.start ⟨0, 1⟩ 8)) good ∧
      Step { gap := .countsActBeforeRetirement } fork .daemon (.fleet (.start ⟨0, 1⟩ 8)) bad ∧
      bad.fleet.fleet.engine.world.daemon.attempts 5 = some ⟨⟨0, 0⟩, .architect, .running⟩ := by
  obtain ⟨seed, fleet, premature, advanced, trace, older, onlyOld, ⟨row, rowAt, epoch, stepless⟩, unclaimed, early, later⟩ :=
    TimedFleet.GapControls.nativeReadmissionWithoutFeed
  let attempt : Attempt := ⟨⟨0, 0⟩, .architect, .running⟩
  let retired := NativeTiming.retireOlder fleet 5 attempt
  have retiredExact := NativeTiming.retireOlderExactly fleet 5 attempt
  have endOld : Step {} (wrap merge fleet) .daemon (.retireOlder 5) (wrap merge retired) :=
    .retireOlder _ _ attempt row older rowAt (Or.inl (by rw [epoch]; decide)) (by decide)
  have clear : ({} : Rules).permitsEpoch retired ⟨0, 1⟩ := by
    refine Or.inl ?_
    intro id a known _ _
    by_cases exactId : id = 5
    · subst id
      cases Option.some.inj (known.symm.trans retiredExact.1)
      rfl
    · have frame := retiredExact.2.2.2.2.2.2 id exactId
      change (NativeTiming.retireOlder fleet 5 attempt).fleet.engine.world.daemon.attempts id = some a at known
      rw [frame] at known
      exact (exactId (onlyOld id a known).1).elim
  have decider (s : TimedFleet.State) (found : (NativeDrain.world s).dispatch.issues 0 = some row) :
      nativeDeciderOwns {} s ⟨0, 1⟩ := by
    refine ⟨row, found, ?_, stepless, ?_, ?_⟩
    · simp [Issue.key, epoch]
    · simp [NativeDrain.State.ledger, found, NativeDrain.issueMode, stepless]
    · simp [NativeDrain.State.ledger, found]
  have normal := startAfterReadingEpoch merge later clear (decider retired rowAt) unclaimed
  have fault := startAfterReadingEpoch (rules := { gap := .countsActBeforeRetirement }) merge early (Or.inr rfl)
    (decider fleet rowAt) unclaimed
  have sameOld : premature.fleet.engine.world.daemon.attempts 5 = some attempt := by
    cases early
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    change put fleet.fleet.engine.world.daemon.attempts 8 (some ⟨⟨0, 1⟩, .architect, .pending⟩) 5 = some attempt
    simpa [put] using older
  refine ⟨seed, wrap merge fleet, wrap merge retired, _, _, trace, rfl, rfl, rfl, older, ?_, endOld,
    retiredExact.1, normal, fault, sameOld⟩
  intro t edge
  rcases startUsesEpochGuard rfl edge with clear | mutant
  · exact (by decide : AttemptPhase.running ≠ .ended) (clear 5 _ older rfl (by decide))
  · cases mutant

#print axioms configuredReadmissionRejectsLiveOldAttempt

private def workerAtBudget (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {}, spent := fun _ => 1 }
  fleet := { fleet := { engine := { world := {
    dispatch := { issues := put (fun _ => none) 0 (some { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }) }
    daemon := { attempts := put (fun _ => none) 7 (some ⟨⟨0, 0⟩, .worker, .running⟩) } } } } } }

/-- The fault deletes exhaustion, not the clock or budget meter. -/
theorem spentWorkerBudgetExhaustionRemoved (merge : OpaqueMerge.State) :
    ∃ ended advanced,
      Step {} (workerAtBudget merge) .daemon (.workerClock (.exhaust 7)) ended ∧
      (NativeDuties.world ended.fleet).daemon.attempts 7 = some ⟨⟨0, 0⟩, .worker, .ended⟩ ∧
      (∀ p next, ¬ Step { fleet := .ignoresSpentWorkerBudget } (workerAtBudget merge) p
        (.workerClock (.exhaust 7)) next) ∧
      Step { fleet := .ignoresSpentWorkerBudget } (workerAtBudget merge) .daemon (.fleet .tick) advanced ∧
      advanced.fleet.now = 1 ∧ advanced.native.spent 7 = 2 ∧
      (NativeDuties.world advanced.fleet).daemon.attempts 7 = some ⟨⟨0, 0⟩, .worker, .running⟩ := by
  let s := workerAtBudget merge
  let next := { s.fleet with now := s.fleet.now + 1 }
  have original : Step {} s .daemon (.workerClock (.exhaust 7)) _ :=
    .workerClock _ {} rfl (.exhaust _ _ 7 ⟨0, 0⟩ rfl (Nat.le_refl 1)) (by intro issue h; cases h)
  have clock : Step { fleet := .ignoresSpentWorkerBudget } s .daemon (.fleet .tick)
      { s with fleet := next, native := s.native.captureFleet s.fleet .tick next } :=
    .fleet _ (.native (.tick _)) (by intro issue h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩
      (NativeDrain.permitsBlank .tick (fun _ x found => ⟨x, found, rfl, rfl⟩))
  refine ⟨_, _, original, rfl, ?_, clock, rfl, rfl, rfl⟩
  intro p next move
  cases move
  exact (by assumption : False)

#print axioms spentWorkerBudgetExhaustionRemoved

private def ordinaryWorkerEnd : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 7)))
private def workerEndCut (merge : OpaqueMerge.State) (spent : Nat) : State :=
  { workerAtBudget merge with native := { (workerAtBudget merge).native with spent := fun _ => spent } }

private def ordinaryWorkerEndState (s : State) : State :=
  let f := NativeTiming.mapDaemon s.fleet fun d => {
    d with attempts := put d.attempts 7 (some ⟨⟨0, 0⟩, .worker, .ended⟩) }
  { s with fleet := f, native := s.native.captureFleet s.fleet ordinaryWorkerEnd f }

private theorem ordinaryWorkerEndStep (merge : OpaqueMerge.State) (spent : Nat) :
    Step {} (workerEndCut merge spent) .daemon (.fleet ordinaryWorkerEnd) (ordinaryWorkerEndState (workerEndCut merge spent)) := by
  let s := workerEndCut merge spent
  let t := (ordinaryWorkerEndState s).fleet
  let a : Attempt := ⟨⟨0, 0⟩, .worker, .running⟩
  have actual : TimedFleet.Step s.fleet .daemon ordinaryWorkerEnd t :=
    .base s.fleet .daemon (.engine (.engine (.attemptEnded 7))) _
      (.engine s.fleet.fleet .daemon (.engine (.attemptEnded 7)) _
        (.engine _ _ _ _ (.endAttempt _ 7 a rfl (by decide)) rfl) trivial trivial)
      trivial ⟨a, rfl, rfl⟩
  have guard : ({} : Rules).permitsDrainFleet s ordinaryWorkerEnd t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ guard

/-- Both ordinary ends are real daemon steps. Only the worker already at
its own limit records the same durable disposition as autonomous exhaustion. -/
theorem ordinaryWorkerEndRecordsSpentBudget (merge : OpaqueMerge.State) :
    let atBudget := workerEndCut merge 1
    let belowBudget := workerEndCut merge 0
    let spent := ordinaryWorkerEndState atBudget
    let below := ordinaryWorkerEndState belowBudget
    Step {} atBudget .daemon (.fleet ordinaryWorkerEnd) spent ∧
    Step {} belowBudget .daemon (.fleet ordinaryWorkerEnd) below ∧
    atBudget.native.workers.exhausted 7 = none ∧
    (NativeDuties.world atBudget.fleet).daemon.attempts 7 = some ⟨⟨0, 0⟩, .worker, .running⟩ ∧
    (NativeDuties.world spent.fleet).daemon.attempts 7 = some ⟨⟨0, 0⟩, .worker, .ended⟩ ∧
    spent.native.workers.exhausted 7 = some ⟨0, 0⟩ ∧
    (NativeDuties.world below.fleet).daemon.attempts 7 = some ⟨⟨0, 0⟩, .worker, .ended⟩ ∧
    below.native.workers.exhausted 7 = none ∧
    (NativeDuties.world spent.fleet).dispatch.issues = (NativeDuties.world atBudget.fleet).dispatch.issues ∧
    spent.fleet.now = atBudget.fleet.now ∧ spent.native.spent 7 = atBudget.native.spent 7 ∧
    ∃ autonomous, Step {} atBudget .daemon (.workerClock (.exhaust 7)) autonomous ∧
      autonomous.native.workers.exhausted 7 = spent.native.workers.exhausted 7 := by
  let s := workerEndCut merge 1
  have autonomous : Step {} s .daemon (.workerClock (.exhaust 7)) _ :=
    .workerClock _ {} rfl (.exhaust _ _ 7 ⟨0, 0⟩ rfl (Nat.le_refl 1)) (by intro _ impossible; cases impossible)
  exact ⟨ordinaryWorkerEndStep merge 1, ordinaryWorkerEndStep merge 0, rfl, rfl, rfl, rfl, rfl, rfl,
    rfl, rfl, rfl, _, autonomous, rfl⟩

#print axioms ordinaryWorkerEndRecordsSpentBudget

end Engine.V7.RuleRunner.TimingControls
