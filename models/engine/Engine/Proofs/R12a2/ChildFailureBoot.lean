import Engine.Proofs.R12a2.Capacity
import Engine.Proofs.R12a2.ReleaseRetry

namespace Engine.V7.Contracts.Proofs.R12a2.ChildFailureBoot

open Engine.V6 TimedFleet RuleRunner
open Engine.V7.Proofs.R12b (atClock settledClockStep)

private def child : EscalationKey := ⟨0, 0⟩
private def parent : EscalationKey := ⟨1, 0⟩
private def duty : ParentDutyKey := ⟨parent, child, .childArchitectFailed, 0⟩
private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def working : Issue := { todo with row := todo.row.edit .in_progress false }
private def parentGrant : Admission.Reservation := ⟨8, parent, todo.row.basis, .needsGrant⟩
private def childGrant : Admission.Reservation := ⟨9, child, todo.row.basis, .needsGrant⟩

private def boot (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := { engine := { world := {}, capacity := 2 } }, startLimit := 1, backoffCap := 1 }
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {} } }

private def nativeCapture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def createEvent (i : IssueId) : TimedFleet.Event := .base (.engine (.engine (.create i)))

private def createRow (s : RuleRunner.State) (i : IssueId) (link : Option IssueId) : RuleRunner.State :=
  let w := world s
  let f := fleet s
  nativeCapture s (createEvent i) { s.fleet with fleet := { f with engine := { f.engine with
    world := { w with dispatch := w.dispatch.createIssue i link todo.row } } } }

private theorem createStep (s : RuleRunner.State) (i : IssueId) (link : Option IssueId)
    (absent : (world s).dispatch.issues i = none) (cfg : s.native.limits = some {})
    (detached : s.modeIssue = none) (ungapped : s.gap = none) (unbuffered : s.native.pendingInput = none) :
    RuleRunner.Step Original s .dispatch (.fleet (createEvent i)) (createRow s i link) := by
  have raw : TimedFleet.Step s.fleet .dispatch (createEvent i) (createRow s i link).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ i link todo.row absent rfl) rfl)
      trivial trivial) trivial trivial
  refine .fleet _ (.native raw) (by intro j tracked; rw [detached] at tracked; cases tracked) ungapped
    trivial (.inl rfl) ?_ ?_
  · simp [Rules.permitsNativeFleet, cfg, Rules.allowsNormal, unbuffered, createEvent]
  · rw [Rules.permitsDrainFleet, cfg]
    refine ⟨?_, ?_, ?_⟩
    · intro j row found
      have other : j ≠ i := by
        rintro rfl
        rw [absent] at found
        cases found
      refine ⟨row, ?_, rfl, rfl⟩
      change put (world s).dispatch.issues i (some todo) j = some row
      rw [put, ite_eq_right other]
      exact found
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private def verdict (i : IssueId) : EligibilityVerdict :=
  { issue := i, eligibility := ⟨todo.row.basis, true⟩, source := .other, ordinal := 1 }

private def publish (s : RuleRunner.State) (i : IssueId) : RuleRunner.State :=
  let v := verdict i
  let t := { s.fleet with fleet := { s.fleet.fleet with
    eligibility := put s.fleet.fleet.eligibility i (some v.eligibility) } }
  { s with fleet := t, gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 },
    native := { s.native.captureFleet s.fleet v.event t with
      blockers := fun j => if j = i then v.nextBlockers s else s.native.blockers j
      lastVerdict := put s.native.lastVerdict i (some v.ordinal) } }

