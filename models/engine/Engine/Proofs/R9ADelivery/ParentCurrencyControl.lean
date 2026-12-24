import Engine.Proofs.R9ADelivery.DivergentWait

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

noncomputable section

private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
private def overdue : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0⟩
private def parentRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def childRow : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def otherRow : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }

private def parentCurrencySeed (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := { engine := {
    owed := put (fun _ => none) overdue (some ⟨0, 1⟩)
    world := { dispatch := {
      issues := put (put (put (fun _ => none) 0 (some parentRow)) 1 (some childRow)) 2 (some otherRow)
      parents := put (fun _ => none) 1 (some 0) } } } } }
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} } }

private abbrev reparentLabel : TimedFleet.Event := .base (.engine (.engine (.reparented 1)))

private def reparentChild (s : RuleRunner.State) (destination : Nat) (child : Issue) : RuleRunner.State :=
  let w := world s
  let newWorld := { w with dispatch := { w.dispatch with
    parents := put w.dispatch.parents 1 (some destination)
    issues := put w.dispatch.issues 1 (some { child with row := child.row.edit child.row.status false }) } }
  let f := s.fleet.afterBase (.engine (.engine (.reparented 1))) {s.fleet.fleet with
    engine := {s.fleet.fleet.engine with world := newWorld} }
  {s with fleet := f, native := s.native.captureFleet s.fleet reparentLabel f}

private theorem reparentChildEdge (s : RuleRunner.State) (destination : Nat) (child nextParent : Issue)
    (found : (world s).dispatch.issues 1 = some child)
    (parent : (world s).dispatch.issues destination = some nextParent) (distinct : 1 ≠ destination)
    (configured : s.native.limits = some {}) (quiet : s.native.pendingInput = none)
    (gap : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.fleet reparentLabel) (reparentChild s destination child) := by
  refine .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
    (.reparent _ 1 destination child nextParent child.custody.person found parent distinct rfl) rfl) trivial trivial)
    trivial trivial)) (RuleRunner.State.keepsModeAtOfKeepsMode ?_) gap trivial (Or.inl rfl) ?_ ?_
  · intro i bound
    rw [unattached] at bound
    cases bound
  · simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet]
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨?_, ?_, ?_⟩
    · intro i x present
      by_cases same : i = 1
      · subst i
        have equal := Option.some.inj (present.symm.trans found)
        subst x
        exact ⟨_, rfl, rfl, rfl⟩
      · exact ⟨x, by
          change put (world s).dispatch.issues 1 _ i = some x
          simp only [put, same, ite_false]
          exact present, rfl, rfl⟩
    · rintro _ ⟨kind, id⟩ effect capture
      cases kind <;> cases capture
    · rintro _ ⟨kind, id⟩ capture
      cases kind <;> cases capture

private def awayParent (merge : OpaqueMerge.State) := reparentChild (parentCurrencySeed merge) 2 childRow

private def staleAtFence (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := awayParent merge
  let fleet := NativeDrain.reflect s.fleet 0 parentRow .a2 1
  {s with fleet, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet (.fence 0 .a1)}}

private def restoredParent (merge : OpaqueMerge.State) :=
  reparentChild (staleAtFence merge) 0 { childRow with row := childRow.row.edit .todo false }

