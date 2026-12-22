import Engine.ParentObligations
import Engine.CloseSafety

namespace Engine.V7

open Engine.V6

inductive EngineDuty where
  | startOrReplace (issue : IssueId) (attempt : SessionId)
  | deliverReport (id : Nat)
  | commitWork (issue : IssueId) (id : V3.RequestKey)

def EngineDuty.action : EngineDuty → Event
  | .startOrReplace issue attempt => .intent issue attempt
  | .deliverReport id => .reportRecorded id
  | .commitWork issue id => .workCommitted issue id

def EngineDuty.completed : EngineDuty → World → Prop
  | .startOrReplace issue id, s => ∃ a, s.daemon.attempts id = some a ∧ a.key.issue = issue
  | .deliverReport id, s => ∃ r owed, s.dispatch.recordedReports id = some r ∧
      s.dispatch.obligations r.obligation = some owed ∧ owed.key = r.key
  | .commitWork issue id, s => ∃ work, s.dispatch.work issue id = some work

/-- Readiness is tested on records, not assumed to supply a transition. -/
def EngineDuty.ready : EngineDuty → World → Prop
  | .startOrReplace i id, s =>
    ∃ x, s.dispatch.issues i = some x ∧ x.active ∧ i ∈ s.daemon.slots ∧ s.daemon.attempts id = none
  | .deliverReport id, s =>
    ∃ r x, s.agents.reports id = some r ∧ s.dispatch.issues r.key.issue = some x ∧
      r.key = x.key r.key.issue ∧ s.dispatch.recordedReports id = none ∧ s.dispatch.obligations r.obligation = none
  | .commitWork i key, s =>
    ∃ obligation owed x work updated,
      s.dispatch.obligations obligation = some owed ∧ owed.key.issue = i ∧ s.dispatch.issues i = some x ∧
      s.agents.decisions obligation = some work ∧
      V3.writeWork x.row x.custody.architect x.custody.architect key work (s.dispatch.work i) = some updated

theorem engineDutyReadyEnablesAction (duty : EngineDuty) (s : World) (ready : duty.ready s) :
    ∃ p t, Move s p duty.action t := by
  cases duty with
  | startOrReplace i id =>
    obtain ⟨x, found, active, held, fresh⟩ := ready
    exact ⟨.daemon, _, .intent s i x id .architect found active held fresh⟩
  | deliverReport id =>
    obtain ⟨r, x, authored, found, epoch, fresh, newOwed⟩ := ready
    exact ⟨.dispatch, _, .recordReport s id 0 1 r x authored found epoch fresh newOwed⟩
  | commitWork i key =>
    obtain ⟨id, owed, x, work, updated, obligation, scope, found, decision, written⟩ := ready
    subst i
    exact ⟨.dispatch, _, .commitWork s x.custody.architect id key work owed x updated
      obligation found decision written⟩

private theorem writtenWorkPresent {current : V3.IssueRow} {authority actor : Nat}
    {id : V3.RequestKey} {work : V3.WorkRequest} {before after : V3.WorkRecord}
    (written : V3.writeWork current authority actor id work before = some after) : after id = some work := by
  unfold V3.writeWork at written
  split at written
  · split at written
    · have same := Option.some.inj written
      rw [← same]
      simp [put]
    · rename_i prior present
      split at written
      · rename_i sameWork
        have same := Option.some.inj written
        rw [← same, present, sameWork]
      · cases written
  · cases written

private theorem runDutyWritesReceipt {s t : World} {p : Part} (duty : EngineDuty)
    (move : Move s p duty.action t) : duty.completed t := by
  cases duty with
  | startOrReplace issue attempt =>
    cases move
    rename_i x role _ _ _ _
    exact ⟨⟨x.key issue, role, .pending⟩, by simp [put], rfl⟩
  | deliverReport id =>
    cases move
    rename_i now deadline r _ _ _ _ _ _
    exact ⟨r, ⟨r.key, now, deadline⟩, by simp [put], by simp [put], rfl⟩
  | commitWork issue id =>
    cases move
    rename_i _ _ work _ _ _ _ _ _ check
    exact ⟨work, by simpa only [ite_true, eq_self] using writtenWorkPresent check⟩

