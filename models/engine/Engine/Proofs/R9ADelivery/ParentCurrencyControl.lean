import Engine.Proofs.R9ADelivery.LegacyOwnerControl
import Engine.Proofs.R9.DrainConclusionFrame
import Engine.Proofs.R9.TerminalMarkerAge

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
    rw [NativeDutyDrain.State.frozenCut rfl] at found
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
    apply NativeDutyDrain.eligibleOfSource (debt := ⟨parentKey, 0, 1, none⟩) rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩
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

def parentRecorded (merge : OpaqueMerge.State) : RuleRunner.State :=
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

private inductive ParentSetupEvent : TimedFleet.Event → Prop
  | create i : ParentSetupEvent (.base (.engine (.engine (.create i))))
  | mark key : ParentSetupEvent (.base (.engine (.eligibleChild key)))
  | tick : ParentSetupEvent .tick
  | enqueue key : ParentSetupEvent (.base (.engine (.enqueue key)))
  | commit key : ParentSetupEvent (.base (.engine (.commit key)))
  | move : ParentSetupEvent reparentLabel

private theorem parentSetupKeepsDrain (s : RuleRunner.State) (f : TimedFleet.State)
    {event : TimedFleet.Event} (setup : ParentSetupEvent event) :
    (s.native.captureFleet s.fleet event f).drain = s.native.drain := by
  change (if s.native.limits.isSome then s.native.drain.afterFleet s.fleet event f else s.native.drain) = s.native.drain
  split
  · apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, id⟩
    cases setup <;> cases kind <;> exact ⟨rfl, rfl⟩
  · rfl

theorem parentRecordedOrdinaryRows (merge : OpaqueMerge.State) :
    (parentRecorded merge).native.drain.rows 0 = (lateReverseTapeState merge 19).native.drain.rows 0 := by
  let rows (d : NativeDrain.State) := d.rows 0
  calc
    _ = rows (parentQueued merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ (.commit overdue))
    _ = rows (childDue merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ (.enqueue overdue))
    _ = rows (childEligible merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ .tick)
    _ = rows (withDest merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ (.mark childKey))
    _ = rows (withChild merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ (.create 2))
    _ = rows (currentRoot merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ (.create 1))
    _ = _ := rfl

#print axioms parentRecordedOrdinaryRows

private theorem bootedParentOldRows (merge : OpaqueMerge.State) :
    (bootedFirstExecutableParent merge).native.drain.rows 0 = (lateReverseTapeState merge 19).native.drain.rows 0 := by
  let rows (d : NativeDrain.State) := d.rows 0
  calc
    _ = rows (bootedReopen merge).native.drain := rfl
    _ = rows (bootedFence merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ .move)
    _ = rows (bootedAway merge).native.drain := rfl
    _ = rows (parentRecorded merge).native.drain := congrArg rows (parentSetupKeepsDrain _ _ .move)
    _ = _ := parentRecordedOrdinaryRows merge

def completeParentOldEffect (s : RuleRunner.State) (address : NativeDrain.Addr) : RuleRunner.State :=
  {s with native := {s.native with drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose address .completed)}}

theorem completeParentOldEffectEdge (s : RuleRunner.State) (address : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (gap : s.gap = none) (unattached : s.modeIssue = none)
    (draining : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openRow : NativeDrain.Open s.native.drain 0 address effect)
    (receipt : (s.native.drain.rows 0).receipts address = some 0)
    (epoch : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect 0 := by intro kind; cases kind) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 address)) (completeParentOldEffect s address) := by
  have step := NativeDrain.Step.complete s.native.drain s.fleet 0 address effect 0 draining openRow receipt epoch settled
  have keeps : s.keepsMode s.fleet := by intro i bound; rw [unattached] at bound; cases bound
  simpa only [completeParentOldEffect, gap, Option.map_none, RuleRunner.Rules.afterNativeDutyDrain] using
    (RuleRunner.Step.drain (rules := Original) s rfl step keeps (Or.inr (Or.inl rfl)) trivial)

private def parentEffects1 (merge : OpaqueMerge.State) := completeParentOldEffect
  (bootedFirstExecutableParent merge) (.admissionGrant 0, 3)
private def parentEffects2 (merge : OpaqueMerge.State) := completeParentOldEffect (parentEffects1 merge) (.start, 3)
private def parentEffects3 (merge : OpaqueMerge.State) := completeParentOldEffect (parentEffects2 merge) (.executionGrant, 3)
private def parentEffects4 (merge : OpaqueMerge.State) := completeParentOldEffect (parentEffects3 merge) (.personAsk, 5)
private def parentEffectsDone (merge : OpaqueMerge.State) := completeParentOldEffect (parentEffects4 merge) (.personAsk, 6)

