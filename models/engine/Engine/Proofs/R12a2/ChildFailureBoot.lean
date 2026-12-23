import Engine.Proofs.R12a2.Capacity
import Engine.Proofs.R12a2.ReleaseRetry
import Engine.Proofs.R12a2.WaitRegistration
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Contracts.Proofs.R12a2.ChildFailureBoot

open Engine.V6 TimedFleet RuleRunner
open Engine.V7.Proofs.R12b (atClock settledClockStep)

private abbrev child : EscalationKey := ⟨0, 0⟩
private abbrev parent : EscalationKey := ⟨1, 0⟩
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

private abbrev createEvent (i : IssueId) : TimedFleet.Event := .base (.engine (.engine (.create i)))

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
        change (world s).dispatch.issues j = some row at found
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

def verdict (i : IssueId) : EligibilityVerdict :=
  { issue := i, eligibility := ⟨todo.row.basis, true⟩, source := .other, ordinal := 1 }

private def publish (s : RuleRunner.State) (i : IssueId) : RuleRunner.State :=
  let v := verdict i
  let t := { s.fleet with fleet := { s.fleet.fleet with
    eligibility := put s.fleet.fleet.eligibility i (some v.eligibility) } }
  { s with
    fleet := t
    gap := s.gap.map (fun cursor => { cursor with published := cursor.published + 1 })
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
  apply reserveStep (parentEligible merge) 1 8 ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ member => by cases member⟩ ?_
    (Nat.zero_lt_succ 1) rfl ⟨0, rfl⟩ rfl rfl rfl rfl rfl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  intro j x route candidate
  by_cases same : j = 1
  · exact same
  · have published := candidate.1.2.2
    change put (fun _ : IssueId => none) 1 (some (verdict 1).eligibility) j = some _ at published
    simp [put, same] at published

private theorem childReserves (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childEligible merge) .daemon (.fleet (.base (.admission (.reserve 9)))) (childHeld merge) := by
  have eligible : (fleet (childEligible merge)).admission.candidate 0 todo .needsGrant := by
    refine ⟨⟨rfl, rfl, rfl⟩, rfl, ?_⟩
    intro r held
    have same := List.mem_singleton.mp held
    subst r
    decide
  apply reserveStep _ 0 9 eligible ?_ (Nat.lt_succ_self 1) rfl ⟨0, rfl⟩ rfl rfl rfl rfl rfl
    ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  intro j x route candidate
  by_cases same : j = 0
  · exact same
  · by_cases root : j = 1
    · subst j
      exact (candidate.2.2 parentGrant (List.mem_cons_self ..) rfl).elim
    · have published := candidate.1.2.2
      change put (put (fun _ : IssueId => none) 1 (some (verdict 1).eligibility)) 0
        (some (verdict 0).eligibility) j = some _ at published
      simp [put, same, root] at published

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
    rw [put, ite_eq_left rfl] at seen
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
    rw [put, ite_eq_left rfl] at seen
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
    RuleRunner.Step Original s .daemon (.fleet (.start child id)) (ReleaseRetry.allocated s child id) ∧
    RuleRunner.Step Original (ReleaseRetry.allocated s child id) .daemon (.fleet (.send id)) (childSent s id) ∧
    RuleRunner.Step Original (childSent s id) .daemon (.fleet .tick) (atClock (childSent s id) (s.fleet.now + 1)) ∧
    RuleRunner.Step Original (atClock (childSent s id) (s.fleet.now + 1)) .daemon (.fleet (.timeout id))
      (childExpired s id) ∧
    RuleRunner.Step Original (childExpired s id) .daemon (.fleet .tick) (childBackoff s id) := by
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
    exact Nat.le_refl _
  have expiry : RuleRunner.Step Original due .daemon (.fleet (.timeout id)) failed :=
    ReleaseRetry.timeout ⟨cut.configured, cut.quiet, cut.ungapped, cut.unattached, delivery.1, delivery.2,
      RuleRunner.State.noProtectedReady saved, late⟩
  have backoff : RuleRunner.Step Original failed .daemon (.fleet .tick) (childBackoff s id) :=
    settledClockStep failed (s.fleet.now + 1) cut.unattached cut.ungapped cut.quiet unqueuedFail (childExpiredNoWorker old)
  exact ⟨allocate, send, tick, expiry, backoff⟩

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

private theorem childTrials (merge : OpaqueMerge.State) :
    let a := bothWorking merge
    let b := firstFailed merge
    (RuleRunner.Step Original a .daemon (.fleet (.start child 3)) (ReleaseRetry.allocated a child 3) ∧
      RuleRunner.Step Original (ReleaseRetry.allocated a child 3) .daemon (.fleet (.send 3)) (childSent a 3) ∧
      RuleRunner.Step Original (childSent a 3) .daemon (.fleet .tick) (atClock (childSent a 3) (a.fleet.now + 1)) ∧
      RuleRunner.Step Original (atClock (childSent a 3) (a.fleet.now + 1)) .daemon (.fleet (.timeout 3))
        (childExpired a 3) ∧
      RuleRunner.Step Original (childExpired a 3) .daemon (.fleet .tick) b) ∧
    (RuleRunner.Step Original b .daemon (.fleet (.start child 4)) (ReleaseRetry.allocated b child 4) ∧
      RuleRunner.Step Original (ReleaseRetry.allocated b child 4) .daemon (.fleet (.send 4)) (childSent b 4) ∧
      RuleRunner.Step Original (childSent b 4) .daemon (.fleet .tick) (atClock (childSent b 4) (b.fleet.now + 1)) ∧
      RuleRunner.Step Original (atClock (childSent b 4) (b.fleet.now + 1)) .daemon (.fleet (.timeout 4))
        (childExpired b 4) ∧
      RuleRunner.Step Original (childExpired b 4) .daemon (.fleet .tick) (secondFailed merge)) := by
  have empty : ∀ id subject, (world (bothWorking merge)).daemon.attempts id ≠ some ⟨subject, .worker, .running⟩ :=
    fun _ _ impossible => by cases impossible
  exact ⟨childTrial (retryUnlaunched merge) rfl rfl rfl empty rfl rfl rfl,
    childTrial (retryAfterFirstFailure merge) rfl rfl rfl
      (childExpiredNoWorker (id := 3) empty) rfl rfl rfl⟩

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
  obtain ⟨path, held, _, current⟩ := linkedIssuesAdmitted merge
  obtain ⟨⟨a, b, c, d, e⟩, ⟨f, g, h, i, j⟩⟩ := childTrials merge
  have throughFirst := Fleet.Path.next (.next (.next (.next (.next path a) b) c) d) e
  have complete := Fleet.Path.next (.next (.next (.next (.next throughFirst f) g) h) i) j
  refine ⟨complete, rfl, rfl, ⟨_, rfl, Nat.le_refl 2⟩,
    ⟨current, held, .inl rfl, _, rfl, Nat.zero_lt_succ 0, Nat.le_succ 1⟩, rfl, rfl⟩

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

private abbrev parentAttempt : SessionId := 5
private def parentTicket : StartClock := ⟨parent, .architect, 5⟩

private theorem parentRetry (merge : OpaqueMerge.State) :
    ReleaseRetry.RetryCut (secondFailed merge) parent parentAttempt working := by
  refine {
    configured := rfl, quiet := rfl, ungapped := rfl, unattached := rfl, queuePermit := trivial,
    openRelease := ⟨0, rfl⟩,
    slot := ⟨parentGrant, List.mem_cons_of_mem _ (List.mem_cons_self ..), rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    listedSlot := List.mem_cons_of_mem _ (List.mem_cons_self ..), issue := rfl, current := rfl, active := .inl rfl,
    unborn := rfl, noPriorTicket := rfl, unanswered := rfl, decider := ⟨working, rfl, rfl, rfl, rfl, rfl⟩,
    idFresh := (by intro _ _ _ impossible; cases impossible), noPriorEffect := rfl,
    modeGuard := Rules.permitsEpochZero _ _ _ rfl,
    openMode := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
    notWorking := ?_, notWaiting := (by rintro ⟨_, _, absent, _⟩; cases absent), due := Nat.zero_le _ }
  rintro ⟨j, a, found, same, _⟩
  change put (put (put (put (fun _ : SessionId => none) 3 (some ⟨child, .architect, .pending⟩))
    3 (some ⟨child, .architect, .ended⟩)) 4 (some ⟨child, .architect, .pending⟩))
    4 (some ⟨child, .architect, .ended⟩) j = some a at found
  by_cases second : j = 4
  · subst j
    have h := congrArg Attempt.key (Option.some.inj found)
    exact (by cases h.trans same)
  · by_cases first : j = 3
    · subst j
      have h := congrArg Attempt.key (Option.some.inj found)
      exact (by cases h.trans same)
    · simp [put, first, second] at found

private def parentAllocated (merge : OpaqueMerge.State) := ReleaseRetry.allocated (secondFailed merge) parent parentAttempt
private def parentSent (merge : OpaqueMerge.State) := ReleaseRetry.transmitted (parentAllocated merge) parent parentAttempt

private def parentBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentSent merge
  { s with native := s.native.ingest s.fleet.now (.ready parentAttempt) }

private def parentConnectedWorld (merge : OpaqueMerge.State) : World :=
  let w := world (parentBuffered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts parentAttempt (some ⟨parent, .architect, .running⟩)
    architectAuthority := put w.daemon.architectAuthority parent (some parentAttempt) } }

