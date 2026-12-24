import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.ReleaseRetry
import Engine.Proofs.R12b.Quiet

namespace Engine.V7.Contracts.Proofs.R12a2.RetryLoop

open Engine.V6 TimedFleet RuleRunner
open Engine.V7.Proofs.R12b (atClock settledClockStep)

abbrev key : EscalationKey := ⟨0, 0⟩
abbrev row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

structure Frame (s : RuleRunner.State) (id : SessionId) : Prop where
  cut : ReleaseRetry.RetryCut s key id row
  startLimit : s.fleet.startLimit = 1
  cap : s.fleet.backoffCap ≤ 1
  idleOperator : s.native.pendingRelease = none
  noSavedReady : ∀ j, s.native.savedReady j = none
  noFence : s.native.drain.control 0 = none
  noWork : ∀ i j, (world s).dispatch.work i j = none
  attempts : ∀ j a, (world s).daemon.attempts j = some a → j < id ∧ a.phase = .ended
  fresh : ∀ j ≥ id, s.fleet.starts j = none ∧ s.fleet.results j = none ∧
    (s.native.drain.rows 0).effects (.start, j) = none ∧
    (s.native.drain.rows 0).effects (.executionGrant, j) = none ∧
    (s.native.drain.rows 0).receipts (.start, j) = none ∧
    (s.native.drain.rows 0).dispositions (.start, j) = none

abbrev allocated (s : RuleRunner.State) (id : Nat) := ReleaseRetry.allocated s key id
abbrev sent (s : RuleRunner.State) (id : Nat) := ReleaseRetry.transmitted (allocated s id) key id
abbrev ticked (s : RuleRunner.State) (id : Nat) := atClock (sent s id) (s.fleet.now + 1)
abbrev expired (s : RuleRunner.State) (id : Nat) :=
  ReleaseRetry.timedOut (ticked s id) id (ReleaseRetry.startTicket s key)
abbrev advanced (s : RuleRunner.State) (id : Nat) := atClock (expired s id) (s.fleet.now + 2)

private theorem captureKeepsIdle {s : RuleRunner.State} (quiet : s.native.pendingRelease = none)
    (e : TimedFleet.Event) (t : TimedFleet.State) : (s.native.captureFleet s.fleet e t).pendingRelease = none := by
  change s.native.pendingRelease.bind _ = none
  rw [quiet]
  rfl

private theorem sentIdle {s : RuleRunner.State} {id} (f : Frame s id) : (sent s id).native.pendingRelease = none :=
  captureKeepsIdle (captureKeepsIdle f.idleOperator (.start key id) _) (.send id) _

private theorem expiredIdle {s : RuleRunner.State} {id} (f : Frame s id) : (expired s id).native.pendingRelease = none :=
  captureKeepsIdle (sentIdle f) (.timeout id) _

private theorem sentAttemptFrame (s : RuleRunner.State) (id : Nat) :
    (world (sent s id)).daemon.attempts = put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩) := rfl

private theorem atExpiryAttempts (s : RuleRunner.State) (id : Nat) :
    (world (expired s id)).daemon.attempts = put (world s).daemon.attempts id (some ⟨key, .architect, .ended⟩) := by
  rw [ReleaseRetry.expiredAttemptFrame]
  change put (put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩)) id
    (some ⟨key, .architect, .ended⟩) = _
  funext j
  by_cases same : j = id <;> simp [put, same]

private theorem afterHistory {s : RuleRunner.State} {id j : Nat} {a : Attempt} (f : Frame s id)
    (hit : (world (advanced s id)).daemon.attempts j = some a) : j < id + 1 ∧ a.phase = .ended := by
  change (world (expired s id)).daemon.attempts j = some a at hit
  rw [atExpiryAttempts] at hit
  by_cases same : j = id
  · subst j
    have eq : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj (by simpa [put] using hit)
    exact ⟨Nat.lt_succ_self _, (congrArg Attempt.phase eq).symm⟩
  · rw [put, ite_eq_right same] at hit
    obtain ⟨before, ended⟩ := f.attempts j a hit
    exact ⟨Nat.lt_trans before (Nat.lt_succ_self id), ended⟩