private theorem bootedParentCompletionEdges (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (bootedFirstExecutableParent merge) .dispatch (.drain (.complete 0 (.admissionGrant 0, 3)))
      (parentEffects1 merge) ∧
    RuleRunner.Step Original (parentEffects1 merge) .dispatch (.drain (.complete 0 (.start, 3)))
      (parentEffects2 merge) ∧
    RuleRunner.Step Original (parentEffects2 merge) .dispatch (.drain (.complete 0 (.executionGrant, 3)))
      (parentEffects3 merge) ∧
    RuleRunner.Step Original (parentEffects3 merge) .dispatch (.drain (.complete 0 (.personAsk, 5)))
      (parentEffects4 merge) ∧
    RuleRunner.Step Original (parentEffects4 merge) .dispatch (.drain (.complete 0 (.personAsk, 6)))
      (parentEffectsDone merge) ∧
    ((parentEffectsDone merge).native.drain.ledger (parentEffectsDone merge).fleet 0).covered := by
  let s := bootedFirstExecutableParent merge
  let a := parentEffects1 merge
  let b := parentEffects2 merge
  let c := parentEffects3 merge
  let d := parentEffects4 merge
  have frameS : s.native.drain.rows 0 = (lateReverseTapeState merge 19).native.drain.rows 0 := bootedParentOldRows merge
  have frameA : a.native.drain.rows 0 = (lateReverseTapeState merge 20).native.drain.rows 0 :=
    congrArg (fun x => x.dispose (.admissionGrant 0, 3) .completed) frameS
  have frameB : b.native.drain.rows 0 = (lateReverseTapeState merge 21).native.drain.rows 0 :=
    congrArg (fun x => x.dispose (.start, 3) .completed) frameA
  have frameC : c.native.drain.rows 0 = (lateReverseTapeState merge 22).native.drain.rows 0 :=
    congrArg (fun x => x.dispose (.executionGrant, 3) .completed) frameB
  have frameD : d.native.drain.rows 0 = (lateReverseTapeState merge 23).native.drain.rows 0 :=
    congrArg (fun x => x.dispose (.personAsk, 5) .completed) frameC
  have frameEnd : (parentEffectsDone merge).native.drain.rows 0 = (lateReverseTapeState merge 24).native.drain.rows 0 :=
    congrArg (fun x => x.dispose (.personAsk, 6) .completed) frameD
  have e1 := completeParentOldEffectEdge s (.admissionGrant 0, 3) ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl
    ⟨(by intro bad; cases bad), .a2, .a1, rfl⟩
    ⟨(by rw [frameS] <;> rfl), rfl, (by rw [frameS] <;> rfl), (by intro bad; cases bad)⟩
    (by rw [frameS] <;> rfl) (Nat.zero_lt_succ 0)
  have e2 := completeParentOldEffectEdge a (.start, 3) ⟨3, .start, .a2, 0⟩ rfl rfl
    ⟨(by intro bad; cases bad), .a2, .a1, rfl⟩
    ⟨(by rw [frameA] <;> rfl), rfl, (by rw [frameA] <;> rfl), (by intro bad; cases bad)⟩
    (by rw [frameA] <;> rfl) (Nat.zero_lt_succ 0)
    (by intro _; exact ⟨rfl, _, _, .running, rfl, rfl, rfl, rfl, by decide, rfl⟩)
  have e3 := completeParentOldEffectEdge b (.executionGrant, 3) ⟨3, .executionGrant, .a2, 0⟩ rfl rfl
    ⟨(by intro bad; cases bad), .a2, .a1, rfl⟩
    ⟨(by rw [frameB] <;> rfl), rfl, (by rw [frameB] <;> rfl), (by intro bad; cases bad)⟩
    (by rw [frameB] <;> rfl) (Nat.zero_lt_succ 0)
  have e4 := completeParentOldEffectEdge c (.personAsk, 5) ⟨5, .personAsk, .a2, 0⟩ rfl rfl
    ⟨(by intro bad; cases bad), .a2, .a1, rfl⟩
    ⟨(by rw [frameC] <;> rfl), rfl, (by rw [frameC] <;> rfl), (by intro bad; cases bad)⟩
    (by rw [frameC] <;> rfl) (Nat.zero_lt_succ 0)
  have e5 := completeParentOldEffectEdge d (.personAsk, 6) ⟨6, .personAsk, .a2, 0⟩ rfl rfl
    ⟨(by intro bad; cases bad), .a2, .a1, rfl⟩
    ⟨(by rw [frameD] <;> rfl), rfl, (by rw [frameD] <;> rfl), (by intro bad; cases bad)⟩
    (by rw [frameD] <;> rfl) (Nat.zero_lt_succ 0)
  refine ⟨e1, e2, e3, e4, e5, ?_⟩
  intro address effect effectAt
  change ((parentEffectsDone merge).native.drain.rows 0).effects address = some effect at effectAt
  rw [frameEnd] at effectAt
  obtain ⟨q, saved⟩ := lateReverseTapeOrdinaryCovered merge address effect effectAt
  refine ⟨q, ?_⟩
  change ((parentEffectsDone merge).native.drain.rows 0).dispositions address = some q
  rw [frameEnd]
  exact saved

private theorem completeBootedParentOrdinaryEffects (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (bootedFirstExecutableParent merge) (parentEffectsDone merge) ∧
    ((parentEffectsDone merge).native.drain.ledger (parentEffectsDone merge).fleet 0).covered := by
  obtain ⟨e1, e2, e3, e4, e5, covered⟩ := bootedParentCompletionEdges merge
  exact ⟨.next (.next (.next (.next (.next .initial e1) e2) e3) e4) e5, covered⟩

private abbrev workDebt : NativeDutyDrain.Debt := ⟨parentKey, 0, 1, none⟩
private def proposeParentPrefixWork (s : RuleRunner.State) (id : Nat) : RuleRunner.State :=
  {s with native := {s.native with dutyDrain := s.native.dutyDrain.record 0 0 (.work id) ⟨workDebt, .carry⟩}}

private def parentFirstCarry (merge : OpaqueMerge.State) := proposeParentPrefixWork (parentEffectsDone merge) 4
private def parentBothCarries (merge : OpaqueMerge.State) := proposeParentPrefixWork (parentFirstCarry merge) 7

private theorem knownOldWorkEligible (merge : OpaqueMerge.State) (id : Nat) (which : id = 4 ∨ id = 7) :
    NativeDutyDrain.eligible (bootedAway merge).fleet 0 (.work id) = some workDebt := by
  rcases which with rfl | rfl <;>
    exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩

private theorem bootedWorkSnapshots (merge : OpaqueMerge.State) (id : Nat) (which : id = 4 ∨ id = 7) :
    (parentEffectsDone merge).native.dutyDrain.snapshots (0, 0, .work id) = some workDebt := by
  change (NativeDutyDrain.eligible (bootedAway merge).fleet 0 (.work id)).orElse (fun _ => none) = some workDebt
  rw [knownOldWorkEligible merge id which]
  rfl

private theorem carryParentPrefixWorkEdge (s : RuleRunner.State) (id : Nat)
    (config : s.native.limits.isSome)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = 1)
    (phase : IssueDrainPhase s 0 .a2 .a1)
    (unwritten : s.native.dutyDrain.dispositions (0, 0, .work id) = none)
    (unproposed : s.native.dutyDrain.proposals (0, 0, .work id) = none)
    (frozen : s.native.dutyDrain.snapshots (0, 0, .work id) = some workDebt)
    (strict : s.native.dutyDrain.growingCuts (0, 0) = none)
    (eligible : NativeDutyDrain.eligible s.fleet 0 (.work id) = some workDebt) :
    RuleRunner.Step Original s .dispatch (.dutyDrain 0 0 (.work id) ⟨workDebt, .carry⟩) (proposeParentPrefixWork s id) :=
  .dutyDrain _ _ _ _ _ ⟨config, live, epoch, unwritten, .a1, phase, Or.inl ⟨unproposed,
    .carry _ _ ((NativeDutyDrain.State.frozenCut strict).trans frozen) eligible ⟨rfl, rfl, rfl, fun _ h => h⟩⟩⟩

private theorem parentPrefixWorkStillEligible (merge : OpaqueMerge.State) (id : Nat) (which : id = 4 ∨ id = 7) :
    NativeDutyDrain.eligible (parentEffectsDone merge).fleet 0 (.work id) = some workDebt := by
  rcases which with rfl | rfl <;>
    exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩

private theorem parentCarryFour (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentEffectsDone merge) .dispatch (.dutyDrain 0 0 (.work 4) ⟨workDebt, .carry⟩)
      (parentFirstCarry merge) :=
  carryParentPrefixWorkEdge _ 4 rfl (by intro bad; cases bad) rfl rfl rfl rfl
    (bootedWorkSnapshots merge 4 (Or.inl rfl)) rfl (parentPrefixWorkStillEligible merge 4 (Or.inl rfl))

private theorem parentCarrySeven (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentFirstCarry merge) .dispatch (.dutyDrain 0 0 (.work 7) ⟨workDebt, .carry⟩)
      (parentBothCarries merge) := by
  have frozen : (parentFirstCarry merge).native.dutyDrain.snapshots (0, 0, .work 7) = some workDebt := by
    simpa only [parentFirstCarry, proposeParentPrefixWork, NativeDutyDrain.State.record] using
      bootedWorkSnapshots merge 7 (Or.inr rfl)
  have eligible : NativeDutyDrain.eligible (parentFirstCarry merge).fleet 0 (.work 7) = some workDebt := by
    simpa only [parentFirstCarry, proposeParentPrefixWork] using parentPrefixWorkStillEligible merge 7 (Or.inr rfl)
  exact carryParentPrefixWorkEdge _ 7 rfl (by intro bad; cases bad) rfl rfl rfl rfl frozen rfl eligible

private theorem parentPrefixCarryEdges (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentEffectsDone merge) .dispatch (.dutyDrain 0 0 (.work 4) ⟨workDebt, .carry⟩)
      (parentFirstCarry merge) ∧
    RuleRunner.Step Original (parentFirstCarry merge) .dispatch (.dutyDrain 0 0 (.work 7) ⟨workDebt, .carry⟩)
      (parentBothCarries merge) :=
  ⟨parentCarryFour merge, parentCarrySeven merge⟩

private theorem parentPrefixTypedCoverage (merge : OpaqueMerge.State) :
    (parentBothCarries merge).native.dutyDrain.covered (parentBothCarries merge).fleet 0 .a2 0 := by
  let s := parentBothCarries merge
  have supported (duty : NativeDuties.Duty) :
      (∃ debt, s.native.dutyDrain.cut s.fleet 0 .a2 0 duty = some debt) ∨
      (∃ record, s.native.dutyDrain.proposals (0, 0, duty) = some record) →
        duty = .work 4 ∨ duty = .work 7 := by
    rintro (⟨debt, found⟩ | ⟨record, found⟩)
    · rw [NativeDutyDrain.State.frozenCut rfl] at found
      change (NativeDutyDrain.eligible (bootedAway merge).fleet 0 duty).orElse (fun _ => none) = some debt at found
      cases eligible : NativeDutyDrain.eligible (bootedAway merge).fleet 0 duty with
      | none => rw [eligible] at found; cases found
      | some saved =>
        have source := (NativeDutyDrain.eligibleSource eligible).1
        cases duty with
        | refusal id => cases source
        | parent parent =>
          by_cases same : parent = overdue
          · subst parent
            have link := (NativeDutyDrain.eligibleSource eligible).2.2.2.2.1.1
            change (some 2 : Option Nat) = some 0 at link
            cases link
          · change (put (fun _ => none) overdue (some parentNotice) parent).map _ = some saved at source
            simp [put, same] at source
        | work id =>
          by_cases four : id = 4
          · exact Or.inl (congrArg NativeDuties.Duty.work four)
          by_cases seven : id = 7
          · exact Or.inr (congrArg NativeDuties.Duty.work seven)
          change (put (put (fun _ => none) 4 (some _)) 7 (some _) id).map _ = some saved at source
          simp [put, four, seven] at source
    · change put (put (fun _ => none) (0, 0, NativeDuties.Duty.work 4) (some _))
        (0, 0, NativeDuties.Duty.work 7) (some _) (0, 0, duty) = some record at found
      by_cases four : duty = .work 4
      · exact Or.inl four
      by_cases seven : duty = .work 7
      · exact Or.inr seven
      simp [put, four, seven] at found
  have resolves (id : Nat) (which : id = 4 ∨ id = 7) :
      (s.native.dutyDrain.resolve s.fleet 0 0 (.work id)).isSome := by
    have resolve : s.native.dutyDrain.resolve s.fleet 0 0 (.work id) = some ⟨workDebt, .carry⟩ := by
      rcases which with rfl | rfl <;>
        apply NativeDutyDrain.State.resolveCarry rfl rfl (by intro h; exact h rfl) _
      all_goals try (exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨_, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩)
      all_goals
        rintro (⟨row, found, stale⟩ | impossible)
        · have known : ({bootedParentRow with modeEpoch := 1} : Issue) = row := Option.some.inj found
          subst row
          rcases stale with key | closed | ⟨_, stopped, _⟩
          · exact key rfl
          · cases closed
          · cases stopped
        · exact impossible
    rw [resolve]
    rfl
  have both (duty : NativeDuties.Duty) (which : duty = .work 4 ∨ duty = .work 7) :
      (s.native.dutyDrain.resolve s.fleet 0 0 duty).isSome := by
    rcases which with rfl | rfl
    · exact resolves 4 (Or.inl rfl)
    · exact resolves 7 (Or.inr rfl)
  exact ⟨fun duty debt found => both duty (supported duty (Or.inl ⟨debt, found⟩)),
    fun duty record found => both duty (supported duty (Or.inr ⟨record, found⟩))⟩

private theorem parentNoCommittedWorker (merge : OpaqueMerge.State) :
    (parentBothCarries merge).native.drain.workerCovered (parentBothCarries merge).fleet 0 := by
  intro worker held
  change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
  cases held

private theorem proposalKeepsOrdinaryLedger (s : RuleRunner.State) (id : Nat) :
    (proposeParentPrefixWork s id).native.drain.ledger (proposeParentPrefixWork s id).fleet 0 =
      s.native.drain.ledger s.fleet 0 := rfl

private theorem bootedParentOrdinaryCoverage (merge : OpaqueMerge.State) (generation : Nat) :
    (parentBothCarries merge).native.drain.coveredAtSwitch (parentBothCarries merge).fleet 0 generation := by
  apply NativeDrain.State.coveredAtSwitchOfNoneHeld
  · rw [show parentBothCarries merge = proposeParentPrefixWork (parentFirstCarry merge) 7 from rfl,
      proposalKeepsOrdinaryLedger, show parentFirstCarry merge = proposeParentPrefixWork (parentEffectsDone merge) 4 from rfl,
      proposalKeepsOrdinaryLedger]
    exact (completeBootedParentOrdinaryEffects merge).2
  · rintro id ⟨res, held, exactId, _, _, _, pending, _⟩
    have same := List.mem_singleton.mp held
    subst res
    change 3 = id at exactId
    subst id
    cases pending
  · exact parentNoCommittedWorker merge

private def concludeBootedParent (merge : OpaqueMerge.State) (aborted : Bool) : RuleRunner.State :=
  let s := parentBothCarries merge
  let epoch := if aborted then 2 else 1
  let mode := if aborted then OpaqueModeDrain.Mode.a2 else .a1
  let event : NativeDrain.Event := if aborted then .abortSwitch 0 1 else .finishSwitch 0 1 .a1
  let fleet := NativeDrain.reflect s.fleet 0 {bootedParentRow with modeEpoch := 1} mode epoch
  {s with fleet, native := {s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 mode epoch).setControl 0 {phase := .active mode, epoch}
    dutyDrain := Original.afterNativeDutyDrain s 0 fleet event}}

private theorem bootedFinishParent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentBothCarries merge) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (concludeBootedParent merge false) :=
  .drain _ rfl (.finishSwitch _ _ 0 {bootedParentRow with modeEpoch := 1} .a2 .a1 1
    rfl (by intro bad; cases bad) rfl rfl rfl (bootedParentOrdinaryCoverage merge 1))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro bad; cases bad))) (Or.inr (Or.inr (parentPrefixTypedCoverage merge)))

