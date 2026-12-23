import Engine.TimedFleetWitness

namespace Engine.V7.TimedFleet

open Engine.V6

abbrev Attempts := Table SessionId Attempt

def Tracks (attempts : Attempts) (starts : Table SessionId StartClock) : Prop :=
  ∀ id a, attempts id = some a → ∃ ticket, starts id = some ticket ∧ ticket.key = a.key ∧ ticket.role = a.role

def State.tracksAttempts (s : State) : Prop := Tracks s.fleet.engine.world.daemon.attempts s.starts

private theorem sameIdentityPut {attempts : Attempts} {starts : Table SessionId StartClock}
    (tracks : Tracks attempts starts) (id : SessionId) (old changed : Attempt)
    (known : attempts id = some old) (sameKey : changed.key = old.key) (sameRole : changed.role = old.role) :
    Tracks (put attempts id (some changed)) starts := by
  intro i a found
  by_cases same : i = id
  · subst i
    have eq : changed = a := by simpa [put] using found
    subst a
    obtain ⟨ticket, clock, key, role⟩ := tracks id old known
    exact ⟨ticket, clock, key.trans sameKey.symm, role.trans sameRole.symm⟩
  · exact tracks i a (by simpa [put, same] using found)

private theorem newIdentityPut {attempts : Attempts} {starts : Table SessionId StartClock}
    (tracks : Tracks attempts starts) (id : SessionId) (a : Attempt) (ticket : StartClock)
    (key : ticket.key = a.key) (role : ticket.role = a.role) :
    Tracks (put attempts id (some a)) (put starts id (some ticket)) := by
  intro i old found
  by_cases same : i = id
  · subst i
    have eq : a = old := by simpa [put] using found
    subst old
    exact ⟨ticket, by simp [put], key, role⟩
  · obtain ⟨clock, known, oldKey, oldRole⟩ := tracks i old (by simpa [put, same] using found)
    exact ⟨clock, by simpa [put, same] using known, oldKey, oldRole⟩

private theorem corePreservesTracks {s t : World} {p : Part} {e : V6.Event}
    {starts : Table SessionId StartClock} (step : Move s p e t)
    (tracked : Tracks s.daemon.attempts starts) (noNew : ¬ createdAttemptBy e) :
    Tracks t.daemon.attempts starts := by
  cases step <;> try exact tracked
  case intent => exact False.elim (noNew trivial)
  case intentWorker => exact False.elim (noNew trivial)
  case receiveRunning =>
    expose_names
    exact sameIdentityPut tracked id a { a with phase := .running } intent rfl rfl
  case endAttempt =>
    expose_names
    exact sameIdentityPut tracked id a { a with phase := .ended } current rfl rfl

private theorem nonStartTracks {s t : Fleet.State} {p : Part} {e : Fleet.Action}
    {starts : Table SessionId StartClock} (step : Fleet.Step s p e t)
    (tracked : Tracks s.engine.world.daemon.attempts starts)
    (noNew : ¬ fleetCreatesAttempt e) :
    Tracks t.engine.world.daemon.attempts starts := by
  cases step with
  | engine _ _ _ move _ _ => exact corePreservesTracks (projectsWorldStep move) tracked noNew
  | admission _ _ next move allowed _ =>
    have frame {a b : Admission.State} {p : Part} {e : Admission.Action}
        (step : Admission.Step a p e b) (ok : Fleet.allowAdmission e) :
        b.world.daemon.attempts = a.world.daemon.attempts := by
      cases step <;> try solve | rfl | contradiction
      exact (Admission.admissionPreservesOtherOwners (Admission.Step.answer _ _ _
        (by assumption) (by assumption) (by assumption))).1 .attempt (by decide : Part.dispatch ≠ .daemon)
    change Tracks next.world.daemon.attempts starts
    rw [frame move allowed]
    exact tracked
  | work _ _ next move allowed =>
    have same : next.engine.world.daemon.attempts = s.engine.world.daemon.attempts := by
      cases move <;> try solve | rfl | contradiction
      exact everyWriteUsesFactOwner (by assumption) .attempt (by decide : Part.dispatch ≠ .daemon)
    change Tracks next.engine.world.daemon.attempts starts
    rw [same]
    exact tracked
  | terminal _ _ next move allowed =>
    have same : next.engine.world.daemon.attempts = s.engine.world.daemon.attempts := by
      cases move <;> try solve | rfl | contradiction
      exact everyWriteUsesFactOwner (TerminalCommit.worldMove (by assumption)) .attempt (by decide : Part.dispatch ≠ .daemon)
    change Tracks next.engine.world.daemon.attempts starts
    rw [same]
    exact tracked
  | releaseBegan | releaseFinished | clock => exact tracked

