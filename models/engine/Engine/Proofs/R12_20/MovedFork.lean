import Engine.Proofs.R12_20.FaultEdges

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts TimedFleet

private abbrev movedRules (old new : ParentDutyKey) : Rules := { fleet := .skipsMovedParentReconciliation old new }
private abbrev cancel (old : ParentDutyKey) : TimedFleet.Event := .base (.engine (.cancelParentChoice old))
private abbrev enqueue (new : ParentDutyKey) : TimedFleet.Event := .base (.engine (.enqueue new))

/-- On the configured selected route, the very same stale cancellation and
new enqueue are both genuinely legal and can both be taken at the same end
state, leaving the old choice and new request unwritten. -/
theorem configuredMovedChildStutters (s : RuleRunner.State) (old new : ParentDutyKey)
    (limits : NativeTiming.Limits) (configured : s.native.limits = some limits)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none) (quiet : s.native.pendingInput = none)
    (stale : Audit.MovedParentReconciliation s.fleet old new)
    (retainsOnCancel : s.native.captureFleet s.fleet (cancel old) s.fleet = s.native)
    (retainsOnEnqueue : s.native.captureFleet s.fleet (enqueue new) s.fleet = s.native)
    (cancelled enqueued : TimedFleet.State)
    (canCancel : TimedFleet.Step s.fleet .dispatch (cancel old) cancelled)
    (canEnqueue : TimedFleet.Step s.fleet .daemon (enqueue new) enqueued)
    (envelope : NativeTiming.parentEnvelope s.fleet enqueued new limits) :
    RuleRunner.Step (movedRules old new) s .dispatch (.fleet (cancel old)) s ∧
    RuleRunner.Step (movedRules old new) s .daemon (.fleet (enqueue new)) s := by
  let rules := movedRules old new
  have ⟨takeCancel, takeEnqueue⟩ := movedReconciliationTakesBothWithoutWriting s.fleet cancelled enqueued old new stale canCancel canEnqueue
  have stays (event : TimedFleet.Event) : s.keepsModeAt (.fleet event) s.fleet := by
    apply RuleRunner.State.keepsModeAtOfKeepsMode
    intro issue h
    rw [unattached] at h
    cases h
  have cancelNative : rules.permitsNativeFleet s (cancel old) s.fleet := by
    simp only [RuleRunner.Rules.permitsNativeFleet, configured, cancel]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], fun _ _ => ⟨enqueued, canEnqueue, envelope⟩⟩
  have enqueueNative : rules.permitsNativeFleet s (enqueue new) s.fleet := by
    simp only [RuleRunner.Rules.permitsNativeFleet, configured, enqueue]
    refine ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], ?_, fun _ _ => ⟨enqueued, canEnqueue, envelope⟩⟩
    intro entry blank present
    rw [blank] at present
    cases present
  have cancelDrain : rules.permitsDrainFleet s (cancel old) s.fleet := by
    rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ effect written; cases kind <;> cases written
    · rintro _ ⟨kind, id⟩ written; cases kind <;> cases written
  have enqueueDrain : rules.permitsDrainFleet s (enqueue new) s.fleet := by
    rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ effect written; cases kind <;> cases written
    · rintro _ ⟨kind, id⟩ written; cases kind <;> cases written
  have c := RuleRunner.Step.fleet (rules := rules) s takeCancel (stays _) ungapped trivial (Or.inl rfl) cancelNative cancelDrain
  have e := RuleRunner.Step.fleet (rules := rules) s takeEnqueue (stays _) ungapped trivial (Or.inl rfl) enqueueNative enqueueDrain
  exact ⟨by rw [retainsOnCancel] at c; exact c, by rw [retainsOnEnqueue] at e; exact e⟩

#print axioms configuredMovedChildStutters

end Engine.V7.Proofs.R12_20