private theorem bootedAbortParent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentBothCarries merge) .dispatch (.drain (.abortSwitch 0 1))
      (concludeBootedParent merge true) :=
  .drain _ rfl (.abortSwitch _ _ 0 {bootedParentRow with modeEpoch := 1} .a2 .a1 1
    rfl (by intro bad; cases bad) rfl rfl rfl (bootedParentOrdinaryCoverage merge 2))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro bad; cases bad))) (Or.inr (Or.inr (parentPrefixTypedCoverage merge)))

/-- The two covered conclusions of the actual boot prefix preserve the
same reopened parent source. There is no old snapshot to install. -/
theorem bootedParentReentryHasBothCoveredConclusions (merge : OpaqueMerge.State) :
    ∃ before legacy native,
      RuleRunner.Path Original (lateReverseTapeState merge 0) before ∧
      (world before).currentArchitect parentKey 3 ∧
      before.native.dutyDrain.snapshots (0, 0, .parent overdue) = none ∧
      RuleRunner.Step Original before .dispatch (.drain (.finishSwitch 0 1 .a1)) legacy ∧
      RuleRunner.Step Original before .dispatch (.drain (.abortSwitch 0 1)) native ∧
      DutyOpen legacy parentKey (.parent overdue) ∧ DutyOpen native parentKey (.parent overdue) ∧
      NativeDutyDrain.source (timed legacy) (.parent overdue) = some ⟨parentKey, 1, 2, none⟩ ∧
      NativeDutyDrain.source (timed native) (.parent overdue) = some ⟨parentKey, 1, 2, none⟩ := by
  have priorPath := ((((parentRecordedPath merge).next (bootedAwayEdge merge)).next (bootedParentFenceEdge merge)).next
    (bootedReopenEdge merge)).next (bootedParentAnswerEdge merge)
  obtain ⟨ordinary, _⟩ := completeBootedParentOrdinaryEffects merge
  obtain ⟨first, second⟩ := parentPrefixCarryEdges merge
  have append {s u v : RuleRunner.State} (front : RuleRunner.Path Original s u)
      (back : RuleRunner.Path Original u v) : RuleRunner.Path Original s v := by
    induction back with
    | initial => exact front
    | next _ edge ih => exact ih.next edge
  refine ⟨parentBothCarries merge, concludeBootedParent merge false, concludeBootedParent merge true,
    ((append priorPath ordinary).next first).next second, ⟨rfl, rfl⟩, noBootedParentSnapshot merge,
    bootedFinishParent merge, bootedAbortParent merge, ?_, ?_, rfl, rfl⟩
  all_goals exact ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl,
    (by intro _ h; cases h with | tail _ impossible => cases impossible)⟩, ⟨_, rfl⟩, rfl, rfl⟩

#print axioms bootedParentReentryHasBothCoveredConclusions

private def oldParentAttempt : Attempt := ⟨parentKey, .architect, .running⟩
private def newParentAttempt : Attempt := ⟨parentKey, .architect, .pending⟩
private def newParentTicket : StartClock := ⟨parentKey, .architect, 2⟩
private def nativeParentRow : Issue := {bootedParentRow with modeEpoch := 2}