private def parentConnectedFleet (merge : OpaqueMerge.State) :=
  NativeTiming.acceptReady (parentBuffered merge).fleet parentAttempt parentTicket (parentConnectedWorld merge)

private def parentConnected (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentBuffered merge
  let t := parentConnectedFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected parentAttempt) t with pendingInput := none } }

private theorem parentAccepts (merge : OpaqueMerge.State) (rules : Rules) (mode : rules.mode = .original) :
    RuleRunner.Step rules (parentBuffered merge) .daemon (.acceptReady parentAttempt) (parentConnected merge) := by
  let s := parentBuffered merge
  have row : (world s).dispatch.issues 1 = some working := rfl
  have prior : (world s).daemon.attempts parentAttempt = some ⟨parent, .architect, .pending⟩ := rfl
  have running : Move (world s) .daemon (.receiveRunning parentAttempt) (parentConnectedWorld merge) :=
    .receiveRunning _ parentAttempt ⟨parent, .architect, .pending⟩ working prior rfl rfl row rfl
  have current : s.fleet.current parent := ⟨working, row, rfl, .inl rfl⟩
  refine .acceptReady _ _ parentTicket _ rfl ⟨rfl, rfl, prior⟩ rfl
    ⟨.inl current, .inr (Rules.permitsEpochZero _ _ _ rfl)⟩ (Nat.lt_succ_self 4) running
    (by intro _ impossible; cases impossible) ?_
  have cfg : s.native.limits = some {} := rfl
  rw [Rules.permitsDrainFleet, cfg, mode]
  exact StartReceipt.ready (x := working) (key := parent) (issue := 1) ⟨row, rfl, rfl⟩ rfl prior rfl
    ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩ rfl rfl

