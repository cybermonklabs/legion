import Engine.Historical.AdmissionQueueV6
import Engine.CloseSafety

namespace Engine.V6

inductive ReleaseState where
  | ready | active (episode : Nat)
  deriving DecidableEq, Repr

inductive CapacityAct where
  | park (issue : IssueId)
  deriving DecidableEq, Repr

inductive RecoveryAct where
  | reactivate | park
  deriving DecidableEq, Repr

inductive ChildDisposition where
  | park (issue : IssueId) | keepWaiting (resumeAt : Nat)
  deriving DecidableEq, Repr

def ChildDisposition.valid (s : World) (now : Nat) : ChildDisposition → Prop
  | .park i => i ∈ s.daemon.slots ∧ ∃ x, s.dispatch.issues i = some x ∧ x.active
  | .keepWaiting deadline => now < deadline


structure Fleet where
  world : World
  capacity : Nat
  queue : AdmissionQueue := {}
  release : ReleaseState := .ready
  lastRelease : Nat := 0
  capacityRule : Bool := true
  capacityActs : Table Nat CapacityAct := fun _ => none
  capacityQuestions : Table Nat Nat := fun _ => none
  recoveryActs : Table EscalationKey RecoveryAct := fun _ => none
  childNotices : Table IssueId Nat := fun _ => none
  childDecisions : Table (IssueId × Nat) ChildDisposition := fun _ => none

inductive FleetEvent where
  | engine (event : Event) | eligible (issue : IssueId)
  | releaseBegan (episode : Nat) | releaseFinished (episode : Nat)
  | capacityAct (episode : Nat)
  | askForSlots (episode : Nat) | decideRecovery (key : EscalationKey)
  | childOverdue (child : IssueId) | childCapacityDecided (child : IssueId) (episode : Nat)
  deriving DecidableEq, Repr

def Fleet.owesCapacity (s : Fleet) (episode : Nat) : Prop :=
  episode ∈ s.world.daemon.deadlock.notices ∧ s.capacityActs episode = none

def Fleet.owesRecovery (s : Fleet) (key : EscalationKey) : Prop :=
  key ∈ s.world.daemon.exhausted ∧ s.recoveryActs key = none

def Fleet.nextChildNotice (s : Fleet) (child : IssueId) (now : Nat) : Option Nat :=
  match s.childNotices child with
  | none => some 0
  | some old =>
    match s.childDecisions (child, old) with
    | some (.keepWaiting deadline) => if deadline ≤ now then some (old + 1) else none
    | _ => none

def Fleet.owesChildCapacity (s : Fleet) (child : IssueId) (episode : Nat) : Prop :=
  s.childNotices child = some episode ∧ s.childDecisions (child, episode) = none

def Event.startPath : Event → Bool
  | .reserve _ | .intent .. | .sendStart _ => true
  | _ => false

def Event.reservation : Event → Bool
  | .reserve _ => true
  | _ => false

def Event.capacitySample : Event → Bool
  | .sampleDeadlock _ => true
  | _ => false