private def retiredParentArchitect (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := concludeBootedParent merge true
  {s with fleet := NativeTiming.retireOlder s.fleet 3 oldParentAttempt}

private theorem retireParentArchitect (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (concludeBootedParent merge true) .daemon (.retireOlder 3) (retiredParentArchitect merge) :=
  .retireOlder _ 3 oldParentAttempt nativeParentRow rfl rfl
    (Or.inr ⟨rfl, rfl, ⟨nativeParentRow, rfl, rfl, rfl, rfl, rfl⟩, _, 0, rfl, rfl, rfl, rfl, Nat.zero_lt_succ 1⟩)
    (by intro h; cases h)

private def parentReaderPending (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := retiredParentArchitect merge
  let w := world s
  followFleet s (.start parentKey 4) {s.fleet with
    starts := put s.fleet.starts 4 (some newParentTicket)
    fleet := {s.fleet.fleet with engine := {s.fleet.fleet.engine with world := {w with daemon := {w.daemon with
      attempts := put w.daemon.attempts 4 (some newParentAttempt)}}}}}

private theorem parentReaderStarts (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (retiredParentArchitect merge) .daemon (.fleet (.start parentKey 4)) (parentReaderPending merge) := by
  let s := retiredParentArchitect merge
  let f := (parentReaderPending merge).fleet
  have admitted : s.fleet.fleet.hasAdmittedSlot parentKey :=
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have vacant : ¬ LiveOrReplacing (world s) parentKey := by
    rintro ⟨id, attempt, found, _, _, running | pending⟩
    all_goals
      by_cases eq : id = 3
      · subst id
        change some (⟨parentKey, .architect, .ended⟩ : Attempt) = some attempt at found
        have same := Option.some.inj found
        subst attempt
        first | cases running | cases pending
      · change put (put (put (fun _ => none) 3 (some (⟨parentKey, .architect, .pending⟩ : Attempt)))
          3 (some oldParentAttempt)) 3 (some ⟨parentKey, .architect, .ended⟩) id = some attempt at found
        simp [put, eq] at found
  have noWait : ¬ (world s).openPersonWait parentKey := by
    rintro ⟨askId, _, registered, _, _, unans⟩
    have same : 5 = askId := Option.some.inj registered
    subst askId
    cases unans
  have actual : TimedFleet.Step s.fleet .daemon (.start parentKey 4) f :=
    .start _ _ _ _ (.engine _ _ _ _
      (.retryArchitect _ parentKey 4 nativeParentRow 1 rfl rfl (Or.inl rfl) (List.mem_cons_self ..)
        rfl noWait (Nat.zero_le 1)) trivial ⟨⟨0, rfl⟩, admitted⟩) (Nat.zero_le 1) vacant rfl rfl
  refine parentFleetMove actual rfl rfl ?_ ?_
  · exact ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero _ _ _ rfl,
      Or.inl ⟨nativeParentRow, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ worker => by cases worker⟩
  · refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro issue ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (4 = id ∧ parentKey.issue = issue ∧ s.fleet.starts id = none) &&
        (f.starts id).any (fun ticket => decide (ticket.key = parentKey)) then
        (NativeDrain.world s.fleet |>.dispatch.issues issue).map
          (fun row => ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩) else none) = some effect at queued
      by_cases exactId : id = 4
      · subst id
        by_cases exactIssue : issue = 0
        · subst issue
          have same : (⟨4, .start, .a2, 2⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, nativeParentRow, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
        · simp [parentKey, Ne.symm exactIssue] at queued
      · simp [Ne.symm exactId] at queued
    · rintro _ ⟨kind, _⟩ consumed
      cases kind <;> cases consumed

private def parentReaderSent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentReaderPending merge
  let w := world s
  followFleet s (.send 4) {
    s.fleet with
    sent := put s.fleet.sent 4 (some ())
    fleet := {s.fleet.fleet with engine := {s.fleet.fleet.engine with world := {w with daemon := {w.daemon with
      runtimeOutbox := put w.daemon.runtimeOutbox 4 (some parentKey)}}}}}

private theorem parentReaderSends (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentReaderPending merge) .daemon (.fleet (.send 4)) (parentReaderSent merge) := by
  let s := parentReaderPending merge
  let f := (parentReaderSent merge).fleet
  have raw : TimedFleet.Step s.fleet .daemon (.send 4) f :=
    .send _ _ newParentTicket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 4 newParentAttempt nativeParentRow rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  refine parentFleetMove raw rfl rfl ?_ ?_
  · refine ⟨trivial, trivial, fun attempt found => ?_⟩
    have same : newParentAttempt = attempt := Option.some.inj found
    subst attempt
    exact ⟨Or.inl ⟨nativeParentRow, rfl, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero _ _ _ rfl⟩
  · refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro issue ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      by_cases exactId : id = 4
      · subst id
        by_cases exactIssue : issue = 0
        · subst issue
          have same : (⟨4, .executionGrant, .a2, 2⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, nativeParentRow, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
        · change (if 4 = 4 then
            match (world s).daemon.attempts 4, (s.native.drain.rows issue).effects (.start, 4) with
            | some row, some intent =>
              if row.key.issue = issue ∧ f.sent 4 = some () then some {intent with kind := .executionGrant} else none
            | _, _ => none
            else none) = some effect at queued
          cases slot : (s.native.drain.rows issue).effects (.start, 4) <;>
            simp [slot, show (world s).daemon.attempts 4 = some newParentAttempt from rfl,
              newParentAttempt, parentKey, Ne.symm exactIssue] at queued
      · simp [NativeDrain.captureQueue, exactId] at queued
    · rintro issue ⟨kind, id⟩ receipt
      cases kind <;> try cases receipt
      by_cases exactId : id = 4
      · subst id
        have exactIssue : issue = 0 := by
          change decide (0 = issue ∧ some parentKey = some parentKey) = true at receipt
          exact (of_decide_eq_true receipt).1.symm
        subst issue
        refine ⟨?_, fun impossible => by cases impossible⟩
        intro effect found
        have same : (⟨4, .start, .a2, 2⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
        subst effect
        exact ⟨nativeParentRow, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
      · simp [NativeDrain.captureCommit, Ne.symm exactId] at receipt

private def parentReaderBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentReaderSent merge
  {s with native := s.native.ingest s.fleet.now (.ready 4)}

private def parentReaderLive (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentReaderBuffered merge
  let w := world s
  let next := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 4 (some { newParentAttempt with phase := .running })
    architectAuthority := put w.daemon.architectAuthority parentKey (some 4) } }
  let f := NativeTiming.acceptReady s.fleet 4 newParentTicket next
  {s with fleet := f, native := {s.native.captureFleet s.fleet (.connected 4) f with pendingInput := none}}

private theorem parentReaderAccepts (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentReaderBuffered merge) .daemon (.acceptReady 4) (parentReaderLive merge) := by
  let s := parentReaderBuffered merge
  let f := (parentReaderLive merge).fleet
  have native : Original.permitsDrainFleet s (.connected 4) f := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro issue ⟨kind, id⟩ written
      cases kind <;> try cases written
      by_cases exactId : id = 4
      · subst id
        have exactIssue : issue = 0 := by
          have flag := (Bool.and_eq_true_iff.mp written).1
          change decide (0 = issue) = true at flag
          exact (of_decide_eq_true flag).symm
        subst issue
        refine ⟨?_, fun impossible => by cases impossible⟩
        intro effect found
        have same : (⟨4, .executionGrant, .a2, 2⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
        subst effect
        exact ⟨nativeParentRow, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
      · simp [NativeDrain.captureCommit, Ne.symm exactId] at written
  exact .acceptReady s 4 newParentTicket _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨nativeParentRow, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (by change 1 < 2; decide)
    (.receiveRunning _ 4 newParentAttempt nativeParentRow rfl rfl rfl rfl rfl) (by intro i h; cases h) native

/-- After the real abort to A2, a fresh stamped architect can receive the
reopened parent duty, directly from its unchanged original source. -/
theorem bootedParentA2ContinuationDeliversReopenedDuty (merge : OpaqueMerge.State) :
    ∃ installed live read,
      RuleRunner.Path Original (lateReverseTapeState merge 0) installed ∧
      (installed.native.drain.ledger installed.fleet 0).phase = .active .a2 ∧
      RuleRunner.Path Original installed live ∧ live.nativeActiveReader parentKey 4 ∧
      RuleRunner.Step Original live .daemon (.dutyInput (.parent overdue) 4) read ∧
      (timed live).deliveries (overdue, 4) = none ∧ (timed read).deliveries (overdue, 4) = some () ∧
      NativeDutyDrain.source (timed read) (.parent overdue) = some ⟨parentKey, 1, 2, none⟩ := by
  let live := parentReaderLive merge
  have active : live.nativeActiveReader parentKey 4 :=
    ⟨⟨nativeParentRow, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  have read := RuleRunner.Step.dutyInput (rules := Original) live
    (.deliver (.delivery _ _ _ (.parent overdue) 4 parentKey
      ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h with | tail _ impossible => cases impossible)⟩,
        ⟨parentNotice, rfl⟩, rfl, rfl⟩
      ⟨nativeParentRow, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, rfl⟩))
    (by intro i h; cases h) (live.intakeOfReader (.parent overdue) 4 parentKey (Or.inl active))
  have ingress : RuleRunner.Step Original (parentReaderSent merge) .daemon (.ingress (.ready 4)) (parentReaderBuffered merge) :=
    .ingress _ _ rfl
  have priorPath := ((((parentRecordedPath merge).next (bootedAwayEdge merge)).next (bootedParentFenceEdge merge)).next
    (bootedReopenEdge merge)).next (bootedParentAnswerEdge merge)
  obtain ⟨ordinary, _⟩ := completeBootedParentOrdinaryEffects merge
  obtain ⟨first, second⟩ := parentPrefixCarryEdges merge
  have append {s u v : RuleRunner.State} (front : RuleRunner.Path Original s u)
      (back : RuleRunner.Path Original u v) : RuleRunner.Path Original s v := by
    induction back with
    | initial => exact front
    | next _ edge ih => exact ih.next edge
  exact ⟨concludeBootedParent merge true, live, _, (((append priorPath ordinary).next first).next second).next
    (bootedAbortParent merge), rfl,
    .next (.next (.next (.next (.next .initial (retireParentArchitect merge)) (parentReaderStarts merge))
      (parentReaderSends merge)) ingress) (parentReaderAccepts merge), active, read, rfl, rfl, rfl⟩

#print axioms bootedParentA2ContinuationDeliversReopenedDuty

private def parentReopeningState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 18 then lateReverseTapeState merge n else
  match n with
  | 19 => withChild merge
  | 20 => withDest merge
  | 21 => childEligible merge
  | 22 => childDue merge
  | 23 => parentQueued merge
  | 24 => parentRecorded merge
  | 25 => bootedAway merge
  | 26 => bootedFence merge
  | 27 => bootedReopen merge
  | 28 => bootedFirstExecutableParent merge
  | 29 => parentEffects1 merge
  | 30 => parentEffects2 merge
  | 31 => parentEffects3 merge
  | 32 => parentEffects4 merge
  | 33 => parentEffectsDone merge
  | 34 => parentFirstCarry merge
  | 35 => parentBothCarries merge
  | _ => concludeBootedParent merge false

private def parentReopeningEvent (n : Nat) : RuleRunner.Event :=
  if n < 18 then lateReverseTapeEvent n else
  match n with
  | 18 => .fleet (.base (.engine (.engine (.create 1))))
  | 19 => .fleet (.base (.engine (.engine (.create 2))))
  | 20 => .fleet (.base (.engine (.eligibleChild childKey)))
  | 21 => .fleet .tick
  | 22 => .fleet (.base (.engine (.enqueue overdue)))
  | 23 => .fleet (.base (.engine (.commit overdue)))
  | 24 => .fleet reparentLabel
  | 25 => .drain (.fence 0 .a1)
  | 26 => .fleet reparentLabel
  | 27 => .duties (.answer 5 8)
  | 28 => .drain (.complete 0 (.admissionGrant 0, 3))
  | 29 => .drain (.complete 0 (.start, 3))
  | 30 => .drain (.complete 0 (.executionGrant, 3))
  | 31 => .drain (.complete 0 (.personAsk, 5))
  | 32 => .drain (.complete 0 (.personAsk, 6))
  | 33 => .dutyDrain 0 0 (.work 4) ⟨workDebt, .carry⟩
  | 34 => .dutyDrain 0 0 (.work 7) ⟨workDebt, .carry⟩
  | 35 => .drain (.finishSwitch 0 1 .a1)
  | _ => .fleet .tick

private def parentReopeningOwner (n : Nat) : Part :=
  if n < 18 then lateReverseTapeOwner n else
  match n with
  | 20 | 21 | 22 => .daemon
  | _ => .dispatch

private theorem parentReopeningTapeStep (merge : OpaqueMerge.State) (n : Nat) (beforeTail : n < 36) :
    ComposedStep Original (parentReopeningState merge n) {} (parentReopeningOwner n)
      (parentReopeningEvent n) none (parentReopeningState merge (n + 1)) {} := by
  by_cases inherited : n < 18
  · have earlier : n ≤ 18 := by omega
    have after : n + 1 ≤ 18 := by omega
    simpa [parentReopeningState, parentReopeningOwner, parentReopeningEvent, inherited, earlier, after] using
      lateReverseTapeEdge merge n (by omega)
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 18 ≤ n by omega)
  obtain ⟨carry4, carry7⟩ := parentPrefixCarryEdges merge
  obtain ⟨complete1, complete2, complete3, complete4, complete5, _⟩ := bootedParentCompletionEdges merge
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | refine ⟨?_, rfl, Or.inr (Or.inl trivial)⟩
  · exact createTodoStep _ 1 (some 0) rfl rfl rfl rfl rfl
  · exact createTodoStep _ 2 none rfl rfl rfl rfl rfl
  · exact childEligibleEdge merge
  · exact childDueEdge merge
  · exact parentQueuedEdge merge
  · exact parentRecordedEdge merge
  · exact bootedAwayEdge merge
  · exact bootedParentFenceEdge merge
  · exact bootedReopenEdge merge
  · exact bootedParentAnswerEdge merge
  · exact complete1
  · exact complete2
  · exact complete3
  · exact complete4
  · exact complete5
  · exact carry4
  · exact carry7
  · exact bootedFinishParent merge

private def parentReopeningPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 36 where
  state := parentReopeningState merge
  owner := parentReopeningOwner
  event := parentReopeningEvent
  sender _ := {}
  senderEvent _ := none
  valid := parentReopeningTapeStep merge

/-- The shared boot prefix ends just after the parent duty is written,
before any action can change its eligibility. -/
def parentRecordedPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 24 where
  state := parentReopeningState merge
  owner := parentReopeningOwner
  event := parentReopeningEvent
  sender _ := {}
  senderEvent _ := none
  valid n early := parentReopeningTapeStep merge n (by omega)

theorem parentRecordedPrefixEndsAt (merge : OpaqueMerge.State) :
    (parentRecordedPrefix merge).state 24 = parentRecorded merge := rfl

#print axioms parentRecorded
#print axioms completeParentOldEffect
#print axioms completeParentOldEffectEdge
#print axioms parentRecordedPrefix
#print axioms parentRecordedPrefixEndsAt

private theorem parentA1HasNoRunningWorker (merge : OpaqueMerge.State) :
    ∀ id key, (world (concludeBootedParent merge false)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  intro id key found
  by_cases same : id = 3
  · subst id
    change some oldParentAttempt = some ⟨key, .worker, .running⟩ at found
    cases found
  · change put (put (fun _ => none) 3 (some (⟨parentKey, .architect, .pending⟩ : Attempt)))
      3 (some oldParentAttempt) id = some ⟨key, .worker, .running⟩ at found
    simp [put, same] at found

private def parentTransportReq : RuleRunner.RequestRef := .parent overdue
private def parentGrantReq : RuleRunner.RequestRef := .grant 3

private def offerParentReply (s : RuleRunner.SenderState) (req : RuleRunner.RequestRef) : RuleRunner.SenderState :=
  {s with offered := put s.offered req (some ())}

private def arriveParentReply (s : RuleRunner.SenderState) (req : RuleRunner.RequestRef) : RuleRunner.SenderState :=
  {s with arrived := put s.arrived req (some ())}

private def recordParentReply (s : RuleRunner.SenderState) (req : RuleRunner.RequestRef)
    (reply : RuleRunner.ReplyPayload) : RuleRunner.SenderState :=
  {s with
    reply := put s.reply req (some reply)
    offered := put s.offered req none
    arrived := put s.arrived req none
    expired := put s.expired req none}

private def grantOffered : RuleRunner.SenderState := offerParentReply {} parentGrantReq
private def grantArrived : RuleRunner.SenderState := arriveParentReply grantOffered parentGrantReq
private def grantReceived : RuleRunner.SenderState :=
  recordParentReply grantArrived parentGrantReq (.grant (.committed ⟨0, 2⟩))
private def parentOffered : RuleRunner.SenderState := offerParentReply grantReceived parentTransportReq
private def parentArrived : RuleRunner.SenderState := arriveParentReply parentOffered parentTransportReq
private def parentReceived : RuleRunner.SenderState :=
  recordParentReply parentArrived parentTransportReq (.parentCommitted parentNotice)

private def parentTransportState : Nat → RuleRunner.SenderState
  | 0 => {}
  | 1 => grantOffered
  | 2 => grantArrived
  | 3 => grantReceived
  | 4 => parentOffered
  | 5 => parentArrived
  | _ => parentReceived

private def parentTransportEvent : Nat → RuleRunner.SenderAction
  | 0 => .offer parentGrantReq
  | 1 => .arrive parentGrantReq
  | 2 => .receive parentGrantReq
  | 3 => .offer parentTransportReq
  | 4 => .arrive parentTransportReq
  | _ => .receive parentTransportReq

private def parentTransportOwner : Nat → Part
  | 0 | 3 => .dispatch
  | _ => .daemon

private theorem parentTransportEdge (merge : OpaqueMerge.State) (n : Nat) (bounded : n < 6) :
    ComposedStep Original (concludeBootedParent merge false) (parentTransportState n) (parentTransportOwner n)
      (.sender (parentTransportEvent n)) (some (parentTransportEvent n))
      (concludeBootedParent merge false) (parentTransportState (n + 1)) := by
  have grantNotWork : ∀ id, parentGrantReq ≠ .work id := by intro _ h; cases h
  have parentNotWork : ∀ id, parentTransportReq ≠ .work id := by intro _ h; cases h
  have grantRecorded : RuleRunner.RequestRecorded (concludeBootedParent merge false) parentGrantReq := by
    intro h; cases h
  have parentRecorded : RuleRunner.RequestRecorded (concludeBootedParent merge false) parentTransportReq := by
    intro h; cases h
  have grantDurable : RuleRunner.DurableReply (concludeBootedParent merge false) parentGrantReq =
      some (.grant (.committed ⟨0, 2⟩)) := rfl
  have parentDurable : RuleRunner.DurableReply (concludeBootedParent merge false) parentTransportReq =
      some (.parentCommitted parentNotice) := rfl
  rcases n with _ | _ | _ | _ | _ | _ | n
  all_goals first | omega | refine ⟨rfl, ⟨rfl, ?_⟩, Or.inr (Or.inl trivial)⟩
  · exact .offer _ _ grantNotWork grantRecorded (by rw [grantDurable]; intro h; cases h) rfl rfl
  · exact .arrive _ _ grantNotWork rfl rfl rfl
  · exact .receive _ _ _ grantNotWork grantRecorded grantDurable rfl rfl rfl
  · exact .offer _ _ parentNotWork parentRecorded (by rw [parentDurable]; intro h; cases h) rfl rfl
  · exact .arrive _ _ parentNotWork rfl rfl rfl
  · exact .receive _ _ _ parentNotWork parentRecorded parentDurable rfl rfl rfl

/-- The installed A1 fixture can deliver both recorded transport replies
without changing the fleet or the original parent duty’s clock. -/
def parentTransportPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 6 where
  state _ := concludeBootedParent merge false
  owner := parentTransportOwner
  event n := .sender (parentTransportEvent n)
  sender := parentTransportState
  senderEvent n := some (parentTransportEvent n)
  valid := parentTransportEdge merge

theorem parentTransportRelease (merge : OpaqueMerge.State) : (parentTransportPrefix merge).ReleaseCarry := by
  intro n early episode active _
  change Fleet.Release.ready 0 = _ at active
  cases active

#print axioms parentTransportPrefix
#print axioms parentTransportRelease

private def parentClockTail (merge : OpaqueMerge.State) : Runner Original :=
  fixedNativeClockContinuation (concludeBootedParent merge false) parentReceived rfl rfl rfl rfl rfl (parentA1HasNoRunningWorker merge)

private theorem parentClockTailAgrees (merge : OpaqueMerge.State) :
    (parentClockTail merge).state 0 = (parentTransportPrefix merge).state 6 :=
  fixedNativeClockStartsAt (concludeBootedParent merge false) parentReceived rfl rfl rfl rfl rfl (parentA1HasNoRunningWorker merge)

private def parentReopeningTail (merge : OpaqueMerge.State) : Runner Original :=
  (parentTransportPrefix merge).join (parentClockTail merge) rfl (parentClockTailAgrees merge) rfl

private theorem parentReopeningTailAgrees (merge : OpaqueMerge.State) :
    (parentReopeningTail merge).state 0 = (parentReopeningPrefix merge).state 36 := rfl

private theorem parentClockAt (merge : OpaqueMerge.State) (k : Nat) :
    (parentReopeningTail merge).state k = (parentClockTail merge).state (k - 6) := by
  let p := parentTransportPrefix merge
  let t := parentClockTail merge
  have agrees := parentClockTailAgrees merge
  by_cases during : k ≤ 6
  · have before := ((p.joinBefore t rfl agrees rfl).1 k during).1
    change (parentReopeningTail merge).state k = concludeBootedParent merge false at before
    rw [before, Nat.sub_eq_zero_of_le during]
    exact agrees.symm
  · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 6 ≤ k by omega)
    rw [Nat.add_sub_cancel_left]
    exact p.joinStateAtTail t rfl agrees rfl offset

private theorem parentReopeningTailLabels (merge : OpaqueMerge.State) (k : Nat) :
    let r := parentReopeningTail merge
    (k < 6 ∧ r.owner k = parentTransportOwner k ∧ r.event k = .sender (parentTransportEvent k) ∧
      r.senderEvent k = some (parentTransportEvent k)) ∨
    (6 ≤ k ∧ r.owner k = .daemon ∧ r.event k = .fleet .tick ∧ r.senderEvent k = none) := by
  let p := parentTransportPrefix merge
  let t := parentClockTail merge
  have agrees := parentClockTailAgrees merge
  by_cases during : k < 6
  · exact Or.inl ⟨during, (p.joinBefore t rfl agrees rfl).2 k during⟩
  · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 6 ≤ k by omega)
    exact Or.inr ⟨by omega, p.joinOwnerAtTail t rfl agrees rfl offset,
      p.joinEventAtTail t rfl agrees rfl offset, p.joinSenderEventAtTail t rfl agrees rfl offset⟩

private def parentA1Run (merge : OpaqueMerge.State) : Runner Original :=
  (parentReopeningPrefix merge).join (parentReopeningTail merge) rfl (parentReopeningTailAgrees merge) rfl

private theorem parentClosedAtReopenEdge (merge : OpaqueMerge.State) :
    ¬ DutyOpen ((parentA1Run merge).state 26) parentKey (.parent overdue) := by
  intro openAt
  have link := openAt.2.1.1
  change (some 2 : Option Nat) = some 0 at link
  cases link

private theorem parentA1OpensLastInDrain (merge : OpaqueMerge.State) :
    LastDutyOpening (parentA1Run merge) 26 36 parentKey (.parent overdue) ⟨parentKey, 1, 2, none⟩ := by
  refine ⟨by decide, parentClosedAtReopenEdge merge, rfl, rfl, ?_⟩
  intro k lower upper
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ k by omega)
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | exact ⟨
    ⟨rfl, ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl,
      (by intro _ h; cases h with | tail _ impossible => cases impossible)⟩, ⟨parentNotice, rfl⟩, rfl, rfl⟩, rfl⟩

private theorem parentA1BeforeOpeningNotExecutable (merge : OpaqueMerge.State) (k : Nat) (early : k < 28) :
    ¬ DutyExecutable ((parentA1Run merge).state k) parentKey (.parent overdue) := by
  intro executable
  by_cases beforeRecord : k < 24
  · obtain ⟨_, _, ⟨debt, stored⟩, _⟩ := executable.1
    have noDebt : (fleet ((parentA1Run merge).state k)).engine.owed overdue = none := by
      rcases k with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | k <;> first | omega | rfl
    rw [noDebt] at stored
    cases stored
  · have cuts : k = 24 ∨ k = 25 ∨ k = 26 ∨ k = 27 := by omega
    rcases cuts with rfl | rfl | rfl | rfl
    · exact executable.2.2.2.1 ⟨5, rootAsk, rfl, rfl, rfl, rfl⟩
    · have link := executable.1.2.1.1
      change (some 2 : Option Nat) = some 0 at link
      cases link
    · exact parentClosedAtReopenEdge merge executable.1
    · exact executable.2.2.2.1 ⟨5, rootAsk, rfl, rfl, rfl, rfl⟩

/-- The accepted wait clears after the stored parent duty reopens.
The actual A1 finish, not a new source or an old carry, owns it. -/
theorem bootedParentA1ContinuationMeetsLastOpeningOwner (merge : OpaqueMerge.State) (b : Boundary) :
    let r := parentA1Run merge
    Boots r ∧ (world (r.state 28)).currentArchitect parentKey 3 ∧
    FirstExecutable r 28 parentKey (.parent overdue) ∧
    LegacyOwnsDeliveryDuty r b 28 parentKey (.parent overdue) := by
  let r := parentA1Run merge
  have boot : Boots r := by
    refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    · intro c h; cases h
    · intro c h; cases h
  let res : Admission.Reservation := ⟨3, parentKey, ⟨1, 0⟩, .needsGrant⟩
  let debt : NativeDutyDrain.Debt := ⟨parentKey, 1, 2, none⟩
  have fence : IssueFenceAt r 0 0 25 .a2 .a1 := ⟨rfl, rfl, Or.inl rfl⟩
  have before : CutoverRunAt (r.state 25) parentKey 0 res :=
    ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩
  have cutover : CutoverConclusion r 35 0 1 .a2 .a1 false :=
    R9.nativeSelectedCutoverRecords r boot 35 0 1 .a2 .a1 false rfl rfl rfl
  have installed : CutoverRunAt (r.state 36) parentKey 1 res :=
    ⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩
  have owner : LegacyDeciderOwns r 36 parentKey :=
    ⟨_, res, rfl, rfl, rfl, List.mem_cons_self .., rfl, rfl, rfl, 35, by decide, 1, .a2, .a1, false, cutover, rfl, rfl⟩
  have interval (k : Nat) (lo : 25 < k) (hi : k ≤ 35) :
      CutoverRunAt (r.state k) parentKey 1 res ∧ IssueDrainPhase (r.state k) 0 .a2 .a1 ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) 0).epoch = 1 := by
    obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 26 ≤ k by omega)
    rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
    all_goals first | omega | exact ⟨⟨⟨_, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl⟩
  have source : LateSourceInstalledInLegacy r 26 36 parentKey (.parent overdue) debt := by
    have final := NativeDutyDrain.State.resolveWithoutProposal
      (s := (parentBothCarries merge).native.dutyDrain) (f := (parentBothCarries merge).fleet)
      (i := 0) (epoch := 0) (duty := .parent overdue) rfl rfl
    have finalRows : (r.state 36).native.dutyDrain.dispositions (0, 0, .parent overdue) = none ∧
        (r.state 36).native.dutyDrain.successors (0, 0, .parent overdue) = none := by
      change ((parentBothCarries merge).native.dutyDrain.conclude (parentBothCarries merge).fleet 0 .a2 0 .a1 1).dispositions
          (0, 0, .parent overdue) = none ∧
        ((parentBothCarries merge).native.dutyDrain.conclude (parentBothCarries merge).fleet 0 .a2 0 .a1 1).successors
          (0, 0, .parent overdue) = none
      simp [NativeDutyDrain.State.conclude, final]
      exact ⟨rfl, rfl⟩
    refine ⟨25, 35, 0, .a2, .a1, false, res, by decide, by decide, by decide, fence, before, ?_,
      cutover, rfl, installed, rfl, finalRows.1, finalRows.2, ?_, owner⟩
    · intro k lo hi
      obtain ⟨run, phase, epoch⟩ := interval k lo hi
      refine ⟨run, phase, epoch, ?_, ?_, ?_⟩
      all_goals
        obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 26 ≤ k by omega)
        rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
      all_goals first | omega | exact noBootedParentSnapshot merge | rfl
    · intro k lo hi
      have same : k = 36 := by omega
      subst k
      exact ⟨installed.2.1, ⟨_, rfl, rfl, Or.inl rfl⟩, (by intro bad; cases bad)⟩
  refine ⟨boot, ⟨rfl, rfl⟩, ⟨?_, parentA1BeforeOpeningNotExecutable merge⟩, ?_⟩
  · refine ⟨((parentA1OpensLastInDrain merge).2.2.2.2 28 (by decide) (by decide)).1,
      ⟨_, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨ask, _, registered, _, _, unanswered⟩
    have same : 5 = ask := Option.some.inj registered
    subst ask
    cases unanswered
  · refine ⟨36, 36, res, debt, 26, debt, by decide, by decide, by decide, owner, parentA1OpensLastInDrain merge,
      Or.inr (Or.inl source), ⟨owner, Or.inr ⟨25, 35, 0, .a2, .a1, false, by decide, by decide, rfl,
        fence, before, interval, cutover, rfl, installed⟩⟩, rfl, rfl, rfl, ?_, debt, rfl, rfl, rfl, rfl,
      fun _ h => h⟩
    intro k lo hi
    by_cases early : k ≤ 35
    · obtain ⟨run, phase, _⟩ := interval k (by omega) early
      refine ⟨run.2.1, ?_, fun wrong => by cases phase.symm.trans wrong⟩
      obtain ⟨row, found, same, epoch⟩ := run.1
      have atRow : (world (r.state k)).dispatch.issues 0 = some {bootedParentRow with modeEpoch := 1} := by
        obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 28 ≤ k by omega)
        rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | offset <;> first | omega | rfl
      have exactRow := Option.some.inj (found.symm.trans atRow)
      subst row
      exact ⟨_, found, same.symm, Or.inl rfl⟩
    · have same : k = 36 := by omega
      subst k
      exact ⟨installed.2.1, ⟨_, rfl, rfl, Or.inl rfl⟩, (by intro bad; cases bad)⟩

