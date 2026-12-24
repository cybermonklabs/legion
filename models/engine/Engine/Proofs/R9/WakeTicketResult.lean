import Engine.Proofs.R9.WakeTicketSettlement

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private inductive TimedEnd : TimedFleet.Event → SessionId → (Nat → StartResult) → Prop where
  | timeout (id : SessionId) : TimedEnd (.timeout id) id .timedOut
  | refused (id : SessionId) : TimedEnd (.runtimeRefused id) id .runtimeRefused
  | retired (id : SessionId) : TimedEnd (.retire id) id .obsolete

private def EndedAt (s t : TimedFleet.State) (owner : Part) (id : Nat) (result : Nat → StartResult) : Prop :=
  owner = .daemon ∧ t.results id = some (result s.now) ∧
    ∀ ticket, s.pending id ticket →
      (NativeDuties.world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩

private theorem explicitEndWritesAttempt {s t : Fleet.State} {id : Nat} {ticket : StartClock}
    (edge : Fleet.Step s .daemon (.engine (.engine (.attemptEnded id))) t)
    (pending : s.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
    t.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ := by
  cases edge
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  expose_names
  have known : s.engine.world.daemon.attempts id = some a := by assumption
  have same := Option.some.inj (known.symm.trans pending)
  subst a
  simp [put]

private theorem sentFailureLifts {s t : TimedFleet.State} {owner event id result}
    (label : TimedEnd event id result) (edge : TimedFleet.Step s owner event t) : EndedAt s t owner id result := by
  cases label <;> cases edge <;> refine ⟨rfl, by simp [put], ?_⟩
  all_goals
    expose_names
    intro exactTicket supplied
    have same := Option.some.inj (pending.1.symm.trans supplied.1)
    subst exactTicket
    first
    | exact explicitEndWritesAttempt move pending.2.2
    | simp [NativeDuties.world, TimedFleet.State.afterFailure, put]

private theorem sentFailureRoutes {e : RuleRunner.Event} {event id result} (label : TimedEnd event id result)
    (seen : timedEvent e = some event) : e = .fleet event ∨ e = .gap (.fleet event) := by
  cases e <;> try contradiction
  case fleet action => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap routed =>
    cases routed <;> try contradiction
    exact Or.inr (congrArg (fun action => RuleRunner.Event.gap (.fleet action)) (Option.some.inj seen))
  case acceptReady => cases label <;> cases seen
  case recoverReady => cases label <;> cases seen
  case dutyInput duty reader => cases duty <;> cases label <;> cases seen
  case duties e =>
    cases e with
    | delivery duty reader => cases duty <;> cases label <;> cases seen
    | _ => cases label <;> cases seen
  case eligibility =>
    cases label <;> simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem sentFailureRecords {s t : RuleRunner.State} {owner e event id result}
    (label : TimedEnd event id result) (seen : timedEvent e = some event)
    (edge : RuleRunner.Step Original s owner e t) : EndedAt s.fleet t.fleet owner id result := by
  rcases sentFailureRoutes label seen with rfl | rfl
  · cases edge with
    | fleet => exact sentFailureLifts label (Audit.originalStep (by assumption))
    | admission => cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact sentFailureLifts label actual
      | observed actual => cases label <;> cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
      · exact sentFailureLifts label actual
      · cases label <;> cases obs
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · cases edge with
    | gap => cases ‹GapControls.Step _ _ _ _ _› with
      | native => exact sentFailureLifts label (by assumption)
    | gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem observedSentFailure (r : Runner Original) (n : Nat) {event id result}
    (label : TimedEnd event id result) (seen : Seen r n event) :
    EndedAt (timed (r.state n)) (timed (r.state (n + 1))) (r.owner n) id result := by
  change timedEvent (r.event n) = some event at seen
  have actual := r.nativeStepAt n _ rfl (by intro sender impossible; rw [impossible] at seen; cases seen)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at actual
  exact sentFailureRecords label seen actual

/-- A selected sent runtime failure writes its own timestamped result, even
when the mode fence leaves no active native owner for a new launch. -/
theorem selectedWakeFailureRecordsResult (r : Runner Original) (n id : Nat) :
    (Seen r n (.timeout id) → r.owner n = .daemon ∧
      (timed (r.state (n + 1))).results id = some (.timedOut (timed (r.state n)).now)) ∧
    (Seen r n (.runtimeRefused id) → r.owner n = .daemon ∧
      (timed (r.state (n + 1))).results id = some (.runtimeRefused (timed (r.state n)).now)) :=
  ⟨fun seen => let h := observedSentFailure r n (.timeout id) seen; ⟨h.1, h.2.1⟩,
    fun seen => let h := observedSentFailure r n (.refused id) seen; ⟨h.1, h.2.1⟩⟩

/-- At the settlement cut, no branch leaves this exact ticket pending.
The public settlement report therefore names a real exit edge, not a
change to the query or a projected marker. -/
theorem settledStartHasExactExit (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (pending : (timed (r.state n)).pending id ticket)
    (settled : StartSettled r (project r input) n id ticket) : R9A.PendingExit id ticket (r.event n) := by
  apply (R9A.pendingOrExactExit r n id ticket pending).resolve_left
  intro still
  rcases settled with ⟨_, _, _, running⟩ | ⟨disposition, notSent⟩ | ⟨_, ended, _⟩
  · cases congrArg Attempt.phase (Option.some.inj (running.symm.trans still.2.2))
  · rcases disposition with sent | ⟨_, obsolete⟩ | ⟨_, _, _, _, _, ended⟩
    · exact notSent sent
    · cases obsolete.symm.trans still.2.1
    · cases congrArg Attempt.phase (Option.some.inj (ended.symm.trans still.2.2))
  · cases congrArg Attempt.phase (Option.some.inj (ended.symm.trans still.2.2))

/-- The same ticket settles on a real edge, while the same answered-work
record and its source persist through that edge. This does not identify
settlement with delivery or claim that a drain has concluded. -/
theorem pendingWakeSettlesKeepingAnswer (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id owed ask : Nat)
    (ticket : StartClock) (key : EscalationKey) (record : OwedRecord)
    (pending : (timed (r.state n)).pending id ticket)
    (due : SettlementDue r (project r input) n id ticket)
    (source : (r.state n).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state n)).dispatch.obligations owed = some record) :
    ∃ k ≥ n, (timed (r.state k)).pending id ticket ∧ StartSettled r (project r input) k id ticket ∧
      R9A.PendingExit id ticket (r.event k) ∧
      (r.state (k + 1)).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state (k + 1))).dispatch.obligations owed = some record := by
  obtain ⟨k, after, still, settled⟩ :=
    settlementDueHasExactCut r input boot causal service configured n id ticket pending due
  exact ⟨k, after, still, settled, settledStartHasExactExit r input k id ticket still settled,
    wakeAnswerDebtAtSettlement r n k owed ask key record after source stored⟩

