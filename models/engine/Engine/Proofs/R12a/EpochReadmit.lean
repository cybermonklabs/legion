import Engine.Proofs.R12a.EpochPrefix
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R12a.StopContinuation
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.R12a.FiniteInputs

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
    (by intro issue attached; rw [unattached] at attached; cases attached)
    free trivial (Or.inl (by cases bad <;> rfl)) normal drain

private theorem releaseStep (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (resumedAfterStop merge) .daemon (.fleet releaseEdge) (releasedOld merge) := by
  have changed : resumedRow.key 0 ≠ oldReservation.key := by decide
  have edge : Admission.Step (fleet (resumedAfterStop merge)).admission .daemon (.release 3) _ :=
    .release _ oldReservation (List.mem_cons_self ..) (.inr ⟨resumedRow, resumedFound merge, .inl changed⟩)
  exact liftAdmission bad edge trivial trivial rfl rfl (by cases bad <;> exact ⟨trivial, trivial⟩) (by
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
    rename_i generation
    change (if decide (4 = id ∧ s.fleet.fleet.grants id = none) &&
        (t.fleet.fleet.grants id).any (fun r => decide (r.key.issue = i)) &&
        ((world s).dispatch.issues i).any (fun x => decide (x.modeEpoch = generation)) then
      ((world s).dispatch.issues i).map
        (fun x => (⟨id, .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = some effect at captured
    by_cases sameId : id = 4
    · subst id
      by_cases sameIssue : i = 0
      · subst i
        by_cases initial : generation = 0
        · subst generation
          cases Option.some.inj captured
          have sameMode : (policy bad).mode = .original := by cases bad <;> rfl
          simp only [sameMode]
          exact ⟨rfl, rfl, resumedRow, resumedFound merge,
            ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
        · change (if decide (0 = generation) then _ else none) = some effect at captured
          simp [Ne.symm initial] at captured
      · change (if decide (0 = i) && _ then _ else none) = some effect at captured
        simp [Ne.symm sameIssue] at captured
    · simp [Ne.symm sameId] at captured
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
    rename_i generation
    have sameId : id = 4 := by
      by_cases same : id = 4
      · exact same
      · simp [NativeDrain.captureCommit, grantEdge, Ne.symm same] at captured
    subst id
    have sameIssue : i = 0 := by
      change (decide (0 = i) && _) = true at captured
      exact (of_decide_eq_true (Bool.and_eq_true_iff.mp captured).1).symm
    subst i
    have initial : generation = 0 := by
      change decide (0 = generation) = true at captured
      exact (of_decide_eq_true captured).symm
    subst generation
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
  .retireOlder _ 3 older grantedRow rfl (exactGrantWorld merge) (Or.inl (by decide)) (by decide)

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
    cases bad <;>
      exact ⟨trivial, trivial, epoch, Or.inl ⟨grantedRow, rowAt, rfl, rfl, rfl, rfl⟩,
        fun _ _ _ known => by cases known⟩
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

private noncomputable def readmissionBadRetired (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := readmissionStarted merge true
  { s with fleet := NativeTiming.retireOlder s.fleet 3 older }

private theorem badRetiresAfterStart (merge : OpaqueMerge.State) :
    RuleRunner.Step earlyEpochRules (readmissionStarted merge true) .daemon (.retireOlder 3)
      (readmissionBadRetired merge) :=
  .retireOlder _ 3 older grantedRow rfl (exactGrantWorld merge) (Or.inl (by decide)) (by decide)

noncomputable def readmissionState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 11 then stopResumeState merge n else
  match n with
  | 12 => releasedOld merge
  | 13 => readmitEligible merge
  | 14 => readmitReserved merge
  | 15 => readmissionFork merge
  | 16 => if bad then readmissionStarted merge true else readmissionRetired merge
  | _ => if bad then readmissionBadRetired merge else readmissionStarted merge false

def readmissionEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 11 then stopResumeEvent n else
  match n with
  | 11 => .fleet releaseEdge
  | 12 => .eligibility resumedVerdict
  | 13 => .fleet reserveEdge
  | 14 => .fleet grantEdge
  | 15 => if bad then .fleet (.start nextKey 4) else .retireOlder 3
  | _ => if bad then .retireOlder 3 else .fleet (.start nextKey 4)

def readmissionOwner (n : Nat) : Part :=
  if n < 11 then stopResumeOwner n else
  match n with
  | 12 | 14 => .dispatch
  | _ => .daemon

private theorem afterResumeUnbuffered (bad : Bool) {s : RuleRunner.State} {e : RuleRunner.Event}
    (empty : s.native.pendingInput = none) : RuleRunner.NativeUrgency.permits (policy bad) s e := by
  cases bad <;> exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty]))

theorem readmissionPrefixStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 17) :
    ComposedStep (policy bad) (readmissionState merge bad n) {} (readmissionOwner n)
      (readmissionEvent bad n) none (readmissionState merge bad (n + 1)) {} := by
  by_cases early : n < 11
  · have source : n ≤ 11 := by omega
    have target : n + 1 ≤ 11 := by omega
    cases bad
    · simpa only [readmissionState, readmissionOwner, readmissionEvent, early, source, target, ite_true, policy,
        Bool.false_eq_true, ite_false]
        using stopResumePrefixStep merge n early
    · simpa only [readmissionState, readmissionOwner, readmissionEvent, early, source, target, ite_true, policy]
        using earlyEpochStopResumePrefix merge n early
  · have sample : n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 := by omega
    rcases sample with i | i | i | i | i | i <;> subst n
    · exact ⟨releaseStep merge bad, rfl, afterResumeUnbuffered bad rfl⟩
    · exact ⟨announceStep merge bad, rfl, afterResumeUnbuffered bad rfl⟩
    · exact ⟨reserveStep merge bad, rfl, afterResumeUnbuffered bad rfl⟩
    · exact ⟨grantStep merge bad, rfl, afterResumeUnbuffered bad rfl⟩
    · cases bad
      · exact ⟨oldAttemptRetires merge, rfl, afterResumeUnbuffered false rfl⟩
      · exact ⟨startCutPhase merge true, rfl, afterResumeUnbuffered true rfl⟩
    · cases bad
      · exact ⟨startCutPhase merge false, rfl, afterResumeUnbuffered false rfl⟩
      · exact ⟨badRetiresAfterStart merge, rfl, afterResumeUnbuffered true rfl⟩

noncomputable def readmissionPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (policy bad) 17 where
  state := readmissionState merge bad
  sender _ := {}
  owner := readmissionOwner
  event := readmissionEvent bad
  senderEvent _ := none
  valid := readmissionPrefixStep merge bad

#print axioms readmissionPrefix

def readmissionPrefixScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.terminal (.submit 2))))
  | 10 => some (.dispatch (.base (.engine (.engine (.resumed 0)))))
  | 12 => some (.eligibility resumedVerdict)
  | _ => none