#print axioms bootedParentA1ContinuationMeetsLastOpeningOwner

private theorem parentA1StateAt (merge : OpaqueMerge.State) (k : Nat) (early : k ≤ 36) :
    (parentA1Run merge).state k = parentReopeningState merge k :=
  (((parentReopeningPrefix merge).joinBefore (parentReopeningTail merge) rfl (parentReopeningTailAgrees merge) rfl).1 k early).1

private theorem parentA1StateAfter (merge : OpaqueMerge.State) (k : Nat) :
    (parentA1Run merge).state (36 + k) = (parentReopeningTail merge).state k :=
  (parentReopeningPrefix merge).joinStateAtTail (parentReopeningTail merge) rfl (parentReopeningTailAgrees merge) rfl k

private theorem parentA1EventAt (merge : OpaqueMerge.State) (k : Nat) (early : k < 36) :
    (parentA1Run merge).event k = parentReopeningEvent k :=
  (((parentReopeningPrefix merge).joinBefore (parentReopeningTail merge) rfl (parentReopeningTailAgrees merge) rfl).2 k early).2.1

private theorem parentA1LabelsAfter (merge : OpaqueMerge.State) (k : Nat) :
    let r := parentA1Run merge
    (k < 6 ∧ r.owner (36 + k) = parentTransportOwner k ∧ r.event (36 + k) = .sender (parentTransportEvent k)) ∨
    (6 ≤ k ∧ r.owner (36 + k) = .daemon ∧ r.event (36 + k) = .fleet .tick) := by
  let p := parentReopeningPrefix merge
  let t := parentReopeningTail merge
  let agrees := parentReopeningTailAgrees merge
  change (_ ∧ _ ∧ _) ∨ (_ ∧ _ ∧ _)
  rw [show (parentA1Run merge).owner (36 + k) = t.owner k from p.joinOwnerAtTail t rfl agrees rfl k,
    show (parentA1Run merge).event (36 + k) = t.event k from p.joinEventAtTail t rfl agrees rfl k]
  rcases parentReopeningTailLabels merge k with ⟨early, owner, event, _⟩ | ⟨late, owner, event, _⟩
  · exact Or.inl ⟨early, owner, event⟩
  · exact Or.inr ⟨late, owner, event⟩

