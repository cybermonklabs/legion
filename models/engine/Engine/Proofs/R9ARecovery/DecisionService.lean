import Engine.Proofs.R9ARecovery.DecisionEffect

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private abbrev rejection (obligation transport : Nat) : TimedFleet.Event :=
  .base (.work (.rejectDecision obligation transport))

private theorem rejectRoute {event : RuleRunner.Event} {obligation transport : Nat}
    (seen : timedEvent event = some (rejection obligation transport)) :
    event = .fleet (rejection obligation transport) ∨ event = .gap (.fleet (rejection obligation transport)) := by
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
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event, rejection] at seen

private theorem selectedTimedRejection {s t : RuleRunner.State} {p event obligation transport}
    (move : RuleRunner.Step Original s p event t) (seen : timedEvent event = some (rejection obligation transport)) :
    TimedFleet.Step s.fleet p (rejection obligation transport) t.fleet := by
  rcases rejectRoute seen with rfl | rfl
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
    | dropChildFailureDuty => cases seen
  · cases move
    case gapDropChildFailureDuty => cases seen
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
  obtain ⟨d, wasAuthored, authored, envelope, _, reply, duty⟩ := timedReject (selectedTimedRejection step label)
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

end Engine.V7.Contracts.Proofs.R9ARecovery
