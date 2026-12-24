import Engine.NativeDrainControls
import Engine.Proofs.R12a2.ReleaseRetry
import Engine.Proofs.R12a2.StopCleanup
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.ReleaseSample
import Engine.Proofs.R12a2.SettledTail
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.FairContinuation.Script

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

private def key : EscalationKey := ⟨0, 0⟩
private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def active : Issue := { todo with row := todo.row.edit .in_progress false }
private def verdict : EligibilityVerdict :=
  { issue := 0, eligibility := ⟨active.row.basis, true⟩, source := .other, ordinal := 1 }
private def directEvent : TimedFleet.Event := .base (.admission .external)
private def mutant : Rules := { admission := .startsWithoutReservation }
private def attempt : Attempt := ⟨key, .architect, .pending⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }
private def working (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 1
  let f := s.fleet.fleet
  let w := world s
  let d := { w.dispatch with issues := put w.dispatch.issues 0 (some active) }
  let toWorking := { s.fleet with fleet := { f with engine := { f.engine with world := { w with dispatch := d } } } }
  capture s directEvent toWorking
private def eligibleFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := working merge
  let f := { s.fleet.fleet with eligibility := put s.fleet.fleet.eligibility 0 (some verdict.eligibility) }
  { s.fleet with fleet := f }
private def offered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := working merge
  let t := eligibleFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet verdict.event t with
    blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict 0 (some 1) } }

private theorem noAuthoring {d : NativeDrain.State} {s t : TimedFleet.State} {e : TimedFleet.Event}
    (quiet : e = directEvent ∨ e = verdict.event)
    (modes : ∀ i x, (NativeDrain.world s).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) :
    d.permitsFleet s e t .original := by
  refine ⟨modes, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    rcases quiet with rfl | rfl <;> cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    rcases quiet with rfl | rfl <;> cases kind <;> cases impossible

private theorem editStatus (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantLaunchState merge 1) .dispatch (.fleet directEvent) (working merge) := by
  have authored : AdmissionControls.DispatchObservation (grantLaunchState merge 1).fleet directEvent
      (working merge).fleet := .directWorking _ 0 todo 0 rfl rfl rfl
  refine .admission _ (.observed authored) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ (noAuthoring (.inl rfl) ?_)
  intro i x found
  by_cases same : i = 0
  · subst i
    have eq : todo = x := Option.some.inj found
    subst x
    exact ⟨active, rfl, rfl, rfl⟩
  · refine ⟨x, ?_, rfl, rfl⟩
    change put (world (grantLaunchState merge 1)).dispatch.issues 0 (some active) i = some x
    rw [put, ite_eq_right same]
    exact found

private theorem publish (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (working merge) .dispatch (.eligibility verdict) (offered merge) := by
  let s := working merge
  let t := eligibleFleet merge
  have authorized : verdict.authorized s := by
    refine ⟨rfl, ?_, active, rfl, rfl, trivial⟩
    change true = true ↔ ∀ b ∈ ([] : List IssueId), _
    simp
  have step : TimedFleet.Step s.fleet .dispatch verdict.event t :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 0 active true rfl) trivial trivial) trivial trivial
  exact RuleRunner.Step.eligibility (rules := Original) _ _ authorized (.native step) rfl
    (.inl ⟨id, rfl⟩) (by intro _ impossible; cases impossible)
    (noAuthoring (d := s.native.drain) (s := s.fleet) (t := t) (.inr rfl)
      (fun _ x found => ⟨x, found, rfl, rfl⟩))

private def stagedEarly (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := offered merge
  let w := world s
  let w := { w with daemon := { w.daemon with attempts := put w.daemon.attempts 8 (some attempt) } }
  let f := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := w } }
  let t := { s.fleet with fleet := f, starts := put s.fleet.starts 8 (some ticket) }
  capture s (.start key 8) t

private theorem unreservedIntent (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (offered merge) .daemon (.fleet (.start key 8)) (stagedEarly merge) := by
  let s := offered merge
  have noWait : ¬ (world s).openPersonWait key := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  have noLive : ¬ LiveOrReplacing (world s) key := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  have stage : AdmissionControls.MoveWith mutant.admission s.fleet .daemon (.start key 8) (stagedEarly merge).fleet :=
    .startsWithoutReservation _ key 8 active rfl rfl rfl (Or.inl rfl) (fun _ impossible => by cases impossible)
      ⟨0, rfl⟩ rfl noWait (Nat.le_refl 0) noLive rfl rfl
  exact .admission _ stage (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl, .inl ⟨active, rfl, rfl, rfl, rfl, rfl⟩,
      by intro _ _ _ impossible; cases impossible⟩
    (NativeDrain.permitsBlankIntent (fun _ x found => ⟨x, found, rfl, rfl⟩))

/-- The direct status change and the fresh Dispatch verdict occur before the
fork. The removed reservation check then allows a real pending intent. This
prefix does not yet claim a connected first turn. -/
theorem configuredUnreservedStartPrefix (merge : OpaqueMerge.State) :
    ∃ before current pendingState : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      (world before).dispatch.issues 0 = some todo ∧ ¬ todo.active ∧
      RuleRunner.Step Original before .dispatch (.fleet directEvent) (working merge) ∧
      RuleRunner.Step Original (working merge) .dispatch (.eligibility verdict) current ∧
      (timed current).current key ∧ ¬ Working current key ∧
      (world current).daemon.attempts 8 = none ∧
      RuleRunner.Step mutant current .daemon (.fleet (.start key 8)) pendingState ∧
      PendingStart pendingState 8 ticket := by
  refine ⟨grantLaunchState merge 1, offered merge, stagedEarly merge,
    .next .initial (grantLaunchStep merge 0 (by decide)), rfl, ?_, editStatus merge, publish merge,
    ⟨active, rfl, rfl, Or.inl rfl⟩, ?_, rfl, unreservedIntent merge, ⟨rfl, rfl, rfl, rfl⟩⟩
  · intro h
    rcases h with h | h | h | h <;> cases h
  · rintro (⟨_, impossible, _⟩ | ⟨_, impossible, _⟩) <;> cases impossible

private def sentEarly (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := stagedEarly merge
  let w := world s
  let w := { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 8 (some key) } }
  let f := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := w } }
  capture s (.send 8) { s.fleet with fleet := f, sent := put s.fleet.sent 8 (some ()) }