/-- A real parent start and its timely response make the exact parent an
accountable reader after the child's two recorded failures. -/
theorem failedChildHasLiveParent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (failedSample merge) .daemon (.fleet (.start parent parentAttempt))
      (parentAllocated merge) ∧
    RuleRunner.Step Original (parentAllocated merge) .daemon (.fleet (.send parentAttempt)) (parentSent merge) ∧
    RuleRunner.Step Original (parentSent merge) .daemon (.ingress (.ready parentAttempt)) (parentBuffered merge) ∧
    RuleRunner.Step Original (parentBuffered merge) .daemon (.acceptReady parentAttempt) (parentConnected merge) ∧
    (world (parentConnected merge)).currentArchitect parent parentAttempt ∧
    NativeTiming.parentDue {} (parentConnected merge).fleet failedDuty := by
  obtain ⟨allocate, send⟩ := ReleaseRetry.retryThenSend (parentRetry merge) (address := 1) rfl rfl rfl rfl rfl rfl rfl
  have due := (repeatedChildFailureFromBoot merge).2.2.2.2.1
  exact ⟨allocate, send, .ingress _ _, parentAccepts merge Original rfl, ⟨rfl, rfl⟩, due⟩

#print axioms failedChildHasLiveParent

private abbrev parentAsk : PersonAsk := ⟨parent, 0, .workDecision 20⟩
private abbrev childAsk : PersonAsk := ⟨child, 0, .workDecision 21⟩
private def parentWait (merge : OpaqueMerge.State) :=
  WaitRegistration.registered (parentConnected merge) parentAsk 40 parentAttempt

