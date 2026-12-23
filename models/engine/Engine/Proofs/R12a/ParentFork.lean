import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R12a.StopContinuation
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.FiniteInputs

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

def parentForkRoot : EscalationKey := ⟨0, 0⟩
private abbrev root := parentForkRoot
private def child : EscalationKey := ⟨1, 0⟩
private def rootRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def childRow : Issue := { row := ⟨.todo, true, ⟨0, 0⟩⟩ }
private def secondParentRow : Issue := { row := ⟨.todo, false, ⟨0, 0⟩⟩ }
private def changedChild : Issue := { childRow with row := childRow.row.edit .todo false }
def movedDuty : ParentDutyKey := ⟨root, child, .childOverdue, 0⟩
private abbrev duty := movedDuty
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

def parentForkRules (bad : Bool) : Rules := if bad then staleParentRules else Original
private abbrev profile := parentForkRules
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

private def parentAnswered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  parentControlState merge bad 19

private def parentStopRequest : TerminalRequest := .stop root (.person 0) 0 3
private def parentStopReceipt : StopReceipt := ⟨root, .person 0, 1⟩

private def parentStopSubmitted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.submit (parentAnswered merge bad) 2 parentStopRequest

private noncomputable def parentStopCommitted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.commit (parentStopSubmitted merge bad) 2 root rootRow (.person 0)

