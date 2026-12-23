import Engine.Proofs.R12b.BlockerFork

namespace Engine.V7.Proofs.R12b.RankVerdict

open Engine.V6 Contracts TimedFleet

private def base : RuleRunner.State := BlockerTrace.sample false 4
private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def delivery : NativeFinalization.DeliveryKey := ⟨1, 7, 1⟩
private def lower : RuleRunner.EligibilityVerdict :=
  { issue := 1, eligibility := ⟨todo.row.basis, true⟩, source := .other, ordinal := 1 }
private def selectedBasis : CloseBasis := { issueRevision := todo.row.basis.revision }
private def withBasis : Issue := { todo with closeBasis := selectedBasis }
private def selectedIssue : Issue := { withBasis with closeBasis := { selectedBasis with
  deliveryResults := put selectedBasis.deliveryResults 7 none } }
private def higher : RuleRunner.EligibilityVerdict :=
  { issue := 0, eligibility := ⟨todo.row.basis, true⟩, source := .protectedDelivery 1 7, ordinal := 3 }

def mutant : Rules := { admission := .missesProtectedVerdict }

private def lowerPublished := after base lower (publish base lower)
private def basisLabel : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 1)))
private def stampedFleet : TimedFleet.State :=
  let w := world lowerPublished
  let next := { w with dispatch := { w.dispatch with issues := put w.dispatch.issues 1 (some withBasis) } }
  { lowerPublished.fleet with fleet := { (fleet lowerPublished) with
    engine := { (fleet lowerPublished).engine with world := next } } }
private def stamped : RuleRunner.State := {
  lowerPublished with
  fleet := stampedFleet
  native := lowerPublished.native.captureFleet lowerPublished.fleet basisLabel stampedFleet }
private def chosen := { stamped with
  fleet := NativeFinalization.selectFleet stamped.native.finalization stamped.fleet delivery withBasis
  native := { stamped.native with finalization := { stamped.native.finalization with
    selected := put stamped.native.finalization.selected (1, 7) (some 1) } } }
private def observed := { chosen with native := { chosen.native with finalization := { chosen.native.finalization with
  outcomes := put chosen.native.finalization.outcomes delivery (some .landedProtected) } } }
private def recordedFinalization : NativeFinalization.State :=
  { observed.native.finalization with recorded := put observed.native.finalization.recorded delivery (some .landedProtected) }
private def recordedFleet : TimedFleet.State :=
  NativeFinalization.recordFleet observed.native.finalization observed.fleet delivery selectedIssue .landedProtected
private def delivered :=
  let f := NativeDuties.openOwed recordedFleet ⟨1, 0⟩ 6
  { observed with fleet := f, native := { observed.native with
    finalization := recordedFinalization
    duties := observed.native.duties.markSource (.finalized delivery .landedProtected) ⟨1, 0⟩ 6
    choice := observed.native.captureChoice observed.fleet f } }
private def landedIssue : Issue := { selectedIssue with closeBasis := { selectedIssue.closeBasis with
  deliveryResults := put selectedIssue.closeBasis.deliveryResults 7 (some .mergedIntoProtectedBase) } }
private theorem noMode {s : RuleRunner.State} (unattached : s.modeIssue = none) (f : TimedFleet.State) : s.keepsMode f := by
  intro _ h
  rw [unattached] at h
  cases h

private theorem eligibleLower : lower.authorized base := by
  refine ⟨rfl, ?_, todo, rfl, rfl, trivial⟩
  change true = true ↔ ∀ blocker ∈ ([] : List IssueId), _
  simp

private theorem lowerOriginal : RuleRunner.Step Original base .dispatch (.eligibility lower) lowerPublished :=
  eligibilityStep rfl eligibleLower Original (fun h => by cases h)

private theorem lowerMutant : RuleRunner.Step mutant base .dispatch (.eligibility lower) lowerPublished :=
  eligibilityStep rfl eligibleLower mutant (fun h => by cases h)

private theorem writesCurrentBasis (rules : Rules) (normal : rules.permitsNativeFleet lowerPublished basisLabel stampedFleet) :
    RuleRunner.Step rules lowerPublished .dispatch (.fleet basisLabel) stamped := by
  have actual : TimedFleet.Step lowerPublished.fleet .dispatch basisLabel stampedFleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 1 todo selectedBasis rfl rfl) rfl)
      trivial trivial) trivial trivial
  have drain : rules.permitsDrainFleet lowerPublished basisLabel stampedFleet := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases same : i = 1
      · subst i
        have exactRow : todo = x := Option.some.inj found
        subst x
        exact ⟨withBasis, rfl, rfl, rfl⟩
      · have unchanged : (NativeDrain.world stampedFleet).dispatch.issues i =
            (world lowerPublished).dispatch.issues i := by
          change put (world lowerPublished).dispatch.issues 1 (some withBasis) i = _
          simp [put, same]
        exact ⟨x, unchanged.trans found, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ queued; cases kind <;> cases queued
  exact .fleet _ (.native actual) (noMode rfl _) rfl trivial
    (Or.inr (by cases rules.parent <;> simp [basisLabel, ParentCapacityControls.removedRule])) normal drain

