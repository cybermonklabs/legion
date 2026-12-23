import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def root : EscalationKey := ⟨0, 0⟩
private def child : EscalationKey := ⟨1, 0⟩
private def rootRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def childRow : Issue := { row := ⟨.todo, true, ⟨0, 0⟩⟩ }
private def secondParentRow : Issue := { row := ⟨.todo, false, ⟨0, 0⟩⟩ }
private def changedChild : Issue := { childRow with row := childRow.row.edit .todo false }
private def duty : ParentDutyKey := ⟨root, child, .childOverdue, 0⟩
private def record : ParentDuty := ⟨1, 2⟩
private def choice : ParentChoice := ⟨0, 3, 0, .takeWork⟩

def staleParentRules : Rules := { fleet := .staleParentEffect }

private def edge (action : Action) : TimedFleet.Event := .base (.engine action)
private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }
private def update (s : RuleRunner.State) (action : Action) (next : Engine.V7.State) : RuleRunner.State :=
  capture s (edge action) (s.fleet.afterBase (.engine action) { s.fleet.fleet with engine := next })
private def engine (s : RuleRunner.State) : Engine.V7.State := (fleet s).engine

private def create (s : RuleRunner.State) (i : IssueId) (parent : Option IssueId) (row : Issue) : RuleRunner.State :=
  update s (.engine (.create i)) { engine s with world := { world s with
    dispatch := (world s).dispatch.createIssue i parent row.row } }

private inductive ParentSample : TimedFleet.Event → Prop
  | create (i : IssueId) : ParentSample (edge (.engine (.create i)))
  | reparent (i : IssueId) : ParentSample (edge (.engine (.reparented i)))
  | eligible : ParentSample (edge (.eligibleChild child))
  | enqueue : ParentSample (edge (.enqueue duty))
  | commit : ParentSample (edge (.commit duty))
  | decide : ParentSample (edge (.decide duty))
  | choose : ParentSample (edge (.commitParentChoice duty))
  | cancel : ParentSample (edge (.cancelParentChoice duty))
  | apply : ParentSample (edge (.commitParentEffect duty))
  | tick : ParentSample .tick

private theorem emptyCapture {s t : TimedFleet.State} {e : TimedFleet.Event} (sample : ParentSample e)
    (d : NativeDrain.State)
    (modes : ∀ i x, (NativeDrain.world s).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    d.permitsFleet s e t .original := by
  refine ⟨modes, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ captured
    cases sample <;> cases kind <;> cases captured
  · rintro _ ⟨kind, _⟩ captured
    cases sample <;> cases kind <;> cases captured

private theorem liftParent {rules : Rules} {s : RuleRunner.State} {t : TimedFleet.State} {p e}
    (sample : ParentSample e) (move : Audit.MoveWith rules.fleet s.fleet p e t)
    (free : s.gap = none) (unattached : s.modeIssue = none)
    (normal : rules.permitsNativeFleet s e t) (mode : rules.mode = .original)
    (parent : rules.parent = .original)
    (modes : ∀ i x, (NativeDrain.world s.fleet).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    RuleRunner.Step rules s p (.fleet e) (capture s e t) := by
  refine .fleet _ move (by intro i attached; rw [unattached] at attached; cases attached)
    free ?_ (Or.inl parent) normal ?_
  · cases sample <;> trivial
  · unfold RuleRunner.Rules.permitsDrainFleet
    cases cfg : s.native.limits
    · trivial
    · rw [mode]
      exact emptyCapture sample _ modes

private theorem constantModes {s t : TimedFleet.State}
    (same : (NativeDrain.world t).dispatch.issues = (NativeDrain.world s).dispatch.issues) :
    ∀ i x, (NativeDrain.world s).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  intro i x read
  exact ⟨x, by rw [same]; exact read, rfl, rfl⟩

private theorem createActual {rules : Rules} {s : RuleRunner.State} {i : IssueId} {parent : Option IssueId} {row : Issue}
    (empty : (world s).dispatch.issues i = none) (todo : row.row.status = .todo)
    (free : s.gap = none) (unattached : s.modeIssue = none)
    (normal : rules.permitsNativeFleet s (edge (.engine (.create i))) (create s i parent row).fleet)
    (mode : rules.mode = .original) (parentMode : rules.parent = .original) :
    RuleRunner.Step rules s .dispatch (.fleet (edge (.engine (.create i)))) (create s i parent row) := by
  refine liftParent (.create i) (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
    (.create _ i parent row.row empty todo) rfl) trivial trivial) trivial trivial)) free unattached normal mode parentMode ?_
  intro j old found
  change (world s).dispatch.issues j = some old at found
  by_cases same : j = i
  · subst j
    rw [empty] at found
    cases found
  · exact ⟨old, by
      change ((world s).dispatch.createIssue i parent row.row).issues j = some old
      simpa [Dispatch.createIssue, put, same] using found, rfl, rfl⟩

