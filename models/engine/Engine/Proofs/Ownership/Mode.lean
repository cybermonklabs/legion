import Engine.Contracts
import Engine.Proofs.Ownership.Release

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private theorem originalPolicy (r : Runner Original) (n : Nat) : r.policy n = Original := by
  simp [Runner.policy]

private theorem attachedMove {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.mode e) t) :
    OpaqueModeDrain.Step .original s.mode p e t.mode ∧
    ∃ issue, s.modeIssue = some issue ∧ RuleRunner.observeMode s.fleet issue s.mode := by
  cases step
  exact ⟨by assumption, _, by assumption, by assumption⟩

private theorem modeFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (notMode : ∀ event, e ≠ .mode event) :
    t.mode = s.mode := by
  cases step <;> first | rfl | exact (notMode _ rfl).elim

private theorem attachedAt (r : Runner Original) (n : Nat) (e : OpaqueModeDrain.Event)
    (taken : r.event n = .mode e) :
    OpaqueModeDrain.Step .original (r.state n).mode (r.owner n) e (r.state (n+1)).mode ∧
    ∃ issue, (r.state n).modeIssue = some issue ∧
      RuleRunner.observeMode (timed (r.state n)) issue (r.state n).mode := by
  have step := r.nativeStepAt n _ taken (by intro a impossible; cases impossible)
  rw [originalPolicy] at step
  exact attachedMove step

private theorem attachedPath (r : Runner Original) (initial : (r.state 0).mode = OpaqueModeDrain.initial mode)
    (n : Nat) : OpaqueModeDrain.Path .original (OpaqueModeDrain.initial mode) (r.state n).mode := by
  induction n with
  | zero => rw [initial]; exact .initial
  | succ n ih =>
    classical
    by_cases attached : ∃ e, r.event n = .mode e
    · obtain ⟨e, taken⟩ := attached
      exact .next ih (attachedAt r n e taken).1
    · cases tag : r.senderEvent n with
      | some action =>
        have same := ((r.senderMoveAt n action).mp tag).2.1
        rw [same]
        exact ih
      | none =>
        have move := r.valid n
        rw [tag] at move
        have edge : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
          simpa [Runner.policy] using (move.1 : RuleRunner.Step (r.policy n) _ _ _ _)
        rw [modeFrame edge (fun e h => attached ⟨e, h⟩)]
        exact ih

theorem attachedCommitFence (r : Runner Original) (boots : Boots r) (n : Nat)
    (effect : OpaqueModeDrain.Effect) (taken : r.event n = .mode (.commit effect)) :
    ∃ issue x, (r.state n).modeIssue = some issue ∧ (world (r.state n)).dispatch.issues issue = some x ∧
      effect.epoch = x.modeEpoch ∧ (r.state n).mode.phase = .active effect.mode ∧
      (r.state (n+1)).mode.receipts effect.id = some effect.epoch := by
  obtain ⟨mode, initial⟩ := boots.2.1
  obtain ⟨step, issue, attached, x, found, epoch, _⟩ := attachedAt r n _ taken
  have ⟨stamp, phase, receipt⟩ := OpaqueModeDrain.original_step_safe (attachedPath r initial n) step
  exact ⟨issue, x, attached, found, stamp.trans epoch.symm, phase, stamp.symm ▸ receipt⟩

private theorem finishedMode {s t p e m} (step : OpaqueModeDrain.Step .original s p (.finishSwitch e m) t) :
    ∀ id effect, s.effects id = some effect → ∃ d, s.dispositions id = some d ∧ t.dispositions id = some d := by
  cases step with
  | finishSwitch _ _ _ _ _ _ coverage =>
    intro id effect found
    obtain ⟨d, disposed⟩ := (coverage.resolve_right (by intro impossible; cases impossible.1)) id effect found
    exact ⟨d, disposed, disposed⟩

theorem attachedFinishFence (r : Runner Original) (n epoch : Nat) (target : OpaqueModeDrain.Mode)
    (taken : r.event n = .mode (.finishSwitch epoch target)) :
    ∀ id effect, (r.state n).mode.effects id = some effect →
      ∃ d, (r.state n).mode.dispositions id = some d ∧ (r.state (n+1)).mode.dispositions id = some d :=
  finishedMode (attachedAt r n _ taken).1

private theorem disposedMode {s t p id d} (step : OpaqueModeDrain.Step .original s p (.dispose id d) t) :
    ∃ effect, s.effects id = some effect ∧ s.dispositions id = none ∧
      s.mayDispose effect d ∧ t.dispositions id = some d := by
  cases step
  exact ⟨_, by assumption, by assumption, by assumption, by simp [OpaqueModeDrain.State.recordDisposition, put]⟩