inductive FleetMove : Fleet → Part → FleetEvent → Fleet → Prop where
  | engine (s : Fleet) (p : Part) (e : Event) (after : World)
      (step : Move s.world p e after) (notReserve : e.reservation = false)
      (release : e.startPath = true → s.release = .ready)
      (notice : e.capacitySample = true → s.capacityRule = true)
      (currentCapacity : ∀ n, e = .sampleDeadlock n → n = s.capacity)
      (notPersonWait : ∀ i id x, e = .intent i id →
        s.world.dispatch.issues i = some x → ¬ s.world.openPersonWait (x.key i)) :
      FleetMove s p (.engine e) { s with world := after }
  | reserve (s : Fleet) (winner : Candidate) (after : World) (q : AdmissionQueue)
      (eligible : QueueGrant none { s.queue with rank := s.world.dispatch.rank } winner q)
      (ranked : ∀ c ∈ s.queue.pending,
        (s.world.dispatch.rank winner.issue).getD winner.eligibleAt ≤
          (s.world.dispatch.rank c.issue).getD c.eligibleAt)
      (free : s.world.daemon.slots.length < s.capacity)
      (step : Move s.world .daemon (.reserve winner.issue) after) (release : s.release = .ready) :
      FleetMove s .daemon (.engine (.reserve winner.issue)) { s with world := after, queue := q }
  | eligible (s : Fleet) (c : Candidate) (x : Issue)
      (found : s.world.dispatch.issues c.issue = some x) (todo : x.row.status = .todo)
      (new : ∀ k ∈ s.queue.pending, k.issue ≠ c.issue ∧ k.eligibleAt < c.eligibleAt)
      (uncounted : c.passed = 0) :
      FleetMove s .daemon (.eligible c.issue) { s with queue := { s.queue with pending := s.queue.pending ++ [c] } }
  | releaseBegan (s : Fleet) (episode : Nat) (ready : s.release = .ready)
      (fresh : s.lastRelease < episode) :
      FleetMove s .daemon (.releaseBegan episode) { s with release := .active episode, lastRelease := episode }
  | releaseFinished (s : Fleet) (episode : Nat) (current : s.release = .active episode) :
      FleetMove s .daemon (.releaseFinished episode) { s with release := .ready }
  | capacityAct (s : Fleet) (episode : Nat) (i : IssueId) (x : Issue)
      (owed : s.owesCapacity episode) (held : i ∈ s.world.daemon.slots)
      (found : s.world.dispatch.issues i = some x) (active : x.active) :
      FleetMove s .controller (.capacityAct episode) { s with capacityActs := put s.capacityActs episode (some (.park i)) }
  | askForSlots (s : Fleet) (episode person : Nat) (owed : s.owesCapacity episode) :
      FleetMove s .controller (.askForSlots episode) { s with capacityQuestions := put s.capacityQuestions episode (some person) }
  | decideRecovery (s : Fleet) (key : EscalationKey) (action : RecoveryAct) (owed : s.owesRecovery key) :
      FleetMove s .controller (.decideRecovery key) { s with recoveryActs := put s.recoveryActs key (some action) }
  | childOverdue (s : Fleet) (c : Candidate) (parent now limit episode : Nat) (x : Issue)
      (enabled : s.capacityRule = true) (eligible : c ∈ s.queue.pending)
      (link : s.world.dispatch.parents c.issue = some parent)
      (found : s.world.dispatch.issues parent = some x) (running : x.active)
      (unadmitted : c.issue ∉ s.world.daemon.slots) (due : c.eligibleAt + limit ≤ now)
      (next : s.nextChildNotice c.issue now = some episode) :
      FleetMove s .daemon (.childOverdue c.issue) { s with childNotices := put s.childNotices c.issue (some episode) }
  | childCapacityDecided (s : Fleet) (child episode now : Nat) (decision : ChildDisposition)
      (owed : s.owesChildCapacity child episode) (valid : decision.valid s.world now) :
      FleetMove s .controller (.childCapacityDecided child episode) { s with
        childDecisions := put s.childDecisions (child, episode) (some decision) }

inductive FleetFact where
  | engine (fact : Fact) | eligibility | release | capacityActs | capacityQuestions | recoveryActs
  | childNotice | childDecision

def FleetFact.owner : FleetFact → Part
  | .engine f => f.owner
  | .eligibility | .release => .daemon
  | .capacityActs | .capacityQuestions | .recoveryActs => .controller
  | .childNotice => .daemon
  | .childDecision => .controller

def FleetFact.Value : FleetFact → Type
  | .engine f => f.Value
  | .eligibility => AdmissionQueue
  | .release => ReleaseState × Nat
  | .capacityActs => Table Nat CapacityAct
  | .capacityQuestions => Table Nat Nat
  | .recoveryActs => Table EscalationKey RecoveryAct
  | .childNotice => Table IssueId Nat
  | .childDecision => Table (IssueId × Nat) ChildDisposition

