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

private def readerEnded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := afterChoice merge
  let t := ended s.fleet
  { s with fleet := t, native := s.native.captureFleet s.fleet endLabel t }

private theorem readerEnds (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (afterChoice merge) .daemon (.fleet endLabel) (readerEnded merge) := by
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
  exact .fleet s (.native stepped) (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ no; cases no))
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ cap

/-- The configured connect and durable source are real prefix events. Its
first reader may leave before reading, retaining the exact open row and
clock and a replacement remains owed. The matching branch takes the genuine
same-ID receipt. -/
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
      ArchitectOwed after key ∧
      RuleRunner.Step Original s .daemon (.dutyInput (.work duty) reader) (Proofs.R12a.workerTapeState merge 10) ∧
      (Proofs.R12a.workerTapeState merge 10).native.duties.reads (.work duty, reader) = some key := by
  let after := readerEnded merge
  have readAt : RuleRunner.Step Original (afterChoice merge) .daemon (.dutyInput (.work duty) reader)
      (Proofs.R12a.workerTapeState merge 10) := (Proofs.R12a.workerTapeStep merge 9 (by decide)).1
  have connects := (Proofs.R12a.workerTapeStep merge 7 (by decide)).1
  have opened := (Proofs.R12a.workerTapeStep merge 8 (by decide)).1
  refine ⟨after, connects, opened, ⟨rfl, rfl⟩, rfl, readerEnds merge, ?_, rfl, rfl, ?_, readAt, rfl⟩
  · intro still
    have row := still.2
    change put (put (fun _ : SessionId => (none : Option Attempt)) reader
      (some ⟨key, .architect, .running⟩)) reader (some ⟨key, .architect, .ended⟩) reader =
        some ⟨key, .architect, .running⟩ at row
    simp [put] at row
  · let row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
    refine ⟨?_, ?_, ⟨row, rfl, rfl, rfl, rfl, rfl⟩⟩
    · refine ⟨row, ⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl,
        ?_, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
      rintro ⟨ask, intent, absent, _⟩
      cases absent
    · rintro ⟨id, a, known, _, _, phase⟩
      change put (put (put (fun _ : SessionId => (none : Option Attempt)) reader
        (some ⟨key, .architect, .pending⟩)) reader (some ⟨key, .architect, .running⟩))
        reader (some ⟨key, .architect, .ended⟩) id = some a at known
      by_cases same : id = reader
      · subst id
        have exactAttempt : (⟨key, .architect, .ended⟩ : Attempt) = a :=
          Option.some.inj (by simpa only [put, if_pos rfl] using known)
        subst a
        cases phase <;> contradiction
      · simp [put, same] at known

#print axioms readyReaderCanDepartBeforeFirstRead

end Engine.V7.Contracts.Proofs.R9A