private theorem regularNoNew (e : Fleet.Action) (native : regular e) :
    ¬ fleetCreatesAttempt e := by
  cases e <;> try exact (fun h => h)
  case engine a =>
    cases a <;> try exact (fun h => h)
    case engine e =>
      cases e <;> try exact (fun h => h)
      case intent => exact False.elim (show False from native)
    case retryArchitect => exact False.elim (show False from native)
    case workerIntent => exact False.elim (show False from native)

private theorem stageTracks {s t : Fleet.State} {key : EscalationKey} {id : SessionId}
    {starts : Table SessionId StartClock} (before : Tracks s.engine.world.daemon.attempts starts)
    (move : Fleet.Step s .daemon (.engine (.retryArchitect key id)) t) (deadline : Nat) :
    Tracks t.engine.world.daemon.attempts (put starts id (some ⟨key, .architect, deadline⟩)) := by
  cases move
  have frame {next : V7.State} (step : V7.Step s.engine .daemon (.retryArchitect key id) next) :
      Tracks next.world.daemon.attempts (put starts id (some ⟨key, .architect, deadline⟩)) := by
    cases step
    exact newIdentityPut before id _ _ rfl rfl
  exact frame (by assumption)

private theorem workerTracks {s t : Fleet.State} {key : EscalationKey} {id : SessionId}
    {starts : Table SessionId StartClock} (before : Tracks s.engine.world.daemon.attempts starts)
    (move : Fleet.Step s .daemon (.engine (.workerIntent key id)) t) (deadline : Nat) :
    Tracks t.engine.world.daemon.attempts (put starts id (some ⟨key, .worker, deadline⟩)) := by
  cases move
  have frame {next : V7.State} (step : V7.Step s.engine .daemon (.workerIntent key id) next) :
      Tracks next.world.daemon.attempts (put starts id (some ⟨key, .worker, deadline⟩)) := by
    cases step
    exact newIdentityPut before id _ _ rfl rfl
  exact frame (by assumption)

theorem tracksAttemptsPreserved {s t : State} {p : Part} {e : Event} (step : Step s p e t)
    (tracked : s.tracksAttempts) : t.tracksAttempts := by
  cases step <;> try exact tracked
  case base =>
    simp only [State.tracksAttempts, afterBaseFleet, (afterBaseClockAndStarts _ _ _).2]
    exact nonStartTracks (by assumption) tracked (regularNoNew _ (by assumption))
  case start => exact stageTracks tracked (by assumption) _
  case worker => exact workerTracks tracked (by assumption) _
  case send =>
    rename_i target _ _ _ move
    exact nonStartTracks (e := .engine (.engine (.sendStart target))) move tracked (fun h => h)
  case connected =>
    rename_i target _ _ _ _ move
    exact nonStartTracks (e := .engine (.engine (.receiveRunning target))) move tracked (fun h => h)
  case timeout =>
    rename_i id ticket known _
    exact sameIdentityPut tracked id ⟨ticket.key, ticket.role, .pending⟩ _ known.2.2 rfl rfl
  case runtimeRefused =>
    rename_i id ticket known _
    exact sameIdentityPut tracked id ⟨ticket.key, ticket.role, .pending⟩ _ known.2.2 rfl rfl
  case retire =>
    rename_i target _ _ _ _ move
    exact nonStartTracks (e := .engine (.engine (.attemptEnded target))) move tracked (fun h => h)
  case beginRelease =>
    rename_i episode _ _ _ move
    exact nonStartTracks (e := .releaseBegan episode) move tracked (fun h => h)
  case finishRelease =>
    rename_i episode _ _ _ move
    exact nonStartTracks (e := .releaseFinished episode) move tracked (fun h => h)

