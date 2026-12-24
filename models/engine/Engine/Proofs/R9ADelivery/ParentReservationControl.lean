import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

noncomputable section

private abbrev parentKey : EscalationKey := ⟨0, 0⟩
private abbrev childKey : EscalationKey := ⟨1, 0⟩
private abbrev due : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0, 0⟩
private abbrev debt : NativeDutyDrain.Debt := ⟨parentKey, 0, 1, none⟩
private def parent : Issue := { row := ⟨.in_progress, true, ⟨1, 0⟩⟩ }
private def child : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def reservation : Admission.Reservation := ⟨3, childKey, ⟨1, 0⟩, .needsGrant⟩

private def beforeReserve (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := {
    engine := {
      owed := put (fun _ => none) due (some ⟨0, 1⟩)
      pending := put (fun _ => none) due (some ⟨0, 1⟩)
      capacity := 1
      world := { dispatch := {
        issues := put (put (fun _ => none) 0 (some parent)) 1 (some child)
        parents := put (fun _ => none) 1 (some 0) } } }
    eligibility := put (fun _ => none) 1 (some ⟨child.row.basis, true⟩) } }
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} } }

private def admissionLabel (action : Admission.Action) : TimedFleet.Event := .base (.admission action)

private def afterAdmission (s : RuleRunner.State) (action : Admission.Action) (next : Admission.State) : RuleRunner.State :=
  let t := s.fleet.afterBase (.admission action) (s.fleet.fleet.applyAdmission next)
  {s with fleet := t, native := s.native.captureFleet s.fleet (admissionLabel action) t}

private theorem admissionEdge (s : RuleRunner.State) (action : Admission.Action) (next : Admission.State) (p : Part)
    (move : Admission.Step s.fleet.fleet.admission p action next)
    (allowed : Fleet.allowAdmission action) (gate : s.fleet.fleet.admissionGate action)
    (plain : TimedFleet.regular (.admission action)) (sample : s.fleet.baseGuard (.admission action))
    (gap : s.gap = none) (attachment : s.modeIssue = none)
    (native : Original.permitsNativeFleet s (admissionLabel action) (afterAdmission s action next).fleet)
    (drain : Original.permitsDrainFleet s (admissionLabel action) (afterAdmission s action next).fleet) :
    RuleRunner.Step Original s p (.fleet (admissionLabel action)) (afterAdmission s action next) := by
  exact .fleet s (.native (.base _ _ _ _ (.admission _ _ _ _ move allowed gate) plain sample))
    (by intro i h; rw [attachment] at h; cases h) gap trivial (Or.inl rfl) native drain

