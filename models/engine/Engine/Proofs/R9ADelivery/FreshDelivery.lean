import Engine.Proofs.R9ADelivery.FreshReady
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.Ownership.Mode
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9ADelivery.FirstFence
import Engine.Proofs.R9ADelivery.ExecutionHistory
import Engine.Proofs.R9.NativeRowProvenance
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.Outbox.LiveQuiet
import Engine.Proofs.Outbox.ReceiptEpoch
import Engine.Proofs.R9ADelivery.LiveDelivery
import Engine.Proofs.R9A.StartService
import Engine.Proofs.R9.WakePendingResult

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem capturedSend {event : RuleRunner.Event} {id : SessionId}
    (seen : timedEvent event = some (.send id)) : event.capturedFleet = some (.send id) := by
  cases event <;> try exact seen
  case dutyInput duty _ => cases duty <;> cases seen
  case duties actual =>
    cases actual <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen

private theorem exactSendQueue (r : Runner Original) (n id old : Nat) (ticket : StartClock)
    (known : (timed (r.state n)).starts id = some ticket) (sent : StartSent r n id ticket.key)
    (queued : ((r.state n).native.drain.rows ticket.key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩) :
    NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n)) (timed (r.state (n + 1)))
      (.send id) ticket.key.issue (.executionGrant, id) = some ⟨id, .executionGrant, .a2, old⟩ := by
  obtain ⟨actual, pending, _, _⟩ := Ownership.sendWrites r n id sent.1
  have same := Option.some.inj (pending.1.symm.trans known)
  subst actual
  have found : (NativeDrain.world (timed (r.state n))).daemon.attempts id =
      some ⟨ticket.key, ticket.role, .pending⟩ := pending.2.2
  simp [NativeDrain.captureQueue, found, queued, sent.2.1]