private theorem parentA1NoRead (merge : OpaqueMerge.State) (b : Boundary) (k id : Nat) :
    ¬ ReadDuty (parentA1Run merge) b k (.parent overdue) parentKey id := by
  intro read
  have seen := read.2.2.2
  have empty (j : Nat) : (timed ((parentA1Run merge).state j)).deliveries (overdue, id) = none := by
    by_cases early : j ≤ 36
    · rw [parentA1StateAt merge j early]
      rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | j <;>
        first | omega | rfl
    · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 36 ≤ j by omega)
      rw [parentA1StateAfter, parentClockAt]
      rfl
  cases (empty (k + 1)).symm.trans seen

private theorem parentA1RetainsDebtAndReader (merge : OpaqueMerge.State) (k : Nat) (later : 28 ≤ k) :
    (world ((parentA1Run merge).state k)).currentArchitect parentKey 3 ∧
    DutyOpen ((parentA1Run merge).state k) parentKey (.parent overdue) ∧
    (timed ((parentA1Run merge).state k)).current parentKey := by
  by_cases early : k ≤ 36
  · have opened := ((parentA1OpensLastInDrain merge).2.2.2.2 k (by omega) early).1
    refine ⟨?_, opened, ?_⟩
    all_goals
      rw [parentA1StateAt merge k early]
      obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
      rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
    all_goals first | omega | exact ⟨rfl, rfl⟩ | exact ⟨_, rfl, rfl, Or.inl rfl⟩
  · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 36 ≤ k by omega)
    rw [parentA1StateAfter, parentClockAt]
    exact ⟨⟨rfl, rfl⟩, ((parentA1OpensLastInDrain merge).2.2.2.2 36 (by decide) (by decide)).1,
      ⟨_, rfl, rfl, Or.inl rfl⟩⟩

private theorem parentA1OnlyFence (merge : OpaqueMerge.State) {k : Nat} {target : OpaqueModeDrain.Mode}
    (actual : IssueFenceEvent (parentA1Run merge) 0 k target) : k = 25 := by
  rcases actual with label | ⟨_, label⟩
  all_goals
    by_cases early : k < 36
    · rw [parentA1EventAt merge k early] at label
      rcases k with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | k <;>
        first | omega | cases label
    · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 36 ≤ k by omega)
      rcases parentA1LabelsAfter merge offset with ⟨_, _, event⟩ | ⟨_, _, event⟩ <;>
        rw [event] at label <;> cases label

/-- Neither a fictitious parent birth nor an old snapshot can satisfy
the original observation on this tape. -/
theorem bootedParentA1ContinuationFailsOldObservation (merge : OpaqueMerge.State) (b : Boundary) :
    let r := parentA1Run merge
    ¬ LegacyDutySource r 28 parentKey (.parent overdue) ∧
    ¬ (DeliveryOutcome r b 28 parentKey (.parent overdue) ∨ DepartedDuty r b 28 parentKey (.parent overdue) 3 ∨
      DutyModeDisposition r 28 parentKey (.parent overdue) ∨ LateDutyCutover r b 28 parentKey (.parent overdue) ∨
      LegacyCarriedDuty r b 28 parentKey (.parent overdue)) := by
  let r := parentA1Run merge
  have boot := (bootedParentA1ContinuationMeetsLastOpeningOwner merge b).1
  refine ⟨?_, ?_⟩
  · rintro ⟨source, _, _, _, _, _, _, _, _, direct | late⟩
    · obtain ⟨_, _, _, _, _, _, _, active, _⟩ := direct
      cases active
    · obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, legacy⟩ := late
      obtain ⟨_, _, _, _, _, _, _, active, _⟩ := legacy
      cases active
  · rintro (outcome | departed | recorded | late | carried)
    · rcases outcome with ⟨cut, _, id, read, _⟩ | ⟨cut, later, result⟩
      · exact parentA1NoRead merge b cut id read.1
      · obtain ⟨_, opened, current⟩ := parentA1RetainsDebtAndReader merge cut later
        rcases result with ⟨id, _, read⟩ | replaced | closed
        · exact parentA1NoRead merge b cut id read.1
        · exact R9.currentRunIsNotReplaced r boot cut parentKey current replaced
        · exact closed opened
    · obtain ⟨cut, later, ⟨_, gone⟩, _⟩ := departed
      exact gone (parentA1RetainsDebtAndReader merge (cut + 1) (by omega)).1
    · obtain ⟨old, _, _, cut, _, _, disposition, label, _⟩ := recorded
      by_cases early : cut < 36
      · rw [parentA1EventAt merge cut early] at label
        rcases cut with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
          _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | cut <;>
          first | omega | cases label
      · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 36 ≤ cut by omega)
        rcases parentA1LabelsAfter merge offset with ⟨_, _, event⟩ | ⟨_, _, event⟩ <;>
          rw [event] at label <;> cases label
    · obtain ⟨_, fence, opening, _, _, _, _, _, _, afterFence, beforeQuery, _, actual, _, _, _, _, absent, _⟩ := late
      have exact := parentA1OnlyFence merge actual.2.2
      subst fence
      have cuts : opening = 26 ∨ opening = 27 := by omega
      rcases cuts with rfl | rfl <;> cases absent
    · obtain ⟨fence, _, old, _, _, _, _, _, actual, _, captured, _⟩ := carried
      have exact := parentA1OnlyFence merge actual.2.2
      subst fence
      have exactOld : old = 0 := actual.2.1.symm
      subst old
      cases (noBootedParentSnapshot merge).symm.trans captured