private theorem publishStep (s : RuleRunner.State) (i : IssueId)
    (found : (world s).dispatch.issues i = some todo) (allowed : (verdict i).authorized s)
    (cfg : s.native.limits = some {}) (detached : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.eligibility (verdict i)) (publish s i) := by
  have move : TimedFleet.Step s.fleet .dispatch (verdict i).event (publish s i).fleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ i todo true found) trivial trivial) trivial trivial
  refine .eligibility _ _ allowed (.native move) ?_ (.inl ⟨id, rfl⟩)
    (by intro j tracked; rw [detached] at tracked; cases tracked) ?_
  · change put (fleet s).eligibility i (some (verdict i).eligibility) i = some (verdict i).eligibility
    simp [put]
  · rw [Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private theorem reserveStep (s : RuleRunner.State) (i id : Nat)
    (candidate : (fleet s).admission.candidate i todo .needsGrant)
    (unique : ∀ j x route, (fleet s).admission.candidate j x route → j = i)
    (free : (fleet s).occupied.length < (fleet s).engine.capacity) (fresh : (fleet s).grants id = none)
    (openRelease : (fleet s).startsOpen) (cfg : s.native.limits = some {})
    (detached : s.modeIssue = none) (ungapped : s.gap = none) (quiet : s.native.pendingInput = none)
    (blank : (s.native.drain.rows i).effects (.admissionGrant 0, id) = none)
    (live : (s.native.drain.ledger s.fleet i).activeAt todo ⟨id, .admissionGrant 0, .a2, 0⟩) :
    RuleRunner.Step Original s .daemon (.fleet (.base (.admission (.reserve id))))
      (reserveSample s ⟨id, todo.key i, todo.row.basis, .needsGrant⟩) := by
  have rank : ∀ j x route, (fleet s).admission.candidate j x route →
      (fleet s).admission.precedesOrTies i .needsGrant j route := by
    intro j x route other
    have same := unique j x route other
    subst j
    have exactRow := Option.some.inj (other.1.1.symm.trans candidate.1.1)
    subst x
    cases route
    · exact (fleet s).admission.precedesSelf i .needsGrant
    · rcases other.2.1 with h | h | h | h <;> cases h
  have raw : TimedFleet.Step s.fleet .daemon (.base (.admission (.reserve id)))
      (reserveSample s ⟨id, todo.key i, todo.row.basis, .needsGrant⟩).fleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.reserve _ i id todo .needsGrant candidate free fresh rank)
      trivial openRelease) trivial trivial
  refine .fleet _ (.native raw) (by intro j attached; rw [detached] at attached; cases attached)
    ungapped trivial (.inl rfl) ?_ ?_
  · simp [Rules.permitsNativeFleet, cfg, Rules.allowsNormal, quiet]
  · rw [Rules.permitsDrainFleet, cfg]
    exact authoredReservation fresh candidate.1.1 rfl rfl blank live

private def parentAdded (merge : OpaqueMerge.State) := createRow (boot merge) 1 none
private def childAdded (merge : OpaqueMerge.State) := createRow (parentAdded merge) 0 (some 1)
private def parentEligible (merge : OpaqueMerge.State) := publish (childAdded merge) 1
private def parentHeld (merge : OpaqueMerge.State) := reserveSample (parentEligible merge) parentGrant
private def parentWorking (merge : OpaqueMerge.State) := answerSample (parentHeld merge) parentGrant
private def childEligible (merge : OpaqueMerge.State) := publish (parentWorking merge) 0
private def childHeld (merge : OpaqueMerge.State) := reserveSample (childEligible merge) childGrant
private def bothWorking (merge : OpaqueMerge.State) := answerSample (childHeld merge) childGrant

private theorem parentPublishes (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childAdded merge) .dispatch (.eligibility (verdict 1)) (parentEligible merge) := by
  apply publishStep _ _ rfl ?_ rfl rfl
  refine ⟨rfl, ?_, todo, rfl, rfl, trivial⟩
  change true = true ↔ ∀ b ∈ ([] : List IssueId), _
  simp

private theorem childPublishes (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentWorking merge) .dispatch (.eligibility (verdict 0)) (childEligible merge) := by
  apply publishStep _ _ rfl ?_ rfl rfl
  refine ⟨rfl, ?_, todo, rfl, rfl, trivial⟩
  change true = true ↔ ∀ b ∈ ([] : List IssueId), _
  simp

private theorem parentReserves (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentEligible merge) .daemon (.fleet (.base (.admission (.reserve 8)))) (parentHeld merge) := by
  apply reserveStep _ 1 8 ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ member => by cases member⟩ ?_
    (by decide) rfl ⟨0, rfl⟩ rfl rfl rfl rfl rfl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  intro j x route candidate
  by_contra other
  have published := candidate.1.2.2
  change put (fun _ : IssueId => none) 1 (some (verdict 1).eligibility) j = some _ at published
  simp [put, other] at published