private theorem parentWaitContext (merge : OpaqueMerge.State) :
    WaitRegistration.Cut (parentConnected merge) parentAsk 40 parentAttempt := by
  exact {
    config := rfl, noGap := rfl, detached := rfl, quiet := rfl, row := ⟨working, rfl, rfl, .inl rfl⟩,
    priorIntent := rfl, noAsk := rfl, noAnswer := rfl, noWait := rfl, reader := ⟨rfl, rfl⟩,
    writtenSlot := List.mem_cons_of_mem _ (List.mem_cons_self ..),
    held := ⟨parentGrant, List.mem_cons_of_mem _ (List.mem_cons_self ..), rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    writer := .inl ⟨⟨working, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩,
    askBlank := rfl, receiptBlank := rfl, dispositionBlank := rfl, noControl := rfl }

private abbrev recoveredChildAttempt : SessionId := 6
private def recoveredChildTicket : StartClock := ⟨child, .architect, 5⟩

private theorem nextChildRetry (merge : OpaqueMerge.State) :
    ReleaseRetry.RetryCut (parentWait merge) child recoveredChildAttempt working := by
  refine {
    configured := rfl, quiet := rfl, ungapped := rfl, unattached := rfl, queuePermit := trivial,
    openRelease := ⟨0, rfl⟩,
    slot := ⟨childGrant, List.mem_cons_self .., rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    listedSlot := List.mem_cons_self .., issue := rfl, current := rfl, active := .inl rfl,
    unborn := rfl, noPriorTicket := rfl, unanswered := rfl, decider := ⟨working, rfl, rfl, rfl, rfl, rfl⟩,
    idFresh := (by intro _ _ _ impossible; cases impossible), noPriorEffect := rfl,
    modeGuard := Rules.permitsEpochZero _ _ _ rfl,
    openMode := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
    notWorking := ?_, notWaiting := (by rintro ⟨_, _, absent, _⟩; cases absent), due := Nat.le_refl _ }
  rintro ⟨j, a, found, sameKey, _, live⟩
  change put (put (put (put (put (put (fun _ : SessionId => none)
    3 (some ⟨child, .architect, .pending⟩)) 3 (some ⟨child, .architect, .ended⟩))
    4 (some ⟨child, .architect, .pending⟩)) 4 (some ⟨child, .architect, .ended⟩))
    5 (some ⟨parent, .architect, .pending⟩)) 5 (some ⟨parent, .architect, .running⟩) j = some a at found
  by_cases atParent : j = 5
  · subst j
    cases (congrArg Attempt.key (Option.some.inj found)).trans sameKey
  · have past : (⟨child, .architect, .ended⟩ : Attempt) = a := by
      by_cases second : j = 4
      · subst j; exact Option.some.inj found
      · by_cases first : j = 3
        · subst j; exact Option.some.inj found
        · simp [put, first, second, atParent] at found
    subst a
    rcases live with h | h <;> cases h