inductive Reachable : State → Prop where
  | initial (capacity : Nat) : Reachable { fleet := { engine := { world := {}, capacity } } }
  | next {s t : State} {p : Part} {e : Event} : Reachable s → Step s p e t → Reachable t

theorem reachableTracksAttempts {s : State} (reached : Reachable s) : s.tracksAttempts := by
  induction reached with
  | initial => intro _ _ impossible; cases impossible
  | next _ step ih => exact tracksAttemptsPreserved step ih

theorem reachableFleet {s : State} (reached : Reachable s) : Fleet.Reachable s.fleet := by
  induction reached with
  | initial => exact .initial _
  | next _ step ih => exact .next ih (projectsFleet step)

def State.pendingUnanswered (s : State) : Prop :=
  ∀ id a, s.fleet.engine.world.daemon.attempts id = some a → a.phase = .pending → s.results id = none

private theorem newPendingUnanswered {s t : Fleet.State} {results : Table SessionId StartResult}
    {e : Fleet.Action} (step : Fleet.Step s .daemon e t) (target : SessionId)
    (touchOnly : ∀ id, fleetTouch id e → target = id)
    (earlier : ∀ id a, s.engine.world.daemon.attempts id = some a → a.phase = .pending → results id = none)
    (fresh : results target = none) :
    ∀ id a, t.engine.world.daemon.attempts id = some a → a.phase = .pending → results id = none := by
  intro id a row pending
  by_cases same : target = id
  · simpa [same] using fresh
  · apply earlier id a _ pending
    exact (fleetFramesAttempt step (fun touched => same (touchOnly id touched))).symm.trans row

private theorem updatedResultPreservesPending {s t : Fleet.State} {results : Table SessionId StartResult}
    {e : Fleet.Action} (step : Fleet.Step s .daemon e t) (target : SessionId) (result : StartResult)
    (noNew : ¬ fleetCreatesAttempt e)
    (earlier : ∀ id a, s.engine.world.daemon.attempts id = some a → a.phase = .pending → results id = none)
    (endedOrRunning : ∀ a, t.engine.world.daemon.attempts target = some a → a.phase ≠ .pending) :
    ∀ id a, t.engine.world.daemon.attempts id = some a →
      a.phase = .pending → put results target (some result) id = none := by
  intro id a row pending
  by_cases same : id = target
  · subst id
    exact (endedOrRunning a row pending).elim
  · simpa [put, same] using earlier id a (fleetPendingBefore step noNew row pending) pending

private theorem handlerNotPending {s t : Fleet.State} {e : V6.Event} {id : SessionId}
    (step : Fleet.Step s .daemon (.engine (.engine e)) t)
    (settles : e = .receiveRunning id ∨ e = .attemptEnded id) :
    ∀ a, t.engine.world.daemon.attempts id = some a → a.phase ≠ .pending := by
  have core {s t : World} (step : Move s .daemon e t) :
      ∀ a, t.daemon.attempts id = some a → a.phase ≠ .pending := by
    intro a row pending
    rcases settles with rfl | rfl
    all_goals
      cases step
      simp [put] at row
      subst a
      cases pending
  cases step
  exact core (projectsWorldStep (by assumption))

private theorem resultForTimedFailure {s : State} (id : SessionId) (ticket : StartClock)
    (why : FailureCause) (result : StartResult) (earlier : s.pendingUnanswered) :
    ∀ j a, (s.afterFailure id ticket why).engine.world.daemon.attempts j = some a →
      a.phase = .pending → put s.results id (some result) j = none := by
  intro j a found pending
  by_cases same : j = id
  · subst j
    simp [State.afterFailure, put] at found
    subst a
    cases pending
  · have row : s.fleet.engine.world.daemon.attempts j = some a := by
      simpa [State.afterFailure, put, same] using found
    simpa [put, same] using earlier j a row pending