def Fleet.read (s : Fleet) : (f : FleetFact) → f.Value
  | .engine f => s.world.read f
  | .eligibility => s.queue
  | .release => (s.release, s.lastRelease)
  | .capacityActs => s.capacityActs
  | .capacityQuestions => s.capacityQuestions
  | .recoveryActs => s.recoveryActs
  | .childNotice => s.childNotices
  | .childDecision => s.childDecisions

theorem fleetWriteUsesFactOwner {s t : Fleet} {p : Part} {e : FleetEvent} (step : FleetMove s p e t)
    (f : FleetFact) (other : p ≠ f.owner) : t.read f = s.read f := by
  cases step <;> cases f <;>
    first | rfl | exact (other rfl).elim | exact everyWriteUsesFactOwner (by assumption) _ other

structure IssueSlice where
  issue : Option Issue
  held : Bool

def Fleet.slice (s : Fleet) (i : IssueId) : IssueSlice :=
  ⟨s.world.dispatch.issues i, s.world.daemon.slots.contains i⟩

-- The projection keeps row commits and slot changes separate. The projection
-- does not prove termination; it preserves the authoritative local writes.
inductive IssueStep : IssueSlice → IssueSlice → Prop where
  | row (s : IssueSlice) (x : Option Issue) : IssueStep s { s with issue := x }
  | slot (s : IssueSlice) (held : Bool) : IssueStep s { s with held }

theorem fleetProjectsIssueStep {s t : Fleet} {p : Part} {e : FleetEvent}
    (step : FleetMove s p e t) (i : IssueId) : IssueStep (s.slice i) (t.slice i) := by
  by_cases dispatch : p = .dispatch
  · have slots := fleetWriteUsesFactOwner step (.engine .slot) (by simp [dispatch, FleetFact.owner, Fact.owner])
    change t.world.daemon.slots = s.world.daemon.slots at slots
    unfold Fleet.slice
    rw [slots]
    exact .row _ _
  · have rows := fleetWriteUsesFactOwner step (.engine .issue) dispatch
    change t.world.dispatch.issues = s.world.dispatch.issues at rows
    unfold Fleet.slice
    rw [rows]
    exact .slot _ _

structure FleetRunV6 where
  state : Nat → Fleet
  actor : Nat → Part
  event : Nat → FleetEvent
  valid : ∀ n, FleetMove (state n) (actor n) (event n) (state (n + 1))

structure IssueRun where
  state : Nat → IssueSlice
  valid : ∀ n, IssueStep (state n) (state (n + 1))

def FleetRunV6.project (run : FleetRunV6) (issue : IssueId) (offset : Nat) : IssueRun where
  state n := (run.state (offset + n)).slice issue
  valid n := fleetProjectsIssueStep (run.valid (offset + n)) issue

private theorem admittedWorldSlice {s t : World} {i : IssueId} {p : Part}
    (step : Move s p (.admit i) t) :
    (t.dispatch.issues i).map (·.row.status) = some .in_progress ∧ t.daemon.slots.contains i = true := by
  cases step
  rename_i _ _ _ _ committed _ slot
  obtain ⟨_, _, active, _⟩ := V3.grantPrecedesFirstTurn committed
  exact ⟨by simp [put, active], List.contains_iff_mem.mpr slot⟩

private theorem admittedFleetSlice {s t : Fleet} {i : IssueId} {p : Part}
    (step : FleetMove s p (.engine (.admit i)) t) :
    (t.slice i).issue.map (·.row.status) = some .in_progress ∧ (t.slice i).held = true := by
  cases step
  exact admittedWorldSlice (by assumption)