private def childAllocated (merge : OpaqueMerge.State) :=
  ReleaseRetry.allocated (parentWait merge) child recoveredChildAttempt

private def childRetrySent (merge : OpaqueMerge.State) :=
  ReleaseRetry.transmitted (childAllocated merge) child recoveredChildAttempt

private def childBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := childRetrySent merge
  { s with native := s.native.ingest s.fleet.now (.ready recoveredChildAttempt) }

private def childConnectedWorld (merge : OpaqueMerge.State) : World :=
  let w := world (childBuffered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts recoveredChildAttempt (some ⟨child, .architect, .running⟩)
    architectAuthority := put w.daemon.architectAuthority child (some recoveredChildAttempt) } }

private def childConnectedFleet (merge : OpaqueMerge.State) :=
  NativeTiming.acceptReady (childBuffered merge).fleet recoveredChildAttempt recoveredChildTicket (childConnectedWorld merge)

private def childConnected (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := childBuffered merge
  let t := childConnectedFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected recoveredChildAttempt) t with pendingInput := none } }

private theorem childAccepts (merge : OpaqueMerge.State) (rules : Rules) (mode : rules.mode = .original) :
    RuleRunner.Step rules (childBuffered merge) .daemon (.acceptReady recoveredChildAttempt) (childConnected merge) := by
  let s := childBuffered merge
  have row : (world s).dispatch.issues 0 = some working := rfl
  have prior : (world s).daemon.attempts recoveredChildAttempt = some ⟨child, .architect, .pending⟩ := rfl
  have running : Move (world s) .daemon (.receiveRunning recoveredChildAttempt) (childConnectedWorld merge) :=
    .receiveRunning _ recoveredChildAttempt ⟨child, .architect, .pending⟩ working prior rfl rfl row rfl
  have current : s.fleet.current child := ⟨working, row, rfl, .inl rfl⟩
  refine .acceptReady _ _ recoveredChildTicket _ rfl ⟨rfl, rfl, prior⟩ rfl
    ⟨.inl current, .inr (Rules.permitsEpochZero _ _ _ rfl)⟩ (Nat.lt_succ_self 4) running
    (by intro _ impossible; cases impossible) ?_
  have cfg : s.native.limits = some {} := rfl
  rw [Rules.permitsDrainFleet, cfg, mode]
  exact StartReceipt.ready (x := working) (key := child) (issue := 0) ⟨row, rfl, rfl⟩ rfl prior rfl
    ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩ rfl rfl

private theorem childWaitContext (merge : OpaqueMerge.State) :
    WaitRegistration.Cut (childConnected merge) childAsk 41 recoveredChildAttempt := by
  exact {
    config := rfl, noGap := rfl, detached := rfl, quiet := rfl, row := ⟨working, rfl, rfl, .inl rfl⟩,
    priorIntent := rfl, noAsk := rfl, noAnswer := rfl, noWait := rfl, reader := ⟨rfl, rfl⟩,
    writtenSlot := List.mem_cons_self .., held := ⟨childGrant, List.mem_cons_self .., rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩,
    writer := .inl ⟨⟨working, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩,
    askBlank := rfl, receiptBlank := rfl, dispositionBlank := rfl, noControl := rfl }

def bothWaiting (merge : OpaqueMerge.State) :=
  WaitRegistration.registered (childConnected merge) childAsk 41 recoveredChildAttempt