private theorem parentStopSteps (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (profile bad) (parentAnswered merge bad) .agent
      (.fleet (.base (.terminal (.submit 2)))) (parentStopSubmitted merge bad) ∧
    RuleRunner.Step (profile bad) (parentStopSubmitted merge bad) .dispatch
      (.fleet (.base (.terminal (.answer 2)))) (parentStopCommitted merge bad) := by
  let s := parentAnswered merge bad
  have phase : StopContinuation.phaseRow s 2 root 0 := by
    cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rootRow, rfl, rfl, rfl⟩
  have actual := StopContinuation.terminalStopEdges (profile bad) s 2 root rootRow (.person 0) 3 {}
    (by cases bad <;> rfl) rfl (Or.inl rfl) rfl
    (by intro _ impossible; cases impossible) (by cases bad <;> rfl) (by cases bad <;> rfl) phase
    (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
    (by cases bad <;> rfl) (by cases bad <;> trivial)
  exact ⟨actual.1, actual.2.1⟩

private noncomputable def parentStopBuffered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := parentStopCommitted merge bad
  { s with native := s.native.ingest s.fleet.now (.stopFeed parentStopReceipt) }

private noncomputable def parentStopApplied (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := parentStopBuffered merge bad
  { s with fleet := NativeTiming.applyStop s.fleet ((profile bad).stopFromView s parentStopReceipt)
           gap := (profile bad).stopGap s
           native := { s.native with pendingInput := none } }

private theorem parentStopTaken (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (profile bad) (parentStopCommitted merge bad) .daemon
      (.ingress (.stopFeed parentStopReceipt)) (parentStopBuffered merge bad) ∧
    RuleRunner.Step (profile bad) (parentStopBuffered merge bad) .daemon
      (.applyStop parentStopReceipt) (parentStopApplied merge bad) :=
  ⟨.ingress _ _ (by cases bad <;> rfl), .applyStop _ _ rfl⟩

private def secondParentKey : EscalationKey := ⟨2, 0⟩

private noncomputable def stopWaitingFamily (s : RuleRunner.State) : Fleet.State :=
  let a := (fleet s).admission
  (fleet s).applyAdmission { a with world := (world s).stopFamily secondParentKey secondParentRow (.person 0) }

noncomputable def bothParentFamiliesStopped (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := parentStopApplied merge bad
  capture s (.base (.admission (.stopWaiting 2))) ((timed s).afterBase (.admission (.stopWaiting 2)) (stopWaitingFamily s))

/-- Once the fork has been observed, stop the architect's issue and the new
parent's family. The child is stopped through its actual new parent, not by
restoring its original parent link. -/
theorem parentNewFamilyStop (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (profile bad) (parentStopApplied merge bad) .dispatch
      (.fleet (.base (.admission (.stopWaiting 2)))) (bothParentFamiliesStopped merge bad) ∧
    (world (bothParentFamiliesStopped merge bad)).dispatch.parents 1 = some 2 ∧
    (world (bothParentFamiliesStopped merge bad)).dispatch.issues 1 =
      some (changedChild.withStop child (.person 0)) := by
  let s := parentStopApplied merge bad
  let t := bothParentFamiliesStopped merge bad
  let label : TimedFleet.Event := .base (.admission (.stopWaiting 2))
  have present : (world s).dispatch.issues 2 = some secondParentRow := by cases bad <;> rfl
  have family : Fleet.Step (fleet s) .dispatch (.admission (.stopWaiting 2)) (stopWaitingFamily s) :=
    .admission _ _ _ _ (.stopWaiting _ 2 secondParentRow (.person 0) present rfl rfl) trivial trivial
  have permits : (profile bad).permitsDrainFleet s label t.fleet := by
    have cfg : s.native.limits = some {} := by cases bad <;> rfl
    have mode : (profile bad).mode = .original := by cases bad <;> rfl
    simp only [RuleRunner.Rules.permitsDrainFleet, cfg, mode]
    refine ⟨StopContinuation.stopFramesModes (world s) secondParentKey secondParentRow (.person 0) present, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have step : RuleRunner.Step (profile bad) s .dispatch (.fleet label) t :=
    .fleet s (.native (.base _ _ _ _ family trivial trivial)) (by intro _ missing; cases bad <;> cases missing)
      (by cases bad <;> rfl) trivial (Or.inl (by cases bad <;> rfl))
      (by cases bad <;> exact ⟨trivial, trivial⟩) permits
  refine ⟨step, by cases bad <;> rfl, ?_⟩
  have childWasNotStopped : (world s).dispatch.issues 1 = some changedChild := by
    let w := world (parentStopSubmitted merge bad)
    have childLink : w.dispatch.parents 1 = some 2 := by cases bad <;> rfl
    have parentLink : w.dispatch.parents 2 = none := by cases bad <;> rfl
    have noAncestor : ¬ Descendant w.dispatch.parents 2 0 := by
      intro reaches
      cases reaches <;> simp_all
    have original : w.dispatch.issues 1 = some changedChild := by cases bad <;> rfl
    have independent : w.stopDescendant root.issue 1 = false := by
      change w.stopDescendant 0 1 = false
      simp [World.stopDescendant, childLink, noAncestor]
    change (w.stopFamily root rootRow (.person 0)).dispatch.issues 1 = _
    simp only [World.stopFamily, put, show (1 : IssueId) ≠ root.issue by decide, independent, Bool.false_eq_true,
      ite_false, original]
  exact (world s).stopFamilyCommitsChild secondParentKey secondParentRow changedChild (.person 0) 1
    (by decide) (by cases bad <;> rfl) childWasNotStopped (by decide)

#print axioms parentStopSteps
#print axioms parentStopTaken
#print axioms parentNewFamilyStop

private def parentReservation : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩

noncomputable def parentReleased (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.releaseReservation (bothParentFamiliesStopped merge bad) parentReservation

theorem parentStopSlotRelease (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (profile bad) (bothParentFamiliesStopped merge bad) .daemon
      (.fleet (.base (.admission (.release 3)))) (parentReleased merge bad) ∧
      (fleet (parentReleased merge bad)).occupied = [] := by
  let s := bothParentFamiliesStopped merge bad
  have stopped : (world s).dispatch.issues 0 = some (rootRow.withStop root (.person 0)) := by
    have saved : (world (parentStopApplied merge bad)).dispatch.issues 0 =
        some (rootRow.withStop root (.person 0)) := by cases bad <;> rfl
    change ((world (parentStopApplied merge bad)).stopFamily secondParentKey secondParentRow (.person 0)).dispatch.issues 0 = _
    have notDescendant : (world (parentStopApplied merge bad)).stopDescendant 2 0 = false := by cases bad <;> rfl
    simp [World.stopFamily, secondParentKey, put, notDescendant, saved]
  refine ⟨StopContinuation.releaseStoppedReservation (profile bad) s parentReservation
    (by cases bad <;> exact List.mem_cons_self ..) ⟨_, stopped, by decide⟩
    (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
    {} (by cases bad <;> rfl) (by cases bad <;> trivial) (by cases bad <;> rfl), ?_⟩
  cases bad <;> rfl

#print axioms parentStopSlotRelease

private def parentGrantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)

private noncomputable def parentServiceState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 19 then parentControlState merge bad n else
  match n with
  | 20 => parentStopSubmitted merge bad
  | 21 => parentStopCommitted merge bad
  | 22 => parentStopBuffered merge bad
  | 23 => parentStopApplied merge bad
  | 24 => bothParentFamiliesStopped merge bad
  | _ => parentReleased merge bad

private def parentServiceEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 19 then parentControlEvent bad n else
  match n with
  | 19 => .fleet (.base (.terminal (.submit 2)))
  | 20 => .fleet (.base (.terminal (.answer 2)))
  | 21 => .ingress (.stopFeed parentStopReceipt)
  | 22 => .applyStop parentStopReceipt
  | 23 => .fleet (.base (.admission (.stopWaiting 2)))
  | 24 => .fleet (.base (.admission (.release 3)))
  | _ => grantAndStopEvent (n - 25)

private def parentServiceOwner (n : Nat) : Part :=
  if n < 19 then parentControlOwner n else
  match n with
  | 19 => .agent
  | 20 | 23 => .dispatch
  | 21 | 22 | 24 => .daemon
  | _ => grantAndStopOwner (n - 25)

private def parentServiceTag (n : Nat) : Option RuleRunner.SenderAction :=
  if n < 25 then none else grantAndStopTag (n - 25)

private theorem parentReleaseFrame (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (late : 25 ≤ n) :
    parentServiceState merge bad n = parentReleased merge bad := by
  unfold parentServiceState
  rw [ite_eq_right (by omega)]
  split <;> first | rfl | omega

private theorem parentPostReplySteps (merge : OpaqueMerge.State) (bad : Bool) (n : Nat)
    (late : 25 ≤ n) (before : n < 31) :
    ComposedStep (profile bad) (parentServiceState merge bad n) (grantAndStop parentGrantReply (n - 25))
      (parentServiceOwner n) (parentServiceEvent bad n) (parentServiceTag n)
      (parentServiceState merge bad (n + 1)) (grantAndStop parentGrantReply (n + 1 - 25)) := by
  let s := parentReleased merge bad
  have actual := grantAndStopEdges (profile bad) s parentGrantReply
    (by cases bad <;> rfl)
    (by
      have present : (fleet s).grants 3 = some parentReservation := by cases bad <;> rfl
      intro absent
      cases present.symm.trans absent)
    (by
      have present : (fleet s).finalRequests 2 = some parentStopRequest := by cases bad <;> rfl
      intro absent
      cases present.symm.trans absent)
    (by cases bad <;> rfl) (by cases bad <;> rfl) (n - 25) (by omega)
  have owner : parentServiceOwner n = grantAndStopOwner (n - 25) := by
    unfold parentServiceOwner
    rw [ite_eq_right (by omega)]
    split <;> first | rfl | omega
  have label : parentServiceEvent bad n = grantAndStopEvent (n - 25) := by
    unfold parentServiceEvent
    rw [ite_eq_right (by omega)]
    split <;> first | rfl | omega
  rw [parentReleaseFrame merge bad n late, parentReleaseFrame merge bad (n + 1) (by omega), owner, label]
  simpa only [parentServiceTag, show ¬ n < 25 by omega, ite_false, show n + 1 - 25 = (n - 25) + 1 by omega]
    using actual

private def ParentServiceEdge (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : Prop :=
  ComposedStep (profile bad) (parentServiceState merge bad n) (grantAndStop parentGrantReply (n - 25))
    (parentServiceOwner n) (parentServiceEvent bad n) (parentServiceTag n)
    (parentServiceState merge bad (n + 1)) (grantAndStop parentGrantReply (n + 1 - 25))

private theorem parentServiceEarly (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 19) :
    ParentServiceEdge merge bad n := by
  have start : parentServiceState merge bad n = parentControlState merge bad n := ite_eq_left (by omega)
  have finish : parentServiceState merge bad (n + 1) = parentControlState merge bad (n + 1) :=
    ite_eq_left (by omega)
  have own : parentServiceOwner n = parentControlOwner n := ite_eq_left early
  have label : parentServiceEvent bad n = parentControlEvent bad n := ite_eq_left early
  have tag : parentServiceTag n = none := ite_eq_left (by omega)
  have senderStart : n - 25 = 0 := by omega
  have senderFinish : n + 1 - 25 = 0 := by omega
  unfold ParentServiceEdge
  rw [start, finish, own, label, tag, senderStart, senderFinish]
  exact parentControlStep merge bad n early

private theorem parentServiceCleanup (merge : OpaqueMerge.State) (bad : Bool) (n : Nat)
    (lower : 19 ≤ n) (upper : n < 25) : ParentServiceEdge merge bad n := by
  have index : n = 19 ∨ n = 20 ∨ n = 21 ∨ n = 22 ∨ n = 23 ∨ n = 24 := by omega
  rcases index with atN | atN | atN | atN | atN | atN <;> subst n
  · exact ⟨(parentStopSteps merge bad).1, rfl, parentOrdinary bad (by cases bad <;> rfl)⟩
  · exact ⟨(parentStopSteps merge bad).2, rfl, parentOrdinary bad (by cases bad <;> rfl)⟩
  · exact ⟨(parentStopTaken merge bad).1, rfl, parentOrdinary bad (by cases bad <;> rfl)⟩
  · cases bad <;> exact ⟨(parentStopTaken merge _).2, rfl, Or.inr (Or.inr ⟨.stopFeed parentStopReceipt, rfl, rfl⟩)⟩
  · exact ⟨(parentNewFamilyStop merge bad).1, rfl, parentOrdinary bad rfl⟩
  · exact ⟨(parentStopSlotRelease merge bad).1, rfl, parentOrdinary bad rfl⟩

private theorem parentServiceStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 31) :
    ParentServiceEdge merge bad n := by
  if early : n < 19 then exact parentServiceEarly merge bad n early
  else if late : 25 ≤ n then exact parentPostReplySteps merge bad n late before
  else exact parentServiceCleanup merge bad n (by omega) (by omega)

noncomputable def parentServicePrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (profile bad) 31 where
  state := parentServiceState merge bad
  sender n := grantAndStop parentGrantReply (n - 25)
  owner := parentServiceOwner
  event := parentServiceEvent bad
  senderEvent := parentServiceTag
  valid := parentServiceStep merge bad

def parentServiceScript : Nat → Option Input
  | 19 => some (.agent (.base (.terminal (.submit 2))))
  | 21 => some (.stopFeed parentStopReceipt)
  | 23 => some (.dispatch (.base (.admission (.stopWaiting 2))))
  | 26 => some (.senderAccepted (.grant 3))
  | 29 => some (.senderAccepted (.terminal 2))
  | 32 => some (.senderAccepted (.parent duty))
  | n => parentControlInput n

#print axioms parentServicePrefix

private def parentPairDone : RuleRunner.SenderState := grantAndStop parentGrantReply 6
private def parentPayload : RuleRunner.ReplyPayload := .parentCommitted record

private def parentAllSender (n : Nat) : RuleRunner.SenderState :=
  if n ≤ 31 then grantAndStop parentGrantReply (n - 25) else
  match n with
  | 32 => replyOffered parentPairDone (.parent duty)
  | 33 => replyArrived parentPairDone (.parent duty)
  | _ => replySettled parentPairDone (.parent duty) parentPayload

def parentSettledSender : RuleRunner.SenderState := parentAllSender 34

theorem parentSenderCleared (req : RuleRunner.RequestRef) :
    parentSettledSender.offered req = none ∧ parentSettledSender.arrived req = none ∧
      parentSettledSender.expired req = none := by
  obtain ⟨offered, arrived, expired⟩ := grantAndStopClear parentGrantReply req
  by_cases same : req = .parent duty
  · subst req
    exact ⟨rfl, rfl, rfl⟩
  · change (replySettled parentPairDone (.parent duty) parentPayload).offered req = none ∧
      (replySettled parentPairDone (.parent duty) parentPayload).arrived req = none ∧
      (replySettled parentPairDone (.parent duty) parentPayload).expired req = none
    simpa [replySettled, replyArrived, replyOffered, put, same, parentPairDone] using (And.intro offered ⟨arrived, expired⟩)

theorem parentSenderReplies :
    parentSettledSender.reply (.grant 3) ≠ none ∧ parentSettledSender.reply (.terminal 2) ≠ none ∧
      parentSettledSender.reply (.parent duty) ≠ none := by
  refine ⟨?_, ?_, ?_⟩ <;> intro missing <;> cases missing

#print axioms parentSenderCleared
#print axioms parentSenderReplies

private def parentAllTag (n : Nat) : Option RuleRunner.SenderAction :=
  if n < 31 then parentServiceTag n else
  match n with
  | 31 => some (.offer (.parent duty))
  | 32 => some (.arrive (.parent duty))
  | 33 => some (.receive (.parent duty))
  | _ => none

private def parentAllEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 31 then parentServiceEvent bad n else (parentAllTag n).elim (.fleet .tick) .sender

private def parentAllOwner (n : Nat) : Part :=
  if n < 31 then parentServiceOwner n else if n = 31 then .dispatch else .daemon

private theorem parentAllStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 34) :
    ComposedStep (profile bad) (parentServiceState merge bad n) (parentAllSender n) (parentAllOwner n)
      (parentAllEvent bad n) (parentAllTag n) (parentServiceState merge bad (n + 1)) (parentAllSender (n + 1)) := by
  by_cases early : n < 31
  · simpa only [ParentServiceEdge, parentAllSender, parentAllOwner, parentAllEvent, parentAllTag, early, show n ≤ 31 by omega,
      show n + 1 ≤ 31 by omega, ite_true] using parentServiceStep merge bad n early
  · let s := parentReleased merge bad
    have frame : parentServiceState merge bad n = s := parentReleaseFrame merge bad n (by omega)
    have next : parentServiceState merge bad (n + 1) = s := parentReleaseFrame merge bad (n + 1) (by omega)
    rw [frame, next]
    obtain ⟨offer, arrive, receive⟩ :=
      settleNativeReplyEdges (profile bad) s parentPairDone (.parent duty) parentPayload
        (by cases bad <;> rfl) (by intro _ contra; cases contra)
        (by
          have present : (fleet s).engine.pending duty = some record := by cases bad <;> rfl
          intro absent
          cases present.symm.trans absent)
        (by cases bad <;> rfl) rfl rfl rfl
    have sample : n = 31 ∨ n = 32 ∨ n = 33 := by omega
    rcases sample with same | same | same <;> subst n
    · exact offer
    · exact arrive
    · exact receive

noncomputable def parentSettledPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (profile bad) 34 where
  state := parentServiceState merge bad
  sender := parentAllSender
  owner := parentAllOwner
  event := parentAllEvent bad
  senderEvent := parentAllTag
  valid := parentAllStep merge bad

#print axioms parentSettledPrefix

theorem parentReleasedAttempts (merge : OpaqueMerge.State) (bad : Bool) (id : SessionId) :
    (world (parentReleased merge bad)).daemon.attempts id =
      if id = 3 then some ⟨root, .architect, .ended⟩ else none := by
  have registered : (world (parentStopCommitted merge bad)).daemon.attempts id =
      if id = 3 then some ⟨root, .architect, .running⟩ else none := by
    cases bad
    all_goals
      change (if id = 3 then some (⟨root, .architect, .running⟩ : Attempt) else
        if id = 3 then some (⟨root, .architect, .pending⟩ : Attempt) else none) = _
      by_cases exactId : id = 3 <;> simp [exactId]
  have stop : (profile bad).stopFromView (parentStopBuffered merge bad) parentStopReceipt = parentStopReceipt := by
    cases bad <;> rfl
  change (NativeTiming.applyStop (parentStopCommitted merge bad).fleet
    ((profile bad).stopFromView (parentStopBuffered merge bad) parentStopReceipt)).fleet.engine.world.daemon.attempts id = _
  rw [stop]
  change ((world (parentStopCommitted merge bad)).daemon.attempts id).map (fun a =>
    if NativeTiming.retires parentStopReceipt a then { a with phase := .ended } else a) = _
  rw [registered]
  by_cases atId : id = 3 <;> simp [atId, NativeTiming.retires, parentStopReceipt, parentForkRoot]

noncomputable def parentTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (profile bad) where
  state n := StopContinuation.clockSample (parentReleased merge bad) (1 + n)
  sender _ := parentAllSender 34
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    have noWorker {id a} (known : (world (parentReleased merge bad)).daemon.attempts id = some a)
        (worker : a.role = .worker) (_ : a.phase = .running) : False := by
      rw [parentReleasedAttempts] at known
      split at known
      · cases (congrArg Attempt.role (Option.some.inj known)).trans worker
      · cases known
    simpa only [Nat.not_lt_zero, ite_false, Nat.add_assoc] using StopContinuation.unstampedClockTick (profile bad)
      (parentReleased merge bad) (1 + n) (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
      {} (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl) (fun _ _ => noWorker)
      (parentAllSender 34)

noncomputable def parentRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (profile bad) :=
  (parentSettledPrefix merge bad).join (parentTail merge bad) rfl (by cases bad <;> rfl) rfl

#print axioms parentReleasedAttempts
#print axioms parentRun

private def ParentPoint (bad : Bool) (n : Nat) : Prop :=
  FiniteInputs.WirePoint parentServiceScript n (parentServiceOwner n)
    (parentServiceEvent bad n) (parentServiceTag n)

local macro "check_parent_fields" : tactic =>
  `(tactic| simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    FiniteInputs.launchVerdictLabel, nativeInputAt, Input.isNativeIntake, DispatchCommand,
    parentServiceScript, parentControlInput, edge])

local macro "parent_sample" name:ident index:num "(" part:term ")" "(" label:term ")" "(" tag:term ")" : command =>
  `(set_option linter.unusedSimpArgs false in
    private theorem $name (bad : Bool) : ParentPoint bad $index := by
      change FiniteInputs.WirePoint parentServiceScript $index $part $label $tag
      constructor <;> check_parent_fields
      all_goals first
      | exact ⟨6, by decide, rfl⟩
      | (intro entry typed listed; cases entry <;> simp_all [Input.isNativeIntake]))

parent_sample wire0 0 (.dispatch) (.fleet (.base (.engine (.engine (.create 0))))) (none)
parent_sample wire1 1 (.dispatch) (.eligibility RuleRunner.grantLaunchVerdict) (none)
parent_sample wire2 2 (.daemon) (.fleet (.base (.admission (.reserve 3)))) (none)
parent_sample wire3 3 (.dispatch) (.fleet (.base (.admission (.reply 3)))) (none)
parent_sample wire4 4 (.daemon) (.fleet (.start root 3)) (none)
parent_sample wire5 5 (.daemon) (.fleet (.send 3)) (none)
parent_sample wire6 6 (.daemon) (.ingress (.ready 3)) (none)
parent_sample wire7 7 (.daemon) (.acceptReady 3) (none)
parent_sample wire8 8 (.dispatch) (.fleet (edge (.engine (.create 1)))) (none)
parent_sample wire9 9 (.dispatch) (.fleet (edge (.engine (.create 2)))) (none)
parent_sample wire10 10 (.daemon) (.fleet (edge (.eligibleChild child))) (none)
parent_sample wire11 11 (.daemon) (.fleet .tick) (none)
parent_sample wire12 12 (.daemon) (.fleet (edge (.enqueue duty))) (none)
parent_sample wire13 13 (.dispatch) (.fleet (edge (.commit duty))) (none)
parent_sample wire14 14 (.daemon) (.dutyInput (.parent duty) 3) (none)
parent_sample wire15 15 (.agent) (.fleet (edge (.decide duty))) (none)
parent_sample wire16 16 (.dispatch) (.fleet (edge (.commitParentChoice duty))) (none)
parent_sample wire17 17 (.dispatch) (.fleet (edge (.engine (.reparented 1)))) (none)

set_option linter.unusedSimpArgs false in
private theorem wire18 (bad : Bool) : ParentPoint bad 18 := by
  cases bad
  · change FiniteInputs.WirePoint parentServiceScript 18 .dispatch (.fleet (edge (.cancelParentChoice duty))) none
    constructor <;> check_parent_fields
  · change FiniteInputs.WirePoint parentServiceScript 18 .dispatch (.fleet (edge (.commitParentEffect duty))) none
    constructor <;> check_parent_fields

parent_sample wire19 19 (.agent) (.fleet (.base (.terminal (.submit 2)))) (none)
parent_sample wire20 20 (.dispatch) (.fleet (.base (.terminal (.answer 2)))) (none)
parent_sample wire21 21 (.daemon) (.ingress (.stopFeed parentStopReceipt)) (none)
parent_sample wire22 22 (.daemon) (.applyStop parentStopReceipt) (none)
parent_sample wire23 23 (.dispatch) (.fleet (.base (.admission (.stopWaiting 2)))) (none)
parent_sample wire24 24 (.daemon) (.fleet (.base (.admission (.release 3)))) (none)
parent_sample wire25 25 (.dispatch) (.sender (.offer (.grant 3))) (some (.offer (.grant 3)))
parent_sample wire26 26 (.daemon) (.sender (.arrive (.grant 3))) (some (.arrive (.grant 3)))
parent_sample wire27 27 (.daemon) (.sender (.receive (.grant 3))) (some (.receive (.grant 3)))
parent_sample wire28 28 (.dispatch) (.sender (.offer (.terminal 2))) (some (.offer (.terminal 2)))
parent_sample wire29 29 (.agent) (.sender (.arrive (.terminal 2))) (some (.arrive (.terminal 2)))
parent_sample wire30 30 (.agent) (.sender (.receive (.terminal 2))) (some (.receive (.terminal 2)))

private theorem parentWireLaunch (bad : Bool) (n : Nat) (early : n < 8) : ParentPoint bad n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact wire0 bad
  · exact wire1 bad
  · exact wire2 bad
  · exact wire3 bad
  · exact wire4 bad
  · exact wire5 bad
  · exact wire6 bad
  · exact wire7 bad
  · exfalso; omega

private theorem parentWireDecision (bad : Bool) (n : Nat) (early : n < 8) : ParentPoint bad (n + 8) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact wire8 bad
  · exact wire9 bad
  · exact wire10 bad
  · exact wire11 bad
  · exact wire12 bad
  · exact wire13 bad
  · exact wire14 bad
  · exact wire15 bad
  · exfalso; omega

private theorem parentWireStop (bad : Bool) (n : Nat) (early : n < 8) : ParentPoint bad (n + 16) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact wire16 bad
  · exact wire17 bad
  · exact wire18 bad
  · exact wire19 bad
  · exact wire20 bad
  · exact wire21 bad
  · exact wire22 bad
  · exact wire23 bad
  · exfalso; omega

private theorem parentWireSettle (bad : Bool) (n : Nat) (early : n < 7) : ParentPoint bad (n + 24) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n
  · exact wire24 bad
  · exact wire25 bad
  · exact wire26 bad
  · exact wire27 bad
  · exact wire28 bad
  · exact wire29 bad
  · exact wire30 bad
  · exfalso; omega

private theorem parentWirePrefix (bad : Bool) (n : Nat) (early : n < 31) : ParentPoint bad n := by
  if one : n < 8 then exact parentWireLaunch bad n one
  else if two : n < 16 then
    have same : n - 8 + 8 = n := by omega
    rw [← same]
    exact parentWireDecision bad (n - 8) (by omega)
  else if three : n < 24 then
    have same : n - 16 + 16 = n := by omega
    rw [← same]
    exact parentWireStop bad (n - 16) (by omega)
  else
    have same : n - 24 + 24 = n := by omega
    rw [← same]
    exact parentWireSettle bad (n - 24) (by omega)

private theorem parentWireRun (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 34) :
    (parentRun merge bad).owner n = parentAllOwner n ∧
    (parentRun merge bad).event n = parentAllEvent bad n ∧
    (parentRun merge bad).senderEvent n = parentAllTag n :=
  ((parentSettledPrefix merge bad).joinBefore (parentTail merge bad) rfl (by cases bad <;> rfl) rfl).2 n early

private theorem parentWireTail (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (after : 34 ≤ n) :
    (parentRun merge bad).owner n = .daemon ∧ (parentRun merge bad).event n = .fleet .tick ∧
    (parentRun merge bad).senderEvent n = none := by
  have sample : n = 34 + (n - 34) := by omega
  rw [sample]
  simp [parentRun, parentTail]

private theorem parentQuietScript (n : Nat) (after : 34 ≤ n) : parentServiceScript n = none := by
  have sample : n = (n - 34) + 34 := by omega
  rw [sample]
  rfl

def parentServiceInput : InputTrace := FiniteInputs.input parentServiceScript {}

private theorem parentServiceFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (parentRun merge bad) parentServiceInput := by
  apply FiniteInputs.wireFits _ _ _ (by cases bad <;> rfl)
  intro n
  by_cases early : n < 34
  · obtain ⟨p, e, tag⟩ := parentWireRun merge bad n early
    rw [p, e, tag]
    by_cases previous : n < 31
    · simpa only [ParentPoint, parentAllOwner, parentAllEvent, parentAllTag, previous, ite_true]
        using parentWirePrefix bad n previous
    · have sample : n = 31 ∨ n = 32 ∨ n = 33 := by omega
      rcases sample with same | same | same <;> subst n <;> constructor <;>
        simp [parentServiceScript, parentControlInput, parentAllOwner, parentAllEvent, parentAllTag,
          timedEvent, RuleRunner.Event.capturedFleet, nativeInputAt, Input.isNativeIntake]
      all_goals rintro entry typed rfl; exact typed
  · obtain ⟨p, e, tag⟩ := parentWireTail merge bad n (by omega)
    rw [p, e, tag]
    exact FiniteInputs.tickPoint _ (parentQuietScript n (by omega))

private theorem parentReadyIndex {n id : Nat} (listed : parentServiceScript n = some (.ready id)) : n = 6 ∧ id = 3 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;> exact ⟨rfl, rfl⟩

private theorem parentStopIndex {n : Nat} {stop : StopReceipt} (listed : parentServiceScript n = some (.stopFeed stop)) :
    n = 21 ∧ stop = parentStopReceipt := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> cases listed <;> exact ⟨rfl, rfl⟩

private theorem parentSenderIndex {n : Nat} {req : RuleRunner.RequestRef}
    (listed : parentServiceScript n = some (.senderAccepted req)) :
    (n = 26 ∧ req = .grant 3) ∨ (n = 29 ∧ req = .terminal 2) ∨ (n = 32 ∧ req = .parent duty) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases listed <;> first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr (Or.inl ⟨rfl, rfl⟩) | exact Or.inr (Or.inr ⟨rfl, rfl⟩)

theorem parentCausal (merge : OpaqueMerge.State) (bad : Bool) : CausalInputs (parentRun merge bad) parentServiceInput := by
  have fitted := parentServiceFits merge bad
  refine ⟨fitted, ?_, ?_, ?_⟩
  · intro n id received
    have listed := (fitted.2.1 n id).mpr received
    change (FiniteInputs.input parentServiceScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    obtain ⟨rfl, rfl⟩ := parentReadyIndex listed
    exact ⟨5, by decide, root, by cases bad <;> exact ⟨rfl, rfl, rfl⟩⟩
  · intro n stop received
    have listed := (fitted.2.2.1 n stop).mpr received
    change (FiniteInputs.input parentServiceScript {}).at n = _ at listed
    rw [FiniteInputs.atInput] at listed
    obtain ⟨rfl, rfl⟩ := parentStopIndex listed
    refine ⟨20, by decide, ?_⟩
    cases bad <;> exact ⟨rfl, rootRow, rootRow.withStop root (.person 0), rfl, rfl, rfl,
      (by intro impossible; cases impossible), rfl, rfl⟩
  · intro n req received
    change (FiniteInputs.input parentServiceScript {}).at n = _ at received
    rw [FiniteInputs.atInput] at received
    rcases parentSenderIndex received with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨4, by decide, ?_⟩
      have present : RuleRunner.DurableReply ((parentRun merge bad).state 4) (.grant 3) = some parentGrantReply := by
        cases bad <;> rfl
      intro absent
      cases present.symm.trans absent
    · refine ⟨21, by decide, ?_⟩
      have present : RuleRunner.DurableReply ((parentRun merge bad).state 21) (.terminal 2) =
          some (.terminal .committed) := by cases bad <;> rfl
      intro absent
      cases present.symm.trans absent
    · refine ⟨15, by decide, ?_⟩
      have present : RuleRunner.DurableReply ((parentRun merge bad).state 15) (.parent duty) = some parentPayload := by
        cases bad <;> rfl
      intro absent
      cases present.symm.trans absent

#print axioms parentCausal

private theorem parentCutUnchanged (merge : OpaqueMerge.State) (n : Nat) (before : n ≤ 18) :
    parentServiceState merge false n = parentServiceState merge true n := by
  have service : n ≤ 19 := by omega
  simp only [parentServiceState, parentControlState, service, before, ite_true]

theorem parentMatchedPrefix (merge : OpaqueMerge.State) :
    (∀ n ≤ 18, (parentRun merge false).state n = (parentRun merge true).state n ∧
      (parentRun merge false).sender n = (parentRun merge true).sender n) ∧
    (∀ n < 18, (parentRun merge false).owner n = (parentRun merge true).owner n ∧
      (parentRun merge false).event n = (parentRun merge true).event n ∧
      (parentRun merge false).senderEvent n = (parentRun merge true).senderEvent n) := by
  have good := (parentSettledPrefix merge false).joinBefore (parentTail merge false) rfl rfl rfl
  have bad := (parentSettledPrefix merge true).joinBefore (parentTail merge true) rfl rfl rfl
  constructor
  · intro n bound
    obtain ⟨stateA, senderA⟩ := good.1 n (by omega)
    obtain ⟨stateB, senderB⟩ := bad.1 n (by omega)
    exact ⟨stateA.trans ((parentCutUnchanged merge n bound).trans stateB.symm), senderA.trans senderB.symm⟩
  · intro n bound
    obtain ⟨partA, eventA, tagA⟩ := good.2 n (by omega)
    obtain ⟨partB, eventB, tagB⟩ := bad.2 n (by omega)
    have same : parentAllEvent false n = parentAllEvent true n := by
      have first (bad : Bool) : parentAllEvent bad n = parentServiceEvent bad n := ite_eq_left (by omega)
      have second (bad : Bool) : parentServiceEvent bad n = parentControlEvent bad n := ite_eq_left (by omega)
      have third (bad : Bool) : parentControlEvent bad n =
          (if n < 8 then architectTapeEvent n else parentForkEvent (n - 8)) := by
        simp only [parentControlEvent, bound, ite_true]
      exact (first false).trans ((second false).trans ((third false).trans
        ((third true).symm.trans ((second true).symm.trans (first true).symm))))
    exact ⟨partA.trans partB.symm, eventA.trans (same.trans eventB.symm), tagA.trans tagB.symm⟩

theorem parentBoots (merge : OpaqueMerge.State) (bad : Bool) : Boots (parentRun merge bad) := by
  cases bad <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  all_goals intro _ impossible; cases impossible

theorem staleParentBreaksRobustness (merge : OpaqueMerge.State) :
    ¬ robustness (parentRun merge true) (project (parentRun merge true) parentServiceInput) := by
  intro robust
  have current := (robust.2.2.2.2 18 duty).1
    (Or.inr (Or.inr (by intro noWrite; cases noWrite)))
  have moved := current.1
  cases moved

#print axioms parentMatchedPrefix
#print axioms parentBoots
#print axioms staleParentBreaksRobustness

private theorem stoppedParentRowAt (merge : OpaqueMerge.State) (bad : Bool) :
    (world (parentReleased merge bad)).dispatch.issues 2 =
      some (secondParentRow.withStop secondParentKey (.person 0)) := by
  change ((world (parentStopApplied merge bad)).stopFamily secondParentKey secondParentRow (.person 0)).dispatch.issues 2 = _
  simp [World.stopFamily, put, secondParentKey]

private theorem noOtherParentRow (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId)
    (offRoot : i ≠ 0) (offChild : i ≠ 1) (offParent : i ≠ 2) :
    (world (parentReleased merge bad)).dispatch.issues i = none := by
  let w := world (parentStopSubmitted merge bad)
  have empty : w.dispatch.issues i = none := by
    cases bad
    all_goals
      change put (put (put (put (put (fun _ => none) 0 _) 0 _) 1 _) 2 _) 1 _ i = none
      simp [put, offRoot, offChild, offParent]
  have first : (w.stopFamily root rootRow (.person 0)).dispatch.issues i = none := by
    simp [World.stopFamily, put, parentForkRoot, offRoot, empty]
  let v := w.stopFamily root rootRow (.person 0)
  change (v.stopFamily secondParentKey secondParentRow (.person 0)).dispatch.issues i = _
  have emptyV : v.dispatch.issues i = none := first
  change put (fun j =>
      if v.stopDescendant secondParentKey.issue j then
        (v.dispatch.issues j).map fun x => if x.row.status = .done then x else x.withStop (x.key j) (.person 0)
      else v.dispatch.issues j) secondParentKey.issue (some (secondParentRow.withStop secondParentKey (.person 0))) i = none
  simp [put, show i ≠ secondParentKey.issue from offParent, emptyV]

private theorem stoppedRootAt (merge : OpaqueMerge.State) (bad : Bool) :
    (world (parentReleased merge bad)).dispatch.issues 0 = some (rootRow.withStop root (.person 0)) := by
  let w := world (parentStopApplied merge bad)
  have rootStopped : w.dispatch.issues 0 = some (rootRow.withStop root (.person 0)) := by cases bad <;> rfl
  have noLink : w.dispatch.parents 0 = none := by cases bad <;> rfl
  have notDescendant : w.stopDescendant 2 0 = false := by simp [World.stopDescendant, noLink]
  change (w.stopFamily secondParentKey secondParentRow (.person 0)).dispatch.issues 0 = _
  simp [World.stopFamily, put, secondParentKey, notDescendant, rootStopped]

private theorem parentReleasedRowsBacklog (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (x : Issue)
    (found : (world (parentReleased merge bad)).dispatch.issues i = some x) : x.row.status = .backlog := by
  by_cases atRoot : i = 0
  · subst i
    rw [stoppedRootAt] at found
    cases Option.some.inj found
    rfl
  by_cases atChild : i = 1
  · subst i
    have stopped : (world (parentReleased merge bad)).dispatch.issues 1 =
        some (changedChild.withStop child (.person 0)) := (parentNewFamilyStop merge bad).2.2
    rw [stopped] at found
    cases Option.some.inj found
    rfl
  by_cases atParent : i = 2
  · subst i
    rw [stoppedParentRowAt] at found
    cases Option.some.inj found
    rfl
  · rw [noOtherParentRow merge bad i atRoot atChild atParent] at found
    cases found

theorem parentReleasedRowsInactive (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (x : Issue)
    (found : (world (parentReleased merge bad)).dispatch.issues i = some x) : ¬ x.active := by
  have stopped := parentReleasedRowsBacklog merge bad i x found
  simp [Issue.active, stopped]

theorem parentReleasedNoCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (x : Issue)
    (route : Admission.Route) : ¬ (fleet (parentReleased merge bad)).admission.candidate i x route := by
  rintro ⟨⟨found, _, _⟩, eligible, _⟩
  have stopped := parentReleasedRowsBacklog merge bad i x found
  cases route <;> simp_all [Admission.Issue.route, Issue.active]

#print axioms parentReleasedRowsInactive
#print axioms parentReleasedNoCandidate

theorem parentReleasedNotCurrent (merge : OpaqueMerge.State) (bad : Bool) (k : ParentDutyKey) :
    ¬ k.current (world (parentReleased merge bad)) := by
  rintro ⟨_, parent, _, found, _, _, _, live, _⟩
  exact parentReleasedRowsInactive merge bad _ parent found live

private theorem resolvedParentEnvelope (merge : OpaqueMerge.State) (bad : Bool) (k : ParentDutyKey)
    (recorded : (engine (parentReleased merge bad)).pending k ≠ none) : k = duty := by
  have pending : (engine (parentReleased merge bad)).pending k = put (fun _ => none) duty (some record) k := by
    cases bad <;> rfl
  by_cases exactKey : k = duty
  · exact exactKey
  · exact (recorded (by simp [pending, put, exactKey])).elim

theorem parentReleasedNoStaleRefusal (merge : OpaqueMerge.State) (bad : Bool) (k : ParentDutyKey)
    (recorded : (engine (parentReleased merge bad)).pending k ≠ none) :
    (engine (parentReleased merge bad)).owed k ≠ none := by
  rw [resolvedParentEnvelope merge bad k recorded]
  cases bad <;> intro missing <;> cases missing

theorem parentReleasedNoCancellation (merge : OpaqueMerge.State) (bad : Bool) (k : ParentDutyKey)
    (owed : ((engine (parentReleased merge bad)).owed k).isSome)
    (unapplied : (engine (parentReleased merge bad)).parentEffects k = none)
    (uncancelled : (engine (parentReleased merge bad)).cancelledChoices k = none) : False := by
  have table : (engine (parentReleased merge bad)).owed k = put (fun _ => none) duty (some record) k := by
    cases bad <;> rfl
  by_cases exactKey : k = duty
  · subst k
    cases bad
    · cases uncancelled
    · cases unapplied
  · simp [table, put, exactKey] at owed

#print axioms parentReleasedNotCurrent
#print axioms parentReleasedNoStaleRefusal
#print axioms parentReleasedNoCancellation

private theorem parentLaunchRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (bound : n < 8) :
    (fleet (parentServiceState merge bad n)).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | omega

private theorem parentDecisionRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (bound : n < 8) :
    (fleet (parentServiceState merge bad (n + 8))).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | omega

private theorem parentCleanupRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (bound : n < 9) :
    (fleet (parentServiceState merge bad (n + 16))).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | omega

theorem parentCarry (merge : OpaqueMerge.State) (bad : Bool) : (parentSettledPrefix merge bad).ReleaseCarry := by
  intro n before episode active _
  have idle : (fleet (parentServiceState merge bad n)).release = .ready 0 := by
    if launch : n < 8 then exact parentLaunchRelease merge bad n launch
    else if decision : n < 16 then
      have sample : n - 8 + 8 = n := by omega
      rw [← sample]
      exact parentDecisionRelease merge bad (n - 8) (by omega)
    else if cleanup : n < 25 then
      have sample : n - 16 + 16 = n := by omega
      rw [← sample]
      exact parentCleanupRelease merge bad (n - 16) (by omega)
    else
      rw [parentReleaseFrame merge bad n (by omega)]
      cases bad <;> rfl
  change (fleet (parentServiceState merge bad n)).release = .active episode at active
  rw [idle] at active
  cases active

#print axioms parentCarry

theorem noParentChoiceAfterStop (merge : OpaqueMerge.State) (bad : Bool) (key : EscalationKey) (since : Nat) :
    ¬ (parentReleased merge bad).native.choice.candidate key since := by
  intro candidate
  have idle : NativeChoice.idleScope (parentReleased merge bad).fleet key := by
    cases bad
    all_goals
      change (NativeChoice.State.capture (bothParentFamiliesStopped merge _).native.choice
        (bothParentFamiliesStopped merge _).fleet (parentReleased merge _).fleet).candidate key since at candidate
      rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
      · exact idle
      · exact ready.1
  obtain ⟨_, member, _⟩ := idle.2.1
  rw [(parentStopSlotRelease merge bad).2] at member
  exact List.not_mem_nil member

#print axioms noParentChoiceAfterStop

end Engine.V7.Contracts.Proofs.R12a
