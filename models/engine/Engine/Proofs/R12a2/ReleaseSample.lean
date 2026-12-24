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
    cases s.native.limits <;>
      simp [releaseSample, Rules.allowsNormal, quiet]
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
    exact NativeDrain.afterFleetUnchanged (fun i a => ⟨noQueue i a, noCommit i a⟩)
  have nativeFrame : s.native.captureFleet s.fleet releaseSample s.fleet = s.native := by
    change s.native.drain.afterFleet s.fleet (.base .clock) s.fleet = s.native.drain at drainFrame
    generalize s.native = ledger at metering drainFrame ⊢
    rcases ledger with ⟨ready, saved, stop, limits, buffered, spent, workers, sources, drain, duties, dutyDrain,
      firstDeliveryAt, finalization, ends, pending, blockers, verdict, debt, choice, queued⟩
    cases limits <;> cases queued <;> cases phase : s.fleet.fleet.release <;>
      simp [releaseSample, NativeState.captureFleet, NativeState.afterFleet, NativeChoice.observesFleet,
        NativeDuties.State.captureFleet, metering, drainFrame, phase] <;>
      first | exact ⟨rfl, rfl, rfl⟩ | exact ⟨rfl, rfl⟩ | rfl
  have keep : s.keepsModeAt (.fleet releaseSample) s.fleet := by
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