theorem attachedDisposition (r : Runner Original) (n id : Nat) (d : OpaqueModeDrain.Disposition)
    (taken : r.event n = .mode (.dispose id d)) :
    ∃ effect, (r.state n).mode.effects id = some effect ∧ (r.state n).mode.dispositions id = none ∧
      (r.state n).mode.mayDispose effect d ∧ (r.state (n+1)).mode.dispositions id = some d :=
  disposedMode (attachedAt r n _ taken).1

theorem capturedModeFence (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (effect : OpaqueModeDrain.Effect) (configured : (r.state n).native.limits.isSome = true)
    (receipt : (project r input).effectAt n issue effect) :
    ∃ x, (world (r.state n)).dispatch.issues issue = some x ∧
      ((project r input).modeLedger n issue).effects (effect.kind, effect.id) = some effect ∧
      effect.epoch = x.modeEpoch ∧ ((project r input).modeLedger n issue).phase = .active effect.mode ∧
      ((project r input).modeLedger (n+1) issue).receipts (effect.kind, effect.id) = some effect.epoch := by
  have exactReceipt : CapturedModeCommit r n issue effect := by simpa [project, configured] using receipt
  obtain ⟨⟨event, edge, captured⟩, queued, _, written⟩ := exactReceipt
  have valid := r.nativeStepAt n _ rfl (by intro a label; rw [label] at edge; cases edge)
  rw [originalPolicy] at valid
  have permits := (valid.captureEdge configured edge).1
  obtain ⟨x, found, active, _, _, _⟩ := (permits.2.2 issue (NativeDrain.address effect) captured).1 effect queued
  have read := active.resolve_right (by intro impossible; cases impossible.1)
  have still : (r.state (n+1)).native.limits.isSome = true := by rw [valid.keepsLimits]; exact configured
  refine ⟨x, found, ?_, read.2.2.2.1.symm, ?_, ?_⟩
  · simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger, NativeDrain.address] using queued
  · simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using read.2.1
  · simpa [project, ProjectedModeLedger, still, NativeDrain.State.ledger, NativeDrain.address] using written

theorem capturedFromQueue (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (e : TimedFleet.Event) (effect : OpaqueModeDrain.Effect)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some e)
    (commit : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1)))
      e issue (NativeDrain.address effect) = true)
    (queued : ((r.state n).native.drain.rows issue).effects (NativeDrain.address effect) = some effect) :
    (project r input).effectAt n issue effect := by
  have valid := r.nativeStepAt n _ rfl (by intro a sender; rw [sender] at label; cases label)
  have ⟨permits, moved, _⟩ := valid.captureEdge configured label
  obtain ⟨_, _, _, fresh, _, _⟩ := (permits.2.2 issue (NativeDrain.address effect) commit).1 effect queued
  have receipt : ((r.state (n+1)).native.drain.rows issue).receipts
      (NativeDrain.address effect) = some effect.epoch := by
    rw [moved]
    simp [NativeDrain.State.afterFleet, commit, queued]
  have out : CapturedModeCommit r n issue effect := ⟨⟨e, label, commit⟩, queued, fresh, receipt⟩
  simpa [project, configured] using out

private def AttemptEdge : TimedFleet.Event → Prop
  | .start .. | .worker .. | .send _ | .connected _ => True
  | _ => False

private theorem attemptLabel {e : RuleRunner.Event} {event : TimedFleet.Event}
    (seen : timedEvent e = some event) (kind : AttemptEdge event) :
    e.capturedFleet = some event := by
  cases e <;> try exact seen
  case duties move =>
    cases move <;> simp [timedEvent, NativeDuties.Event.timedEvent] at seen
    · cases ‹NativeDuties.Duty› <;> simp at seen
      subst event; exact False.elim kind
    all_goals subst event; exact False.elim kind
  case dutyInput duty attempt =>
    cases duty <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
    subst event
    exact False.elim kind

/-- Once an issue has a drain control, the step guard itself excludes
an applied native effect with no authored row. -/
theorem capturedReceiptAfterControl (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (addr : NativeDrain.Addr) (event : TimedFleet.Event)
    (configured : (r.state n).native.limits.isSome = true)
    (label : (r.event n).capturedFleet = some event)
    (consumed : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) event issue addr = true)
    (controlled : (r.state n).native.drain.control issue ≠ none)
    (addresses : ∀ effect, ((r.state n).native.drain.rows issue).effects addr = some effect →
      NativeDrain.address effect = addr) :
    ∃ effect, (project r input).effectAt n issue effect ∧ NativeDrain.address effect = addr := by
  have edge := r.nativeStepAt n _ rfl (by intro a tag; rw [tag] at label; cases label)
  have valid := (edge.captureEdge configured label).1.2.2 issue addr consumed
  cases stored : ((r.state n).native.drain.rows issue).effects addr with
  | none => exact (controlled (valid.2 stored)).elim
  | some effect =>
    have key := addresses effect stored
    exact ⟨effect, capturedFromQueue r input n issue event effect configured label
      (by rw [key]; exact consumed) (by rw [key]; exact stored), key⟩