def readmissionProbe : EpochProbe := ⟨firstStopReceipt, 3, older, nextKey, 4⟩

theorem earlyReadmissionCuts (merge : OpaqueMerge.State) :
    (world (readmissionState merge true 15)).daemon.attempts 3 = some older ∧
    readmissionEvent true 15 = .fleet (.start nextKey 4) ∧
    (world (readmissionState merge true 16)).daemon.attempts 3 = some older ∧
    readmissionEvent false 16 = .fleet (.start nextKey 4) ∧
    (world (readmissionState merge false 16)).daemon.attempts 3 = some { older with phase := .ended } :=
  ⟨rfl, rfl, rfl, rfl, rfl⟩

#print axioms earlyReadmissionCuts

#print axioms configuredEarlyReadmissionFork

private def secondStopRequest : TerminalRequest := .stop nextKey (.person 0) 0 4
private def secondStopFeed : StopReceipt := ⟨nextKey, .person 0, 2⟩

private noncomputable def readmissionStopSubmitted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.submit (readmissionState merge bad 17) 5 secondStopRequest

private noncomputable def readmissionStopCommitted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.commit (readmissionStopSubmitted merge bad) 5 nextKey grantedRow (.person 0)

private noncomputable def readmissionStopBuffered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := readmissionStopCommitted merge bad
  { s with native := s.native.ingest s.fleet.now (.stopFeed secondStopFeed) }