theorem projectedRunStartsAtAdmittedSlice (run : FleetRunV6) (issue : IssueId) (n : Nat)
    (admit : run.event n = .engine (.admit issue)) :
    ((run.project issue (n + 1)).state 0).issue.map (·.row.status) = some .in_progress ∧
      ((run.project issue (n + 1)).state 0).held = true := by
  have step := run.valid n
  rw [admit] at step
  exact admittedFleetSlice step

theorem oldReleaseCompletionCannotReopen {s t : Fleet} {old current : Nat}
    (live : s.release = .active current) (stale : old ≠ current) :
    ¬ FleetMove s .daemon (.releaseFinished old) t := by
  intro step
  cases step
  rename_i same
  exact stale (ReleaseState.active.inj (same.symm.trans live))

theorem slotHeldUntilOutcome {s t : World} {p : Part} {e : Event} (i : IssueId) (x : Issue)
    (step : Move s p e t) (found : s.dispatch.issues i = some x)
    (active : x.active) (held : i ∈ s.daemon.slots) : i ∈ t.daemon.slots := by
  cases step <;> try exact held
  case reserve => exact List.mem_cons.mpr (Or.inr held)
  case release j row existing terminal =>
    apply List.mem_filter.mpr
    refine ⟨held, ?_⟩
    have different : i ≠ j := by
      intro same
      subst j
      have eq := Option.some.inj (existing.symm.trans found)
      subst row
      rcases active with a | a | a | a <;> rcases terminal with b | b <;> rw [a] at b <;> contradiction
    simpa using different

theorem duplicateDeadlockSamplesDoNotNotifyTwice (w : DeadlockWatch) :
    (w.sample true).sample true = w.sample true := by
  cases w with
  | mk next announced notices => cases announced <;> rfl

private theorem noticePersists {s t : World} {p : Part} {e : Event} (move : Move s p e t)
    {episode : Nat} (sent : episode ∈ s.daemon.deadlock.notices) : episode ∈ t.daemon.deadlock.notices := by
  cases move <;> try exact sent
  case sampleDeadlock capacity =>
    unfold DeadlockWatch.sample
    split
    · split
      · exact sent
      · exact List.mem_cons.mpr (Or.inr sent)
    · exact sent

private theorem fleetNoticePersists {s t : Fleet} {p : Part} {e : FleetEvent}
    (move : FleetMove s p e t) {episode : Nat} (sent : episode ∈ s.world.daemon.deadlock.notices) :
    episode ∈ t.world.daemon.deadlock.notices := by
  cases move <;> first | exact sent | exact noticePersists (by assumption) sent

def ControllerFair (run : FleetRunV6) : Prop :=
  ∀ episode n, (∀ m ≥ n, (run.state m).owesCapacity episode) →
    ∃ m ≥ n, run.event m = .capacityAct episode

private theorem capacityRecorded {s t : Fleet} {p : Part} {episode : Nat}
    (step : FleetMove s p (.capacityAct episode) t) : ∃ action, t.capacityActs episode = some action := by
  cases step
  simp [put]

theorem controllerDischargesCapacityObligation (run : FleetRunV6) (fair : ControllerFair run)
    (episode n : Nat) (owed : (run.state n).owesCapacity episode) :
    ∃ m > n, ∃ action, (run.state m).capacityActs episode = some action := by
  apply Classical.byContradiction
  intro never
  have notices (k : Nat) : episode ∈ (run.state (n + k)).world.daemon.deadlock.notices := by
    induction k with
    | zero => exact owed.1
    | succ k ih => exact fleetNoticePersists (run.valid (n + k)) ih
  have stillOwed (m : Nat) (later : n ≤ m) : (run.state m).owesCapacity episode := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    refine ⟨notices k, ?_⟩
    cases k with
    | zero => exact owed.2
    | succ k =>
      cases h : (run.state (n + (k + 1))).capacityActs episode with
      | none => rfl
      | some action => exact (never ⟨n + (k + 1), by omega, action, h⟩).elim
  obtain ⟨m, later, acted⟩ := fair episode n stillOwed
  have move := run.valid m
  rw [acted] at move
  exact never ⟨m + 1, by omega, capacityRecorded move⟩