private theorem noWorkerSent {s : RuleRunner.State} {id : Nat} (f : Frame s id) :
    ∀ j subject, (world (sent s id)).daemon.attempts j ≠ some ⟨subject, .worker, .running⟩ := by
  intro j subject hit
  rw [sentAttemptFrame] at hit
  by_cases same : j = id
  · subst j
    simp [put] at hit
  · rw [put, ite_eq_right same] at hit
    cases (f.attempts j _ hit).2

theorem cycle {s : RuleRunner.State} {id : Nat} (f : Frame s id) :
    RuleRunner.Step Original s .daemon (.fleet (.start key id)) (allocated s id) ∧
    RuleRunner.Step Original (allocated s id) .daemon (.fleet (.send id)) (sent s id) ∧
    RuleRunner.Step Original (sent s id) .daemon (.fleet .tick) (ticked s id) ∧
    RuleRunner.Step Original (ticked s id) .daemon (.fleet (.timeout id)) (expired s id) ∧
    RuleRunner.Step Original (expired s id) .daemon (.fleet .tick) (advanced s id) := by
  let c := f.cut
  obtain ⟨_, _, _, grant, receipt, disposition⟩ := f.fresh id (Nat.le_refl _)
  obtain ⟨start, send⟩ := ReleaseRetry.retryThenSend c rfl rfl rfl rfl grant receipt disposition
  have clock := settledClockStep (rules := Original) (sent s id) s.fleet.now c.unattached c.ungapped c.quiet
    (sentIdle f) (noWorkerSent f)
  have inFlight := ReleaseRetry.transmittedPending (key := key) c.unanswered
  have due : (ReleaseRetry.startTicket s key).dueAt ≤ (ticked s id).fleet.now := by
    change s.fleet.now + s.fleet.startLimit ≤ s.fleet.now + 1
    rw [f.startLimit]
    exact Nat.le_refl _
  have fail := ReleaseRetry.timeout (s := ticked s id) (ticket := ReleaseRetry.startTicket s key)
    ⟨c.configured, c.quiet, c.ungapped, c.unattached, inFlight.1, inFlight.2,
      State.noProtectedReady (f.noSavedReady id), due⟩
  have noWorker : ∀ j subject, (world (expired s id)).daemon.attempts j ≠ some ⟨subject, .worker, .running⟩ := by
    intro j subject hit
    cases (afterHistory f (j := j) hit).2
  have advance := settledClockStep (rules := Original) (expired s id) (s.fleet.now + 1)
    c.unattached c.ungapped c.quiet (expiredIdle f) noWorker
  exact ⟨start, send, clock, fail, advance⟩

private theorem nextOtherAddress {s : RuleRunner.State} {id j : Nat} (different : j ≠ id)
    (kind : OpaqueModeDrain.Kind) :
    let b := s.native.drain.rows 0
    let a := (advanced s id).native.drain.rows 0
    a.effects (kind, j) = b.effects (kind, j) ∧ a.receipts (kind, j) = b.receipts (kind, j) ∧
      a.dispositions (kind, j) = b.dispositions (kind, j) := by
  dsimp only
  have same : (advanced s id).native.drain = (sent s id).native.drain :=
    ReleaseRetry.expiredDrainUnchanged (ticked s id) id _
  rw [same]
  exact ReleaseRetry.transmissionLeavesOtherDrain (s := s) (key := key) different 0 kind

private theorem nextFresh {s : RuleRunner.State} {id : Nat} (f : Frame s id) :
    ∀ j ≥ id + 1, (advanced s id).fleet.starts j = none ∧ (advanced s id).fleet.results j = none ∧
    ((advanced s id).native.drain.rows 0).effects (.start, j) = none ∧
    ((advanced s id).native.drain.rows 0).effects (.executionGrant, j) = none ∧
    ((advanced s id).native.drain.rows 0).receipts (.start, j) = none ∧
    ((advanced s id).native.drain.rows 0).dispositions (.start, j) = none := by
  intro j later
  have other : j ≠ id := by omega
  obtain ⟨ticket, result, effect, grant, receipt, disposition⟩ := f.fresh j (Nat.le_trans (Nat.le_succ id) later)
  have startFrame := nextOtherAddress (s := s) other .start
  have grantFrame := nextOtherAddress (s := s) other .executionGrant
  refine ⟨?_, ?_, startFrame.1.trans effect, grantFrame.1.trans grant, startFrame.2.1.trans receipt,
    startFrame.2.2.trans disposition⟩
  · change put s.fleet.starts id (some (ReleaseRetry.startTicket s key)) j = none
    simpa [put, other] using ticket
  · change put s.fleet.results id (some (.timedOut (s.fleet.now + 1))) j = none
    simpa [put, other] using result