private def addChild (merge : OpaqueMerge.State) := create (architectRunning merge) 1 (some 0) childRow
private def addParent (merge : OpaqueMerge.State) := create (addChild merge) 2 none secondParentRow
private def eligible (merge : OpaqueMerge.State) :=
  let s := addParent merge
  update s (.eligibleChild child) { engine s with eligibleSince := put (engine s).eligibleSince child (some 0) }
private def advanced (merge : OpaqueMerge.State) :=
  let s := eligible merge
  capture s .tick { s.fleet with now := s.fleet.now + 1 }
private def enqueued (merge : OpaqueMerge.State) :=
  let s := advanced merge
  update s (.enqueue duty) { engine s with pending := put (engine s).pending duty (some record) }
private def committed (merge : OpaqueMerge.State) :=
  let s := enqueued merge
  update s (.commit duty) { engine s with owed := put (engine s).owed duty (some record) }

private def delivered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := committed merge
  let read := { s.native.duties with reads := put s.native.duties.reads (.parent duty, 3) (some root) }
  { s with fleet := NativeDuties.deliver s.fleet (.parent duty) 3
           native := s.native.captureDutyInput read s.native.finalization (.parent duty) 3 s.fleet.now }

private def authored (merge : OpaqueMerge.State) :=
  let s := delivered merge
  update s (.decide duty) { engine s with parentChoices := put (engine s).parentChoices duty (some choice) }
private def chosen (merge : OpaqueMerge.State) :=
  let s := authored merge
  update s (.commitParentChoice duty) { engine s with decisions := put (engine s).decisions duty (some choice.choice) }
def movedAfterDecision (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := chosen merge
  let w := world s
  update s (.engine (.reparented 1)) { engine s with world := { w with dispatch := { w.dispatch with
    parents := put w.dispatch.parents 1 (some 2)
    issues := put w.dispatch.issues 1 (some changedChild) } } }

private theorem parentCurrent (merge : OpaqueMerge.State) : duty.current (world (advanced merge)) :=
  ⟨rfl, rootRow, childRow, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ held => by
    change (1 : IssueId) ∈ [0] at held
    simp at held⟩

private theorem roster (merge : OpaqueMerge.State) : (fleet (advanced merge)).hasAdmittedSlot root :=
  ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩

private def profile (bad : Bool) : Rules := if bad then staleParentRules else Original
private theorem parentOrdinary (bad : Bool) {s : RuleRunner.State} {e : RuleRunner.Event}
    (clear : s.native.pendingInput = none) : RuleRunner.NativeUrgency.permits (profile bad) s e := by
  cases bad <;> exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, clear]))


private def launchProfile (bad : Bool) : LaunchProfile :=
  if bad then .staleParent else .original

private theorem profileAgrees (bad : Bool) : (launchProfile bad).rules = profile bad := by
  cases bad <;> rfl

