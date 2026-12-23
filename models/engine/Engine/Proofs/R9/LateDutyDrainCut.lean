import Engine.Proofs.R9.DrainOwedCut

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

noncomputable section

private def lateKey : EscalationKey := ⟨0, 0⟩
private def lateSubject (num : Nat) : CheckSubject := ⟨num, 2⟩
private def oldRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩, modeEpoch := 1 }
private def boundBasis : CloseBasis := { oldRow.closeBasis with issueRevision := 2 }
private def readyRow : Issue := { oldRow with closeBasis := boundBasis }
private abbrev basisLabel : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))

private def rebasedCheckBasis (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := readyDrainCut merge
  let w := world s
  let f := { s.fleet with fleet := { fleet s with engine := { (fleet s).engine with world :=
    { w with dispatch := { w.dispatch with issues := put w.dispatch.issues 0 (some readyRow) } } } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet basisLabel f }

private theorem basisEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readyDrainCut merge) .dispatch (.fleet basisLabel) (rebasedCheckBasis merge) := by
  let s := readyDrainCut merge
  let f := (rebasedCheckBasis merge).fleet
  have raw : TimedFleet.Step s.fleet .dispatch basisLabel f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 oldRow boundBasis rfl rfl) rfl)
      trivial trivial) trivial trivial
  have native : Original.permitsNativeFleet s basisLabel f := by
    refine ⟨trivial, fun before after old new => ?_⟩
    have first : oldRow = before := Option.some.inj old
    have second : readyRow = after := Option.some.inj new
    subst before
    subst after
    exact ⟨rfl, rfl⟩
  have drain : Original.permitsDrainFleet s basisLabel f := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases same : i = 0
      · subst i
        have eq : oldRow = x := Option.some.inj found
        subst x
        exact ⟨readyRow, rfl, rfl, rfl⟩
      · change put (world (RuleRunner.grantLaunchState merge 4)).dispatch.issues 0 (some oldRow) i = some x
          at found
        have missing : (world (RuleRunner.grantLaunchState merge 4)).dispatch.issues i = none := by
          change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0
            (some { oldRow with modeEpoch := 0 }) i = none
          simp [put, same]
        simp [put, same, missing] at found
    · rintro i ⟨kind, id⟩ effect wrote
      cases kind <;> cases wrote
    · rintro i ⟨kind, id⟩ wrote
      cases kind <;> cases wrote
  exact .fleet s (.native raw) (by intro i h; cases h) rfl trivial (Or.inl rfl) native drain

private def appendCheck (s : RuleRunner.State) (x : Issue) (i : Nat) : RuleRunner.State :=
  let f := NativeDuties.recordCheck s.fleet lateKey x (lateSubject i) (some .holds) i
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.check (lateSubject i)) lateKey i
    choice := s.native.captureChoice s.fleet f } }

private theorem appendCheckEdge (s : RuleRunner.State) (x : Issue) (i : Nat)
    (found : (world s).dispatch.issues 0 = some x) (same : x.key 0 = lateKey)
    (basis : x.closeBasis.issueRevision = x.row.basis.revision)
    (freshCheck : x.closeBasis.results (lateSubject i) = none)
    (freshOwed : NativeDuties.FreshOwed s.native.duties s.fleet i)
    (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.duties (.check lateKey (lateSubject i) (some .holds) i))
      (appendCheck s x i) :=
  .duties _ trivial (.check _ _ _ lateKey (lateSubject i) (some .holds) i x found same.symm basis
    (by rw [freshCheck]; intro h; cases h) freshOwed)
    (by intro j h; rw [unattached] at h; cases h)

private def lateChecked (merge : OpaqueMerge.State) : RuleRunner.State := appendCheck (rebasedCheckBasis merge) readyRow 0

private theorem lateCheckEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (rebasedCheckBasis merge) .dispatch
      (.duties (.check lateKey (lateSubject 0) (some .holds) 0)) (lateChecked merge) :=
  appendCheckEdge _ readyRow 0 rfl rfl rfl rfl ⟨rfl, rfl⟩ rfl