#print axioms bootedParentA1ContinuationFailsOldObservation

private def parentTapeInput (owner : Part) : RuleRunner.Event → Option Input
  | .fleet (.base (.engine (.engine (.create id)))) => some (.dispatch (.base (.engine (.engine (.create id)))))
  | .fleet (.base (.engine (.engine (.reparented id)))) => some (.dispatch (.base (.engine (.engine (.reparented id)))))
  | .ingress (.ready id) => some (.ready id)
  | .sender (.arrive request) => some (.senderAccepted request)
  | .duties (.answer id _) => some (.personAnswer id 4)
  | .fleet e => if owner = .agent then some (.agent e) else none
  | e => nativeInputAt e

private structure ParentInputFacts (n : Nat) (owner : Part) (event : RuleRunner.Event) : Prop where
  nativeRead : ∀ i, nativeInputAt event = some i → parentTapeInput owner event = some i
  nativeWrite : ∀ i, i.isNativeIntake → parentTapeInput owner event = some i → nativeInputAt event = some i
  ready : ∀ id, parentTapeInput owner event = some (.ready id) ↔ event = .ingress (.ready id)
  readyAt : ∀ id, event = .ingress (.ready id) → n = 6 ∧ id = 3
  stopped : ∀ stop, parentTapeInput owner event ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  connected : ∀ id, timedEvent event = some (.connected id) → n = 7 ∧ id = 3
  answered : ∀ ask, timedEvent event = some (.base (.engine (.engine (.answerAsk ask)))) →
    (n = 17 ∧ ask = 6) ∨ (n = 27 ∧ ask = 5)
  noBegin : ∀ episode, timedEvent event ≠ some (.beginRelease episode)
  noEnd : ∀ episode, parentTapeInput owner event ≠ some (.releaseEnd episode) ∧ event ≠ .releaseEndInput episode
  noLoss : ∀ id, event ≠ .request (.lose id)
  noDisconnect : event ≠ .gap .disconnect
  agentRecorded : ∀ e, owner = .agent → timedEvent event = some e → parentTapeInput owner event = some (.agent e)
  senderAt : ∀ request, parentTapeInput owner event = some (.senderAccepted request) →
    (n = 37 ∧ request = parentGrantReq) ∨ (n = 40 ∧ request = parentTransportReq)
  noReplyLoss : ∀ request, event ≠ .sender (.lose request)
  noSilence : ∀ request, event ≠ .sender (.silence request)
  notController : owner ≠ .controller
  dispatchRecorded : ∀ e, owner = .dispatch → timedEvent event = some e → DispatchCommand e →
    parentTapeInput owner event = some (.dispatch e)

private abbrev ParentTapeFacts (n : Nat) := ParentInputFacts n (parentReopeningOwner n) (parentReopeningEvent n)

private theorem parentBootInputFacts (n : Nat) (bound : n < 8) : ParentTapeFacts n := by
  have reserve : parentReopeningEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
  have reply : parentReopeningEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
  change ParentInputFacts n (parentReopeningOwner n) (parentReopeningEvent n)
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals try rw [reserve]
  all_goals try rw [reply]
  all_goals constructor
  all_goals simp [parentReopeningEvent, parentReopeningOwner, lateReverseTapeEvent, lateReverseTapeOwner,
    R9.dutyDepartureEvent, R9.dutyDepartureOwner, RuleRunner.grantLaunchEvent, RuleRunner.grantLaunchOwner,
    parentTapeInput, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
    RuleRunner.EligibilityVerdict.event, DispatchCommand]
  all_goals intro i native equal; cases equal <;> cases native

private theorem parentAskInputFacts (n : Nat) (lower : 8 ≤ n) (bound : n < 18) : ParentTapeFacts n := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le lower
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | constructor
  all_goals simp [parentReopeningEvent, parentReopeningOwner, lateReverseTapeEvent, lateReverseTapeOwner,
    R9.dutyDepartureEvent, R9.dutyDepartureOwner, parentTapeInput, nativeInputAt, Input.isNativeIntake,
    timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent, DispatchCommand]
  all_goals intro i native equal; cases equal; cases native

private theorem parentSetupInputFacts (n : Nat) (lower : 18 ≤ n) (bound : n < 27) : ParentTapeFacts n := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le lower
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | constructor
  all_goals simp [parentReopeningEvent, parentReopeningOwner, parentTapeInput, nativeInputAt,
    Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, DispatchCommand]
  all_goals intro i native equal; cases equal; cases native

private theorem parentDrainInputFacts (n : Nat) (lower : 27 ≤ n) (bound : n < 36) : ParentTapeFacts n := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le lower
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | constructor
  all_goals simp [parentReopeningEvent, parentReopeningOwner, parentTapeInput, nativeInputAt,
    Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent, DispatchCommand]
  all_goals intro i native equal; cases equal; cases native

private theorem parentA1InputFacts (merge : OpaqueMerge.State) (n : Nat) :
    ParentInputFacts n ((parentA1Run merge).owner n) ((parentA1Run merge).event n) := by
  let p := parentReopeningPrefix merge
  let t := parentReopeningTail merge
  let agrees := parentReopeningTailAgrees merge
  by_cases early : n < 36
  · obtain ⟨owner, event, _⟩ := (p.joinBefore t rfl agrees rfl).2 n early
    unfold parentA1Run
    rw [owner, event]
    by_cases boot : n < 8
    · exact parentBootInputFacts n boot
    by_cases ask : n < 18
    · exact parentAskInputFacts n (by omega) ask
    by_cases setup : n < 27
    · exact parentSetupInputFacts n (by omega) setup
    exact parentDrainInputFacts n (by omega) early
  · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 36 ≤ n by omega)
    rcases parentA1LabelsAfter merge offset with ⟨within, owner, event⟩ | ⟨later, owner, event⟩
    · rw [owner, event]
      rcases offset with _ | _ | _ | _ | _ | _ | offset
      all_goals first | omega | constructor
      all_goals simp [parentTransportOwner, parentTransportEvent, parentTapeInput, nativeInputAt,
        Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet]
      all_goals intro i typed equal; cases equal; cases typed
    · rw [owner, event]
      constructor <;> simp [parentTapeInput, nativeInputAt, Input.isNativeIntake, timedEvent,
        RuleRunner.Event.capturedFleet, DispatchCommand]

def parentA1Inputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript (fun n =>
    parentTapeInput ((parentA1Run merge).owner n) ((parentA1Run merge).event n)) (fun _ => true) {}

theorem parentA1RunHasCausalInputs (merge : OpaqueMerge.State) :
    CausalInputs (parentA1Run merge) (parentA1Inputs merge) := by
  let r := parentA1Run merge
  let input := parentA1Inputs merge
  have entry (n : Nat) : input.at n = parentTapeInput (r.owner n) (r.event n) := by
    simp [input, parentA1Inputs, r]
  have fact (n : Nat) := parentA1InputFacts merge n
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (by intro _ _ _ _; rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, rfl⟩, ?_, ?_, ?_⟩
  · intro n value seen; rw [entry]; exact (fact n).nativeRead value seen
  · intro n value native seen; rw [entry] at seen; exact (fact n).nativeWrite value native seen
  · intro n id; rw [entry]; exact (fact n).ready id
  · intro n stop; rw [entry]; exact ⟨fun h => ((fact n).stopped stop).1 h |>.elim, fun h => ((fact n).stopped stop).2 h |>.elim⟩
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).connected id seen
    exact ⟨6, by decide, rfl⟩
  · intro n id seen
    rcases (fact n).answered id seen with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ <;> exact ⟨_, rfl, rfl⟩
  · intro n id seen; exact ((fact n).noBegin id seen).elim
  · intro n id; rw [entry]; exact ⟨fun h => ((fact n).noEnd id).1 h |>.elim, fun h => ((fact n).noEnd id).2 h |>.elim⟩
  · intro n id seen; exact ((fact n).noLoss id seen).elim
  · intro n seen; exact ((fact n).noDisconnect seen).elim
  · intro n e _ owner seen; rw [entry]; exact (fact n).agentRecorded e owner seen
  · intro n req seen
    rw [entry, ((r.senderMoveAt n (.arrive req)).mp seen).1]
    rfl
  · intro n req seen; exact ((fact n).noReplyLoss req ((r.senderMoveAt n (.lose req)).mp seen).1).elim
  · intro n req seen; exact ((fact n).noSilence req ((r.senderMoveAt n (.silence req)).mp seen).1).elim
  · intro n _ owner _; exact ((fact n).notController owner).elim
  · intro n e owner seen tagged; rw [entry]; exact (fact n).dispatchRecorded e owner seen tagged
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).readyAt id seen
    exact ⟨5, by decide, parentKey, rfl, rfl, rfl⟩
  · intro n stop seen; exact ((fact n).stopped stop).2 seen |>.elim
  · intro n req seen
    rw [entry] at seen
    rcases (fact n).senderAt req seen with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨36, by decide, fun absent => by cases absent⟩
    · exact ⟨36, by decide, fun absent => by cases absent⟩

#print axioms parentA1Inputs
#print axioms parentA1RunHasCausalInputs

private abbrev parentTailState (merge : OpaqueMerge.State) (n : Nat) := (parentClockTail merge).state n

private theorem parentTailCurrentKey (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey)
    (current : (timed (parentTailState merge n)).current key) : key = parentKey := by
  obtain ⟨row, present, exactKey, active⟩ := current
  by_cases zero : key.issue = 0
  · have exactRow : some {bootedParentRow with stepless := false, modeEpoch := 1} = some row := by
      rw [zero] at present
      exact present
    have same := Option.some.inj exactRow
    subst row
    rw [zero] at exactKey
    exact exactKey.trans (show _ = parentKey from rfl)
  by_cases one : key.issue = 1
  · have exactRow : some {childRow with row := (childRow.row.edit .todo false).edit .todo false} = some row := by
      rw [one] at present
      exact present
    have same := Option.some.inj exactRow
    subst row
    rcases active with bad | bad | bad | bad <;> cases bad
  by_cases two : key.issue = 2
  · have exactRow : some otherRow = some row := by
      rw [two] at present
      exact present
    have same := Option.some.inj exactRow
    subst row
    rcases active with bad | bad | bad | bad <;> cases bad
  have missing : (world (parentTailState merge n)).dispatch.issues key.issue = none := by
    repeat' first
      | rfl
      | (change put _ 0 _ key.issue = none; simp only [put, zero, ite_false])
      | (change put _ 1 _ key.issue = none; simp only [put, one, ite_false])
      | (change put _ 2 _ key.issue = none; simp only [put, two, ite_false])
  cases missing.symm.trans present