private def oneParent : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def freshChild : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def oneSlot : World := {
  dispatch := {
    issues := put (put (fun _ => none) 0 (some oneParent)) 1 (some freshChild)
    parents := put (fun _ => none) 1 (some 0) }
  daemon := {
    slots := [0]
    attempts := put (fun _ => none) 0 (some ⟨⟨0, 0⟩, .architect, .running⟩) }
}
private def childWait : WaitDeclaration := ⟨0, 0, ⟨0, 0⟩, 1, 4⟩
private def declaring : World := { oneSlot with agents := { waitRequests := put (fun _ => none) 0 (some childWait) } }
private def blocked : World := { declaring with daemon := { declaring.daemon with
  acceptedWaits := put (fun _ => none) 0 (some childWait)
  clocks := put (fun _ => none) 0 (some 1) } }
private def noticed : World := { blocked with daemon := { blocked.daemon with deadlock := ⟨1, true, [0]⟩ } }
private def blockedFleet : Fleet := { world := blocked, capacity := 1 }
private def noticedFleet : Fleet := { blockedFleet with world := noticed }

private def FleetEvent.isReserve : FleetEvent → Bool
  | .engine e => e.reservation
  | _ => false

private theorem fleetReserveNeedsCapacity {s t : Fleet} {p : Part} {e : FleetEvent}
    (move : FleetMove s p e t) (isReserve : e.isReserve = true) :
    s.world.daemon.slots.length < s.capacity := by
  cases move <;> simp_all [FleetEvent.isReserve, Event.reservation]

theorem oneSlotCapacityControl :
    Move oneSlot .agent (.waitDeclared 0) declaring ∧
    Move declaring .daemon (.waitAccepted 0) blocked ∧
    blocked.daemon.slots = [0] ∧ blocked.blocked 1 = true ∧
    (∀ t, ¬ FleetMove blockedFleet .daemon (.engine (.reserve 1)) t) ∧
    Move blocked .daemon (.sampleDeadlock 1) noticed ∧ Move noticed .daemon (.sampleDeadlock 1) noticed ∧
    noticed.daemon.deadlock.notices = [0] ∧ noticedFleet.owesCapacity 0 ∧
    ∃ response, FleetMove noticedFleet .controller (.capacityAct 0) response := by
  refine ⟨.declareWait oneSlot childWait ⟨_, rfl, rfl, rfl⟩,
    .acceptWait declaring childWait oneParent 1 rfl rfl rfl (by decide : none ≠ some childWait),
    rfl, rfl, ?_, .sampleDeadlock blocked 1, .sampleDeadlock noticed 1, rfl,
    ⟨by simp [noticedFleet, noticed], rfl⟩, _,
    .capacityAct noticedFleet 0 0 oneParent ⟨by simp [noticedFleet, noticed], rfl⟩ (by decide) rfl (Or.inl rfl)⟩
  intro t reserve
  exact (by decide : ¬ 1 < 1) (fleetReserveNeedsCapacity reserve rfl)

private def mutant : Fleet := { blockedFleet with capacityRule := false }

private def mutantForever : FleetRunV6 where
  state _ := mutant
  actor _ := .daemon
  event _ := .engine .reboot
  valid _ := .engine mutant .daemon .reboot mutant.world (.reboot _) rfl
    (fun h => by cases h) (fun h => by cases h) (fun _ impossible => by cases impossible)
    (fun _ _ _ impossible => by cases impossible)

/-- Removing the capacity obligation leaves the same one-slot deadlock as a
    valid run; no controller act is owed and ranking cannot make a slot free. -/