#print axioms capturedFromQueue
#print axioms capturedReceiptAfterControl

theorem observedSendCaptured (r : Runner Original) (n : Nat) (id : SessionId)
    (sent : Seen r n (.send id)) : (r.event n).capturedFleet = some (.send id) :=
  attemptLabel sent trivial

theorem observedReadyCaptured (r : Runner Original) (n : Nat) (id : SessionId)
    (ready : Seen r n (.connected id)) : (r.event n).capturedFleet = some (.connected id) :=
  attemptLabel ready trivial

#print axioms observedSendCaptured
#print axioms observedReadyCaptured

private theorem startQueue {s : NativeDrain.State} {f t : TimedFleet.State}
    (id : SessionId) (ticket : StartClock) {row : Issue}
    (known : (NativeDrain.world f).dispatch.issues ticket.key.issue = some row)
    (fresh : f.starts id = none) (written : t.starts id = some ticket)
    (author : TimedFleet.Event) (label : author = .start ticket.key id ∨ author = .worker ticket.key id) :
    NativeDrain.captureQueue s f t author ticket.key.issue (.start, id) =
      some ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩ := by
  rcases label with rfl | rfl <;>
    change (if decide (id = id ∧ ticket.key.issue = ticket.key.issue ∧ f.starts id = none) &&
      (t.starts id).any (fun t => decide (t.key = ticket.key)) then
      ((NativeDrain.world f).dispatch.issues ticket.key.issue).map
        (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
  all_goals simp [known, fresh, written]

theorem writtenStartHasStamp (r : Runner Original) (n : Nat) (id : SessionId) (ticket : StartClock)
    (configured : (r.state n).native.limits.isSome = true)
    (written : StartWritten r n id ticket)
    (selected : Seen r n (.start ticket.key id) ∨ Seen r n (.worker ticket.key id)) :
    ∃ row, (world (r.state n)).dispatch.issues ticket.key.issue = some row ∧
      ((r.state (n+1)).native.drain.rows ticket.key.issue).effects (.start, id) =
        some ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩ := by
  obtain ⟨row, known, _, _⟩ := startIntentCurrent r n id ticket.key selected
  obtain ⟨event, label, source⟩ :
      ∃ e, (r.event n).capturedFleet = some e ∧ (e = .start ticket.key id ∨ e = .worker ticket.key id) := by
    rcases selected with start | worker
    · exact ⟨_, attemptLabel start trivial, Or.inl rfl⟩
    · exact ⟨_, attemptLabel worker trivial, Or.inr rfl⟩
  have edge := r.nativeStepAt n _ rfl (by intro a sender; rw [sender] at label; cases label)
  have moved := (edge.captureEdge configured label).2.1
  have queue := startQueue (s := (r.state n).native.drain) id ticket known written.1 written.2.1 event source
  refine ⟨row, known, ?_⟩
  rw [moved]
  simp [NativeDrain.State.afterFleet, queue]

theorem projectedAuthorStamp (r : Runner Original) (input : InputTrace) (n : Nat)
    (id : SessionId) (ticket : StartClock) (row : Issue)
    (written : StartWritten r n id ticket) (known : (world (r.state n)).dispatch.issues ticket.key.issue = some row)
    (unique : ∀ m other, StartWritten r m id other → m = n) :
    (project r input).attemptMode id = row.modeEpoch := by
  classical
  let seeded : Nat → Prop := fun stamp => ∃ m clock x, StartWritten r m id clock ∧
    (world (r.state m)).dispatch.issues clock.key.issue = some x ∧ x.modeEpoch = stamp
  have existsStamp : ∃ stamp, seeded stamp := ⟨row.modeEpoch, n, ticket, row, written, known, rfl⟩
  change (if h : ∃ stamp, seeded stamp then some (Classical.choose h) else none).getD 0 = row.modeEpoch
  split
  · rename_i hasStamp
    obtain ⟨m, other, x, authored, atRow, stamp⟩ := Classical.choose_spec hasStamp
    have same := unique m other authored
    subst m
    have sameTicket := Option.some.inj (authored.2.1.symm.trans written.2.1)
    subst other
    have sameRow := Option.some.inj (known.symm.trans atRow)
    subst x
    exact stamp.symm
  · contradiction

theorem typedCapturedEffect (r : Runner Original) (input : InputTrace) (n issue id : Nat)
    (kind : OpaqueModeDrain.Kind) (typed : kind = .workDecision ∨ kind = .terminalRequest ∨ kind = .personAsk)
    (configured : (r.state n).native.limits.isSome = true) (applied : AppliedFleetEffect r n issue id kind)
    (effect : OpaqueModeDrain.Effect) (address : NativeDrain.address effect = (kind, id))
    (queued : ((r.state n).native.drain.rows issue).effects (kind, id) = some effect) :
    (project r input).effectAt n issue effect := by
  obtain ⟨event, label, consumed⟩ := appliedTypedReceiptHasCapture r n issue id kind typed applied
  exact capturedFromQueue r input n issue event effect configured label
    (address.symm ▸ consumed) (address.symm ▸ queued)

#print axioms writtenStartHasStamp
#print axioms projectedAuthorStamp
#print axioms typedCapturedEffect

/-- The outbox send consumes the author stamp and queues the first-turn
grant with that very stamp, while both use the exact pending attempt. -/
theorem sendConsumesStartStamp (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (id : SessionId) (intent : OpaqueModeDrain.Effect)
    (kind : intent.kind = .start) (sameId : intent.id = id)
    (configured : (r.state n).native.limits.isSome = true)
    (sent : Seen r n (.send id))
    (known : ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key.issue = issue)
    (queued : ((r.state n).native.drain.rows issue).effects (.start, id) = some intent) :
    (project r input).effectAt n issue intent ∧
      ((r.state (n+1)).native.drain.rows issue).effects (.executionGrant, id) =
        some { intent with kind := .executionGrant } := by
  have label := attemptLabel sent (by trivial)
  obtain ⟨ticket, pending, onWire, posted⟩ := sendWrites r n id sent
  obtain ⟨attempt, found, owns⟩ := known
  have exactAttempt := Option.some.inj (pending.2.2.symm.trans found)
  subst attempt
  change ticket.key.issue = issue at owns
  have consumed : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1)))
      (.send id) issue (.start, id) = true := by
    simp [NativeDrain.captureCommit, NativeDrain.world, onWire, pending.2.2, owns, posted]
  have address : NativeDrain.address intent = (.start, id) := by simp [NativeDrain.address, kind, sameId]
  have effect := capturedFromQueue r input n issue (.send id) intent configured label
    (by rw [address]; exact consumed) (by rw [address]; exact queued)
  have edge := r.nativeStepAt n _ rfl (by intro a sender; rw [sender] at label; cases label)
  have moved := (edge.captureEdge configured label).2.1
  refine ⟨effect, ?_⟩
  rw [moved]
  simp [NativeDrain.State.afterFleet, NativeDrain.captureQueue, NativeDrain.world,
    pending.2.2, queued, owns, onWire]

