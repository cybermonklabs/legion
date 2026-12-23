import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects
import Engine.Proofs.R12a2.ReleaseRetry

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
    ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl⟩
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
    change (if decide (9 = j ∧ s.fleet.fleet.grants j = none) &&
        (f.fleet.grants j).any (fun r => decide (r.key.issue = i)) then
      ((world s).dispatch.issues i).map (fun x => ⟨j, .admissionGrant, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases same : j = 9
    · subst j
      by_cases root : i = 0
      · subst i
        have exact := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, active, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
      · change (if decide (0 = i) then _ else none) = some effect at captured
        simp [Ne.symm root] at captured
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

end Engine.V7.Contracts.Proofs.R12a2