/-- A. For a continuously enabled engine duty, scheduling its named handler
    produces the durable receipt; fairness does not assume the receipt. Pending
    runtime starts require the separate replay and runtime receipt result below. -/
theorem r9A_engineOwnedDutyDischarged (run : FleetRun) (n : Nat) (duty : EngineDuty)
    (ready : ∀ m ≥ n, duty.ready (run.state m))
    (scheduled : run.weakFair (· = duty.action)) : ∃ m > n, duty.completed (run.state m) := by
  obtain ⟨m, later, fired⟩ := scheduled n (fun m next => by
    obtain ⟨p, t, step⟩ := engineDutyReadyEnablesAction duty _ (ready m next)
    exact ⟨p, _, t, step, rfl⟩)
  have move := run.valid m
  rw [fired] at move
  exact ⟨m + 1, by omega, runDutyWritesReceipt duty move⟩


def AttemptDisposition (s : State) (id : SessionId) : Prop :=
  ∃ a, s.world.daemon.attempts id = some a ∧
    (a.phase = .running ∨
      (a.phase = .ended ∧ ∃ why, s.failures id = some why) ∨
      (a.phase = .ended ∧ s.failures id = none))

/-- Runtime availability includes a response or retirement of a sent attempt.
    A refusal, timeout or empty end has its own durable cause. -/
theorem r9A_startAttemptDisposition (run : Run) (n : Nat) (id : SessionId) (a : Attempt)
    (known : (run.state n).world.daemon.attempts id = some a) (pending : a.phase = .pending)
    (timerAvailable : run.worldRun.weakFair (ReplayIntent id))
    (runtimeAvailable : run.worldRun.weakFair (FinishIntent id)) :
    ∃ m > n, AttemptDisposition (run.state m) id := by
  obtain ⟨m, later, b, found, outcome⟩ :=
    pendingAttemptSettles run.worldRun n id a known pending timerAvailable runtimeAvailable
  refine ⟨m, later, b, found, ?_⟩
  rcases outcome with started | ended
  · exact Or.inl started
  · cases cause : (run.state m).failures id with
    | none => exact Or.inr (Or.inr ⟨ended, rfl⟩)
    | some why => exact Or.inr (Or.inl ⟨ended, ⟨why, rfl⟩⟩)

private def FiniteAttempts (s : World) : Prop :=
  ∃ bound, ∀ id ≥ bound, s.daemon.attempts id = none

private theorem putAttemptPreservesFinite {attempts : Table SessionId Attempt} (id : SessionId) (value : Option Attempt)
    (bound : ∃ b, ∀ j ≥ b, attempts j = none) :
    ∃ b, ∀ j ≥ b, put attempts id value j = none := by
  obtain ⟨b, past⟩ := bound
  refine ⟨max b (id + 1), fun j later => ?_⟩
  have h₁ := Nat.le_trans (Nat.le_max_left b (id + 1)) later
  have h₂ := Nat.le_trans (Nat.le_max_right b (id + 1)) later
  have different : j ≠ id := Nat.ne_of_gt (Nat.lt_of_succ_le h₂)
  simpa [put, different] using past j h₁

private theorem corePreservesFiniteAttempts {s t : World} {p : Part} {e : Event}
    (step : Move s p e t) (before : FiniteAttempts s) : FiniteAttempts t := by
  cases step <;> first | exact before | exact putAttemptPreservesFinite _ _ before

theorem freshAttemptIsAvailable (run : Run) (n : Nat)
    (initial : ∃ bound, ∀ id ≥ bound, (run.state 0).world.daemon.attempts id = none) :
    ∃ id, (run.state n).world.daemon.attempts id = none := by
  have bounded (k : Nat) : FiniteAttempts (run.state k).world := by
    induction k with
    | zero => exact initial
    | succ k ih => exact corePreservesFiniteAttempts (projectsWorldStep (run.valid k)) ih
  obtain ⟨id, unused⟩ := bounded n
  exact ⟨id, unused id (Nat.le_refl _)⟩

