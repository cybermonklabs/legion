import Engine.NativeDrainControls
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.Effects
import Engine.Proofs.R12a2.GrantMailbox
import Engine.Proofs.R12a2.ReleaseRetry
import Engine.Proofs.R12a2.RetryLoop
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.FairContinuation.Script
import Engine.Proofs.R12b.Quiet

namespace Engine.V7.Contracts.Proofs.R12a2.ArchitectExhaustion

open Engine.V6 TimedFleet RuleRunner
open Engine.V7.Proofs.R12b (atClock settledClockStep)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def firstTicket : StartClock := ⟨key, .architect, 1⟩
private def mutant : Rules := { fleet := .skipsArchitectRecovery }
private def sent (merge : OpaqueMerge.State) : RuleRunner.State := grantLaunchState merge 6
private def due (merge : OpaqueMerge.State) : RuleRunner.State := atClock (sent merge) 1
private def failed (merge : OpaqueMerge.State) : RuleRunner.State := ReleaseRetry.timedOut (due merge) 3 firstTicket
private def retryDue (merge : OpaqueMerge.State) : RuleRunner.State := atClock (failed merge) 2

private theorem noWorkerAtSend (merge : OpaqueMerge.State) (id : SessionId) (k : EscalationKey) :
    (world (sent merge)).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ := by
  intro worker
  by_cases exactId : id = 3
  · subst id
    cases congrArg Attempt.role (Option.some.inj worker)
  · change put (fun _ : SessionId => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩) id =
      some ⟨k, .worker, .running⟩ at worker
    simp [put, exactId] at worker

private theorem noWorkerAfterFailure (merge : OpaqueMerge.State) (id : SessionId) (k : EscalationKey) :
    (world (failed merge)).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ := by
  intro worker
  rw [failed, ReleaseRetry.expiredAttemptFrame] at worker
  by_cases exactId : id = 3
  · subst id
    cases congrArg Attempt.role (Option.some.inj worker)
  · rw [put, ite_eq_right exactId] at worker
    exact noWorkerAtSend merge id k worker

private theorem expiredMove (merge : OpaqueMerge.State) (rules : Rules)
    (normal : rules.allowsNormal (due merge).native) (mode : rules.mode = .original)
    (parent : rules.parent = .original) :
    RuleRunner.Step rules (due merge) .daemon (.fleet (.timeout 3)) (failed merge) := by
  let s := due merge
  let t := (failed merge).fleet
  have timeout : TimedFleet.Step s.fleet .daemon (.timeout 3) t :=
    .timeout _ _ firstTicket ⟨rfl, rfl, rfl⟩ (Nat.le_refl _)
  refine .fleet _ (.native timeout) (by intro _ impossible; cases impossible) rfl trivial (.inl parent) ?_ ?_
  · simp only [Rules.permitsNativeFleet]
    exact ⟨normal, rfl, State.noProtectedReady rfl⟩
  · have configured : s.native.limits = some {} := rfl
    rw [Rules.permitsDrainFleet, configured, mode]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private theorem fromSentToRetry (merge : OpaqueMerge.State) (rules : Rules)
    (mode : rules.mode = .original) (parent : rules.parent = .original) :
    RuleRunner.Path rules (sent merge) (retryDue merge) := by
  have tick : RuleRunner.Step rules (sent merge) .daemon (.fleet .tick) (due merge) :=
    settledClockStep (sent merge) 0 rfl rfl rfl rfl (noWorkerAtSend merge)
  have backoff : RuleRunner.Step rules (failed merge) .daemon (.fleet .tick) (retryDue merge) :=
    settledClockStep (failed merge) 1 rfl rfl rfl rfl (noWorkerAfterFailure merge)
  exact .next (.next (.next .initial tick) (expiredMove merge rules trivial mode parent)) backoff