/-- The four ended ticket labels in `WakePendingClockSettlement`, without
the continuation of the still-open answer. -/
def ObservedEndedTicket {rules : Rules} (r : Runner rules) (k id : Nat) (ticket : StartClock) : Prop :=
  let before := r.state k
  let after := r.state (k + 1)
  r.owner k = .daemon ∧ (timed after).starts id = some ticket ∧
  (world after).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ ∧
  ((r.event k = .queueExpired id ∧ (timed before).sent id = none ∧
    (timed after).results id = some (.queueExpired (timed before).now)) ∨
   (Seen r k (.timeout id) ∧ (timed before).sent id = some () ∧
    (timed after).results id = some (.timedOut (timed before).now)) ∨
   (Seen r k (.runtimeRefused id) ∧ (timed before).sent id = some () ∧
    (timed after).results id = some (.runtimeRefused (timed before).now)) ∨
   ((Seen r k (.retire id) ∨ r.event k = .retireOlder id ∨
     r.event k = .drain (.cancelStart ticket.key.issue id) ∨
       ∃ stop, r.event k = .applyStop stop ∧
         NativeTiming.retires ((r.policy k).stopFromView before stop) ⟨ticket.key, ticket.role, .pending⟩) ∧
    (timed after).results id = some (.obsolete (timed before).now)))