def LiveOrReplacing (s : World) (key : EscalationKey) : Prop :=
  ∃ id a, s.daemon.attempts id = some a ∧ a.key = key ∧ a.role = .architect ∧
    (a.phase = .running ∨ a.phase = .pending)

/-- B. If there is no person wait and no current architect attempt, the
    current admitted issue has a replacement enabled at its uncancelled
    backoff deadline. No remembered session or controller decision is used. -/
theorem r9B_noStrandingAtIssue (s : State) (i : IssueId) (x : Issue) (freshId : SessionId)
    (found : s.world.dispatch.issues i = some x) (active : x.active)
    (held : i ∈ s.world.daemon.slots) (fresh : s.world.daemon.attempts freshId = none) :
    s.world.openPersonWait (x.key i) ∨ LiveOrReplacing s.world (x.key i) ∨
      ∃ after, Step s .daemon (.retryArchitect (x.key i) freshId) after := by
  by_cases person : s.world.openPersonWait (x.key i)
  · exact Or.inl person
  · by_cases live : LiveOrReplacing s.world (x.key i)
    · exact Or.inr (Or.inl live)
    · exact Or.inr (Or.inr ⟨_, .retryArchitect s (x.key i) freshId x
        ((s.retries (x.key i)).getD {}).nextAt found rfl active held fresh person (Nat.le_refl _)⟩)

def StartFor (key : EscalationKey) : Action → Prop
  | .retryArchitect started _ => started = key
  | _ => False

private theorem retryWritesPending {s t : State} {p : Part} {e : Action} {key : EscalationKey}
    (step : Step s p e t) (selected : StartFor key e) : LiveOrReplacing t.world key := by
  cases step <;> try simp [StartFor] at selected
  rename_i started id _ _ _ _ _ _ _ _ _
  change started = key at selected
  subst started
  exact ⟨id, ⟨key, .architect, .pending⟩, by simp [put], rfl, rfl, Or.inr rfl⟩

/-- While the issue continues to hold its slot and wants its architect, a
    backoff timer cannot leave the issue without an attempt indefinitely. -/
theorem r9A_wantedArchitectGetsAttempt (run : Run) (key : EscalationKey) (n : Nat)
    (initial : ∃ bound, ∀ id ≥ bound, (run.state 0).world.daemon.attempts id = none)
    (wanted : ∀ m ≥ n, (run.state m).wantedArchitect key)
    (held : ∀ m ≥ n, key.issue ∈ (run.state m).world.daemon.slots)
    (timers : run.weakFair (StartFor key)) :
    ∃ m ≥ n, LiveOrReplacing (run.state m).world key := by
  apply Classical.byContradiction
  intro never
  obtain ⟨m, later, ran⟩ := timers n (fun j atLeast => by
    obtain ⟨id, fresh⟩ := freshAttemptIsAvailable run j initial
    obtain ⟨x, found, same, active, noWait⟩ := wanted j atLeast
    exact ⟨.daemon, _, _, .retryArchitect _ key id x ((run.state j).retries key |>.getD {}).nextAt
      found same.symm active (held j atLeast) fresh noWait (Nat.le_refl _), rfl⟩)
  exact never ⟨m + 1, by omega, retryWritesPending (run.valid m) ran⟩

theorem r9B_noReplacementDuringPersonWait {s t : State} {key : EscalationKey} {attempt : SessionId}
    (wait : s.world.openPersonWait key) : ¬ Step s .daemon (.retryArchitect key attempt) t := by
  intro step
  cases step
  exact (show ¬ s.world.openPersonWait key from by assumption) wait

theorem r9A_personAnswerEnablesWake (s : World) (i id : Nat)
    (registered : s.daemon.personWaits i = some id) (answered : s.dispatch.personAnswers id = some ()) :
    ∃ after, Move s .daemon (.wakePersonWait i) after ∧ after.daemon.personWaits i = none := by
  exact ⟨_, .wakePersonWait s i id registered answered, by simp [put]⟩