def parentForkState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => architectRunning merge
  | 1 => addChild merge
  | 2 => addParent merge
  | 3 => eligible merge
  | 4 => advanced merge
  | 5 => enqueued merge
  | 6 => committed merge
  | 7 => delivered merge
  | 8 => authored merge
  | 9 => chosen merge
  | _ => movedAfterDecision merge

def parentForkEvent : Nat → RuleRunner.Event
  | 0 => .fleet (edge (.engine (.create 1)))
  | 1 => .fleet (edge (.engine (.create 2)))
  | 2 => .fleet (edge (.eligibleChild child))
  | 3 => .fleet .tick
  | 4 => .fleet (edge (.enqueue duty))
  | 5 => .fleet (edge (.commit duty))
  | 6 => .dutyInput (.parent duty) 3
  | 7 => .fleet (edge (.decide duty))
  | 8 => .fleet (edge (.commitParentChoice duty))
  | _ => .fleet (edge (.engine (.reparented 1)))

def parentForkOwner : Nat → Part
  | 2 | 3 | 4 | 6 => .daemon
  | 7 => .agent
  | _ => .dispatch

/-- An actual architect from the configured boot prefix receives the old duty,
authors its decision and commits that decision before the child moves. -/
theorem parentForkPrefix (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 10) :
    ComposedStep (profile bad) (parentForkState merge n) {} (parentForkOwner n) (parentForkEvent n) none
      (parentForkState merge (n + 1)) {} := by
  rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))))))
  · exact ⟨createActual rfl rfl rfl rfl ⟨trivial, trivial⟩ (by cases bad <;> rfl) (by cases bad <;> rfl),
      rfl, parentOrdinary bad rfl⟩
  · exact ⟨createActual rfl rfl rfl rfl ⟨trivial, trivial⟩ (by cases bad <;> rfl) (by cases bad <;> rfl),
      rfl, parentOrdinary bad rfl⟩
  · exact ⟨liftParent .eligible (.native (.base _ _ _ _ (.engine _ _ _ _
      (.eligibleChild _ child 0 childRow rfl rfl rfl rfl rfl) trivial trivial) trivial trivial))
      rfl rfl ⟨trivial, trivial⟩ (by cases bad <;> rfl) (by cases bad <;> rfl) (constantModes rfl),
      rfl, parentOrdinary bad rfl⟩
  · exact ⟨liftParent .tick (.native (.tick _)) rfl rfl ⟨trivial, trivial⟩
      (by cases bad <;> rfl) (by cases bad <;> rfl) (constantModes rfl), rfl, parentOrdinary bad rfl⟩
  · have current := parentCurrent merge
    have available : child.issue ∉ (world (advanced merge)).daemon.slots := by
      change (1 : IssueId) ∉ [0]
      simp
    refine ⟨liftParent .enqueue (.native (.base _ _ _ _ (.engine _ _ _ _
      (.overdueChild _ duty 0 1 1 2 rfl current rfl available (by decide) (Or.inl rfl) rfl) trivial trivial)
        trivial trivial)) rfl rfl ⟨trivial, ?_⟩ (by cases bad <;> rfl) (by cases bad <;> rfl) (constantModes rfl),
      rfl, parentOrdinary bad rfl⟩
    intro entry _ found
    have same : record = entry := Option.some.inj found
    subst entry
    exact ⟨⟨current, roster merge, Or.inl rfl, 0, rfl, Nat.le_refl 1⟩, rfl, rfl⟩
  · exact ⟨liftParent .commit (.native (.base _ _ _ _ (.engine _ _ _ _
      (.commitDuty _ duty record rfl (parentCurrent merge) rfl rfl) trivial trivial) trivial trivial))
      rfl rfl ⟨trivial, trivial⟩ (by cases bad <;> rfl) (by cases bad <;> rfl) (constantModes rfl),
      rfl, parentOrdinary bad rfl⟩
  · have actual : NativeDuties.Step (committed merge).native.duties (committed merge).fleet
      (committed merge).native.finalization .daemon (.delivery (.parent duty) 3)
      (delivered merge).native.duties (delivered merge).fleet (delivered merge).native.finalization :=
      .delivery _ _ _ _ _ root ⟨rfl, parentCurrent merge, ⟨_, rfl⟩, rfl, rfl⟩
        ⟨rootRow, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
    let s := committed merge
    have reader : s.nativeDutyReader root (.parent duty) 3 :=
      Or.inl ⟨⟨rootRow, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
    exact ⟨.dutyInput _ (.deliver actual) (by intro _ impossible; cases impossible) (s.intakeOfReader _ _ _ reader),
      rfl, parentOrdinary bad rfl⟩
  · exact ⟨liftParent .decide (.native (.base _ _ _ _ (.engine _ _ _ _
      (.parentDecides _ duty record rootRow choice rfl (parentCurrent merge) rfl rfl rfl ⟨rfl, rfl⟩ rfl)
      trivial trivial) trivial trivial)) rfl rfl ⟨trivial, trivial⟩ (by cases bad <;> rfl) (by cases bad <;> rfl)
      (constantModes rfl), rfl, parentOrdinary bad rfl⟩
  · exact ⟨liftParent .choose (.native (.base _ _ _ _ (.engine _ _ _ _
      (.commitParentChoice _ duty choice rootRow rfl (parentCurrent merge) rfl rfl rfl ⟨rfl, rfl⟩ rfl rfl
        (by intro badChoice; cases badChoice)) trivial trivial) trivial trivial))
      rfl rfl ⟨trivial, trivial⟩ (by cases bad <;> rfl) (by cases bad <;> rfl) (constantModes rfl),
      rfl, parentOrdinary bad rfl⟩
  · refine ⟨liftParent (.reparent 1) (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.reparent _ 1 2 childRow secondParentRow 0 rfl rfl (by decide) rfl) rfl) trivial trivial) trivial trivial))
      rfl rfl ⟨trivial, trivial⟩ (by cases bad <;> rfl) (by cases bad <;> rfl) ?_, rfl, parentOrdinary bad rfl⟩
    intro i row read
    change (world (chosen merge)).dispatch.issues i = some row at read
    by_cases same : i = 1
    · subst i
      have identified : childRow = row := Option.some.inj read
      subst row
      exact ⟨changedChild, rfl, rfl, rfl⟩
    · exact ⟨row, by
        change put (world (chosen merge)).dispatch.issues 1 (some changedChild) i = some row
        simpa [put, same] using read, rfl, rfl⟩
  · omega