private theorem fenceStaleParentEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (awayParent merge) .dispatch (.drain (.fence 0 .a1)) (staleAtFence merge) :=
  .drain _ rfl (.fence _ _ 0 parentRow .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private theorem parentNotCurrentAway (merge : OpaqueMerge.State) :
    ¬ overdue.current (world (awayParent merge)) := by
  intro current
  have link := current.1
  change (some 2 : Option Nat) = some 0 at link
  cases link

private theorem parentNotCaptured (merge : OpaqueMerge.State) :
    (staleAtFence merge).native.dutyDrain.snapshots (0, 0, .parent overdue) = none := by
  change (NativeDutyDrain.eligible (awayParent merge).fleet 0 (.parent overdue)).orElse (fun _ => none) = none
  cases h : NativeDutyDrain.eligible (awayParent merge).fleet 0 (.parent overdue) with
  | none => rfl
  | some debt => exact (parentNotCurrentAway merge (NativeDutyDrain.eligibleSource h).2.2.2.2.1).elim

/-- The real configured reparent, fence, and return edges can reopen a
persisted parent source that was ineligible at the fence. This is a
finite control of the backward-openness premise, not a fair-run claim. -/
theorem nativeFenceCanMissReactivatedParentDuty (merge : OpaqueMerge.State) :
    ∃ before away fenced restored,
      DutyOpen before parentKey (.parent overdue) ∧
      RuleRunner.Step Original before .dispatch (.fleet reparentLabel) away ∧
      ¬ DutyOpen away parentKey (.parent overdue) ∧
      NativeDutyDrain.source (timed away) (.parent overdue) = some ⟨parentKey, 0, 1, none⟩ ∧
      RuleRunner.Step Original away .dispatch (.drain (.fence 0 .a1)) fenced ∧
      fenced.native.dutyDrain.snapshots (0, 0, .parent overdue) = none ∧
      RuleRunner.Step Original fenced .dispatch (.fleet reparentLabel) restored ∧
      IssueDrainPhase restored 0 .a2 .a1 ∧ DutyOpen restored parentKey (.parent overdue) ∧
      NativeDutyDrain.source (timed restored) (.parent overdue) = some ⟨parentKey, 0, 1, none⟩ ∧
      restored.native.dutyDrain.snapshots (0, 0, .parent overdue) = none := by
  refine ⟨parentCurrencySeed merge, awayParent merge, staleAtFence merge, restoredParent merge,
    ?_, reparentChildEdge _ 2 childRow otherRow rfl rfl (by decide) rfl rfl rfl rfl,
    fun opened => parentNotCurrentAway merge opened.2.1, rfl, fenceStaleParentEdge merge, parentNotCaptured merge,
    reparentChildEdge _ 0 _ {parentRow with modeEpoch := 1} rfl rfl (by decide) rfl rfl rfl rfl, rfl,
    ?_, rfl, parentNotCaptured merge⟩
  · exact ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h)⟩, ⟨_, rfl⟩, rfl, rfl⟩
  · exact ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h)⟩, ⟨_, rfl⟩, rfl, rfl⟩

#print axioms nativeFenceCanMissReactivatedParentDuty

private theorem seedFenceHasNoEligibleDuty (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) :
    NativeDutyDrain.eligible (awayParent merge).fleet 0 duty = none := by
  cases duty with
  | work _ => rfl
  | refusal _ => rfl
  | parent parent =>
    by_cases same : parent = overdue
    · subst parent
      cases found : NativeDutyDrain.eligible (awayParent merge).fleet 0 (.parent overdue) with
      | none => rfl
      | some debt => exact (parentNotCurrentAway merge (NativeDutyDrain.eligibleSource found).2.2.2.2.1).elim
    · cases found : NativeDutyDrain.eligible (awayParent merge).fleet 0 (.parent parent) with
      | none => rfl
      | some debt =>
        have source := (NativeDutyDrain.eligibleSource found).1
        change (put (fun _ => none) overdue (some (⟨0, 1⟩ : ParentDuty)) parent).map _ = some debt at source
        simp [put, same] at source

private theorem parentSeedCoverage (merge : OpaqueMerge.State) (generation : Nat) :
    (restoredParent merge).native.drain.coveredAtSwitch (restoredParent merge).fleet 0 generation := by
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld
  · rintro ⟨kind, id⟩ effect found
    cases kind <;> cases found
  · rintro id ⟨res, held, _⟩
    change res ∈ ([] : List Admission.Reservation) at held
    cases held
  · intro worker held
    change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
    cases held

private theorem parentSeedTypedCoverage (merge : OpaqueMerge.State) :
    (restoredParent merge).native.dutyDrain.covered (restoredParent merge).fleet 0 .a2 0 := by
  constructor
  · intro duty entry found
    change (NativeDutyDrain.eligible (awayParent merge).fleet 0 duty).orElse (fun _ => none) = some entry at found
    rw [seedFenceHasNoEligibleDuty merge duty] at found
    cases found
  · intro duty record found
    cases found

