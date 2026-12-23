import Engine.Proofs.R12b.BlockerFork

namespace Engine.V7.Proofs.R12b.RankVerdict

open Engine.V6 Contracts TimedFleet

noncomputable section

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

private theorem writesCurrentBasis (rules : Rules) :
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
  have normal : rules.permitsNativeFleet lowerPublished basisLabel stampedFleet := by
    refine ⟨trivial, ?_⟩
    intro x y before after
    have sameBefore : todo = x := Option.some.inj before
    have sameAfter : withBasis = y := Option.some.inj after
    subst x
    subst y
    exact ⟨rfl, rfl⟩
  exact .fleet _ (.native actual) (noMode rfl _) rfl trivial
    (Or.inr (by cases rules.parent <;> simp [basisLabel, ParentCapacityControls.removedRule])) normal drain

private theorem choosesDelivery (rules : Rules) :
    RuleRunner.Step rules stamped .dispatch (.trainInput (.select delivery)) chosen := by
  have fresh : ¬ stamped.native.finalization.Selected delivery := by
    intro h
    change (none : Option Nat) = some 1 at h
    cases h
  exact .trainInput _ (.accept (e := .select delivery) trivial
    (.select _ _ delivery withBasis rfl fresh)) (noMode rfl _)

private theorem observesLanding (rules : Rules) :
    RuleRunner.Step rules chosen .agent (.trainInput (.outcome delivery .landedProtected)) observed :=
  .trainInput _ (.accept (e := .outcome delivery .landedProtected) trivial
    (.outcome _ _ delivery .landedProtected rfl)) (noMode rfl _)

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
      (writesCurrentBasis Original)) (choosesDelivery Original))
      (observesLanding Original)) (recordsLanding Original)
  · exact .next (.next (.next (.next (.next .initial lowerMutant)
      (writesCurrentBasis mutant)) (choosesDelivery mutant))
      (observesLanding mutant)) (recordsLanding mutant)
  · exact ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ absent => by cases absent⟩
  · exact ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ absent => by cases absent⟩
  · change ¬ 1 ≤ 0
    omega

private def selectedRules (faulty : Bool) : Rules := if faulty then mutant else Original
private def selectedIssueId (faulty : Bool) : IssueId := if faulty then 1 else 0
private def selectedRow (faulty : Bool) : Issue := if faulty then landedIssue else todo
private def selectedCut (faulty : Bool) : RuleRunner.State :=
  after delivered higher (if faulty then delivered.fleet else publish delivered higher)

private def reservation (faulty : Bool) : Admission.Reservation :=
  ⟨3, (selectedRow faulty).key (selectedIssueId faulty), (selectedRow faulty).row.basis, .needsGrant⟩

private def reserveLabel : TimedFleet.Event := .base (.admission (.reserve 3))

private def reservedFleet (faulty : Bool) : TimedFleet.State :=
  let s := selectedCut faulty
  let r := reservation faulty
  let w := { (world s) with daemon := { (world s).daemon with slots := r.key.issue :: (world s).daemon.slots } }
  { s.fleet with fleet := { (fleet s) with
    occupied := r :: (fleet s).occupied
    grants := put (fleet s).grants 3 (some r)
    engine := { (fleet s).engine with world := w } } }

private theorem noOtherEligible (faulty : Bool) (i : IssueId) (row : Issue)
    (notHigh : i ≠ 0) (notLow : i ≠ 1) :
    (fleet (selectedCut faulty)).eligibility i ≠ some ⟨row.row.basis, true⟩ := by
  intro found
  let blocked := put (put (fun _ : IssueId => (none : Option Admission.Eligibility)) 0
    (some ⟨todo.row.basis, true⟩)) 0 (some ⟨todo.row.basis, false⟩)
  let low := put blocked 1 (some ⟨todo.row.basis, true⟩)
  cases faulty
  · change put low 0 (some ⟨todo.row.basis, true⟩) i = some _ at found
    simp [low, blocked, put, notHigh, notLow] at found
  · change low i = some _ at found
    simp [low, blocked, put, notHigh, notLow] at found