private theorem parentTailNoRootOwner (merge : OpaqueMerge.State) (n : Nat) :
    ¬ RuleRunner.nativeDeciderOwns (parentTailState merge n).native.drain (timed (parentTailState merge n)) parentKey := by
  rintro ⟨row, present, _, stepless, _⟩
  have same : {bootedParentRow with stepless := false, modeEpoch := 1} = row := Option.some.inj present
  subst row
  cases stepless

private theorem parentTailExactNotice (merge : OpaqueMerge.State) (n : Nat) :
    overdue.current (world (parentTailState merge n)) :=
  ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h with | tail _ bad => cases bad)⟩

private theorem parentTailCurrentOverdue (merge : OpaqueMerge.State) (n : Nat) (key : ParentDutyKey) (now : Nat)
    (cause : key.cause = .childOverdue) (current : key.current (world (parentTailState merge n)))
    (first : (fleet (parentTailState merge n)).engine.firstOrRearmed key now) : key = overdue := by
  obtain ⟨linked, p, c, visibleP, visibleC, keyP, keyC, running, _⟩ := current
  have parentEq : key.parent = parentKey :=
    parentTailCurrentKey merge n _ ⟨p, visibleP, keyP.symm, running⟩
  have childAt : key.child.issue = 1 := by
    by_cases same : key.child.issue = 1
    · exact same
    · have noLink : (world (parentTailState merge n)).dispatch.parents key.child.issue = none := by
        change put (put (put (put (put (fun _ => none) 0 none) 1 (some 0)) 2 none) 1 (some 2)) 1 (some 0)
          key.child.issue = none
        simp [put, same]
      cases noLink.symm.trans linked
  rw [childAt] at visibleC
  have childRowAt : some {childRow with row := (childRow.row.edit .todo false).edit .todo false} = some c := visibleC
  have same := Option.some.inj childRowAt
  subst c
  have childEq : key.child = childKey := by rw [← keyC, childAt]; rfl
  have episode : key.episode = 0 := by
    rcases first with zero | ⟨_, _, _, decided, _⟩
    · exact zero
    · cases decided
  cases key
  simp_all [overdue]

private theorem parentClockIdle (merge : OpaqueMerge.State) (n : Nat) :
    IdleFleet (timed (parentTailState merge n)) := by
  constructor <;> try (intros; rfl)
  case keptIssue => exact ⟨_, rfl, rfl, Or.inl rfl⟩
  case asked => intro id ask written; exact written
  case noOverdueQueue =>
    intro key now cause current first absent
    rw [parentTailCurrentOverdue merge n key now cause current first] at absent
    cases absent
  case pendingAlreadyWritten =>
    intro key payload stored
    by_cases same : key = overdue
    · subst key; intro h; cases h
    · change put (fun _ => none) overdue (some parentNotice) key = some payload at stored
      simp [put, same] at stored
  case owedCurrent =>
    intro key stored
    by_cases same : key = overdue
    · subst key; exact parentTailExactNotice merge n
    · change (put (fun _ => none) overdue (some parentNotice) key).isSome = true at stored
      simp [put, same] at stored

private theorem parentClockControl (merge : OpaqueMerge.State) (n issue : Nat) :
    ∃ mode, ((parentTailState merge n).native.drain.ledger (parentTailState merge n).fleet issue).phase = .active mode ∧
      ((parentTailState merge n).native.drain.ledger (parentTailState merge n).fleet issue).process = .running := by
  by_cases root : issue = 0
  · subst issue; exact ⟨.a1, rfl, rfl⟩
  have blank : (parentTailState merge n).native.drain.control issue = none := by
    change put (put (fun _ => none) 0 (some _)) 0 (some _) issue = none
    simp only [put, root, ite_false]
  unfold NativeDrain.State.ledger
  rw [blank]
  cases present : (NativeDrain.world (parentTailState merge n).fleet).dispatch.issues issue with
  | none => exact ⟨.a2, rfl, rfl⟩
  | some row => exact ⟨NativeDrain.issueMode row, rfl, rfl⟩

private theorem parentClockQuiet (merge : OpaqueMerge.State) (n : Nat) :
    QuietLegacyState (parentTailState merge n) := by
  let s := parentTailState merge n
  refine ⟨rfl, rfl, rfl, rfl, parentClockIdle merge n, ?_, ?_, parentA1HasNoRunningWorker merge,
    (by intro; rfl), ?_, ?_, ?_, (by intro; rfl), (by intro; rfl), (by intro; rfl), (by intro; rfl), ?_, ?_⟩
  · intro key ⟨res, held, belongs, _⟩
    have known := List.mem_singleton.mp held
    subst res
    have sameKey : parentKey = key := belongs
    subst key
    exact parentTailNoRootOwner merge n
  · intro key current
    rw [parentTailCurrentKey merge n key current]
    exact parentTailNoRootOwner merge n
  · intro id attempt next step
    obtain ⟨_, _, _, _, _, _, _, _, _, read, _, _⟩ := step.replacedDeliveredDuty
    cases read
  · intro issue old target draining
    obtain ⟨_, active, _⟩ := parentClockControl merge n issue
    cases active.symm.trans draining
  · intro id next step
    obtain ⟨_, attempt, row, found, visible, older, _, _⟩ := step.retireOlderEffect
    by_cases same : id = 3
    · subst id
      have exactAttempt : oldParentAttempt = attempt := Option.some.inj found
      subst attempt
      have atRoot : {bootedParentRow with stepless := false, modeEpoch := 1} = row := Option.some.inj visible
      subst row
      rcases older with earlier | stale
      · exact (Nat.lt_irrefl 0) earlier
      · exact parentTailNoRootOwner merge n stale.2.2.1
    · change put (put (fun _ => none) 3 (some (⟨parentKey, .architect, .pending⟩ : Attempt)))
        3 (some oldParentAttempt) id = some attempt at found
      simp [put, same] at found
  · intro issue crashed
    obtain ⟨_, _, running⟩ := parentClockControl merge n issue
    cases running.symm.trans crashed
  · intro key owed next step
    have scope : NativeChoice.idleScope s.fleet key := by cases step <;> first | assumption | contradiction
    have same := parentTailCurrentKey merge n key scope.1
    subst key
    exact scope.2.2.2.2 (.work 4) ⟨_, rfl, rfl, rfl⟩

private theorem parentClockTailTemporal (merge : OpaqueMerge.State) : Temporal (parentClockTail merge) := by
  apply quietLegacyClockTemporal _ rfl (parentClockQuiet merge)
  · intro _ req
    change parentReceived.offered req = none
    by_cases grant : req = parentGrantReq <;> by_cases parent : req = parentTransportReq <;>
      simp [parentReceived, parentArrived, parentOffered, grantReceived, grantArrived, grantOffered,
        recordParentReply, arriveParentReply, offerParentReply, put, grant, parent]
  · intro _ req
    change parentReceived.expired req = none
    by_cases grant : req = parentGrantReq <;> by_cases parent : req = parentTransportReq <;>
      simp [parentReceived, parentArrived, parentOffered, grantReceived, grantArrived, grantOffered,
        recordParentReply, arriveParentReply, offerParentReply, put, grant, parent]
  · intro n req nonWork recorded
    cases req with
    | work id => exact (nonWork id rfl).elim
    | terminal id => exact (recorded rfl).elim
    | grant id =>
      by_cases same : id = 3
      · subst id; intro empty; cases empty
      · apply (recorded ?_).elim
        change put (fun _ => none) 3 (some _) id = none
        simp [put, same]
    | parent key =>
      by_cases same : key = overdue
      · subst key; intro empty; cases empty
      · apply (recorded ?_).elim
        change put (fun _ => none) overdue (some parentNotice) key = none
        simp [put, same]
  · intro n deadline
    refine ⟨n + deadline, Nat.le_add_right .., ?_⟩
    change deadline ≤ (concludeBootedParent merge false).fleet.now + (n + deadline)
    omega

private theorem parentBootPrefixCarriesRelease (merge : OpaqueMerge.State) : (parentReopeningPrefix merge).ReleaseCarry := by
  intro n early episode active _
  change (fleet (parentReopeningState merge n)).release = .active episode at active
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | omega | cases active

theorem parentA1RunIsTemporal (merge : OpaqueMerge.State) : Temporal (parentA1Run merge) :=
  (parentReopeningPrefix merge).temporalJoin (parentReopeningTail merge) rfl
    (parentReopeningTailAgrees merge) rfl (parentBootPrefixCarriesRelease merge)
    ((parentTransportPrefix merge).temporalJoin (parentClockTail merge) rfl (parentClockTailAgrees merge)
      rfl (parentTransportRelease merge) (parentClockTailTemporal merge))

#print axioms parentA1RunIsTemporal

/-- The old observation fails and the last-opening owner excludes it on
the same booted, causal, fair run built from the real parent fork. -/
theorem fairParentReopeningComparison (merge : OpaqueMerge.State) :
    let r := parentA1Run merge
    let input := parentA1Inputs merge
    let b := project r input
    Boots r ∧ CausalInputs r input ∧ Temporal r ∧
    (world (r.state 28)).currentArchitect parentKey 3 ∧ FirstExecutable r 28 parentKey (.parent overdue) ∧
    ¬ LegacyDutySource r 28 parentKey (.parent overdue) ∧
    ¬ (DeliveryOutcome r b 28 parentKey (.parent overdue) ∨ DepartedDuty r b 28 parentKey (.parent overdue) 3 ∨
      DutyModeDisposition r 28 parentKey (.parent overdue) ∨ LateDutyCutover r b 28 parentKey (.parent overdue) ∨
      LegacyCarriedDuty r b 28 parentKey (.parent overdue)) ∧
    LegacyOwnsDeliveryDuty r b 28 parentKey (.parent overdue) := by
  let b := project (parentA1Run merge) (parentA1Inputs merge)
  obtain ⟨boot, reader, first, owner⟩ := bootedParentA1ContinuationMeetsLastOpeningOwner merge b
  obtain ⟨oldSource, oldOutcome⟩ := bootedParentA1ContinuationFailsOldObservation merge b
  exact ⟨boot, parentA1RunHasCausalInputs merge, parentA1RunIsTemporal merge,
    reader, first, oldSource, oldOutcome, owner⟩

#print axioms fairParentReopeningComparison

end
end Engine.V7.Contracts.Proofs.R9ADelivery