theorem consumedAttemptMode (r : Runner Original) (input : InputTrace) (n issue id : Nat)
    (configured : (r.state n).native.limits.isSome = true)
    (effect : OpaqueModeDrain.Effect) (receipt : (project r input).effectAt n issue effect)
    (attempt : ∀ event, (r.event n).capturedFleet = some event → event = .send id ∨ event = .connected id) :
    ∃ row, (world (r.state n)).dispatch.issues issue = some row ∧
      row.stepless = true ∧ row.modeEpoch = effect.epoch := by
  have exactReceipt : CapturedModeCommit r n issue effect := by simpa [project, configured] using receipt
  obtain ⟨⟨event, label, captured⟩, queued, _, _⟩ := exactReceipt
  have valid := r.nativeStepAt n _ rfl (by intro a sender; rw [sender] at label; cases label)
  rw [originalPolicy] at valid
  have permits := (valid.captureEdge configured label).1
  obtain ⟨x, found, active, _, _, stepless⟩ := (permits.2.2 issue (NativeDrain.address effect) captured).1 effect queued
  have read := active.resolve_right (by intro impossible; cases impossible.1)
  have usesA2 : x.stepless = true := by
    rcases attempt _ label with rfl | rfl <;> exact stepless
  exact ⟨x, found, usesA2, read.2.2.2.1⟩

#print axioms consumedAttemptMode

#print axioms sendConsumesStartStamp