theorem removedCapacityNoticeControl : ∃ run : FleetRunV6,
    ControllerFair run ∧ ∀ n, (run.state n).world.blocked 1 = true ∧
      (run.state n).world.daemon.deadlock.notices = [] := by
  refine ⟨mutantForever, ?_, fun _ => ⟨rfl, rfl⟩⟩
  intro episode n forever
  have sent := (forever n (Nat.le_refl _)).1
  change episode ∈ ([] : List Nat) at sent
  simp at sent

private theorem fleetExhaustionPersists {s t : Fleet} {p : Part} {e : FleetEvent}
    (step : FleetMove s p e t) {key : EscalationKey} (old : key ∈ s.world.daemon.exhausted) :
    key ∈ t.world.daemon.exhausted := by
  have core {s t : World} {p : Part} {e : Event} (move : Move s p e t)
      (present : key ∈ s.daemon.exhausted) : key ∈ t.daemon.exhausted := by
    cases move <;> first | exact present | exact List.mem_cons.mpr (Or.inr present)
  cases step <;> first | exact old | exact core (by assumption) old

def RecoveryDecisionFair (run : FleetRunV6) : Prop :=
  ∀ key n, (∀ m ≥ n, (run.state m).owesRecovery key) →
    ∃ m ≥ n, run.event m = .decideRecovery key

private theorem recoveryRecorded {s t : Fleet} {p : Part} {key : EscalationKey}
    (step : FleetMove s p (.decideRecovery key) t) : ∃ action, t.recoveryActs key = some action := by
  cases step
  simp [put]

theorem controllerDischargesRecoveryObligation (run : FleetRunV6) (fair : RecoveryDecisionFair run)
    (key : EscalationKey) (n : Nat) (owed : (run.state n).owesRecovery key) :
    ∃ m > n, ∃ action, (run.state m).recoveryActs key = some action := by
  apply Classical.byContradiction
  intro never
  have exhausted (k : Nat) : key ∈ (run.state (n + k)).world.daemon.exhausted := by
    induction k with
    | zero => exact owed.1
    | succ k ih => exact fleetExhaustionPersists (run.valid (n + k)) ih
  have stillOwed (m : Nat) (later : n ≤ m) : (run.state m).owesRecovery key := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    refine ⟨exhausted k, ?_⟩
    cases k with
    | zero => exact owed.2
    | succ k =>
      cases h : (run.state (n + (k + 1))).recoveryActs key with
      | none => rfl
      | some action => exact (never ⟨n + (k + 1), by omega, action, h⟩).elim
  obtain ⟨m, later, decided⟩ := fair key n stillOwed
  have step := run.valid m
  rw [decided] at step
  exact never ⟨m + 1, by omega, recoveryRecorded step⟩

theorem askForSlotsLeavesParkOwed :
    ∃ t, FleetMove noticedFleet .controller (.askForSlots 0) t ∧
      t.world.blocked 1 = true ∧ t.owesCapacity 0 := by
  have owed : noticedFleet.owesCapacity 0 := ⟨by simp [noticedFleet, noticed], rfl⟩
  exact ⟨_, .askForSlots noticedFleet 0 4 owed, rfl, owed⟩

theorem recordedParkCanFreeSlot (s : Fleet) (episode i : Nat) (x : Issue)
    (_recorded : s.capacityActs episode = some (.park i)) (found : s.world.dispatch.issues i = some x)
    (active : x.active) :
    ∃ parked freed,
      Move s.world .dispatch (.stop i) parked ∧ Move parked .daemon (.release i) freed ∧
      i ∉ freed.daemon.slots := by
  let key := x.key i
  let next := { x with row := x.row.edit .backlog true, stopped := some ⟨key, .controller, key.epoch + 1⟩ }
  let parked := { s.world with dispatch := { s.world.dispatch with
    issues := put s.world.dispatch.issues i (some next) } }
  exact ⟨parked, _, .stop s.world i x .controller key found rfl trivial active,
    .release parked i next (by simp [parked, put]) (Or.inr rfl), by simp⟩

