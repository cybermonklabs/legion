import Engine.FleetAuthority
import Engine.NativeTiming

namespace Engine.V7.TimedFleet.GapControls

open Engine.V6

structure Snapshot where
  issues : Table IssueId (IssueStatus × Nat)
  modeEpochs : Table IssueId Nat
  rank : Table IssueId Nat
  work : IssueId → V3.WorkRecord
  owed : Table Nat OwedRecord
  personAsks : Table Nat PersonAsk
  eligibility : Table IssueId Admission.Eligibility
  answered : Table Nat Unit
  grantReplies : Table Nat Admission.Reply
  workReplies : Table Nat WorkReply
  finalReplies : Table Nat TerminalReply

def Snapshot.read (s : TimedFleet.State) : Snapshot :=
  let d := s.fleet.engine.world.dispatch
  ⟨fun i => (d.issues i).map (fun row => (row.row.status, row.row.basis.epoch)),
    fun i => (d.issues i).map (·.modeEpoch),
    d.rank, d.work, d.obligations, d.personAsks, s.fleet.eligibility, d.personAnswers,
    s.fleet.grantReplies, s.fleet.workReplies, s.fleet.finalReplies⟩

private theorem snapshotFrame {s t : TimedFleet.State} {p : Part} {event : TimedFleet.Event}
    (step : TimedFleet.Step s p event t) (other : p ≠ .dispatch) : Snapshot.read t = Snapshot.read s := by
  have issue : t.fleet.engine.world.dispatch.issues = s.fleet.engine.world.dispatch.issues :=
    writesOnlyOwnedFacts step (.core .issue) other
  have rank : t.fleet.engine.world.dispatch.rank = s.fleet.engine.world.dispatch.rank :=
    writesOnlyOwnedFacts step (.core .committedRank) other
  have work : t.fleet.engine.world.dispatch.work = s.fleet.engine.world.dispatch.work :=
    writesOnlyOwnedFacts step (.core .workRecord) other
  have duty : t.fleet.engine.world.dispatch.obligations = s.fleet.engine.world.dispatch.obligations :=
    writesOnlyOwnedFacts step (.core .obligation) other
  have asks : t.fleet.engine.world.dispatch.personAsks = s.fleet.engine.world.dispatch.personAsks :=
    writesOnlyOwnedFacts step (.core .personAsk) other
  have answers : t.fleet.engine.world.dispatch.personAnswers = s.fleet.engine.world.dispatch.personAnswers :=
    writesOnlyOwnedFacts step (.core .personAnswer) other
  have verdict : t.fleet.eligibility = s.fleet.eligibility := writesOnlyOwnedFacts step .eligibility other
  have grant : t.fleet.grantReplies = s.fleet.grantReplies := writesOnlyOwnedFacts step .grantReplies other
  have doneWork : t.fleet.workReplies = s.fleet.workReplies := writesOnlyOwnedFacts step .workReplies other
  have final : t.fleet.finalReplies = s.fleet.finalReplies := writesOnlyOwnedFacts step .finalReplies other
  simp only [Snapshot.read, issue, rank, work, duty, asks, answers, verdict, grant, doneWork, final]

structure State where
  fleet : TimedFleet.State
  observed : Snapshot
  connected : Bool := true
  published : Nat := 0
  acknowledged : Nat := 0

def initial (fleet : TimedFleet.State) : State := ⟨fleet, Snapshot.read fleet, true, 0, 0⟩

def State.olderAttempt (s : State) (i : IssueId) (id : SessionId) : Prop :=
  ∃ attempt status epoch, s.fleet.fleet.engine.world.daemon.attempts id = some attempt ∧
    attempt.key.issue = i ∧ attempt.phase = .running ∧ s.observed.issues i = some (status, epoch) ∧
    attempt.key.epoch < epoch

def State.beforeNewAct (s : State) (key : EscalationKey) : Prop :=
  (∃ status, s.observed.issues key.issue = some (status, key.epoch)) ∧
  ¬ ∃ id, s.olderAttempt key.issue id

def State.actGuard (s : State) : TimedFleet.Event → Prop
  | .start key _ | .worker key _ | .retryWorker key _ _ => s.beforeNewAct key
  | .send id | .connected id =>
    ∀ attempt, s.fleet.fleet.engine.world.daemon.attempts id = some attempt → s.beforeNewAct attempt.key
  | _ => True

