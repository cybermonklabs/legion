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

private def parkFirst (faulty : Bool) := stoppedState (reserved faulty) 0 todo (.person 0)
private def parkBoth (faulty : Bool) := stoppedState (parkFirst faulty) 1 landedIssue (.person 0)
private def denied (faulty : Bool) := refusedState (parkBoth faulty) (reservation faulty) .noCurrentEligibility
private def released (faulty : Bool) := releasedState (denied faulty) (reservation faulty)

private theorem stopsHigh (faulty : Bool) :
    RuleRunner.Step (selectedRules faulty) (reserved faulty) .dispatch (.fleet (stopLabel 0)) (parkFirst faulty) := by
  obtain ⟨t, edge, _, _, _, _, _, _, _, exactState⟩ :=
    stopWaitingPreservesReservation (selectedRules faulty) (reserved faulty) 0 todo (.person 0)
      (by cases faulty <;> rfl) rfl rfl (by cases faulty <;> rfl) (by cases faulty <;> rfl)
      (by cases faulty <;> rfl)
  exact exactState ▸ edge

private theorem stopsLow (faulty : Bool) :
    RuleRunner.Step (selectedRules faulty) (parkFirst faulty) .dispatch (.fleet (stopLabel 1)) (parkBoth faulty) := by
  obtain ⟨t, edge, _, _, _, _, _, _, _, exactState⟩ :=
    stopWaitingPreservesReservation (selectedRules faulty) (parkFirst faulty) 1 landedIssue (.person 0)
      (by cases faulty <;> rfl) rfl rfl (by cases faulty <;> rfl) (by cases faulty <;> rfl)
      (by cases faulty <;> rfl)
  exact exactState ▸ edge

private theorem answersGrant (faulty : Bool) :
    RuleRunner.Step (selectedRules faulty) (parkBoth faulty) .dispatch (.fleet (refusalEdge 3)) (denied faulty) := by
  let res := reservation faulty
  let row := (selectedRow faulty).withStop res.key (.person 0)
  obtain ⟨t, reason, edge, _, _, _, _, _, _, _, exactState, reply⟩ :=
    answerStoppedReservation (selectedRules faulty) (parkBoth faulty) res row
      (by cases faulty <;> rfl) (by cases faulty <;> rfl) (by cases faulty <;> rfl)
      rfl (by cases faulty <;> rfl) (by cases faulty <;> rfl) (by cases faulty <;> rfl)
      (by cases faulty <;> rfl)
  have expected : (fleet (parkBoth faulty)).admission.answer res =
      (.refused .noCurrentEligibility, world (parkBoth faulty)) := by cases faulty <;> rfl
  rw [expected] at reply
  cases reply
  have id : res.id = 3 := rfl
  rw [id] at edge
  exact exactState ▸ edge

private theorem releasesHolding (faulty : Bool) :
    RuleRunner.Step (selectedRules faulty) (denied faulty) .daemon
      (.fleet (.base (.admission (.release 3)))) (released faulty) := by
  obtain ⟨t, edge, _, _, _, exactState⟩ :=
    releaseRefusedReservation (selectedRules faulty) (denied faulty) (reservation faulty)
      .noCurrentEligibility (by cases faulty <;> exact List.mem_cons_self ..)
      (by cases faulty <;> rfl) (by cases faulty <;> decide)
      (by cases faulty <;> rfl) (by cases faulty <;> rfl) (by cases faulty <;> rfl)
  exact exactState ▸ edge

private def publishLabel : RuleRunner.Event := .finalization (.publish delivery .landedProtected)
private def settled (faulty : Bool) :=
  let s := released faulty
  { s with native := { s.native with finalization := { s.native.finalization with
    published := put s.native.finalization.published delivery (some .landedProtected) } } }

private theorem publishesDelivery (faulty : Bool) :
    RuleRunner.Step (selectedRules faulty) (released faulty) .dispatch publishLabel (settled faulty) := by
  cases faulty <;> exact .finalization _ trivial (.publish _ _ delivery .landedProtected rfl rfl) (noMode rfl _)

