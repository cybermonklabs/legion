import Engine.Proofs.R12a2.ReadyFork

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

private def key : NativeFinalization.DeliveryKey := ⟨0, 7, 3⟩
private def basisCheck : CheckSubject := ⟨1, 3⟩
private def pr : DeliveryRequest := ⟨7, false, none⟩
private def approved : ApprovedVerification := ⟨0, [basisCheck], .repository [pr]⟩
private def basis : CloseBasis := { issueRevision := 2, verification := some approved }
private def active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def unchecked : Issue := { active with closeBasis := basis }
private def checked : Issue := { unchecked with closeBasis := { basis with
  results := put basis.results basisCheck (some .holds) } }
private def selected : Issue := { checked with closeBasis := { checked.closeBasis with
  deliveryResults := put checked.closeBasis.deliveryResults pr.id none } }
private def bearing (result : DeliveryResult) : Issue := { selected with closeBasis := { selected.closeBasis with
  deliveryResults := put selected.closeBasis.deliveryResults pr.id (some result) } }
private def basisEvent : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))

private def based (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := accepted merge
  let f := s.fleet.fleet
  let w := f.engine.world
  let d := { w.dispatch with issues := put w.dispatch.issues 0 (some unchecked) }
  let t := { s.fleet with fleet := { f with engine := { f.engine with world := { w with dispatch := d } } } }
  { s with fleet := t, native := s.native.captureFleet s.fleet basisEvent t }
private theorem basisStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (accepted merge) .dispatch (.fleet basisEvent) (based merge) := by
  let s := accepted merge
  let t := (based merge).fleet
  have move : TimedFleet.Step s.fleet .dispatch basisEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 active basis rfl rfl) rfl) trivial trivial)
      trivial trivial
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, ?_⟩ ⟨?_, ?_, ?_⟩
  · intro x y before after
    have first : active = x := Option.some.inj before
    have second : unchecked = y := Option.some.inj after
    subst x
    subst y
    exact ⟨rfl, rfl⟩
  · intro i x found
    by_cases same : i = 0
    · subst i
      have eq : active = x := Option.some.inj found
      subst x
      exact ⟨unchecked, rfl, rfl, rfl⟩
    · refine ⟨x, ?_, rfl, rfl⟩
      change put (world s).dispatch.issues 0 (some unchecked) i = some x
      rw [put, ite_eq_right same]
      exact found
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private def check (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := based merge
  let f := NativeDuties.recordCheck s.fleet ⟨0, 0⟩ unchecked basisCheck (some .holds) 10
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.check basisCheck) ⟨0, 0⟩ 10
    choice := s.native.captureChoice s.fleet f } }
private theorem checkStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (based merge) .dispatch (.duties (.check ⟨0, 0⟩ basisCheck (some .holds) 10))
      (check merge) :=
  .duties _ trivial (.check _ _ _ _ _ _ _ unchecked rfl rfl rfl (by intro impossible; cases impossible) ⟨rfl, rfl⟩)
    (by intro _ impossible; cases impossible)