private def installParentSeed (merge : OpaqueMerge.State) (aborted : Bool) : RuleRunner.State :=
  let s := restoredParent merge
  let epoch := if aborted then 2 else 1
  let mode := if aborted then OpaqueModeDrain.Mode.a2 else .a1
  let e : NativeDrain.Event := if aborted then .abortSwitch 0 1 else .finishSwitch 0 1 .a1
  let f := NativeDrain.reflect s.fleet 0 {parentRow with modeEpoch := 1} mode epoch
  {s with fleet := f, native := {s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 mode epoch).setControl 0 {phase := .active mode, epoch}
    dutyDrain := Original.afterNativeDutyDrain s 0 f e}}

private theorem finishParentSeed (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (restoredParent merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (installParentSeed merge false) :=
  .drain _ rfl (.finishSwitch _ _ 0 {parentRow with modeEpoch := 1} .a2 .a1 1
    rfl (by intro bad; cases bad) rfl rfl rfl (parentSeedCoverage merge 1))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro bad; cases bad))) (Or.inr (Or.inr (parentSeedTypedCoverage merge)))

private theorem abortParentSeed (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (restoredParent merge) .dispatch (.drain (.abortSwitch 0 1)) (installParentSeed merge true) :=
  .drain _ rfl (.abortSwitch _ _ 0 {parentRow with modeEpoch := 1} .a2 .a1 1
    rfl (by intro bad; cases bad) rfl rfl rfl (parentSeedCoverage merge 2))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro bad; cases bad))) (Or.inr (Or.inr (parentSeedTypedCoverage merge)))

/-- Both real covered conclusions retain the original late-open parent
source. This finite fork finds no lost source on the native branch. -/
theorem bothParentConclusionsKeepUntabledReopenedSource (merge : OpaqueMerge.State) :
    ∃ before legacy native,
      DutyOpen before parentKey (.parent overdue) ∧ before.native.dutyDrain.snapshots (0, 0, .parent overdue) = none ∧
      RuleRunner.Step Original before .dispatch (.drain (.finishSwitch 0 1 .a1)) legacy ∧
      RuleRunner.Step Original before .dispatch (.drain (.abortSwitch 0 1)) native ∧
      (legacy.native.drain.ledger legacy.fleet 0).phase = .active .a1 ∧
      (native.native.drain.ledger native.fleet 0).phase = .active .a2 ∧
      NativeDutyDrain.eligible legacy.fleet 0 (.parent overdue) = some ⟨parentKey, 0, 1, none⟩ ∧
      NativeDutyDrain.eligible native.fleet 0 (.parent overdue) = some ⟨parentKey, 0, 1, none⟩ := by
  have restored : DutyOpen (restoredParent merge) parentKey (.parent overdue) :=
    ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h)⟩, ⟨_, rfl⟩, rfl, rfl⟩
  refine ⟨restoredParent merge, installParentSeed merge false, installParentSeed merge true, restored,
    parentNotCaptured merge, finishParentSeed merge, abortParentSeed merge, rfl, rfl, ?_, ?_⟩
  all_goals
    apply NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩
    exact ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h)⟩, ⟨_, rfl⟩, rfl, rfl⟩

#print axioms bothParentConclusionsKeepUntabledReopenedSource

