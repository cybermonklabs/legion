import Engine.Proofs.R9ARecovery.DecisionEffect
import Engine.Proofs.R9A.DrainBootService
import Engine.Proofs.R9A.WorkSubmission
import Engine.Proofs.Outbox.WorkProgress
import Engine.Proofs.R9A.DutyClockFrame
import Engine.Proofs.R9ARecovery.ActionHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private abbrev rejection (obligation transport : Nat) : TimedFleet.Event :=
  .base (.work (.rejectDecision obligation transport))

private theorem workRoute {event : RuleRunner.Event} {action : WorkAction}
    (seen : timedEvent event = some (.base (.work action))) :
    event = .fleet (.base (.work action)) ∨ event = .gap (.fleet (.base (.work action))) := by
  cases event <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun action => RuleRunner.Event.gap (.fleet action)) (Option.some.inj seen))
  case acceptReady => cases seen
  case recoverReady => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  case duties event =>
    cases event <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem selectedTimedWork {s t : RuleRunner.State} {p event action}
    (move : RuleRunner.Step Original s p event t) (seen : timedEvent event = some (.base (.work action))) :
    TimedFleet.Step s.fleet p (.base (.work action)) t.fleet := by
  rcases workRoute seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact actual
      | observed actual => cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
      · exact actual
      · cases observed
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

/-- Recurring lawful opportunities for this exact authored decision lead to
its own durable refusal. The selected event writes the reply and the duty;
the service hypothesis does not assume either write. -/
theorem recurringInvalidDecisionGetsExactRefusal (r : Runner Original) (service : DispatchService r)
    (n obligation : Nat) (decision : AuthoredDecision)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, ∃ event next,
      DecisionRejectionSelects obligation decision (r.state m) event ∧
      RuleRunner.Step (r.policy m) (r.state m) .dispatch event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event) :
    ∃ m ≥ n, ∃ transport owed,
      (world (r.state (m+1))).agents.decisions obligation = some decision ∧
      (world (r.state (m+1))).dispatch.workRejections obligation = some ⟨transport, decision⟩ ∧
      (fleet (r.state (m+1))).workReplies transport = some .preconditionFailed ∧
      (timed (r.state (m+1))).refusalDuties (.work transport) = some owed ∧ owed.key = decision.key := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, selects⟩ := service
  obtain ⟨m, later, _, exactSelected, transport, label⟩ := selects obligation decision n recurs
  have step := r.nativeStepAt m _ rfl (by
    intro action impossible
    rw [impossible] at label
    cases label)
  have original : r.policy m = Original := by simp [Runner.policy]
  rw [original] at step
  obtain ⟨d, wasAuthored, authored, envelope, _, reply, duty⟩ := timedReject (selectedTimedWork step label)
  have same := Option.some.inj (wasAuthored.symm.trans exactSelected.2.1)
  subst d
  exact ⟨m, later, transport, _, authored, envelope, reply, duty, rfl⟩

