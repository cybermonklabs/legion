import Engine.Proofs.Outbox.StartDrainHistory
import Engine.Proofs.Outbox.StartResultFrame
import Engine.Proofs.Outbox.TodoTicketProgress
import Engine.Proofs.R9A.SentExitSettlement
import Engine.Proofs.R9A.SentPendingProgress
import Engine.Proofs.R9AReady.GrantAddress

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def FailureEvent (f : TimedFleet.State) (id : SessionId) (event : TimedFleet.Event) (result : StartResult) : Prop :=
  (event = .timeout id ∧ result = .timedOut f.now) ∨
  (event = .runtimeRefused id ∧ result = .runtimeRefused f.now)

private theorem failedHandlerWrites {s t : RuleRunner.State} {p e id result}
    (move : RuleRunner.Step Original s p e t)
    (seen : ∃ event, timedEvent e = some event ∧ FailureEvent s.fleet id event result) :
    t.fleet.results id = some result := by
  obtain ⟨event, label, failure⟩ := seen
  have writes {f g : TimedFleet.State} {p event result} (move : TimedFleet.Step f p event g)
      (failure : FailureEvent f id event result) : g.results id = some result := by
    rcases failure with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ <;> cases move <;> simp [put]
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at label
  case fleet => subst event; exact writes (Audit.originalStep (by assumption)) failure
  case admission =>
    subst event
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual => exact writes actual failure
    | observed actual => rcases failure with ⟨rfl, _⟩ | ⟨rfl, _⟩ <;> cases actual
    | _ => contradiction
  case parent =>
    subst event
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact writes actual failure
    · rcases failure with ⟨rfl, _⟩ | ⟨rfl, _⟩ <;> cases observed
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at label
    subst event
    exact writes (by assumption) failure
  case acceptReady | recoverReady => subst event; rcases failure with ⟨bad, _⟩ | ⟨bad, _⟩ <;> cases bad
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at label
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [timedEvent, NativeDuties.Event.timedEvent] at label
    cases ‹NativeDuties.Duty› <;> simp at label
  case eligibility =>
    rcases failure with ⟨rfl, _⟩ | ⟨rfl, _⟩ <;> simp [RuleRunner.EligibilityVerdict.event] at label
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem failedAtWrites (r : Runner Original) (n id : Nat) (event : TimedFleet.Event) (result : StartResult)
    (seen : Seen r n event) (failure : FailureEvent (timed (r.state n)) id event result) :
    (timed (r.state (n+1))).results id = some result := by
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action wrong
    change timedEvent (r.event n) = _ at seen
    rw [wrong] at seen
    cases seen)
  exact failedHandlerWrites (by simpa only [Runner.policy, ite_self] using step) ⟨event, seen, failure⟩