private theorem configuredConnectionLabel {s t : RuleRunner.State} {p event id}
    (step : RuleRunner.Step Original s p event t) (configured : s.native.limits = some limits)
    (captured : event.capturedFleet = some (.connected id)) :
    event = .acceptReady id ∨ event = .recoverReady id := by
  cases step <;> simp [RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at captured
  case acceptReady =>
    cases captured
    exact Or.inl rfl
  case recoverReady =>
    cases captured
    exact Or.inr rfl
  case gap =>
    cases ‹GapControls.Event› <;> simp at captured
    subst_vars
    obtain ⟨_, guard⟩ : ∃ next, Original.permitsNativeGap s (.fleet (.connected id)) next := ⟨_, by assumption⟩
    simp [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, configured] at guard
  all_goals
    subst_vars
    obtain ⟨_, guard⟩ : ∃ next, Original.permitsNativeFleet s (.connected id) next := ⟨_, by assumption⟩
    simp [RuleRunner.Rules.permitsNativeFleet, configured] at guard

private theorem recoveredReadyTicket {s t : RuleRunner.State} {p id}
    (edge : RuleRunner.Step Original s p (.recoverReady id) t) :
    ∃ ticket, s.fleet.pending id ticket ∧ s.fleet.sent id = some () := by
  cases edge
  expose_names
  exact ⟨frame.ticket, live.1, live.2.1⟩

theorem configuredReadyTicket (r : Runner Original) (n id : Nat)
    (configured : (r.state n).native.limits = some limits) (seen : Seen r n (.connected id)) :
    ∃ ticket, (timed (r.state n)).pending id ticket ∧ (timed (r.state n)).sent id = some () := by
  have label := observedReadyCaptured r n id seen
  have edge := r.nativeStepAt n _ rfl (by intro a tag; rw [tag] at label; cases label)
  rw [originalPolicy] at edge
  rcases configuredConnectionLabel edge configured label with direct | recovered
  · rw [direct] at edge
    obtain ⟨ticket, before, sent, _⟩ := edge.readyReceipt.2.2.1
    exact ⟨ticket, before, sent⟩
  · rw [recovered] at edge
    exact recoveredReadyTicket edge

#print axioms configuredReadyTicket

private theorem coreReadyWrites {w next : World} {id : SessionId} {a : Attempt}
    (step : Move w .daemon (.receiveRunning id) next) (before : w.daemon.attempts id = some a) :
    next.daemon.attempts id = some { a with phase := .running } := by
  cases step
  expose_names
  have same := Option.some.inj (intent.symm.trans before)
  subst a
  simp [put]

private theorem connectedAttempt {s t : RuleRunner.State} {p event id}
    (step : RuleRunner.Step Original s p event t)
    (tag : event = .acceptReady id ∨ event = .recoverReady id) :
    ∃ ticket, s.fleet.pending id ticket ∧ t.fleet.results id = some (.running s.fleet.now) ∧
      (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .running⟩ := by
  rcases tag with rfl | rfl <;> cases step
  · expose_names
    refine ⟨ticket, pending, by simp [NativeTiming.acceptReady, put], ?_⟩
    have started := coreReadyWrites receives pending.2.2
    unfold world NativeTiming.acceptReady
    split <;> exact started
  · expose_names
    have pending : s.fleet.pending id frame.ticket := live.1
    refine ⟨frame.ticket, pending, by simp [NativeTiming.acceptReady, put], ?_⟩
    have started := coreReadyWrites receives pending.2.2
    unfold world NativeTiming.acceptReady
    split <;> exact started

/-- A configured successful connection consumes the queued first-turn
grant for the attempt it actually sets running. -/
theorem readyConsumesExecutionStamp (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (id : SessionId) (grant : OpaqueModeDrain.Effect)
    (address : NativeDrain.address grant = (.executionGrant, id))
    (configured : (r.state n).native.limits = some limits)
    (seen : Seen r n (.connected id))
    (known : ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key.issue = issue)
    (queued : ((r.state n).native.drain.rows issue).effects (.executionGrant, id) = some grant) :
    (project r input).effectAt n issue grant := by
  have label := attemptLabel seen (by trivial)
  have edge := r.nativeStepAt n _ rfl (by intro a sender; rw [sender] at label; cases label)
  rw [originalPolicy] at edge
  have accepted := configuredConnectionLabel edge configured label
  obtain ⟨ticket, pending, settle, running⟩ := connectedAttempt edge accepted
  obtain ⟨attempt, found, owns⟩ := known
  have exactAttempt := Option.some.inj (pending.2.2.symm.trans found)
  subst attempt
  change ticket.key.issue = issue at owns
  have consumed : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1)))
      (.connected id) issue (.executionGrant, id) = true := by
    simp [NativeDrain.captureCommit, NativeDrain.world, pending.2.2, settle, running, owns]
  exact capturedFromQueue r input n issue (.connected id) grant
    (by rw [configured]; rfl) label (by rw [address]; exact consumed) (by rw [address]; exact queued)

#print axioms readyConsumesExecutionStamp

theorem sendAppliedHasCapture (r : Runner Original) (n issue id : Nat)
    (seen : Seen r n (.send id))
    (applied : ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key.issue = issue) :
    NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) (.send id) issue (.start, id) = true := by
  obtain ⟨ticket, pending, sent, posted⟩ := sendWrites r n id seen
  obtain ⟨attempt, found, scope⟩ := applied
  have same := Option.some.inj (pending.2.2.symm.trans found)
  subst attempt
  change ticket.key.issue = issue at scope
  simp [NativeDrain.captureCommit, NativeDrain.world, sent, pending.2.2, scope, posted]