private def followFleet (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  {s with fleet := f, native := s.native.captureFleet s.fleet e f}

private def parentBase (s : RuleRunner.State) (e : Fleet.Action) (engine : Engine.V7.State) : RuleRunner.State :=
  followFleet s (.base e) (s.fleet.afterBase e {s.fleet.fleet with engine})

private theorem parentFleetMove {s : RuleRunner.State} {p : Part} {e : TimedFleet.Event} {f : TimedFleet.State}
    (move : TimedFleet.Step s.fleet p e f) (gap : s.gap = none) (attachment : s.modeIssue = none)
    (native : Original.permitsNativeFleet s e f) (drain : Original.permitsDrainFleet s e f) :
    RuleRunner.Step Original s p (.fleet e) (followFleet s e f) :=
  .fleet s (.native move) (by intro i bound; rw [attachment] at bound; cases bound)
    gap (by cases e <;> first | trivial | exact Or.inl rfl) (Or.inl rfl) native drain

private def currentRoot (merge : OpaqueMerge.State) := lateReverseTapeState merge 18

private theorem bootToCurrentRoot (merge : OpaqueMerge.State) (n : Nat) (bound : n ≤ 18) :
    RuleRunner.Path Original (lateReverseTapeState merge 0) (lateReverseTapeState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih =>
    exact (ih (by omega)).next (lateReverseTapeEdge merge n (by omega)).1

private def createTodo (s : RuleRunner.State) (issue : Nat) (parent : Option Nat) : RuleRunner.State :=
  let e : Fleet.Action := .engine (.engine (.create issue))
  let w := world s
  let d := w.dispatch.createIssue issue parent childRow.row
  parentBase s e {s.fleet.fleet.engine with world := {w with dispatch := d}}

private theorem createTodoStep (s : RuleRunner.State) (issue : Nat) (parent : Option Nat)
    (absent : (world s).dispatch.issues issue = none) (configured : s.native.limits = some {})
    (quiet : s.native.pendingInput = none) (gap : s.gap = none) (attachment : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.fleet (.base (.engine (.engine (.create issue)))))
      (createTodo s issue parent) := by
  refine parentFleetMove (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
    (.create _ issue parent childRow.row absent rfl) rfl) trivial trivial) trivial trivial) gap attachment ?_ ?_
  · simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet]
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨?_, ?_, ?_⟩
    · intro i row found
      by_cases same : i = issue
      · subst i
        change (world s).dispatch.issues issue = some row at found
        rw [absent] at found
        cases found
      · refine ⟨row, ?_, rfl, rfl⟩
        change put (world s).dispatch.issues issue (some childRow) i = some row
        simp only [put, same, ite_false]
        exact found
    · rintro _ ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro _ ⟨kind, id⟩ captured
      cases kind <;> cases captured

private def withChild (merge : OpaqueMerge.State) := createTodo (currentRoot merge) 1 (some 0)
private def withDest (merge : OpaqueMerge.State) := createTodo (withChild merge) 2 none

private def childEligible (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := withDest merge
  parentBase s (.engine (.eligibleChild childKey)) {s.fleet.fleet.engine with
    eligibleSince := put s.fleet.fleet.engine.eligibleSince childKey (some s.fleet.now)}

private theorem childEligibleEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (withDest merge) .daemon (.fleet (.base (.engine (.eligibleChild childKey)))) (childEligible merge) := by
  refine parentFleetMove (.base _ _ _ _ (.engine _ _ _ _
    (.eligibleChild _ childKey _ childRow rfl rfl rfl rfl rfl) trivial trivial) trivial trivial) rfl rfl ?_ ?_
  · exact ⟨trivial, trivial⟩
  · refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ _ captured; cases kind <;> cases captured
    · rintro _ ⟨kind, id⟩ captured; cases kind <;> cases captured

private def childDue (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := childEligible merge
  followFleet s .tick {s.fleet with now := s.fleet.now + 1}

private theorem childDueEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childEligible merge) .daemon (.fleet .tick) (childDue merge) := by
  refine parentFleetMove (.tick _) rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, id⟩ _ captured; cases kind <;> cases captured
  · rintro _ ⟨kind, id⟩ captured; cases kind <;> cases captured

private def parentNotice : ParentDuty := ⟨1, 2⟩

private theorem parentCurrentWhileDue (merge : OpaqueMerge.State) :
    overdue.current (world (childDue merge)) :=
  ⟨rfl, _, childRow, rfl, rfl, rfl, rfl, Or.inl rfl, by intro _ h; cases h with | tail _ impossible => cases impossible⟩

private def parentQueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := childDue merge
  parentBase s (.engine (.enqueue overdue)) {s.fleet.fleet.engine with
    pending := put s.fleet.fleet.engine.pending overdue (some parentNotice)}

private theorem parentQueuedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childDue merge) .daemon (.fleet (.base (.engine (.enqueue overdue)))) (parentQueued merge) := by
  have current := parentCurrentWhileDue merge
  have unadmitted : 1 ∉ (world (childDue merge)).daemon.slots := by
    change 1 ∉ ([0] : List IssueId)
    decide
  refine parentFleetMove (.base _ _ _ _ (.engine _ _ _ _
    (.overdueChild _ overdue 0 1 1 2 rfl current rfl unadmitted (by decide) (Or.inl rfl) rfl)
    trivial trivial) trivial trivial) rfl rfl ?_ ?_
  · refine ⟨trivial, ?_⟩
    intro entry _ stored
    have same : entry = parentNotice := Option.some.inj stored.symm
    subst entry
    exact ⟨⟨current, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, Or.inl rfl, 0, rfl,
      (by change 1 ≤ 1; decide)⟩, rfl, rfl⟩
  · refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ _ captured; cases kind <;> cases captured
    · rintro _ ⟨kind, id⟩ captured; cases kind <;> cases captured