private theorem timedRetireEnded {s t : TimedFleet.State} {p id ticket}
    (move : TimedFleet.Step s p (.retire id) t) (pending : s.pending id ticket) :
    (NativeDrain.world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  expose_names
  cases Option.some.inj (found.symm.trans pending.2.2)
  simp [NativeDrain.world, put]

private theorem seenRetireEnded {s t : RuleRunner.State} {p label id ticket}
    (move : RuleRunner.Step Original s p label t) (seen : timedEvent label = some (.retire id))
    (pending : s.fleet.pending id ticket) :
    (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case fleet => subst_vars; exact timedRetireEnded (Audit.originalStep (by assumption)) pending
  case admission =>
    subst_vars
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual => exact timedRetireEnded actual pending
    | observed actual => cases actual
    | _ => contradiction
  case parent =>
    subst_vars
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedRetireEnded actual pending
    · cases observed
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp at seen
    exact timedRetireEnded (by assumption) pending
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [timedEvent, NativeDuties.Event.timedEvent] at seen
    cases ‹NativeDuties.Duty› <;> simp at seen
  case eligibility => simp [RuleRunner.EligibilityVerdict.event] at seen
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem negativeExitIsEnded (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (sent : (timed (r.state n)).sent id = some ())
    (result : (timed (r.state (n+1))).results id = some (.obsolete (timed (r.state n)).now)) :
    (world (r.state (n+1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ := by
  rcases R9A.pendingOrExactExit r n id ticket pending with stays | exit
  · cases stays.2.1.symm.trans result
  · rcases exit with ⟨e, seen, selected⟩ | expired | older | ⟨stop, applied, retires⟩ | ⟨issue, cancelled⟩
    · rcases selected with rfl | rfl | rfl | rfl
      · have actual := R9AReady.connectedWritesResult r cfg n id ticket pending seen
        cases actual.symm.trans result
      · cases (failedAtWrites r n id _ _ seen (Or.inl ⟨rfl, rfl⟩)).symm.trans result
      · cases (failedAtWrites r n id _ _ seen (Or.inr ⟨rfl, rfl⟩)).symm.trans result
      · have actual := r.nativeStepAt n (r.event n) rfl (by
          intro action bad
          change timedEvent (r.event n) = _ at seen
          rw [bad] at seen
          cases seen)
        exact seenRetireEnded (by simpa only [Runner.policy, ite_self] using actual) seen pending
    · have move := r.nativeStepAt n _ expired (by intro _ bad; cases bad)
      obtain ⟨_, _, _, unsent, _, _⟩ := move.queueExpiry
      cases unsent.symm.trans sent
    · have step := r.nativeStepAt n _ older (by intro _ bad; cases bad)
      obtain ⟨_, attempt, _, found, _, _, _, after⟩ := step.retireOlderEffect
      cases Option.some.inj (found.symm.trans pending.2.2)
      rw [after]
      exact (NativeTiming.retireOlderExactly _ _ _).1
    · have raw := r.nativeStepAt n _ applied (by intro _ bad; cases bad)
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (.applyStop stop) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using raw
      change (r.state (n+1)).fleet.fleet.engine.world.daemon.attempts id = _
      rw [move.appliesStopReceipt.2.2.1, NativeTiming.applyStopExactly _ _ _ _ pending.2.2, if_pos retires]
    · have step := (r.nativeStepAt n _ cancelled (by intro _ bad; cases bad)).drainEffect
      obtain ⟨_, _, _, _, ⟨_, _, _, unsent, _⟩, _, _⟩ := step.cancelledStartExactly
      cases unsent.symm.trans sent

private theorem exactSettlementOpensCompletion (r : Runner Original) (input : InputTrace)
    (limits : Limits) (cfg : (r.state 0).native.limits = some limits)
    (n issue : Nat) (effect : OpaqueModeDrain.Effect) (ticket : StartClock)
    (scope : ticket.key.issue = issue) (pending : (timed (r.state n)).pending effect.id ticket)
    (sent : (timed (r.state n)).sent effect.id = some ())
    (grant : ((r.state n).native.drain.rows issue).effects (.executionGrant, effect.id) =
      some { effect with kind := .executionGrant })
    (settled : StartSettled r (project r input) n effect.id ticket) :
    (r.state (n+1)).native.drain.mayCompleteStart (timed (r.state (n+1))) issue effect effect.epoch := by
  intro _
  have saved := R9A.startTicketPersists r n effect.id ticket pending.1 (n+1) (Nat.le_succ _)
  rcases settled with ⟨seen, _, _, running⟩ | ⟨sentNow | ⟨_, obsolete⟩ | expired, notSent⟩ | ⟨_, ended, failed | refused⟩
  · have receipt := Ownership.readyAppliedHasCapture r n issue effect.id ((r.configurationIsImmutable n).trans cfg)
      seen ⟨_, pending.2.2, scope⟩
    have label := Ownership.observedReadyCaptured r n effect.id seen
    have step := r.nativeStepAt n _ rfl (by intro _ bad; rw [bad] at label; cases label)
    have enabled : (r.state n).native.limits.isSome = true := by rw [r.configurationIsImmutable, cfg]; rfl
    have exactReceipt : ((r.state (n+1)).native.drain.rows issue).receipts (.executionGrant, effect.id) =
        some effect.epoch := by
      rw [(step.captureEdge enabled label).2.1]
      simp [NativeDrain.State.afterFleet, receipt, grant]
    exact ⟨rfl, ticket, .running (timed (r.state n)).now, .running, saved, scope,
      R9AReady.connectedWritesResult r cfg n effect.id ticket pending seen, running, by decide, exactReceipt⟩
  · exact (notSent sentNow).elim
  · exact ⟨rfl, ticket, .obsolete (timed (r.state n)).now, .ended, saved, scope, obsolete,
      negativeExitIsEnded r cfg n effect.id ticket pending sent obsolete, by decide, rfl⟩
  · cases expired.2.1.symm.trans sent
  · exact ⟨rfl, ticket, .timedOut (timed (r.state n)).now, .ended, saved, scope,
      failedAtWrites r n effect.id _ _ failed.1 (Or.inl ⟨rfl, rfl⟩), ended, by decide, rfl⟩
  · exact ⟨rfl, ticket, .runtimeRefused (timed (r.state n)).now, .ended, saved, scope,
      failedAtWrites r n effect.id _ _ refused.1 (Or.inr ⟨rfl, rfl⟩), ended, by decide, rfl⟩

private theorem sentDrainReceiptCompletableAfter (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (cfg : (r.state 0).native.limits = some limits)
    (begin issue : Nat) (effect : OpaqueModeDrain.Effect) (stamp : Nat)
    (recorded : ((r.state begin).native.drain.rows issue).receipts (.start, effect.id) = some stamp)
    (queued : ((r.state begin).native.drain.rows issue).effects (.start, effect.id) = some effect)
    (settles : ∀ start ≤ begin, ∀ ticket,
      (timed (r.state start)).pending effect.id ticket → (timed (r.state start)).sent effect.id = some () →
      ∃ cut ≥ start, (timed (r.state cut)).pending effect.id ticket ∧ StartSettled r (project r input) cut effect.id ticket) :
    ∃ n ≥ begin, ∀ m ≥ n, (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp := by
  obtain ⟨send, earlier, ticket, scope, atSend, seen, sent, execution, sameStamp⟩ :=
    startReceiptHasExactSend r input boot limits cfg begin issue effect.id stamp effect recorded queued
  subst stamp
  have atNext : (timed (r.state (send+1))).pending effect.id ticket := by
    rcases R9A.pendingOrExactExit r send effect.id ticket atSend with pending | exit
    · exact pending
    change timedEvent (r.event send) = some (.send effect.id) at seen
    rcases exit with ⟨e, actual, selected⟩ | expired | retired | ⟨_, stop, _⟩ | ⟨_, cancelled⟩
    · rw [seen] at actual
      cases Option.some.inj actual
      rcases selected with bad | bad | bad | bad <;> cases bad
    · rw [expired] at seen; cases seen
    · rw [retired] at seen; cases seen
    · rw [stop] at seen; cases seen
    · rw [cancelled] at seen; cases seen
  obtain ⟨cut, later, pending, settled⟩ := settles (send+1) (by omega) ticket atNext sent
  have receipt := exactSettlementOpensCompletion r input limits cfg cut issue effect ticket scope pending
    (R9A.sentBitPersists r (send+1) effect.id sent cut later)
    (R9.queuedEffectPersists r (send+1) issue (.executionGrant, effect.id) _ execution cut later) settled
  exact ⟨max begin (cut+1), Nat.le_max_left _ _, fun m after =>
    startCompletionGuardPersists r boot limits cfg (cut+1) issue effect effect.epoch receipt m
      (Nat.le_trans (Nat.le_max_right _ _) after)⟩

/-- The receipt of an actual send becomes completable once that exact attempt
leaves pending. The result and any execution-grant receipt remain durable. -/
theorem sentDrainReceiptEventuallyCompletable (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (limits : Limits) (cfg : (r.state 0).native.limits = some limits)
    (begin issue : Nat) (effect : OpaqueModeDrain.Effect) (stamp : Nat)
    (recorded : ((r.state begin).native.drain.rows issue).receipts (.start, effect.id) = some stamp)
    (queued : ((r.state begin).native.drain.rows issue).effects (.start, effect.id) = some effect)
    (nonpending : ∃ n ≥ begin, ∃ a, (world (r.state n)).daemon.attempts effect.id = some a ∧ a.phase ≠ .pending) :
    ∃ n ≥ begin, ∀ m ≥ n, (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp := by
  apply sentDrainReceiptCompletableAfter r input boot limits cfg begin issue effect stamp recorded queued
  intro start before ticket pending sent
  obtain ⟨n, after, attempt, found, left⟩ := nonpending
  have noPending : ¬ (timed (r.state n)).pending effect.id ticket := by
    intro still
    cases Option.some.inj (found.symm.trans still.2.2)
    exact left rfl
  exact R9A.sentPendingExactExitCut r input boot causal cfg start effect.id ticket pending sent
    ⟨n, Nat.le_trans before after, noPending⟩

/-- A fair original run settles the actual sent ticket before completing its
native drain row, without needing to assume a prior queue exit. -/
theorem fairSentDrainReceiptEventuallyCompletable (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) (limits : Limits)
    (cfg : (r.state 0).native.limits = some limits) (begin issue : Nat) (effect : OpaqueModeDrain.Effect) (stamp : Nat)
    (recorded : ((r.state begin).native.drain.rows issue).receipts (.start, effect.id) = some stamp)
    (queued : ((r.state begin).native.drain.rows issue).effects (.start, effect.id) = some effect) :
    ∃ n ≥ begin, ∀ m ≥ n, (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp :=
  sentDrainReceiptCompletableAfter r input boot limits cfg begin issue effect stamp recorded queued
    (fun start _ ticket pending sent =>
      R9A.sentPendingSettlesAtExactCut r input boot causal service cfg start effect.id ticket pending sent)

#print axioms fairSentDrainReceiptEventuallyCompletable
#print axioms sentDrainReceiptEventuallyCompletable

end Engine.V7.Contracts.Proofs.Outbox