def State.currentActGuard (s : State) : TimedFleet.Event → Prop
  | .start key _ | .worker key _ | .retryWorker key _ _ => ∃ status, s.observed.issues key.issue = some (status, key.epoch)
  | .send id | .connected id => ∀ attempt, s.fleet.fleet.engine.world.daemon.attempts id = some attempt →
      ∃ status, s.observed.issues attempt.key.issue = some (status, attempt.key.epoch)
  | _ => True

inductive Variant where
  | original | losesGapSnapshot | countsActBeforeRetirement
  deriving DecidableEq, Repr

inductive Event where
  | fleet (event : TimedFleet.Event)
  | disconnect | receive (sequence : Nat) | reconnect (watermark : Nat)
  | endObsolete (attempt : SessionId)
  deriving DecidableEq, Repr

def State.afterFleet (s : State) (part : Part) (fleet : TimedFleet.State) : State :=
  { s with fleet, published := if part = .dispatch then s.published + 1 else s.published }

def State.reconcile (s : State) : State :=
  { s with connected := true, acknowledged := s.published, observed := Snapshot.read s.fleet }

inductive Step (v : Variant) : State → Part → Event → State → Prop where
  | native (s : State) {p e t} (actual : TimedFleet.Step s.fleet p e t)
      (connected : p ≠ .daemon ∨ s.connected = true)
      (authorized : s.actGuard e ∨ (v = .countsActBeforeRetirement ∧ s.currentActGuard e)) :
      Step v s p (.fleet e) (s.afterFleet p t)
  | disconnect (s : State) (online : s.connected = true) :
      Step v s .daemon .disconnect { s with connected := false }
  | receive (s : State) (online : s.connected = true) (next : s.published = s.acknowledged + 1) :
      Step v s .daemon (.receive s.published) s.reconcile
  | reconnect (s : State) (gap : s.connected = false ∨ s.acknowledged + 1 < s.published) :
      Step v s .daemon (.reconnect s.published) s.reconcile
  | skipSnapshot (s : State) (mutant : v = .losesGapSnapshot)
      (gap : s.connected = false ∨ s.acknowledged + 1 < s.published) :
      Step v s .daemon (.reconnect s.published) { s with connected := true, acknowledged := s.published }
  | retire (s : State) (i : IssueId) (id : SessionId) (t : TimedFleet.State)
      (online : s.connected = true) (older : s.olderAttempt i id)
      (actual : TimedFleet.Step s.fleet .daemon (.base (.engine (.engine (.attemptEnded id)))) t) :
      Step v s .daemon (.endObsolete id) { s with fleet := t }

def State.withRecoverySnapshot (s : State) (snapshot : Option Fleet.State) : State :=
  { s with fleet := { s.fleet with recoverySnapshot := snapshot } }

def State.eraseRecovery (s : State) : State := s.withRecoverySnapshot none

theorem Step.rebaseRecovery {v : Variant} {s t : State} {p : Part} {e : Event}
    (move : Step v s p e t) (snapshot : Option Fleet.State) :
    ∃ next, Step v (s.withRecoverySnapshot snapshot) p e next ∧
      next.eraseRecovery = t.eraseRecovery := by
  cases move
  case native =>
    expose_names
    obtain ⟨next, replaces, same⟩ := actual.rebaseRecovery snapshot
    have keepsGuard : (s.withRecoverySnapshot snapshot).actGuard e ∨
        (v = .countsActBeforeRetirement ∧ (s.withRecoverySnapshot snapshot).currentActGuard e) := by
      cases e <;> exact authorized
    exact ⟨_, .native _ replaces connected keepsGuard, congrArg (fun f => s.afterFleet p f) same⟩
  case disconnect => exact ⟨_, .disconnect _ (by assumption), rfl⟩
  case receive => exact ⟨_, .receive _ (by assumption) (by assumption), rfl⟩
  case reconnect => exact ⟨_, .reconnect _ (by assumption), rfl⟩
  case skipSnapshot => exact ⟨_, .skipSnapshot _ (by assumption) (by assumption), rfl⟩
  case retire =>
    expose_names
    obtain ⟨next, replaces, same⟩ := actual.rebaseRecovery snapshot
    exact ⟨_, .retire _ _ _ next online older replaces, congrArg (fun f => { s with fleet := f }) same⟩