private noncomputable def readmissionStopApplied (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := readmissionStopBuffered merge bad
  { s with fleet := NativeTiming.applyStop s.fleet ((policy bad).stopFromView s secondStopFeed)
           gap := (policy bad).stopGap s
           native := { s.native with pendingInput := none } }

noncomputable def readmissionReleased (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.releaseReservation (readmissionStopApplied merge bad) reservation

theorem readmissionStopsAndReleases (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (policy bad) (readmissionState merge bad 17) .agent
      (.fleet (.base (.terminal (.submit 5)))) (readmissionStopSubmitted merge bad) ∧
    RuleRunner.Step (policy bad) (readmissionStopSubmitted merge bad) .dispatch
      (.fleet (.base (.terminal (.answer 5)))) (readmissionStopCommitted merge bad) ∧
    RuleRunner.Step (policy bad) (readmissionStopCommitted merge bad) .daemon (.ingress (.stopFeed secondStopFeed))
      (readmissionStopBuffered merge bad) ∧
    RuleRunner.Step (policy bad) (readmissionStopBuffered merge bad) .daemon (.applyStop secondStopFeed)
      (readmissionStopApplied merge bad) ∧
    RuleRunner.Step (policy bad) (readmissionStopApplied merge bad) .daemon (.fleet (.base (.admission (.release 4))))
      (readmissionReleased merge bad) ∧
    (fleet (readmissionReleased merge bad)).occupied = [] := by
  let s := readmissionState merge bad 17
  have found : (world s).dispatch.issues 0 = some grantedRow := by cases bad <;> exact exactGrantWorld merge
  have phase : StopContinuation.phaseRow s 5 nextKey 0 := by
    cases bad <;> exact ⟨rfl, rfl, rfl, rfl, grantedRow, found, rfl, rfl⟩
  have stop := StopContinuation.terminalStopEdges (policy bad) s 5 nextKey grantedRow (.person 0) 4 {}
    found rfl (Or.inl rfl) rfl (by intro _ denied; cases denied)
    (by cases bad <;> rfl) (by cases bad <;> rfl) phase
    (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
    (by cases bad <;> rfl) (by cases bad <;> trivial)
  let t := readmissionStopApplied merge bad
  have released := StopContinuation.releaseStoppedReservation (policy bad) t reservation
    (by cases bad <;> exact List.mem_cons_self ..)
    ⟨grantedRow.withStop nextKey (.person 0), by cases bad <;> rfl, by decide⟩
    (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
    {} (by cases bad <;> rfl) (by cases bad <;> trivial) (by cases bad <;> rfl)
  exact ⟨stop.1, stop.2.1, .ingress _ _ (by cases bad <;> rfl), .applyStop _ _ rfl,
    released, by cases bad <;> rfl⟩

#print axioms readmissionStopsAndReleases

private def firstGrantPayload : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private noncomputable def nextGrantPayload (merge : OpaqueMerge.State) : RuleRunner.ReplyPayload :=
  .grant (((fleet (readmitReserved merge)).admission.answer reservation).1)
private def terminalPayload : RuleRunner.ReplyPayload := .terminal .committed

private def oldRepliesDone : RuleRunner.SenderState := grantAndStop firstGrantPayload 6
private noncomputable def nextGrantDone (merge : OpaqueMerge.State) : RuleRunner.SenderState :=
  replySettled oldRepliesDone (.grant 4) (nextGrantPayload merge)

private noncomputable def epochSender (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.SenderState :=
  if n ≤ 28 then grantAndStop firstGrantPayload (n - 22)
  else if n ≤ 31 then settleOne oldRepliesDone (.grant 4) (nextGrantPayload merge) (n - 28)
  else settleOne (nextGrantDone merge) (.terminal 5) terminalPayload (n - 31)

private def epochTag (n : Nat) : Option RuleRunner.SenderAction :=
  if n < 22 then none
  else if n < 28 then grantAndStopTag (n - 22)
  else if n < 31 then settleOneTag (.grant 4) (n - 28)
  else settleOneTag (.terminal 5) (n - 31)

private def epochSenderPart (n : Nat) : Part :=
  if n < 28 then grantAndStopOwner (n - 22)
  else if n < 31 then settleOnePart (.grant 4) (n - 28)
  else settleOnePart (.terminal 5) (n - 31)

private noncomputable def epochServiceState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 17 then readmissionState merge bad n else
  match n with
  | 18 => readmissionStopSubmitted merge bad
  | 19 => readmissionStopCommitted merge bad
  | 20 => readmissionStopBuffered merge bad
  | 21 => readmissionStopApplied merge bad
  | _ => readmissionReleased merge bad

private def epochServiceEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 17 then readmissionEvent bad n else
  match n with
  | 17 => .fleet (.base (.terminal (.submit 5)))
  | 18 => .fleet (.base (.terminal (.answer 5)))
  | 19 => .ingress (.stopFeed secondStopFeed)
  | 20 => .applyStop secondStopFeed
  | 21 => .fleet (.base (.admission (.release 4)))
  | _ => (epochTag n).elim (.fleet .tick) .sender

private def epochServiceOwner (n : Nat) : Part :=
  if n < 17 then readmissionOwner n else
  match n with
  | 17 => .agent
  | 18 => .dispatch
  | 19 | 20 | 21 => .daemon
  | _ => epochSenderPart n

private theorem epochServiceCleanup (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (late : 17 ≤ n)
    (bound : n < 22) :
    ComposedStep (policy bad) (epochServiceState merge bad n) {} (epochServiceOwner n) (epochServiceEvent bad n)
      none (epochServiceState merge bad (n + 1)) {} := by
  have sample : n = 17 ∨ n = 18 ∨ n = 19 ∨ n = 20 ∨ n = 21 := by omega
  have built := readmissionStopsAndReleases merge bad
  rcases sample with i | i | i | i | i <;> subst n
  · exact ⟨built.1, rfl, afterResumeUnbuffered bad (by cases bad <;> rfl)⟩
  · exact ⟨built.2.1, rfl, afterResumeUnbuffered bad (by cases bad <;> rfl)⟩
  · exact ⟨built.2.2.1, rfl, afterResumeUnbuffered bad (by cases bad <;> rfl)⟩
  · cases bad <;> exact ⟨built.2.2.2.1, rfl, Or.inr (Or.inr ⟨.stopFeed secondStopFeed, rfl, rfl⟩)⟩
  · exact ⟨built.2.2.2.2.1, rfl, afterResumeUnbuffered bad rfl⟩

private theorem epochServiceFirst (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 17) :
    ComposedStep (policy bad) (epochServiceState merge bad n) {} (epochServiceOwner n) (epochServiceEvent bad n)
      none (epochServiceState merge bad (n + 1)) {} := by
  have first : epochServiceState merge bad n = readmissionState merge bad n := ite_eq_left (by omega)
  have next : epochServiceState merge bad (n + 1) = readmissionState merge bad (n + 1) := ite_eq_left (by omega)
  have part : epochServiceOwner n = readmissionOwner n := ite_eq_left early
  have label : epochServiceEvent bad n = readmissionEvent bad n := ite_eq_left early
  rw [first, next, part, label]
  exact readmissionPrefixStep merge bad n early

noncomputable def stoppedReadmissionPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (policy bad) 22 where
  state := epochServiceState merge bad
  sender _ := {}
  owner := epochServiceOwner
  event := epochServiceEvent bad
  senderEvent _ := none
  valid n within :=
    if early : n < 17 then epochServiceFirst merge bad n early
    else epochServiceCleanup merge bad n (by omega) within

#print axioms stoppedReadmissionPrefix

private theorem readmissionReceiptsPresent (merge : OpaqueMerge.State) (bad : Bool) :
    let s := readmissionReleased merge bad
    RuleRunner.DurableReply s (.grant 3) = some firstGrantPayload ∧
    RuleRunner.DurableReply s (.terminal 2) = some terminalPayload ∧
    RuleRunner.DurableReply s (.grant 4) = some (nextGrantPayload merge) ∧
    RuleRunner.DurableReply s (.terminal 5) = some terminalPayload ∧
    RuleRunner.RequestRecorded s (.grant 3) ∧ RuleRunner.RequestRecorded s (.terminal 2) ∧
    RuleRunner.RequestRecorded s (.grant 4) ∧ RuleRunner.RequestRecorded s (.terminal 5) := by
  let s := readmissionReleased merge bad
  have oldGrant : (fleet s).grants 3 = some oldReservation := by cases bad <;> rfl
  have oldStop : (fleet s).finalRequests 2 = some (.stop oldKey (.person 0) 0 3) := by cases bad <;> rfl
  have newGrant : (fleet s).grants 4 = some reservation := by cases bad <;> rfl
  have newStop : (fleet s).finalRequests 5 = some secondStopRequest := by cases bad <;> rfl
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · intro absent; cases oldGrant.symm.trans absent
  · intro absent; cases oldStop.symm.trans absent
  · intro absent; cases newGrant.symm.trans absent
  · intro absent; cases newStop.symm.trans absent

private theorem readmissionSettledSample (merge : OpaqueMerge.State) (bad : Bool) (n : Nat)
    (first : 22 ≤ n) (last : n < 34) :
    ComposedStep (policy bad) (readmissionReleased merge bad) (epochSender merge n) (epochSenderPart n)
      ((epochTag n).elim (.fleet .tick) .sender) (epochTag n)
      (readmissionReleased merge bad) (epochSender merge (n + 1)) := by
  let s := readmissionReleased merge bad
  obtain ⟨firstGrant, firstStop, secondGrant, secondStop, oldGrantSeen, oldStopSeen, newGrantSeen, newStopSeen⟩ :=
    readmissionReceiptsPresent merge bad
  have clear : s.native.pendingInput = none := by cases bad <;> rfl
  if old : n < 28 then
    have owned : epochSenderPart n = grantAndStopOwner (n - 22) := ite_eq_left old
    rw [owned]
    simpa only [epochSender, epochTag, show n ≤ 28 by omega, show n + 1 ≤ 28 by omega,
      show ¬ n < 22 by omega, old, ite_false, ite_true, show n + 1 - 22 = (n - 22) + 1 by omega,
      grantAndStopEvent] using grantAndStopEdges (policy bad) s firstGrantPayload clear
      oldGrantSeen oldStopSeen firstGrant firstStop (n - 22) (by omega)
  else if new : n < 31 then
    have current : epochSender merge n = settleOne oldRepliesDone (.grant 4) (nextGrantPayload merge) (n - 28) := by
      by_cases boundary : n = 28
      · subst n; rfl
      · simp only [epochSender, show ¬ n ≤ 28 by omega, show n ≤ 31 by omega, ite_false, ite_true]
    have next : epochSender merge (n + 1) =
        settleOne oldRepliesDone (.grant 4) (nextGrantPayload merge) ((n - 28) + 1) := by
      simp only [epochSender, show ¬ n + 1 ≤ 28 by omega, show n + 1 ≤ 31 by omega,
        show n + 1 - 28 = (n - 28) + 1 by omega, ite_false, ite_true]
    have tagged : epochTag n = settleOneTag (.grant 4) (n - 28) := by
      simp only [epochTag, show ¬ n < 22 by omega, old, new, ite_false, ite_true]
    have part : epochSenderPart n = settleOnePart (.grant 4) (n - 28) := by
      simp only [epochSenderPart, old, new, ite_false, ite_true]
    rw [current, next, part, tagged]
    exact settleOneEdge (policy bad) s oldRepliesDone (.grant 4) (nextGrantPayload merge) clear
      (by intro _ h; cases h) newGrantSeen secondGrant rfl rfl rfl (n - 28) (by omega)
  else
    have current : epochSender merge n = settleOne (nextGrantDone merge) (.terminal 5) terminalPayload (n - 31) := by
      by_cases boundary : n = 31
      · subst n; rfl
      · simp only [epochSender, show ¬ n ≤ 28 by omega, show ¬ n ≤ 31 by omega, ite_false]
    have next : epochSender merge (n + 1) =
        settleOne (nextGrantDone merge) (.terminal 5) terminalPayload ((n - 31) + 1) := by
      simp only [epochSender, show ¬ n + 1 ≤ 28 by omega, show ¬ n + 1 ≤ 31 by omega,
        show n + 1 - 31 = (n - 31) + 1 by omega, ite_false]
    have tagged : epochTag n = settleOneTag (.terminal 5) (n - 31) := by
      simp only [epochTag, show ¬ n < 22 by omega, old, new, ite_false]
    have part : epochSenderPart n = settleOnePart (.terminal 5) (n - 31) := by
      simp only [epochSenderPart, old, new, ite_false]
    rw [current, next, part, tagged]
    exact settleOneEdge (policy bad) s (nextGrantDone merge) (.terminal 5) terminalPayload clear
      (by intro _ h; cases h) newStopSeen secondStop rfl rfl rfl (n - 31) (by omega)

#print axioms readmissionSettledSample

private theorem epochServiceReleasedFrame (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (late : 22 ≤ n) :
    epochServiceState merge bad n = readmissionReleased merge bad := by
  unfold epochServiceState
  rw [ite_eq_right (by omega)]
  split <;> first | rfl | omega

private theorem epochFullStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 34) :
    ComposedStep (policy bad) (epochServiceState merge bad n) (epochSender merge n)
      (epochServiceOwner n) (epochServiceEvent bad n) (epochTag n)
      (epochServiceState merge bad (n + 1)) (epochSender merge (n + 1)) := by
  if early : n < 22 then
    have move : ComposedStep (policy bad) (epochServiceState merge bad n) {} (epochServiceOwner n)
        (epochServiceEvent bad n) none (epochServiceState merge bad (n + 1)) {} :=
      (stoppedReadmissionPrefix merge bad).valid n early
    have left : epochSender merge n = {} := by
      simp only [epochSender, show n ≤ 28 by omega, show n - 22 = 0 by omega, ite_true, grantAndStop]
    have right : epochSender merge (n + 1) = {} := by
      simp only [epochSender, show n + 1 ≤ 28 by omega, show n + 1 - 22 = 0 by omega, ite_true, grantAndStop]
    have silent : epochTag n = none := ite_eq_left early
    rw [left, right, silent]
    exact move
  else
    have s := epochServiceReleasedFrame merge bad n (by omega)
    have t := epochServiceReleasedFrame merge bad (n + 1) (by omega)
    have owner : epochServiceOwner n = epochSenderPart n := by
      unfold epochServiceOwner
      rw [ite_eq_right (by omega)]
      split <;> first | rfl | omega
    have event : epochServiceEvent bad n = (epochTag n).elim (.fleet .tick) .sender := by
      unfold epochServiceEvent
      rw [ite_eq_right (by omega)]
      split <;> first | rfl | omega
    rw [s, t, owner, event]
    exact readmissionSettledSample merge bad n (by omega) within

noncomputable def settledReadmissionPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (policy bad) 34 where
  state := epochServiceState merge bad
  sender := epochSender merge
  owner := epochServiceOwner
  event := epochServiceEvent bad
  senderEvent := epochTag
  valid := epochFullStep merge bad

def settledReadmissionScript : Nat → Option Input
  | 17 => some (.agent (.base (.terminal (.submit 5))))
  | 19 => some (.stopFeed secondStopFeed)
  | 23 => some (.senderAccepted (.grant 3))
  | 26 => some (.senderAccepted (.terminal 2))
  | 29 => some (.senderAccepted (.grant 4))
  | 32 => some (.senderAccepted (.terminal 5))
  | n => readmissionPrefixScript n

#print axioms settledReadmissionPrefix

theorem readmissionReleasedAttempts (merge : OpaqueMerge.State) (bad : Bool) (id : SessionId) :
    (world (readmissionReleased merge bad)).daemon.attempts id =
      if id = 4 then some ⟨nextKey, .architect, .ended⟩
      else if id = 3 then some { older with phase := .ended } else none := by
  let incoming := (world (readmissionStopCommitted merge bad)).daemon.attempts
  have selected : incoming id =
      if id = 4 then some ⟨nextKey, .architect, .pending⟩
      else if id = 3 then some { older with phase := .ended } else none := by
    cases bad
    · change (if id = 4 then some (⟨nextKey, .architect, .pending⟩ : Attempt) else
        if id = 3 then some ({ older with phase := .ended } : Attempt) else
          if id = 3 then some older else if id = 3 then some (⟨oldKey, .architect, .pending⟩ : Attempt)
          else none) = _
      by_cases fourth : id = 4 <;> by_cases third : id = 3 <;> simp [fourth, third]
    · change (if id = 3 then some ({ older with phase := .ended } : Attempt) else
        if id = 4 then some (⟨nextKey, .architect, .pending⟩ : Attempt) else
          if id = 3 then some older else if id = 3 then some (⟨oldKey, .architect, .pending⟩ : Attempt)
          else none) = _
      by_cases fourth : id = 4 <;> by_cases third : id = 3 <;> simp [fourth, third] <;> omega
  have feed : (policy bad).stopFromView (readmissionStopBuffered merge bad) secondStopFeed = secondStopFeed := by
    cases bad <;> rfl
  change (NativeTiming.applyStop (readmissionStopCommitted merge bad).fleet
    ((policy bad).stopFromView (readmissionStopBuffered merge bad) secondStopFeed)).fleet.engine.world.daemon.attempts id = _
  rw [feed]
  change (incoming id).map (fun a =>
    if NativeTiming.retires secondStopFeed a then { a with phase := .ended } else a) = _
  rw [selected]
  by_cases fourth : id = 4 <;> by_cases third : id = 3 <;>
    simp [fourth, third, NativeTiming.retires, secondStopFeed, oldKey, nextKey, older]

noncomputable def readmissionTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (policy bad) where
  state := StopContinuation.clockSample (readmissionReleased merge bad)
  sender _ := epochSender merge 34
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    have noWorker {id a} (known : (world (readmissionReleased merge bad)).daemon.attempts id = some a)
        (worker : a.role = .worker) (_ : a.phase = .running) : False := by
      rw [readmissionReleasedAttempts] at known
      split at known
      · cases (congrArg Attempt.role (Option.some.inj known)).trans worker
      · split at known
        · cases (congrArg Attempt.role (Option.some.inj known)).trans worker
        · cases known
    simpa only [Nat.not_lt_zero, ite_false] using StopContinuation.unstampedClockTick (policy bad)
      (readmissionReleased merge bad) n (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
      {} (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl) (fun _ _ => noWorker)
      (epochSender merge 34)

noncomputable def readmissionRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (policy bad) :=
  (settledReadmissionPrefix merge bad).join (readmissionTail merge bad) rfl (by cases bad <;> rfl) rfl

#print axioms readmissionReleasedAttempts
#print axioms readmissionRun

theorem readmissionBoots (merge : OpaqueMerge.State) (bad : Bool) : Boots (readmissionRun merge bad) := by
  cases bad <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  all_goals intro _ impossible; cases impossible

private theorem readmissionFirstStop (merge : OpaqueMerge.State) (bad : Bool) :
    NewStop (readmissionRun merge bad) 9 firstStopReceipt := by
  cases bad <;> exact ⟨rfl, originalRow, priorStopped, rfl, rfl, rfl,
    (by intro h; cases h), rfl, rfl⟩

theorem readmissionTrigger (merge : OpaqueMerge.State) (bad : Bool) :
    AfterStopResume (readmissionRun merge bad) 15 readmissionProbe := by
  refine ⟨rfl, rfl, rfl, by decide, ?_, rfl, ⟨grantedRow, ?_, rfl⟩, 9, 10, by decide, by decide,
    readmissionFirstStop merge bad, ?_, ?_⟩
  all_goals cases bad <;> first | rfl | exact exactGrantWorld merge

theorem readmissionOriginalOutcome (merge : OpaqueMerge.State) :
    ∃ m ≥ 15, Seen (readmissionRun merge false) m (.start readmissionProbe.current readmissionProbe.next) ∧
      (world ((readmissionRun merge false).state m)).daemon.attempts readmissionProbe.older =
        some { readmissionProbe.oldAttempt with phase := .ended } :=
  ⟨16, by decide, rfl, rfl⟩

theorem readmissionFaultOutcome (merge : OpaqueMerge.State) :
    Seen (readmissionRun merge true) 15 (.start readmissionProbe.current readmissionProbe.next) ∧
    (world ((readmissionRun merge true).state 16)).daemon.attempts readmissionProbe.older =
      some readmissionProbe.oldAttempt :=
  ⟨rfl, rfl⟩

theorem earlyStartBreaksEpochSafe (merge : OpaqueMerge.State) : ¬ EpochSafe (readmissionRun merge true) := by
  intro safe
  have begins : Seen (readmissionRun merge true) 15 (.start nextKey 4) := rfl
  have retired := (safe 15 nextKey 4 (Or.inl begins)).2 3 older (by rfl) rfl (by decide)
  cases retired

#print axioms readmissionBoots
#print axioms readmissionTrigger
#print axioms readmissionOriginalOutcome
#print axioms readmissionFaultOutcome
#print axioms earlyStartBreaksEpochSafe

private theorem readmissionStateMatches (merge : OpaqueMerge.State) (n : Nat) (before : n ≤ 15) :
    readmissionState merge false n = readmissionState merge true n := by
  by_cases initial : n ≤ 11
  · have left : readmissionState merge false n = stopResumeState merge n := ite_eq_left initial
    have right : readmissionState merge true n = stopResumeState merge n := ite_eq_left initial
    exact left.trans right.symm
  · have sample : n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 := by omega
    rcases sample with i | i | i | i <;> subst n <;> rfl

private theorem readmissionLabelMatches (n : Nat) (before : n < 15) :
    readmissionEvent false n = readmissionEvent true n := by
  by_cases initial : n < 11
  · have left : readmissionEvent false n = stopResumeEvent n := ite_eq_left initial
    have right : readmissionEvent true n = stopResumeEvent n := ite_eq_left initial
    exact left.trans right.symm
  · have sample : n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 := by omega
    rcases sample with i | i | i | i <;> subst n <;> rfl

theorem readmissionMatching (merge : OpaqueMerge.State) :
    (∀ n ≤ 15, (readmissionRun merge false).state n = (readmissionRun merge true).state n ∧
      (readmissionRun merge false).sender n = (readmissionRun merge true).sender n) ∧
    (∀ n < 15, (readmissionRun merge false).owner n = (readmissionRun merge true).owner n ∧
      (readmissionRun merge false).event n = (readmissionRun merge true).event n ∧
      (readmissionRun merge false).senderEvent n = (readmissionRun merge true).senderEvent n) := by
  have good := (settledReadmissionPrefix merge false).joinBefore (readmissionTail merge false) rfl rfl rfl
  have bad := (settledReadmissionPrefix merge true).joinBefore (readmissionTail merge true) rfl rfl rfl
  constructor
  · intro n before
    obtain ⟨s₁, t₁⟩ := good.1 n (by omega)
    obtain ⟨s₂, t₂⟩ := bad.1 n (by omega)
    have same : epochServiceState merge false n = epochServiceState merge true n := by
      have bound : n ≤ 17 := by omega
      have left : epochServiceState merge false n = readmissionState merge false n := ite_eq_left bound
      have right : epochServiceState merge true n = readmissionState merge true n := ite_eq_left bound
      exact left.trans ((readmissionStateMatches merge n before).trans right.symm)
    exact ⟨s₁.trans (same.trans s₂.symm), t₁.trans t₂.symm⟩
  · intro n before
    obtain ⟨p₁, e₁, t₁⟩ := good.2 n (by omega)
    obtain ⟨p₂, e₂, t₂⟩ := bad.2 n (by omega)
    have same : epochServiceEvent false n = epochServiceEvent true n := by
      have bound : n < 17 := by omega
      have left : epochServiceEvent false n = readmissionEvent false n := ite_eq_left bound
      have right : epochServiceEvent true n = readmissionEvent true n := ite_eq_left bound
      exact left.trans ((readmissionLabelMatches n before).trans right.symm)
    exact ⟨p₁.trans p₂.symm, e₁.trans (same.trans e₂.symm), t₁.trans t₂.symm⟩

#print axioms readmissionMatching

def readmissionInput : InputTrace := FiniteInputs.input settledReadmissionScript {}

private def EpochPoint (bad : Bool) (n : Nat) : Prop :=
  FiniteInputs.WirePoint settledReadmissionScript n (epochServiceOwner n) (epochServiceEvent bad n) (epochTag n)

private theorem resumedVerdictLabel : resumedVerdict.event = .base (.admission (.eligibility 0)) := rfl

local macro "check_epoch_fields" : tactic =>
  `(tactic|
    constructor <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
      FiniteInputs.launchVerdictLabel, resumedVerdictLabel, nativeInputAt, Input.isNativeIntake,
      DispatchCommand, settledReadmissionScript, readmissionPrefixScript, releaseEdge, reserveEdge, grantEdge])

local macro "epoch_sample" name:ident index:num "(" part:term ")" "(" label:term ")" "(" tag:term ")" : command =>
  `(set_option linter.unusedSimpArgs false in
    private theorem $name (bad : Bool) : EpochPoint bad $index := by
      change FiniteInputs.WirePoint settledReadmissionScript $index $part $label $tag
      check_epoch_fields
      all_goals first
      | exact ⟨6, by decide, rfl⟩
      | (intro entry typed listed; cases entry <;> simp_all [Input.isNativeIntake]))

epoch_sample epochWire0 0 (.dispatch) (.fleet (.base (.engine (.engine (.create 0))))) (none)
epoch_sample epochWire1 1 (.dispatch) (.eligibility RuleRunner.grantLaunchVerdict) (none)
epoch_sample epochWire2 2 (.daemon) (.fleet (.base (.admission (.reserve 3)))) (none)
epoch_sample epochWire3 3 (.dispatch) (.fleet (.base (.admission (.reply 3)))) (none)
epoch_sample epochWire4 4 (.daemon) (.fleet (.start oldKey 3)) (none)
epoch_sample epochWire5 5 (.daemon) (.fleet (.send 3)) (none)
epoch_sample epochWire6 6 (.daemon) (.ingress (.ready 3)) (none)
epoch_sample epochWire7 7 (.daemon) (.acceptReady 3) (none)
epoch_sample epochWire8 8 (.agent) (.fleet (.base (.terminal (.submit 2)))) (none)
epoch_sample epochWire9 9 (.dispatch) (.fleet (.base (.terminal (.answer 2)))) (none)
epoch_sample epochWire10 10 (.dispatch) (.fleet (.base (.engine (.engine (.resumed 0))))) (none)
epoch_sample epochWire11 11 (.daemon) (.fleet releaseEdge) (none)
epoch_sample epochWire12 12 (.dispatch) (.eligibility resumedVerdict) (none)
epoch_sample epochWire13 13 (.daemon) (.fleet reserveEdge) (none)
epoch_sample epochWire14 14 (.dispatch) (.fleet grantEdge) (none)

set_option linter.unusedSimpArgs false in
private theorem epochWire15 (bad : Bool) : EpochPoint bad 15 := by
  cases bad
  · change FiniteInputs.WirePoint settledReadmissionScript 15 .daemon (.retireOlder 3) none
    check_epoch_fields
  · change FiniteInputs.WirePoint settledReadmissionScript 15 .daemon (.fleet (.start nextKey 4)) none
    check_epoch_fields

set_option linter.unusedSimpArgs false in
private theorem epochWire16 (bad : Bool) : EpochPoint bad 16 := by
  cases bad
  · change FiniteInputs.WirePoint settledReadmissionScript 16 .daemon (.fleet (.start nextKey 4)) none
    check_epoch_fields
  · change FiniteInputs.WirePoint settledReadmissionScript 16 .daemon (.retireOlder 3) none
    check_epoch_fields

epoch_sample epochWire17 17 (.agent) (.fleet (.base (.terminal (.submit 5)))) (none)
epoch_sample epochWire18 18 (.dispatch) (.fleet (.base (.terminal (.answer 5)))) (none)
epoch_sample epochWire19 19 (.daemon) (.ingress (.stopFeed secondStopFeed)) (none)
epoch_sample epochWire20 20 (.daemon) (.applyStop secondStopFeed) (none)
epoch_sample epochWire21 21 (.daemon) (.fleet (.base (.admission (.release 4)))) (none)
epoch_sample epochWire22 22 (.dispatch) (.sender (.offer (.grant 3))) (some (.offer (.grant 3)))
epoch_sample epochWire23 23 (.daemon) (.sender (.arrive (.grant 3))) (some (.arrive (.grant 3)))
epoch_sample epochWire24 24 (.daemon) (.sender (.receive (.grant 3))) (some (.receive (.grant 3)))
epoch_sample epochWire25 25 (.dispatch) (.sender (.offer (.terminal 2))) (some (.offer (.terminal 2)))
epoch_sample epochWire26 26 (.agent) (.sender (.arrive (.terminal 2))) (some (.arrive (.terminal 2)))
epoch_sample epochWire27 27 (.agent) (.sender (.receive (.terminal 2))) (some (.receive (.terminal 2)))
epoch_sample epochWire28 28 (.dispatch) (.sender (.offer (.grant 4))) (some (.offer (.grant 4)))
epoch_sample epochWire29 29 (.daemon) (.sender (.arrive (.grant 4))) (some (.arrive (.grant 4)))
epoch_sample epochWire30 30 (.daemon) (.sender (.receive (.grant 4))) (some (.receive (.grant 4)))
epoch_sample epochWire31 31 (.dispatch) (.sender (.offer (.terminal 5))) (some (.offer (.terminal 5)))
epoch_sample epochWire32 32 (.agent) (.sender (.arrive (.terminal 5))) (some (.arrive (.terminal 5)))
epoch_sample epochWire33 33 (.agent) (.sender (.receive (.terminal 5))) (some (.receive (.terminal 5)))

private theorem epochWirePrefix (bad : Bool) (n : Nat) (early : n < 34) : EpochPoint bad n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first
  | exact epochWire0 bad | exact epochWire1 bad | exact epochWire2 bad | exact epochWire3 bad
  | exact epochWire4 bad | exact epochWire5 bad | exact epochWire6 bad | exact epochWire7 bad
  | exact epochWire8 bad | exact epochWire9 bad | exact epochWire10 bad | exact epochWire11 bad
  | exact epochWire12 bad | exact epochWire13 bad | exact epochWire14 bad | exact epochWire15 bad
  | exact epochWire16 bad | exact epochWire17 bad | exact epochWire18 bad | exact epochWire19 bad
  | exact epochWire20 bad | exact epochWire21 bad | exact epochWire22 bad | exact epochWire23 bad
  | exact epochWire24 bad | exact epochWire25 bad | exact epochWire26 bad | exact epochWire27 bad
  | exact epochWire28 bad | exact epochWire29 bad | exact epochWire30 bad | exact epochWire31 bad
  | exact epochWire32 bad | exact epochWire33 bad | (exfalso; omega)

private theorem readmissionFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (readmissionRun merge bad) readmissionInput := by
  apply FiniteInputs.wireFits _ _ _ (by cases bad <;> rfl)
  intro n
  by_cases early : n < 34
  · obtain ⟨own, label, tag⟩ :=
      ((settledReadmissionPrefix merge bad).joinBefore (readmissionTail merge bad) rfl (by cases bad <;> rfl) rfl).2 n early
    change (readmissionRun merge bad).owner n = _ at own
    change (readmissionRun merge bad).event n = _ at label
    change (readmissionRun merge bad).senderEvent n = _ at tag
    rw [own, label, tag]
    exact epochWirePrefix bad n early
  · have index : n = 34 + (n - 34) := by omega
    have quietScript : settledReadmissionScript n = none := by
      have sample : n = (n - 34) + 34 := by omega
      rw [sample]
      rfl
    rw [index]
    have point := FiniteInputs.tickPoint settledReadmissionScript (n := 34 + (n - 34)) (index ▸ quietScript)
    simpa [readmissionRun, readmissionTail] using point

#print axioms readmissionFits

private theorem epochReadyIndex {n id : Nat} (listed : settledReadmissionScript n = some (.ready id)) : n = 6 ∧ id = 3 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;> exact ⟨rfl, rfl⟩

private theorem epochStopIndex {n : Nat} {stop : StopReceipt}
    (listed : settledReadmissionScript n = some (.stopFeed stop)) : n = 19 ∧ stop = secondStopFeed := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;> exact ⟨rfl, rfl⟩

private theorem epochReplyIndex {n : Nat} {req : RuleRunner.RequestRef}
    (listed : settledReadmissionScript n = some (.senderAccepted req)) :
    (n = 23 ∧ req = .grant 3) ∨ (n = 26 ∧ req = .terminal 2) ∨
    (n = 29 ∧ req = .grant 4) ∨ (n = 32 ∧ req = .terminal 5) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;>
    first
    | exact Or.inl ⟨rfl, rfl⟩
    | exact Or.inr (Or.inl ⟨rfl, rfl⟩)
    | exact Or.inr (Or.inr (Or.inl ⟨rfl, rfl⟩))
    | exact Or.inr (Or.inr (Or.inr ⟨rfl, rfl⟩))

private theorem readmissionSecondStop (merge : OpaqueMerge.State) (bad : Bool) :
    NewStop (readmissionRun merge bad) 18 secondStopFeed := by
  cases bad <;> refine ⟨rfl, grantedRow, grantedRow.withStop nextKey (.person 0), ?_, rfl, rfl,
    (by intro h; cases h), rfl, rfl⟩ <;> exact exactGrantWorld merge

theorem readmissionCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (readmissionRun merge bad) readmissionInput := by
  have fit := readmissionFits merge bad
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id arrived
    have listed := (fit.2.1 n id).mpr arrived
    change (FiniteInputs.input settledReadmissionScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    obtain ⟨rfl, rfl⟩ := epochReadyIndex listed
    exact ⟨5, by decide, oldKey, by cases bad <;> exact ⟨rfl, rfl, rfl⟩⟩
  · intro n stop arrived
    have listed := (fit.2.2.1 n stop).mpr arrived
    change (FiniteInputs.input settledReadmissionScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    obtain ⟨rfl, rfl⟩ := epochStopIndex listed
    exact ⟨18, by decide, readmissionSecondStop merge bad⟩
  · intro n req listed
    change (FiniteInputs.input settledReadmissionScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    rcases epochReplyIndex listed with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨4, by decide, ?_⟩
      have reply : RuleRunner.DurableReply ((readmissionRun merge bad).state 4) (.grant 3) =
          some firstGrantPayload := by cases bad <;> rfl
      intro absent; cases reply.symm.trans absent
    · refine ⟨10, by decide, ?_⟩
      have reply : RuleRunner.DurableReply ((readmissionRun merge bad).state 10) (.terminal 2) =
          some terminalPayload := by cases bad <;> rfl
      intro absent; cases reply.symm.trans absent
    · refine ⟨15, by decide, ?_⟩
      have reply : RuleRunner.DurableReply ((readmissionRun merge bad).state 15) (.grant 4) =
          some (nextGrantPayload merge) := by cases bad <;> rfl
      intro absent; cases reply.symm.trans absent
    · refine ⟨19, by decide, ?_⟩
      have reply : RuleRunner.DurableReply ((readmissionRun merge bad).state 19) (.terminal 5) =
          some terminalPayload := by cases bad <;> rfl
      intro absent; cases reply.symm.trans absent

#print axioms readmissionCausal

private theorem readmissionReleasedRows (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) :
    (world (readmissionReleased merge bad)).dispatch.issues i =
      if i = 0 then some (grantedRow.withStop nextKey (.person 0)) else none := by
  let w := world (readmissionStopSubmitted merge bad)
  have noParent (j : IssueId) : w.dispatch.parents j = none := by
    cases bad <;> change put (fun _ => none) 0 (none : Option IssueId) j = none
    all_goals simp [put]
  have offRoot (other : i ≠ 0) : w.dispatch.issues i = none := by
    have first : (world (readmissionFork merge)).dispatch.issues i = none := by
      have before : (world (architectRunning merge)).dispatch.issues i = none := by
        change put (put (fun _ => none) 0 _) 0 _ i = none
        simp [put, other]
      have stopped : (world (firstCommittedStop merge)).dispatch.issues i = none := by
        change ((world (architectRunning merge)).stopFamily oldKey originalRow (.person 0)).dispatch.issues i = none
        simp [World.stopFamily, put, oldKey, other, before]
      have resumed : (world (readmitReserved merge)).dispatch.issues i = none := by
        change put (world (firstCommittedStop merge)).dispatch.issues 0 (some resumedRow) i = none
        simpa only [put, ite_eq_right other] using stopped
      change put (world (readmitReserved merge)).dispatch.issues 0 (some grantedRow) i = none
      simpa only [put, ite_eq_right other] using resumed
    cases bad <;> exact first
  change (w.stopFamily nextKey grantedRow (.person 0)).dispatch.issues i = _
  by_cases same : i = 0
  · simp [World.stopFamily, put, nextKey, same]
  · have noDescendant : w.stopDescendant 0 i = false := by simp [World.stopDescendant, noParent]
    simp [World.stopFamily, put, nextKey, same, noDescendant, offRoot same]

theorem readmissionReleasedNoCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId)
    (x : Issue) (route : Admission.Route) :
    ¬ (fleet (readmissionReleased merge bad)).admission.candidate i x route := by
  rintro ⟨⟨found, _, _⟩, eligibility, _⟩
  change (world (readmissionReleased merge bad)).dispatch.issues i = some x at found
  rw [readmissionReleasedRows] at found
  split at found
  · cases Option.some.inj found
    have backlog : (grantedRow.withStop nextKey (.person 0)).row.status = .backlog := rfl
    cases route <;> simp_all [Admission.Issue.route, Issue.active]
  · cases found

theorem readmissionReleaseCarry (merge : OpaqueMerge.State) (bad : Bool) :
    (settledReadmissionPrefix merge bad).ReleaseCarry := by
  intro n early episode active _
  by_cases sender : 22 ≤ n
  · change (fleet (epochServiceState merge bad n)).release = .active episode at active
    rw [epochServiceReleasedFrame merge bad n sender] at active
    cases bad <;> cases active
  · change (fleet (epochServiceState merge bad n)).release = .active episode at active
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | (exfalso; omega) | (cases bad <;> cases active)

#print axioms readmissionReleasedNoCandidate
#print axioms readmissionReleaseCarry

abbrev earlyReadmissionRules (bad : Bool) : Rules := policy bad

noncomputable def readmissionFinalSender (merge : OpaqueMerge.State) : RuleRunner.SenderState :=
  epochSender merge 34

theorem readmissionOfferedCleared (merge : OpaqueMerge.State) (req : RuleRunner.RequestRef) :
    (readmissionFinalSender merge).offered req = none := by
  have cleared := (grantAndStopClear firstGrantPayload req).1
  by_cases terminal : req = .terminal 5 <;> by_cases grant : req = .grant 4 <;>
    simp [readmissionFinalSender, epochSender, settleOne, nextGrantDone, replySettled, replyArrived, replyOffered,
      put, terminal, grant, oldRepliesDone, cleared]

theorem readmissionRecordedSettled (merge : OpaqueMerge.State) (bad : Bool) (req : RuleRunner.RequestRef)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RuleRunner.RequestRecorded (readmissionReleased merge bad) req) :
    (readmissionFinalSender merge).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | parent k => cases bad <;> exact (recorded rfl).elim
  | grant id =>
    by_cases old : id = 3
    · subst id; intro absent; cases absent
    by_cases new : id = 4
    · subst id; intro absent; cases absent
    have noneRecorded : (fleet (readmissionReleased merge bad)).grants id = none := by
      cases bad <;> change (if id = 4 then _ else if id = 3 then _ else none) = none <;> simp [old, new]
    exact (recorded noneRecorded).elim
  | terminal id =>
    by_cases old : id = 2
    · subst id; intro absent; cases absent
    by_cases new : id = 5
    · subst id; intro absent; cases absent
    have noneRecorded : (fleet (readmissionReleased merge bad)).finalRequests id = none := by
      cases bad <;> change (if id = 5 then _ else if id = 2 then _ else none) = none <;> simp [old, new]
    exact (recorded noneRecorded).elim

theorem readmissionGrantAnswered {merge : OpaqueMerge.State} {bad : Bool} {id : Nat} {res : Admission.Reservation}
    (sent : (fleet (readmissionReleased merge bad)).grants id = some res)
    (unanswered : (fleet (readmissionReleased merge bad)).grantReplies id = none) : False := by
  cases bad <;> change (if id = 4 then _ else if id = 3 then _ else none) = some res at sent
  all_goals
    split at sent
    · rename_i same; subst id; cases unanswered
    · split at sent
      · rename_i same; subst id; cases unanswered
      · cases sent

theorem readmissionTerminalAnswered {merge : OpaqueMerge.State} {bad : Bool} {id : Nat} {req : TerminalRequest}
    (sent : (fleet (readmissionReleased merge bad)).finalRequests id = some req)
    (unanswered : (fleet (readmissionReleased merge bad)).finalReplies id = none) : False := by
  cases bad <;> change (if id = 5 then _ else if id = 2 then _ else none) = some req at sent
  all_goals
    split at sent
    · rename_i same; subst id; cases unanswered
    · split at sent
      · rename_i same; subst id; cases unanswered
      · cases sent

theorem readmissionNoChoice (merge : OpaqueMerge.State) (bad : Bool) (key : EscalationKey) (since : Nat) :
    ¬ (readmissionReleased merge bad).native.choice.candidate key since := by
  intro candidate
  have idle : NativeChoice.idleScope (readmissionReleased merge bad).fleet key := by
    cases bad
    all_goals
      change (NativeChoice.State.capture (readmissionStopApplied merge _).native.choice
        (readmissionStopApplied merge _).fleet (readmissionReleased merge _).fleet).candidate key since at candidate
      rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
      · exact idle
      · exact ready.1
  obtain ⟨_, present, _⟩ := idle.2.1
  rw [(readmissionStopsAndReleases merge bad).2.2.2.2.2] at present
  exact List.not_mem_nil present

#print axioms readmissionOfferedCleared
#print axioms readmissionRecordedSettled
#print axioms readmissionGrantAnswered
#print axioms readmissionTerminalAnswered
#print axioms readmissionNoChoice

end Engine.V7.Contracts.Proofs.R12a