private theorem firstCandidate (faulty : Bool) (i : IssueId) (row : Issue) (route : Admission.Route)
    (candidate : (fleet (selectedCut faulty)).admission.candidate i row route) :
    (fleet (selectedCut faulty)).admission.precedesOrTies (selectedIssueId faulty) .needsGrant i route := by
  by_cases high : i = 0
  · subst i
    cases faulty
    · change 0 ≤ 0
      omega
    · have invalid : some (⟨todo.row.basis, false⟩ : Admission.Eligibility) = some ⟨row.row.basis, true⟩ :=
        candidate.1.2.2
      cases congrArg Admission.Eligibility.blockersHold (Option.some.inj invalid)
  · by_cases low : i = 1
    · subst i
      cases faulty
      · change 0 ≤ 1
        omega
      · change 1 ≤ 1
        omega
    · exact (noOtherEligible faulty i row high low candidate.1.2.2).elim

private theorem timedReserve (faulty : Bool) :
    TimedFleet.Step (selectedCut faulty).fleet .daemon reserveLabel (reservedFleet faulty) := by
  let s := selectedCut faulty
  let i := selectedIssueId faulty
  let row := selectedRow faulty
  have ready : (fleet s).admission.candidate i row .needsGrant := by
    cases faulty <;> exact ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ h => by cases h⟩
  have free : (fleet s).occupied.length < (fleet s).engine.capacity := by
    cases faulty <;> change 0 < 1
    all_goals omega
  have fresh : (fleet s).grants 3 = none := by cases faulty <;> rfl
  have episode : (fleet s).startsOpen := by cases faulty <;> exact ⟨0, rfl⟩
  exact .base _ _ _ _ (.admission _ _ _ _ (.reserve _ i 3 row .needsGrant ready free fresh
    (firstCandidate faulty)) trivial episode) trivial trivial

