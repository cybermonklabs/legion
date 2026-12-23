import Engine.Proofs.R9.ChoiceOpening
import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.R9.WakeRegistrationOrigin
import Engine.Proofs.R9A.CurrentRunFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private inductive ChoiceUpdate (before after : RuleRunner.State) (event : RuleRunner.Event) : Prop where
  | unchanged (same : after.native.choice = before.native.choice)
  | capture (same : after.native.choice = before.native.choice.capture before.fleet after.fleet)
  | opening (key : EscalationKey) (owed : Nat) (selected : event = .openChoice key owed)
      (same : after.native.choice = before.native.choice.openChoice key owed)

private theorem choiceCaptured {s t : RuleRunner.State} {label : RuleRunner.Event}
    (write : t.native.choice = s.native.captureChoice s.fleet t.fleet) : ChoiceUpdate s t label := by
  unfold RuleRunner.NativeState.captureChoice at write
  split at write
  · exact .capture write
  · exact .unchanged write

private theorem fleetChoiceCaptured {s t : RuleRunner.State} {label : RuleRunner.Event} {event : TimedFleet.Event}
    (write : t.native.choice = (s.native.captureFleet s.fleet event t.fleet).choice) : ChoiceUpdate s t label := by
  change t.native.choice =
    (if s.native.limits.isSome && NativeChoice.observesFleet event then s.native.choice.capture s.fleet t.fleet else s.native.choice) at write
  split at write
  · exact .capture write
  · exact .unchanged write

private theorem gapChoiceCaptured {s t : RuleRunner.State} {label : RuleRunner.Event} {event : GapControls.Event}
    (write : t.native.choice = (s.native.captureGap s.fleet event t.fleet).choice) : ChoiceUpdate s t label := by
  unfold RuleRunner.NativeState.captureGap at write
  cases config : s.native.limits with
  | none => exact .unchanged (by simpa only [config] using write)
  | some limits =>
    simp only [config] at write
    cases event <;> first | exact .unchanged write | exact fleetChoiceCaptured write

private theorem choiceUpdate {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p e t) : ChoiceUpdate s t e := by
  cases step <;> first
    | exact .unchanged rfl
    | exact .opening _ _ rfl rfl
    | exact choiceCaptured rfl
    | exact fleetChoiceCaptured rfl
    | exact gapChoiceCaptured rfl
    | (unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact .unchanged rfl)
    | skip
  case drain =>
    expose_names
    cases e <;> first | exact .unchanged rfl | exact choiceCaptured rfl
  all_goals cases ‹RuleRunner.Ingress› <;> exact .unchanged rfl

/-- An idle candidate is retained; any loss is a real opening or a
capture that records the loss of the idle scope. -/
theorem choiceCandidateLossNamesWriter (r : Runner Original) (n : Nat) (key : EscalationKey) (since : Nat)
    (before : (r.state n).native.choice.candidate key since)
    (lost : ¬ (r.state (n + 1)).native.choice.candidate key since) :
    (∃ owed, r.event n = .openChoice key owed) ∨
      (r.state (n + 1)).native.choice.superseded key since ∧ ¬ NativeChoice.idleScope (timed (r.state (n + 1))) key := by
  cases tagged : r.senderEvent n with
  | some action =>
    rw [((r.senderMoveAt n action).mp tagged).2.1] at lost
    exact (lost before).elim
  | none =>
    have valid := r.valid n
    rw [tagged] at valid
    cases choiceUpdate valid.1 with
    | unchanged same => exact (lost (same.symm ▸ before)).elim
    | opening opened owed selected same =>
      by_cases exactKey : key = opened
      · subst opened
        exact Or.inl ⟨owed, selected⟩
      · exact (lost (same.symm ▸ (show ((r.state n).native.choice.openChoice opened owed).candidate key since from
          ⟨exactKey, before⟩))).elim
    | capture same =>
      by_cases idle : NativeChoice.idleScope (timed (r.state (n + 1))) key
      · exact (lost (same.symm ▸ (show ((r.state n).native.choice.capture (timed (r.state n))
          (timed (r.state (n + 1)))).candidate key since from Or.inl ⟨before, idle⟩))).elim
      · exact Or.inr ⟨same.symm ▸ (NativeChoice.State.captureInvalidatedCandidate _ _ _ key since before idle).2, idle⟩