/-- With the exact applicable issue, persisted author authority and undecided
record, a lawful native decision can proceed, or Dispatch has a concrete
reason to reject it. A temporarily absent author stamp is not a refusal. -/
theorem readyOrDeterministicallyInvalid (w : World) (id : Nat) (d : AuthoredDecision)
    (owed : OwedRecord) (row : Issue) (debt : w.dispatch.obligations id = some owed)
    (same : owed.key = d.key) (found : w.dispatch.issues d.key.issue = some row)
    (scope : d.key = row.key d.key.issue) (active : row.active) (native : row.stepless = true)
    (authored : w.agents.decisions id = some d) (undecided : w.dispatch.decided id = none)
    (unrefused : w.dispatch.workRejections id = none)
    (authority : ∃ stamp, w.daemon.architectAuthority d.key = some stamp) :
    (DispatchDuty.commit id d).effect.ready w ∨ w.workDecisionInvalid d row := by
  by_cases invalid : w.workDecisionInvalid d row
  · exact Or.inr invalid
  · obtain ⟨stamp, foundAuthority⟩ := authority
    have matching : stamp = d.architectAttempt :=
      Classical.byContradiction fun wrong => invalid (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨stamp, foundAuthority, wrong⟩)))))
    have report : d.request.report = d.work.report :=
      Classical.byContradiction fun wrong => invalid (Or.inl wrong)
    have request : d.request.runEpoch = d.key.epoch :=
      Classical.byContradiction fun wrong => invalid (Or.inr (Or.inl wrong))
    have actor : d.actor = row.custody.architect :=
      Classical.byContradiction fun wrong => invalid (Or.inr (Or.inr (Or.inl wrong)))
    have mode : d.modeEpoch = row.modeEpoch :=
      Classical.byContradiction fun wrong => invalid (Or.inr (Or.inr (Or.inr (Or.inl wrong))))
    have claim : w.canClaimWorker d :=
      Classical.byContradiction fun wrong => invalid (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr wrong)))))
    have epoch := congrArg EscalationKey.epoch scope
    change d.key.epoch = row.row.basis.epoch at epoch
    refine Or.inl ⟨owed, row, put (w.dispatch.work d.key.issue) d.request (some d.work), debt,
      same, found, authored, ⟨scope, actor, native, mode, active, unrefused, claim⟩, undecided, ?_⟩
    have aligned : row.row.basis.epoch = d.request.runEpoch := epoch.symm.trans request.symm
    simp [V3.writeWork, aligned, foundAuthority, matching, report, claim.1]

#print axioms recurringInvalidDecisionGetsExactRefusal
#print axioms readyOrDeterministicallyInvalid

private theorem workAnswerEffect {s t : WorkState} {owner transport}
    (move : WorkStep s owner (.answer transport) t) (id : Nat) (d : AuthoredDecision)
    (queued : s.requests transport = some (.commit id d))
    (authored : s.engine.world.agents.decisions id = some d) :
    t.engine.world.dispatch.decided id = some d.work ∨
      (t.requests transport = some (.commit id d) ∧ t.replies transport = some .preconditionFailed ∧
        t.engine.world.agents.decisions id = some d ∧
        t.engine.world.dispatch.issues = s.engine.world.dispatch.issues) := by
  cases move
  case execute =>
    expose_names
    have exactDuty := Option.some.inj (sent.symm.trans queued)
    subst duty
    cases commit
    exact Or.inl (by simp [put])
  case replay =>
    expose_names
    have exactDuty := Option.some.inj (sent.symm.trans queued)
    subst duty
    exact Or.inl completed.2
  case refuse =>
    expose_names
    have exactDuty := Option.some.inj (sent.symm.trans queued)
    subst duty
    exact Or.inr ⟨queued, by simp [WorkState.refuse, put], authored, rfl⟩

private theorem fleetAnswerEffect {s t : Fleet.State} {owner transport}
    (move : Fleet.Step s owner (.work (.answer transport)) t) (id : Nat) (d : AuthoredDecision)
    (queued : s.workRequests transport = some (.commit id d))
    (authored : s.engine.world.agents.decisions id = some d) :
    t.engine.world.dispatch.decided id = some d.work ∨
      (t.workRequests transport = some (.commit id d) ∧ t.workReplies transport = some .preconditionFailed ∧
        t.engine.world.agents.decisions id = some d ∧ t.engine.world.dispatch.issues = s.engine.world.dispatch.issues) := by
  cases move
  exact workAnswerEffect (‹WorkStep _ _ _ _›) id d queued authored