theorem advances {s : RuleRunner.State} {id : Nat} (f : Frame s id) : Frame (advanced s id) (id + 1) := by
  let t := advanced s id
  let c := f.cut
  have fresh := nextFresh f
  have metadata : (t.native.drain.ledger t.fleet 0).phase = .active .a2 ∧ (t.native.drain.ledger t.fleet 0).epoch = 0 := by
    have control : t.native.drain.control 0 = s.native.drain.control 0 := by
      change (expired s id).native.drain.control 0 = _
      rw [ReleaseRetry.expiredDrainUnchanged]
      exact congrFun (ReleaseRetry.transmissionKeepsControl s key id) 0
    have issue : (NativeDrain.world t.fleet).dispatch.issues 0 = some row := c.issue
    unfold NativeDrain.State.ledger
    rw [control, f.noFence, issue]
    exact ⟨rfl, rfl⟩
  have fence : t.native.drain.control 0 = none := by
    change (expired s id).native.drain.control 0 = none
    rw [ReleaseRetry.expiredDrainUnchanged]
    exact (congrFun (ReleaseRetry.transmissionKeepsControl s key id) 0).trans f.noFence
  have due := ReleaseRetry.expiredRetryDue (s := ticked s id) (id := id) (ticket := ReleaseRetry.startTicket s key) rfl f.cap
  refine ⟨?_, f.startLimit, f.cap, expiredIdle f, f.noSavedReady, fence, f.noWork,
    (fun j a h => afterHistory f (j := j) (a := a) h), fresh⟩
  refine {
    configured := c.configured, quiet := c.quiet, ungapped := c.ungapped, unattached := c.unattached,
    queuePermit := trivial, openRelease := c.openRelease, slot := c.slot, listedSlot := c.listedSlot,
    issue := c.issue, current := c.current, active := c.active, unborn := ?_,
    noPriorTicket := (fresh _ (Nat.le_refl _)).1, unanswered := (fresh _ (Nat.le_refl _)).2.1,
    noPriorEffect := (fresh _ (Nat.le_refl _)).2.2.1,
    modeGuard := Rules.permitsEpochZero _ _ _ rfl,
    decider := ⟨row, c.issue, rfl, rfl, metadata.1, metadata.2⟩,
    idFresh := ?_, openMode := ?_, notWorking := ?_, notWaiting := c.notWaiting, due := due }
  · cases found : (world t).daemon.attempts (id + 1) with
    | none => rfl
    | some a => exact (Nat.lt_irrefl _ (afterHistory f (j := id + 1) (a := a) found).1).elim
  · intro i j _ found
    have missing := f.noWork i j
    change (world s).dispatch.work i j = some _ at found
    rw [missing] at found
    cases found
  · unfold NativeDrain.Ledger.activeAt NativeDrain.State.ledger
    have issue : (NativeDrain.world t.fleet).dispatch.issues 0 = some row := c.issue
    rw [fence, issue]
    exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · rintro ⟨j, a, found, _, _, live⟩
    have ended := (afterHistory f (j := j) (a := a) found).2
    rcases live with running | pending
    · cases ended.symm.trans running
    · cases ended.symm.trans pending

def rounds (s : RuleRunner.State) (first : Nat) : Nat → RuleRunner.State
  | 0 => s
  | n + 1 => advanced (rounds s first n) (first + n)

theorem roundFrame {s : RuleRunner.State} {first : Nat} (init : Frame s first) (n : Nat) :
    Frame (rounds s first n) (first + n) := by
  induction n with
  | zero => exact init
  | succ n previous => exact advances previous

private def phaseState (s : RuleRunner.State) (id : Nat) : Nat → RuleRunner.State
  | 0 => s
  | 1 => allocated s id
  | 2 => sent s id
  | 3 => ticked s id
  | _ => expired s id

private def phaseEvent (id : Nat) : Nat → RuleRunner.Event
  | 0 => .fleet (.start key id)
  | 1 => .fleet (.send id)
  | 3 => .fleet (.timeout id)
  | _ => .fleet .tick

