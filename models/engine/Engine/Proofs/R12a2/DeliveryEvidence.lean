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

#print axioms undeliveredEvidenceFromConfiguredBoot

end Engine.V7.Contracts.Proofs.R12a2
