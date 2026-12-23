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
    have eq : (⟨key, .architect, .pending⟩ : Attempt) = ⟨subject, .worker, .running⟩ :=
      Option.some.inj (by simpa [put] using hit)
    cases congrArg Attempt.role eq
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