private theorem phaseEdge {s : RuleRunner.State} {id : Nat} (f : Frame s id) (phase : Nat) (inRound : phase < 5) :
    RuleRunner.Step Original (phaseState s id phase) .daemon (phaseEvent id phase)
      (if phase = 4 then advanced s id else phaseState s id (phase + 1)) := by
  rcases phase with _ | _ | _ | _ | _ | phase
  · exact (cycle f).1
  · exact (cycle f).2.1
  · exact (cycle f).2.2.1
  · exact (cycle f).2.2.2.1
  · exact (cycle f).2.2.2.2
  · omega

private theorem phaseQuiet {s : RuleRunner.State} {id : Nat} (f : Frame s id) (phase : Nat) (inRound : phase < 5) :
    Original.allowsNormal (phaseState s id phase).native := by
  have same : (phaseState s id phase).native.pendingInput = s.native.pendingInput := by
    rcases phase with _ | _ | _ | _ | _ | phase <;> first | rfl | omega
  simp [Rules.allowsNormal, same, f.cut.quiet]

/-- Each five-edge round writes a fresh ticket, transmits it, and records
its real timeout before advancing the capped backoff. -/
def run {s : RuleRunner.State} {first : Nat} (init : Frame s first) (mail : SenderState) : Runner Original where
  state n := phaseState (rounds s first (n / 5)) (first + n / 5) (n % 5)
  event n := phaseEvent (first + n / 5) (n % 5)
  owner _ := .daemon
  sender _ := mail
  senderEvent _ := none
  valid n := by
    have inRound : n % 5 < 5 := Nat.mod_lt _ (by decide)
    have edge := phaseEdge (roundFrame init (n / 5)) (n % 5) inRound
    have composed := CloseMail.normalLocalStep (mail := mail) edge (phaseQuiet (roundFrame init (n / 5)) (n % 5) inRound)
    by_cases endRound : n % 5 = 4
    · have nextRound : (n + 1) / 5 = n / 5 + 1 := by omega
      have nextPhase : (n + 1) % 5 = 0 := by omega
      simpa only [Nat.not_lt_zero, ite_false, endRound, ite_true, nextRound, nextPhase, phaseState, rounds] using composed
    · have nextRound : (n + 1) / 5 = n / 5 := by omega
      have nextPhase : (n + 1) % 5 = n % 5 + 1 := by omega
      simpa only [Nat.not_lt_zero, ite_false, endRound, nextRound, nextPhase] using composed

theorem runClock {s : RuleRunner.State} {first : Nat} (init : Frame s first) (mail : SenderState) :
    ClockRuns (run init mail) := by
  have times (q : Nat) : (rounds s first q).fleet.now = s.fleet.now + 2 * q := by
    induction q with
    | zero => simp [rounds]
    | succ q old =>
      change (rounds s first q).fleet.now + 2 = _
      omega
  intro n deadline
  let q := max n deadline
  have before : n ≤ q := Nat.le_max_left ..
  have after : deadline ≤ q := Nat.le_max_right ..
  refine ⟨5 * q, by omega, ?_⟩
  have quotient : (5 * q) / 5 = q := by omega
  have phase : (5 * q) % 5 = 0 := by omega
  change deadline ≤ (phaseState (rounds s first ((5 * q) / 5)) (first + (5 * q) / 5) ((5 * q) % 5)).fleet.now
  rw [quotient, phase]
  change deadline ≤ (rounds s first q).fleet.now
  rw [times]
  omega

theorem runServesStart {s : RuleRunner.State} {first : Nat} (init : Frame s first) (mail : SenderState) :
    Services (run init mail) .daemon (fun e => ∃ id, timedEvent e = some (.start key id)) := by
  intro n _
  refine ⟨5 * n, by omega, rfl, first + n, ?_⟩
  change timedEvent (phaseEvent (first + (5 * n) / 5) ((5 * n) % 5)) = _
  have quotient : (5 * n) / 5 = n := by omega
  have phase : (5 * n) % 5 = 0 := by omega
  rw [quotient, phase]
  rfl