private def parentRecorded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentQueued merge
  parentBase s (.engine (.commit overdue)) {s.fleet.fleet.engine with
    owed := put s.fleet.fleet.engine.owed overdue (some parentNotice)}

private theorem parentRecordedEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentQueued merge) .dispatch (.fleet (.base (.engine (.commit overdue)))) (parentRecorded merge) := by
  refine parentFleetMove (.base _ _ _ _ (.engine _ _ _ _
    (.commitDuty _ overdue parentNotice rfl (parentCurrentWhileDue merge) rfl rfl) trivial trivial) trivial trivial)
    rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, id⟩ _ captured; cases kind <;> cases captured
  · rintro _ ⟨kind, id⟩ captured; cases kind <;> cases captured

private theorem parentRecordedPath (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (lateReverseTapeState merge 0) (parentRecorded merge) := by
  have child := (bootToCurrentRoot merge 18 (Nat.le_refl _)).next
    (createTodoStep _ 1 (some 0) rfl rfl rfl rfl rfl)
  have dest := child.next (createTodoStep _ 2 none rfl rfl rfl rfl rfl)
  exact (((dest.next (childEligibleEdge merge)).next (childDueEdge merge)).next
    (parentQueuedEdge merge)).next (parentRecordedEdge merge)

private def bootedParentRow : Issue :=
  {parentRow with closeBasis := {issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds)}}

private def bootedAway (merge : OpaqueMerge.State) := reparentChild (parentRecorded merge) 2 childRow

private def bootedFence (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := bootedAway merge
  let fleet := NativeDrain.reflect s.fleet 0 bootedParentRow .a2 1
  {s with fleet, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet (.fence 0 .a1)}}

private def bootedReopen (merge : OpaqueMerge.State) :=
  reparentChild (bootedFence merge) 0 {childRow with row := childRow.row.edit .todo false}

private def rootAsk : PersonAsk := ⟨parentKey, 4, .workDecision 4⟩

private def bootedFirstExecutableParent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := bootedReopen merge
  let fleet := NativeDuties.recordAnswer s.fleet 5 8 rootAsk
  {s with fleet, native := {s.native with
    duties := s.native.duties.markSource (.answer 5) parentKey 8
    choice := s.native.captureChoice s.fleet fleet}}

private theorem bootedAwayEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentRecorded merge) .dispatch (.fleet reparentLabel) (bootedAway merge) :=
  reparentChildEdge _ 2 childRow otherRow rfl rfl (by decide) rfl rfl rfl rfl