private theorem cut (merge : OpaqueMerge.State) : ReleaseRetry.RetryCut (retryDue merge) key 4 row := by
  refine {
    configured := rfl
    quiet := rfl
    ungapped := rfl
    unattached := rfl
    queuePermit := trivial
    openRelease := ⟨0, rfl⟩
    slot := ⟨⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩
    listedSlot := List.mem_cons_self ..
    issue := rfl
    current := rfl
    active := .inl rfl
    unborn := rfl
    noPriorTicket := rfl
    unanswered := rfl
    decider := ⟨row, rfl, rfl, rfl, rfl, rfl⟩
    idFresh := by intro _ _ _ impossible; cases impossible
    noPriorEffect := rfl
    modeGuard := Rules.permitsEpochZero _ _ _ rfl
    openMode := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    notWorking := ?_
    notWaiting := by rintro ⟨_, _, absent, _⟩; cases absent
    due := Nat.le_refl _ }
  rintro ⟨id, a, found, _, _, live⟩
  change put (put (fun _ : SessionId => none) 3 (some ⟨key, .architect, .pending⟩))
    3 (some ⟨key, .architect, .ended⟩) id = some a at found
  by_cases old : id = 3
  · subst id
    have phase : AttemptPhase.ended = a.phase := congrArg Attempt.phase (Option.some.inj found)
    rcases live with running | pending
    · cases phase.trans running
    · cases phase.trans pending
  · simp [put, old] at found

private def missed (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := s.native.captureFleet s.fleet (.start key 4) s.fleet }