theorem Step.recoveryEnabled {v : Variant} {s : State} {p : Part} {e : Event} (snapshot : Option Fleet.State) :
    (∃ next, Step v (s.withRecoverySnapshot snapshot) p e next) ↔ ∃ next, Step v s p e next := by
  constructor
  · rintro ⟨_, move⟩
    obtain ⟨next, step, _⟩ := move.rebaseRecovery s.fleet.recoverySnapshot
    cases s
    exact ⟨next, step⟩
  · rintro ⟨_, move⟩
    obtain ⟨next, step, _⟩ := move.rebaseRecovery snapshot
    exact ⟨next, step⟩

@[simp] theorem recoverySnapshotDoesNotChangeObservation (s : State) (snapshot : Option Fleet.State) :
    Snapshot.read (s.withRecoverySnapshot snapshot).fleet = Snapshot.read s.fleet := rfl
theorem sharedRecoveryReboot (v : Variant) (s : State) (next : Fleet.State)
    (online : s.connected = true)
    (edge : Fleet.Step s.fleet.fleet .daemon (.engine (.engine .reboot)) next) :
    let t := s.afterFleet .daemon (s.fleet.afterBase (.engine (.engine .reboot)) next)
    Step v s .daemon (.fleet (.base (.engine (.engine .reboot)))) t ∧
      t.fleet.recoverySnapshot = some s.fleet.fleet ∧ t.fleet.fleet = next ∧
      t.observed = s.observed ∧ t.acknowledged = s.acknowledged ∧ t.published = s.published :=
  ⟨.native _ (.base _ _ _ _ edge trivial trivial) (.inr online) (.inl trivial), rfl, rfl, rfl, rfl, rfl⟩

#print axioms sharedRecoveryReboot


#print axioms Step.rebaseRecovery
#print axioms Step.recoveryEnabled
#print axioms recoverySnapshotDoesNotChangeObservation

abbrev Path (v : Variant) := Fleet.Path (Step v)

theorem gapReadsCurrentState {s t : State} {seq : Nat} (step : Step .original s .daemon (.reconnect seq) t) :
    t.observed = Snapshot.read s.fleet ∧ t.acknowledged = s.published ∧ seq = s.published := by
  cases step
  · exact ⟨rfl, rfl, rfl⟩
  · contradiction

theorem runningOldEpochCanRetire (s : State) (i : IssueId) (id : SessionId) (online : s.connected = true)
    (older : s.olderAttempt i id) (view : s.observed = Snapshot.read s.fleet) :
    ∃ t, Step .original s .daemon (.endObsolete id) t ∧
      ∃ attempt, t.fleet.fleet.engine.world.daemon.attempts id = some attempt ∧ attempt.phase = .ended := by
  have proof := older
  obtain ⟨attempt, status, epoch, found, atIssue, phase, saw, lt⟩ := older
  -- The view is the current read, so the attempt's run is not current and its
  -- end is a retirement, not an unproductive exit (R50).
  have notCurrent : ¬ s.fleet.current attempt.key := by
    rintro ⟨x, row, same, _⟩
    rw [view, ← atIssue] at saw
    simp only [Snapshot.read, row, Option.map_some, Option.some.injEq, Prod.mk.injEq] at saw
    have epochs := congrArg EscalationKey.epoch same
    simp only [Issue.key] at epochs
    omega
  have endAttempt := Move.endAttempt s.fleet.fleet.engine.world id attempt found (by rw [phase]; decide)
  have regularStep : TimedFleet.Step s.fleet .daemon (.base (.engine (.engine (.attemptEnded id)))) _ :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ endAttempt rfl) trivial trivial) trivial
      ⟨_, found, phase, fun _ live => (notCurrent live).elim, fun live => (notCurrent live).elim⟩
  exact ⟨_, .retire s i id _ online proof regularStep, { attempt with phase := .ended },
    by simp [TimedFleet.State.afterBase, put], rfl⟩

theorem newArchitectActRequiresOldAttemptRetired {s t : State} {key : EscalationKey} {id : SessionId}
    (step : Step .original s .daemon (.fleet (.start key id)) t) : s.beforeNewAct key := by
  cases step
  have allowed : s.actGuard (.start key id) ∨
      (Variant.original = .countsActBeforeRetirement ∧ s.currentActGuard (.start key id)) := by assumption
  exact allowed.resolve_right (fun h => (by decide : Variant.original ≠ .countsActBeforeRetirement) h.1)

def State.coherent (s : State) : Prop :=
  s.acknowledged ≤ s.published ∧ (s.acknowledged = s.published → s.observed = Snapshot.read s.fleet)

