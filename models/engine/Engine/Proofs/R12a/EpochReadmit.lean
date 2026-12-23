import Engine.Proofs.R12a.EpochPrefix
import Engine.Proofs.R12a.CounterexampleEffects

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def oldKey : EscalationKey := ⟨0, 0⟩
private def nextKey : EscalationKey := ⟨0, 1⟩
private def older : Attempt := ⟨oldKey, .architect, .running⟩
private def oldReservation : Admission.Reservation := ⟨3, oldKey, ⟨1, 0⟩, .needsGrant⟩
private def originalRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def priorStopped : Issue := originalRow.withStop oldKey (.person 0)
private def resumedRow : Issue := { priorStopped with row := priorStopped.row.edit .todo false }
private def grantedRow : Issue := { resumedRow with row := resumedRow.row.edit .in_progress false }
private def reservation : Admission.Reservation := ⟨4, nextKey, resumedRow.row.basis, .needsGrant⟩

def resumedVerdict : RuleRunner.EligibilityVerdict := ⟨0, ⟨resumedRow.row.basis, true⟩, .other, 2, .none⟩

private def releaseEdge : TimedFleet.Event := .base (.admission (.release 3))
private def reserveEdge : TimedFleet.Event := .base (.admission (.reserve 4))
private def grantEdge : TimedFleet.Event := .base (.admission (.reply 4))

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }
private def admitted (s : RuleRunner.State) (e : Admission.Action) (next : Admission.State) : RuleRunner.State :=
  capture s (.base (.admission e)) (s.fleet.afterBase (.admission e) ((fleet s).applyAdmission next))

noncomputable def releasedOld (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := resumedAfterStop merge
  let a := (fleet s).admission
  admitted s (.release 3) { a with
    occupied := a.occupied.filter (·.key.issue != 0)
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 0) } } }

