import Engine.Proofs.R12a.WorkerLaunch

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def reader : SessionId := 3
private def duty : Nat := 4
private def afterChoice (merge : OpaqueMerge.State) : RuleRunner.State := Proofs.R12a.workerTapeState merge 9
private def endLabel : TimedFleet.Event := .base (.engine (.engine (.attemptEnded reader)))

private def ended (s : TimedFleet.State) : TimedFleet.State :=
  let w := s.fleet.engine.world
  s.afterBase endLabel.project { s.fleet with engine := { s.fleet.engine with world := {
    w with daemon := { w.daemon with attempts := put w.daemon.attempts reader (some ⟨key, .architect, .ended⟩) } } } }

private theorem readerEnds (merge : OpaqueMerge.State) :
    ∃ after, RuleRunner.Step Original (afterChoice merge) .daemon (.fleet endLabel) after ∧ after.fleet = ended (timed (afterChoice merge)) := by
  let s := afterChoice merge
  let t := ended s.fleet
  have core : Move (world s) .daemon (.attemptEnded reader) (NativeDrain.world t) :=
    .endAttempt _ reader ⟨key, .architect, .running⟩ rfl (by decide)
  have engine : Engine.V7.Step s.fleet.fleet.engine .daemon (.engine (.attemptEnded reader)) t.fleet.engine :=
    .engine _ _ _ _ core rfl
  have stepped : TimedFleet.Step s.fleet .daemon endLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ engine trivial trivial) trivial ⟨⟨key, .architect, .running⟩, rfl, rfl⟩
  have cap : Original.permitsDrainFleet s endLabel t := by
    refine ⟨fun i x before => ⟨x, before, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect found
      cases kind <;> cases found
    · rintro i ⟨kind, id⟩ found
      cases kind <;> cases found
  exact ⟨_, .fleet s (.native stepped) (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ no; cases no))
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ cap, rfl⟩

/-- The configured connect and durable source are real prefix events. Its
first reader may leave before reading, retaining the exact open row and
clock, or it may take the genuine same-ID receipt on the other branch. -/
theorem readyReaderCanDepartBeforeFirstRead (merge : OpaqueMerge.State) :
    let s := afterChoice merge
    ∃ after,
      RuleRunner.Step Original (Proofs.R12a.workerTapeState merge 7) .daemon (.acceptReady reader)
        (Proofs.R12a.workerTapeState merge 8) ∧
      RuleRunner.Step Original (Proofs.R12a.workerTapeState merge 8) .dispatch (.openChoice key duty) s ∧
      (world s).currentArchitect key reader ∧ s.native.duties.reads (.work duty, reader) = none ∧
      RuleRunner.Step Original s .daemon (.fleet endLabel) after ∧
      ¬ (world after).currentArchitect key reader ∧
      (world after).dispatch.obligations duty = some ⟨key, 0, 1⟩ ∧
      DutyClock after (.work duty) = DutyClock s (.work duty) ∧
      RuleRunner.Step Original s .daemon (.dutyInput (.work duty) reader) (Proofs.R12a.workerTapeState merge 10) ∧
      (Proofs.R12a.workerTapeState merge 10).native.duties.reads (.work duty, reader) = some key := by
  obtain ⟨after, endStep, fleetEq⟩ := readerEnds merge
  have readAt : RuleRunner.Step Original (afterChoice merge) .daemon (.dutyInput (.work duty) reader)
      (Proofs.R12a.workerTapeState merge 10) := (Proofs.R12a.workerTapeStep merge 9 (by decide)).1
  have connects := (Proofs.R12a.workerTapeStep merge 7 (by decide)).1
  have opened := (Proofs.R12a.workerTapeStep merge 8 (by decide)).1
  refine ⟨after, connects, opened, ⟨rfl, rfl⟩, rfl, endStep, ?_, ?_, ?_, readAt, rfl⟩
  · intro still
    have row := still.2
    change after.fleet.fleet.engine.world.daemon.attempts reader = some ⟨key, .architect, .running⟩ at row
    rw [fleetEq] at row
    cases row
  · change after.fleet.fleet.engine.world.dispatch.obligations duty = _
    rw [fleetEq]
    rfl
  · change (after.fleet.fleet.engine.world.dispatch.obligations duty).map _ = _
    rw [fleetEq]
    rfl

#print axioms readyReaderCanDepartBeforeFirstRead

end Engine.V7.Contracts.Proofs.R9A