theorem runEvents {s : RuleRunner.State} {first : Nat} (init : Frame s first) (mail : SenderState) (n : Nat) :
    (run init mail).event n = .fleet .tick ∨
    (∃ id, (run init mail).event n = .fleet (.start key id)) ∨
    (∃ id, (run init mail).event n = .fleet (.send id)) ∨
    (∃ id, (run init mail).event n = .fleet (.timeout id)) := by
  let id := first + n / 5
  let phase := n % 5
  have within : phase < 5 := Nat.mod_lt _ (by decide)
  change phaseEvent id phase = .fleet .tick ∨
    (∃ j, phaseEvent id phase = .fleet (.start key j)) ∨
    (∃ j, phaseEvent id phase = .fleet (.send j)) ∨
    (∃ j, phaseEvent id phase = .fleet (.timeout j))
  rcases phase with _ | _ | _ | _ | _ | phase
  · exact .inr (.inl ⟨id, rfl⟩)
  · exact .inr (.inr (.inl ⟨id, rfl⟩))
  · exact .inl rfl
  · exact .inr (.inr (.inr ⟨id, rfl⟩))
  · exact .inl rfl
  · omega

private theorem phaseKeepsOlderAttempt (s : RuleRunner.State) {id older phase : Nat}
    (earlier : older < id) (inside : phase < 5) :
    (world (phaseState s id phase)).daemon.attempts older = (world s).daemon.attempts older := by
  have other := Nat.ne_of_lt earlier
  have queued : (world (allocated s id)).daemon.attempts older = (world s).daemon.attempts older := by
    change put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩) older = _
    exact ite_eq_right other
  have transmitted : (world (sent s id)).daemon.attempts older = (world s).daemon.attempts older := by
    rw [sentAttemptFrame, put, ite_eq_right other]
  have finished : (world (expired s id)).daemon.attempts older = (world s).daemon.attempts older := by
    rw [atExpiryAttempts, put, ite_eq_right other]
  rcases phase with _ | _ | _ | _ | _ | phase
  · rfl
  · exact queued
  · exact transmitted
  · exact transmitted
  · exact finished
  · omega

/-- After a fixed attempt's generation, any record of that attempt has
ended. Later rounds use genuinely fresh addresses. -/
theorem runEventuallyEnded {s : RuleRunner.State} {first : Nat} (init : Frame s first)
    (mail : SenderState) (id : SessionId) :
    ∀ n ≥ 5 * (id + 1), ∀ attempt, (world ((run init mail).state n)).daemon.attempts id = some attempt →
      attempt.phase = .ended := by
  intro n later attempt found
  let q := n / 5
  let phase := n % 5
  have turn : id + 1 ≤ q := by
    apply (Nat.le_div_iff_mul_le (by decide : 0 < 5)).2
    rw [Nat.mul_comm]
    exact later
  have firstLater : id < first + q :=
    Nat.lt_of_lt_of_le (Nat.lt_succ_self id) (Nat.le_trans turn (Nat.le_add_left q first))
  have small : phase < 5 := Nat.mod_lt _ (by decide)
  have frame := roundFrame init q
  change (world (phaseState (rounds s first q) (first + q) phase)).daemon.attempts id = some attempt at found
  rw [phaseKeepsOlderAttempt _ firstLater small] at found
  exact (frame.attempts _ _ found).2

theorem runEventuallyNoPending {s : RuleRunner.State} {first : Nat} (init : Frame s first)
    (mail : SenderState) (id : SessionId) :
    ∀ n ≥ 5 * (id + 1), ∀ ticket, ¬ ((run init mail).state n).fleet.pending id ticket := by
  intro n later ticket facts
  cases runEventuallyEnded init mail id n later _ facts.2.2

#print axioms runEventuallyEnded

private theorem phaseNeverRunning {s : RuleRunner.State} {id phase : Nat} (f : Frame s id)
    (within : phase < 5) (j : SessionId) (k : EscalationKey) (role : Role) :
    (world (phaseState s id phase)).daemon.attempts j ≠ some ⟨k, role, .running⟩ := by
  have base : (world s).daemon.attempts j ≠ some ⟨k, role, .running⟩ := by
    intro found
    cases (f.attempts j _ found).2
  have pending : put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩) j ≠
      some ⟨k, role, .running⟩ := by
    intro found
    by_cases same : j = id
    · subst j
      rw [put, ite_eq_left rfl] at found
      cases congrArg Attempt.phase (Option.some.inj found)
    · rw [put, ite_eq_right same] at found
      exact base found
  rcases phase with _ | _ | _ | _ | _ | phase
  · exact base
  · exact pending
  · exact pending
  · exact pending
  · intro found
    have result := afterHistory f (j := j) (a := ⟨k, role, .running⟩) found
    cases result.2
  · omega