private theorem unreservedSend (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (stagedEarly merge) .daemon (.fleet (.send 8)) (sentEarly merge) := by
  let s := stagedEarly merge
  let t := (sentEarly merge).fleet
  have send : TimedFleet.Step s.fleet .daemon (.send 8) t :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _
      (.engine _ _ _ _ (.sendStart _ 8 attempt active rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  refine .fleet _ (.native send) (by intro _ impossible; cases impossible) rfl (.inl rfl) (.inl rfl)
    ⟨trivial, trivial, ?_⟩ ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · intro a found
    have same : attempt = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨active, rfl, rfl, Or.inl rfl⟩, Rules.permitsEpochZero _ _ _ rfl⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    by_cases same : id = 8
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exact : (⟨8, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, active, rfl, (by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
      · change (match (NativeDrain.world s.fleet).daemon.attempts 8,
            (s.native.drain.rows i).effects (.start, 8) with
          | some a, some intent => if a.key.issue = i ∧ t.sent 8 = some () then
              some { intent with kind := .executionGrant } else none
          | _, _ => none) = some effect at captured
        have prior : (NativeDrain.world s.fleet).daemon.attempts 8 = some attempt := rfl
        rw [prior] at captured
        cases row : (s.native.drain.rows i).effects (.start, 8) with
        | none => rw [row] at captured; cases captured
        | some intent =>
          rw [row] at captured
          change (if 0 = i ∧ t.sent 8 = some () then some { intent with kind := .executionGrant }
            else none) = some effect at captured
          rw [ite_eq_right (fun h => atIssue h.1.symm)] at captured
          cases captured
    · simp [NativeDrain.captureQueue, same] at captured
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 8 := by
      by_cases same : id = 8
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      have prior : (NativeDrain.world s.fleet).daemon.attempts 8 = some attempt := rfl
      change (decide (8 = 8 ∧ t.sent 8 = some ()) &&
        ((NativeDrain.world s.fleet).daemon.attempts 8).any
          (fun a => decide (a.key.issue = i ∧ (NativeDrain.world t).daemon.runtimeOutbox 8 = some a.key))) =
        true at recorded
      rw [prior] at recorded
      change decide (0 = i ∧ (NativeDrain.world t).daemon.runtimeOutbox 8 = some key) = true at recorded
      exact (of_decide_eq_true recorded).1.symm
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect captured
    have exact : (⟨8, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
    subst effect
    exact ⟨active, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sentEarly merge
  { s with native := s.native.ingest s.fleet.now (.ready 8) }
private def earlyWorld (merge : OpaqueMerge.State) : World :=
  let w := world (buffered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 8 (some { attempt with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some 8) } }
private def earlyFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  NativeTiming.acceptReady (buffered merge).fleet 8 ticket (earlyWorld merge)
private def earlyRunning (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let t := earlyFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 8) t with pendingInput := none } }

private theorem unreservedReady (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (buffered merge) .daemon (.acceptReady 8) (earlyRunning merge) := by
  let s := buffered merge
  let t := earlyFleet merge
  have move : Move (world s) .daemon (.receiveRunning 8) (earlyWorld merge) :=
    .receiveRunning _ 8 attempt active rfl rfl rfl rfl rfl
  refine .acceptReady _ _ ticket _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨active, rfl, rfl, Or.inl rfl⟩, .inr (Rules.permitsEpochZero _ _ _ rfl)⟩
    (Nat.zero_lt_succ 0) move (by intro _ impossible; cases impossible)
    ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 8 := by
      by_cases same : id = 8
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      have prior : (NativeDrain.world s.fleet).daemon.attempts 8 = some attempt := rfl
      change (decide (8 = 8 ∧ t.results 8 = some (.running s.fleet.now)) &&
        ((NativeDrain.world s.fleet).daemon.attempts 8).any
          (fun a => decide (a.key.issue = i ∧
            (NativeDrain.world t).daemon.attempts 8 = some { a with phase := .running }))) = true at recorded
      rw [prior] at recorded
      change decide (0 = i ∧ (NativeDrain.world t).daemon.attempts 8 =
        some { attempt with phase := .running }) = true at recorded
      exact (of_decide_eq_true recorded).1.symm
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect captured
    have exact : (⟨8, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
    subst effect
    exact ⟨active, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

/-- The unreserved attempt actually gets a first turn through its own outbox
send and native ready receipt; no running row is planted. -/
theorem configuredUnreservedFirstTurn (merge : OpaqueMerge.State) :
    ∃ t pendingState sentState ready live : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) t ∧
      RuleRunner.Step mutant t .daemon (.fleet (.start key 8)) pendingState ∧
      RuleRunner.Step mutant pendingState .daemon (.fleet (.send 8)) sentState ∧
      RuleRunner.Step mutant sentState .daemon (.ingress (.ready 8)) ready ∧
      RuleRunner.Step mutant ready .daemon (.acceptReady 8) live ∧
      (world ready).daemon.attempts 8 ≠ some ⟨key, .architect, .running⟩ ∧
      (world live).daemon.attempts 8 = some ⟨key, .architect, .running⟩ ∧
      ¬ (fleet ready).hasAdmittedSlot key := by
  refine ⟨offered merge, stagedEarly merge, sentEarly merge, buffered merge, earlyRunning merge, ?_,
    unreservedIntent merge, unreservedSend merge, .ingress _ _, unreservedReady merge,
    (by intro impossible; cases impossible), rfl, ?_⟩
  · exact .next (.next (.next .initial (grantLaunchStep merge 0 (by decide))) (editStatus merge)) (publish merge)
  · rintro ⟨_, impossible, _⟩
    cases impossible

#print axioms configuredUnreservedFirstTurn
#print axioms configuredUnreservedStartPrefix

private def directSlot : Admission.Reservation := ⟨9, key, active.row.basis, .alreadyWorking⟩
private def reserveDirect : TimedFleet.Event := .base (.admission (.reserve 9))

private def reservedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (offered merge).fleet
  let w := s.fleet.engine.world
  { s with fleet := { s.fleet with
    engine := { s.fleet.engine with world := { w with daemon := { w.daemon with slots := [0] } } }
    occupied := [directSlot]
    grants := put s.fleet.grants 9 (some directSlot) } }

private def reservedDirect (merge : OpaqueMerge.State) : RuleRunner.State :=
  capture (offered merge) reserveDirect (reservedFleet merge)

private theorem directPriority (merge : OpaqueMerge.State) (i : IssueId) (x : Issue) (route : Admission.Route)
    (candidate : (fleet (offered merge)).admission.candidate i x route) :
    (fleet (offered merge)).admission.precedesOrTies 0 .alreadyWorking i route := by
  have found := candidate.1.1
  by_cases root : i = 0
  · subst i
    have same : active = x := Option.some.inj found
    subst x
    cases route
    · cases candidate.2.1
    · exact Admission.State.precedesSelf _ _ _
  · change put (put (fun _ : IssueId => none) 0 (some todo)) 0 (some active) i = some x at found
    simp [put, root] at found

private theorem directReserveDrain (merge : OpaqueMerge.State) :
    (offered merge).native.drain.permitsFleet (offered merge).fleet reserveDirect (reservedFleet merge) .original := by
  let s := offered merge
  let f := reservedFleet merge
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, j⟩ effect captured
    cases kind <;> try cases captured
    expose_names
    change (if decide (9 = j ∧ s.fleet.fleet.grants j = none) &&
        (f.fleet.grants j).any (fun r => decide (r.key.issue = i)) &&
        ((world s).dispatch.issues i).any (fun x => decide (x.modeEpoch = generation)) then
      ((world s).dispatch.issues i).map
        (fun x => ⟨j, .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases same : j = 9
    · subst j
      by_cases root : i = 0
      · subst i
        by_cases epoch : generation = 0
        · subst generation
          have exact := Option.some.inj captured
          subst effect
          exact ⟨rfl, rfl, active, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
        · have found : (world s).dispatch.issues 0 = some active := rfl
          simp [found] at captured
          exact (epoch (show 0 = generation from captured.1.2).symm).elim
      · have found : f.fleet.grants 9 = some directSlot := rfl
        simp [found, directSlot, key, Ne.symm root] at captured
    · simp [Ne.symm same] at captured
  · rintro _ ⟨kind, _⟩ recorded
    cases kind <;> cases recorded

private theorem takeDirectReservation (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (offered merge) .daemon (.fleet reserveDirect) (reservedDirect merge) := by
  let s := offered merge
  have candidate : (fleet s).admission.candidate 0 active .alreadyWorking :=
    ⟨⟨rfl, rfl, rfl⟩, .inl rfl, by intro r impossible; cases impossible⟩
  have move : TimedFleet.Step s.fleet .daemon reserveDirect (reservedFleet merge) :=
    .base _ _ _ _ (.admission _ _ _ _
      (.reserve _ 0 9 active .alreadyWorking candidate (Nat.zero_lt_succ 0) rfl (directPriority merge))
      trivial ⟨0, rfl⟩) trivial trivial
  exact .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ (directReserveDrain merge)

private def directIntent (merge : OpaqueMerge.State) : RuleRunner.State :=
  ReleaseRetry.allocated (reservedDirect merge) key 8
private def directSent (merge : OpaqueMerge.State) : RuleRunner.State :=
  ReleaseRetry.transmitted (directIntent merge) key 8
private def directBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := directSent merge
  { s with native := s.native.ingest s.fleet.now (.ready 8) }

private theorem directStartAndSend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reservedDirect merge) .daemon (.fleet (.start key 8)) (directIntent merge) ∧
    RuleRunner.Step Original (directIntent merge) .daemon (.fleet (.send 8)) (directSent merge) := by
  let s := reservedDirect merge
  have start : ReleaseRetry.RetryCut s key 8 active := {
    configured := rfl
    quiet := rfl
    ungapped := rfl
    unattached := rfl
    queuePermit := trivial
    openRelease := ⟨0, rfl⟩
    slot := ⟨directSlot, List.mem_cons_self .., rfl, .inl rfl⟩
    listedSlot := List.mem_cons_self ..
    issue := rfl
    current := rfl
    active := .inl rfl
    unborn := rfl
    noPriorTicket := rfl
    unanswered := rfl
    noPriorEffect := rfl
    modeGuard := Rules.permitsEpochZero _ _ _ rfl
    decider := ⟨active, rfl, rfl, rfl, rfl, rfl⟩
    idFresh := by intro _ _ _ impossible; cases impossible
    openMode := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    notWorking := by rintro ⟨_, _, absent, _⟩; cases absent
    notWaiting := by rintro ⟨_, _, absent, _⟩; cases absent
    due := Nat.le_refl _ }
  exact ReleaseRetry.retryThenSend start rfl rfl rfl rfl rfl rfl rfl

private def directRunningWorld (merge : OpaqueMerge.State) : World :=
  let w := world (directBuffered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 8 (some { attempt with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some 8) } }

private def directRunning (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := directBuffered merge
  let t := NativeTiming.acceptReady s.fleet 8 ticket (directRunningWorld merge)
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 8) t with pendingInput := none } }

private theorem handleDirectReady (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (directBuffered merge) .daemon (.acceptReady 8) (directRunning merge) := by
  let s := directBuffered merge
  let t := (directRunning merge).fleet
  have move : Move (world s) .daemon (.receiveRunning 8) (directRunningWorld merge) :=
    .receiveRunning _ 8 attempt active rfl rfl rfl rfl rfl
  have latest : s.fleet.current key := ⟨active, rfl, rfl, .inl rfl⟩
  refine .acceptReady _ _ ticket _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨.inl latest, .inr (Rules.permitsEpochZero _ _ _ rfl)⟩ (Nat.zero_lt_succ 0) move
    (by intro _ impossible; cases impossible) ?_
  change s.native.drain.permitsFleet s.fleet (.connected 8) t .original
  exact StartReceipt.ready (x := active) (key := key) ⟨rfl, rfl, rfl⟩ rfl rfl rfl
    ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩ rfl rfl

/-- The original admits the already-working issue before giving the same
architect its first turn. This reservation never creates a Dispatch grant reply. -/
theorem configuredReservedDirectFirstTurn (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (offered merge) .daemon (.fleet reserveDirect) (reservedDirect merge) ∧
    RuleRunner.Step Original (reservedDirect merge) .daemon (.fleet (.start key 8)) (directIntent merge) ∧
    RuleRunner.Step Original (directIntent merge) .daemon (.fleet (.send 8)) (directSent merge) ∧
    RuleRunner.Step Original (directSent merge) .daemon (.ingress (.ready 8)) (directBuffered merge) ∧
    RuleRunner.Step Original (directBuffered merge) .daemon (.acceptReady 8) (directRunning merge) ∧
    (world (directRunning merge)).currentArchitect key 8 ∧
    directSlot ∈ (fleet (directBuffered merge)).occupied ∧ directSlot.route = .alreadyWorking ∧
    (fleet (directRunning merge)).grantReplies directSlot.id = none := by
  exact ⟨takeDirectReservation merge, (directStartAndSend merge).1, (directStartAndSend merge).2,
    .ingress _ _ rfl, handleDirectReady merge, ⟨rfl, rfl⟩, List.mem_cons_self .., rfl, rfl⟩

#print axioms configuredReservedDirectFirstTurn

private def turnPolicy (bad : Bool) : Rules := if bad then mutant else Original
private def firstTurn (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then earlyRunning merge else directRunning merge
private def turnStopRequest (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.submitted (firstTurn merge bad)
private noncomputable def stoppedTurn (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.stopped (turnStopRequest merge bad) active
private noncomputable def retiredTurn (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := stoppedTurn merge bad
  { s with fleet := NativeTiming.retireOlder s.fleet 8 { attempt with phase := .running } }
private noncomputable def clearedTurn (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then retiredTurn merge bad else CloseCleanup.releasedFor (retiredTurn merge bad) directSlot
private def turnReleaseEvent (bad : Bool) : RuleRunner.Event :=
  if bad then .fleet releaseSample else .fleet (.base (.admission (.release 9)))

private theorem submitTurnStop (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (turnPolicy bad) (firstTurn merge bad) .agent (.fleet StopCleanup.submit) (turnStopRequest merge bad) := by
  apply StopCleanup.submitStop (x := active)
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;> exact ⟨active, rfl, rfl, rfl, rfl, by intro _ impossible; cases impossible⟩
  · cases bad <;> rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl

private theorem commitTurnStop (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (turnPolicy bad) (turnStopRequest merge bad) .dispatch (.fleet StopCleanup.answer)
      (stoppedTurn merge bad) := by
  apply StopCleanup.commitStop
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · rfl
  · exact .inl rfl
  · rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · cases bad <;> rfl

private theorem retireTurnEdge (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (turnPolicy bad) (stoppedTurn merge bad) .daemon (.retireOlder 8) (retiredTurn merge bad) := by
  cases bad <;>
    exact .retireOlder _ _ _ (active.withStop key (.person 0)) rfl rfl (.inl (Nat.zero_lt_succ 0))
      (by intro impossible; cases impossible)

private theorem releaseTurnEdge (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (turnPolicy bad) (retiredTurn merge bad) .daemon (turnReleaseEvent bad) (clearedTurn merge bad) := by
  cases bad
  · exact CloseCleanup.releaseOneReservation (s := retiredTurn merge false)
      (row := active.withStop key (.person 0)) (res := directSlot)
      rfl rfl rfl rfl rfl rfl (by decide) rfl rfl
  · exact releaseSampleStep rfl rfl rfl rfl

private def turnRequest : RequestRef := .terminal 8
private def turnMailOffer : SenderState := CloseMail.offered {} turnRequest
private def turnMailArrived : SenderState := CloseMail.arrived {} turnRequest
private def turnMail : SenderState := CloseMail.received {} turnRequest (.terminal .committed)

private theorem turnStopExchange (merge : OpaqueMerge.State) (bad : Bool) :
    let s := clearedTurn merge bad
    let rules := turnPolicy bad
    ComposedStep rules s {} .dispatch (.sender (.offer turnRequest)) (some (.offer turnRequest)) s turnMailOffer ∧
    ComposedStep rules s turnMailOffer .agent (.sender (.arrive turnRequest)) (some (.arrive turnRequest)) s turnMailArrived ∧
    ComposedStep rules s turnMailArrived .agent (.sender (.receive turnRequest)) (some (.receive turnRequest)) s turnMail := by
  refine CloseMail.exchange (by intro _ impossible; cases impossible) ?_ ?_ ⟨rfl, rfl, rfl⟩ ?_
  · cases bad <;> intro impossible <;> cases impossible
  · cases bad <;> rfl
  · cases bad <;> rfl

theorem configuredDirectTurnStopsBothArms (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Path (turnPolicy bad) (firstTurn merge bad) (clearedTurn merge bad) ∧
    (fleet (clearedTurn merge bad)).occupied = [] ∧
    (fleet (clearedTurn merge bad)).finalReplies 8 = some .committed ∧
    turnMail.reply turnRequest = some (.terminal .committed) := by
  refine ⟨.next (.next (.next (.next .initial (submitTurnStop merge bad)) (commitTurnStop merge bad))
    (retireTurnEdge merge bad)) (releaseTurnEdge merge bad), ?_, ?_, rfl⟩ <;> cases bad <;> rfl

#print axioms configuredDirectTurnStopsBothArms

private theorem sameDirectOrdinary {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t) : RuleRunner.Step mutant s p (.fleet e) t := by
  cases move with
  | fleet step mode gap permit parent native drain =>
    exact .fleet _ step mode gap permit parent native drain
  | admission step mode gap permit parent native drain =>
    cases step with
    | native actual => exact .admission _ (.native actual) mode gap permit parent native drain
    | observed observed => exact .admission _ (.observed observed) mode gap permit parent native drain
    | _ => contradiction
  | parent step mode gap permit native drain =>
    exact .parent _ step mode gap permit native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem sameDirectVerdict (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (working merge) .dispatch (.eligibility verdict) (offered merge) := by
  cases publish merge
  exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)

private theorem directEdge {rules : Rules} {s t : RuleRunner.State} {part label mail}
    (move : RuleRunner.Step rules s part label t) (quiet : s.native.pendingInput = none) :
    ComposedStep rules s mail part label none t mail :=
  CloseMail.normalLocalStep move (by simp [Rules.allowsNormal, quiet])

private noncomputable def turnState (merge : OpaqueMerge.State) (bad : Bool) : Nat → RuleRunner.State
  | 0 => grantLaunchState merge 0
  | 1 => grantLaunchState merge 1
  | 2 => working merge
  | 3 => offered merge
  | 4 => if bad then offered merge else reservedDirect merge
  | 5 => if bad then stagedEarly merge else directIntent merge
  | 6 => if bad then sentEarly merge else directSent merge
  | 7 => if bad then buffered merge else directBuffered merge
  | 8 => firstTurn merge bad
  | 9 => turnStopRequest merge bad
  | 10 => stoppedTurn merge bad
  | 11 => retiredTurn merge bad
  | _ => clearedTurn merge bad

private def turnEvent (bad : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .fleet directEvent
  | 2 => .eligibility verdict
  | 3 => if bad then .fleet releaseSample else .fleet reserveDirect
  | 4 => .fleet (.start key 8)
  | 5 => .fleet (.send 8)
  | 6 => .ingress (.ready 8)
  | 7 => .acceptReady 8
  | 8 => .fleet StopCleanup.submit
  | 9 => .fleet StopCleanup.answer
  | 10 => .retireOlder 8
  | 11 => turnReleaseEvent bad
  | 12 => .sender (.offer turnRequest)
  | 13 => .sender (.arrive turnRequest)
  | _ => .sender (.receive turnRequest)

private def turnSender : Nat → SenderState
  | 13 => turnMailOffer
  | 14 => turnMailArrived
  | n => if n ≥ 15 then turnMail else {}

private def turnSenderEvent : Nat → Option SenderAction
  | 12 => some (.offer turnRequest)
  | 13 => some (.arrive turnRequest)
  | 14 => some (.receive turnRequest)
  | _ => none

private def turnOwner : Nat → Part
  | 0 | 1 | 2 | 9 | 12 => .dispatch
  | 8 | 13 | 14 => .agent
  | _ => .daemon

private theorem turnPrefixStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 15) :
    ComposedStep (turnPolicy bad) (turnState merge bad n) (turnSender n) (turnOwner n) (turnEvent bad n)
      (turnSenderEvent n) (turnState merge bad (n + 1)) (turnSender (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · cases bad
    · exact directEdge (grantLaunchStep merge 0 (by decide)) rfl
    · exact directEdge (sameDirectOrdinary (grantLaunchStep merge 0 (by decide))) rfl
  · cases bad
    · exact directEdge (editStatus merge) rfl
    · exact directEdge (sameDirectOrdinary (editStatus merge)) rfl
  · cases bad
    · exact directEdge (publish merge) rfl
    · exact directEdge (sameDirectVerdict merge) rfl
  · cases bad
    · exact directEdge (takeDirectReservation merge) rfl
    · exact directEdge (releaseSampleStep rfl rfl rfl rfl) rfl
  · cases bad
    · exact directEdge (directStartAndSend merge).1 rfl
    · exact directEdge (unreservedIntent merge) rfl
  · cases bad
    · exact directEdge (directStartAndSend merge).2 rfl
    · exact directEdge (unreservedSend merge) rfl
  · cases bad <;> exact directEdge (.ingress _ _ rfl) rfl
  · have urgent : NativeUrgency.handles (.ready 8) (.acceptReady 8) := .inl rfl
    cases bad
    · exact ⟨handleDirectReady merge, rfl, .inr (.inr ⟨.ready 8, rfl, urgent⟩)⟩
    · exact ⟨unreservedReady merge, rfl, .inr (.inr ⟨.ready 8, rfl, urgent⟩)⟩
  · exact directEdge (submitTurnStop merge bad) (by cases bad <;> rfl)
  · exact directEdge (commitTurnStop merge bad) (by cases bad <;> rfl)
  · exact directEdge (retireTurnEdge merge bad) (by cases bad <;> rfl)
  · exact directEdge (releaseTurnEdge merge bad) (by cases bad <;> rfl)
  · exact (turnStopExchange merge bad).1
  · exact (turnStopExchange merge bad).2.1
  · exact (turnStopExchange merge bad).2.2
  · omega

private noncomputable def turnPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (turnPolicy bad) 15 where
  state := turnState merge bad
  sender := turnSender
  owner := turnOwner
  event := turnEvent bad
  senderEvent := turnSenderEvent
  valid := turnPrefixStep merge bad

#print axioms turnPrefix

private theorem turnOnlyIssue (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) :
    (world (clearedTurn merge bad)).dispatch.issues i =
      if i = 0 then some (active.withStop key (.person 0)) else none := by
  by_cases root : i = 0
  · subst i; cases bad <;> rfl
  · rw [ite_eq_right root]
    have absent : (world (turnStopRequest merge bad)).dispatch.issues i = none := by
      cases bad <;>
        change put (put (fun _ : IssueId => none) 0 (some todo)) 0 (some active) i = none <;>
        simp [put, root]
    have frame : (world (clearedTurn merge bad)).dispatch.issues =
        ((world (turnStopRequest merge bad)).stopFamily key active (.person 0)).dispatch.issues := by
      cases bad <;> rfl
    rw [frame]
    simp [World.stopFamily, key, put, root, absent]

private theorem noActiveTurnIssue (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (row : Issue)
    (found : (world (clearedTurn merge bad)).dispatch.issues i = some row) : ¬ row.active := by
  rw [turnOnlyIssue] at found
  by_cases root : i = 0
  · subst i
    have exactRow : active.withStop key (.person 0) = row := Option.some.inj found
    subst row
    intro impossible
    rcases impossible with h | h | h | h <;> cases h
  · rw [ite_eq_right root] at found
    cases found

private theorem noTurnCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (x : Issue)
    (route : Admission.Route) : ¬ (fleet (clearedTurn merge bad)).admission.candidate i x route := by
  rintro ⟨⟨found, _, _⟩, launch, _⟩
  cases route
  · change (world (clearedTurn merge bad)).dispatch.issues i = some x at found
    rw [turnOnlyIssue] at found
    by_cases root : i = 0
    · subst i
      have exactRow : active.withStop key (.person 0) = x := Option.some.inj found
      subst x
      cases launch
    · rw [ite_eq_right root] at found
      cases found
  · exact noActiveTurnIssue merge bad i x found launch

private theorem turnReplyFrame (merge : OpaqueMerge.State) (bad : Bool) (id : Nat) :
    (fleet (clearedTurn merge bad)).finalRequests id = put (fun _ : Nat => none) 8 (some StopCleanup.request) id ∧
    (fleet (clearedTurn merge bad)).finalReplies id = put (fun _ : Nat => none) 8 (some .committed) id := by
  cases bad <;> exact ⟨rfl, rfl⟩

private theorem turnMailSettled (merge : OpaqueMerge.State) (bad : Bool) (req : RequestRef)
    (durable : DurableReply (clearedTurn merge bad) req ≠ none) : turnMail.reply req ≠ none := by
  cases req with
  | work id => cases bad <;> exact (durable rfl).elim
  | parent k => cases bad <;> exact (durable rfl).elim
  | grant id => cases bad <;> exact (durable rfl).elim
  | terminal id =>
    by_cases stop : id = 8
    · subst id; intro impossible; cases impossible
    · change ((fleet (clearedTurn merge bad)).finalReplies id).map ReplyPayload.terminal ≠ none at durable
      rw [(turnReplyFrame merge bad id).2] at durable
      exact (durable (by simp [put, stop])).elim

private theorem turnSettled (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.Settled (clearedTurn merge bad) turnMail := by
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_
    noReleaseActor := ?_, ready := ⟨0, ?_⟩, attemptsEnded := ?_
    noCandidates := noTurnCandidate merge bad
    noSlots := ?_, noEligibleAge := ?_, noRetry := (by intro; cases bad <;> exact .inl rfl), noPersonWait := ?_
    noAskIntent := ?_, noReport := ?_, noWorkChoice := ?_, noWorkRequests := ?_
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_
    noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_
    noSavedReady := (by intro; cases bad <;> rfl)
    drainControlEmpty := (by intro; cases bad <;> rfl)
    noWorkerCancellation := (by intro; cases bad <;> rfl)
    grantAnswered := ?_, terminalAnswered := ?_
    mailReceived := turnMailSettled merge bad, mailNotOffered := ?_, mailNotExpired := ?_ }
  all_goals try (cases bad <;> rfl)
  all_goals try (intro k; cases bad <;> rfl)
  all_goals try (intro k since; cases bad <;> rfl)
  · intro id a found
    by_cases chosen : id = 8
    · subst id
      cases bad <;>
        have same : some { attempt with phase := .ended } = some a := found <;>
        exact (congrArg Attempt.phase (Option.some.inj same)).symm
    · cases bad <;>
        change put (put (put (fun _ : SessionId => none) 8 (some attempt)) 8 (some { attempt with phase := .running }))
          8 (some { attempt with phase := .ended }) id = some a at found <;>
        simp [put, chosen] at found
  · intro _ _ h; cases bad <;> cases h
  · intro _ _ h; cases bad <;> cases h
  · intro id res recorded need _
    cases bad
    · change put (fun _ : Nat => none) 9 (some directSlot) id = some res at recorded
      by_cases hold : id = 9
      · subst id
        have same : directSlot = res := Option.some.inj recorded
        subst res
        cases need
      · simp [put, hold] at recorded
    · cases recorded
  · intro id _ recorded missing
    rw [(turnReplyFrame merge bad id).1] at recorded
    rw [(turnReplyFrame merge bad id).2] at missing
    by_cases stop : id = 8
    · subst id; cases missing
    · simp [put, stop] at recorded
  · exact CloseMail.receivedClearsOffers (fun _ => rfl)
  · exact CloseMail.receivedClearsExpirations (fun _ => rfl)

private noncomputable def turnTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (turnPolicy bad) := by
  cases bad
  · exact SettledTail.quietRun (turnSettled merge false) .original
  · exact SettledTail.quietRun (turnSettled merge true) .unreservedTurn

private theorem turnTailInitial (merge : OpaqueMerge.State) (bad : Bool) :
    (turnTail merge bad).originalUntil = 0 ∧ (turnTail merge bad).state 0 = (turnPrefix merge bad).state 15 ∧
      (turnTail merge bad).sender 0 = (turnPrefix merge bad).sender 15 := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

private noncomputable def turnRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (turnPolicy bad) :=
  let init := turnTailInitial merge bad
  (turnPrefix merge bad).join (turnTail merge bad) init.1 init.2.1 init.2.2

private theorem turnCarry (merge : OpaqueMerge.State) (bad : Bool) : (turnPrefix merge bad).ReleaseCarry := by
  intro n before ep active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | omega | (cases bad <;> cases active)

theorem directTurnArmsTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (turnRun merge bad) := by
  let init := turnTailInitial merge bad
  have tail : Temporal (turnTail merge bad) := by
    cases bad
    · exact SettledTail.quietRunTemporal (turnSettled merge false) .original
    · exact SettledTail.quietRunTemporal (turnSettled merge true) .unreservedTurn
        (fun _ => noActiveTurnIssue merge true)
  exact (turnPrefix merge bad).temporalJoin (turnTail merge bad) init.1 init.2.1 init.2.2 (turnCarry merge bad) tail

#print axioms directTurnArmsTemporal

private theorem turnBefore (merge : OpaqueMerge.State) (bad : Bool) :
    (∀ n ≤ 15, (turnRun merge bad).state n = turnState merge bad n ∧ (turnRun merge bad).sender n = turnSender n) ∧
    (∀ n < 15, (turnRun merge bad).owner n = turnOwner n ∧ (turnRun merge bad).event n = turnEvent bad n ∧
      (turnRun merge bad).senderEvent n = turnSenderEvent n) :=
  let init := turnTailInitial merge bad
  (turnPrefix merge bad).joinBefore (turnTail merge bad) init.1 init.2.1 init.2.2

private theorem turnAfter (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (after : 15 ≤ n) :
    (turnRun merge bad).owner n = .daemon ∧ (turnRun merge bad).event n = .fleet .tick ∧
    (turnRun merge bad).senderEvent n = none := by
  let p := turnPrefix merge bad
  let t := turnTail merge bad
  let init := turnTailInitial merge bad
  let k := n - 15
  have shift : n = 15 + k := by dsimp [k]; omega
  rw [shift]
  exact ⟨(p.joinOwnerAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl),
    (p.joinEventAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl),
    (p.joinSenderEventAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl)⟩

@[local simp] private theorem turnOwnerAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (turnRun merge bad).owner n = if n < 15 then turnOwner n else .daemon := by
  split
  · exact ((turnBefore merge bad).2 n (by assumption)).1
  · exact (turnAfter merge bad n (by omega)).1

@[local simp] private theorem turnEventAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (turnRun merge bad).event n = if n < 15 then turnEvent bad n else .fleet .tick := by
  split
  · exact ((turnBefore merge bad).2 n (by assumption)).2.1
  · exact (turnAfter merge bad n (by omega)).2.1

@[local simp] private theorem turnWireAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (turnRun merge bad).senderEvent n = if n < 15 then turnSenderEvent n else none := by
  split
  · exact ((turnBefore merge bad).2 n (by assumption)).2.2
  · exact (turnAfter merge bad n (by omega)).2.2

private def turnCommands : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.dispatch directEvent)
  | 2 => some (.eligibility verdict)
  | 6 => some (.ready 8)
  | 8 => some (.agent StopCleanup.submit)
  | 13 => some (.senderAccepted turnRequest)
  | _ => none

private def turnInput : InputTrace := FairContinuation.sampleScript turnCommands (fun _ => true) {}

@[local simp] private theorem turnInputAt (n : Nat) : turnInput.at n = turnCommands n := by simp [turnInput]
@[local simp] private theorem turnPast (n : Nat) : ¬ n + 15 < 15 := by omega

attribute [local simp] turnOwner turnEvent turnSenderEvent turnCommands directEvent reserveDirect turnReleaseEvent turnRequest
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc
attribute [local simp] RuleRunner.EligibilityVerdict.event releaseSample StopCleanup.submit StopCleanup.answer

local macro "turn_index " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | beyond)

local macro "turn_outside " n:Lean.Parser.Tactic.elimTarget "," b:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| turn_index $n <;> cases $b <;> simp (disch := omega))

private theorem turnLimits (merge : OpaqueMerge.State) (bad : Bool) :
    ((turnRun merge bad).state 0).native.limits = some turnInput.limits := by
  rw [((turnBefore merge bad).1 0 (by decide)).1]
  rfl

set_option maxHeartbeats 1000000 in
private theorem turnFits (merge : OpaqueMerge.State) (bad : Bool) : FitsInputs (turnRun merge bad) turnInput := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, turnLimits merge bad⟩
  · intro n entry; turn_outside n, bad
  · intro n entry; turn_outside n, bad <;> (intro _ h; cases h <;> simp_all)
  · intro n id; turn_outside n, bad
  · intro n stop; turn_outside n, bad
  · intro n id
    turn_outside n, bad
    all_goals
      intro same
      subst id
      exact ⟨6, by decide, rfl⟩
  · intro n ask; turn_outside n, bad
  · intro n ep; turn_outside n, bad
  · intro n ep; turn_outside n, bad
  · intro n id; turn_outside n, bad
  · intro n; turn_outside n, bad
  · intro n e; turn_outside n, bad
  · intro n req; turn_outside n, bad
  · intro n req; turn_outside n, bad
  · intro n req; turn_outside n, bad
  · intro n e; turn_outside n, bad
  · intro n e; turn_outside n, bad <;> (intro same; cases same; trivial)

theorem directTurnArmsCausal (merge : OpaqueMerge.State) (bad : Bool) : CausalInputs (turnRun merge bad) turnInput := by
  refine ⟨turnFits merge bad, ?_, ?_, ?_⟩
  · intro n id
    turn_outside n, bad
    all_goals
      intro hit
      subst id
      exact ⟨5, by decide, key, rfl, rfl, rfl⟩
  · intro n stop; turn_outside n, bad
  · intro n req
    turn_outside n, bad
    all_goals
      intro hit
      subst req
      exact ⟨13, Nat.le_refl _, by intro impossible; cases impossible⟩

private theorem turnBoot (merge : OpaqueMerge.State) (bad : Bool) : Boots (turnRun merge bad) := by
  have start := (turnBefore merge bad).1 0 (by decide)
  unfold Boots
  dsimp only
  rw [start.1, start.2]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

private def turnMerge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private noncomputable def goodTurn : Runner Original := turnRun turnMerge false
private noncomputable def badTurn : Runner mutant := turnRun turnMerge true
private def turnProbe : EscalationKey × SessionId := (key, 8)

private theorem directTurnFault : SingleFault mutant := by
  unfold SingleFault
  right
  refine ⟨fun impossible => impossible rfl, ?_⟩
  right
  refine ⟨fun impossible => impossible rfl, ?_⟩
  right
  refine ⟨fun impossible => impossible rfl, ?_⟩
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst property <;> exact fun impossible => impossible rfl

private theorem directTurnTrigger (bad : Bool) :
    let r := turnRun turnMerge bad
    (timed (r.state 3)).current key ∧ ¬ Working (r.state 3) key ∧
    (world (r.state 3)).daemon.attempts 8 = none ∧
    ∃ before < 3, ∃ x,
      (world (r.state before)).dispatch.issues key.issue = some x ∧ ¬ x.active ∧
      (timed (r.state (before + 1))).current key ∧
      ¬ (fleet (r.state (before + 1))).hasAdmittedSlot key := by
  cases bad <;> refine ⟨⟨active, rfl, rfl, .inl rfl⟩, ?_, rfl, 1, by decide, todo, rfl, ?_,
    ⟨active, rfl, rfl, .inl rfl⟩, ?_⟩ <;> first
  | (rintro (⟨_, present, _, _⟩ | ⟨_, present, _, _, _, _⟩)
     all_goals (change _ ∈ ([] : List Admission.Reservation) at present; cases present))
  | (rintro (h | h | h | h) <;> change IssueStatus.todo = _ at h <;> cases h)
  | (rintro ⟨_, held, _⟩; cases held)

private theorem directTurnShared :
    (∀ n ≤ 3, goodTurn.state n = badTurn.state n ∧ goodTurn.sender n = badTurn.sender n) ∧
    (∀ n < 3, goodTurn.owner n = badTurn.owner n ∧ goodTurn.event n = badTurn.event n ∧
      goodTurn.senderEvent n = badTurn.senderEvent n) := by
  constructor
  · intro n before
    rcases n with _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | _ | _ | n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem goodFirstTurn : FirstArchitectTurn goodTurn 7 turnProbe := by
  constructor
  · intro impossible
    cases impossible
  · rfl

private theorem badFirstTurn : FirstArchitectTurn badTurn 7 turnProbe := by
  constructor
  · intro impossible
    cases impossible
  · rfl

private theorem badTurnUnreserved : ¬ (fleet (badTurn.state 7)).hasAdmittedSlot key := by
  rintro ⟨_, held, _⟩
  cases held

/-- A complete same-input direct-turn control, usable for either property
that includes the unchanged universal first-turn safety requirement. -/
theorem unreservedTurnOfSafety (property : ∀ {rules}, Scenario rules)
    (original : CertifiedOriginal Temporal property)
    (checksTurn : ∀ {rules} (r : Runner rules) (b : Boundary), property r b → FirstTurnSafe r) :
    UnreservedTurn property := by
  have goodBoot := turnBoot turnMerge false
  have badBoot := turnBoot turnMerge true
  have goodCausal := directTurnArmsCausal turnMerge false
  have badCausal := directTurnArmsCausal turnMerge true
  have goodFair := directTurnArmsTemporal turnMerge false
  have badFair := directTurnArmsTemporal turnMerge true
  have arrives : CausalArrivals goodTurn badTurn turnInput turnInput :=
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  refine ⟨directTurnFault, original, goodTurn, badTurn, turnInput, turnInput, 3, turnProbe,
    goodBoot, badBoot, goodCausal, badCausal, rfl, ⟨rfl, rfl, fun _ _ => rfl, fun _ _ _ _ _ _ => Iff.rfl⟩,
    arrives, directTurnShared.1, directTurnShared.2, goodFair, badFair,
    directTurnTrigger false, directTurnTrigger true,
    ⟨7, by decide, goodFirstTurn, directSlot, List.mem_cons_self .., rfl, rfl⟩,
    ⟨7, by decide, badFirstTurn, badTurnUnreserved⟩,
    original goodTurn turnInput goodBoot goodCausal goodFair, ?_⟩
  intro working
  exact badTurnUnreserved ((checksTurn _ _ working) 7 8 key .architect badFirstTurn.1 badFirstTurn.2).2

theorem directWorkingOfOriginal (original : CertifiedOriginal Temporal DirectWorking) : r12_10_directWorking :=
  unreservedTurnOfSafety DirectWorking original (fun _ _ holds => holds.2)

#print axioms directTurnArmsCausal
#print axioms unreservedTurnOfSafety
#print axioms directWorkingOfOriginal

end Engine.V7.Contracts.Proofs.R12a2