theorem readyAppliedHasCapture (r : Runner Original) (n issue id : Nat)
    (configured : (r.state n).native.limits = some limits) (seen : Seen r n (.connected id))
    (applied : ∃ a, (world (r.state n)).daemon.attempts id = some a ∧ a.key.issue = issue) :
    NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n+1))) (.connected id) issue
      (.executionGrant, id) = true := by
  have label := observedReadyCaptured r n id seen
  have edge := r.nativeStepAt n _ rfl (by intro a tag; rw [tag] at label; cases label)
  rw [originalPolicy] at edge
  have accepted := configuredConnectionLabel edge configured label
  obtain ⟨ticket, pending, settle, running⟩ := connectedAttempt edge accepted
  obtain ⟨attempt, found, scope⟩ := applied
  have same := Option.some.inj (pending.2.2.symm.trans found)
  subst attempt
  change ticket.key.issue = issue at scope
  simp [NativeDrain.captureCommit, NativeDrain.world, pending.2.2, settle, running, scope]

#print axioms sendAppliedHasCapture
#print axioms readyAppliedHasCapture

private theorem captureDispositions (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (e : TimedFleet.Event) (i : IssueId) :
    ((s.captureFleet f e t).drain.rows i).dispositions = (s.drain.rows i).dispositions := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapDispositions (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (e : GapControls.Event) (i : IssueId) :
    ((s.captureGap f e t).drain.rows i).dispositions = (s.drain.rows i).dispositions := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · cases e <;> first | rfl | exact captureDispositions _ _ _ _ _

private def Ordinary (d : OpaqueModeDrain.Disposition) : Prop := ∀ generation, d ≠ .grantHandedOver generation

private def KeepsOrdinary (s t : NativeDrain.State) (i : IssueId) : Prop :=
  ∀ addr d, Ordinary d → (t.rows i).dispositions addr = some d → (s.rows i).dispositions addr = some d

private theorem ordinaryFrame {s t : NativeDrain.State} {i : IssueId}
    (same : (t.rows i).dispositions = (s.rows i).dispositions) : KeepsOrdinary s t i := by
  intro addr d _ present
  rwa [same] at present

private theorem handoverKeepsOrdinary (s : NativeDrain.State) (f : TimedFleet.State) (issue i : IssueId)
    (mode : OpaqueModeDrain.Mode) (generation : Nat) :
    KeepsOrdinary s (s.handoverGrants f issue mode generation) i := by
  classical
  intro addr d ordinary found
  by_cases same : i = issue
  · subst i
    by_cases allowed : addr = s.oldGrantAddr f issue addr.2 ∧ s.canHandoverGrant f issue generation addr.2
    · have sameWrite : some (.grantHandedOver generation : OpaqueModeDrain.Disposition) = some d := by
        have stored := (NativeDrain.State.handoverGrantExactly mode allowed.2).2.1
        exact stored.symm.trans ((congrArg (fun a => ((s.handoverGrants f issue mode generation).rows issue).dispositions a)
          allowed.1).symm.trans found)
      exact (ordinary generation (Option.some.inj sameWrite).symm).elim
    · simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, allowed] using found
  · simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same] using found