theorem runNeverRunning {s : RuleRunner.State} {first : Nat} (init : Frame s first) (mail : SenderState)
    (n : Nat) (id : SessionId) (k : EscalationKey) (role : Role) :
    (world ((run init mail).state n)).daemon.attempts id ≠ some ⟨k, role, .running⟩ :=
  phaseNeverRunning (roundFrame init (n / 5)) (Nat.mod_lt _ (by decide)) id k role

private theorem roundsAdmissionFrame (s : RuleRunner.State) (first q : Nat) :
    (fleet (rounds s first q)).occupied = (fleet s).occupied ∧
    (fleet (rounds s first q)).grantReplies = (fleet s).grantReplies ∧
    (world (rounds s first q)).dispatch = (world s).dispatch := by
  induction q with
  | zero => exact ⟨rfl, rfl, rfl⟩
  | succ n prior => exact prior

theorem runKeepsAdmissionFrame {s : RuleRunner.State} {first : Nat} (init : Frame s first) (mail : SenderState)
    (n : Nat) : let t := (run init mail).state n
    (fleet t).occupied = (fleet s).occupied ∧ (fleet t).grantReplies = (fleet s).grantReplies ∧
      (world t).dispatch = (world s).dispatch := by
  let q := n / 5
  let phase := n % 5
  have within : phase < 5 := Nat.mod_lt _ (by decide)
  let t := phaseState (rounds s first q) (first + q) phase
  change (fleet t).occupied = (fleet s).occupied ∧ (fleet t).grantReplies = (fleet s).grantReplies ∧
    (world t).dispatch = (world s).dispatch
  have frame : (fleet t).occupied = (fleet (rounds s first q)).occupied ∧
      (fleet t).grantReplies = (fleet (rounds s first q)).grantReplies ∧
      (world t).dispatch = (world (rounds s first q)).dispatch := by
    rcases phase with _ | _ | _ | _ | _ | phase <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  have base := roundsAdmissionFrame s first q
  exact ⟨frame.1.trans base.1, frame.2.1.trans base.2.1, frame.2.2.trans base.2.2⟩

def serviceTransportView (s : RuleRunner.State) :=
  (s.modeIssue, s.gap, s.request, s.native.pendingInput, s.native.pendingRelease,
    s.fleet.releaseActor, s.native.savedReady, (fleet s).release)

def serviceWorldView (s : RuleRunner.State) :=
  ((world s).agents, (world s).daemon.personWaits, (fleet s).grants, (fleet s).workRequests,
    (fleet s).workReplies, (fleet s).finalRequests, (fleet s).finalReplies, (fleet s).eligibility)

def serviceParentView (s : RuleRunner.State) :=
  ((fleet s).engine.eligibleSince, (fleet s).engine.pending, (fleet s).engine.owed, (fleet s).engine.refused,
    (fleet s).engine.parentChoices, (fleet s).engine.decisions)

def serviceNativeView (s : RuleRunner.State) :=
  (s.native.workers, s.native.duties, s.native.finalization, s.native.drain.control,
    s.native.drain.workerCancellations, s.native.choice)

private theorem captureStartService (a : NativeState) (before after : TimedFleet.State) (id : Nat)
    (configured : a.limits = some {}) :
    let b := a.captureFleet before (.start key id) after
    (b.workers, b.duties, b.finalization, b.drain.control, b.drain.workerCancellations, b.choice) =
      (a.workers, a.duties, a.finalization, a.drain.control, a.drain.workerCancellations, a.choice) := by
  dsimp only [NativeState.captureFleet]
  simp [NativeState.captureWorkerEnd, configured, NativeState.afterFleet, NativeDuties.State.captureFleet,
    NativeChoice.observesFleet] <;> exact ⟨rfl, rfl⟩