private theorem choosesDelivery (rules : Rules) :
    RuleRunner.Step rules stamped .dispatch (.trainInput (.select delivery)) chosen :=
  .trainInput _ (.accept trivial (.select _ _ delivery withBasis rfl (by intro h; cases h))) (noMode rfl _)

private theorem observesLanding (rules : Rules) :
    RuleRunner.Step rules chosen .agent (.trainInput (.outcome delivery .landedProtected)) observed :=
  .trainInput _ (.accept trivial (.outcome _ _ delivery .landedProtected rfl)) (noMode rfl _)

private theorem recordsLanding (rules : Rules) :
    RuleRunner.Step rules observed .dispatch (.duties (.finalized delivery .landedProtected 6)) delivered :=
  .duties _ trivial (.finalized _ _ _ delivery .landedProtected 6 selectedIssue recordedFleet recordedFinalization rfl
    (.record _ _ delivery .landedProtected selectedIssue rfl rfl rfl) ⟨rfl, rfl⟩) (noMode rfl _)

private theorem resolvedAtDelivery : higher.authorized delivered := by
  have landed : (world delivered).dispatch.issues 1 = some landedIssue := rfl
  refine ⟨rfl, ?_, todo, rfl, rfl, ?_⟩
  · constructor
    · intro _ blocker entry
      change blocker ∈ [1] at entry
      have same : blocker = 1 := List.mem_singleton.mp entry
      subst blocker
      exact ⟨landedIssue, landed, Or.inr ⟨7, rfl, rfl, 1, rfl, rfl⟩⟩
    · intro _; rfl
  · exact ⟨List.mem_cons_self .., rfl, landedIssue, landed, (by intro h; cases h), rfl, rfl, 1, rfl, rfl⟩

/-- The protected blocker is really selected and recorded before the
actual eligibility publication. No delivery evidence is seeded. -/
theorem protectedDeliveryVerdictFork :
    ∃ cut good bad,
      RuleRunner.Path Original base cut ∧ RuleRunner.Path mutant base cut ∧
      (world cut).dispatch.issues 1 = some landedIssue ∧ landedIssue.row.status ≠ .done ∧
      (fleet cut).eligibility 0 = some ⟨todo.row.basis, false⟩ ∧
      RuleRunner.Step Original cut .dispatch (.eligibility higher) good ∧
      RuleRunner.Step mutant cut .dispatch (.eligibility higher) bad ∧
      (fleet good).admission.candidate 0 todo .needsGrant ∧
      (fleet bad).admission.candidate 1 landedIssue .needsGrant ∧
      ¬ (fleet bad).admission.precedesOrTies 1 .needsGrant 0 .needsGrant ∧
      (fleet bad).eligibility 0 = some ⟨todo.row.basis, false⟩ := by
  have applied := eligibilityStep rfl resolvedAtDelivery Original (fun h => by cases h)
  have lost : RuleRunner.Step mutant delivered .dispatch (.eligibility higher) (after delivered higher delivered.fleet) :=
    .eligibility _ _ resolvedAtDelivery (.native (publishMove resolvedAtDelivery))
      (by simp [publish, put, higher]) (Or.inr ⟨rfl, rfl⟩) (noMode rfl _) (permitVerdict _ _ _ _ rfl)
  refine ⟨delivered, _, _, ?_, ?_, rfl, (by intro h; cases h), rfl, applied, lost, ?_, ?_, ?_, rfl⟩
  · exact .next (.next (.next (.next (.next .initial lowerOriginal)
      (writesCurrentBasis Original ⟨trivial, trivial⟩)) (choosesDelivery Original))
      (observesLanding Original)) (recordsLanding Original)
  · exact .next (.next (.next (.next (.next .initial lowerMutant)
      (writesCurrentBasis mutant ⟨trivial, trivial⟩)) (choosesDelivery mutant))
      (observesLanding mutant)) (recordsLanding mutant)
  · exact ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ absent => by cases absent⟩
  · exact ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ absent => by cases absent⟩
  · change ¬ 1 ≤ 0
    omega

#print axioms protectedDeliveryVerdictFork

end Engine.V7.Proofs.R12b.RankVerdict