private theorem stepKeepsCoherence {s t : State} {p : Part} {event : Event}
    (step : Step .original s p event t) (before : s.coherent) : t.coherent := by
  cases step
  case native =>
    rename_i _ _ _ actual _
    by_cases byDispatch : p = .dispatch
    · have bound := before.1
      refine ⟨by simpa [State.afterFleet, byDispatch] using Nat.le_succ_of_le bound, ?_⟩
      intro impossible
      change s.acknowledged = (if p = .dispatch then s.published + 1 else s.published) at impossible
      simp only [ite_eq_left byDispatch] at impossible
      omega
    · refine ⟨by simpa [State.afterFleet, byDispatch] using before.1, fun same => ?_⟩
      exact (before.2 (by simpa [State.afterFleet, byDispatch] using same)).trans (snapshotFrame actual byDispatch).symm
  case disconnect => exact before
  case receive => exact ⟨Nat.le_refl _, fun _ => rfl⟩
  case reconnect => exact ⟨Nat.le_refl _, fun _ => rfl⟩
  case skipSnapshot => contradiction
  case retire =>
    exact ⟨before.1, fun same => (before.2 same).trans (snapshotFrame (by assumption) (by decide)).symm⟩

private theorem pathKeepsCoherence {a b : State} (path : Path .original a b) (initial : a.coherent) : b.coherent := by
  induction path with
  | initial => exact initial
  | next _ step ih => exact stepKeepsCoherence step ih

/-- After a gap the replay reconnects, receives the next publication, retires
an older attempt of the issue, or has settled on the current snapshot. -/
theorem r9B_replaySettles {a s : State} (path : Path .original a s) (record : a.coherent) (key : EscalationKey) :
    (∃ t, Step .original s .daemon (.reconnect s.published) t) ∨
    (∃ t, Step .original s .daemon (.receive s.published) t) ∨
    (∃ id t, s.olderAttempt key.issue id ∧ Step .original s .daemon (.endObsolete id) t) ∨
    (s.observed = Snapshot.read s.fleet ∧ ¬ ∃ id, s.olderAttempt key.issue id) := by
  obtain ⟨ordered, settled⟩ := pathKeepsCoherence path record
  cases online : s.connected
  · exact Or.inl ⟨_, .reconnect s (Or.inl online)⟩
  · by_cases gap : s.acknowledged + 1 < s.published
    · exact Or.inl ⟨_, .reconnect s (Or.inr gap)⟩
    · by_cases next : s.published = s.acknowledged + 1
      · exact Or.inr (Or.inl ⟨_, .receive s online next⟩)
      · by_cases older : ∃ id, s.olderAttempt key.issue id
        · obtain ⟨id, stale⟩ := older
          obtain ⟨t, action, _⟩ := runningOldEpochCanRetire s key.issue id online stale (settled (by omega))
          exact Or.inr (Or.inr (Or.inl ⟨id, t, stale, action⟩))
        · exact Or.inr (Or.inr (Or.inr ⟨settled (by omega), older⟩))

private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def root : EscalationKey := ⟨0, 0⟩
private def running : Attempt := ⟨root, .architect, .running⟩
private def originalFleet : TimedFleet.State := {
  fleet := {
    occupied := [⟨3, root, issue.row.basis, .alreadyWorking⟩]
    engine := { world := {
      dispatch := { issues := put (fun _ => none) 0 (some issue) }
      daemon := { slots := [0], attempts := put (fun _ => none) 5 (some running) } } } } }
private def start := initial originalFleet
private def disconnected : State := { start with connected := false }
private def stopReq : TerminalRequest := .stop root (.person 0) 0 0
private def submittedFleet : TimedFleet.State := { originalFleet with fleet := { originalFleet.fleet with
  finalRequests := put originalFleet.fleet.finalRequests 2 (some stopReq) } }
private def submitted := disconnected.afterFleet .agent submittedFleet
noncomputable section StopFixtures

private def stoppedWorld := originalFleet.fleet.engine.world.stopFamily root issue (.person 0)
private def stoppedFleet : TimedFleet.State := { submittedFleet with fleet := { submittedFleet.fleet with
  finalReplies := put submittedFleet.fleet.finalReplies 2 (some .committed)
  engine := { submittedFleet.fleet.engine with world := stoppedWorld } } }
private def stopped := submitted.afterFleet .dispatch stoppedFleet
private def resumedFleet : TimedFleet.State := { stoppedFleet with fleet := { stoppedFleet.fleet with
  engine := { stoppedFleet.fleet.engine with world := stoppedWorld.resume 0 (issue.withStop root (.person 0)) } } }