/-- The selected answer for this exact submitted decision cannot answer a
different obligation with the same report. A current native refusal opens
its own architect duty on the same reply edge. -/
theorem queuedDecisionAnswerRecordsOutcome (r : Runner Original) (n id transport : Nat) (d : AuthoredDecision)
    (label : Seen r n (.base (.work (.answer transport))))
    (authored : (world (r.state n)).agents.decisions id = some d)
    (queued : (fleet (r.state n)).workRequests transport = some (.commit id d))
    (current : (timed (r.state n)).current d.key)
    (native : ∀ row, (world (r.state n)).dispatch.issues d.key.issue = some row → row.stepless = true) :
    (world (r.state (n+1))).dispatch.decided id = some d.work ∨
      ((world (r.state (n+1))).agents.decisions id = some d ∧
        (fleet (r.state (n+1))).workRequests transport = some (.commit id d) ∧
        (fleet (r.state (n+1))).workReplies transport = some .preconditionFailed ∧
        ∃ refusal, (timed (r.state (n+1))).refusalDuties (.work transport) = some refusal ∧ refusal.key = d.key) := by
  have move := r.nativeStepAt n _ rfl (by
    intro a wrong
    change timedEvent (r.event n) = _ at label
    rw [wrong] at label
    cases label)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at move
  let s := r.state n
  let t := r.state (n+1)
  have timedMove : TimedFleet.Step s.fleet (r.owner n) (.base (.work (.answer transport))) t.fleet :=
    selectedTimedWork move label
  have effect (f g : TimedFleet.State) (p : Part)
      (actual : TimedFleet.Step f p (.base (.work (.answer transport))) g)
      (queued : f.fleet.workRequests transport = some (.commit id d))
      (authored : (NativeDuties.world f).agents.decisions id = some d)
      (current : f.current d.key)
      (native : ∀ row, (NativeDuties.world f).dispatch.issues d.key.issue = some row → row.stepless = true) :
      (NativeDuties.world g).dispatch.decided id = some d.work ∨
        ((NativeDuties.world g).agents.decisions id = some d ∧
          g.fleet.workRequests transport = some (.commit id d) ∧ g.fleet.workReplies transport = some .preconditionFailed ∧
          ∃ refusal, g.refusalDuties (.work transport) = some refusal ∧ refusal.key = d.key) := by
    cases actual
    expose_names
    rcases fleetAnswerEffect (‹Fleet.Step _ _ _ _›) id d queued authored with decided | ⟨stored, reply, saved, same⟩
    · exact Or.inl (by simpa only [NativeDuties.world, afterBaseFleet] using decided)
    · obtain ⟨row, known, sameKey, active⟩ := current
      have found : next.engine.world.dispatch.issues d.key.issue = some row := (congrFun same _).trans known
      let action : Fleet.Action := .work (.answer transport)
      have recorded : newRefusal action next = some (.work transport, d.key) := by
        simp only [action, newRefusal, stored, reply]
        change (match next.engine.world.dispatch.issues d.key.issue with
          | none => none
          | some x =>
            letI : Decidable x.active := by unfold Issue.active; infer_instance
            if x.key d.key.issue = d.key ∧ x.active ∧ x.stepless = true then some d.key else none
          ).map (fun key => (RefusalAddress.work transport, key)) = some (.work transport, d.key)
        rw [found]
        exact congrArg (Option.map (fun key => (RefusalAddress.work transport, key)))
          (ite_eq_left ⟨sameKey.symm, active, native row known⟩)
      apply Or.inr
      change (NativeDuties.world (f.afterBase action next)).agents.decisions id = some d ∧ _
      refine ⟨?_, ?_, ?_, ⟨d.key, f.now + f.startLimit⟩, ?_, rfl⟩
      · simpa only [NativeDuties.world, afterBaseFleet] using saved
      · simpa only [afterBaseFleet] using stored
      · simpa only [afterBaseFleet] using reply
      · rw [TimedFleet.State.afterBase, recorded]
        simp [put]
  exact effect s.fleet t.fleet (r.owner n) timedMove queued authored current native

#print axioms queuedDecisionAnswerRecordsOutcome