private theorem childReserves (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childEligible merge) .daemon (.fleet (.base (.admission (.reserve 9)))) (childHeld merge) := by
  have eligible : (fleet (childEligible merge)).admission.candidate 0 todo .needsGrant := by
    refine ⟨⟨rfl, rfl, rfl⟩, rfl, ?_⟩
    intro r held
    have same := List.mem_singleton.mp held
    subst r
    decide
  apply reserveStep _ 0 9 eligible ?_ (by decide) rfl ⟨0, rfl⟩ rfl rfl rfl rfl rfl
    ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  intro j x route candidate
  by_contra other
  by_cases root : j = 1
  · subst j
    exact candidate.2.2 parentGrant (List.mem_cons_self ..) rfl
  · have published := candidate.1.2.2
    change put (put (fun _ : IssueId => none) 1 (some (verdict 1).eligibility)) 0
      (some (verdict 0).eligibility) j = some _ at published
    simp [put, other, root] at published

private theorem parentCommits (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentHeld merge) .dispatch (.fleet (grantAnswerEvent parentGrant)) (parentWorking merge) := by
  have told : ToldGrant (parentHeld merge) parentGrant todo :=
    ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
      ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
  exact (configuredGrantAnswer (rules := Original) (nextRow := working.row) (grant := ⟨0, 2⟩) told rfl rfl rfl).1

private theorem childCommits (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childHeld merge) .dispatch (.fleet (grantAnswerEvent childGrant)) (bothWorking merge) := by
  have told : ToldGrant (childHeld merge) childGrant todo :=
    ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
      ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
  exact (configuredGrantAnswer (rules := Original) (nextRow := working.row) (grant := ⟨0, 2⟩) told rfl rfl rfl).1