private theorem bootedParentFenceEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (bootedAway merge) .dispatch (.drain (.fence 0 .a1)) (bootedFence merge) :=
  .drain _ rfl (.fence _ _ 0 bootedParentRow .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private theorem bootedReopenEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (bootedFence merge) .dispatch (.fleet reparentLabel) (bootedReopen merge) :=
  reparentChildEdge _ 0 _ {bootedParentRow with modeEpoch := 1} rfl rfl (by decide) rfl rfl rfl rfl

private theorem bootedParentAnswerEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (bootedReopen merge) .dispatch (.duties (.answer 5 8)) (bootedFirstExecutableParent merge) :=
  .duties _ trivial (.answer _ _ _ 5 8 rootAsk rfl rfl ⟨rfl, rfl⟩) (by intro i h; cases h)

private theorem noBootedParentSnapshot (merge : OpaqueMerge.State) :
    (bootedFence merge).native.dutyDrain.snapshots (0, 0, .parent overdue) = none := by
  change (NativeDutyDrain.eligible (bootedAway merge).fleet 0 (.parent overdue)).orElse (fun _ => none) = none
  cases found : NativeDutyDrain.eligible (bootedAway merge).fleet 0 (.parent overdue) with
  | none => rfl
  | some debt =>
    have link := (NativeDutyDrain.eligibleSource found).2.2.2.2.1.1
    change (some 2 : Option Nat) = some 0 at link
    cases link

/-- Reparenting restores this exact stored parent duty inside a native
drain reached from boot. The real person answer then makes it executable
for the running architect; no typed snapshot was created for it. -/
theorem bootedNativeDrainReopensExactParentDuty (merge : OpaqueMerge.State) :
    ∃ away fenced restored enabled,
      RuleRunner.Path Original (lateReverseTapeState merge 0) away ∧
      ¬ DutyOpen away parentKey (.parent overdue) ∧
      NativeDutyDrain.source (timed away) (.parent overdue) = some ⟨parentKey, 1, 2, none⟩ ∧
      RuleRunner.Step Original away .dispatch (.drain (.fence 0 .a1)) fenced ∧
      fenced.native.dutyDrain.snapshots (0, 0, .parent overdue) = none ∧
      RuleRunner.Step Original fenced .dispatch (.fleet reparentLabel) restored ∧
      DutyOpen restored parentKey (.parent overdue) ∧ ¬ DutyExecutable restored parentKey (.parent overdue) ∧
      RuleRunner.Step Original restored .dispatch (.duties (.answer 5 8)) enabled ∧
      IssueDrainPhase enabled 0 .a2 .a1 ∧
      DutyExecutable enabled parentKey (.parent overdue) ∧ (world enabled).currentArchitect parentKey 3 ∧
      NativeDutyDrain.source (timed enabled) (.parent overdue) = some ⟨parentKey, 1, 2, none⟩ ∧
      enabled.native.dutyDrain.snapshots (0, 0, .parent overdue) = none := by
  have stillWait : (world (bootedReopen merge)).openPersonWait parentKey := ⟨5, rootAsk, rfl, rfl, rfl, rfl⟩
  have reopened : DutyOpen (bootedReopen merge) parentKey (.parent overdue) :=
    ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h with | tail _ impossible => cases impossible)⟩,
      ⟨parentNotice, rfl⟩, rfl, rfl⟩
  refine ⟨bootedAway merge, bootedFence merge, bootedReopen merge, bootedFirstExecutableParent merge,
    (parentRecordedPath merge).next (bootedAwayEdge merge), ?_, rfl, bootedParentFenceEdge merge,
    noBootedParentSnapshot merge, bootedReopenEdge merge, reopened, fun exec => exec.2.2.2.1 stillWait,
    bootedParentAnswerEdge merge, rfl, ?_, ⟨rfl, rfl⟩, rfl, noBootedParentSnapshot merge⟩
  · intro existing
    have link := existing.2.1.1
    change (some 2 : Option Nat) = some 0 at link
    cases link
  · refine ⟨reopened, ⟨_, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨askId, _, accepted, _, _, unanswered⟩
    have same : 5 = askId := Option.some.inj accepted
    subst askId
    cases unanswered

#print axioms bootedNativeDrainReopensExactParentDuty

/-- This existing parent duty is written by an actual enrollment and
commit after the real boot and accepted-person-wait prefix. -/
theorem parentSourceBeforeReentryReachesFromBoot (merge : OpaqueMerge.State) :
    ∃ s, RuleRunner.Path Original (lateReverseTapeState merge 0) s ∧
      (world s).currentArchitect parentKey 3 ∧ (world s).openPersonWait parentKey ∧
      DutyOpen s parentKey (.parent overdue) ∧
      NativeDutyDrain.source (timed s) (.parent overdue) = some ⟨parentKey, 1, 2, none⟩ := by
  refine ⟨parentRecorded merge, ?_, ⟨rfl, rfl⟩, ⟨5, ⟨parentKey, 4, .workDecision 4⟩, rfl, rfl, rfl, rfl⟩,
    ⟨rfl, parentCurrentWhileDue merge, ⟨parentNotice, rfl⟩, rfl, rfl⟩, rfl⟩
  exact (((((bootToCurrentRoot merge 18 (Nat.le_refl _)).next
    (createTodoStep _ 1 (some 0) rfl rfl rfl rfl rfl)).next
    (createTodoStep _ 2 none rfl rfl rfl rfl rfl)).next (childEligibleEdge merge)).next
    (childDueEdge merge)).next (parentQueuedEdge merge) |>.next (parentRecordedEdge merge)

#print axioms parentSourceBeforeReentryReachesFromBoot

end
end Engine.V7.Contracts.Proofs.R9ADelivery