theorem pendingUnansweredPreserved {s t : State} {p : Part} {e : Event} (step : Step s p e t)
    (earlier : s.pendingUnanswered) : t.pendingUnanswered := by
  cases step <;> try exact earlier
  case base =>
    simp only [State.pendingUnanswered, afterBaseFleet, afterBaseResults]
    intro id a row phase
    exact earlier id a (fleetPendingBefore (by assumption) (regularNoNew _ (by assumption)) row phase) phase
  case start =>
    rename_i key target next move _ _ _ fresh
    exact newPendingUnanswered move target (fun _ h => h) earlier fresh
  case worker =>
    rename_i key target next move _ fresh
    exact newPendingUnanswered move target (fun _ h => h) earlier fresh
  case send =>
    rename_i target _ _ _ move
    exact fun id a row phase => earlier id a
      (fleetPendingBefore (e := .engine (.engine (.sendStart target))) move (fun h => h) row phase) phase
  case connected =>
    rename_i target _ _ _ _ move
    exact updatedResultPreservesPending move target _ (fun h => h) earlier
      (handlerNotPending move (Or.inl rfl))
  case timeout => exact resultForTimedFailure _ _ _ _ earlier
  case runtimeRefused => exact resultForTimedFailure _ _ _ _ earlier
  case retire =>
    rename_i target _ _ _ _ move
    exact updatedResultPreservesPending move target _ (fun h => h) earlier
      (handlerNotPending move (Or.inr rfl))
  case beginRelease =>
    rename_i episode _ _ _ move
    exact fun id a row phase => earlier id a (fleetPendingBefore (e := .releaseBegan episode) move (fun h => h) row phase) phase
  case finishRelease =>
    rename_i episode _ _ _ move
    exact fun id a row phase => earlier id a (fleetPendingBefore (e := .releaseFinished episode) move (fun h => h) row phase) phase

theorem reachablePendingUnanswered {s : State} (reached : Reachable s) : s.pendingUnanswered := by
  induction reached with
  | initial => intro _ _ impossible; cases impossible
  | next _ step ih => exact pendingUnansweredPreserved step ih

def State.grantInFlight (s : State) (key : EscalationKey) : Prop :=
  ∃ r ∈ s.fleet.occupied, r.key = key ∧ r.route = .needsGrant ∧
    s.fleet.grants r.id = some r ∧ s.fleet.grantReplies r.id = none ∧
    ∃ x, s.fleet.engine.world.dispatch.issues key.issue = some x ∧ x.key key.issue = key

def State.inScope (s : State) (key : EscalationKey) : Prop :=
  s.grantInFlight key ∨ (s.current key ∧ s.fleet.hasAdmittedSlot key)


inductive NextAct (s : State) (key : EscalationKey) : Prop where
  | grant (r : Admission.Reservation) (matched : r.key = key) (todoRoute : r.route = .needsGrant)
      (stored : s.fleet.grants r.id = some r) (unanswered : s.fleet.grantReplies r.id = none)
  | refusal (id : RefusalAddress) (duty : RefusalDuty) (recorded : s.refusalDuties id = some duty)
      (matched : duty.key = key) (undecided : s.refusalDecisions id = none)
  | wake (recorded : s.wakeReady key.issue)
  | start (wanted : s.fleet.admission.wanted key)
      (eligibleDeadline : Nat) (deadline : eligibleDeadline = ((s.fleet.engine.retries key).getD {}).nextAt)
      (noLive : ¬ LiveOrReplacing s.fleet.engine.world key)
  | attempt (id : SessionId) (ticket : StartClock) (pending : s.pending id ticket)
      (issue : ticket.key = key) (role : ticket.role = .architect)
  | choice (id : SessionId) (ticket : StartClock) (found : s.starts id = some ticket)
      (issue : ticket.key = key) (role : ticket.role = .architect)
      (live : s.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .running⟩)
  | person (held : s.fleet.hasAdmittedSlot key) (waiting : s.fleet.engine.world.openPersonWait key)
  | release (recorded : s.delegatedReleaseWait)

