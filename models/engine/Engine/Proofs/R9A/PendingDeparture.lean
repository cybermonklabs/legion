import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def pendingKey : EscalationKey := ⟨0, 0⟩
private def ordinaryEnd : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 3)))

private def endedFleet (s : TimedFleet.State) : TimedFleet.State :=
  let w := s.fleet.engine.world
  s.afterBase ordinaryEnd.project { s.fleet with engine := { s.fleet.engine with world := {
    w with daemon := { w.daemon with attempts := put w.daemon.attempts 3 (some ⟨pendingKey, .architect, .ended⟩) } } } }

/-- A configured sent attempt can end before any ready or timeout handler.
The ordinary end writes neither a timeout nor an obsolete start result. -/
theorem sentPendingCanEndWithoutStartResult (merge : OpaqueMerge.State) :
    let s := RuleRunner.grantLaunchState merge 6
    ∃ after, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      (timed s).pending 3 ⟨pendingKey, .architect, 1⟩ ∧ (timed s).sent 3 = some () ∧
      RuleRunner.Step Original s .daemon (.fleet ordinaryEnd) after ∧
      (world after).daemon.attempts 3 = some ⟨pendingKey, .architect, .ended⟩ ∧
      (timed after).results 3 = none ∧ (fleet after).engine.failures 3 = none := by
  let s := RuleRunner.grantLaunchState merge 6
  let t := endedFleet s.fleet
  have core : Move (world s) .daemon (.attemptEnded 3) (NativeDrain.world t) :=
    .endAttempt _ 3 ⟨pendingKey, .architect, .pending⟩ rfl (by decide)
  have engine : Engine.V7.Step s.fleet.fleet.engine .daemon (.engine (.attemptEnded 3)) t.fleet.engine :=
    .engine _ _ _ _ core trivial
  have step : TimedFleet.Step s.fleet .daemon ordinaryEnd t :=
    .base _ _ _ _ (.engine _ _ _ _ engine trivial trivial) trivial trivial
  have guard : Original.permitsNativeFleet s ordinaryEnd t := ⟨trivial, trivial⟩
  have capture : Original.permitsDrainFleet s ordinaryEnd t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect found
      cases kind <;> cases found
    · rintro i ⟨kind, id⟩ found
      cases kind <;> cases found
  exact ⟨_, ?_, ⟨rfl, rfl, rfl⟩, rfl,
    .fleet s (.native step) (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ impossible; cases impossible))
      rfl trivial (Or.inl rfl) guard capture, rfl, rfl, rfl⟩
  have p0 : RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge 2) :=
    .next (.next .initial (RuleRunner.grantLaunchStep merge 0 (by decide))) (RuleRunner.grantLaunchStep merge 1 (by decide))
  have p1 : RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge 4) :=
    .next (.next p0 (RuleRunner.grantLaunchStep merge 2 (by decide))) (RuleRunner.grantLaunchStep merge 3 (by decide))
  exact .next (.next p1 (RuleRunner.grantLaunchStep merge 4 (by decide))) (RuleRunner.grantLaunchStep merge 5 (by decide))

#print axioms sentPendingCanEndWithoutStartResult

end Engine.V7.Contracts.Proofs.R9A
