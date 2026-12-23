import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

def releaseSample : TimedFleet.Event := .base .clock

/-- The composed model has a real no-write observation distinct from its
advancing clock. It is used only to align finite paired samples, never to
satisfy the advancing-clock premise. -/
theorem releaseSampleStep {rules : Rules} {s : RuleRunner.State}
    (parent : rules.parent = .original) (gap : s.gap = none)
    (attachment : s.modeIssue = none) (quiet : s.native.pendingInput = none) :
    RuleRunner.Step rules s .daemon (.fleet releaseSample) s := by
  have noQueue : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet s.fleet releaseSample i a = none := by
    rintro _ ⟨kind, _⟩
    cases kind <;> rfl
  have noCommit : ∀ i a, NativeDrain.captureCommit s.fleet s.fleet releaseSample i a = false := by
    rintro _ ⟨kind, _⟩
    cases kind <;> rfl
  have native : rules.permitsNativeFleet s releaseSample s.fleet := by
    unfold Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨by simp [Rules.allowsNormal, quiet], trivial⟩
  have drain : rules.permitsDrainFleet s releaseSample s.fleet := by
    unfold Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
      · intro i a effect queued
        rw [noQueue] at queued
        cases queued
      · intro i a committed
        rw [noCommit] at committed
        cases committed
  have metering : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have drainFrame : s.native.drain.afterFleet s.fleet releaseSample s.fleet = s.native.drain := by
    simp [NativeDrain.State.afterFleet, noQueue, noCommit]
  have releaseFrame : (s.native.pendingRelease.bind fun queued =>
      match s.fleet.fleet.release, s.fleet.fleet.release with
      | .ready _, .active _ => none
      | _, _ => some queued) = s.native.pendingRelease := by
    cases s.native.pendingRelease <;> cases s.fleet.fleet.release <;> rfl
  have nativeFrame : s.native.captureFleet s.fleet releaseSample s.fleet = s.native := by
    cases configured : s.native.limits with
    | none =>
      simp only [NativeState.captureFleet, NativeState.afterFleet, configured, Option.isSome_none,
        Bool.false_eq_true, ite_false, Bool.false_and, releaseFrame]
      rfl
    | some limits =>
      simp only [NativeState.captureFleet, NativeState.afterFleet, configured, Option.isSome_some,
        ite_true, metering, drainFrame, releaseFrame, releaseSample, NativeChoice.observesFleet,
        Bool.and_false, Bool.false_eq_true, ite_false, NativeDuties.State.captureFleet]
      rfl
  have keep : s.keepsMode s.fleet := by
    intro i missing
    rw [attachment] at missing
    cases missing
  have move : TimedFleet.Step s.fleet .daemon releaseSample s.fleet :=
    .base _ _ _ _ (.clock _) trivial trivial
  have edge := RuleRunner.Step.fleet (rules := rules) s (.native move) keep gap trivial (.inl parent) native drain
  simpa only [nativeFrame] using edge

#print axioms releaseSample
#print axioms releaseSampleStep

end Engine.V7.Contracts.Proofs.R12a2