private theorem trackedArchitect (s : State) (key : EscalationKey) (tracked : s.tracksAttempts)
    (unanswered : ∀ id a, s.fleet.engine.world.daemon.attempts id = some a → a.phase = .pending →
      s.results id = none) (live : LiveOrReplacing s.fleet.engine.world key) : NextAct s key := by
  obtain ⟨id, a, current, same, architect, running | pending⟩ := live
  · have state : a = ⟨key, .architect, .running⟩ := by cases a; simp_all
    subst a
    obtain ⟨ticket, found, issue, role⟩ := tracked id _ current
    exact .choice id ticket found issue role current
  · have state : a = ⟨key, .architect, .pending⟩ := by cases a; simp_all
    subst a
    obtain ⟨ticket, found, issue, role⟩ := tracked id _ current
    exact .attempt id ticket ⟨found, unanswered id _ current rfl,
      by simpa only [issue, role] using current⟩ issue role

/-- Current working-set scope is read from the same world that owns the
    reservation, status and epoch. Each branch names the durable source of the
    next act; a running row alone is not a witness. -/
theorem r9B_noStranding (s : State) (key : EscalationKey) (reached : Reachable s)
    (scope : s.inScope key) : NextAct s key := by
  rcases scope with pending | ⟨current, held⟩
  · obtain ⟨r, _, same, route, sent, waiting, _⟩ := pending
    exact .grant r same route sent waiting
  · by_cases answered : s.wakeReady key.issue
    · exact .wake answered
    by_cases person : s.fleet.engine.world.openPersonWait key
    · exact .person held person
    by_cases refused : ∃ id duty, s.refusalDuties id = some duty ∧ duty.key = key ∧
        s.refusalDecisions id = none
    · obtain ⟨id, duty, recorded, same, undecided⟩ := refused
      exact .refusal id duty recorded same undecided
    by_cases release : s.delegatedReleaseWait
    · exact .release release
    by_cases live : LiveOrReplacing s.fleet.engine.world key
    · exact trackedArchitect s key (reachableTracksAttempts reached) (reachablePendingUnanswered reached) live
    obtain ⟨x, found, same, active⟩ := current
    obtain ⟨r, member, source, grant⟩ := held
    refine .start ⟨x, r, member, source, found, same.symm, active, person, grant⟩ _ rfl live

theorem r9B_noStrandingOnRun (run : Run) (initial : Reachable (run.state 0)) (n : Nat)
    (key : EscalationKey) (scope : (run.state n).inScope key) : NextAct (run.state n) key := by
  have reachable (j : Nat) : Reachable (run.state j) := by
    induction j with
    | zero => exact initial
    | succ j ih => exact .next ih (run.valid j)
  exact r9B_noStranding (run.state n) key (reachable n) scope

theorem personWaitSuppressesArchitectStart {s t : State} {key : EscalationKey} {id : SessionId}
    (waiting : s.fleet.engine.world.openPersonWait key) : ¬ Step s .daemon (.start key id) t := by
  intro step
  cases step
  have core : ∃ next, Fleet.Step s.fleet .daemon (.engine (.retryArchitect key id)) next :=
    ⟨_, by assumption⟩
  obtain ⟨_, move⟩ := core
  cases move
  have nested : ∃ next, V7.Step s.fleet.engine .daemon (.retryArchitect key id) next := ⟨_, by assumption⟩
  obtain ⟨_, move⟩ := nested
  cases move
  exact (by assumption : ¬ s.fleet.engine.world.openPersonWait key) waiting

