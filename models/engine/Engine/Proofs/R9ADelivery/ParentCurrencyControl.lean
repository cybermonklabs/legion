import Engine.Proofs.R9ADelivery.LegacyOwnerControl
import Engine.Proofs.R9.DrainConclusionFrame
import Engine.Proofs.R9.TerminalMarkerAge

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

noncomputable section

private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
private def overdue : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0, 0⟩
private def childRow : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }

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
  ⟨rfl, _, childRow, rfl, rfl, rfl, rfl, Or.inl rfl, (by intro _ h; cases h with | tail _ impossible => cases impossible), rfl⟩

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

private def parentReopeningState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 18 then lateReverseTapeState merge n else
  match n with
  | 19 => withChild merge
  | 20 => withDest merge
  | 21 => childEligible merge
  | 22 => childDue merge
  | 23 => parentQueued merge
  | _ => parentRecorded merge

private def parentReopeningEvent (n : Nat) : RuleRunner.Event :=
  if n < 18 then lateReverseTapeEvent n else
  match n with
  | 18 => .fleet (.base (.engine (.engine (.create 1))))
  | 19 => .fleet (.base (.engine (.engine (.create 2))))
  | 20 => .fleet (.base (.engine (.eligibleChild childKey)))
  | 21 => .fleet .tick
  | 22 => .fleet (.base (.engine (.enqueue overdue)))
  | 23 => .fleet (.base (.engine (.commit overdue)))
  | _ => .fleet .tick

private def parentReopeningOwner (n : Nat) : Part :=
  if n < 18 then lateReverseTapeOwner n else
  match n with
  | 20 | 21 | 22 => .daemon
  | _ => .dispatch

private theorem parentReopeningTapeStep (merge : OpaqueMerge.State) (n : Nat) (beforeTail : n < 24) :
    ComposedStep Original (parentReopeningState merge n) {} (parentReopeningOwner n)
      (parentReopeningEvent n) none (parentReopeningState merge (n + 1)) {} := by
  by_cases inherited : n < 18
  · have earlier : n ≤ 18 := by omega
    have after : n + 1 ≤ 18 := by omega
    simpa [parentReopeningState, parentReopeningOwner, parentReopeningEvent, inherited, earlier, after] using
      lateReverseTapeEdge merge n (by omega)
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 18 ≤ n by omega)
  rcases offset with _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | refine ⟨?_, rfl, Or.inr (Or.inl trivial)⟩
  · exact createTodoStep _ 1 (some 0) rfl rfl rfl rfl rfl
  · exact createTodoStep _ 2 none rfl rfl rfl rfl rfl
  · exact childEligibleEdge merge
  · exact childDueEdge merge
  · exact parentQueuedEdge merge
  · exact parentRecordedEdge merge

/-- The shared boot prefix ends just after the parent duty is written,
before any action can change its eligibility. -/
def parentRecordedPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 24 where
  state := parentReopeningState merge
  owner := parentReopeningOwner
  event := parentReopeningEvent
  sender _ := {}
  senderEvent _ := none
  valid := parentReopeningTapeStep merge

theorem parentRecordedPrefixEndsAt (merge : OpaqueMerge.State) :
    (parentRecordedPrefix merge).state 24 = parentRecorded merge := rfl

#print axioms parentRecorded
#print axioms completeParentOldEffect
#print axioms completeParentOldEffectEdge
#print axioms parentRecordedPrefix
#print axioms parentRecordedPrefixEndsAt

end
end Engine.V7.Contracts.Proofs.R9ADelivery