private def delayedChild : Candidate := ⟨1, 0, 0, .fresh⟩
private def productiveAttempt : Attempt := ⟨⟨2, 0⟩, .worker, .running⟩
private def mixedWorld : World := { blocked with
  dispatch := { blocked.dispatch with issues := put blocked.dispatch.issues 2 (some oneParent) }
  daemon := { blocked.daemon with
    slots := [0, 2], attempts := put blocked.daemon.attempts 2 (some productiveAttempt) } }
private def mixed : Fleet := { world := mixedWorld, capacity := 2, queue := { pending := [delayedChild] } }
private def lateChild : Fleet := { mixed with childNotices := put mixed.childNotices 1 (some 0) }
private def controllerWaited : Fleet := { lateChild with
  childDecisions := put lateChild.childDecisions (1, 0) (some (.keepWaiting 10)) }
private def reopenedChild : Fleet := { controllerWaited with
  childNotices := put controllerWaited.childNotices 1 (some 1) }

theorem mixedChildWaitReopensOnRecordedDeadline :
    mixed.world.blocked 2 = false ∧
    FleetMove mixed .daemon (.childOverdue 1) lateChild ∧
    FleetMove lateChild .controller (.childCapacityDecided 1 0) controllerWaited ∧
    controllerWaited.nextChildNotice 1 9 = none ∧
    FleetMove controllerWaited .daemon (.childOverdue 1) reopenedChild ∧
    reopenedChild.owesChildCapacity 1 1 := by
  have member : delayedChild ∈ mixed.queue.pending := by simp [mixed]
  refine ⟨rfl, .childOverdue mixed delayedChild 0 5 5 0 oneParent rfl member rfl rfl (Or.inl rfl)
      (by decide : 1 ∉ [0, 2]) (by decide : 0 + 5 ≤ 5) rfl,
    .childCapacityDecided lateChild 1 0 5 (.keepWaiting 10) ⟨rfl, rfl⟩ (by decide : 5 < 10), rfl,
    .childOverdue controllerWaited delayedChild 0 10 5 1 oneParent rfl member rfl rfl (Or.inl rfl)
      (by decide : 1 ∉ [0, 2]) (by decide : 0 + 5 ≤ 10) rfl,
    ⟨rfl, rfl⟩⟩

private def entriesBefore (f : Nat → V) (n : Nat) : Table Nat V :=
  fun i => if i < n then some (f i) else none

private theorem prefixAt {f : Nat → V} (n : Nat) : entriesBefore f n n = none := by
  simp [entriesBefore]

private theorem prefixNext (f : Nat → V) (n : Nat) :
    put (entriesBefore f n) n (some (f n)) = entriesBefore f (n + 1) := by
  funext i
  by_cases same : i = n
  · subst i
    simp [put, entriesBefore]
  · have bounds : i < n + 1 ↔ i < n := by omega
    simp [put, entriesBefore, same, bounds]

private def workReport (n : Nat) : AuthoredReport := ⟨⟨2, 0⟩, 2, n, .workReady, 0, ⟨0, n⟩, n⟩
private def workOwed (n : Nat) : OwedRecord := ⟨⟨2, 0⟩, n, n + 1⟩
private def productive (n : Nat) : World := { mixedWorld with
  agents := { mixedWorld.agents with reports := entriesBefore workReport n }
  dispatch := { mixedWorld.dispatch with
    recordedReports := entriesBefore workReport n
    work := fun i k => if i = 2 then some ⟨k.report, 2⟩ else none
    obligations := entriesBefore workOwed n } }
private def produced (n : Nat) : World := { productive n with agents :=
  { (productive n).agents with reports := entriesBefore workReport (n + 1) } }

private def FleetEvent.isChildNotice : FleetEvent → Bool
  | .childOverdue _ => true
  | _ => false

private theorem childNoticeRequiresRule {s t : Fleet} {p : Part} {e : FleetEvent}
    (step : FleetMove s p e t) (notice : e.isChildNotice = true) : s.capacityRule = true := by
  cases step <;> simp_all [FleetEvent.isChildNotice]