private theorem actualQueueExpiry {s t : RuleRunner.State} {p id}
    (edge : RuleRunner.Step Original s p (.queueExpired id) t) :
    s.fleet.sent id = none ∧ EndedAt s.fleet t.fleet p id .queueExpired := by
  cases edge with
  | expireQueue id actual _ _ before unsent _ _ _ =>
    have settled := NativeTiming.queueExpiryEffects s.fleet id actual
    refine ⟨unsent, rfl, settled.1, ?_⟩
    · intro named stored
      have same := Option.some.inj (before.1.symm.trans stored.1)
      subst named
      exact settled.2.2

private theorem timeoutAtSettlementWasSent (r : Runner Original) (input : InputTrace) (k id : Nat) (ticket : StartClock)
    (label : Seen r k (.timeout id)) (settled : StartSettled r (project r input) k id ticket) :
    (timed (r.state k)).sent id = some () := by
  have outcome := (observedSentFailure r k (.timeout id) label).2.1
  change timedEvent (r.event k) = some (.timeout id) at label
  rcases settled with ⟨connected, _⟩ | ⟨disposition, notSent⟩ | ⟨_, _, failed | refused⟩
  · cases label.symm.trans connected
  · rcases disposition with sent | ⟨_, obsolete⟩ | ⟨_, _, _, expired, _⟩
    · exact (notSent sent).elim
    · cases outcome.symm.trans obsolete
    · have e := ((projectedQueueExpiry r input k id).mp expired).1
      rw [e] at label
      cases label
  · exact failed.2.1
  · cases label.symm.trans refused.1