private theorem capturesReservation (faulty : Bool) :
    (selectedRules faulty).permitsDrainFleet (selectedCut faulty) reserveLabel (reservedFleet faulty) := by
  let s := selectedCut faulty
  let t := reservedFleet faulty
  have sameRows := TimedFleet.writesOnlyOwnedFacts (timedReserve faulty) (.core .issue) (by decide)
  have config : (selectedCut faulty).native.limits = some {} := by cases faulty <;> rfl
  simp only [RuleRunner.Rules.permitsDrainFleet, config]
  refine ⟨fun i x found => ⟨x, (congrFun sameRows i).trans found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect authored
    cases kind <;> try cases authored
    rename_i generation
    change (if decide (3 = id ∧ s.fleet.fleet.grants id = none) &&
      (t.fleet.grants id).any (fun res => decide (res.key.issue = i)) &&
      ((world s).dispatch.issues i).any (fun row => decide (row.modeEpoch = generation)) then
        ((world s).dispatch.issues i).map
          (fun x => ⟨id, .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at authored
    by_cases atId : id = 3
    · subst id
      have registered : t.fleet.grants 3 = some (reservation faulty) := by cases faulty <;> rfl
      rw [registered] at authored
      by_cases atIssue : i = selectedIssueId faulty
      · subst i
        by_cases stamp : generation = 0
        · subst generation
          have exactEffect : (⟨3, .admissionGrant 0, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := by
            cases faulty <;> exact Option.some.inj authored
          subst effect
          cases faulty <;> exact ⟨rfl, rfl, _, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
        · cases faulty <;>
            change (if decide (0 = generation) then _ else none) = some effect at authored
          all_goals simp [Ne.symm stamp] at authored
      · have wrong : (reservation faulty).key.issue ≠ i := Ne.symm atIssue
        simp [wrong] at authored
    · simp [Ne.symm atId] at authored
  · rintro _ ⟨kind, _⟩ wrote
    cases kind <;> cases wrote

/-- The same native admission handler reserves the actual first eligible
issue in each arm. The lost publication, not a different ranking, picks
the newer row in the mutation. -/
private def reserved (faulty : Bool) : RuleRunner.State :=
  let s := selectedCut faulty
  let f := reservedFleet faulty
  { s with fleet := f, native := s.native.captureFleet s.fleet reserveLabel f }

private theorem takeReservation (faulty : Bool) :
    RuleRunner.Step (selectedRules faulty) (selectedCut faulty) .daemon (.fleet reserveLabel)
      (reserved faulty) := by
  let s := selectedCut faulty
  let f := reservedFleet faulty
  change RuleRunner.Step (selectedRules faulty) s .daemon (.fleet reserveLabel) (reserved faulty)
  have unbound : s.modeIssue = none := by cases faulty <;> rfl
  have noGap : s.gap = none := by cases faulty <;> rfl
  have normal : (selectedRules faulty).permitsNativeFleet s reserveLabel f := by cases faulty <;> exact ⟨trivial, trivial⟩
  have parent : (selectedRules faulty).parent.keeps reserveLabel := by cases faulty <;> exact Or.inl rfl
  exact .fleet _ (.native (timedReserve faulty))
    (RuleRunner.State.keepsModeAtOfKeepsMode (noMode unbound _)) noGap trivial parent normal
    (capturesReservation faulty)

theorem reservesAfterProtectedVerdict (faulty : Bool) :
    ∃ t, RuleRunner.Step (selectedRules faulty) (selectedCut faulty) .daemon (.fleet reserveLabel) t ∧
      (fleet t).occupied = [reservation faulty] ∧ (fleet t).grants 3 = some (reservation faulty) :=
  ⟨reserved faulty, takeReservation faulty, (by cases faulty <;> rfl), by cases faulty <;> rfl⟩

private def sample (faulty : Bool) : Nat → RuleRunner.State
  | 5 => lowerPublished
  | 6 => stamped
  | 7 => chosen
  | 8 => observed
  | 9 => delivered
  | 10 => selectedCut faulty
  | 11 => reserved faulty
  | n => BlockerTrace.sample false n

private def owner : Nat → Part
  | 7 => .agent
  | 10 => .daemon
  | _ => .dispatch

private def event : Nat → RuleRunner.Event
  | 4 => .eligibility lower
  | 5 => .fleet basisLabel
  | 6 => .trainInput (.select delivery)
  | 7 => .trainInput (.outcome delivery .landedProtected)
  | 8 => .duties (.finalized delivery .landedProtected 6)
  | 9 => .eligibility higher
  | 10 => .fleet reserveLabel
  | n => BlockerTrace.event false n

private theorem handlesVerdict (faulty : Bool) :
    RuleRunner.Step (selectedRules faulty) delivered .dispatch (.eligibility higher)
      (selectedCut faulty) := by
  cases faulty
  · exact eligibilityStep rfl resolvedAtDelivery Original (fun h => by cases h)
  · exact .eligibility _ _ resolvedAtDelivery (.native (publishMove resolvedAtDelivery))
      (by simp [publish, put, higher]) (Or.inr ⟨rfl, rfl⟩) (noMode rfl _) (permitVerdict _ _ _ _ rfl)

private theorem actual (faulty : Bool) (n : Nat) (within : n < 11) :
    RuleRunner.Step (selectedRules faulty) (sample faulty n) (owner n) (event n)
      (sample faulty (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact BlockerTrace.protectedVerdictBootStep faulty 0 (by decide)
  · exact BlockerTrace.protectedVerdictBootStep faulty 1 (by decide)
  · exact BlockerTrace.protectedVerdictBootStep faulty 2 (by decide)
  · exact BlockerTrace.protectedVerdictBootStep faulty 3 (by decide)
  · cases faulty <;> first | exact lowerOriginal | exact lowerMutant
  · exact writesCurrentBasis _
  · exact choosesDelivery _
  · exact observesLanding _
  · exact recordsLanding _
  · exact handlesVerdict faulty
  · exact takeReservation faulty
  · omega

/-- Both variants start at the same configured boot and consume the same
protected landing. The first difference is the resulting eligibility cache. -/
def reservationPrefix (faulty : Bool) : FairContinuation.Prefix (selectedRules faulty) 11 :=
  ⟨sample faulty, fun _ => {}, owner, event, fun _ => none,
    fun n within => ⟨actual faulty n within, rfl, by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
        first | (cases faulty <;> exact Or.inr (Or.inl trivial)) | omega⟩⟩

#print axioms reservationPrefix

#print axioms reservesAfterProtectedVerdict

#print axioms protectedDeliveryVerdictFork

end

end Engine.V7.Proofs.R12b.RankVerdict