-- With the overdue-child notice disabled, productively recording Q's next
-- real outcome can repeat without creating a free slot for P's waiting child.
theorem mixedTraceWithChildObligationRemoved (n : Nat) :
    Move (productive n) .agent (.reportAuthored n) (produced n) ∧
    Move (produced n) .dispatch (.reportRecorded n) (productive (n + 1)) ∧
    (productive n).daemon.slots = [0, 2] ∧ (productive n).blocked 2 = false ∧
    ¬ ∃ t, FleetMove { mixed with world := productive n, capacityRule := false } .daemon (.childOverdue 1) t := by
  constructor
  · have step := Move.authorReport (productive n) n (workReport n)
        ⟨productiveAttempt, rfl, rfl, rfl⟩ oneParent rfl rfl rfl rfl (prefixAt n)
    simpa [produced, productive, prefixNext] using step
  constructor
  · let t := { produced n with dispatch := { (produced n).dispatch with
        recordedReports := put (entriesBefore workReport n) n (some (workReport n))
        obligations := put (entriesBefore workOwed n) n (some (workOwed n)) } }
    have step : Move (produced n) .dispatch (.reportRecorded n) t :=
      .recordReport (produced n) n n (n + 1) (workReport n) oneParent
        (by simp [produced, entriesBefore]) rfl rfl (prefixAt n) (prefixAt n)
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩
    have same : t = productive (n + 1) := by
      simp only [t, prefixNext] <;> rfl
    exact same ▸ step
  refine ⟨rfl, rfl, ?_⟩
  rintro ⟨t, move⟩
  exact (by decide : false ≠ true) (childNoticeRequiresRule move rfl)


private theorem childNoticePersistsUntilDecided {s t : Fleet} {p : Part} {e : FleetEvent}
    {child episode : Nat} (move : FleetMove s p e t) (owed : s.owesChildCapacity child episode)
    (unanswered : t.childDecisions (child, episode) = none) : t.owesChildCapacity child episode := by
  refine ⟨?_, unanswered⟩
  cases move <;> try exact owed.1
  case childOverdue c parent now limit next x enabled eligible link found running unadmitted due observed =>
    by_cases same : child = c.issue
    · rw [← same] at observed
      simp [Fleet.nextChildNotice, owed.1, owed.2] at observed
    · simpa [put, same] using owed.1

def ChildCapacityFair (run : FleetRunV6) : Prop :=
  ∀ child episode n, (∀ m ≥ n, (run.state m).owesChildCapacity child episode) →
    ∃ m ≥ n, run.event m = .childCapacityDecided child episode

private theorem childCapacityRecorded {s t : Fleet} {p : Part} {child episode : Nat}
    (move : FleetMove s p (.childCapacityDecided child episode) t) :
    ∃ reply, t.childDecisions (child, episode) = some reply := by
  cases move
  simp [put]

theorem controllerDischargesChildCapacity (run : FleetRunV6) (fair : ChildCapacityFair run)
    (child episode n : Nat) (owed : (run.state n).owesChildCapacity child episode) :
    ∃ m > n, ∃ reply, (run.state m).childDecisions (child, episode) = some reply := by
  apply Classical.byContradiction
  intro never
  have pending (k : Nat) : (run.state (n + k)).owesChildCapacity child episode := by
    induction k with
    | zero => exact owed
    | succ k ih =>
      refine childNoticePersistsUntilDecided (run.valid (n + k)) ih ?_
      cases h : (run.state (n + (k + 1))).childDecisions (child, episode) with
      | none => rfl
      | some reply => exact (never ⟨n + (k + 1), by omega, reply, h⟩).elim
  obtain ⟨m, later, fired⟩ := fair child episode n (fun t later => by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact pending k)
  have step := run.valid m
  rw [fired] at step
  exact never ⟨m + 1, by omega, childCapacityRecorded step⟩

end Engine.V6