private def resumed := stopped.afterFleet .dispatch resumedFleet
private def missed : State := { resumed with connected := true, acknowledged := resumed.published }

private theorem beforeReconnect (v : Variant) : Path v start resumed := by
  have submit : TimedFleet.Step originalFleet .agent (.base (.terminal (.submit 2))) submittedFleet :=
    .base _ _ _ _ (.terminal _ _ _ _
      (.submit _ 2 stopReq rfl ⟨issue, rfl, rfl, rfl, rfl, by intro _ h; cases h⟩) trivial) trivial trivial
  have commit : TerminalCommit stopReq submittedFleet.fleet.engine.world stoppedWorld :=
    .stop _ root (.person 0) 0 0 issue rfl rfl (Or.inl rfl) rfl rfl (by intro _ h; cases h)
  have stoppedStep : TimedFleet.Step submittedFleet .dispatch (.base (.terminal (.answer 2))) stoppedFleet :=
    .base submittedFleet .dispatch (.terminal (.answer 2)) _
      (.terminal _ _ _ _ (.accept _ 2 stopReq stoppedWorld rfl rfl commit) trivial) trivial trivial
  have resume : TimedFleet.Step stoppedFleet .dispatch (.base (.engine (.engine (.resumed 0)))) resumedFleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.resume _ 0 (issue.withStop root (.person 0))
      (.person 0) rfl rfl rfl) rfl) trivial trivial) trivial trivial
  exact .next (.next (.next (.next .initial (.disconnect _ rfl))
    (.native disconnected submit (Or.inl (by decide)) (Or.inl trivial)))
    (.native submitted stoppedStep (Or.inl (by decide)) (Or.inl trivial)))
    (.native stopped resume (Or.inl (by decide)) (Or.inl trivial))

theorem committedStopFixture :
    ∃ before after : TimedFleet.State, ∃ receipt : StopReceipt, ∃ attempt : Attempt,
      TimedFleet.Step before .dispatch (.base (.terminal (.answer 2))) after ∧
      (∃ row, after.fleet.engine.world.dispatch.issues receipt.stopped.issue = some row ∧
        row.stopped = some receipt) ∧
      after.fleet.engine.world.daemon.attempts 5 = some attempt ∧
      attempt.key.issue = receipt.stopped.issue ∧ attempt.key.epoch < receipt.newEpoch ∧
      attempt.phase = .running ∧
      (∀ i x, before.fleet.engine.world.dispatch.issues i = some x →
        ∃ y, after.fleet.engine.world.dispatch.issues i = some y ∧
          y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless) := by
  have commit : TerminalCommit stopReq submittedFleet.fleet.engine.world stoppedWorld :=
    .stop _ root (.person 0) 0 0 issue rfl rfl (Or.inl rfl) rfl rfl (by intro _ h; cases h)
  refine ⟨submittedFleet, stoppedFleet, ⟨root, .person 0, 1⟩, running,
    .base submittedFleet .dispatch (.terminal (.answer 2)) _
      (.terminal _ _ _ _ (.accept _ 2 stopReq stoppedWorld rfl rfl commit) trivial) trivial trivial,
    ⟨_, rfl, rfl⟩, rfl, rfl, by decide, rfl, ?_⟩
  intro i x existsBefore
  by_cases same : i = 0
  · subst i
    change some issue = some x at existsBefore
    cases existsBefore
    exact ⟨_, rfl, rfl, rfl⟩
  · simp [submittedFleet, originalFleet, put, same] at existsBefore

structure Run (v : Variant) where
  state : Nat → State
  owner : Nat → Part
  event : Nat → Event
  valid : ∀ n, Step v (state n) (owner n) (event n) (state (n + 1))

def Run.retirementFair {v : Variant} (run : Run v) : Prop :=
  ∀ id n, (∀ m ≥ n, ∃ t, Step v (run.state m) .daemon (.endObsolete id) t) →
    ∃ m ≥ n, run.event m = .endObsolete id

private def tickAfter {v : Variant} (s : State) (online : s.connected = true) : Run v where
  state n := { s with fleet := { s.fleet with now := s.fleet.now + n } }
  owner _ := .daemon
  event _ := .fleet .tick
  valid _n := .native _ (.tick _) (Or.inr online) (Or.inl trivial)