private def staleWrite (s : RuleRunner.State) : RuleRunner.State :=
  update s (.commitParentEffect duty) { engine s with parentEffects := put (engine s).parentEffects duty (some choice.choice) }
private def cancelWrite (s : RuleRunner.State) : RuleRunner.State :=
  update s (.cancelParentChoice duty) { engine s with cancelledChoices := put (engine s).cancelledChoices duty (some .childMoved) }

theorem movedParentExactFork (merge : OpaqueMerge.State) :
    let s := movedAfterDecision merge
    (engine s).decisions duty = some .takeWork ∧ (engine s).parentEffects duty = none ∧
    (world s).dispatch.parents 1 = some 2 ∧
    RuleRunner.Step Original s .dispatch (.fleet (edge (.cancelParentChoice duty))) (cancelWrite s) ∧
    (engine (cancelWrite s)).parentEffects duty = none ∧
    RuleRunner.Step staleParentRules s .dispatch (.fleet (edge (.commitParentEffect duty))) (staleWrite s) ∧
    (engine (staleWrite s)).parentEffects duty = some .takeWork := by
  let s := movedAfterDecision merge
  have moved : (world s).dispatch.parents child.issue ≠ some root.issue := by intro h; cases h
  have stale : ¬ duty.current (world s) := fun current => moved current.1
  refine ⟨rfl, rfl, rfl, ?_, rfl, ?_, rfl⟩
  · exact liftParent .cancel (.native (.base _ _ _ _ (.engine _ _ _ _
      (.cancelParentChoice _ duty .childMoved rfl stale moved rfl rfl) trivial trivial) trivial trivial))
      rfl rfl ⟨trivial, trivial⟩ rfl rfl (constantModes rfl)
  · exact liftParent .apply (.staleParentEffect _ duty choice rootRow changedChild rfl rfl rfl
      ⟨2, rfl, by decide⟩ rfl rfl rfl rfl (Or.inl rfl) (by change (1 : IssueId) ∉ [0]; simp)
      rfl rfl ⟨rfl, rfl⟩ rfl rfl (by decide))
      rfl rfl ⟨trivial, trivial⟩ rfl rfl (constantModes rfl)

