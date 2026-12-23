import Engine.Proofs.R9ADelivery.FreshReady
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.Ownership.Release
import Engine.Proofs.R9A.CurrentRunFrame

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem capturedSend {event : RuleRunner.Event} {id : SessionId}
    (seen : timedEvent event = some (.send id)) : event.capturedFleet = some (.send id) := by
  cases event <;> try exact seen
  case dutyInput duty _ => cases duty <;> cases seen
  case duties actual =>
    cases actual <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen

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
  obtain ⟨actual, pending, _, _⟩ := Ownership.sendWrites r n id sent.1
  have same := Option.some.inj (pending.1.symm.trans known)
  subst actual
  have label := capturedSend sent.1
  have edge := r.nativeStepAt n _ rfl (by
    intro action impossible
    rw [impossible] at label
    cases label)
  rw [(edge.captureEdge config label).2.1]
  change (NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n))
    (timed (r.state (n + 1))) (.send id) ticket.key.issue (.executionGrant, id)).orElse _ = _
  have found : (NativeDrain.world (timed (r.state n))).daemon.attempts id =
      some ⟨ticket.key, ticket.role, .pending⟩ := pending.2.2
  simp [NativeDrain.captureQueue, found, queued, sent.2.1]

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
    obtain ⟨_, _, _, _, effect, _, _, _, settled, _⟩ := edge.transferredExactly
    exact ⟨.transferred effect.kind.deadline, settled⟩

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
      (by intro h; cases h) (by intro _ h; cases h)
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

end Engine.V7.Contracts.Proofs.R9ADelivery
