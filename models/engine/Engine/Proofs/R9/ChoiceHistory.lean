import Engine.Proofs.R9.ChoiceOpening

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
  cases s.native.limits with
  | none => exact .unchanged write
  | some limits =>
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

#print axioms choiceCandidateLossNamesWriter
#print axioms choiceCaptureRecordsIdleOnset

end Engine.V7.Contracts.Proofs.R9