private def lateDebt (s : RuleRunner.State) : NativeDutyDrain.Debt := ⟨lateKey, s.fleet.now, s.fleet.now + 1, none⟩

private theorem lateCheckIsOpen (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (lateChecked merge).fleet 0 (.work 0) = some (lateDebt (rebasedCheckBasis merge)) := by
  apply NativeDutyDrain.eligibleOfSource
  · rfl
  · rfl
  · exact ⟨{ readyRow with closeBasis := { boundBasis with results := put boundBasis.results (lateSubject 0) (some .holds) } },
      rfl, rfl, Or.inl rfl⟩
  · exact ⟨_, rfl, rfl, rfl⟩

private theorem lateCheckUncovered (merge : OpaqueMerge.State) :
    ¬ (lateChecked merge).native.dutyDrain.covered (lateChecked merge).fleet 0 .a2 0 := by
  intro covered
  have late : (lateChecked merge).native.dutyDrain.cut (lateChecked merge).fleet 0 .a2 0 (.work 0) =
      some (lateDebt (rebasedCheckBasis merge)) := by
    unfold NativeDutyDrain.State.cut
    have snapshot : (lateChecked merge).native.dutyDrain.snapshots (0, 0, .work 0) = none := rfl
    have inherited : (lateChecked merge).native.dutyDrain.inherited (0, 0, .work 0) = none := rfl
    rw [snapshot, inherited]
    simp [lateCheckIsOpen merge]
  have none : (lateChecked merge).native.dutyDrain.resolve (lateChecked merge).fleet 0 0 (.work 0) = none :=
    NativeDutyDrain.State.resolveWithoutProposal rfl rfl
  have required := covered.1 _ _ late
  rw [none] at required
  cases required

/-- An actual post-fence Dispatch check enlarges the old coverage set even
though the fenced snapshot contains no such duty. The old native grant was
already disposed, and the exact Dispatch conclusion was enabled before
this late duty arrived. -/
theorem lateDutyObstructsReadyDrain (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (lateChecked merge) ∧
    (∃ next, RuleRunner.Step Original (readyDrainCut merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) next) ∧
    (lateChecked merge).native.dutyDrain.snapshots (0, 0, .work 0) = none ∧
    NativeDutyDrain.eligible (lateChecked merge).fleet 0 (.work 0) = some (lateDebt (rebasedCheckBasis merge)) ∧
    (∀ next target, ¬ RuleRunner.Step Original (lateChecked merge) .dispatch (.drain (.finishSwitch 0 1 target)) next) ∧
    (∀ next, ¬ RuleRunner.Step Original (lateChecked merge) .dispatch (.drain (.abortSwitch 0 1)) next) := by
  have prefix := bootToReadyDrainCut merge
  refine ⟨.next (.next prefix.1 (basisEdge merge)) (lateCheckEdge merge), prefix.2.1, rfl, lateCheckIsOpen merge, ?_, ?_⟩
  · intro next target step
    cases step
    expose_names
    have gate : Original.permitsNativeDutyDrain (lateChecked merge) 0 (.finishSwitch 0 1 target) := by
      obtain rfl : 0 = issue := Option.some.inj identified
      exact duties
    rcases gate with empty | mutant | covered
    · cases empty
    · cases mutant
    · exact lateCheckUncovered merge covered
  · intro next step
    cases step
    expose_names
    have gate : Original.permitsNativeDutyDrain (lateChecked merge) 0 (.abortSwitch 0 1) := by
      obtain rfl : 0 = issue := Option.some.inj identified
      exact duties
    rcases gate with empty | mutant | covered
    · cases empty
    · cases mutant
    · exact lateCheckUncovered merge covered

#print axioms lateDutyObstructsReadyDrain

end
end Engine.V7.Contracts.Proofs.R9