theorem childRetriesAfterParentWait (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentWait merge) .daemon (.fleet (.start child recoveredChildAttempt)) (childAllocated merge) ∧
    RuleRunner.Step Original (childAllocated merge) .daemon (.fleet (.send recoveredChildAttempt)) (childRetrySent merge) ∧
    RuleRunner.Step Original (childRetrySent merge) .daemon (.ingress (.ready recoveredChildAttempt)) (childBuffered merge) ∧
    RuleRunner.Step Original (childBuffered merge) .daemon (.acceptReady recoveredChildAttempt) (childConnected merge) := by
  obtain ⟨allocate, send⟩ := ReleaseRetry.retryThenSend (nextChildRetry merge) (address := 0) rfl rfl rfl rfl rfl rfl rfl
  exact ⟨allocate, send, .ingress _ _, childAccepts merge Original rfl⟩

theorem failureStillDueDuringWaits (merge : OpaqueMerge.State) :
    NativeTiming.parentDue {} (bothWaiting merge).fleet failedDuty ∧
    (world (bothWaiting merge)).openPersonWait parent ∧ (world (bothWaiting merge)).openPersonWait child ∧
    (world (bothWaiting merge)).currentArchitect parent parentAttempt := by
  have childRegistered := (WaitRegistration.registers (childWaitContext merge)).2.2.2.2
  have stillDue := (repeatedChildFailureFromBoot merge).2.2.2.2.1
  exact ⟨stillDue, ⟨40, parentAsk, rfl, rfl, rfl, rfl⟩, childRegistered, rfl, rfl⟩

#print axioms bothWaiting
#print axioms childRetriesAfterParentWait
#print axioms failureStillDueDuringWaits

private def bootSample (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => boot merge
  | 1 => parentAdded merge
  | 2 => childAdded merge
  | 3 => parentEligible merge
  | 4 => parentHeld merge
  | 5 => parentWorking merge
  | 6 => childEligible merge
  | 7 => childHeld merge
  | 8 => bothWorking merge
  | 9 => ReleaseRetry.allocated (bothWorking merge) child 3
  | 10 => childSent (bothWorking merge) 3
  | 11 => atClock (childSent (bothWorking merge) 3) 1
  | 12 => childExpired (bothWorking merge) 3
  | 13 => firstFailed merge
  | 14 => ReleaseRetry.allocated (firstFailed merge) child 4
  | 15 => childSent (firstFailed merge) 4
  | 16 => atClock (childSent (firstFailed merge) 4) 3
  | 17 => childExpired (firstFailed merge) 4
  | 18 => secondFailed merge
  | 19 => parentAllocated merge
  | 20 => parentSent merge
  | 21 => parentBuffered merge
  | 22 => parentConnected merge
  | 23 => WaitRegistration.sample (parentConnected merge) parentAsk 40 parentAttempt 1
  | 24 => WaitRegistration.sample (parentConnected merge) parentAsk 40 parentAttempt 2
  | 25 => WaitRegistration.sample (parentConnected merge) parentAsk 40 parentAttempt 3
  | 26 => parentWait merge
  | 27 => childAllocated merge
  | 28 => childRetrySent merge
  | 29 => childBuffered merge
  | 30 => childConnected merge
  | 31 => WaitRegistration.sample (childConnected merge) childAsk 41 recoveredChildAttempt 1
  | 32 => WaitRegistration.sample (childConnected merge) childAsk 41 recoveredChildAttempt 2
  | 33 => WaitRegistration.sample (childConnected merge) childAsk 41 recoveredChildAttempt 3
  | _ => bothWaiting merge

def bootOwner : Nat → Part
  | 0 | 1 | 2 | 4 | 5 | 7 | 23 | 31 => .dispatch
  | 22 | 24 | 30 | 32 => .agent
  | _ => .daemon

def bootEvent : Nat → RuleRunner.Event
  | 0 => .fleet (createEvent 1)
  | 1 => .fleet (createEvent 0)
  | 2 => .eligibility (verdict 1)
  | 3 => .fleet (.base (.admission (.reserve 8)))
  | 4 => .fleet (grantAnswerEvent parentGrant)
  | 5 => .eligibility (verdict 0)
  | 6 => .fleet (.base (.admission (.reserve 9)))
  | 7 => .fleet (grantAnswerEvent childGrant)
  | 8 => .fleet (.start child 3)
  | 9 => .fleet (.send 3)
  | 11 => .fleet (.timeout 3)
  | 13 => .fleet (.start child 4)
  | 14 => .fleet (.send 4)
  | 16 => .fleet (.timeout 4)
  | 18 => .fleet (.start parent parentAttempt)
  | 19 => .fleet (.send parentAttempt)
  | 20 => .ingress (.ready parentAttempt)
  | 21 => .acceptReady parentAttempt
  | 22 => WaitRegistration.event parentAsk 40 parentAttempt 0
  | 23 => WaitRegistration.event parentAsk 40 parentAttempt 1
  | 24 => WaitRegistration.event parentAsk 40 parentAttempt 2
  | 25 => WaitRegistration.event parentAsk 40 parentAttempt 3
  | 26 => .fleet (.start child recoveredChildAttempt)
  | 27 => .fleet (.send recoveredChildAttempt)
  | 28 => .ingress (.ready recoveredChildAttempt)
  | 29 => .acceptReady recoveredChildAttempt
  | 30 => WaitRegistration.event childAsk 41 recoveredChildAttempt 0
  | 31 => WaitRegistration.event childAsk 41 recoveredChildAttempt 1
  | 32 => WaitRegistration.event childAsk 41 recoveredChildAttempt 2
  | 33 => WaitRegistration.event childAsk 41 recoveredChildAttempt 3
  | _ => .fleet .tick

local macro "boot_indices " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n)

