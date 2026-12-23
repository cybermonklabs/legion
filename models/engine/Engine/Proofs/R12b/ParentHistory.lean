import Engine.Proofs.R12b.ParentFork
import Engine.Proofs.R12b.ReplayHistory

namespace Engine.V7.Proofs.R12b.ParentTrace

open Engine.V6 Contracts TimedFleet ReplayTrace

private def parent : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def child : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def childKey : EscalationKey := ⟨1, 0⟩
private def wait : WaitDeclaration := ⟨7, 3, key, 1, 1⟩
private def stamp : OpaqueModeDrain.Effect := ⟨7, .wait 1, .a2, 0⟩
private def verdict : RuleRunner.EligibilityVerdict :=
  { issue := 1, eligibility := ⟨child.row.basis, true⟩, source := .other, ordinal := 1 }

def duty : ParentDutyKey := ⟨key, childKey, .childOverdue, 0⟩
private def rules (v : ParentCapacityControls.Variant) : Rules := { parent := v }
private def createLabel : TimedFleet.Event := .base (.engine (.engine (.create 1)))
private def declareLabel : TimedFleet.Event := .base (.engine (.engine (.waitDeclared 0)))
private def acceptLabel : TimedFleet.Event := .base (.engine (.engine (.waitAccepted 0)))
private def eligibleLabel : TimedFleet.Event := .base (.engine (.eligibleChild childKey))
private def enqueueLabel : TimedFleet.Event := .base (.engine (.enqueue duty))

private def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def created (merge : OpaqueMerge.State) :=
  let s := configuredArchitect merge
  let dispatch := (world s).dispatch.createIssue 1 (some 0) child.row
  capture s createLabel (withWorld s { (world s) with dispatch })

private def publishedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := created merge
  { s.fleet with fleet := { (fleet s) with eligibility := put (fleet s).eligibility 1 (some verdict.eligibility) } }

private def published (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := created merge
  let t := publishedFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet verdict.event t with
    blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict verdict.issue (some verdict.ordinal) } }

private def declared (merge : OpaqueMerge.State) :=
  let s := published merge
  capture s declareLabel (withWorld s { (world s) with agents := { (world s).agents with
    waitRequests := put (world s).agents.waitRequests 0 (some wait) } })

private def waiting (merge : OpaqueMerge.State) :=
  let s := declared merge
  capture s acceptLabel (withWorld s { (world s) with daemon := { (world s).daemon with
    acceptedWaits := put (world s).daemon.acceptedWaits 0 (some wait)
    clocks := put (world s).daemon.clocks 3 (some 0) } })

private def eligible (merge : OpaqueMerge.State) :=
  let s := waiting merge
  capture s eligibleLabel { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    eligibleSince := put (fleet s).engine.eligibleSince childKey (some 0) } } }

def due (merge : OpaqueMerge.State) :=
  let s := eligible merge
  capture s .tick { s.fleet with now := 1 }

private def queued (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := due merge
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    pending := put (fleet s).engine.pending duty (some ⟨1, 2⟩) } } }

private theorem liftNative (v : ParentCapacityControls.Variant) {s : RuleRunner.State} {p e t}
    (move : TimedFleet.Step s.fleet p e t) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (ordinary : v.keeps e) (notice : (rules v).permitsFleetEvent s e)
    (native : (rules v).permitsNativeFleet s e t) (drain : (rules v).permitsDrainFleet s e t) :
    RuleRunner.Step (rules v) s p (.fleet e) (capture s e t) :=
  .fleet _ (.native move) (by intro i h; rw [unattached] at h; cases h) ungapped notice
    ordinary native drain

private theorem createChild (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (configuredArchitect merge) .dispatch (.fleet createLabel) (created merge) := by
  let s := configuredArchitect merge
  let t := (created merge).fleet
  have create : TimedFleet.Step s.fleet .dispatch createLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 1 (some 0) child.row rfl rfl) rfl)
      trivial trivial) trivial trivial
  apply liftNative v create rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, createLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases new : i = 1
    · subst i
      cases found
    · have unchanged : (NativeDrain.world t).dispatch.issues i = (world s).dispatch.issues i := by
        change put (world s).dispatch.issues 1 (some child) i = _
        simp [put, new]
      exact ⟨x, unchanged.trans found, rfl, rfl⟩
  · rintro i ⟨kind, id⟩ effect wrote; cases kind <;> cases wrote
  · rintro i ⟨kind, id⟩ wrote; cases kind <;> cases wrote

private theorem publishChild (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (created merge) .dispatch (.eligibility verdict) (published merge) := by
  let s := created merge
  let t := publishedFleet merge
  have authorization : verdict.authorized s := ⟨rfl,
    ⟨(fun _ => by intro _ impossible; cases impossible), (fun _ => rfl)⟩, child, rfl, rfl, trivial⟩
  have actual : TimedFleet.Step s.fleet .dispatch verdict.event t :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 1 child true rfl) trivial trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s verdict.event t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect wrote; cases kind <;> cases wrote
    · rintro i ⟨kind, id⟩ wrote; cases kind <;> cases wrote
  exact .eligibility _ _ authorization (.native actual) rfl (Or.inl ⟨(by intro h; cases h), rfl⟩)
    (by intro _ h; cases h) drain