private theorem putFreshKeepsOwed {K V : Type} [DecidableEq K] {rows : Table K V} {i j : K} {old new : V}
    (present : rows i = some old) (fresh : rows j = none) :
    put rows j (some new) i = some old := by
  by_cases same : i = j
  · subst j
    rw [fresh] at present
    cases present
  · simpa [put, same] using present

private theorem putElsewhereUntilClear {rows : Table IssueId Nat} {i j : IssueId} {id : Nat}
    (present : rows i = some id) (notClear : put rows j none i ≠ none) :
    put rows j none i = some id := by
  by_cases same : i = j
  · subst j
    simp [put] at notClear
  · simpa [put, same] using present

private theorem waitPersistsUntilWake {s t : World} {p : Part} {e : Event} {i id : Nat}
    (step : Move s p e t) (registered : s.daemon.personWaits i = some id)
    (notWoken : t.daemon.personWaits i ≠ none) : t.daemon.personWaits i = some id := by
  cases step <;> first
  | exact registered
  | exact putFreshKeepsOwed registered (by assumption)
  | exact putElsewhereUntilClear registered notWoken

private theorem answerPersists {s t : World} {p : Part} {e : Event} {id : Nat}
    (step : Move s p e t) (answered : s.dispatch.personAnswers id = some ()) :
    t.dispatch.personAnswers id = some () := by
  cases step <;> first | exact answered | exact putFreshKeepsOwed answered (by assumption)

private theorem wakeClearsWait {s t : World} {p : Part} {i : IssueId}
    (step : Move s p (.wakePersonWait i) t) : t.daemon.personWaits i = none := by
  cases step
  simp [put]

theorem r9A_answeredAskWakes (run : FleetRun) (n : Nat) (i id : Nat)
    (registered : (run.state n).daemon.personWaits i = some id)
    (answered : (run.state n).dispatch.personAnswers id = some ())
    (bus : run.weakFair (· = .wakePersonWait i)) :
    ∃ m > n, (run.state m).daemon.personWaits i = none := by
  apply Classical.byContradiction
  intro never
  have pending (k : Nat) : (run.state (n + k)).daemon.personWaits i = some id ∧
      (run.state (n + k)).dispatch.personAnswers id = some () := by
    induction k with
    | zero => exact ⟨registered, answered⟩
    | succ k ih => exact ⟨waitPersistsUntilWake (run.valid (n + k)) ih.1
        (fun cleared => never ⟨_, by omega, cleared⟩), answerPersists (run.valid (n + k)) ih.2⟩
  obtain ⟨m, later, event⟩ := bus n (fun m later => by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    exact ⟨.daemon, _, _, .wakePersonWait _ i id (pending k).1 (pending k).2, rfl⟩)
  have step := run.valid m
  rw [event] at step
  exact never ⟨m + 1, by omega, wakeClearsWait step⟩

theorem otherActivityDoesNotResetDeadline {s t : World} {actor : Part} {e : Event}
    (step : Move s actor e t) (id : Nat) (owed : OwedRecord)
    (before : s.dispatch.obligations id = some owed) : t.dispatch.obligations id = some owed := by
  cases step <;> first | exact before | exact putFreshKeepsOwed before (by assumption)

theorem silentArchitectReplacementEnabled (s : World) (i id old fresh now grace : Nat)
    (x : Issue) (owed : OwedRecord) (nudgedAt : Nat)
    (found : s.dispatch.issues i = some x) (active : x.active)
    (recorded : s.dispatch.obligations id = some owed) (key : owed.key = x.key i)
    (_open : s.dispatch.decided id = none) (_nudge : s.daemon.nudged id = some nudgedAt)
    (_expired : nudgedAt + grace ≤ now) (held : i ∈ s.daemon.slots)
    (live : s.daemon.attempts old = some ⟨owed.key, .architect, .running⟩)
    (unused : s.daemon.attempts fresh = none) :
    ∃ ended wanted,
      Move s .daemon (.attemptEnded old) ended ∧ Move ended .daemon (.intent i fresh) wanted ∧
      wanted.daemon.attempts fresh = some ⟨owed.key, .architect, .pending⟩ ∧
      wanted.dispatch.obligations id = some owed := by
  let previous : Attempt := ⟨owed.key, .architect, .running⟩
  let ended := { s with daemon := { s.daemon with
    attempts := put s.daemon.attempts old (some { previous with phase := .ended }) } }
  have different : fresh ≠ old := by
    intro same
    subst fresh
    rw [unused] at live
    cases live
  have available : ended.daemon.attempts fresh = none := by simpa [ended, put, different] using unused
  exact ⟨ended, _, .endAttempt s old previous live (by decide : AttemptPhase.running ≠ .ended),
    .intent ended i x fresh .architect found active held available,
    by simp [put, key], recorded⟩