private theorem bootFollows (merge : OpaqueMerge.State) (n : Nat) (inside : n < 34) :
    RuleRunner.Step Original (bootSample merge n) (bootOwner n) (bootEvent n) (bootSample merge (n + 1)) := by
  boot_indices n
  · exact createStep (boot merge) 1 none rfl rfl rfl rfl rfl
  · exact createStep (parentAdded merge) 0 (some 1) rfl rfl rfl rfl rfl
  · exact parentPublishes merge
  · exact parentReserves merge
  · exact parentCommits merge
  · exact childPublishes merge
  · exact childReserves merge
  · exact childCommits merge
  · exact (childTrials merge).1.1
  · exact (childTrials merge).1.2.1
  · exact (childTrials merge).1.2.2.1
  · exact (childTrials merge).1.2.2.2.1
  · exact (childTrials merge).1.2.2.2.2
  · exact (childTrials merge).2.1
  · exact (childTrials merge).2.2.1
  · exact (childTrials merge).2.2.2.1
  · exact (childTrials merge).2.2.2.2.1
  · exact (childTrials merge).2.2.2.2.2
  · exact (failedChildHasLiveParent merge).1
  · exact (failedChildHasLiveParent merge).2.1
  · exact (failedChildHasLiveParent merge).2.2.1
  · exact (failedChildHasLiveParent merge).2.2.2.1
  · exact WaitRegistration.sampleStep (parentWaitContext merge) 0 (by decide)
  · exact WaitRegistration.sampleStep (parentWaitContext merge) 1 (by decide)
  · exact WaitRegistration.sampleStep (parentWaitContext merge) 2 (by decide)
  · exact WaitRegistration.sampleStep (parentWaitContext merge) 3 (by decide)
  · exact (childRetriesAfterParentWait merge).1
  · exact (childRetriesAfterParentWait merge).2.1
  · exact (childRetriesAfterParentWait merge).2.2.1
  · exact (childRetriesAfterParentWait merge).2.2.2
  · exact WaitRegistration.sampleStep (childWaitContext merge) 0 (by decide)
  · exact WaitRegistration.sampleStep (childWaitContext merge) 1 (by decide)
  · exact WaitRegistration.sampleStep (childWaitContext merge) 2 (by decide)
  · exact WaitRegistration.sampleStep (childWaitContext merge) 3 (by decide)
  · omega

