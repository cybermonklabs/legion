import Engine.NativeDrainControls
import Engine.Proofs.R12b2.Violations

namespace Engine.V7.Proofs.R12b2.DeadlineActivity

open Engine.V6 Contracts
open RuleRunner (grantLaunchState grantLaunchStep)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def basis : CloseBasis := { issueRevision := 2 }
private def revised : Issue := { row with closeBasis := basis }
private def check : CheckSubject := ⟨4, 2⟩
private def owed : OwedRecord := ⟨key, 0, 1⟩
private def extended : OwedRecord := { owed with deadline := 2 }
private def checked : Issue := { revised with closeBasis := {
  basis with results := put basis.results check (some .holds) } }
private def verdict : RuleRunner.EligibilityVerdict :=
  { issue := 0, eligibility := ⟨⟨2, 0⟩, true⟩, source := .other, ordinal := 2 }
private def activityFault : Rules := { fleet := .restartsDeadlineOnActivity }
private def basisLabel : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))
private def checkLabel : NativeDuties.Event := .check key check (some .holds) 9

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def basisMarked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 4
  let f := s.fleet.fleet
  let w := world s
  let engine := { f.engine with world := { w with dispatch := {
    w.dispatch with issues := put w.dispatch.issues 0 (some revised) } } }
  capture s basisLabel { s.fleet with fleet := { f with engine } }

private def owedAt (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := basisMarked merge
  let next := NativeDuties.recordCheck s.fleet key revised check (some .holds) 9
  { s with
    fleet := next
    native := { s.native with
      duties := s.native.duties.markSource (.check check) key 9
      choice := s.native.captureChoice s.fleet next } }

private def cut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := owedAt merge
  capture s .tick { s.fleet with now := s.fleet.now + 1 }

private def published (s : RuleRunner.State) : TimedFleet.State :=
  { s.fleet with fleet := { s.fleet.fleet with
    eligibility := put s.fleet.fleet.eligibility 0 (some verdict.eligibility) } }

private def reset (s : RuleRunner.State) : TimedFleet.State :=
  let f := published s
  let w := NativeDrain.world f
  let engine := { f.fleet.engine with world := { w with dispatch := {
    w.dispatch with obligations := put w.dispatch.obligations 9 (some extended) } } }
  { f with fleet := { f.fleet with engine } }

private def observed (s : RuleRunner.State) (f : TimedFleet.State) : RuleRunner.State :=
  { s with
    fleet := f
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 }
    native := { s.native.captureFleet s.fleet verdict.event f with
      blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
      lastVerdict := put s.native.lastVerdict verdict.issue (some verdict.ordinal) } }

private theorem alignBasis (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantLaunchState merge 4) .dispatch (.fleet basisLabel) (basisMarked merge) := by
  let s := grantLaunchState merge 4
  let t := (basisMarked merge).fleet
  have frame : ∀ i, i ≠ 0 → (NativeDrain.world t).dispatch.issues i = (world s).dispatch.issues i := by
    intro i other
    change put (world s).dispatch.issues 0 (some revised) i = (world s).dispatch.issues i
    rw [put, ite_eq_right other]
  have step : TimedFleet.Step s.fleet .dispatch basisLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 row basis rfl rfl) rfl) trivial trivial) trivial trivial
  have native : Original.permitsNativeFleet s basisLabel t := by
    refine ⟨trivial, ?_⟩
    intro x y prior next
    have sameX : row = x := Option.some.inj prior
    have sameY : revised = y := Option.some.inj next
    subst x; subst y
    exact ⟨rfl, rfl⟩
  have drain : Original.permitsDrainFleet s basisLabel t := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x prior
      by_cases atZero : i = 0
      · subst i
        have same : row = x := Option.some.inj prior
        subst x
        exact ⟨revised, rfl, rfl, rfl⟩
      · exact ⟨x, (frame i atZero).trans prior, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native step) (by intro i h; cases h) rfl trivial (Or.inl rfl) native drain

private theorem checkStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (basisMarked merge) .dispatch (.duties checkLabel) (owedAt merge) :=
  .duties _ trivial (.check _ _ _ key check (some .holds) 9 revised rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl⟩)
    (by intro i h; cases h)

private theorem tickStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (owedAt merge) .daemon (.fleet .tick) (cut merge) := by
  let s := owedAt merge
  exact .fleet s (.native (.tick _)) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩
    ⟨fun _ x found => ⟨x, found, rfl, rfl⟩,
      (by rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible),
      (by rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible)⟩

private theorem launch (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 4) :
    RuleRunner.Path Original (grantLaunchState merge 0) (grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (grantLaunchStep merge n (by omega))

private theorem fork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (cut merge) .dispatch (.eligibility verdict) (observed (cut merge) (published (cut merge))) ∧
    RuleRunner.Step activityFault (cut merge) .dispatch (.eligibility verdict) (observed (cut merge) (reset (cut merge))) := by
  let s := cut merge
  have publish : TimedFleet.Step s.fleet .dispatch verdict.event (published s) :=
    .base s.fleet .dispatch (.admission (.eligibility 0)) _
      (.admission s.fleet.fleet .dispatch (.eligibility 0) _
        (.eligibility s.fleet.fleet.admission 0 checked true rfl) trivial trivial) trivial trivial
  have approved : verdict.authorized s := by
    refine ⟨rfl, ?_, _, rfl, rfl, trivial⟩
    change true = true ↔ ∀ blocker ∈ ([] : List IssueId), _
    simp
  have originalDrain : Original.permitsDrainFleet s verdict.event (published s) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have faultDrain : activityFault.permitsDrainFleet s verdict.event (reset s) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact ⟨.eligibility s verdict approved (.native publish) rfl (Or.inl ⟨id, rfl⟩) (by intro i h; cases h) originalDrain,
    .eligibility s verdict approved (.restartsDeadlineOnActivity _ _ 9 owed rfl rfl (Nat.le_refl 1) publish)
      rfl (Or.inl ⟨id, rfl⟩) (by intro i h; cases h) faultDrain⟩

/-- A real native check opens the obligation; a later typed eligibility verdict for
that issue is not progress and cannot move that deadline. -/
theorem bootedDeadlineActivityFork (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      (world before).dispatch.obligations 9 = some owed ∧ owed.deadline ≤ (timed before).now ∧
      RuleRunner.Step Original before .dispatch (.eligibility verdict) good ∧
      RuleRunner.Step activityFault before .dispatch (.eligibility verdict) bad ∧
      (world good).dispatch.obligations 9 = some owed ∧
      (world bad).dispatch.obligations 9 = some extended ∧ owed.deadline < extended.deadline := by
  refine ⟨cut merge, _, _, ?_, rfl, Nat.le_refl 1, (fork merge).1, (fork merge).2, rfl, rfl, Nat.lt_succ_self 1⟩
  exact .next (.next (.next (launch merge 4 (by decide)) (alignBasis merge)) (checkStep merge)) (tickStep merge)

#print axioms bootedDeadlineActivityFork

end Engine.V7.Proofs.R12b2.DeadlineActivity