private theorem skipAt {s : RuleRunner.State} (c : ReleaseRetry.RetryCut s key 4 row) :
    RuleRunner.Step mutant s .daemon (.fleet (.start key 4)) (missed s) := by
  have actual : ∃ t, TimedFleet.Step s.fleet .daemon (.start key 4) t :=
    ⟨_, .start s.fleet key 4 _ (.engine _ _ _ _
      (.retryArchitect _ key 4 row s.fleet.now c.issue c.current c.active c.listedSlot c.unborn c.notWaiting c.due)
      trivial ⟨c.openRelease, c.slot⟩) c.due c.notWorking c.noPriorTicket c.unanswered⟩
  obtain ⟨t, allocate⟩ := actual
  refine .fleet _ (.skipsArchitectRecovery _ t key 4 rfl allocate)
    (by intro i impossible; rw [c.unattached] at impossible; cases impossible) c.ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, c.configured]
    exact ⟨by simp [Rules.allowsNormal, c.quiet], trivial, c.modeGuard, .inl c.decider, c.idFresh⟩
  · rw [Rules.permitsDrainFleet, c.configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, j⟩ e queued
      cases kind <;> try cases queued
      expose_names
      change (if decide (4 = j ∧ key.issue = i ∧ s.fleet.starts j = none) &&
          (s.fleet.starts j).any (fun timer => decide (timer.key = key)) then
        ((world s).dispatch.issues i).map (fun x => ⟨j, .start, NativeDrain.issueMode x, x.modeEpoch⟩)
        else none) = some e at queued
      cases current : s.fleet.starts j <;> simp [current] at queued
    · rintro _ ⟨kind, _⟩ wrote
      cases kind <;> cases wrote

private theorem skipDueRetry (merge : OpaqueMerge.State) :
    RuleRunner.Step mutant (retryDue merge) .daemon (.fleet (.start key 4)) (missed (retryDue merge)) :=
  skipAt (cut merge)

/-- Both policies record the actual failure of attempt 3. At the same due
sample the original retries attempt 4 and sends it; the fault takes the
start label without creating that attempt. -/
theorem configuredExhaustionFork (merge : OpaqueMerge.State) :
    let s := retryDue merge
    let a := ReleaseRetry.allocated s key 4
    RuleRunner.Path Original (sent merge) s ∧ RuleRunner.Path mutant (sent merge) s ∧
    (fleet s).engine.failures 3 = some .firstTurnTimedOut ∧
    (world s).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ ∧
    ArchitectOwed s key ∧
    RuleRunner.Step Original s .daemon (.fleet (.start key 4)) a ∧
    RuleRunner.Step Original a .daemon (.fleet (.send 4)) (ReleaseRetry.transmitted a key 4) ∧
    RuleRunner.Step mutant s .daemon (.fleet (.start key 4)) (missed s) ∧
    (world (missed s)).daemon.attempts 4 = none := by
  have c := cut merge
  have owed : ArchitectOwed (retryDue merge) key :=
    ⟨⟨row, ⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, c.issue, c.current.symm,
      c.active, c.notWaiting, .inr ⟨⟨0, 2⟩, rfl⟩⟩, c.notWorking, c.decider⟩
  obtain ⟨retry, send⟩ := ReleaseRetry.retryThenSend c rfl rfl rfl rfl rfl rfl rfl
  exact ⟨fromSentToRetry merge Original rfl rfl, fromSentToRetry merge mutant rfl rfl, rfl, rfl, owed,
    retry, send, skipDueRetry merge, rfl⟩

#print axioms configuredExhaustionFork

theorem configuredExhaustionTrigger {rules : Rules} (merge : OpaqueMerge.State) (r : Runner rules)
    (b : Boundary) (n : Nat) (atCut : r.state n = retryDue merge) :
    OfferedStart r b n key ∧ (fleet (r.state n)).engine.failures 3 ≠ none ∧
      (world (r.state n)).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ := by
  have c := cut merge
  have owed := (configuredExhaustionFork merge).2.2.2.2.1
  unfold OfferedStart
  rw [atCut]
  refine ⟨⟨owed, c.openRelease, c.due, row, c.issue, rfl, ?_⟩,
    (by intro impossible; cases impossible), rfl⟩
  intro id a found _ notEnded _
  change put (put (fun _ : SessionId => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
    3 (some ⟨key, .architect, .ended⟩) id = some a at found
  by_cases old : id = 3
  · subst id
    have phase : AttemptPhase.ended = a.phase := congrArg Attempt.phase (Option.some.inj found)
    exact (notEnded phase.symm).elim
  · simp [put, old] at found

#print axioms configuredExhaustionTrigger

private theorem missedFrame {s : RuleRunner.State} (c : ReleaseRetry.RetryCut s key 4 row)
    (operatorIdle : s.native.pendingRelease = none)
    (noReleaseDebt : ∀ gap, ¬ s.native.releaseDebt.architect gap key) : missed s = s := by
  have noQueue (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureQueue s.native.drain s.fleet s.fleet (.start key 4) i a = none := by
    obtain ⟨kind, j⟩ := a
    cases kind <;> try rfl
    change (if decide (4 = j ∧ key.issue = i ∧ s.fleet.starts j = none) &&
        (s.fleet.starts j).any (fun timer => decide (timer.key = key)) then
      ((world s).dispatch.issues i).map
        (fun x => (⟨j, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = none
    cases s.fleet.starts j <;> simp
  have noCommit (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureCommit s.fleet s.fleet (.start key 4) i a = false := by
    obtain ⟨kind, _⟩ := a
    cases kind <;> rfl
  have drain : s.native.drain.afterFleet s.fleet (.start key 4) s.fleet = s.native.drain := by
    simp [NativeDrain.State.afterFleet, noQueue, noCommit]
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext j
    unfold NativeTiming.meters
    cases row : (world s).daemon.attempts j with
    | none => rfl
    | some a => cases a with
      | mk subject role phase => cases role <;> cases phase <;> simp [Nat.sub_self]
  have native : s.native.captureFleet s.fleet (.start key 4) s.fleet = s.native := by
    have configured := c.configured
    have writes : s.native.duties.captureFleet s.fleet s.fleet (.start key 4) = s.native.duties := rfl
    generalize s.native = ledger at configured meter operatorIdle drain writes noReleaseDebt ⊢
    cases ledger
    simp only at configured meter operatorIdle drain writes noReleaseDebt
    simp [NativeState.captureFleet, NativeState.afterFleet, configured, operatorIdle, meter, drain, writes,
      NativeChoice.observesFleet] <;> refine ⟨rfl, ?_⟩
    expose_names
    have issued :
        (fun j => releaseDebt.issued j ∨ j = 4 ∧ ∃ gap, s.fleet.fleet.release = .ready gap ∧
          releaseDebt.architect gap key) = releaseDebt.issued := by
      funext j
      apply propext
      constructor
      · rintro (served | ⟨_, gap, _, debt⟩)
        · exact served
        · exact (noReleaseDebt gap debt).elim
      · exact Or.inl
    constructor
    · rfl
    · change { releaseDebt with issued := _ } = releaseDebt
      rw [issued]
  unfold missed
  rw [native]

private theorem retryOpenAt (merge : OpaqueMerge.State) (n : Nat) :
    ReleaseRetry.RetryCut (atClock (retryDue merge) (2 + n)) key 4 row := by
  have start := cut merge
  exact { start with due := by change 2 ≤ 2 + n; omega }

private theorem repeatedExhaustionStutter (merge : OpaqueMerge.State) (n : Nat) :
    let s := atClock (retryDue merge) (2 + n)
    RuleRunner.Step mutant s .daemon (.fleet (.start key 4)) s := by
  have ready := retryOpenAt merge n
  have stutter := skipAt ready
  rw [missedFrame ready rfl (fun _ impossible => impossible)] at stutter
  exact stutter

private theorem repeatedExhaustionTick (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step mutant (atClock (retryDue merge) (2 + n)) .daemon (.fleet .tick)
      (atClock (retryDue merge) (2 + (n + 1))) :=
  settledClockStep (retryDue merge) (2 + n) rfl rfl rfl rfl (noWorkerAfterFailure merge)

private def exhaustionTail (merge : OpaqueMerge.State) : Runner mutant where
  state n := atClock (retryDue merge) (2 + n / 2)
  event n := if n % 2 = 0 then .fleet (.start key 4) else .fleet .tick
  owner _ := .daemon
  sender _ := GrantMailbox.received 3 (.committed ⟨0, 2⟩)
  senderEvent _ := none
  valid n := by
    have noChange : n % 2 = 0 → (n + 1) / 2 = n / 2 := by omega
    have advances : n % 2 ≠ 0 → (n + 1) / 2 = n / 2 + 1 := by omega
    by_cases even : n % 2 = 0
    · simp only [even, ite_true, noChange even, Nat.not_lt_zero, ite_false]
      exact CloseMail.normalLocalStep (repeatedExhaustionStutter merge (n / 2)) trivial
    · simp only [even, ite_false, advances even, Nat.not_lt_zero]
      exact CloseMail.normalLocalStep (repeatedExhaustionTick merge (n / 2)) trivial

theorem exhaustedMutantActuallyServesStart (merge : OpaqueMerge.State) :
    Services (exhaustionTail merge) .daemon (fun event => ∃ id, timedEvent event = some (.start key id)) := by
  intro n _
  refine ⟨2 * n, by omega, rfl, 4, ?_⟩
  have even : (2 * n) % 2 = 0 := by omega
  change timedEvent (if (2 * n) % 2 = 0 then .fleet (.start key 4) else .fleet .tick) = _
  rw [ite_eq_left even]
  rfl

#print axioms exhaustionTail
#print axioms exhaustedMutantActuallyServesStart

theorem exhaustedMutantClockRuns (merge : OpaqueMerge.State) : ClockRuns (exhaustionTail merge) := by
  intro n deadline
  let k := max n deadline
  have after : n ≤ k := Nat.le_max_left ..
  have enough : deadline ≤ k := Nat.le_max_right ..
  refine ⟨2 * k, by omega, ?_⟩
  change deadline ≤ 2 + (2 * k) / 2
  omega

theorem exhaustedMutantKeepsOwedStart (merge : OpaqueMerge.State) (b : Boundary) :
    MissedOwedStart (exhaustionTail merge) b 0 key := by
  let r := exhaustionTail merge
  have exactTrigger := configuredExhaustionTrigger merge r b 0 rfl
  have known (m : Nat) : (world (r.state m)).dispatch.issues key.issue = some row := rfl
  refine ⟨exactTrigger.1, ?_⟩
  intro m _
  refine ⟨⟨0, rfl⟩, ?_, ?_, ?_, ?_⟩
  · rintro ⟨x, found, replaced⟩
    have same : row = x := Option.some.inj ((known m).symm.trans found)
    subst x
    rcases replaced with closed | ⟨stop, stopped, _⟩ | wrongEpoch
    · cases closed
    · cases stopped
    · exact wrongEpoch rfl
  · rintro ⟨ask, _, found⟩
    have missing : (world (r.state m)).dispatch.personAsks ask = none := rfl
    rw [missing] at found
    cases found.1
  · intro x y first later
    have sameX := Option.some.inj ((known 0).symm.trans first)
    have sameY := Option.some.inj ((known m).symm.trans later)
    subst x
    subst y
    rfl
  · rintro ⟨id, ticket, _, _, written, _⟩
    have before := written.1
    have after := written.2.1
    change (retryDue merge).fleet.starts id = none at before
    change (retryDue merge).fleet.starts id = some ticket at after
    rw [before] at after
    cases after

private theorem exhaustionAvailability (merge : OpaqueMerge.State) (b : Boundary) :
    JointLaunchAvailability (exhaustionTail merge) b (.architect key) := by
  intro first recurrent k later
  obtain ⟨m, after, enabled⟩ := recurrent k later
  exact ⟨m, after, enabled, (by intro _ attached; cases attached),
    (by intro crashed; cases crashed)⟩

theorem exhaustedMutantRefutesSessionRecovery (merge : OpaqueMerge.State) (b : Boundary) :
    ¬ SessionRecovery (exhaustionTail merge) b :=
  missedStartBreaksSessionRecovery (exhaustedMutantKeepsOwedStart merge b) (exhaustionAvailability merge b)
    (fun _ _ => (cut merge).notWaiting)

private theorem exhaustionGoodSeed (merge : OpaqueMerge.State) : RetryLoop.Frame (retryDue merge) 4 := by
  refine ⟨cut merge, rfl, Nat.le_refl _, rfl, (fun _ => rfl), rfl, (fun _ _ => rfl), ?_, ?_⟩
  · intro id a found
    change put (put (fun _ : SessionId => none) 3 (some ⟨key, .architect, .pending⟩))
      3 (some ⟨key, .architect, .ended⟩) id = some a at found
    by_cases first : id = 3
    · subst id
      have state : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj found
      subst a
      exact ⟨by decide, rfl⟩
    · simp [put, first] at found
  · intro id later
    have other : id ≠ 3 := by omega
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
    · change put (fun _ : SessionId => none) 3 (some firstTicket) id = _
      simp [put, other]
    · change put (fun _ : SessionId => none) 3 (some (.timedOut 1 : StartResult)) id = _
      simp [put, other]
    · exact (ReleaseRetry.transmissionLeavesOtherDrain (s := grantLaunchState merge 4)
        (key := key) (id := 3) (j := id) other 0 .start).1.trans rfl
    · exact (ReleaseRetry.transmissionLeavesOtherDrain (s := grantLaunchState merge 4)
        (key := key) (id := 3) (j := id) other 0 .executionGrant).1.trans rfl
    · exact (ReleaseRetry.transmissionLeavesOtherDrain (s := grantLaunchState merge 4)
        (key := key) (id := 3) (j := id) other 0 .start).2.1.trans rfl
    · exact (ReleaseRetry.transmissionLeavesOtherDrain (s := grantLaunchState merge 4)
        (key := key) (id := 3) (j := id) other 0 .start).2.2.trans rfl

private def exhaustionPolicy (bad : Bool) : Rules := if bad then mutant else Original
private abbrev launchMail := GrantMailbox.received 3 (.committed ⟨0, 2⟩)

private theorem transportLaunch {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t) :
    RuleRunner.Step mutant s p (.fleet e) t := by
  have permits (next : TimedFleet.State) :
      Original.permitsNativeFleet s e next → mutant.permitsNativeFleet s e next := by
    intro native
    cases cfg : s.native.limits with
    | none => simp [Rules.permitsNativeFleet, cfg, mutant]
    | some limits =>
      simp only [Rules.permitsNativeFleet, cfg] at native ⊢
      refine ⟨?_, ?_⟩
      · cases pending : s.native.pendingInput with
        | none => trivial
        | some incoming =>
          have guard := native.1
          cases incoming <;> simp [Rules.allowsNormal, pending] at guard
      · cases e <;> try exact native.2
        case base action =>
          cases action <;> try exact native.2
          case engine action =>
            cases action <;> try exact native.2
            case engine event => cases event <;> exact native.2
          case admission action => cases action <;> exact native.2
          case work action => cases action <;> exact native.2
  cases move with
  | fleet move mode gap permitted parent native drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap permitted parent (permits _ native) drain
  | admission move mode gap permitted parent native drain =>
    exact .admission _ move mode gap permitted parent (permits _ native) drain
  | parent move mode gap permitted native drain =>
    exact .parent _ move mode gap permitted (permits _ native) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem transportVerdict {s t : RuleRunner.State} {v : EligibilityVerdict}
    (move : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step mutant s .dispatch (.eligibility v) t := by
  cases move
  exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private def exhaustionTape (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 6 then grantLaunchState merge n else
  match n with
  | 6 | 7 | 8 | 9 => sent merge
  | 10 => due merge
  | 11 => failed merge
  | _ => retryDue merge

private def exhaustionTapeSender (n : Nat) : SenderState :=
  if n ≤ 6 then {} else
  match n with
  | 7 => GrantMailbox.offered 3
  | 8 => GrantMailbox.arrived 3
  | _ => launchMail

private def exhaustionTapeWire : Nat → Option SenderAction
  | 6 => some (.offer (.grant 3))
  | 7 => some (.arrive (.grant 3))
  | 8 => some (.receive (.grant 3))
  | _ => none

private def exhaustionTapeEvent (n : Nat) : RuleRunner.Event :=
  if n < 6 then grantLaunchEvent n else
  match n with
  | 6 => .sender (.offer (.grant 3))
  | 7 => .sender (.arrive (.grant 3))
  | 8 => .sender (.receive (.grant 3))
  | 10 => .fleet (.timeout 3)
  | _ => .fleet .tick

private def exhaustionTapeOwner (n : Nat) : Part :=
  if n < 6 then grantLaunchOwner n else if n = 6 then .dispatch else .daemon

private theorem exhaustionFromBoot (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 12) :
    ComposedStep (exhaustionPolicy bad) (exhaustionTape merge n) (exhaustionTapeSender n)
      (exhaustionTapeOwner n) (exhaustionTapeEvent n) (exhaustionTapeWire n)
      (exhaustionTape merge (n + 1)) (exhaustionTapeSender (n + 1)) := by
  have mail : (exhaustionPolicy bad).allowsNormal (sent merge).native := by cases bad <;> trivial
  have exchange := GrantMailbox.settle (rules := exhaustionPolicy bad) (s := sent merge) (id := 3)
    (reply := .committed ⟨0, 2⟩) (by intro impossible; cases impossible) rfl rfl
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  case zero =>
    cases bad
    · exact CloseMail.normalLocalStep (grantLaunchStep merge 0 (by decide)) trivial
    · exact CloseMail.normalLocalStep (transportLaunch (grantLaunchStep merge 0 (by decide))) trivial
  next =>
    cases bad
    · exact CloseMail.normalLocalStep (grantLaunchStep merge 1 (by decide)) trivial
    · exact CloseMail.normalLocalStep (transportVerdict (grantLaunchStep merge 1 (by decide))) trivial
  next =>
    cases bad
    · exact CloseMail.normalLocalStep (grantLaunchStep merge 2 (by decide)) trivial
    · exact CloseMail.normalLocalStep (transportLaunch (grantLaunchStep merge 2 (by decide))) trivial
  next =>
    cases bad
    · exact CloseMail.normalLocalStep (grantLaunchStep merge 3 (by decide)) trivial
    · exact CloseMail.normalLocalStep (transportLaunch (grantLaunchStep merge 3 (by decide))) trivial
  next =>
    cases bad
    · exact CloseMail.normalLocalStep (grantLaunchStep merge 4 (by decide)) trivial
    · exact CloseMail.normalLocalStep (transportLaunch (grantLaunchStep merge 4 (by decide))) trivial
  next =>
    cases bad
    · exact CloseMail.normalLocalStep (grantLaunchStep merge 5 (by decide)) trivial
    · exact CloseMail.normalLocalStep (transportLaunch (grantLaunchStep merge 5 (by decide))) trivial
  next => exact exchange.1
  next => exact exchange.2.1
  next => exact exchange.2.2
  next =>
    exact CloseMail.normalLocalStep
      (settledClockStep (sent merge) 0 rfl rfl rfl rfl (noWorkerAtSend merge)) mail
  next =>
    have mode : (exhaustionPolicy bad).mode = .original := by cases bad <;> rfl
    have parent : (exhaustionPolicy bad).parent = .original := by cases bad <;> rfl
    exact CloseMail.normalLocalStep (expiredMove merge _ mail mode parent) mail
  next =>
    exact CloseMail.normalLocalStep
      (settledClockStep (failed merge) 1 rfl rfl rfl rfl (noWorkerAfterFailure merge)) mail
  next => omega

private def exhaustionPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (exhaustionPolicy bad) 12 where
  state := exhaustionTape merge
  sender := exhaustionTapeSender
  owner := exhaustionTapeOwner
  event := exhaustionTapeEvent
  senderEvent := exhaustionTapeWire
  valid := exhaustionFromBoot merge bad

private def exhaustionArmTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (exhaustionPolicy bad) := by
  cases bad
  · exact RetryLoop.run (exhaustionGoodSeed merge) launchMail
  · exact exhaustionTail merge

private theorem exhaustionSplice (merge : OpaqueMerge.State) (bad : Bool) :
    (exhaustionArmTail merge bad).originalUntil = 0 ∧
    (exhaustionArmTail merge bad).state 0 = (exhaustionPrefix merge bad).state 12 ∧
    (exhaustionArmTail merge bad).sender 0 = (exhaustionPrefix merge bad).sender 12 := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

def exhaustionArm (merge : OpaqueMerge.State) (bad : Bool) : Runner (exhaustionPolicy bad) :=
  let splice := exhaustionSplice merge bad
  (exhaustionPrefix merge bad).join (exhaustionArmTail merge bad) splice.1 splice.2.1 splice.2.2

#print axioms exhaustionArm

#print axioms exhaustedMutantClockRuns
#print axioms exhaustedMutantKeepsOwedStart
#print axioms exhaustedMutantRefutesSessionRecovery

end Engine.V7.Contracts.Proofs.R12a2.ArchitectExhaustion