private theorem fairNoOld {v : Variant} {s : State} (online : s.connected = true)
    (noneOlder : ∀ i id, ¬ s.olderAttempt i id) : (tickAfter (v := v) s online).retirementFair := by
  intro id n enabled
  obtain ⟨t, retire⟩ := enabled n (Nat.le_refl n)
  cases retire
  exact (noneOlder _ id (by assumption)).elim

/-- The original observes the stop through its epoch even though both writes
    occurred offline. The mutant acknowledges the same watermark but keeps
    the old architect running forever under the same retirement scheduler. -/
theorem stopResumeAcrossGapControl :
    ∃ retired, Path .original start retired ∧
      (retired.fleet.fleet.engine.world.daemon.attempts 5).map (·.phase) = some .ended ∧
      ∃ mutant : Run .losesGapSnapshot, Path .losesGapSnapshot start (mutant.state 0) ∧
        mutant.retirementFair ∧ ∀ n, (Snapshot.read (mutant.state n).fleet).issues 0 = some (.todo, 1) ∧
          (mutant.state n).observed.issues 0 = some (.in_progress, 0) ∧
          (mutant.state n).fleet.fleet.engine.world.daemon.attempts 5 = some running := by
  have stale : resumed.reconcile.olderAttempt 0 5 := ⟨running, .todo, 1, rfl, rfl, rfl, rfl, by decide⟩
  obtain ⟨retired, endMove, rec, found, ended⟩ := runningOldEpochCanRetire resumed.reconcile 0 5 rfl stale rfl
  have noneOlder : ∀ i id, ¬ missed.olderAttempt i id := by
    intro i id
    rintro ⟨attempt, status, epoch, found, atIssue, _, saw, older⟩
    by_cases same : id = 5
    · subst id
      have identified : running = attempt := Option.some.inj found
      subst attempt
      change (0 : Nat) = i at atIssue
      subst i
      have staleEpoch : (0 : Nat) = epoch := congrArg Prod.snd (Option.some.inj saw)
      omega
    · change (if id = 5 then some running else none) = some attempt at found
      simp [same] at found
  refine ⟨retired, .next (.next (beforeReconnect _) (.reconnect resumed (Or.inl rfl))) endMove,
    by rw [found, Option.map_some, ended], tickAfter missed rfl,
    .next (beforeReconnect _) (.skipSnapshot resumed rfl (Or.inl rfl)), fairNoOld rfl noneOlder, ?_⟩
  intro _
  exact ⟨rfl, rfl, rfl⟩

private def nextKey : EscalationKey := ⟨0, 1⟩
private def resumedRow : Issue := { issue.withStop root (.person 0) with
  row := (issue.withStop root (.person 0)).row.edit .todo false }
private def againRow : Issue := { resumedRow with row := resumedRow.row.edit .in_progress false }
private def nextGrant : Admission.Reservation := ⟨4, nextKey, resumedRow.row.basis, .needsGrant⟩
private def freeFleet : TimedFleet.State := { resumedFleet with fleet := { resumedFleet.fleet with
  occupied := []
  engine := { resumedFleet.fleet.engine with world := { resumedFleet.fleet.engine.world with daemon := {
    resumedFleet.fleet.engine.world.daemon with slots := [] } } } } }
private def free := resumed.reconcile.afterFleet .daemon freeFleet
private def eligibleFleet : TimedFleet.State := { freeFleet with fleet := { freeFleet.fleet with
  eligibility := put freeFleet.fleet.eligibility 0 (some ⟨resumedRow.row.basis, true⟩) } }
private def eligible := free.afterFleet .dispatch eligibleFleet
private def reservedFleet : TimedFleet.State := { eligibleFleet with fleet := { eligibleFleet.fleet with
  occupied := [nextGrant]
  grants := put eligibleFleet.fleet.grants 4 (some nextGrant)
  engine := { eligibleFleet.fleet.engine with world := { eligibleFleet.fleet.engine.world with daemon := {
    eligibleFleet.fleet.engine.world.daemon with slots := [0] } } } } }
private def reserved := eligible.afterFleet .daemon reservedFleet
private def admittedFleet : TimedFleet.State := { reservedFleet with fleet := { reservedFleet.fleet with
  grantReplies := put reservedFleet.fleet.grantReplies 4 (some (reservedFleet.fleet.admission.answer nextGrant).1)
  engine := { reservedFleet.fleet.engine with world := (reservedFleet.fleet.admission.answer nextGrant).2 } } }