noncomputable def readmitEligible (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := releasedOld merge
  let a := (fleet s).admission
  let t := admitted s (.eligibility 0) { a with eligibility := put a.eligibility 0 (some resumedVerdict.eligibility) }
  { t with native := { t.native with
    blockers := fun i => if i = 0 then resumedVerdict.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict 0 (some resumedVerdict.ordinal) } }

noncomputable def readmitReserved (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := readmitEligible merge
  let a := (fleet s).admission
  admitted s (.reserve 4) { a with
    occupied := reservation :: a.occupied
    requests := put a.requests 4 (some reservation)
    world := { a.world with daemon := { a.world.daemon with slots := 0 :: a.world.daemon.slots } } }

noncomputable def readmissionFork (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := readmitReserved merge
  let a := (fleet s).admission
  admitted s (.reply 4) { a with
    world := (a.answer reservation).2
    replies := put a.replies 4 (some (a.answer reservation).1) }

private theorem resumedFound (merge : OpaqueMerge.State) :
    (world (resumedAfterStop merge)).dispatch.issues 0 = some resumedRow := by
  change ((world (firstCommittedStop merge)).resume 0 priorStopped).dispatch.issues 0 = _
  simp [World.resume, put, resumedRow]

private theorem exactGrantWorld (merge : OpaqueMerge.State) :
    (world (readmissionFork merge)).dispatch.issues 0 = some grantedRow := by
  rfl

private abbrev policy (bad : Bool) : Rules := if bad then earlyEpochRules else Original

private theorem liftAdmission (bad : Bool) {s : RuleRunner.State} {p e next}
    (edge : Admission.Step (fleet s).admission p e next) (allowed : Fleet.allowAdmission e)
    (gate : (fleet s).admissionGate e) (free : s.gap = none) (unattached : s.modeIssue = none)
    (normal : (policy bad).permitsNativeFleet s (.base (.admission e)) (admitted s e next).fleet)
    (drain : (policy bad).permitsDrainFleet s (.base (.admission e)) (admitted s e next).fleet) :
    RuleRunner.Step (policy bad) s p (.fleet (.base (.admission e))) (admitted s e next) :=
  .fleet _ (.native (.base _ _ _ _ (.admission _ _ _ _ edge allowed gate) trivial trivial))
    (by simp [RuleRunner.State.keepsMode, unattached]) free trivial (Or.inl (by cases bad <;> rfl)) normal drain

private theorem releaseStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (resumedAfterStop merge) .daemon (.fleet releaseEdge) (releasedOld merge) := by
  have changed : resumedRow.key 0 ≠ oldReservation.key := by decide
  have edge : Admission.Step (fleet (resumedAfterStop merge)).admission .daemon (.release 3) _ :=
    .release _ oldReservation (List.mem_cons_self ..) (.inr ⟨resumedRow, resumedFound merge, .inl changed⟩)
  exact liftAdmission bad edge trivial trivial rfl rfl ⟨trivial, trivial⟩ (by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible)

private theorem announceStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (releasedOld merge) .dispatch (.eligibility resumedVerdict) (readmitEligible merge) := by
  let s := releasedOld merge
  let t := readmitEligible merge
  have received : resumedVerdict.authorized s := by
    refine ⟨rfl, ?_, resumedRow, resumedFound merge, rfl, trivial⟩
    change true = true ↔ ∀ b ∈ ([] : List IssueId), _
    simp
  have native : TimedFleet.Step s.fleet .dispatch resumedVerdict.event t.fleet := .base _ _ _ _
    (.admission _ _ _ _ (.eligibility _ 0 resumedRow true (resumedFound merge)) trivial trivial) trivial trivial
  refine .eligibility s resumedVerdict received (.native native) rfl (Or.inl ⟨?_, rfl⟩)
    (by intro _ impossible; cases impossible) ?_
  · cases bad <;> intro impossible <;> cases impossible
  · refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private theorem reserveStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (readmitEligible merge) .daemon (.fleet reserveEdge) (readmitReserved merge) := by
  let s := readmitEligible merge
  let t := readmitReserved merge
  have only : ∀ j x other, (fleet s).admission.candidate j x other → j = 0 := by
    intro j x other candidate
    by_cases same : j = 0
    · exact same
    · have published := candidate.1.2.2
      change put (put (fun _ => none) 0 (some RuleRunner.grantLaunchVerdict.eligibility)) 0
        (some resumedVerdict.eligibility) j = some ⟨x.row.basis, true⟩ at published
      simp [put, same] at published
  let a := (fleet s).admission
  have edge : Admission.Step a .daemon (.reserve 4) { a with
      world := { a.world with daemon := { a.world.daemon with slots := 0 :: a.world.daemon.slots } }
      occupied := reservation :: a.occupied
      requests := put a.requests 4 (some reservation) } := by
    refine .reserve _ 0 4 resumedRow .needsGrant ⟨⟨resumedFound merge, rfl, rfl⟩, rfl, ?_⟩
      (by change 0 < 1; decide) rfl ?_
    · intro _ impossible
      cases impossible
    · intro j x other candidate
      have root := only j x other candidate
      subst j
      exact Nat.le_refl _
  refine liftAdmission bad edge trivial ⟨0, rfl⟩ rfl rfl ⟨trivial, trivial⟩ ?_
  change s.native.drain.permitsFleet s.fleet reserveEdge t.fleet (policy bad).mode
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    by_cases sameId : id = 4
    · subst id
      by_cases sameIssue : i = 0
      · subst i
        have same := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, resumedRow, resumedFound merge,
          ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
      · change (if decide (0 = i) then _ else none) = some effect at captured
        simp [Ne.symm sameIssue] at captured
    · change (if (decide (4 = id ∧ s.fleet.fleet.grants id = none) &&
          (t.fleet.fleet.grants id).any fun r => decide (r.key.issue = i)) then _ else none) = some effect at captured
      simp [Ne.symm sameId] at captured
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private theorem grantStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (readmitReserved merge) .dispatch (.fleet grantEdge) (readmissionFork merge) := by
  let s := readmitReserved merge
  let t := readmissionFork merge
  have edge : Admission.Step (fleet s).admission .dispatch (.reply 4) _ := .answer _ 4 reservation rfl rfl rfl
  refine liftAdmission bad edge trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  change s.native.drain.permitsFleet s.fleet grantEdge t.fleet (policy bad).mode
  refine ⟨?_, ?_, ?_⟩
  · intro i x known
    change (world s).dispatch.issues i = some x at known
    by_cases same : i = 0
    · subst i
      have exactRow : resumedRow = x := Option.some.inj known
      subst x
      exact ⟨grantedRow, exactGrantWorld merge, rfl, rfl⟩
    · exact ⟨x, by
        change ((fleet s).admission.answer reservation).2.dispatch.issues i = some x
        have written : ((fleet s).admission.answer reservation).2 = { world s with
          dispatch := { (world s).dispatch with issues := put (world s).dispatch.issues 0 (some grantedRow) } } := rfl
        rw [written]
        simpa only [put, ite_eq_right same] using known, rfl, rfl⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ captured
    cases kind <;> try cases captured
    have sameId : id = 4 := by
      by_cases same : id = 4
      · exact same
      · simp [NativeDrain.captureCommit, grantEdge, Ne.symm same] at captured
    subst id
    have sameIssue : i = 0 := by
      change decide (0 = i) = true at captured
      exact (of_decide_eq_true captured).symm
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect captured
    have same := Option.some.inj captured
    subst effect
    exact ⟨resumedRow, resumedFound merge, .inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
      rfl, rfl, trivial⟩

/-- After the real resume, both profiles release the old reservation, publish
ordinal two, and acquire the new epoch's admission grant. -/
theorem stoppedIssueReadmission (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (resumedAfterStop merge) .daemon (.fleet releaseEdge) (releasedOld merge) ∧
    RuleRunner.Step (policy bad) (releasedOld merge) .dispatch (.eligibility resumedVerdict) (readmitEligible merge) ∧
    RuleRunner.Step (policy bad) (readmitEligible merge) .daemon (.fleet reserveEdge) (readmitReserved merge) ∧
    RuleRunner.Step (policy bad) (readmitReserved merge) .dispatch (.fleet grantEdge) (readmissionFork merge) ∧
    (world (readmissionFork merge)).daemon.attempts 3 = some older ∧
    (timed (readmissionFork merge)).current nextKey :=
  ⟨releaseStep merge bad, announceStep merge bad, reserveStep merge bad, grantStep merge bad, rfl,
    grantedRow, exactGrantWorld merge, rfl, Or.inl rfl⟩

#print axioms stoppedIssueReadmission

noncomputable def readmissionRetired (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := readmissionFork merge
  { s with fleet := NativeTiming.retireOlder s.fleet 3 older }

private def newSlotPending (s : RuleRunner.State) : RuleRunner.State :=
  let f := fleet s
  let w := world s
  capture s (.start nextKey 4) { s.fleet with
    fleet := { f with engine := { f.engine with world := { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts 4 (some ⟨nextKey, .architect, .pending⟩) } } } }
    starts := put s.fleet.starts 4 (some ⟨nextKey, .architect, s.fleet.now + s.fleet.startLimit⟩) }

private noncomputable def atStartCut (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then readmissionFork merge else readmissionRetired merge

noncomputable def readmissionStarted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  newSlotPending (atStartCut merge bad)

private theorem oldAttemptRetires (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readmissionFork merge) .daemon (.retireOlder 3) (readmissionRetired merge) :=
  .retireOlder _ 3 older grantedRow rfl (exactGrantWorld merge) (by decide) (by decide)

private theorem startCutAttempts (merge : OpaqueMerge.State) (bad : Bool) (id : SessionId) :
    (world (atStartCut merge bad)).daemon.attempts id =
      if id = 3 then some (if bad then older else { older with phase := .ended }) else none := by
  cases bad
  · change (if id = 3 then some ({ older with phase := .ended } : Attempt) else
      if id = 3 then some older else if id = 3 then some (⟨oldKey, .architect, .pending⟩ : Attempt) else none) = _
    by_cases same : id = 3 <;> simp [same]
  · change (if id = 3 then some older else
      if id = 3 then some (⟨oldKey, .architect, .pending⟩ : Attempt) else none) = _
    by_cases same : id = 3 <;> simp [same]

private theorem startCutPhase (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (atStartCut merge bad) .daemon (.fleet (.start nextKey 4))
      (readmissionStarted merge bad) := by
  let s := atStartCut merge bad
  let t := readmissionStarted merge bad
  have rowAt : (world s).dispatch.issues 0 = some grantedRow := by cases bad <;> exact exactGrantWorld merge
  have slot : (fleet s).hasAdmittedSlot nextKey := by
    cases bad <;> exact ⟨reservation, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have empty : (world s).daemon.attempts 4 = none := by rw [startCutAttempts]; rfl
  have noWait : ¬ (world s).openPersonWait nextKey := by
    rintro ⟨id, ask, _, absent, _⟩
    cases bad <;> cases absent
  have noSameEpoch : ¬ LiveOrReplacing (world s) nextKey := by
    rintro ⟨id, a, known, same, _, _⟩
    rw [startCutAttempts] at known
    split at known
    · cases bad <;> cases Option.some.inj known <;> cases same
    · cases known
  have timing : TimedFleet.Step s.fleet .daemon (.start nextKey 4) t.fleet :=
    .start _ nextKey 4 _ (.engine _ _ _ _
      (.retryArchitect _ nextKey 4 grantedRow 0 rowAt rfl (Or.inl rfl) (by cases bad <;> exact List.mem_cons_self ..)
        empty noWait (by cases bad <;> exact Nat.le_refl 0)) trivial ⟨⟨0, by cases bad <;> rfl⟩, slot⟩)
      (by cases bad <;> exact Nat.le_refl 0) noSameEpoch (by cases bad <;> rfl) (by cases bad <;> rfl)
  have epoch : (policy bad).permitsEpoch s.fleet nextKey := by
    cases bad
    · left
      intro id a known _ _
      change (world (atStartCut merge false)).daemon.attempts id = some a at known
      rw [startCutAttempts] at known
      split at known
      · cases Option.some.inj known
        rfl
      · cases known
    · exact Or.inr rfl
  have captured : (policy bad).permitsDrainFleet s (.start nextKey 4) t.fleet := by
    have configured : s.native.limits = some {} := by cases bad <;> rfl
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have author : (decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun ticket => decide (ticket.key = nextKey))) = true := by
        change (if (decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun ticket => decide (ticket.key = nextKey))) then _ else none) = some effect at queued
        split at queued
        · assumption
        · cases queued
      have numbered : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at author
      have issue : 0 = i := by
        by_cases same : 0 = i
        · exact same
        · simp [same] at author
      subst id; subst i
      cases bad <;> cases Option.some.inj queued <;>
        exact ⟨rfl, rfl, grantedRow, rowAt, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have native : (policy bad).permitsNativeFleet s (.start nextKey 4) t.fleet := by
    cases bad <;> exact ⟨trivial, trivial, epoch⟩
  exact .fleet s (.native timing) (by intro _ missing; cases bad <;> cases missing) (by cases bad <;> rfl)
    trivial (Or.inl (by cases bad <;> rfl)) native captured

theorem configuredEarlyReadmissionFork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readmissionFork merge) .daemon (.retireOlder 3) (readmissionRetired merge) ∧
    (world (readmissionRetired merge)).daemon.attempts 3 = some { older with phase := .ended } ∧
    RuleRunner.Step Original (readmissionRetired merge) .daemon (.fleet (.start nextKey 4))
      (readmissionStarted merge false) ∧
    RuleRunner.Step earlyEpochRules (readmissionFork merge) .daemon (.fleet (.start nextKey 4))
      (readmissionStarted merge true) ∧
    (world (readmissionStarted merge true)).daemon.attempts 3 = some older :=
  ⟨oldAttemptRetires merge, rfl, startCutPhase merge false, startCutPhase merge true, rfl⟩

#print axioms configuredEarlyReadmissionFork

end Engine.V7.Contracts.Proofs.R12a