private def chose (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := check merge
  let f := NativeFinalization.selectFleet s.native.finalization s.fleet key checked
  let z := { s.native.finalization with selected := put s.native.finalization.selected (0, 7) (some 3) }
  { s with fleet := f, native := { s.native with finalization := z } }
private theorem selection (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (check merge) .dispatch (.trainInput (.select key)) (chose merge) :=
  .trainInput _ (.accept (e := .select key) trivial (.select _ _ key checked rfl (by intro impossible; cases impossible)))
    (by intro _ impossible; cases impossible)

private theorem throughSelection (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (grantLaunchState merge 0) (chose merge) := by
  obtain ⟨_, _, reaches, ingressed, ready, _⟩ := configuredReadyPrefix merge
  exact .next (.next (.next (.next (.next reaches ingressed) ready) (basisStep merge)) (checkStep merge)) (selection merge)

private def openSeen (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := chose merge
  let z := s.native.finalization
  let f := NativeFinalization.observeOpenFleet z s.fleet key selected
  { s with fleet := f, native := { s.native with finalization := { z with
    openObserved := put z.openObserved key (some ()) } } }
private theorem throughOpen (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (grantLaunchState merge 0) (openSeen merge) :=
  .next (throughSelection merge) (.trainInput _
    (.accept (e := .observeOpen key) trivial (.observeOpen _ _ key selected rfl rfl rfl rfl))
    (by intro _ impossible; cases impossible))

private def outsideResult (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := chose merge
  let z := s.native.finalization
  { s with native := { s.native with finalization := { z with
    outcomes := put z.outcomes key (some .landedOutsideProtected) } } }
private def outsideRecorded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := outsideResult merge
  let z := s.native.finalization
  let t := NativeFinalization.recordFleet z s.fleet key selected .landedOutsideProtected
  let f := NativeDuties.openOwed t ⟨0, 0⟩ 11
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.finalized key .landedOutsideProtected) ⟨0, 0⟩ 11
    finalization := { z with recorded := put z.recorded key (some .landedOutsideProtected) }
    choice := s.native.captureChoice s.fleet f } }
private theorem throughOutside (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (grantLaunchState merge 0) (outsideRecorded merge) := by
  have arrived : RuleRunner.Step Original (chose merge) .agent
      (.trainInput (.outcome key .landedOutsideProtected)) (outsideResult merge) :=
    .trainInput _ (.accept (e := .outcome key .landedOutsideProtected) trivial (.outcome _ _ key _ rfl))
      (by intro _ impossible; cases impossible)
  have finalized : RuleRunner.Step Original (outsideResult merge) .dispatch
      (.duties (.finalized key .landedOutsideProtected 11)) (outsideRecorded merge) :=
    .duties _ trivial (.finalized _ _ _ _ _ _ selected _ _ rfl (.record _ _ _ _ _ rfl rfl rfl) ⟨rfl, rfl⟩)
      (by intro _ impossible; cases impossible)
  exact .next (.next (throughSelection merge) arrived) finalized

/-- Neither case omits the checks: the agreed subject has a recorded result.
The open case uses an observed-open input; the intermediate case uses a
recorded outside-protected-base outcome for that same selected revision. -/
theorem undeliveredEvidenceFromConfiguredBoot (merge : OpaqueMerge.State) :
    ∀ result, result = .open ∨ result = .mergedOutsideProtectedBase →
    ∃ s : RuleRunner.State, RuleRunner.Path Original (grantLaunchState merge 0) s ∧
      (world s).currentArchitect ⟨0, 0⟩ 3 ∧
      ∃ x v requests delivery, (world s).dispatch.issues 0 = some x ∧ x.row.status = .in_progress ∧
        x.closeBasis.verification = some v ∧ v.delivery = .repository requests ∧ delivery ∈ requests ∧
        delivery.id = 7 ∧ x.closeBasis.deliveryResults 7 = some result ∧
        v.agreed ≠ [] ∧ ∀ c ∈ v.agreed, x.closeBasis.results c = some .holds := by
  intro result kind
  have supported (s : RuleRunner.State) (path : RuleRunner.Path Original (grantLaunchState merge 0) s)
      (current : (world s).currentArchitect ⟨0, 0⟩ 3)
      (row : (world s).dispatch.issues 0 = some (bearing result)) :
      ∃ s : RuleRunner.State, RuleRunner.Path Original (grantLaunchState merge 0) s ∧
        (world s).currentArchitect ⟨0, 0⟩ 3 ∧
        ∃ x v requests delivery, (world s).dispatch.issues 0 = some x ∧ x.row.status = .in_progress ∧
          x.closeBasis.verification = some v ∧ v.delivery = .repository requests ∧ delivery ∈ requests ∧
          delivery.id = 7 ∧ x.closeBasis.deliveryResults 7 = some result ∧
          v.agreed ≠ [] ∧ ∀ c ∈ v.agreed, x.closeBasis.results c = some .holds := by
    refine ⟨s, path, current, bearing result, approved, [pr], pr, row, rfl, rfl, rfl, List.mem_cons_self ..,
      rfl, rfl, List.cons_ne_nil _ _, ?_⟩
    intro c member
    change c ∈ [basisCheck] at member
    rw [List.mem_singleton] at member
    subst c
    rfl
  rcases kind with rfl | rfl
  · exact supported _ (throughOpen merge) ⟨rfl, rfl⟩ rfl
  · exact supported _ (throughOutside merge) ⟨rfl, rfl⟩ rfl

private def outsidePublished (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := outsideRecorded merge
  let train := s.native.finalization
  { s with native := { s.native with
    finalization := { train with published := put train.published key (some .landedOutsideProtected) } } }

private theorem publishOutside (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (outsideRecorded merge) .dispatch (.finalization (.publish key .landedOutsideProtected))
      (outsidePublished merge) :=
  .finalization _ trivial (.publish _ _ _ _ rfl rfl) (by intro _ absent; cases absent)

/-- Publishing the recorded outside-base outcome does not credit it as
protected delivery. The close comparison can then retain the real outcome
without leaving an enabled publication unpaid in its continuation. -/
theorem outsidePublicationDoesNotCreditProtectedBase (merge : OpaqueMerge.State) :
    ∃ before after : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .dispatch (.finalization (.publish key .landedOutsideProtected)) after ∧
      after.native.finalization.published key = some .landedOutsideProtected ∧
      (world after).dispatch.issues 0 = some (bearing .mergedOutsideProtectedBase) :=
  ⟨outsideRecorded merge, outsidePublished merge, throughOutside merge, publishOutside merge, rfl, rfl⟩

#print axioms outsidePublicationDoesNotCreditProtectedBase

private def close : CloseProbe := ⟨2, ⟨0, 0⟩, 0, 0, 3, 7⟩
private def observed (outside : Bool) : DeliveryResult :=
  if outside then .mergedOutsideProtectedBase else .open
private def beforeClose (merge : OpaqueMerge.State) (outside : Bool) :=
  if outside then outsideRecorded merge else openSeen merge
private def submit : TimedFleet.Event := .base (.terminal (.submit 2))
private def answer : TimedFleet.Event := .base (.terminal (.answer 2))
private def closeRules : Rules := { fleet := .acceptsUndelivered }

private def after (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }
private def submitted (merge : OpaqueMerge.State) (outside : Bool) : RuleRunner.State :=
  let s := beforeClose merge outside
  let f := { s.fleet.fleet with finalRequests := put s.fleet.fleet.finalRequests 2 (some close.payload) }
  after s submit { s.fleet with fleet := f }

private theorem submitStep (merge : OpaqueMerge.State) (outside : Bool) :
    RuleRunner.Step Original (beforeClose merge outside) .agent (.fleet submit) (submitted merge outside) := by
  let s := beforeClose merge outside
  let row := bearing (observed outside)
  have authorized : close.payload.submittable (world s) := by
    cases outside <;> exact ⟨row, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩
  have launched : TimedFleet.Step s.fleet .agent submit (submitted merge outside).fleet :=
    .base _ _ _ _ (.terminal _ _ _ _ (.submit _ 2 close.payload (by cases outside <;> rfl) authorized) trivial)
      trivial trivial
  refine .fleet s (.native launched) (by intro _ missing; cases outside <;> cases missing)
    (by cases outside <;> rfl) trivial (.inl rfl) (by cases outside <;> exact ⟨trivial, trivial⟩) ?_
  have cfg : s.native.limits = some {} := by cases outside <;> rfl
  rw [RuleRunner.Rules.permitsDrainFleet, cfg]
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    have writes : (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
        ((submitted merge outside).fleet.fleet.finalRequests id).any
          (fun req => decide (req.key.issue = i))) = true := by
      change (if (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
          ((submitted merge outside).fleet.fleet.finalRequests id).any
            (fun req => decide (req.key.issue = i))) then _ else none) = some effect at captured
      split at captured
      · assumption
      · cases captured
    have idEq : id = 2 := by
      by_cases same : id = 2
      · exact same
      · simp [Ne.symm same] at writes
    subst id
    have issueEq : i = 0 := by
      cases outside <;> change decide (0 = i) = true at writes <;>
        exact (of_decide_eq_true writes).symm
    subst i
    cases outside <;>
      have equal : (⟨2, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured <;>
      subst effect <;> exact ⟨rfl, rfl, row, rfl, (by intro missing; cases missing), rfl, rfl, rfl, rfl⟩
  · rintro _ ⟨kind, _⟩ missing
    cases kind <;> cases missing

private theorem refusedBasis (merge : OpaqueMerge.State) (outside : Bool) :
    ¬ close.payload.ready (world (submitted merge outside)) := by
  rintro ⟨x, found, _, _, _, holds, _⟩
  have selected : (world (submitted merge outside)).dispatch.issues 0 = some (bearing (observed outside)) := by
    cases outside <;> rfl
  have eq := Option.some.inj (found.symm.trans selected)
  subst x
  obtain ⟨_, v, verification, _, delivers, _, _⟩ := holds
  have equal : approved = v := Option.some.inj verification
  subst v
  have landed := (delivers.2 pr (List.mem_cons_self ..)).1
  cases outside <;> cases landed

private theorem closeEdges (merge : OpaqueMerge.State) (outside : Bool) :
    ∃ good bad : RuleRunner.State,
      RuleRunner.Step Original (submitted merge outside) .dispatch (.fleet answer) good ∧
      RuleRunner.Step closeRules (submitted merge outside) .dispatch (.fleet answer) bad ∧
      (fleet good).finalReplies 2 = some .refused ∧ (fleet bad).finalReplies 2 = some .committed ∧
      TerminalEffect close.payload (world bad) := by
  have current : (world (submitted merge outside)).dispatch.issues 0 = some (bearing (observed outside)) := by
    cases outside <;> rfl
  all_goals
    let s := submitted merge outside
    let row := bearing (observed outside)
    let denied : TerminalState := { s.fleet.fleet.terminal with
      replies := put s.fleet.fleet.finalReplies 2 (some .refused)
      architectNext := put s.fleet.fleet.refusalActs 2 (some 0) }
    let t := s.fleet.afterBase (.terminal (.answer 2)) (s.fleet.fleet.applyTerminal denied)
    have refused : TimedFleet.Step s.fleet .dispatch answer t :=
      .base _ _ _ _ (.terminal _ _ _ denied
        (.refuse _ 2 close.payload (by cases outside <;> rfl) (by cases outside <;> rfl)
          (refusedBasis merge outside)) trivial) trivial trivial
    let credited := { row.closeBasis with
      deliveryResults := put row.closeBasis.deliveryResults 7 (some .mergedIntoProtectedBase) }
    have changeProof : Audit.CloseEvidenceWith closeRules.fleet row.closeBasis credited :=
      .ignoresDelivery _ 7 (observed outside) rfl (by cases outside <;> decide)
    have holds : credited.holds row.row.basis.revision := by
      refine ⟨rfl, approved, rfl, ?_, ⟨List.cons_ne_nil _ _, ?_⟩, rfl, rfl⟩
      · intro subject member
        change subject ∈ [basisCheck] at member
        rw [List.mem_singleton] at member
        subst subject
        rfl
      · intro request member
        change request ∈ [pr] at member
        rw [List.mem_singleton] at member
        subst request
        exact ⟨rfl, by intro impossible; cases impossible⟩
    have committed := Audit.MoveWith.acceptsWrongCloseEvidence s.fleet 2 0 0 close.key 3 row credited
      (by cases outside <;> rfl) (by cases outside <;> rfl) current rfl rfl (.inl rfl) rfl rfl
      (by cases outside <;> exact ⟨rfl, rfl⟩) changeProof holds
    have free : s.gap = none := by cases outside <;> rfl
    have unattached : s.modeIssue = none := by cases outside <;> rfl
    have cfg : s.native.limits = some {} := by cases outside <;> rfl
    refine ⟨_, _, .fleet s (.native refused) (by intro _ missing; rw [unattached] at missing; cases missing)
      free trivial (.inl rfl) (by cases outside <;> exact ⟨trivial, trivial⟩) ?_,
      .fleet s committed (by intro _ missing; rw [unattached] at missing; cases missing)
        free trivial (.inl rfl) (by cases outside <;> exact ⟨trivial, trivial⟩) ?_, ?_, ?_, ?_⟩
    · rw [RuleRunner.Rules.permitsDrainFleet, cfg]
      refine ⟨fun _ x found => ⟨x, by cases outside <;> exact found, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, id⟩ impossible
        cases kind <;> try cases impossible
        by_cases idEq : id = 2
        · subst id
          cases outside <;> cases impossible
        · simp [NativeDrain.captureCommit, answer, Ne.symm idEq] at impossible
    · rw [RuleRunner.Rules.permitsDrainFleet, cfg]
      refine ⟨?_, ?_, ?_⟩
      · intro i x found
        by_cases same : i = 0
        · subst i
          have exact : row = x := Option.some.inj (current.symm.trans found)
          subst x
          exact ⟨_, rfl, rfl, rfl⟩
        · refine ⟨x, ?_, rfl, rfl⟩
          change put (world s).dispatch.issues 0
            (some { row with row := row.row.edit .done true, closed := some close.key }) i = some x
          rw [put, ite_eq_right same]
          exact found
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, id⟩ receipt
        cases kind <;> try cases receipt
        have idEq : id = 2 := by
          by_cases same : id = 2
          · exact same
          · simp [NativeDrain.captureCommit, answer, Ne.symm same] at receipt
        subst id
        have same : i = 0 := by
          cases outside <;> change decide (0 = i) = true at receipt <;>
            exact (of_decide_eq_true receipt).symm
        subst i
        refine ⟨?_, fun _ => by cases outside <;> rfl⟩
        intro effect found
        have stamp : (⟨2, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := by
          cases outside <;> exact Option.some.inj found
        subst effect
        cases outside <;>
          exact ⟨row, rfl, Or.inl ⟨(by intro missing; cases missing), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · cases outside <;> rfl
    · cases outside <;> rfl
    · cases outside <;> exact ⟨_, rfl, rfl, rfl⟩

/-- Dispatch's authenticated request reaches the actual terminal handler in
both cases, without changing the exact recorded delivery result at the cut. -/
theorem configuredUndeliveredCloseFork (merge : OpaqueMerge.State) (outside : Bool) :
    ∃ cut good bad : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) cut ∧
      (fleet cut).finalRequests 2 = some close.payload ∧ (fleet cut).finalReplies 2 = none ∧
      (world cut).dispatch.issues 0 = some (bearing (observed outside)) ∧
      (bearing (observed outside)).closeBasis.deliveryResults 7 = some (observed outside) ∧
      RuleRunner.Step Original cut .dispatch (.fleet answer) good ∧
      RuleRunner.Step closeRules cut .dispatch (.fleet answer) bad ∧
      (fleet good).finalReplies 2 = some .refused ∧ (fleet bad).finalReplies 2 = some .committed ∧
      TerminalEffect close.payload (world bad) := by
  obtain ⟨good, bad, refuses, commits, first, second, effect⟩ := closeEdges merge outside
  refine ⟨submitted merge outside, good, bad, ?_, ?_, ?_, ?_, ?_, refuses, commits, first, second, effect⟩
  · cases outside
    · exact .next (throughOpen merge) (submitStep merge false)
    · exact .next (throughOutside merge) (submitStep merge true)
  all_goals cases outside <;> rfl

#print axioms configuredUndeliveredCloseFork
#print axioms undeliveredEvidenceFromConfiguredBoot

end Engine.V7.Contracts.Proofs.R12a2