theorem baseFleetKeepsChildPolicy {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.fleet e) t) (kept : ¬ ParentCapacityControls.childFailureEnqueue e) :
    RuleRunner.Step { parent := .dropsChildFailureDuty } s p (.fleet e) t := by
  have pr : ParentCapacityControls.Variant.dropsChildFailureDuty.keeps e :=
    (ParentCapacityControls.childFailureKeepsExactlyOtherEvents e).mpr kept
  have schedule (f : TimedFleet.State) :
      Original.permitsNativeFleet s e f → ({ parent := .dropsChildFailureDuty } : Rules).permitsNativeFleet s e f := by
    intro timing
    cases cfg : s.native.limits with
    | none => simp [Rules.permitsNativeFleet, cfg]
    | some limits =>
      simp only [Rules.permitsNativeFleet, cfg] at timing ⊢
      exact timing
  cases step with
  | fleet actual mode gap permit _ native drain => exact .fleet _ actual mode gap permit pr (schedule _ native) drain
  | admission actual mode gap permit _ native drain => exact .admission _ actual mode gap permit pr (schedule _ native) drain
  | parent actual mode gap permit native drain =>
    cases actual with
    | native raw _ => exact .parent _ (.native raw pr) mode gap permit (schedule _ native) drain
    | observed raw => exact .parent _ (.observed raw) mode gap permit (schedule _ native) drain
    | _ => contradiction
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem sameBootEdges (merge : OpaqueMerge.State) (n : Nat) (inside : n < 34) :
    RuleRunner.Step { parent := .dropsChildFailureDuty } (bootSample merge n) (bootOwner n)
      (bootEvent n) (bootSample merge (n + 1)) := by
  have original := bootFollows merge n inside
  have verdictKeeps {s t : RuleRunner.State} {v : EligibilityVerdict}
      (step : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
      RuleRunner.Step { parent := .dropsChildFailureDuty } s .dispatch (.eligibility v) t := by
    cases step
    exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  have acceptsKeeps {s t : RuleRunner.State} {id}
      (step : RuleRunner.Step Original s .daemon (.acceptReady id) t) :
      RuleRunner.Step { parent := .dropsChildFailureDuty } s .daemon (.acceptReady id) t := by
    cases step
    exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption)
  boot_indices n <;> first
  | omega
  | exact baseFleetKeepsChildPolicy original (by intro wrong; cases wrong)
  | exact verdictKeeps original
  | exact acceptsKeeps original
  | exact .ingress _ _

def bootPolicy (bad : Bool) : Rules := if bad then { parent := .dropsChildFailureDuty } else Original

def failureBootPrefix (merge : OpaqueMerge.State) (bad : Bool) : FairContinuation.Prefix (bootPolicy bad) 34 where
  state := bootSample merge
  sender _ := {}
  owner := bootOwner
  event := bootEvent
  senderEvent _ := none
  valid n inside := by
    have step : RuleRunner.Step (bootPolicy bad) (bootSample merge n) (bootOwner n) (bootEvent n)
        (bootSample merge (n + 1)) := by
      cases bad
      · exact bootFollows merge n inside
      · exact sameBootEdges merge n inside
    boot_indices n <;> first
    | omega
    | exact CloseMail.acceptReadyLocalStep step rfl
    | exact CloseMail.normalLocalStep step (by cases bad <;> trivial)

theorem bootHasNoFailureNotice (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (inside : n < 34) :
    (fleet ((failureBootPrefix merge bad).state n)).engine.owed failedDuty = none ∧
    (fleet ((failureBootPrefix merge bad).state n)).engine.refused failedDuty = none := by
  boot_indices n <;> first | exact ⟨rfl, rfl⟩ | omega

#print axioms bootHasNoFailureNotice

#print axioms failureBootPrefix
#print axioms verdict
#print axioms bootOwner
#print axioms bootEvent
#print axioms baseFleetKeepsChildPolicy

end Engine.V7.Contracts.Proofs.R12a2.ChildFailureBoot