private def reserved (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := beforeReserve merge
  let a := s.fleet.fleet.admission
  afterAdmission s (.reserve 3) {a with
    world := {a.world with daemon := {a.world.daemon with slots := [1]}}
    occupied := [reservation]
    requests := put a.requests 3 (some reservation)}

private theorem reserveChild (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (beforeReserve merge) .daemon (.fleet (admissionLabel (.reserve 3))) (reserved merge) := by
  let s := beforeReserve merge
  let t := reserved merge
  have candidate : s.fleet.fleet.admission.candidate 1 child .needsGrant :=
    ⟨⟨rfl, rfl, rfl⟩, rfl, by intro _ impossible; cases impossible⟩
  have priority : ∀ i x route, s.fleet.fleet.admission.candidate i x route →
      s.fleet.fleet.admission.precedesOrTies 1 .needsGrant i route := by
    intro i x route ⟨⟨found, _, allowed⟩, routeOK, _⟩
    have same : i = 1 := by
      by_cases same : i = 1
      · exact same
      · change put (fun _ => none) 1 (some (⟨child.row.basis, true⟩ : Admission.Eligibility)) i = some _ at allowed
        simp [put, same] at allowed
    subst i
    have exact := Option.some.inj found
    subst x
    cases route with
    | needsGrant => exact Admission.State.precedesSelf _ _ _
    | alreadyWorking => rcases routeOK with x | x | x | x <;> cases x
  refine admissionEdge s (.reserve 3) _ .daemon (.reserve _ 1 3 child .needsGrant candidate (Nat.zero_lt_succ _) rfl priority)
    trivial ⟨0, rfl⟩ trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row stored => ⟨row, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    rename_i generation
    change (if decide (3 = id ∧ s.fleet.fleet.grants id = none) &&
        (t.fleet.fleet.grants id).any (fun r => decide (r.key.issue = i)) &&
        ((world s).dispatch.issues i).any (fun row => decide (row.modeEpoch = generation)) then
      ((world s).dispatch.issues i).map (fun row =>
        (⟨id, .admissionGrant generation, NativeDrain.issueMode row, row.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = some effect at queued
    by_cases exactId : id = 3
    · subst id
      by_cases exactIssue : i = 1
      · subst i
        by_cases epoch : generation = 0
        · subst generation
          have exact := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, child, rfl, ⟨(by intro bad; cases bad), rfl, rfl, rfl, rfl⟩⟩
        · change (if decide (0 = generation) then _ else none) = some effect at queued
          simp [Ne.symm epoch] at queued
      · change (if decide (1 = i) && _ then _ else none) = some effect at queued
        simp [Ne.symm exactIssue] at queued
    · simp [Ne.symm exactId] at queued
  · rintro _ ⟨kind, _⟩ committed
    cases kind <;> cases committed

private def blockerAdded : RuleRunner.EligibilityVerdict :=
  ⟨1, ⟨child.row.basis, false⟩, .blockerEdit 0, 1, some .add⟩

private def rejectedEligibility (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reserved merge
  let a := s.fleet.fleet.admission
  let next := afterAdmission s (.eligibility 1) {a with eligibility := put a.eligibility 1 (some blockerAdded.eligibility)}
  {next with native := {next.native with
    blockers := fun i => if i = 1 then [0] else s.native.blockers i
    lastVerdict := put s.native.lastVerdict 1 (some 1)}}

private theorem recheckChild (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reserved merge) .dispatch (.eligibility blockerAdded) (rejectedEligibility merge) := by
  let s := reserved merge
  have authorized : blockerAdded.authorized s := by
    refine ⟨rfl, ?_, child, rfl, rfl, (by decide : 1 ≠ 0), (by intro h; cases h), (by intro h; cases h)⟩
    constructor
    · intro h; cases h
    · intro ready
      obtain ⟨row, present, terminal | ⟨pr, _, recorded, _⟩⟩ := ready 0 (List.mem_cons_self ..)
      all_goals
        change some parent = some row at present
        have same := Option.some.inj present
        subst row
      · cases terminal
      · cases recorded
  refine .eligibility s blockerAdded authorized
    (.native (.base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 1 child false rfl) trivial trivial) trivial trivial))
    rfl (Or.inl ⟨(by intro h; cases h), rfl⟩) (by intro i h; cases h) ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
  · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written

private def parentFenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := rejectedEligibility merge
  let fleet := NativeDrain.reflect s.fleet 0 parent .a2 1
  {s with fleet, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet (.fence 0 .a1)}}

private theorem fenceParent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (rejectedEligibility merge) .dispatch (.drain (.fence 0 .a1)) (parentFenced merge) :=
  .drain _ rfl (.fence _ _ 0 parent .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def refusedChild (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentFenced merge
  let a := s.fleet.fleet.admission
  afterAdmission s (.reply 3) {
    a with
    world := (a.answer reservation).2
    replies := put a.replies 3 (some (a.answer reservation).1) }

private theorem refuseChild (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentFenced merge) .dispatch (.fleet (admissionLabel (.reply 3))) (refusedChild merge) := by
  refine admissionEdge _ _ _ _ (.answer _ _ reservation rfl rfl rfl) trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
  · rintro i ⟨kind, id⟩ written
    cases kind <;> try cases written
    by_cases exact : id = 3
    · subst id; cases written
    · simp [NativeDrain.captureCommit, admissionLabel, Ne.symm exact] at written

private def releasedChild (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := refusedChild merge
  let a := s.fleet.fleet.admission
  afterAdmission s (.release 3) {a with
    world := {a.world with daemon := {a.world.daemon with slots := a.world.daemon.slots.filter (· != 1)}}
    occupied := a.occupied.filter (fun r => r.key.issue != 1)}

private theorem releaseChild (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (refusedChild merge) .daemon (.fleet (admissionLabel (.release 3))) (releasedChild merge) := by
  refine admissionEdge _ _ _ _ (.release _ reservation (List.mem_cons_self ..) (Or.inl ⟨.noCurrentEligibility, rfl⟩))
    trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
  · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written

/-- An overdue parent duty can close at provisional reservation and reopen
at refused release, even though the link, both run keys, and the source
have not changed. The actual parent fence does not snapshot it. -/
theorem refusedChildReservationReopensUntabledParentDuty (merge : OpaqueMerge.State) :
    ∃ initial held checked fenced refused released,
      RuleRunner.Step Original initial .daemon (.fleet (admissionLabel (.reserve 3))) held ∧
      RuleRunner.Step Original held .dispatch (.eligibility blockerAdded) checked ∧
      RuleRunner.Step Original checked .dispatch (.drain (.fence 0 .a1)) fenced ∧
      RuleRunner.Step Original fenced .dispatch (.fleet (admissionLabel (.reply 3))) refused ∧
      RuleRunner.Step Original refused .daemon (.fleet (admissionLabel (.release 3))) released ∧
      DutyOpen initial parentKey (.parent due) ∧ ¬ DutyOpen refused parentKey (.parent due) ∧
      DutyOpen released parentKey (.parent due) ∧
      NativeDutyDrain.source (timed refused) (.parent due) = some debt ∧
      NativeDutyDrain.source (timed released) (.parent due) = some debt ∧
      (world initial).dispatch.parents = (world released).dispatch.parents ∧
      fenced.native.dutyDrain.snapshots (0, 0, .parent due) = none ∧
      IssueDrainPhase released 0 .a2 .a1 := by
  refine ⟨beforeReserve merge, reserved merge, rejectedEligibility merge, parentFenced merge,
    refusedChild merge, releasedChild merge, reserveChild merge, recheckChild merge, fenceParent merge,
    refuseChild merge, releaseChild merge, ?_, ?_, ?_, rfl, rfl, rfl, ?_, rfl⟩
  · exact ⟨rfl, ⟨rfl, parent, child, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h), rfl⟩, ⟨_, rfl⟩, rfl, rfl⟩
  · intro opened
    obtain ⟨_, _, _, _, _, _, _, _, unadmitted, _⟩ := opened.2.1
    exact unadmitted rfl (List.mem_cons_self ..)
  · exact ⟨rfl, ⟨rfl, _, child, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h), rfl⟩, ⟨_, rfl⟩, rfl, rfl⟩
  · change (NativeDutyDrain.eligible (rejectedEligibility merge).fleet 0 (.parent due)).orElse (fun _ => none) = none
    cases eligible : NativeDutyDrain.eligible (rejectedEligibility merge).fleet 0 (.parent due) with
    | none => rfl
    | some saved =>
      have opened := (NativeDutyDrain.eligibleSource eligible).2.2.2
      obtain ⟨_, _, _, _, _, _, _, _, unadmitted, _⟩ := opened.2.1
      exact (unadmitted rfl (List.mem_cons_self ..)).elim

#print axioms refusedChildReservationReopensUntabledParentDuty

end
end Engine.V7.Contracts.Proofs.R9ADelivery