private theorem attachedDispositions (s : RuleRunner.NativeState) (f : TimedFleet.State) (issue i : IssueId)
    (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    KeepsOrdinary s.drain (s.afterAttachedMode f issue mode event).drain i := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    suffices stable : KeepsOrdinary s.drain (s.drain.switchAttachedGrants f issue mode event) i by
      split <;> exact stable
    cases event <;> simp only [NativeDrain.State.switchAttachedGrants] <;>
      try exact ordinaryFrame rfl <;> try exact handoverKeepsOrdinary _ _ _ _ _ _
    case finishSwitch => exact handoverKeepsOrdinary s.drain f issue i _ mode.epoch
    case abortSwitch =>
      cases mode.phase <;>
        first | exact ordinaryFrame rfl | exact handoverKeepsOrdinary s.drain f issue i _ mode.epoch
  · exact ordinaryFrame rfl

private theorem drainDispositions {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) (i : IssueId) :
    KeepsOrdinary s.native.drain t.native.drain i ∨ ∃ event, e = .drain event := by
  cases step <;> try exact Or.inl (ordinaryFrame rfl)
  case mode => exact Or.inl (attachedDispositions _ _ _ _ _ _)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact Or.inl (ordinaryFrame rfl)
  case gap => exact Or.inl (ordinaryFrame (gapDispositions _ _ _ _ _))
  case drain => exact Or.inr ⟨_, rfl⟩
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact Or.inl (ordinaryFrame rfl)
  all_goals exact Or.inl (ordinaryFrame (captureDispositions _ _ _ _ _))

private theorem exactWrite {s : NativeDrain.State} {i j : IssueId} {a address : NativeDrain.Addr}
    {d disposition : OpaqueModeDrain.Disposition} {after : Table NativeDrain.Addr OpaqueModeDrain.Disposition}
    (frames : ∀ queried, after queried =
      if j = i ∧ queried = address then some disposition else (s.rows j).dispositions queried)
    (present : after a = some d) (different : (s.rows j).dispositions a ≠ some d) :
    j = i ∧ a = address ∧ d = disposition := by
  rw [frames] at present
  split at present
  · rename_i matched
    exact ⟨matched.1, matched.2, (Option.some.inj present).symm⟩
  · exact (different present).elim

private def DisposedAt (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (addr : NativeDrain.Addr) (d : OpaqueModeDrain.Disposition) : Prop :=
  let b := project r input
  (b.modeLedger n issue).nativeDispositions addr = none ∧
  ∃ effect, (b.modeLedger n issue).effects addr = some effect ∧
  match d with
  | .completed => ∃ stamp, (b.modeLedger n issue).receipts addr = some stamp ∧ stamp < (b.modeLedger n issue).epoch
  | .cancelled => (b.modeLedger n issue).receipts addr = none ∧
      (effect.kind = .start →
        (∃ id ticket, id = effect.id ∧ PendingStart (r.state n) id ticket ∧ ticket.key.issue = issue) →
        b.cancelledStart n effect.id)
  | .transferred dl => (b.modeLedger n issue).receipts addr = none ∧
      ∃ obligation owed, b.drainTransfer n issue addr obligation ∧
        (world (r.state n)).dispatch.obligations obligation = none ∧
        (world (r.state (n+1))).dispatch.obligations obligation = some owed ∧ owed.key.issue = issue ∧
        dl = ((r.state n).native.drain.transferTime (timed (r.state n)) owed.key effect).clock ∧
        (∀ deadline, dl = some deadline → owed.deadline = deadline)
  | .grantHandedOver _ => False

private def DrainDispositionData (s : NativeDrain.State) (f g : TimedFleet.State)
    (event : NativeDrain.Event) (issue : IssueId) (addr : NativeDrain.Addr) (d : OpaqueModeDrain.Disposition) : Prop :=
  (s.rows issue).dispositions addr = none ∧
  ∃ effect, (s.rows issue).effects addr = some effect ∧
  match d with
  | .completed => ∃ stamp, (s.rows issue).receipts addr = some stamp ∧ stamp < (s.ledger f issue).epoch
  | .cancelled => (s.rows issue).receipts addr = none ∧
      (effect.kind = .start →
        (∃ ticket, f.pending effect.id ticket ∧ ticket.key.issue = issue) →
        event = .cancelStart issue effect.id)
  | .transferred dl => (s.rows issue).receipts addr = none ∧
      ∃ id owed, event = .transfer issue addr id ∧
        (NativeDrain.world f).dispatch.obligations id = none ∧
        (NativeDrain.world g).dispatch.obligations id = some owed ∧ owed.key.issue = issue ∧
        dl = (s.transferTime f owed.key effect).clock ∧
        (∀ deadline, dl = some deadline → owed.deadline = deadline)
  | .grantHandedOver _ => False

private theorem transferDeadlineMatches {time : NativeDrain.TransferTime} {due deadline : Nat}
    (allowed : time.permits due) (recorded : time.clock = some deadline) : due = deadline := by
  cases time with
  | owed => exact allowed.trans (Option.some.inj recorded)
  | deadlineOnly => exact allowed.trans (Option.some.inj recorded)
  | untimed => cases recorded
  | unavailable => cases recorded

private theorem nativeDispositionData {s t : NativeDrain.State} {f g p event}
    (edge : NativeDrain.Step s f p event t g) (issue : IssueId) (addr : NativeDrain.Addr)
    (d : OpaqueModeDrain.Disposition)
    (ordinary : Ordinary d)
    (present : (t.rows issue).dispositions addr = some d)
    (different : (s.rows issue).dispositions addr ≠ some d) :
    DrainDispositionData s f g event issue addr d := by
  cases edge <;> try exact (different present).elim
  case finishSwitch =>
    exact (different (handoverKeepsOrdinary _ _ _ _ _ _ addr d ordinary present)).elim
  case abortSwitch =>
    exact (different (handoverKeepsOrdinary _ _ _ _ _ _ addr d ordinary present)).elim
  case authorizeStartCancellation =>
    expose_names
    apply (different ?_).elim
    by_cases same : issue = i <;> simpa [NativeDrain.State.setRows, same] using present
  case complete =>
    expose_names
    obtain ⟨sameIssue, sameAddr, sameValue⟩ := exactWrite (s := s) (i := i) (j := issue) (address := a)
      (disposition := .completed)
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    subst issue; subst addr; subst d
    exact ⟨openRow.2.2.1, effect, openRow.1, _, by assumption, by assumption⟩
  case cancel =>
    expose_names
    obtain ⟨sameIssue, sameAddr, sameValue⟩ := exactWrite (s := s) (i := i) (j := issue) (address := a)
      (disposition := .cancelled)
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    subst issue; subst addr; subst d
    refine ⟨openRow.1.2.2.1, effect, openRow.1.1, openRow.2, ?_⟩
    rintro kind ⟨ticket, pending, owned⟩
    have atKind : a.1 = effect.kind := (congrArg Prod.fst openRow.1.2.1).symm
    have atId : effect.id = a.2 := congrArg Prod.snd openRow.1.2.1
    rw [atId] at pending
    exact (noLiveStart (Or.inl (atKind.trans kind)) ticket pending owned).elim
  case cancelStart =>
    expose_names
    obtain ⟨sameIssue, sameAddr, sameValue⟩ := exactWrite (s := s) (i := i) (j := issue) (address := (.start, id))
      (disposition := .cancelled)
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    subst issue; subst addr; subst d
    refine ⟨openRow.1.2.2.1, effect, openRow.1.1, openRow.2, ?_⟩
    intro _ _
    exact congrArg (NativeDrain.Event.cancelStart i) (congrArg Prod.snd openRow.1.2.1).symm
  case transfer =>
    expose_names
    obtain ⟨sameIssue, sameAddr, sameValue⟩ := exactWrite (s := s) (i := i) (j := issue) (address := a)
      (disposition := .transferred (s.transferTime f (x.key i) effect).clock)
      (fun queried => by
        by_cases same : issue = i <;> simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, same]) present different
    subst issue; subst addr; subst d
    let time := s.transferTime f (x.key i) effect
    let obligation : OwedRecord := ⟨x.key i, time.since f.now, due⟩
    exact ⟨openRow.1.2.2.1, effect, openRow.1.1, openRow.2, id, obligation, rfl, fresh,
      by simp [NativeDrain.writeObligation, NativeDrain.world, put, obligation, time], rfl, rfl,
      fun _ kept => transferDeadlineMatches clock kept⟩

theorem nativeDispositionSafety (r : Runner Original) (input : InputTrace) (n issue : Nat)
    (addr : NativeDrain.Addr) (d : OpaqueModeDrain.Disposition)
    (ordinary : Ordinary d)
    (configured : (r.state n).native.limits.isSome = true)
    (present : ((project r input).modeLedger (n+1) issue).nativeDispositions addr = some d)
    (different : ((project r input).modeLedger n issue).nativeDispositions addr ≠ some d) :
    DisposedAt r input n issue addr d := by
  have step := r.nativeStepAt n _ rfl (by
    intro a sender
    have tag := (r.senderLabelAt n a).mpr sender
    have pure := ((r.senderMoveAt n a).mp tag).2.1
    have same : ((project r input).modeLedger (n+1) issue).nativeDispositions addr =
        ((project r input).modeLedger n issue).nativeDispositions addr := by
      change (ProjectedModeLedger r (n+1) issue).nativeDispositions addr =
        (ProjectedModeLedger r n issue).nativeDispositions addr
      simp [ProjectedModeLedger, configured, pure]
    exact different (same.symm.trans present))
  have remains : (r.state (n+1)).native.limits.isSome = true := by rw [step.keepsLimits]; exact configured
  have actual : ((r.state (n+1)).native.drain.rows issue).dispositions addr = some d := by
    simpa [project, ProjectedModeLedger, remains, NativeDrain.State.ledger] using present
  have fresh : ((r.state n).native.drain.rows issue).dispositions addr ≠ some d := by
    simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using different
  rcases drainDispositions step issue with stable | ⟨event, label⟩
  · exact (fresh (stable addr d ordinary actual)).elim
  · have native := (r.nativeStepAt n _ label (by intro a bad; cases bad)).drainEffect
    have data := nativeDispositionData native issue addr d ordinary actual fresh
    obtain ⟨unused, effect, known, detail⟩ := data
    refine ⟨by simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using unused, effect,
      by simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using known, ?_⟩
    cases d with
    | completed =>
      obtain ⟨stamp, seen, earlier⟩ := detail
      exact ⟨stamp, by simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using seen,
        by simpa [project, ProjectedModeLedger, configured] using earlier⟩
    | cancelled =>
      refine ⟨by simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using detail.1, ?_⟩
      rintro kind ⟨id, ticket, rfl, pending, exactIssue⟩
      have earlier := detail.2 kind ⟨ticket, ⟨pending.1, pending.2.2.1, pending.2.2.2⟩, exactIssue⟩
      exact ⟨issue, label.trans (congrArg RuleRunner.Event.drain earlier)⟩
    | transferred dl =>
      obtain ⟨missing, id, owed, transfer, unused, committed, exactIssue, deadline, kept⟩ := detail
      exact ⟨by simpa [project, ProjectedModeLedger, configured, NativeDrain.State.ledger] using missing,
        id, owed, label.trans (congrArg RuleRunner.Event.drain transfer), unused, committed, exactIssue, deadline, kept⟩
    | grantHandedOver generation => exact (ordinary generation rfl).elim

#print axioms nativeDispositionSafety

#print axioms attachedCommitFence
#print axioms attachedFinishFence
#print axioms attachedDisposition
#print axioms capturedModeFence

end Engine.V7.Contracts.Ownership