private theorem rejectionEnabled (s : RuleRunner.State) (limits : Limits) (id transport : Nat)
    (d : AuthoredDecision)
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (coherent : s.keepsMode s.fleet) (valid : (fleet s).work.mayRejectDecision id d)
    (fresh : (fleet s).workRequests transport = none) (pending : (fleet s).workReplies transport = none)
    (owns : RuleRunner.nativeDeciderOwns s.native.drain s.fleet d.key)
    (live : (s.native.drain.ledger s.fleet d.key.issue).process ≠ .crashed)
    (unsettled : (s.native.drain.rows d.key.issue).dispositions (.workDecision, id) = none) :
    ∃ event t, DecisionRejectionSelects id d s event ∧
      RuleRunner.Step Original s .dispatch event t ∧ RuleRunner.NativeUrgency.permits Original s event := by
  let next := (fleet s).work.rejectDecision id transport d
  let f := s.fleet.afterBase (.work (.rejectDecision id transport)) ((fleet s).applyWork next)
  have step : TimedFleet.Step s.fleet .dispatch (rejection id transport) f :=
    .base _ _ _ _ (.work _ _ _ _ (.rejectDecision _ id transport d valid fresh pending) trivial) trivial trivial
  have issues : (NativeDrain.world f).dispatch.issues = (NativeDrain.world s.fleet).dispatch.issues := by
    change (s.fleet.afterBase _ _).fleet.engine.world.dispatch.issues = _
    rw [afterBaseFleet]
    rfl
  have kept : s.keepsMode f := by
    intro issue attached
    obtain ⟨row, found, epoch, mode⟩ := coherent issue attached
    exact ⟨row, (congrFun issues issue).trans found, epoch, mode⟩
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have native : Original.permitsNativeFleet s (rejection id transport) f := by
    simp only [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨normal, d, valid.2.1, owns, live, unsettled⟩
  have drain : Original.permitsDrainFleet s (rejection id transport) f := by
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun issue row found => ⟨row, (congrFun issues issue).trans found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have urgent : ∀ e, RuleRunner.NativeUrgency.permits Original s e := fun _ => Or.inr (Or.inl normal)
  cases route : s.gap with
  | none =>
    exact ⟨.fleet (rejection id transport), _, ⟨valid, transport, rfl⟩,
      .fleet s (.native step) (RuleRunner.State.keepsModeAtOfKeepsMode kept) route
        trivial (Or.inl rfl) native drain, urgent _⟩
  | some cursor =>
    have edge : GapControls.Step Original.gap (cursor.withFleet s.fleet) .dispatch
        (.fleet (rejection id transport)) ((cursor.withFleet s.fleet).afterFleet .dispatch f) :=
      .native _ step (Or.inl (by decide)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet (rejection id transport)) f :=
      by simpa [RuleRunner.Rules.permitsNativeGap, configured] using native
    have drainGap : Original.permitsDrainGap s (.fleet (rejection id transport)) f :=
      by simpa [RuleRunner.Rules.permitsDrainGap, configured] using drain
    exact ⟨.gap (.fleet (rejection id transport)), _, ⟨valid, transport, rfl⟩,
      .gap s route edge (RuleRunner.State.keepsModeAtOfKeepsMode kept)
        (Or.inl rfl) nativeGap drainGap, urgent _⟩

/-- A deterministically rejected exact decision does not need a successful
enqueue or a synthetic sender request. After the current drain is up,
Dispatch can choose a fresh reply address at a quiet sample. -/
theorem stableNativeInvalidDecisionGetsRefused (r : Runner Original) (boot : Boots r)
    (service : DispatchService r) (limits : Limits) (cfg : (r.state 0).native.limits = some limits)
    (n id : Nat) (d : AuthoredDecision)
    (kept : ∀ m ≥ n,
      let s := r.state m
      s.keepsMode s.fleet ∧ (fleet s).work.mayRejectDecision id d ∧
        RuleRunner.nativeDeciderOwns s.native.drain s.fleet d.key ∧
        (s.native.drain.rows d.key.issue).dispositions (.workDecision, id) = none) :
    ∃ m ≥ n, ∃ transport owed,
      (world (r.state (m+1))).agents.decisions id = some d ∧
      (world (r.state (m+1))).dispatch.workRejections id = some ⟨transport, d⟩ ∧
      (fleet (r.state (m+1))).workReplies transport = some .preconditionFailed ∧
      (timed (r.state (m+1))).refusalDuties (.work transport) = some owed ∧ owed.key = d.key := by
  apply recurringInvalidDecisionGetsExactRefusal r service n id d
  intro k after
  obtain ⟨m, later, quiet, live⟩ :=
    R9A.eventuallyQuietLiveDrain r boot service cfg k d.key.issue
      (fun j since => (kept j (Nat.le_trans after since)).1)
  obtain ⟨coherent, invalid, owns, unsettled⟩ := kept m (Nat.le_trans after later)
  obtain ⟨transport, fresh, pending⟩ := R9A.freshWorkId r boot m
  have configured := (r.configurationIsImmutable m).trans cfg
  obtain ⟨event, next, select, step, urgent⟩ :=
    rejectionEnabled (r.state m) limits id transport d configured quiet coherent invalid fresh pending owns live unsettled
  have policy : r.policy m = Original := by simp [Runner.policy]
  exact ⟨m, later, event, next, select, by simpa only [policy] using step, by simpa only [policy] using urgent⟩

#print axioms stableNativeInvalidDecisionGetsRefused

/-- An already submitted authored decision receives its own outcome while
its issue still uses the native decider. Dispatch's actual answer reads the
saved transport, even if the original author has since departed. -/
theorem queuedNativeDecisionEventuallyRecordsOutcome (r : Runner Original) (boot : Boots r)
    (service : DispatchService r) (limits : Limits) (cfg : ∀ m, (r.state m).native.limits = some limits)
    (n id transport : Nat) (d : AuthoredDecision)
    (stored : (fleet (r.state n)).workRequests transport = some (.commit id d))
    (waiting : (fleet (r.state n)).workReplies transport = none)
    (kept : ∀ m ≥ n,
      (world (r.state m)).agents.decisions id = some d ∧ (timed (r.state m)).current d.key ∧
      ∀ row, (world (r.state m)).dispatch.issues d.key.issue = some row → row.stepless = true) :
    ∃ m ≥ n, (world (r.state m)).dispatch.decided id = some d.work ∨
      ((world (r.state m)).agents.decisions id = some d ∧
        (fleet (r.state m)).workRequests transport = some (.commit id d) ∧
        (fleet (r.state m)).workReplies transport = some .preconditionFailed ∧
        ∃ refusal, (timed (r.state m)).refusalDuties (.work transport) = some refusal ∧ refusal.key = d.key) := by
  obtain ⟨m, later, seen, saved, _⟩ :=
    Outbox.workReplyAnswerEdge r boot service limits cfg n transport (.commit id d) stored waiting
  obtain ⟨authored, current, native⟩ := kept m later
  exact ⟨m+1, Nat.le_succ_of_le later, queuedDecisionAnswerRecordsOutcome r m id transport d seen authored saved current native⟩

#print axioms queuedNativeDecisionEventuallyRecordsOutcome

theorem decisionDebtPersists (r : Runner Original) (n m id : Nat) (later : n ≤ m)
    (owed : OwedRecord) (known : (world (r.state n)).dispatch.obligations id = some owed) :
    (world (r.state m)).dispatch.obligations id = some owed := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => simpa only [Nat.add_zero] using known
  | succ k ih => exact R9A.workDeadlineStable r (n+k) id owed ih

/-- Sampling an obligation before its decision, or long after, cannot
substitute another run key or restart the obligation's clock. -/
theorem authoredDecisionUsesObservedDebt (r : Runner Original) (boot : Boots r) (n m id : Nat)
    (owed : OwedRecord) (d : AuthoredDecision) (later : n ≤ m)
    (known : (world (r.state n)).dispatch.obligations id = some owed)
    (authored : (world (r.state m)).agents.decisions id = some d) :
    owed.key = d.key ∧ (world (r.state m)).dispatch.obligations id = some owed := by
  obtain ⟨born, before, debt, _, _, _, original, key, _⟩ :=
    storedDecisionHasExactAuthoredDebt r boot m id d authored
  have debtAtDecision := decisionDebtPersists r born m id (Nat.le_of_lt before) debt original
  have owedAtDecision := decisionDebtPersists r n m id later owed known
  have same := Option.some.inj (debtAtDecision.symm.trans owedAtDecision)
  subst debt
  exact ⟨key, owedAtDecision⟩

#print axioms authoredDecisionUsesObservedDebt
#print axioms decisionDebtPersists

end Engine.V7.Contracts.Proofs.R9ARecovery
