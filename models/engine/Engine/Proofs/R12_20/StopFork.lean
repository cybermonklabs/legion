import Engine.Proofs.R12b.ParentScript
import Engine.Proofs.R12_20.FaultEdges

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts TimedFleet R12b.ParentTrace

abbrev splitRules : Rules := { fleet := .splitsParentStop }
private abbrev stopChoice : ParentChoice := ⟨0, 3, 0, .stopParent⟩
private abbrev parentRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev authority : EscalationKey := ⟨0, 0⟩
private abbrev stopLabel : TimedFleet.Event := .base (.engine (.stopForChild duty))
private abbrev chooseLabel : TimedFleet.Event := .base (.engine (.decide duty))

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def choiceFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := personWaitingDelivered merge
  s.fleet.afterBase (.engine (.decide duty)) { (fleet s) with engine := { (fleet s).engine with
    parentChoices := put (fleet s).engine.parentChoices duty (some stopChoice) } }

def stopReady (merge : OpaqueMerge.State) : RuleRunner.State :=
  capture (personWaitingDelivered merge) chooseLabel (choiceFleet merge)

private theorem chooseParentStop (merge : OpaqueMerge.State) :
    TimedFleet.Step (personWaitingDelivered merge).fleet .agent chooseLabel (choiceFleet merge) := by
  have current : duty.current (world (personWaitingDelivered merge)) :=
    ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => by change 1 ∉ [0]; decide⟩
  exact .base _ _ _ _ (.engine _ _ _ _ (.parentDecides _ duty ⟨1,2⟩ parentRow stopChoice rfl
    current rfl rfl rfl ⟨rfl, rfl⟩ rfl) trivial trivial) trivial trivial

private theorem chooseDrain (merge : OpaqueMerge.State) (rules : Rules) :
    rules.permitsDrainFleet (personWaitingDelivered merge) chooseLabel (choiceFleet merge) := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ e recorded; cases kind <;> cases recorded
  · rintro i ⟨kind, id⟩ recorded; cases kind <;> cases recorded

theorem stopChoiceCommon (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (personWaitingDelivered merge) .agent (.fleet chooseLabel) (stopReady merge) ∧
    RuleRunner.Step splitRules (personWaitingDelivered merge) .agent (.fleet chooseLabel) (stopReady merge) := by
  exact ⟨.fleet _ (.native (chooseParentStop merge)) (by intro _ absent; cases absent) rfl
      trivial (Or.inl rfl) ⟨trivial, trivial⟩ (chooseDrain merge _),
    .fleet _ (.native (chooseParentStop merge)) (by intro _ absent; cases absent) rfl
      trivial (Or.inl rfl) ⟨trivial, trivial⟩ (chooseDrain merge _)⟩

private noncomputable def atomicFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := stopReady merge
  s.fleet.afterBase (.engine (.stopForChild duty)) { (fleet s) with engine := (fleet s).engine.recordParentStop duty stopChoice parentRow }

private theorem canonicalStop (merge : OpaqueMerge.State) :
    TimedFleet.Step (stopReady merge).fleet .dispatch stopLabel (atomicFleet merge) := by
  have current : duty.current (world (stopReady merge)) :=
    ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => by change 1 ∉ [0]; decide⟩
  exact .base _ _ _ _ (.engine _ _ _ _ (.stopForChild _ duty stopChoice parentRow rfl rfl current rfl rfl rfl rfl
    ⟨rfl, rfl⟩ (Or.inl rfl) rfl rfl rfl) trivial trivial) trivial trivial

private theorem stopDrain {f t : TimedFleet.State} {s : RuleRunner.State} {variant : Rules}
    (configured : s.native.limits = some {}) (before : s.fleet = f)
    (frame : ∀ i row, (NativeDrain.world f).dispatch.issues i = some row → ∃ after,
      (NativeDrain.world t).dispatch.issues i = some after ∧ after.modeEpoch = row.modeEpoch ∧ after.stepless = row.stepless) :
    variant.permitsDrainFleet s stopLabel t := by
  simp only [RuleRunner.Rules.permitsDrainFleet, configured, before]
  refine ⟨frame, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect wrote; cases kind <;> cases wrote
  · rintro i ⟨kind, id⟩ wrote; cases kind <;> cases wrote

private theorem atomicFrame (merge : OpaqueMerge.State) (i : Nat) (row : Issue)
    (found : (world (stopReady merge)).dispatch.issues i = some row) : ∃ after,
    (NativeDrain.world (atomicFleet merge)).dispatch.issues i = some after ∧
    after.modeEpoch = row.modeEpoch ∧ after.stepless = row.stepless := by
  by_cases first : i = 0
  · subst i
    have same : parentRow = row := Option.some.inj found
    subst row
    exact ⟨_, rfl, rfl, rfl⟩
  · by_cases second : i = 1
    · subst i
      have same : ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue) = row := Option.some.inj found
      subst row
      exact ⟨_, rfl, rfl, rfl⟩
    · change put (put (fun _ => none) 0 (some parentRow)) 1
        (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue)) i = some row at found
      simp [put, first, second] at found