private theorem captureSendService (a : NativeState) (before after : TimedFleet.State) (id : Nat)
    (configured : a.limits = some {}) :
    let b := a.captureFleet before (.send id) after
    (b.workers, b.duties, b.finalization, b.drain.control, b.drain.workerCancellations, b.choice) =
      (a.workers, a.duties, a.finalization, a.drain.control, a.drain.workerCancellations, a.choice) := by
  dsimp only [NativeState.captureFleet]
  simp [NativeState.captureWorkerEnd, configured, NativeState.afterFleet, NativeDuties.State.captureFleet,
    NativeChoice.observesFleet] <;> exact ⟨rfl, rfl⟩

private theorem captureTimeoutService (s : RuleRunner.State) (id : Nat) (ticket : StartClock)
    (configured : s.native.limits = some {}) (pending : s.fleet.starts id = some ticket)
    (role : ticket.role = .architect) :
    serviceNativeView (ReleaseRetry.timedOut s id ticket) = serviceNativeView s := by
  let t := ReleaseRetry.timedOut s id ticket
  have duties : t.native.duties = s.native.duties := by
    change (if s.native.limits.isSome then s.native.duties.captureFleet s.fleet t.fleet (.timeout id)
      else s.native.duties) = _
    rw [configured]
    change s.native.duties.captureFailedWorker s.fleet t.fleet .timeout id = _
    simp [NativeDuties.State.captureFailedWorker, NativeDuties.failedWorker, pending, role]
  have drain : t.native.drain = s.native.drain := ReleaseRetry.expiredDrainUnchanged s id ticket
  have workers : t.native.workers = s.native.workers := s.native.captureWorkerEndQuiet s.fleet t.fleet (.timeout id)
  have choice : t.native.choice = s.native.choice := by
    change (if s.native.limits.isSome && NativeChoice.observesFleet (.timeout id) then
      s.native.choice.capture s.fleet t.fleet else s.native.choice) = _
    rw [configured]
    rfl
  change serviceNativeView t = serviceNativeView s
  unfold serviceNativeView
  rw [duties, drain, workers, choice]
  rfl

private def KeepsServiceViews (s t : RuleRunner.State) : Prop :=
  serviceTransportView t = serviceTransportView s ∧ serviceWorldView t = serviceWorldView s ∧
    serviceParentView t = serviceParentView s ∧ serviceNativeView t = serviceNativeView s

private theorem clockKeepsServiceViews (s : RuleRunner.State) (n : Nat) : KeepsServiceViews s (atClock s n) :=
  ⟨rfl, rfl, rfl, rfl⟩

private theorem KeepsServiceViews.trans {s t u : RuleRunner.State} (first : KeepsServiceViews s t)
    (second : KeepsServiceViews t u) : KeepsServiceViews s u :=
  ⟨second.1.trans first.1, second.2.1.trans first.2.1,
    second.2.2.1.trans first.2.2.1, second.2.2.2.trans first.2.2.2⟩

private theorem transportKeepsView {s t : RuleRunner.State}
    (unattached : t.modeIssue = s.modeIssue) (ungapped : t.gap = s.gap)
    (request : t.request = s.request) (buffer : t.native.pendingInput = s.native.pendingInput)
    (queue : t.native.pendingRelease = s.native.pendingRelease) (actor : t.fleet.releaseActor = s.fleet.releaseActor)
    (saved : t.native.savedReady = s.native.savedReady) (release : (fleet t).release = (fleet s).release) :
    serviceTransportView t = serviceTransportView s := by
  unfold serviceTransportView
  rw [unattached, ungapped, request, buffer, queue, actor, saved, release]

private theorem allocationKeepsViews (s : RuleRunner.State) (id : Nat)
    (configured : s.native.limits = some {}) (idle : s.native.pendingRelease = none) :
    KeepsServiceViews s (allocated s id) := by
  let t := allocated s id
  have queue : t.native.pendingRelease = s.native.pendingRelease :=
    (captureKeepsIdle idle (.start key id) t.fleet).trans idle.symm
  have native : serviceNativeView t = serviceNativeView s :=
    captureStartService s.native s.fleet t.fleet id configured
  exact ⟨transportKeepsView rfl rfl rfl rfl queue rfl rfl rfl, rfl, rfl, native⟩