/-- A composed send queues the execution grant under the exact stamp
of the pending intent. It does not borrow the reservation's grant stamp
or the epoch of a later ready receipt. -/
theorem freshSendQueuesExactExecutionGrant (r : Runner Original) (n id old : Nat) (ticket : StartClock)
    (config : (r.state n).native.limits.isSome = true)
    (known : (timed (r.state n)).starts id = some ticket)
    (sent : StartSent r n id ticket.key)
    (queued : ((r.state n).native.drain.rows ticket.key.issue).effects (.start, id) =
      some ⟨id, .start, .a2, old⟩) :
    ((r.state (n + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩ := by
  have captured := exactSendQueue r n id old ticket known sent queued
  have label := capturedSend sent.1
  have edge := r.nativeStepAt n _ rfl (by
    intro action impossible
    rw [impossible] at label
    cases label)
  rw [(edge.captureEdge config label).2.1]
  change (NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n))
    (timed (r.state (n + 1))) (.send id) ticket.key.issue (.executionGrant, id)).orElse _ = _
  rw [captured] <;> rfl

private theorem freshSendStartsUndisposed (r : Runner Original) (boot : Boots r) (n id old : Nat) (ticket : StartClock)
    (config : (r.state n).native.limits.isSome = true)
    (known : (timed (r.state n)).starts id = some ticket) (sent : StartSent r n id ticket.key)
    (queued : ((r.state n).native.drain.rows ticket.key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩) :
    ((r.state (n + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none := by
  have captured := exactSendQueue r n id old ticket known sent queued
  have label := capturedSend sent.1
  have edge := r.nativeStepAt n _ rfl (by intro _ impossible; rw [impossible] at label; cases label)
  have frame := edge.captureEdge config label
  have vacant := (frame.1.2.1 ticket.key.issue (.executionGrant, id) _ captured).2.1
  have absent := (R9.nativeRowsHaveProvenance r boot n ticket.key.issue (.executionGrant, id) vacant).2
  rw [frame.2.1]
  exact absent

#print axioms freshSendQueuesExactExecutionGrant

private theorem configuredFromCausal (r : Runner Original) (input : InputTrace)
    (causal : CausalInputs r input) (n : Nat) : (r.state n).native.limits = some input.limits := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact (r.configurationIsImmutable n).trans configured

private theorem noCancelSentTicket (r : Runner Original) (input : InputTrace) {send m id : Nat}
    {key : EscalationKey} (before : send < m) (sent : StartSent r send id key) :
    ¬ (project r input).cancelledStart m id := by
  rintro ⟨issue, taken⟩
  have step := r.nativeStepAt m _ taken (by intro _ h; cases h)
  have unsent := step.drainEffect.cancelledStartUnsent
  have persists := R9A.sentBitPersists r (send + 1) id sent.2.1 m (Nat.succ_le_of_lt before)
  cases unsent.symm.trans persists

/-- An available ready frame either establishes authority on its own sent architect
or resolves on a real invalidation of that ticket. An unsent-start cancellation
cannot excuse a sent frame. -/
theorem freshReadyConnectsOrInvalidates (r : Runner Original) (input : InputTrace)
    (causal : CausalInputs r input) {send id : Nat} {ticket : StartClock}
    (service : ReadyFrameService r (project r input)) (ticketRole : ticket.role = .architect)
    (available : RuntimeAvailable r (project r input) send id ticket) :
    ∃ m > send,
      (Seen r m (.connected id) ∧ (world (r.state (m + 1))).currentArchitect ticket.key id) ∨
      ¬ (timed (r.state m)).current ticket.key ∨
      ∃ row, (world (r.state m)).dispatch.issues ticket.key.issue = some row ∧
        row.modeEpoch ≠ (project r input).attemptMode id := by
  obtain ⟨arrival, m, afterSend, afterArrival, resolution, _⟩ := availableReadyResolution service available
  have later := Nat.lt_of_lt_of_le afterSend afterArrival
  refine ⟨m, later, ?_⟩
  rcases resolution with ready | (runChanged | modeChanged | cancelled)
  · have atM := R9A.startTicketPersists r send id ticket available.1 m (Nat.le_of_lt later)
    exact Or.inl ⟨ready, configuredConnectionMakesExactArchitect r m id input.limits
      (configuredFromCausal r input causal m) ticket atM ticketRole ready⟩
  · exact Or.inr (Or.inl runChanged)
  · exact Or.inr (Or.inr modeChanged)
  · exact (noCancelSentTicket r input later available.2.1 cancelled).elim

/-- Losing the issue run is already a delivery outcome. The remaining
invalidation to classify is the exact ready ticket's mode change. -/
theorem freshReadyOutcomeOrModeChange (r : Runner Original) (input : InputTrace)
    (causal : CausalInputs r input) {n send id : Nat} {ticket : StartClock} {duty : DutyId}
    (first : FirstExecutable r n ticket.key duty) (after : n ≤ send)
    (service : ReadyFrameService r (project r input)) (ticketRole : ticket.role = .architect)
    (available : RuntimeAvailable r (project r input) send id ticket) :
    DeliveryOutcome r (project r input) n ticket.key duty ∨
      ∃ m > send,
        (Seen r m (.connected id) ∧ (world (r.state (m + 1))).currentArchitect ticket.key id) ∨
        ∃ row, (world (r.state m)).dispatch.issues ticket.key.issue = some row ∧
          row.modeEpoch ≠ (project r input).attemptMode id := by
  obtain ⟨m, later, accepts | replaced | different⟩ :=
    freshReadyConnectsOrInvalidates r input causal service ticketRole available
  · exact Or.inr ⟨m, later, Or.inl accepts⟩
  · have replacement : ∃ k ≥ n, IssueReplaced r k ticket.key := by
      apply Classical.byContradiction
      intro absent
      have unchanged (k : Nat) (atLeast : n ≤ k) : ¬ IssueReplaced r k ticket.key :=
        fun changed => absent ⟨k, atLeast, changed⟩
      exact replaced (R9A.noReplacementKeepsCurrent r n ticket.key first.1.2.1 unchanged m (by omega))
    obtain ⟨k, atLeast, changed⟩ := replacement
    exact Or.inl (Or.inr ⟨k, atLeast, Or.inr (Or.inl changed)⟩)
  · exact Or.inr ⟨m, later, Or.inr different⟩

#print axioms freshReadyOutcomeOrModeChange

private theorem writtenDrainDisposition {r : Runner Original} {m issue address}
    (taken : r.event m = .drain (.cancel issue address) ∨
      r.event m = .drain (.complete issue address) ∨
      ∃ successor, r.event m = .drain (.transfer issue address successor)) :
    ∃ result, ((r.state (m + 1)).native.drain.rows issue).dispositions address = some result := by
  rcases taken with cancelled | completed | ⟨successor, transferred⟩
  · have edge := (r.nativeStepAt m _ cancelled (by intro a h; cases h)).drainEffect
    exact ⟨.cancelled, edge.cancelWithoutPending.2.2.2.2⟩
  · have edge := (r.nativeStepAt m _ completed (by intro a h; cases h)).drainEffect
    exact ⟨.completed, edge.completedExactly.2.2.2⟩
  · have edge := (r.nativeStepAt m _ transferred (by intro a h; cases h)).drainEffect
    obtain ⟨_, _, _, _, _, _, _, _, settled, _⟩ := edge.transferredExactly
    exact ⟨_, settled⟩

/-- Pair the exact duty classification with a real disposition of the
runtime execution grant under that duty's same fence. A proposal or a
disposition for a different attempt cannot supply the execution half. -/
theorem freshPairedSwitchExit {r : Runner Original} {n send id old fence m : Nat}
    {key : EscalationKey} {duty : DutyId}
    (dutyDisposed : DutyModeDispositionAt r n key duty old fence)
    (priorSend : send < fence) (afterFence : fence < m)
    (sentStamp : ((r.state (send + 1)).native.drain.rows key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩)
    (sameDrain : DutyDrainAt (r.state m) key.issue old)
    (selected : NativeDispositionSelects key.issue (old + 1) (.executionGrant, id)
      ⟨id, .executionGrant, .a2, old⟩ (r.state m) (r.event m)) :
    ∃ old fence, DutyModeDispositionAt r n key duty old fence ∧ SentAttemptModeDisposition r send key id old fence := by
  obtain ⟨_, _, present, openGrant, label⟩ := selected
  obtain ⟨record, stored⟩ := writtenDrainDisposition label
  exact ⟨old, fence, dutyDisposed, priorSend, dutyDisposed.1, sentStamp,
    m, afterFence, record, sameDrain, present, openGrant, stored, label⟩

/-- When the exact old execution grant is offered repeatedly in its drain,
the existing Dispatch selector records its disposition. The duty arm and
the grant arm use the same issue, old epoch and fence. -/
theorem recurringFreshExecutionGrantSettles {r : Runner Original} {n send id old fence : Nat}
    {key : EscalationKey} {duty : DutyId}
    (dispatch : DispatchService r)
    (dutyDisposed : DutyModeDispositionAt r n key duty old fence) (sentBefore : send < fence)
    (sentStamp : ((r.state (send + 1)).native.drain.rows key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩)
    (scope : ∀ m > fence, NativeDispositionSelects key.issue (old + 1) (.executionGrant, id)
      ⟨id, .executionGrant, .a2, old⟩ (r.state m) (r.event m) → DutyDrainAt (r.state m) key.issue old)
    (repeats : ∀ k > fence, ∃ m ≥ k, ∃ event t,
      NativeDispositionSelects key.issue (old + 1) (.executionGrant, id)
        ⟨id, .executionGrant, .a2, old⟩ (r.state m) event ∧
      RuleRunner.Step Original (r.state m) .dispatch event t ∧
      RuleRunner.NativeUrgency.permits Original (r.state m) event) :
    ∃ old fence, DutyModeDispositionAt r n key duty old fence ∧ SentAttemptModeDisposition r send key id old fence := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, exactService, _⟩ := dispatch
  obtain ⟨m, after, _, selected⟩ := exactService.1 key.issue (old + 1) (.executionGrant, id)
    ⟨id, .executionGrant, .a2, old⟩ (fence + 1) (by
      intro k bound
      obtain ⟨t, later, event, next, chosen, step, urgent⟩ := repeats k (by omega)
      have uniform : r.policy t = Original := by simp [Runner.policy]
      exact ⟨t, later, event, next, chosen, uniform.symm ▸ step, uniform.symm ▸ urgent⟩)
  have later : fence < m := by omega
  exact freshPairedSwitchExit dutyDisposed sentBefore later sentStamp (scope m later selected) selected

#print axioms recurringFreshExecutionGrantSettles

/-- On a quiet, working drain sample the selected old execution-grant
row offers a real completion if it has a receipt, and a real cancellation
otherwise. It cannot be confused with the independently addressed start
or admission grant. -/
theorem exactExecutionGrantOffered (s : RuleRunner.State) (issue id old : Nat)
    (draining : DutyDrainAt s issue old)
    (up : (s.native.drain.ledger s.fleet issue).process ≠ .crashed)
    (quiet : s.native.pendingInput = none) (keeps : s.keepsMode s.fleet)
    (noPending : ∀ ticket, ¬ s.fleet.pending id ticket)
    (present : (s.native.drain.rows issue).effects (.executionGrant, id) = some ⟨id, .executionGrant, .a2, old⟩)
    (undisposed : (s.native.drain.rows issue).dispositions (.executionGrant, id) = none)
    (receiptEpoch : ∀ stamp, (s.native.drain.rows issue).receipts (.executionGrant, id) = some stamp → stamp = old) :
    ∃ event next, NativeDispositionSelects issue (old + 1) (.executionGrant, id)
      ⟨id, .executionGrant, .a2, old⟩ s event ∧
      RuleRunner.Step Original s .dispatch event next ∧ RuleRunner.NativeUrgency.permits Original s event := by
  let addr : NativeDrain.Addr := (.executionGrant, id)
  let effect : OpaqueModeDrain.Effect := ⟨id, .executionGrant, .a2, old⟩
  obtain ⟨epoch, target, phase⟩ := draining
  have inDrain : NativeDrain.InDrain s.native.drain s.fleet issue := ⟨up, .a2, target, phase⟩
  have opened : NativeDrain.Open s.native.drain issue addr effect :=
    ⟨present, rfl, undisposed, by intro impossible; cases impossible⟩
  have normal (event : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s event :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  cases seen : (s.native.drain.rows issue).receipts addr with
  | none =>
    let event : NativeDrain.Event := .cancel issue addr
    have native := NativeDrain.Step.cancel s.native.drain s.fleet issue addr effect inDrain ⟨opened, seen⟩
      (fun _ ticket pending => (noPending ticket pending).elim) (by intro _ h; cases h)
    exact ⟨.drain event, _, ⟨⟨.a2, target, phase⟩, epoch, present, undisposed, Or.inl rfl⟩,
      .drain s rfl native keeps (Or.inr (Or.inl rfl)) trivial, normal _⟩
  | some stamp =>
    let event : NativeDrain.Event := .complete issue addr
    have before : stamp < (s.native.drain.ledger s.fleet issue).epoch := by
      rw [receiptEpoch stamp seen, epoch]
      exact Nat.lt_succ_self _
    have native := NativeDrain.Step.complete s.native.drain s.fleet issue addr effect stamp inDrain opened seen before
    exact ⟨.drain event, _, ⟨⟨.a2, target, phase⟩, epoch, present, undisposed, Or.inr (Or.inl rfl)⟩,
      .drain s rfl native keeps (Or.inr (Or.inl rfl)) trivial, normal _⟩

#print axioms exactExecutionGrantOffered

#print axioms freshPairedSwitchExit

#print axioms freshReadyConnectsOrInvalidates

private def AuthoredStartLabel (key : EscalationKey) (id : SessionId) (e : TimedFleet.Event) : Prop :=
  e = .start key id ∨ e = .worker key id

private theorem capturedStartLabel {event : RuleRunner.Event} {e : TimedFleet.Event} {key id}
    (seen : timedEvent event = some e) (selected : AuthoredStartLabel key id e) :
    event.capturedFleet = some e := by
  rcases selected with rfl | rfl <;> cases event <;> try exact seen
  all_goals first
    | cases ‹NativeDuties.Duty› <;> cases seen
    | cases ‹NativeDuties.Event› <;> try cases seen
      cases ‹NativeDuties.Duty› <;> cases seen

private theorem nativeAuthoringGuard {s : RuleRunner.State} {t : TimedFleet.State} {e key id limits}
    (configured : s.native.limits = some limits) (selected : AuthoredStartLabel key id e)
    (gate : Original.permitsNativeFleet s e t) : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key := by
  rcases selected with rfl | rfl
  all_goals
    have auth : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∨ Original.authorsForeignStart = true :=
      (show _ ∧ _ ∧ _ ∧ (_ ∨ _) ∧ _ from
        (by simpa only [RuleRunner.Rules.permitsNativeFleet, configured] using gate)).2.2.2.1
    exact auth.resolve_right (by decide)

private theorem capturedAuthorIsNative {s t : RuleRunner.State} {p event e key id limits}
    (configured : s.native.limits = some limits)
    (step : RuleRunner.Step Original s p event t)
    (label : event.capturedFleet = some e) (selected : AuthoredStartLabel key id e) :
    RuleRunner.nativeDeciderOwns s.native.drain s.fleet key := by
  cases step <;> try solve | cases label <;> contradiction
  case fleet =>
    have original := Option.some.inj label
    subst e
    exact nativeAuthoringGuard configured selected (by assumption)
  case gap =>
    cases ‹GapControls.Event› <;> try contradiction
    have original := Option.some.inj label
    subst e
    expose_names
    have gate := native
    simp only [RuleRunner.Rules.permitsNativeGap, configured] at gate
    exact nativeAuthoringGuard configured selected gate
  case admission =>
    have original := Option.some.inj label
    subst e
    exact nativeAuthoringGuard configured selected (by assumption)
  case parent =>
    have original := Option.some.inj label
    subst e
    exact nativeAuthoringGuard configured selected (by assumption)
  all_goals
    rcases selected with rfl | rfl <;> cases label

/-- A stored ticket keeps the stamp of its actual native authoring edge.
The row at that edge supplies the lower bound on any later mode epoch. -/
theorem storedTicketHasOwnedNativeStamp (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (sample id : Nat) (ticket : StartClock)
    (stored : (timed (r.state sample)).starts id = some ticket) :
    ∃ authored < sample, ∃ row,
      (world (r.state authored)).dispatch.issues ticket.key.issue = some row ∧
      RuleRunner.nativeDeciderOwns (r.state authored).native.drain (timed (r.state authored)) ticket.key ∧
      StartWritten r authored id ticket ∧
      ((r.state authored).native.drain.rows ticket.key.issue).effects (.start, id) = none ∧
      ((r.state (authored + 1)).native.drain.rows ticket.key.issue).effects (.start, id) =
        some ⟨id, .start, .a2, row.modeEpoch⟩ ∧
      row.modeEpoch = (project r input).attemptMode id ∧
      ((r.state sample).native.drain.rows ticket.key.issue).effects (.start, id) =
        some ⟨id, .start, .a2, row.modeEpoch⟩ := by
  obtain ⟨authored, earlier, written⟩ := R9A.startTicketOrigin r boot sample id ticket stored
  have config := configuredFromCausal r input causal authored
  have enabled : (r.state authored).native.limits.isSome = true := by rw [config]; rfl
  have chosen := R9A.startWrittenHasLabel r authored id ticket written
  obtain ⟨row, found, stamp⟩ := Ownership.writtenStartHasStamp r authored id ticket enabled written chosen
  obtain ⟨e, label, selection⟩ : ∃ e, (r.event authored).capturedFleet = some e ∧
      AuthoredStartLabel ticket.key id e := by
    rcases chosen with regular | worker
    · exact ⟨_, capturedStartLabel regular (Or.inl rfl), Or.inl rfl⟩
    · exact ⟨_, capturedStartLabel worker (Or.inr rfl), Or.inr rfl⟩
  have edge := r.nativeStepAt authored _ rfl (by intro _ sender; rw [sender] at label; cases label)
  have uniform : r.policy authored = Original := by simp [Runner.policy]
  rw [uniform] at edge
  have owns := capturedAuthorIsNative config edge label selection
  have authorMode := owns
  obtain ⟨current, shown, _, mode, _⟩ := authorMode
  have identity := Option.some.inj (shown.symm.trans found)
  subst current
  have typed : NativeDrain.issueMode row = .a2 := by simp [NativeDrain.issueMode, mode]
  have queued : NativeDrain.captureQueue (r.state authored).native.drain
      (timed (r.state authored)) (timed (r.state (authored + 1))) e ticket.key.issue (.start, id) =
        some ⟨id, .start, .a2, row.modeEpoch⟩ := by
    rcases selection with rfl | rfl <;>
      change (if decide (id = id ∧ ticket.key.issue = ticket.key.issue ∧
          (timed (r.state authored)).starts id = none) &&
        ((timed (r.state (authored + 1))).starts id).any (fun t => decide (t.key = ticket.key)) then
        ((world (r.state authored)).dispatch.issues ticket.key.issue).map
          (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
    all_goals simp [found, written.1, written.2.1, typed]
  have fresh := ((edge.captureEdge enabled label).1.2.1 ticket.key.issue (.start, id) _ queued).2.1
  rw [typed] at stamp
  have saved := R9.queuedEffectPersists r (authored + 1) ticket.key.issue (.start, id)
    ⟨id, .start, .a2, row.modeEpoch⟩ stamp sample (Nat.succ_le_of_lt earlier)
  have boundaryStamp := Ownership.projectedAuthorStamp r input authored id ticket row written found
    (fun j other recorded => (R9A.startWrittenUnique r authored j id ticket other written recorded).1.symm)
  exact ⟨authored, earlier, row, found, owns, written, fresh, stamp, boundaryStamp.symm, saved⟩

#print axioms storedTicketHasOwnedNativeStamp

theorem storedTicketHasNativeStamp (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (sample id : Nat) (ticket : StartClock)
    (stored : (timed (r.state sample)).starts id = some ticket) :
    ∃ authored < sample, ∃ row,
      (world (r.state authored)).dispatch.issues ticket.key.issue = some row ∧
      row.modeEpoch = (project r input).attemptMode id ∧
      ((r.state sample).native.drain.rows ticket.key.issue).effects (.start, id) =
        some ⟨id, .start, .a2, row.modeEpoch⟩ := by
  obtain ⟨authored, earlier, row, found, _, _, _, _, stamp, saved⟩ :=
    storedTicketHasOwnedNativeStamp r input boot causal sample id ticket stored
  exact ⟨authored, earlier, row, found, stamp, saved⟩

#print axioms storedTicketHasNativeStamp

/-- Native send queues the original start stamp at its own execution
address. An admission grant generation cannot supply that stamp. -/
theorem sentAttemptUsesOwnedMode (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (send id : Nat) (ticket : StartClock)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key) :
    ∃ old, old = (project r input).attemptMode id ∧
      ((r.state send).native.drain.rows ticket.key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩ ∧
      ((r.state (send + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
        some ⟨id, .executionGrant, .a2, old⟩ := by
  obtain ⟨_, _, row, _, projected, stamped⟩ := storedTicketHasNativeStamp r input boot causal send id ticket stored
  have config : (r.state send).native.limits.isSome = true := by
    rw [configuredFromCausal r input causal send]
    rfl
  exact ⟨row.modeEpoch, projected, stamped,
    freshSendQueuesExactExecutionGrant r send id row.modeEpoch ticket config stored sent stamped⟩

#print axioms sentAttemptUsesOwnedMode

private theorem nativeStartEffectKeepsWindow (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits)
    (n issue id old : Nat) (kind : OpaqueModeDrain.Kind) (e : TimedFleet.Event)
    (notGrant : ∀ generation, kind ≠ .admissionGrant generation)
    (label : (r.event n).capturedFleet = some e)
    (effect : ((r.state n).native.drain.rows issue).effects (kind, id) = some ⟨id, kind, .a2, old⟩)
    (consumed : NativeDrain.captureCommit (timed (r.state n)) (timed (r.state (n + 1))) e issue (kind, id) = true) :
    NativeWindowAt (r.state (n + 1)) issue old ∧
    ((r.state (n + 1)).native.drain.rows issue).dispositions (kind, id) = none ∧
    (∀ row, (world (r.state (n + 1))).dispatch.issues issue = some row → row.stepless = true) := by
  have config := (r.configurationIsImmutable n).trans configured
  have enabled : (r.state n).native.limits.isSome = true := by rw [config]; rfl
  have edge := r.nativeStepAt n _ rfl (by intro _ sender; rw [sender] at label; cases label)
  have uniform : r.policy n = Original := by simp [Runner.policy]
  rw [uniform] at edge
  have frame := edge.captureEdge enabled label
  have gate := frame.1
  obtain ⟨row, found, normal, _, unsettled, _⟩ := (gate.2.2 issue (kind, id) consumed).1 _ effect
  have active := normal.resolve_right (by intro mutant; cases mutant.1)
  obtain ⟨after, published, same, keptMode⟩ := gate.1 issue row found
  have window := (R9.composedWindow configured (kind, id) .a2 notGrant active.2.1 found published same).1
  have nativeRow : row.stepless = true := by
    have mode := active.2.2.2.2
    unfold NativeDrain.issueMode at mode
    split at mode
    · assumption
    · cases mode
  refine ⟨⟨⟨after, published, same.trans active.2.2.2.1⟩, window.1.trans active.2.1,
    window.2.1.trans active.2.2.1⟩, ?_, ?_⟩
  · rw [frame.2.1]
    exact unsettled
  · intro observed saved
    have eq := Option.some.inj (published.symm.trans saved)
    subst observed
    exact keptMode.trans nativeRow

/-- A mode invalidation of a sent architect ticket traces to an actual
intervening fence of that ticket's native generation. The exact sent
execution grant is still addressable when the fence takes effect. -/
theorem freshReadyOrExactNativeFence (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) {n send id : Nat} {ticket : StartClock} {duty : DutyId}
    (first : FirstExecutable r n ticket.key duty) (after : n ≤ send)
    (service : ReadyFrameService r (project r input)) (ticketRole : ticket.role = .architect)
    (available : RuntimeAvailable r (project r input) send id ticket) :
    DeliveryOutcome r (project r input) n ticket.key duty ∨
      (∃ m > send, Seen r m (.connected id) ∧ (world (r.state (m + 1))).currentArchitect ticket.key id) ∨
      ∃ old fence target, send < fence ∧ IssueFenceAt r ticket.key.issue old fence .a2 target ∧
        ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) ticket.key.issue).epoch = old + 1 ∧
        ((r.state fence).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
          some ⟨id, .executionGrant, .a2, old⟩ ∧
        ((r.state (fence + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none := by
  rcases freshReadyOutcomeOrModeChange r input causal first after service ticketRole available with outcome | ⟨m, later, settled⟩
  · exact Or.inl outcome
  rcases settled with accepts | ⟨row, rowAt, changed⟩
  · exact Or.inr (Or.inl ⟨m, later, accepts⟩)
  obtain ⟨old, authorMode, queued, execution⟩ := sentAttemptUsesOwnedMode r input boot causal send id ticket available.1 available.2.1
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  obtain ⟨actual, pending, _, _⟩ := Ownership.sendWrites r send id available.2.1.1
  have same := Option.some.inj (pending.1.symm.trans available.1)
  subst actual
  have consumed := Ownership.sendAppliedHasCapture r send ticket.key.issue id available.2.1.1 ⟨_, pending.2.2, rfl⟩
  have window := nativeStartEffectKeepsWindow r configured send ticket.key.issue id old .start (.send id)
    (by intro _ h; cases h) (Ownership.observedSendCaptured r send id available.2.1.1) queued consumed
  rw [← authorMode] at changed
  obtain ⟨fence, lower, _, prefixWindow, target, exactFence, next⟩ :=
    firstFenceWithStableNativePrefix r configured (send + 1) m ticket.key.issue old (Nat.succ_le_of_lt later)
      window.1 ⟨row, rowAt, changed⟩
  exact Or.inr (Or.inr ⟨old, fence, target, lower, exactFence, next,
    R9.queuedEffectPersists r (send + 1) ticket.key.issue (.executionGrant, id) ⟨id, .executionGrant, .a2, old⟩
      execution fence lower,
    noExecutionDispositionInActiveInterval r (send + 1) (fence + 1) ticket.key.issue id (by omega)
      (freshSendStartsUndisposed r boot send id old ticket
        (by rw [configuredFromCausal r input causal send]; rfl) available.1 available.2.1 queued)
      (fun j fromSend beforeFence => (prefixWindow j fromSend (by omega)).2.1)⟩)

#print axioms freshReadyOrExactNativeFence

/-- An accepted native ready frame installs the exact sent reader.
The execution receipt and original start stamp belong to the same
active native generation. -/
private theorem acceptedSentNativeGeneration (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) {send accepted id : Nat} {ticket : StartClock}
    (after : send < accepted) (role : ticket.role = .architect)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (received : Seen r accepted (.connected id)) (current : (timed (r.state (accepted + 1))).current ticket.key) :
    (world (r.state (accepted + 1))).currentArchitect ticket.key id ∧
    RuleRunner.nativeDeciderOwns (r.state (accepted + 1)).native.drain (timed (r.state (accepted + 1))) ticket.key ∧
    (let epoch := ((r.state (accepted + 1)).native.drain.ledger (timed (r.state (accepted + 1))) ticket.key.issue).epoch
     ((r.state (accepted + 1)).native.drain.rows ticket.key.issue).effects (.start, id) = some ⟨id, .start, .a2, epoch⟩ ∧
     ((r.state (send + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
       some ⟨id, .executionGrant, .a2, epoch⟩ ∧
     ((r.state (accepted + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none) := by
  obtain ⟨old, _, startStamp, execution⟩ := sentAttemptUsesOwnedMode r input boot causal send id ticket stored sent
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have config := configuredFromCausal r input causal accepted
  have ticketAt := R9A.startTicketPersists r send id ticket stored accepted (Nat.le_of_lt after)
  obtain ⟨seenTicket, pending, _⟩ := Ownership.configuredReadyTicket r accepted id config received
  have same := Option.some.inj (pending.1.symm.trans ticketAt)
  subst seenTicket
  have recorded := R9.queuedEffectPersists r (send + 1) ticket.key.issue (.executionGrant, id)
    ⟨id, .executionGrant, .a2, old⟩ execution accepted (Nat.succ_le_of_lt after)
  have paid := Ownership.readyAppliedHasCapture r accepted ticket.key.issue id config received ⟨_, pending.2.2, rfl⟩
  obtain ⟨⟨⟨row, present, rowMode⟩, active, epoch⟩, undisposed, stepless⟩ :=
    nativeStartEffectKeepsWindow r configured accepted ticket.key.issue id old .executionGrant (.connected id)
      (by intro _ h; cases h) (Ownership.observedReadyCaptured r accepted id received) recorded paid
  obtain ⟨other, known, sameKey, _⟩ := current
  have exactRow := Option.some.inj (known.symm.trans present)
  subst other
  have stillStamped := R9.queuedEffectPersists r send ticket.key.issue (.start, id)
    ⟨id, .start, .a2, old⟩ startStamp (accepted + 1) (by omega)
  refine ⟨configuredConnectionMakesExactArchitect r accepted id input.limits config ticket ticketAt role received,
    ⟨row, present, sameKey, stepless row present, active, epoch.trans rowMode.symm⟩, ?_⟩
  dsimp only
  rw [epoch]
  exact ⟨stillStamped, execution, undisposed⟩

theorem acceptedSentAttemptIsAccountable (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) {send accepted id : Nat} {ticket : StartClock}
    (after : send < accepted) (role : ticket.role = .architect)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (received : Seen r accepted (.connected id)) (current : (timed (r.state (accepted + 1))).current ticket.key) :
    (world (r.state (accepted + 1))).currentArchitect ticket.key id ∧
    ActiveDeliveryReader (r.state (accepted + 1)) ticket.key id := by
  obtain ⟨running, owner, stamped, _⟩ :=
    acceptedSentNativeGeneration r input boot causal after role stored sent received current
  exact ⟨running, Or.inr ⟨owner, Or.inl stamped⟩⟩

#print axioms acceptedSentAttemptIsAccountable

private theorem executionDispositionFromCoverage (r : Runner Original)
    {send id old fence settled generation : Nat} {key : EscalationKey}
    (sentBefore : send < fence) (fenceBefore : fence < settled)
    (actualFence : DutyFenceAt r key.issue old fence)
    (sentStamp : ((r.state (send + 1)).native.drain.rows key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩)
    (freshAtFence : ((r.state (fence + 1)).native.drain.rows key.issue).dispositions (.executionGrant, id) = none)
    (scope : ∀ j, fence < j → j < settled → DutyDrainAt (r.state j) key.issue old)
    (covered : (r.state settled).native.drain.coveredAtSwitch (timed (r.state settled)) key.issue generation) :
    SentAttemptModeDisposition r send key id old fence := by
  let address : NativeDrain.Addr := (.executionGrant, id)
  let effect : OpaqueModeDrain.Effect := ⟨id, .executionGrant, .a2, old⟩
  have queued := R9.queuedEffectPersists r (send + 1) key.issue address effect sentStamp settled (by omega)
  have actual : ∃ outcome, ((r.state settled).native.drain.rows key.issue).dispositions address = some outcome := by
    rcases covered.2.1 address effect queued with found | ⟨other, eq, _⟩
    · exact found
    · have kind := congrArg Prod.fst eq
      change OpaqueModeDrain.Kind.executionGrant = .admissionGrant _ at kind
      cases kind
  obtain ⟨outcome, stored⟩ := actual
  obtain ⟨m, later, earlier, absent, recorded, ran⟩ :=
    executionDispositionHasExactOrigin r (fence + 1) settled key.issue id (by omega) freshAtFence stored
  have exactScope := scope m (by omega) earlier
  have stampAt := R9.queuedEffectPersists r (send + 1) key.issue address effect sentStamp m (by omega)
  exact ⟨sentBefore, actualFence, sentStamp, m, later, outcome, exactScope, stampAt,
    absent, recorded, ran⟩

/-- The duty and execution address can use the same covered conclusion;
the recorded execution disposition predates that conclusion. -/
theorem freshPairedAtCoveredConclusion (r : Runner Original)
    {n send id old fence settled : Nat} {key : EscalationKey} {duty : DutyId}
    {target : OpaqueModeDrain.Mode} {abort : Bool}
    (sentBefore : send < fence) (fenceBefore : fence < settled)
    (dutyExit : DutyModeDispositionAt r n key duty old fence)
    (sentStamp : ((r.state (send + 1)).native.drain.rows key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩)
    (freshAtFence : ((r.state (fence + 1)).native.drain.rows key.issue).dispositions (.executionGrant, id) = none)
    (scope : ∀ j, fence < j → j < settled → DutyDrainAt (r.state j) key.issue old)
    (cutover : CutoverConclusion r settled key.issue (old + 1) .a2 target abort) :
    ∃ old fence, DutyModeDispositionAt r n key duty old fence ∧ SentAttemptModeDisposition r send key id old fence := by
  exact ⟨old, fence, dutyExit, executionDispositionFromCoverage r sentBefore fenceBefore dutyExit.1
    sentStamp freshAtFence scope cutover.2.2.2.2.1⟩

#print axioms freshPairedAtCoveredConclusion

theorem noPendingAfterExactTicketExit (r : Runner Original) (boot : Boots r) {n id : Nat}
    {ticket : StartClock} (stored : (timed (r.state n)).starts id = some ticket)
    (ended : ¬ (timed (r.state n)).pending id ticket) :
    ∀ m ≥ n, ∀ actual, ¬ (timed (r.state m)).pending id actual := by
  obtain ⟨birth, earlier, created⟩ := R9A.startTicketOrigin r boot n id ticket stored
  obtain ⟨attempt, found, key, role⟩ := R9A.attemptIdentityPersists r (birth + 1) id _ created.2.2 n earlier
  have settled : attempt.phase ≠ .pending := by
    intro pending
    have exactRow : attempt = ⟨ticket.key, ticket.role, .pending⟩ := by
      cases attempt
      simp_all
    exact ended ⟨stored, R9.bootedPendingResultsEmpty r boot n id attempt found pending, exactRow ▸ found⟩
  intro m later actual pending
  obtain ⟨next, still, never⟩ := R9A.nonpendingAttemptNeverPending r n id attempt found settled m later
  have same := Option.some.inj (still.symm.trans pending.2.2)
  exact never (congrArg Attempt.phase same)

#print axioms noPendingAfterExactTicketExit

private theorem ticketUnprotectedInDrain (s : RuleRunner.State) (id : Nat) (ticket : StartClock)
    (stored : s.fleet.starts id = some ticket) {old target : OpaqueModeDrain.Mode}
    (draining : IssueDrainPhase s ticket.key.issue old target) : ¬ s.protectedReady id := by
  rintro ⟨frame, _, valid⟩
  obtain ⟨pending, _, _, _, _, _, _, phase, _⟩ := valid
  have same := Option.some.inj (pending.1.symm.trans stored)
  rw [same] at phase
  cases draining.symm.trans phase

private theorem permanentDrainQuiescesSentTicket (r : Runner Original) (boot : Boots r) (service : Temporal r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (send entry id : Nat) (ticket : StartClock)
    (sentBefore : send < entry) (stored : (timed (r.state send)).starts id = some ticket)
    (sent : StartSent r send id ticket.key) {old target : OpaqueModeDrain.Mode}
    (stays : ∀ j ≥ entry, IssueDrainPhase (r.state j) ticket.key.issue old target) :
    ∃ after ≥ entry, ∀ j ≥ after, ∀ actual, ¬ (timed (r.state j)).pending id actual := by
  have observed := R9A.sentBitPersists r (send + 1) id sent.2.1 entry (Nat.succ_le_of_lt sentBefore)
  have unprotected (j : Nat) (later : entry ≤ j) : ¬ (r.state j).protectedReady id :=
    ticketUnprotectedInDrain _ id ticket (R9A.startTicketPersists r send id ticket stored j (by omega)) (stays j later)
  obtain ⟨m, after, notPending⟩ := R9A.sentUnprotectedCannotRemainPending r boot service configured
    entry id ticket observed unprotected
  exact ⟨m, after, noPendingAfterExactTicketExit r boot
    (R9A.startTicketPersists r send id ticket stored m (by omega)) notPending⟩

/-- The execution grant settles even when the issue has not yet left the
drain. Fairness offers its ordinary typed address, never the pending-start
or admission-grant cancellation address. -/
theorem executionGrantSettlesInPermanentDrain (r : Runner Original) (boot : Boots r)
    (service : Temporal r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits)
    {send id old fence : Nat} {ticket : StartClock} {target : OpaqueModeDrain.Mode}
    (sentBefore : send < fence) (actualFence : IssueFenceAt r ticket.key.issue old fence .a2 target)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (sentStamp : ((r.state (send + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩)
    (fresh : ((r.state (fence + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none)
    (stays : ∀ m ≥ fence + 1, IssueDrainPhase (r.state m) ticket.key.issue .a2 target ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) ticket.key.issue).epoch = old + 1) :
    SentAttemptModeDisposition r send ticket.key id old fence := by
  let key := ticket.key
  obtain ⟨freeFrom, freeAfter, noPending⟩ := permanentDrainQuiescesSentTicket r boot service configured
    send (fence + 1) id ticket (by omega) stored sent (fun k later => (stays k later).1)
  let addr : NativeDrain.Addr := (.executionGrant, id)
  let effect : OpaqueModeDrain.Effect := ⟨id, .executionGrant, .a2, old⟩
  have known (m : Nat) (later : fence + 1 ≤ m) :
      ((r.state m).native.drain.rows key.issue).effects addr = some effect :=
    R9.queuedEffectPersists r (send + 1) key.issue addr effect sentStamp m (by omega)
  have keeps (m : Nat) (later : fence + 1 ≤ m) : (r.state m).keepsMode (r.state m).fleet := by
    obtain ⟨row, seen, _⟩ := drainingUsesIssueEpoch r boot limits configured m key.issue .a2 target (stays m later).1
    exact R9A.existingIssueKeepsMode r boot m key.issue row seen
  obtain ⟨recorded, after, result, atRecorded⟩ :
      ∃ m ≥ fence + 1, ∃ result, ((r.state m).native.drain.rows key.issue).dispositions addr = some result := by
    apply Classical.byContradiction
    intro missing
    have undisposed (j : Nat) (h : fence + 1 ≤ j) :
        ((r.state j).native.drain.rows key.issue).dispositions addr = none := by
      cases written : ((r.state j).native.drain.rows key.issue).dispositions addr with
      | none => rfl
      | some result => exact (missing ⟨j, h, result, written⟩).elim
    have dispatch := service.2.1
    have dispositions : DrainDispositionService r := dispatch.2.2.2.2.2.2.2.2.2.2.2.1
    obtain ⟨j, later, _, chosen⟩ := dispositions.1 key.issue (old + 1) addr effect (fence + 1) (by
      intro k lower
      let threshold := max k freeFrom
      have reachesK : k ≤ threshold := Nat.le_max_left ..
      have reachesFree : freeFrom ≤ threshold := Nat.le_max_right ..
      obtain ⟨sample, afterward, quiet, live⟩ := Outbox.quietLiveIssueRecurs r boot dispatch limits
        (fun h => (r.configurationIsImmutable h).trans configured) threshold key.issue
        (fun h later => keeps h (Nat.le_trans lower (Nat.le_trans reachesK later)))
      have afterK := Nat.le_trans reachesK afterward
      have past := Nat.le_trans lower afterK
      have receipt (stamp : Nat) (seen : ((r.state sample).native.drain.rows key.issue).receipts addr = some stamp) :
          stamp = old :=
        Outbox.receiptReadsQueuedEpoch r boot limits configured sample key.issue addr effect stamp (known sample past) seen
      have uniform : r.policy sample = Original := by simp [Runner.policy]
      refine ⟨sample, afterK, ?_⟩
      rw [uniform]
      exact exactExecutionGrantOffered (r.state sample) key.issue id old
        ⟨(stays sample past).2, target, (stays sample past).1⟩ live quiet
        (keeps sample past) (noPending sample (Nat.le_trans reachesFree afterward))
        (known sample past) (undisposed sample past) receipt)
    obtain ⟨outcome, wrote⟩ := writtenDrainDisposition chosen.2.2.2.2
    exact missing ⟨j + 1, Nat.le_trans later (Nat.le_succ _), outcome, wrote⟩
  obtain ⟨m, later, _, vacant, stored, label⟩ :=
    executionDispositionHasExactOrigin r (fence + 1) recorded key.issue id after fresh atRecorded
  have typedFence : DutyFenceAt r key.issue old fence :=
    ⟨actualFence.1, actualFence.2.1, target, actualFence.2.2⟩
  exact ⟨sentBefore, typedFence, sentStamp, m, later, result,
    ⟨(stays m later).2, target, (stays m later).1⟩, known m later, vacant, stored, label⟩

#print axioms executionGrantSettlesInPermanentDrain

/-- A first covered conclusion forces the exact execution disposition
before installation. Without a conclusion, Dispatch service records it. -/
theorem executionGrantSettlesAfterFence (r : Runner Original) (boot : Boots r)
    (service : Temporal r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits)
    {send id old fence : Nat} {ticket : StartClock} {target : OpaqueModeDrain.Mode}
    (sentBefore : send < fence) (exactFence : IssueFenceAt r ticket.key.issue old fence .a2 target)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (phase : IssueDrainPhase (r.state (fence + 1)) ticket.key.issue .a2 target)
    (epoch : ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) ticket.key.issue).epoch = old + 1)
    (sentStamp : ((r.state (send + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩)
    (fresh : ((r.state (fence + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none) :
    SentAttemptModeDisposition r send ticket.key id old fence := by
  let key := ticket.key
  let exits := fun m => ∃ generation, Ownership.Concludes (r.state m) (r.event m) key.issue generation
  by_cases concludes : ∃ m ≥ fence + 1, exits m
  · obtain ⟨w, later, selected⟩ := concludes
    obtain ⟨m, after, stopped, before⟩ :=
      firstFailure (holds := fun j => ¬ exits j) later (fun notSelected => notSelected selected)
    obtain ⟨generation, actual⟩ : exits m := Classical.byContradiction stopped
    obtain ⟨_, covered⟩ := Ownership.certifiedConclusionAt r m key.issue generation
      ((r.configurationIsImmutable m).trans configured) actual
    refine executionDispositionFromCoverage r sentBefore (by omega)
      ⟨exactFence.1, exactFence.2.1, target, exactFence.2.2⟩ sentStamp fresh ?_ covered.cover
    intro j lower upper
    obtain ⟨draining, stamp⟩ := drainStaysUntilExactConclusion r configured (fence + 1) j key.issue (old + 1)
      lower phase epoch (fun h lo hi generation picked => before h lo (Nat.lt_trans hi upper) ⟨generation, picked⟩)
    exact ⟨stamp, target, draining⟩
  · refine executionGrantSettlesInPermanentDrain r boot service configured sentBefore exactFence stored sent sentStamp fresh ?_
    intro m lower
    exact drainStaysUntilExactConclusion r configured (fence + 1) m key.issue (old + 1)
      lower phase epoch (fun j later _ generation picked => concludes ⟨j, later, generation, picked⟩)

#print axioms executionGrantSettlesAfterFence

/-- The accepted attempt discharges its own live cohort or really leaves
with the clock established before send. A later switch is returned only
with the exact accepted attempt's original execution-grant stamp. -/
theorem acceptedFreshDeliveryOrSwitch (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    {n send accepted id : Nat} {ticket : StartClock} {duty : DutyId}
    (first : FirstExecutable r n ticket.key duty) (before : n ≤ send) (after : send < accepted)
    (role : ticket.role = .architect)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (received : Seen r accepted (.connected id)) :
    DeliveryOutcome r (project r input) n ticket.key duty ∨
      ((world (r.state (accepted + 1))).currentArchitect ticket.key id ∧
        DutyClock (r.state (accepted + 1)) duty = DutyClock (r.state n) duty ∧
        DepartedDuty r (project r input) (accepted + 1) ticket.key duty id) ∨
      ∃ old fence target, accepted + 1 ≤ fence ∧ IssueFenceAt r ticket.key.issue old fence .a2 target ∧
        ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) ticket.key.issue).epoch = old + 1 ∧
        ((r.state (send + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
          some ⟨id, .executionGrant, .a2, old⟩ ∧
        ((r.state (fence + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none := by
  by_cases settled : DeliveryOutcome r (project r input) n ticket.key duty
  · exact Or.inl settled
  have keepsRun := R9A.noReplacementKeepsCurrent r n ticket.key first.1.2.1
    (fun m later exit => settled (Or.inr ⟨m, later, Or.inr (Or.inl exit)⟩))
  have later : n ≤ accepted + 1 := by omega
  obtain ⟨running, owner, stamped, execution, undisposed⟩ := acceptedSentNativeGeneration r input boot causal after role
    stored sent received (keepsRun _ later)
  have slot := slotThroughCurrentRun r boot n ticket.key keepsRun first.1.2.2.1 (accepted + 1) later
  have clockAt := dutyClockPersists r boot n (accepted + 1) ticket.key duty first.1.1 later
  have opened : DutyOpen (r.state (accepted + 1)) ticket.key duty := Classical.byContradiction
    (fun closed => settled (Or.inr ⟨accepted + 1, later, Or.inr (Or.inr closed)⟩))
  rcases nativeReaderDeliveryOrDepartureOrFence r input boot causal daemon (accepted + 1) ticket.key duty id
    (keepsRun _ later) running owner slot opened stamped with
    outcome | departure | ⟨fence, future, prefixReader, target, actual⟩
  · rcases outcome with ⟨h, earlier, reader, accountable, readNow, _⟩ | ⟨m, afterReady, wrote⟩
    · have same := Option.some.inj (readNow.1.symm.trans running.1)
      subst reader
      by_cases old : h < n
      · have config := configuredFromCausal r input causal accepted
        have ticketAt := R9A.startTicketPersists r send id ticket stored accepted (Nat.le_of_lt after)
        obtain ⟨t, pending, _⟩ := Ownership.configuredReadyTicket r accepted id config received
        have sameTicket := Option.some.inj (pending.1.symm.trans ticketAt)
        subst t
        have previous := liveArchitectNeverPending r boot (h + 1) accepted ticket.key id
          (by omega) accountable.1.1
        exact (previous (by simpa only [role] using pending.2.2)).elim
      · have afterFirst : n ≤ h := by omega
        have stillOpen : DutyOpen (r.state h) ticket.key duty := Classical.byContradiction
          (fun closed => settled (Or.inr ⟨h, afterFirst, Or.inr (Or.inr closed)⟩))
        exact Or.inl (Or.inr ⟨h, afterFirst, Or.inl ⟨id, stillOpen, accountable⟩⟩)
    · exact Or.inl (Or.inr ⟨m, Nat.le_trans later afterReady, wrote⟩)
  · exact Or.inr (Or.inl ⟨running, clockAt, departure⟩)
  · have nativeAt (j : Nat) (lower : accepted + 1 ≤ j) (upper : j ≤ fence) :
        RuleRunner.nativeDeciderOwns (r.state j).native.drain (timed (r.state j)) ticket.key := by
      rcases prefixReader j lower upper with unconfigured | ⟨own, _⟩
      · rw [configuredFromCausal r input causal j] at unconfigured
        cases unconfigured
      · exact own
    have next := (fenceStartsAndAdvances r (configuredFromCausal r input causal fence) actual).2
    refine Or.inr (Or.inr ⟨_, fence, target, future, actual, next, execution, ?_⟩)
    exact noExecutionDispositionInActiveInterval r (accepted + 1) (fence + 1) ticket.key.issue id
      (by omega) undisposed (fun j lower upper => by
        obtain ⟨_, _, _, _, phase, _⟩ := nativeAt j lower (by omega)
        exact phase)

#print axioms acceptedFreshDeliveryOrSwitch

/-- Fair ready and execution service leaves only the typed duty half of
the switch branch. Both ready invalidation and a later reader interruption
are tied to the same fence as the execution grant, not a later install. -/
theorem freshDeliveryOrSettledExecutionAtFence (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    {n send id : Nat} {ticket : StartClock} {duty : DutyId}
    (first : FirstExecutable r n ticket.key duty) (after : n ≤ send)
    (service : ReadyFrameService r (project r input)) (role : ticket.role = .architect)
    (available : RuntimeAvailable r (project r input) send id ticket) :
    DeliveryOutcome r (project r input) n ticket.key duty ∨
      (∃ accepted > send, Seen r accepted (.connected id) ∧
        (world (r.state (accepted + 1))).currentArchitect ticket.key id ∧
        DutyClock (r.state (accepted + 1)) duty = DutyClock (r.state n) duty ∧
        DepartedDuty r (project r input) (accepted + 1) ticket.key duty id) ∨
      ∃ old fence, SentAttemptModeDisposition r send ticket.key id old fence := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have closeExecution {old fence : Nat} {target : OpaqueModeDrain.Mode}
      (later : send < fence) (fenced : IssueFenceAt r ticket.key.issue old fence .a2 target)
      (epoch : ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) ticket.key.issue).epoch = old + 1)
      (stamp : ((r.state (send + 1)).native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
        some ⟨id, .executionGrant, .a2, old⟩)
      (fresh : ((r.state (fence + 1)).native.drain.rows ticket.key.issue).dispositions (.executionGrant, id) = none) :=
    executionGrantSettlesAfterFence r boot temporal configured later fenced available.1 available.2.1
      (fenceStartsExactDrain r (configuredFromCausal r input causal fence) fenced) epoch stamp fresh
  rcases freshReadyOrExactNativeFence r input boot causal first after service role available with
    settled | ⟨accepted, later, received, _⟩ | ⟨old, fence, target, later, fenced, next, exactEffect, fresh⟩
  · exact Or.inl settled
  · rcases acceptedFreshDeliveryOrSwitch r input boot causal temporal.1 first after later role available.1 available.2.1
      received with settled | departed | ⟨old, fence, target, future, fenced, epoch, stamp, fresh⟩
    · exact Or.inl settled
    · exact Or.inr (Or.inl ⟨accepted, later, received, departed⟩)
    · exact Or.inr (Or.inr ⟨old, fence, closeExecution (by omega) fenced epoch stamp fresh⟩)
  · obtain ⟨epoch, _, _, written⟩ := sentAttemptUsesOwnedMode r input boot causal send id ticket available.1 available.2.1
    have persistent := R9.queuedEffectPersists r (send + 1) ticket.key.issue (.executionGrant, id)
      ⟨id, .executionGrant, .a2, epoch⟩ written fence later
    have epochEq : epoch = old := by
      exact congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj (persistent.symm.trans exactEffect))
    rw [epochEq] at written
    exact Or.inr (Or.inr ⟨old, fence, closeExecution later fenced next written fresh⟩)

#print axioms freshDeliveryOrSettledExecutionAtFence

/-- The switch callback is used only for a fence of the exact sent grant,
on a still-open duty of the same current run. -/
theorem freshDeliveryOfTypedFenceService (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (temporal : Temporal r)
    (typed : ∀ n key duty old fence, n ≤ fence → DutyExecutable (r.state n) key duty →
      DutyFenceAt r key.issue old fence →
      DeliveryOutcome r (project r input) n key duty ∨ DutyModeDispositionAt r n key duty old fence) :
    FreshDelivery r (project r input) := by
  intro n key duty first ready send id ticket sends belongs role _ _ available
  subst key
  rcases freshDeliveryOrSettledExecutionAtFence r input boot causal temporal first sends ready role available with
    outcome | accepted | ⟨old, fence, execution⟩
  · exact Or.inl outcome
  · exact Or.inr (Or.inr accepted)
  · have later : n ≤ fence := Nat.le_trans sends (Nat.le_of_lt execution.1)
    rcases typed n ticket.key duty old fence later first.1 execution.2.1 with outcome | dutyExit
    · exact Or.inl outcome
    · exact Or.inr (Or.inl ⟨old, fence, dutyExit, execution⟩)

#print axioms freshDeliveryOfTypedFenceService

end Engine.V7.Contracts.Proofs.R9ADelivery