private def admitted := reserved.afterFleet .dispatch admittedFleet
private def newViewed := admitted.reconcile

private theorem readmission (v : Variant) : Path v start newViewed := by
  have released : TimedFleet.Step resumedFleet .daemon (.base (.admission (.release 3))) freeFleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.release _ ⟨3, root, issue.row.basis, .alreadyWorking⟩
      (List.mem_cons_self ..) (Or.inr ⟨resumedRow, rfl, Or.inl (by decide)⟩)) trivial) trivial trivial
  have verdict : TimedFleet.Step freeFleet .dispatch (.base (.admission (.eligibility 0))) eligibleFleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 0 resumedRow true rfl) trivial) trivial trivial
  have first : ∀ j x route, eligibleFleet.fleet.admission.candidate j x route →
      eligibleFleet.fleet.admission.precedesOrTies 0 .needsGrant j route := by
    intro j x route candidate
    have found := candidate.1.2.2
    change (if j = 0 then _ else none) = some _ at found
    by_cases eq : j = 0
    · subst j
      have eq : resumedRow = x := Option.some.inj candidate.1.1
      subst x
      cases route
      · exact Admission.State.precedesSelf _ _ _
      · rcases candidate.2.1 with h | h | h | h <;> cases h
    · simp [eq] at found
  have reserve : TimedFleet.Step eligibleFleet .daemon (.base (.admission (.reserve 4))) reservedFleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.reserve _ 0 4 resumedRow .needsGrant
      ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ h => by cases h⟩ (by decide) rfl first) trivial) trivial trivial
  have grant : TimedFleet.Step reservedFleet .dispatch (.base (.admission (.reply 4))) admittedFleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ 4 nextGrant rfl rfl rfl) trivial) trivial trivial
  exact .next (.next (.next (.next (.next (.next (beforeReconnect _) (.reconnect resumed (Or.inl rfl)))
    (.native resumed.reconcile released (Or.inr rfl) (Or.inl trivial)))
    (.native free verdict (Or.inl (by decide)) (Or.inl trivial)))
    (.native eligible reserve (Or.inr rfl) (Or.inl trivial)))
    (.native reserved grant (Or.inl (by decide)) (Or.inl trivial)))
    (.reconnect admitted (Or.inr (by decide)))

/-- The next grant is committed and acknowledged, yet the known running
    attempt from the preceding epoch is a retirement debt, not a live turn. -/
theorem nextEpochActBeforeRetirementControl :
    Path .original start newViewed ∧
    (∃ retired, Step .original newViewed .daemon (.endObsolete 5) retired ∧
      (retired.fleet.fleet.engine.world.daemon.attempts 5).map (·.phase) = some .ended) ∧
    ∃ premature, Path .countsActBeforeRetirement start premature ∧
      Step .countsActBeforeRetirement newViewed .daemon (.fleet (.start nextKey 8)) premature ∧
      premature.fleet.fleet.engine.world.daemon.attempts 8 = some ⟨nextKey, .architect, .pending⟩ ∧
      ¬ newViewed.beforeNewAct nextKey := by
  have older : newViewed.olderAttempt 0 5 := ⟨running, .in_progress, 1, rfl, rfl, rfl, rfl, by decide⟩
  have unused : ¬ LiveOrReplacing admittedFleet.fleet.engine.world nextKey := by
    rintro ⟨id, attempt, found, atKey, _⟩
    change (if id = 5 then some running else none) = some attempt at found
    by_cases eq : id = 5
    · subst id
      have h : running = attempt := Option.some.inj found
      subst attempt
      cases atKey
    · simp [eq] at found
  have noWait : ¬ admittedFleet.fleet.engine.world.openPersonWait nextKey := by
    rintro ⟨_, _, h, _⟩
    cases h
  have slot : admittedFleet.fleet.hasAdmittedSlot nextKey := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have intent : TimedFleet.Step admittedFleet .daemon (.start nextKey 8) _ :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ nextKey 8 againRow 0 rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl noWait (Nat.le_refl _)) trivial ⟨⟨0, rfl⟩, slot⟩)
      (Nat.le_refl _) unused rfl rfl
  have bad := Step.native (v := .countsActBeforeRetirement) newViewed intent (Or.inr rfl)
    (Or.inr ⟨rfl, .in_progress, rfl⟩)
  obtain ⟨retired, endMove, _, attemptEnd, phase⟩ := runningOldEpochCanRetire newViewed 0 5 rfl older rfl
  exact ⟨readmission _, ⟨retired, endMove, by rw [attemptEnd, Option.map_some, phase]⟩,
    _, .next (readmission _) bad, bad, rfl, fun correct => correct.2 ⟨5, older⟩⟩