private theorem declareWait (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (published merge) .agent (.fleet declareLabel) (declared merge) := by
  let s := published merge
  let t := (declared merge).fleet
  have actual : TimedFleet.Step s.fleet .agent declareLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.declareWait _ wait ⟨_, rfl, rfl, rfl⟩) rfl)
      trivial trivial) trivial trivial
  apply liftNative v actual rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, declareLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    rename_i deadline
    by_cases hi : i = 0 <;> by_cases hd : id = 7 <;> by_cases ht : deadline = 1
    · subst i; subst id; subst deadline
      have equal : stamp = effect := Option.some.inj captured
      subst effect
      exact ⟨rfl, rfl, parent, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
    all_goals
      change (if (decide (0 = i ∧ (none : Option WaitDeclaration) ≠ put (fun _ => none) 0 (some wait) i) &&
        ((put (fun _ => none) 0 (some wait) i).any
          (fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = deadline))))
        then _ else none) = some effect at captured
      simp [hi, hd, ht, Ne.symm, put, wait, key] at captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

private theorem acceptWait (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (declared merge) .daemon (.fleet acceptLabel) (waiting merge) := by
  let s := declared merge
  let t := (waiting merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon acceptLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.acceptWait _ wait parent 0 rfl rfl rfl
      (by intro h; cases h)) rfl) trivial trivial) trivial trivial
  apply liftNative v actual rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, acceptLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired
    cases kind <;> try cases fired
    rename_i deadline
    by_cases hi : i = 0 <;> by_cases hd : id = 7 <;> by_cases ht : deadline = 1
    · subst i; subst id; subst deadline
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have equal : stamp = effect := Option.some.inj found
      subst effect
      exact ⟨parent, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    all_goals
      change (decide (0 = i ∧ (none : Option WaitDeclaration) ≠ put (fun _ => none) 0 (some wait) i) &&
        ((put (fun _ => none) 0 (some wait) i).any
          (fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = deadline)))) = true at fired
      simp [hi, hd, ht, Ne.symm, put, wait, key] at fired

private theorem markEligible (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (waiting merge) .daemon (.fleet eligibleLabel) (eligible merge) := by
  have actual : TimedFleet.Step (waiting merge).fleet .daemon eligibleLabel (eligible merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.eligibleChild _ childKey 0 child rfl rfl rfl rfl rfl) trivial trivial)
      trivial trivial
  apply liftNative v actual rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, eligibleLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

private theorem waitUntilDue (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (eligible merge) .daemon (.fleet .tick) (due merge) := by
  apply liftNative v (.tick (eligible merge).fleet) rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

/-- A configured running architect keeps the sole slot, obtains a real
accepted wait on its own child, and carries the child's eligible age to
the admission deadline. No request or duty is seeded. -/
theorem configuredOneSlotParentWait (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Path (rules v) (configuredArchitect merge) (due merge) ∧
      (fleet (due merge)).engine.capacity = 1 ∧ (fleet (due merge)).occupied.length = 1 ∧
      (world (due merge)).daemon.acceptedWaits 0 = some wait ∧ wait.child = duty.child.issue ∧
      NativeTiming.parentDue {} (due merge).fleet duty ∧ (fleet (due merge)).engine.owed duty = none := by
  have unheld : duty.child.issue ∉ (world (due merge)).daemon.slots := by
    change 1 ∉ [0]
    decide
  have dueNow : NativeTiming.parentDue {} (due merge).fleet duty :=
    ⟨⟨rfl, parent, child, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => unheld⟩,
      ⟨⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      Or.inl rfl, 0, rfl, Nat.le_refl 1⟩
  refine ⟨?_, rfl, rfl, rfl, rfl, dueNow, rfl⟩
  exact .next (.next (.next (.next (.next (.next .initial (createChild merge v)) (publishChild merge v))
    (declareWait merge v)) (acceptWait merge v)) (markEligible merge v)) (waitUntilDue merge v)

/-- Exact native fork from the authored one-slot wait rather than from an
initialized overdue child record. -/
theorem configuredOneSlotParentFork (merge : OpaqueMerge.State) :
    ∃ good bad,
      RuleRunner.Step Original (due merge) .daemon (.fleet enqueueLabel) good ∧
      RuleRunner.Step (rules .dropsOverdueChildDuty) (due merge) .daemon (.fleet enqueueLabel) bad ∧
      (fleet good).engine.pending duty ≠ none ∧ (fleet bad).engine.pending duty = none := by
  have dueNow := (configuredOneSlotParentWait merge .original).2.2.2.2.2.1
  obtain ⟨_, _, _, _, _, _, _, _, unheld⟩ := dueNow.1
  have actual : TimedFleet.Step (due merge).fleet .daemon enqueueLabel (queued merge) :=
    .base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ duty 0 1 1 2 rfl dueNow.1 rfl
      (unheld rfl) (Nat.le_refl 1) (Or.inl rfl) rfl) trivial trivial) trivial trivial
  have envelope : NativeTiming.parentEnvelope (due merge).fleet (queued merge) duty {} := by
    intro entry _ found
    have equal : (⟨1, 2⟩ : ParentDuty) = entry := Option.some.inj found
    subst entry
    exact ⟨dueNow, rfl, rfl⟩
  have drain : Original.permitsDrainFleet (due merge) enqueueLabel (queued merge) := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired
  exact nativeParentEnqueueFork duty rfl rfl rfl rfl {} rfl rfl actual envelope drain

#print axioms configuredOneSlotParentWait
#print axioms configuredOneSlotParentFork

end Engine.V7.Proofs.R12b.ParentTrace