inductive TerminalRequest where
  | close (key : EscalationKey) (actor : Nat)
  | stop (key : EscalationKey) (actor : StopActor)

def TerminalRequest.key : TerminalRequest → EscalationKey
  | .close key _ | .stop key _ => key

def TerminalRequest.action : TerminalRequest → Event
  | .close key _ => .close key.issue
  | .stop key _ => .stop key.issue

def TerminalRequest.ready (req : TerminalRequest) (s : World) : Prop :=
  ∃ x, s.dispatch.issues req.key.issue = some x ∧ req.key = x.key req.key.issue ∧ x.active ∧
    match req with
    | .close _ actor => actor = x.custody.architect ∧ x.closeBasis.holds x.row.basis.revision
    | .stop _ actor => x.custody.authorizesStop actor

def TerminalRequest.completed (req : TerminalRequest) (s : World) : Prop :=
  ∃ x, s.dispatch.issues req.key.issue = some x ∧
    (x.closed = some req.key ∨ (∃ receipt, x.stopped = some receipt ∧ receipt.stopped = req.key))

theorem readyFinalMoves (req : TerminalRequest) (s : World) (ready : req.ready s) :
    ∃ t, Move s .dispatch req.action t := by
  cases req with
  | close key actor =>
    obtain ⟨x, found, epoch, active, custody, basis⟩ := ready
    exact ⟨_, .close s key.issue x actor key found epoch custody active basis⟩
  | stop key actor =>
    obtain ⟨x, found, epoch, active, authority⟩ := ready
    exact ⟨_, .stop s key.issue x actor key found epoch authority active⟩

theorem finalMoveWritesReceipt (req : TerminalRequest) {s t : World} {p : Part}
    (ready : req.ready s) (move : Move s p req.action t) : req.completed t := by
  cases req with
  | close key actor =>
    obtain ⟨x, found, epoch, _, _, _⟩ := ready
    change s.dispatch.issues key.issue = some x at found
    change key = x.key key.issue at epoch
    change Move s p (.close key.issue) t at move
    cases move
    simp [TerminalRequest.completed, TerminalRequest.key, put] <;> grind
  | stop key actor =>
    obtain ⟨x, found, epoch, _, _⟩ := ready
    change s.dispatch.issues key.issue = some x at found
    change key = x.key key.issue at epoch
    change Move s p (.stop key.issue) t at move
    cases move
    simp [TerminalRequest.completed, TerminalRequest.key, put] <;> grind

/-- C. The finite sequence of architect choices has produced a final authorized
    request. If it remains current and eligible until consumed, the engine
    services that action and writes a done or recorded stop for that epoch. -/
theorem r9C_conditionalTermination (run : FleetRun) (n : Nat) (req : TerminalRequest)
    (stillReady : ∀ m ≥ n, ¬ req.completed (run.state m) → req.ready (run.state m))
    (dispatchFair : run.weakFair (· = req.action)) : ∃ m ≥ n, req.completed (run.state m) := by
  apply Classical.byContradiction
  intro none
  have ready (m : Nat) (later : n ≤ m) := stillReady m later (fun done => none ⟨m, later, done⟩)
  obtain ⟨m, later, action⟩ := dispatchFair n (fun m later => by
    obtain ⟨t, move⟩ := readyFinalMoves req _ (ready m later)
    exact ⟨.dispatch, _, t, move, rfl⟩)
  have move := run.valid m
  rw [action] at move
  exact none ⟨m + 1, by omega, finalMoveWritesReceipt req (ready m later) move⟩

end Engine.V7