private theorem nativeOnFleet {v s t p e} (move : Step v s p (.fleet e) t) :
    TimedFleet.Step s.fleet p e t.fleet := by
  cases move
  assumption

private theorem withoutCursor {v s t} (path : Path v s t) : Fleet.Path TimedFleet.Step s.fleet t.fleet := by
  induction path with
  | initial => exact .initial
  | next _ step ih =>
    cases step <;> first | exact ih | exact .next ih (by assumption)

/-- Erase the replay-only edges of the real stop, resume and readmission
prefix. There is no native stop feed in this sequence. -/
theorem nativeReadmissionWithoutFeed :
    ∃ before fork next nextAfterRetirement : TimedFleet.State,
      Fleet.Path TimedFleet.Step before fork ∧
      fork.fleet.engine.world.daemon.attempts 5 = some ⟨⟨0, 0⟩, .architect, .running⟩ ∧
      (∀ id a, fork.fleet.engine.world.daemon.attempts id = some a →
        id = 5 ∧ a = ⟨⟨0, 0⟩, .architect, .running⟩) ∧
      (∃ row, fork.fleet.engine.world.dispatch.issues 0 = some row ∧
        row.row.basis.epoch = 1 ∧ row.stepless = true) ∧
      fork.fleet.engine.world.workerIdUnclaimed 8 ∧
      TimedFleet.Step fork .daemon (.start ⟨0, 1⟩ 8) next ∧
      TimedFleet.Step (NativeTiming.retireOlder fork 5 ⟨⟨0, 0⟩, .architect, .running⟩)
        .daemon (.start ⟨0, 1⟩ 8) nextAfterRetirement := by
  obtain ⟨trace, _, _, _, startNext, _, _⟩ := nextEpochActBeforeRetirementControl
  have allOld (id : SessionId) (a : Attempt) (found : admittedFleet.fleet.engine.world.daemon.attempts id = some a) :
      id = 5 ∧ a = running := by
    change (if id = 5 then some running else none) = some a at found
    by_cases equal : id = 5
    · subst id
      exact ⟨rfl, (Option.some.inj found).symm⟩
    · simp [equal] at found
  let retired := NativeTiming.retireOlder admittedFleet 5 running
  have noLive : ¬ LiveOrReplacing retired.fleet.engine.world nextKey := by
    rintro ⟨id, attempt, found, sameKey, _⟩
    by_cases target : id = 5
    · subst id
      have same : { running with phase := .ended } = attempt := Option.some.inj found
      subst attempt
      cases sameKey
    · have frame := (NativeTiming.retireOlderExactly admittedFleet 5 running).2.2.2.2.2.2 id target
      change (NativeTiming.retireOlder admittedFleet 5 running).fleet.engine.world.daemon.attempts id = some attempt at found
      rw [frame] at found
      exact (target (allOld id attempt found).1).elim
  have noWait : ¬ retired.fleet.engine.world.openPersonWait nextKey := by
    rintro ⟨_, _, impossible, _⟩
    cases impossible
  have slot : retired.fleet.hasAdmittedSlot nextKey := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have launch : TimedFleet.Step retired .daemon (.start nextKey 8) _ :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ nextKey 8 againRow 0 rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl noWait (Nat.le_refl _)) trivial ⟨⟨0, rfl⟩, slot⟩)
      (Nat.le_refl _) noLive rfl rfl
  exact ⟨_, _, _, _, withoutCursor trace, rfl, allOld, ⟨againRow, rfl, rfl, rfl⟩,
    (fun _ _ _ known => by cases known), nativeOnFleet startNext, launch⟩

end StopFixtures

structure Cursor where
  observed : Snapshot
  connected : Bool
  published : Nat
  acknowledged : Nat

def State.cursor (s : State) : Cursor := ⟨s.observed, s.connected, s.published, s.acknowledged⟩

def Cursor.withFleet (cursor : Cursor) (fleet : TimedFleet.State) : State :=
  ⟨fleet, cursor.observed, cursor.connected, cursor.published, cursor.acknowledged⟩

theorem Cursor.roundTrip (s : State) : s.cursor.withFleet s.fleet = s := by
  cases s
  rfl

end Engine.V7.TimedFleet.GapControls