private theorem sendKeepsViews (s : RuleRunner.State) (id : Nat)
    (configured : s.native.limits = some {}) (idle : s.native.pendingRelease = none) :
    KeepsServiceViews s (ReleaseRetry.transmitted s key id) := by
  let t := ReleaseRetry.transmitted s key id
  have queue : t.native.pendingRelease = s.native.pendingRelease :=
    (captureKeepsIdle idle (.send id) t.fleet).trans idle.symm
  have native : serviceNativeView t = serviceNativeView s :=
    captureSendService s.native s.fleet t.fleet id configured
  exact ⟨transportKeepsView rfl rfl rfl rfl queue rfl rfl rfl, rfl, rfl, native⟩

private theorem timeoutKeepsViews (s : RuleRunner.State) (id : Nat) (ticket : StartClock)
    (configured : s.native.limits = some {}) (idle : s.native.pendingRelease = none)
    (pending : s.fleet.starts id = some ticket) (role : ticket.role = .architect) :
    KeepsServiceViews s (ReleaseRetry.timedOut s id ticket) := by
  let t := ReleaseRetry.timedOut s id ticket
  have queue : t.native.pendingRelease = s.native.pendingRelease :=
    (captureKeepsIdle idle (.timeout id) t.fleet).trans idle.symm
  have native : serviceNativeView t = serviceNativeView s :=
    captureTimeoutService s id ticket configured pending role
  exact ⟨transportKeepsView rfl rfl rfl rfl queue rfl rfl rfl, rfl, rfl, native⟩

private theorem phaseServiceViews {s : RuleRunner.State} {id : Nat} (f : Frame s id) (phase : Nat)
    (inRound : phase < 5) : KeepsServiceViews s (phaseState s id phase) := by
  have startViews := allocationKeepsViews s id f.cut.configured f.idleOperator
  have allocatedIdle : (allocated s id).native.pendingRelease = none :=
    captureKeepsIdle f.idleOperator (.start key id) _
  have sendViews : KeepsServiceViews s (sent s id) :=
    startViews.trans (sendKeepsViews (allocated s id) id f.cut.configured allocatedIdle)
  have clockViews : KeepsServiceViews s (ticked s id) :=
    sendViews.trans (clockKeepsServiceViews (sent s id) (s.fleet.now + 1))
  have ticket : (ticked s id).fleet.starts id = some (ReleaseRetry.startTicket s key) :=
    (ReleaseRetry.transmittedPending (key := key) f.cut.unanswered).1.1
  have expiredViews : KeepsServiceViews s (expired s id) :=
    clockViews.trans (timeoutKeepsViews (ticked s id) id _ f.cut.configured (sentIdle f) ticket rfl)
  rcases phase with _ | _ | _ | _ | _ | phase
  · exact ⟨rfl, rfl, rfl, rfl⟩
  · exact startViews
  · exact sendViews
  · exact clockViews
  · exact expiredViews
  · omega

theorem runServiceViews {s : RuleRunner.State} {first : Nat} (init : Frame s first) (mail : SenderState) (n : Nat) :
    let t := (run init mail).state n
    serviceTransportView t = serviceTransportView s ∧ serviceWorldView t = serviceWorldView s ∧
      serviceParentView t = serviceParentView s ∧ serviceNativeView t = serviceNativeView s := by
  have after (q : Nat) : KeepsServiceViews s (rounds s first q) := by
    induction q with
    | zero => exact ⟨rfl, rfl, rfl, rfl⟩
    | succ q old =>
      have expired : KeepsServiceViews (rounds s first q) (expired (rounds s first q) (first + q)) :=
        phaseServiceViews (roundFrame init q) 4 (by decide)
      exact old.trans (expired.trans (clockKeepsServiceViews _ _))
  exact (after (n / 5)).trans (phaseServiceViews (roundFrame init (n / 5)) (n % 5) (Nat.mod_lt _ (by decide)))

#print axioms serviceTransportView
#print axioms serviceWorldView
#print axioms serviceParentView
#print axioms serviceNativeView
#print axioms runServiceViews

#print axioms runKeepsAdmissionFrame

#print axioms runNeverRunning

#print axioms runEventuallyNoPending

#print axioms runEvents

#print axioms run
#print axioms runClock
#print axioms runServesStart

#print axioms Frame
#print axioms cycle
#print axioms advances
#print axioms rounds
#print axioms roundFrame

end Engine.V7.Contracts.Proofs.R12a2.RetryLoop