theorem currentPersonAnswerEnablesWake (s : State) (i : IssueId) (ready : s.wakeReady i) :
    ∃ after, Step s .daemon (.base (.engine (.engine (.wakePersonWait i)))) after ∧
      after.fleet.engine.world.daemon.personWaits i = none ∧
      after.fleet.engine.world.daemon.slots = s.fleet.engine.world.daemon.slots ∧
      after.fleet.engine.world.daemon.attempts = s.fleet.engine.world.daemon.attempts ∧
      after.fleet.engine.world.dispatch.issues = s.fleet.engine.world.dispatch.issues ∧
      after.fleet.occupied = s.fleet.occupied ∧ after.fleet.grantReplies = s.fleet.grantReplies := by
  have guard := ready
  obtain ⟨id, _, _, wait, answer, _⟩ := ready
  let w := { s.fleet.engine.world with daemon := { s.fleet.engine.world.daemon with
    personWaits := put s.fleet.engine.world.daemon.personWaits i none } }
  let next := { s.fleet with engine := { s.fleet.engine with world := w } }
  have move : Fleet.Step s.fleet .daemon (.engine (.engine (.wakePersonWait i))) next :=
    .engine _ _ _ _ (.engine _ _ _ w (.wakePersonWait _ i id wait answer) rfl) trivial trivial
  exact ⟨_, .base s _ _ next move trivial guard, by simp [State.afterBase, next, w, put], rfl, rfl, rfl, rfl, rfl⟩

theorem answeredWaitWithNoArchitectEnablesRestart (s : State) (key : EscalationKey)
    (ready : s.wakeReady key.issue) (epoch : s.current key) (held : s.fleet.hasAdmittedSlot key)
    (absent : ¬ LiveOrReplacing s.fleet.engine.world key) :
    ∃ after, Step s .daemon (.base (.engine (.engine (.wakePersonWait key.issue)))) after ∧
      after.fleet.admission.wanted key ∧ ¬ LiveOrReplacing after.fleet.engine.world key := by
  obtain ⟨after, step, awake, _, unchangedAttempts, unchangedIssues, slots, replies⟩ :=
    currentPersonAnswerEnablesWake s key.issue ready
  obtain ⟨x, found, same, active⟩ := epoch
  obtain ⟨r, member, reservation, grant⟩ := held
  have noWait : ¬ after.fleet.engine.world.openPersonWait key := by
    rintro ⟨id, ask, registered, _⟩
    rw [awake] at registered
    cases registered
  refine ⟨after, step, ⟨x, r, ?_, reservation, unchangedIssues.symm ▸ found, same.symm,
    active, noWait, ?_⟩, fun ⟨id, a, current, tail⟩ => absent ⟨id, a, unchangedAttempts ▸ current, tail⟩⟩
  · change r ∈ after.fleet.occupied
    exact slots.symm ▸ member
  · change r.route = .alreadyWorking ∨ ∃ grant, after.fleet.grantReplies r.id = some (.committed grant)
    exact replies.symm ▸ grant

theorem refusalRecordsCurrentArchitectDuty {s t : State} {p : Part} {id : Nat}
    {req : TerminalRequest} {row : Issue}
    (step : Step s p (.base (.terminal (.answer id))) t)
    (sent : s.fleet.finalRequests id = some req) (refused : t.fleet.finalReplies id = some .refused)
    (current : t.fleet.engine.world.dispatch.issues req.key.issue = some row) :
    t.refusalDuties (.terminal id) = some ⟨row.key req.key.issue, s.now + s.startLimit⟩ := by
  have terminal := Fleet.stepProjectsTerminal (projectsFleet step)
  have routed := r9B_refusedTerminalRequestLeavesArchitect terminal sent refused
  cases step
  simp only [afterBaseFleet] at refused current routed
  simp only [Fleet.State.terminal] at routed
  simp [State.afterBase, newRefusal, refused, routed, current, put]

theorem currentArchitectCanDecideRefusal (s : State) (id : RefusalAddress) (duty : RefusalDuty)
    (decision : RefusalDecision) (owed : s.refusalDuties id = some duty)
    (undecided : s.refusalDecisions id = none) (current : s.current duty.key)
    (live : ∃ reader, s.fleet.engine.world.daemon.attempts reader = some ⟨duty.key, .architect, .running⟩) :
    ∃ after, Step s .agent (.refusalDecided id) after ∧ after.refusalDecisions id = some decision := by
  obtain ⟨x, found, epoch, _⟩ := current
  obtain ⟨reader, running⟩ := live
  exact ⟨_, .refusalDecided s id x.custody.architect reader duty x decision
    owed undecided found epoch rfl running, by simp [put]⟩

end Engine.V7.TimedFleet