/-- Exactly the connected edge or one of the four ended result writers
settles the pending ticket. No runtime or drain success is inferred here. -/
theorem settledWakeTicketRecorded (r : Runner Original) (input : InputTrace) (k id : Nat) (ticket : StartClock)
    (pending : (timed (r.state k)).pending id ticket)
    (settled : StartSettled r (project r input) k id ticket) :
    Seen r k (.connected id) ∨ ObservedEndedTicket r k id ticket := by
  have still := R9A.startTicketPersists r k id ticket pending.1 (k + 1) (Nat.le_succ _)
  have pin : r.policy k = Original := by simp [Runner.policy]
  rcases settledStartHasExactExit r input k id ticket pending settled with ⟨_, seen, timedExit⟩ |
    expiry | older | ⟨stop, stopEvent, retires⟩ | ⟨issue, cancelled⟩
  · rcases timedExit with rfl | rfl | rfl | rfl
    · exact Or.inl seen
    · have facts := observedSentFailure r k (.timeout id) seen
      exact Or.inr ⟨facts.1, still, facts.2.2 ticket pending,
        Or.inr (Or.inl ⟨seen, timeoutAtSettlementWasSent r input k id ticket seen settled, facts.2.1⟩)⟩
    · have facts := observedSentFailure r k (.refused id) seen
      exact Or.inr ⟨facts.1, still, facts.2.2 ticket pending,
        Or.inr (Or.inr (Or.inl ⟨seen, R9A.runtimeRefusalWasSent r k id seen, facts.2.1⟩))⟩
    · have facts := observedSentFailure r k (.retired id) seen
      exact Or.inr ⟨facts.1, still, facts.2.2 ticket pending, Or.inr (Or.inr (Or.inr ⟨Or.inl seen, facts.2.1⟩))⟩
  · have edge := r.nativeStepAt k _ expiry (by intro a bad; cases bad)
    rw [pin] at edge
    obtain ⟨unsent, who, result, ended⟩ := actualQueueExpiry edge
    exact Or.inr ⟨who, still, ended ticket pending, Or.inl ⟨expiry, unsent, result⟩⟩
  · have edge := r.nativeStepAt k _ older (by intro a bad; cases bad)
    obtain ⟨who, attempt, row, known, _, _, _, after⟩ := edge.retireOlderEffect
    have same := Option.some.inj (known.symm.trans pending.2.2)
    subst attempt
    obtain ⟨ended, result, _⟩ := NativeTiming.retireOlderExactly (timed (r.state k)) id ⟨ticket.key, ticket.role, .pending⟩
    have terminal : (world (r.state (k + 1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ := by
      change (NativeDuties.world (r.state (k + 1)).fleet).daemon.attempts id = _
      rw [after]; exact ended
    have clock : (timed (r.state (k + 1))).results id = some (.obsolete (timed (r.state k)).now) := by
      change (r.state (k + 1)).fleet.results id = _
      rw [after]; exact result
    exact Or.inr ⟨who, still, terminal, Or.inr (Or.inr (Or.inr ⟨Or.inr (Or.inl older), clock⟩))⟩
  · have edge := r.nativeStepAt k _ stopEvent (by intro a bad; cases bad)
    rw [pin] at edge
    obtain ⟨who, _, after, _⟩ := edge.appliesStopReceipt
    have terminal : (world (r.state (k + 1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ := by
      change (NativeDuties.world (r.state (k + 1)).fleet).daemon.attempts id = _
      rw [after]
      simpa only [ite_eq_left retires] using NativeTiming.applyStopExactly (timed (r.state k)) stop id _ pending.2.2
    have clock : (timed (r.state (k + 1))).results id = some (.obsolete (timed (r.state k)).now) := by
      change (r.state (k + 1)).fleet.results id = _
      rw [after]; simp [NativeTiming.applyStop, pending.2.2, retires]
    have observed : NativeTiming.retires ((r.policy k).stopFromView (r.state k) stop) ⟨ticket.key, ticket.role, .pending⟩ := by
      rw [pin]; exact retires
    exact Or.inr ⟨who, still, terminal, Or.inr (Or.inr (Or.inr ⟨Or.inr (Or.inr (Or.inr ⟨stop, stopEvent, observed⟩)), clock⟩))⟩
  · have edge := r.nativeStepAt k _ cancelled (by intro a bad; cases bad)
    have facts {s t : RuleRunner.State} {p} (move : RuleRunner.Step (r.policy k) s p (.drain (.cancelStart issue id)) t)
        (queued : s.fleet.pending id ticket) : ticket.key.issue = issue ∧ EndedAt s.fleet t.fleet p id .obsolete := by
      cases move
      obtain ⟨who, _, _, _, actual, result, _⟩ := (‹NativeDrain.Step _ _ _ _ _ _›).cancelledStartExactly
      obtain ⟨actual, before, belongs, _, ended⟩ := actual
      have same := Option.some.inj (before.1.symm.trans queued.1)
      subst actual
      exact ⟨belongs, who, result, fun another stored => by
        cases Option.some.inj (stored.1.symm.trans queued.1)
        exact ended⟩
    obtain ⟨belongs, who, result, ended⟩ := facts edge pending
    exact Or.inr ⟨who, still, ended ticket pending, Or.inr (Or.inr (Or.inr
      ⟨Or.inr (Or.inr (Or.inl (belongs.symm ▸ cancelled))), result⟩))⟩

private theorem captureFleetKeepsControl (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (event : TimedFleet.Event) :
    (s.captureFleet before event after).drain.control = s.drain.control := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem captureTimedGapKeepsControl (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (event : TimedFleet.Event) :
    (s.captureGap before (.fleet event) after).drain.control = s.drain.control := by
  unfold RuleRunner.NativeState.captureGap
  split
  · rfl
  · exact captureFleetKeepsControl _ _ _ _

private theorem plainEndStepKeepsControl {s t : RuleRunner.State} {p event}
    (step : RuleRunner.Step Original s p (.fleet event) t) :
    t.native.drain.control = s.native.drain.control := by
  cases step with
  | fleet | admission | parent => exact captureFleetKeepsControl _ _ _ _
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem trackedEndStepKeepsControl {s t : RuleRunner.State} {p event}
    (step : RuleRunner.Step Original s p (.gap (.fleet event)) t) :
    t.native.drain.control = s.native.drain.control := by
  cases step with
  | gap => exact captureTimedGapKeepsControl _ _ _ _
  | gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem nativeEndStepKeepsControl {rules : Rules} {s t : RuleRunner.State} {p e id}
    (step : RuleRunner.Step rules s p e t)
    (ending : e = .queueExpired id ∨ e = .retireOlder id ∨
      (∃ issue, e = .drain (.cancelStart issue id)) ∨ ∃ stop, e = .applyStop stop) :
    t.native.drain.control = s.native.drain.control := by
  rcases ending with rfl | rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩
  · cases step; rfl
  · cases step; rfl
  · cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    rfl
  · cases step; rfl

private theorem observedEndKeepsControl (r : Runner Original) (k : Nat) {event id result}
    (ended : TimedEnd event id result) (seen : Seen r k event) :
    (r.state (k + 1)).native.drain.control = (r.state k).native.drain.control := by
  change timedEvent (r.event k) = some event at seen
  rcases sentFailureRoutes ended seen with plain | tracked
  · have step := r.nativeStepAt k _ plain (by intro _ bad; cases bad)
    have pinned : r.policy k = Original := by simp [Runner.policy]
    rw [pinned] at step
    exact plainEndStepKeepsControl step
  · have step := r.nativeStepAt k _ tracked (by intro _ bad; cases bad)
    have pinned : r.policy k = Original := by simp [Runner.policy]
    rw [pinned] at step
    exact trackedEndStepKeepsControl step

/-- The real ended-result writer cannot secretly start a drain or install
a decider. Its ticket result and the mode owner are separate writes. -/
theorem endedWakeTicketKeepsDrainControl (r : Runner Original) (k id : Nat) (ticket : StartClock)
    (result : ObservedEndedTicket r k id ticket) :
    (r.state (k + 1)).native.drain.control = (r.state k).native.drain.control := by
  rcases result.2.2.2 with ⟨expiry, _, _⟩ | ⟨timeout, _, _⟩ | ⟨refused, _, _⟩ | ⟨obsolete, _⟩
  · have selected := r.nativeStepAt k _ expiry (by intro _ bad; cases bad)
    exact nativeEndStepKeepsControl selected (Or.inl rfl)
  · exact observedEndKeepsControl r k (.timeout id) timeout
  · exact observedEndKeepsControl r k (.refused id) refused
  · rcases obsolete with retire | newer | cancel | ⟨stop, apply, _⟩
    · exact observedEndKeepsControl r k (.retired id) retire
    · have selected := r.nativeStepAt k _ newer (by intro _ bad; cases bad)
      exact nativeEndStepKeepsControl selected (Or.inr (Or.inl rfl))
    · have selected := r.nativeStepAt k _ cancel (by intro _ bad; cases bad)
      exact nativeEndStepKeepsControl selected (Or.inr (Or.inr (Or.inl ⟨ticket.key.issue, rfl⟩)))
    · have selected := r.nativeStepAt k _ apply (by intro _ bad; cases bad)
      exact nativeEndStepKeepsControl (id := id) selected (Or.inr (Or.inr (Or.inr ⟨stop, rfl⟩)))

/-- A drain found after the ticket's ended result already held with the
same generation before that actual settlement. -/
theorem endedWakeTicketKeepsActiveDrain (r : Runner Original) (k id issue : Nat) (ticket : StartClock)
    (result : ObservedEndedTicket r k id ticket) (old target : OpaqueModeDrain.Mode)
    (draining : IssueDrainPhase (r.state (k + 1)) issue old target) :
    IssueDrainPhase (r.state k) issue old target ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) issue).epoch =
        ((r.state (k + 1)).native.drain.ledger (timed (r.state (k + 1))) issue).epoch := by
  have stable := endedWakeTicketKeepsDrainControl r k id ticket result
  unfold IssueDrainPhase NativeDrain.State.ledger at draining ⊢
  rw [stable] at draining ⊢
  cases saved : (r.state k).native.drain.control issue with
  | none =>
    cases row : (NativeDrain.world (r.state (k + 1)).fleet).dispatch.issues issue <;>
      simp [saved, row] at draining
  | some control =>
    simp only [saved, Option.getD_some] at draining ⊢
    exact ⟨draining, trivial⟩

#print axioms endedWakeTicketKeepsDrainControl
#print axioms endedWakeTicketKeepsActiveDrain

#print axioms settledWakeTicketRecorded
#print axioms pendingWakeSettlesKeepingAnswer
#print axioms settledStartHasExactExit
#print axioms selectedWakeFailureRecordsResult

end Engine.V7.Contracts.Proofs.R9