private def grantRef : RuleRunner.RequestRef := .grant 3
private def reply : RuleRunner.ReplyPayload := .grant (.refused .noCurrentEligibility)
private def offered : RuleRunner.SenderState := { offered := put (fun _ => none) grantRef (some ()) }
private def arrived : RuleRunner.SenderState := { offered with arrived := put offered.arrived grantRef (some ()) }
private def received : RuleRunner.SenderState := {
  arrived with reply := put arrived.reply grantRef (some reply)
  offered := put arrived.offered grantRef none
  arrived := put arrived.arrived grantRef none }

private theorem nonWork : ∀ id, grantRef ≠ .work id := fun _ h => by cases h

private theorem offersReply (faulty : Bool) :
    RuleRunner.SenderStep (settled faulty) {} .dispatch (.offer grantRef) offered := by
  cases faulty <;> exact .offer _ _ nonWork (by intro h; cases h) (by intro h; cases h) rfl rfl

private theorem takesReply (faulty : Bool) :
    RuleRunner.SenderStep (settled faulty) offered .daemon (.arrive grantRef) arrived :=
  .arrive _ _ nonWork (by simp [offered, put]) rfl rfl

private theorem receivesReply (faulty : Bool) :
    RuleRunner.SenderStep (settled faulty) arrived .daemon (.receive grantRef) received := by
  cases faulty <;> exact .receive _ _ reply nonWork (by intro h; cases h) rfl rfl
    (by simp [arrived, offered, put]) (by simp [arrived, put])

private def settledState (faulty : Bool) : Nat → RuleRunner.State
  | 12 => parkFirst faulty
  | 13 => parkBoth faulty
  | 14 => denied faulty
  | 15 => released faulty
  | 16 | 17 | 18 | 19 => settled faulty
  | n => sample faulty n

private def settledMail : Nat → RuleRunner.SenderState
  | 17 => offered
  | 18 => arrived
  | 19 => received
  | _ => {}

private def settledSignal : Nat → Option RuleRunner.SenderAction
  | 16 => some (.offer grantRef)
  | 17 => some (.arrive grantRef)
  | 18 => some (.receive grantRef)
  | _ => none

private def settledOwner : Nat → Part
  | 11 | 12 | 13 | 15 | 16 => .dispatch
  | 14 | 17 | 18 => .daemon
  | n => if n < 11 then owner n else .daemon

private def settledEvent : Nat → RuleRunner.Event
  | 11 => .fleet (stopLabel 0)
  | 12 => .fleet (stopLabel 1)
  | 13 => .fleet (refusalEdge 3)
  | 14 => .fleet (.base (.admission (.release 3)))
  | 15 => publishLabel
  | 16 => .sender (.offer grantRef)
  | 17 => .sender (.arrive grantRef)
  | 18 => .sender (.receive grantRef)
  | n => if n < 11 then event n else .fleet .tick

def settledPrefix (faulty : Bool) : FairContinuation.Prefix (selectedRules faulty) 19 where
  state := settledState faulty
  owner := settledOwner
  event := settledEvent
  sender := settledMail
  senderEvent := settledSignal
  valid n within := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    all_goals first
      | exact (reservationPrefix faulty).valid _ (by decide)
      | exact ⟨stopsHigh faulty, rfl, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | exact ⟨stopsLow faulty, rfl, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | exact ⟨answersGrant faulty, rfl, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | exact ⟨releasesHolding faulty, rfl, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | exact ⟨publishesDelivery faulty, rfl, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | exact ⟨rfl, ⟨rfl, offersReply faulty⟩, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | exact ⟨rfl, ⟨rfl, takesReply faulty⟩, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | exact ⟨rfl, ⟨rfl, receivesReply faulty⟩, by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
      | omega