def parentControlState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 8 then architectTapeState merge n
  else if n ≤ 18 then parentForkState merge (n - 8)
  else if bad then staleWrite (movedAfterDecision merge) else cancelWrite (movedAfterDecision merge)

def parentControlEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 8 then architectTapeEvent n
  else if n < 18 then parentForkEvent (n - 8)
  else .fleet (edge (if bad then .commitParentEffect duty else .cancelParentChoice duty))

def parentControlOwner (n : Nat) : Part :=
  if n < 8 then architectTapeOwner n
  else if n < 18 then parentForkOwner (n - 8)
  else .dispatch

def parentControlInput : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.dispatch (edge (.engine (.create 1))))
  | 9 => some (.dispatch (edge (.engine (.create 2))))
  | 14 => some (.dutyTaken (.parent duty) 3)
  | 15 => some (.agent (edge (.decide duty)))
  | 17 => some (.dispatch (edge (.engine (.reparented 1))))
  | _ => none

theorem parentControlStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 19) :
    ComposedStep (profile bad) (parentControlState merge bad n) {} (parentControlOwner n)
      (parentControlEvent bad n) none (parentControlState merge bad (n + 1)) {} := by
  by_cases launch : n < 8
  · have before : n ≤ 8 := by omega
    have after : n + 1 ≤ 8 := by omega
    simpa only [parentControlState, parentControlEvent, parentControlOwner, before, after, launch, ite_true, profileAgrees]
      using architectTapeStep merge (launchProfile bad) n launch
  · by_cases path : n < 18
    · have start : n ≤ 8 → n = 8 := by omega
      have ends : n ≤ 18 := by omega
      have endsNext : n + 1 ≤ 18 := by omega
      have beyond : ¬ n + 1 ≤ 8 := by omega
      have nextIndex : n + 1 - 8 = (n - 8) + 1 := by omega
      have known := parentForkPrefix merge bad (n - 8) (by omega)
      by_cases firstStep : n = 8
      · subst n
        exact known
      · have beyondHere : ¬ n ≤ 8 := fun before => firstStep (start before)
        simpa only [parentControlState, parentControlEvent, parentControlOwner, beyondHere, beyond, ends, endsNext,
          launch, path, ite_false, ite_true, nextIndex] using known
    · have exactIndex : n = 18 := by omega
      subst n
      cases bad
      · exact ⟨(movedParentExactFork merge).2.2.2.1, rfl, parentOrdinary false rfl⟩
      · exact ⟨(movedParentExactFork merge).2.2.2.2.2.1, rfl, parentOrdinary true rfl⟩

def parentPrefix (merge : OpaqueMerge.State) (bad : Bool) : FairContinuation.Prefix (profile bad) 19 :=
  { state := parentControlState merge bad
    sender := fun _ => {}
    owner := parentControlOwner
    event := parentControlEvent bad
    senderEvent := fun _ => none
    valid := parentControlStep merge bad }

#print axioms parentControlStep

#print axioms parentForkPrefix
#print axioms movedParentExactFork

end Engine.V7.Contracts.Proofs.R12a