/-- The selected compare-and-set really uses the configured runner. The bad
first sample commits a decision with the issue row untouched; a later real
stop is still available for the very same choice. -/
theorem configuredParentStopFork (merge : OpaqueMerge.State) :
    ∃ good middle finished,
      RuleRunner.Step Original (stopReady merge) .dispatch (.fleet stopLabel) good ∧
      RuleRunner.Step splitRules (stopReady merge) .dispatch (.fleet stopLabel) middle ∧
      RuleRunner.Step splitRules middle .dispatch (.fleet stopLabel) finished ∧
      (fleet good).engine.decisions duty = some .stopParent ∧
      (fleet middle).engine.decisions duty = some .stopParent ∧
      (world middle).dispatch.issues duty.parent.issue = (world (stopReady merge)).dispatch.issues duty.parent.issue ∧
      (fleet middle).engine.parentEffects duty = none ∧
      (fleet finished).engine.parentEffects duty = some .stopParent ∧
      ∃ row, (world good).dispatch.issues duty.parent.issue = some row ∧
        row.stopped = some ⟨authority, .architect 0, 1⟩ := by
  let s := stopReady merge
  let good := capture s stopLabel (atomicFleet merge)
  let midFleet : TimedFleet.State := { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    decisions := put (fleet s).engine.decisions duty (some .stopParent) } } }
  let middle := capture s stopLabel midFleet
  let finished := capture middle stopLabel (atomicFleet merge)
  have middleEdge : Audit.MoveWith .splitsParentStop s.fleet .dispatch stopLabel midFleet :=
    .commitSplitParentStop _ _ _ rfl (canonicalStop merge) rfl
  have stillCurrent : duty.current (world middle) :=
    ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => by change 1 ∉ [0]; decide⟩
  have lastEdge : Audit.MoveWith .splitsParentStop middle.fleet .dispatch stopLabel (atomicFleet merge) := by
    have exactStep := Audit.MoveWith.finishSplitParentStop middle.fleet duty stopChoice parentRow rfl rfl rfl rfl
      stillCurrent rfl rfl rfl rfl ⟨rfl, rfl⟩ (Or.inl rfl) rfl rfl
    have same : { midFleet with fleet := { midFleet.fleet with
        engine := midFleet.fleet.engine.recordParentStop duty stopChoice parentRow } } = atomicFleet merge := by
      simp only [midFleet, atomicFleet, State.afterBase, V7.State.recordParentStop]
      congr 3
      funext k
      by_cases here : k = duty <;> simp [put, here]
    exact same ▸ exactStep
  refine ⟨good, middle, finished, ?_, ?_, ?_, rfl, rfl, rfl, rfl, rfl, _, rfl, rfl⟩
  · exact .fleet _ (.native (canonicalStop merge)) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
      ⟨trivial, trivial⟩ (stopDrain rfl rfl (atomicFrame merge))
  · exact .fleet _ middleEdge (by intro _ h; cases h) rfl trivial (Or.inl rfl)
      ⟨trivial, trivial⟩ (stopDrain rfl rfl (fun _ row h => ⟨row, h, rfl, rfl⟩))
  · exact .fleet _ lastEdge (by intro _ h; cases h) rfl trivial (Or.inl rfl)
      ⟨trivial, trivial⟩ (stopDrain rfl rfl (atomicFrame merge))

#print axioms stopChoiceCommon
#print axioms configuredParentStopFork

end Engine.V7.Proofs.R12_20