private theorem noCandidate (faulty : Bool) (i : IssueId) (x : Issue) (route : Admission.Route) :
    ¬ (fleet (settled faulty)).admission.candidate i x route := by
  intro candidate
  by_cases high : i = 0
  · subst i
    have row : (world (settled faulty)).dispatch.issues 0 = some (todo.withStop ⟨0, 0⟩ (.person 0)) := by
      cases faulty <;> rfl
    have same := Option.some.inj (candidate.1.1.symm.trans row)
    subst x
    have basis := candidate.1.2.2
    cases faulty <;> cases basis
  · by_cases low : i = 1
    · subst i
      have row : (world (settled faulty)).dispatch.issues 1 =
          some (landedIssue.withStop ⟨1, 0⟩ (.person 0)) := by cases faulty <;> rfl
      have same := Option.some.inj (candidate.1.1.symm.trans row)
      subst x
      have basis := candidate.1.2.2
      cases faulty <;> cases basis
    · apply noOtherEligible faulty i x high low
      cases faulty <;> exact candidate.1.2.2

private theorem grantAnswered (faulty : Bool) (id : Nat) (res : Admission.Reservation)
    (h : (fleet (settled faulty)).grants id = some res) : (fleet (settled faulty)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id
    cases faulty <;> intro absent <;> cases absent
  · cases faulty <;> change put (fun _ : Nat => (none : Option Admission.Reservation)) 3 (some _) id = some res at h
    all_goals simp [put, same] at h

private theorem mailComplete (faulty : Bool) (req : RuleRunner.RequestRef)
    (existsReply : RuleRunner.DurableReply (settled faulty) req ≠ none) : received.reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id; intro absent; cases absent
    · have absent : RuleRunner.DurableReply (settled faulty) (.grant id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option Admission.Reply)) 3 (some _) id).map
            RuleRunner.ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (existsReply absent).elim
  | work id => cases faulty <;> exact (existsReply rfl).elim
  | terminal id => cases faulty <;> exact (existsReply rfl).elim
  | parent id => cases faulty <;> exact (existsReply rfl).elim

private theorem slotsEmpty (faulty : Bool) : (fleet (settled faulty)).occupied = [] := by cases faulty <;> rfl

theorem rankCutQuiet (faulty : Bool) : Settled.CutQuiet (settled faulty) received := by
  have ledger (i : IssueId) :
      (∃ mode, ((settled faulty).native.drain.ledger (settled faulty).fleet i).phase = .active mode) ∧
        ((settled faulty).native.drain.ledger (settled faulty).fleet i).process = .running := by
    have absent : (settled faulty).native.drain.control i = none := by cases faulty <;> rfl
    unfold NativeDrain.State.ledger
    rw [absent]
    cases (NativeDrain.world (settled faulty).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  have exactDelivery (table : NativeFinalization.DeliveryKey → Option NativeFinalization.Result)
      (empty : ∀ k, table k = none) (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result)
      (found : put table delivery (some .landedProtected) key = some result) : key = delivery := by
    by_contra different
    simp [put, different, empty] at found
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := ?_, noCandidate := noCandidate faulty,
    noAdmitted := Settled.noAdmittedOfEmpty (slotsEmpty faulty), noAge := ?_, noRetry := ?_,
    noWait := ?_, noAsk := ?_, noReport := ?_, noDecision := ?_, noWork := ?_,
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_, outcomeRecorded := ?_, recordPublished := ?_,
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := grantAnswered faulty, terminalAnswered := ?_, mailReceived := mailComplete faulty,
    notOffered := ?_, notExpired := ?_ }
  all_goals try (cases faulty <;> first
    | rfl
    | exact ⟨0, rfl⟩
    | exact (fun _ => rfl)
    | exact (fun _ _ => rfl)
    | (intro _ _ missing; cases missing)
    | (intro req; by_cases same : req = grantRef <;> simp [received, arrived, offered, put, same]))
  all_goals
    intro key result found
    have same : key = delivery := by
      cases faulty <;> exact exactDelivery (fun _ => none) (fun _ => rfl) key result found
    subst key
    cases faulty <;> intro missing <;> cases missing

#print axioms rankCutQuiet

#print axioms settledPrefix

#print axioms reservationPrefix

#print axioms reservesAfterProtectedVerdict

#print axioms protectedDeliveryVerdictFork

end

end Engine.V7.Proofs.R12b.RankVerdict