/-- Both reservations fit the same configured two-slot boot; only the
first is available until the child receives its own current verdict. -/
theorem linkedIssuesAdmitted (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (boot merge) (bothWorking merge) ∧
    (fleet (bothWorking merge)).hasAdmittedSlot parent ∧
    (fleet (bothWorking merge)).hasAdmittedSlot child ∧
    duty.current (world (bothWorking merge)) := by
  have p := createStep (boot merge) 1 none rfl rfl rfl rfl rfl
  have c := createStep (parentAdded merge) 0 (some 1) rfl rfl rfl rfl rfl
  have pPath : RuleRunner.Path Original (boot merge) (parentWorking merge) :=
    .next (.next (.next (.next (.next .initial p) c) (parentPublishes merge)) (parentReserves merge)) (parentCommits merge)
  refine ⟨.next (.next (.next pPath (childPublishes merge)) (childReserves merge)) (childCommits merge),
    ⟨parentGrant, List.mem_cons_of_mem _ (List.mem_cons_self ..), rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    ⟨childGrant, List.mem_cons_self .., rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    rfl, working, working, rfl, rfl, rfl, rfl, .inl rfl, ?_⟩
  intro impossible
  cases impossible

#print axioms linkedIssuesAdmitted

private def childSent (s : RuleRunner.State) (id : SessionId) :=
  ReleaseRetry.transmitted (ReleaseRetry.allocated s child id) child id

private def childExpired (s : RuleRunner.State) (id : SessionId) :=
  ReleaseRetry.timedOut (atClock (childSent s id) (s.fleet.now + 1)) id (ReleaseRetry.startTicket s child)

private def childBackoff (s : RuleRunner.State) (id : SessionId) :=
  atClock (childExpired s id) (s.fleet.now + 2)

private theorem childSentNoWorker {s : RuleRunner.State} {id : Nat}
    (old : ∀ j subject, (world s).daemon.attempts j ≠ some ⟨subject, .worker, .running⟩) :
    ∀ j subject, (world (childSent s id)).daemon.attempts j ≠ some ⟨subject, .worker, .running⟩ := by
  intro j subject seen
  change put (world s).daemon.attempts id (some ⟨child, .architect, .pending⟩) j = some _ at seen
  by_cases same : j = id
  · subst j
    rw [put, if_pos rfl] at seen
    cases congrArg Attempt.role (Option.some.inj seen)
  · rw [put, ite_eq_right same] at seen
    exact old j subject seen

private theorem childExpiredNoWorker {s : RuleRunner.State} {id : Nat}
    (old : ∀ j subject, (world s).daemon.attempts j ≠ some ⟨subject, .worker, .running⟩) :
    ∀ j subject, (world (childExpired s id)).daemon.attempts j ≠ some ⟨subject, .worker, .running⟩ := by
  intro j subject seen
  unfold childExpired at seen
  rw [ReleaseRetry.expiredAttemptFrame] at seen
  by_cases same : j = id
  · subst j
    rw [put, if_pos rfl] at seen
    cases congrArg Attempt.role (Option.some.inj seen)
  · rw [put, ite_eq_right same] at seen
    exact childSentNoWorker old j subject seen

private theorem childTrial {s : RuleRunner.State} {id : SessionId}
    (cut : ReleaseRetry.RetryCut s child id working) (limit : s.fleet.startLimit = 1)
    (unqueued : s.native.pendingRelease = none) (saved : s.native.savedReady id = none)
    (old : ∀ j subject, (world s).daemon.attempts j ≠ some ⟨subject, .worker, .running⟩)
    (freshGrant : (s.native.drain.rows 0).effects (.executionGrant, id) = none)
    (freshReceipt : (s.native.drain.rows 0).receipts (.start, id) = none)
    (freshDisposition : (s.native.drain.rows 0).dispositions (.start, id) = none) :
    RuleRunner.Path Original s (childBackoff s id) := by
  obtain ⟨allocate, send⟩ := ReleaseRetry.retryThenSend cut rfl rfl rfl rfl freshGrant freshReceipt freshDisposition
  let sent := childSent s id
  let due := atClock sent (s.fleet.now + 1)
  let failed := childExpired s id
  have delivery := ReleaseRetry.transmittedPending (key := child) cut.unanswered
  have unqueuedAfter (t : RuleRunner.State) (e : TimedFleet.Event)
      (h : t.native.pendingRelease = none) (next : TimedFleet.State) :
        (t.native.captureFleet t.fleet e next).pendingRelease = none := by
    change t.native.pendingRelease.bind _ = none
    rw [h]
    rfl
  have unqueuedAlloc : (ReleaseRetry.allocated s child id).native.pendingRelease = none :=
    unqueuedAfter s (.start child id) unqueued _
  have unqueuedSent : sent.native.pendingRelease = none :=
    unqueuedAfter (ReleaseRetry.allocated s child id) (.send id) unqueuedAlloc _
  have unqueuedTick : due.native.pendingRelease = none := unqueuedSent
  have unqueuedFail : failed.native.pendingRelease = none := unqueuedAfter due (.timeout id) unqueuedTick _
  have tick : RuleRunner.Step Original sent .daemon (.fleet .tick) due :=
    settledClockStep sent s.fleet.now cut.unattached cut.ungapped cut.quiet unqueuedSent (childSentNoWorker old)
  have late : (ReleaseRetry.startTicket s child).dueAt ≤ due.fleet.now := by
    change s.fleet.now + s.fleet.startLimit ≤ s.fleet.now + 1
    rw [limit]
  have expiry : RuleRunner.Step Original due .daemon (.fleet (.timeout id)) failed :=
    ReleaseRetry.timeout ⟨cut.configured, cut.quiet, cut.ungapped, cut.unattached, delivery.1, delivery.2,
      RuleRunner.State.noProtectedReady saved, late⟩
  have backoff : RuleRunner.Step Original failed .daemon (.fleet .tick) (childBackoff s id) :=
    settledClockStep failed (s.fleet.now + 1) cut.unattached cut.ungapped cut.quiet unqueuedFail (childExpiredNoWorker old)
  exact .next (.next (.next (.next (.next .initial allocate) send) tick) expiry) backoff

private theorem retryUnlaunched (merge : OpaqueMerge.State) :
    ReleaseRetry.RetryCut (bothWorking merge) child 3 working := by
  refine {
    configured := rfl, quiet := rfl, ungapped := rfl, unattached := rfl, queuePermit := trivial,
    openRelease := ⟨0, rfl⟩, slot := ⟨childGrant, List.mem_cons_self .., rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    listedSlot := List.mem_cons_self .., issue := rfl, current := rfl, active := .inl rfl,
    unborn := rfl, noPriorTicket := rfl, unanswered := rfl, decider := ⟨working, rfl, rfl, rfl, rfl, rfl⟩,
    idFresh := (by intro _ _ _ impossible; cases impossible), noPriorEffect := rfl,
    modeGuard := Rules.permitsEpochZero _ _ _ rfl,
    openMode := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
    notWorking := (by rintro ⟨_, _, found, _⟩; cases found),
    notWaiting := (by rintro ⟨_, _, absent, _⟩; cases absent), due := Nat.le_refl _ }

private def firstFailed (merge : OpaqueMerge.State) := childBackoff (bothWorking merge) 3
private def secondFailed (merge : OpaqueMerge.State) := childBackoff (firstFailed merge) 4

private theorem retryAfterFirstFailure (merge : OpaqueMerge.State) :
    ReleaseRetry.RetryCut (firstFailed merge) child 4 working := by
  refine {
    configured := rfl, quiet := rfl, ungapped := rfl, unattached := rfl, queuePermit := trivial,
    openRelease := ⟨0, rfl⟩, slot := ⟨childGrant, List.mem_cons_self .., rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    listedSlot := List.mem_cons_self .., issue := rfl, current := rfl, active := .inl rfl,
    unborn := rfl, noPriorTicket := rfl, unanswered := rfl, decider := ⟨working, rfl, rfl, rfl, rfl, rfl⟩,
    idFresh := (by intro _ _ _ impossible; cases impossible), noPriorEffect := rfl,
    modeGuard := Rules.permitsEpochZero _ _ _ rfl,
    openMode := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
    notWorking := ?_, notWaiting := (by rintro ⟨_, _, absent, _⟩; cases absent), due := Nat.le_refl _ }
  rintro ⟨j, a, found, _, _, phase⟩
  change put (put (fun _ : SessionId => none) 3 (some ⟨child, .architect, .pending⟩))
    3 (some ⟨child, .architect, .ended⟩) j = some a at found
  by_cases same : j = 3
  · subst j
    have ended : AttemptPhase.ended = a.phase := congrArg Attempt.phase (Option.some.inj found)
    rcases phase with live | pending
    · cases ended.trans live
    · cases ended.trans pending
  · simp [put, same] at found

private theorem appendPath {s mid t : RuleRunner.State} (before : RuleRunner.Path Original s mid)
    (after : RuleRunner.Path Original mid t) : RuleRunner.Path Original s t := by
  induction after with
  | initial => exact before
  | next _ edge prior => exact .next prior edge

/-- Two actual sent child starts time out before the same child and
parent run keys make the failure notice due. -/
theorem repeatedChildFailureFromBoot (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (boot merge) (secondFailed merge) ∧
    (fleet (secondFailed merge)).engine.failures 3 = some .firstTurnTimedOut ∧
    (fleet (secondFailed merge)).engine.failures 4 = some .firstTurnTimedOut ∧
    (∃ retry, (fleet (secondFailed merge)).engine.retries child = some retry ∧ 2 ≤ retry.consecutive) ∧
    NativeTiming.parentDue {} (secondFailed merge).fleet duty ∧
    (fleet (secondFailed merge)).engine.pending duty = none ∧
    (fleet (secondFailed merge)).engine.owed duty = none := by
  have empty : ∀ id subject, (world (bothWorking merge)).daemon.attempts id ≠ some ⟨subject, .worker, .running⟩ :=
    fun _ _ impossible => by cases impossible
  have first := childTrial (retryUnlaunched merge) rfl rfl rfl empty rfl rfl rfl
  have second := childTrial (retryAfterFirstFailure merge) rfl rfl rfl
    (childExpiredNoWorker (id := 3) empty) rfl rfl rfl
  obtain ⟨path, held, _, current⟩ := linkedIssuesAdmitted merge
  refine ⟨appendPath (appendPath path first) second, rfl, rfl, ⟨_, rfl, by decide⟩,
    ⟨current, held, .inl rfl, _, rfl, by decide, by decide⟩, rfl, rfl⟩

#print axioms repeatedChildFailureFromBoot

def failedSample (merge : OpaqueMerge.State) : RuleRunner.State := secondFailed merge
def failedDuty : ParentDutyKey := duty

theorem failedSampleShape (merge : OpaqueMerge.State) :
    let s := failedSample merge
    s.native.limits = some {} ∧ s.native.pendingInput = none ∧ s.modeIssue = none ∧
    s.gap = none ∧ s.native.pendingRelease = none ∧
    ∀ id k, (world s).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ := by
  have noInitial : ∀ id k, (world (bothWorking merge)).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ :=
    fun _ _ impossible => by cases impossible
  exact ⟨rfl, rfl, rfl, rfl, rfl, childExpiredNoWorker (id := 4) (childExpiredNoWorker (id := 3) noInitial)⟩

#print axioms failedSample
#print axioms failedDuty
#print axioms failedSampleShape

end Engine.V7.Contracts.Proofs.R12a2.ChildFailureBoot