/-- At an actual capture, a transition to a ready reader either preserves
an existing idle onset or records the new onset at that cut. -/
theorem choiceCaptureRecordsIdleOnset (before after : RuleRunner.State) (key : EscalationKey)
    (captured : after.native.choice = before.native.choice.capture before.fleet after.fleet)
    (ready : NativeChoice.ready after.fleet key) (notReady : ¬ NativeChoice.ready before.fleet key) :
    ∃ since, after.native.choice.candidate key since := by
  rw [captured]
  by_cases existing : ∃ since, before.native.choice.candidate key since
  · obtain ⟨since, candidate⟩ := existing
    exact ⟨since, Or.inl ⟨candidate, ready.1⟩⟩
  · exact ⟨after.fleet.now, Or.inr ⟨ready, notReady, fun since old => existing ⟨since, old⟩, rfl⟩⟩

/-- Loss of idle scope while holding an admitted run identifies the
exact new wait, terminal envelope, duty, or run replacement. At a
newly accepted wait the actual acceptance records the matching intent. -/
theorem idleScopeExitIsAuthoritative (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey)
    (before : NativeChoice.idleScope (timed (r.state n)) key)
    (after : ¬ NativeChoice.idleScope (timed (r.state (n + 1))) key) :
    IssueReplaced r (n + 1) key ∨ (∃ ask, CurrentWait (r.state (n + 1)) key ask) ∨
      (∃ duty, DutyOpen (r.state (n + 1)) key duty) ∨
      ∃ id req, (fleet (r.state (n + 1))).finalRequests id = some req ∧
        req.key = key ∧ (fleet (r.state (n + 1))).finalReplies id = none := by
  classical
  rcases Or.symm (R9A.currentOrIssueReplacement r n key before.1) with replaced | current
  · exact Or.inl replaced
  have held := currentAdmittedSlotStays r boot n key before.1 before.2.1
  by_cases wait : ∃ id ask, (world (r.state (n + 1))).daemon.personWaits key.issue = some id ∧
      (world (r.state (n + 1))).dispatch.personAsks id = some ask ∧ ask.key = key
  · obtain ⟨id, ask, accepted, stored, belongs⟩ := wait
    have configAt (j : Nat) := (r.configurationIsImmutable j).trans config
    have new : (world (r.state n)).daemon.personWaits key.issue ≠ some id := by
      intro incumbent
      obtain ⟨previous, known⟩ := acceptedWaitHasCommittedPayload r boot configAt n key.issue id incumbent
      have stays := (recordedWakeRowsPersist r n (n + 1) (Nat.le_succ _)).1 id previous known
      have same := Option.some.inj (stays.symm.trans stored)
      subst previous
      exact before.2.2.1 id ask incumbent known belongs
    exact Or.inr (Or.inl ⟨id, newAcceptedWaitHasCurrentIntent r boot (configAt n) key id ask current new accepted stored belongs⟩)
  by_cases request : ∃ id req, (fleet (r.state (n + 1))).finalRequests id = some req ∧
      req.key = key ∧ (fleet (r.state (n + 1))).finalReplies id = none
  · exact Or.inr (Or.inr (Or.inr request))
  refine Or.inr (Or.inr (Or.inl ?_))
  apply Classical.byContradiction
  intro noDuty
  apply after
  refine ⟨current, held, ?_, ?_, ?_⟩
  · intro id ask accepted stored belongs
    exact wait ⟨id, ask, accepted, stored, belongs⟩
  · intro id req stored belongs unanswered
    exact request ⟨id, req, stored, belongs, unanswered⟩
  · intro duty opened
    apply noDuty
    cases duty with
    | work id => exact ⟨.work id, opened⟩
    | refusal id => exact ⟨.refusal id, opened⟩
    | parent id => exact ⟨.parent id, opened⟩

#print axioms idleScopeExitIsAuthoritative

#print axioms choiceCandidateLossNamesWriter
#print axioms choiceCaptureRecordsIdleOnset

end Engine.V7.Contracts.Proofs.R9
