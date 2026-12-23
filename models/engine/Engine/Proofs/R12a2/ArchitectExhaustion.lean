import Engine.NativeDrainControls
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.Effects
import Engine.Proofs.R12a2.GrantMailbox
import Engine.Proofs.R12a2.ReleaseRetry
import Engine.Proofs.R12a2.RetryLoop
import Engine.Proofs.R12a2.SettledTail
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
    exact NativeDrain.afterFleetUnchanged (fun i a => ⟨noQueue i a, noCommit i a⟩)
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

private theorem exhaustionSeedDrain (merge : OpaqueMerge.State) :
    (retryDue merge).native.drain = (RetryLoop.sent (grantLaunchState merge 4) 3).native.drain :=
  ReleaseRetry.expiredDrainUnchanged (due merge) 3 firstTicket

private theorem exhaustionSeedAddress (merge : OpaqueMerge.State) (id : Nat) (other : id ≠ 3)
    (kind : OpaqueModeDrain.Kind) :
    let before := (grantLaunchState merge 4).native.drain.rows 0
    let after := (retryDue merge).native.drain.rows 0
    after.effects (kind, id) = before.effects (kind, id) ∧
      after.receipts (kind, id) = before.receipts (kind, id) ∧
      after.dispositions (kind, id) = before.dispositions (kind, id) := by
  dsimp only
  rw [exhaustionSeedDrain merge]
  exact ReleaseRetry.transmissionLeavesOtherDrain (key := key) other 0 kind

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
    have other : id ≠ 3 := by
      intro eq
      subst id
      exact Nat.not_succ_le_self 3 later
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
    · change put (fun _ : SessionId => none) 3 (some firstTicket) id = _
      simp [put, other]
    · change put (fun _ : SessionId => none) 3 (some (.timedOut 1 : StartResult)) id = _
      simp [put, other]
    · exact (exhaustionSeedAddress merge id other .start).1.trans rfl
    · exact (exhaustionSeedAddress merge id other .executionGrant).1.trans rfl
    · exact (exhaustionSeedAddress merge id other .start).2.1.trans rfl
    · exact (exhaustionSeedAddress merge id other .start).2.2.trans rfl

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
        | none => simp [Rules.allowsNormal, pending]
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
        case worker =>
          obtain ⟨start, epoch, writer, grant⟩ := native.2
          exact ⟨start, epoch, writer, .inl (grant.resolve_right (by intro h; cases h))⟩
        case send =>
          obtain ⟨start, send⟩ := native.2
          refine ⟨start, fun a seen => ?_⟩
          obtain ⟨current, epoch⟩ := send a seen
          exact ⟨.inl (current.resolve_right (by rintro ⟨h, _⟩; cases h)), epoch⟩
        case beginRelease => simpa [Rules.permitsReleaseBegin, mutant] using native.2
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

private theorem exhaustionAdvance (merge : OpaqueMerge.State) (bad : Bool) :
    ComposedStep (exhaustionPolicy bad) (failed merge) launchMail .daemon (.fleet .tick) none
      (retryDue merge) launchMail := by
  have edge : RuleRunner.Step (exhaustionPolicy bad) (failed merge) .daemon (.fleet .tick) (retryDue merge) :=
    settledClockStep (failed merge) 1 rfl rfl rfl rfl (noWorkerAfterFailure merge)
  have quiet : (exhaustionPolicy bad).allowsNormal (failed merge).native := by cases bad <;> trivial
  exact CloseMail.normalLocalStep edge quiet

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
  next => exact exhaustionAdvance merge bad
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

private theorem exhaustionBefore (merge : OpaqueMerge.State) (bad : Bool) :
    (∀ n ≤ 12, (exhaustionArm merge bad).state n = exhaustionTape merge n ∧
      (exhaustionArm merge bad).sender n = exhaustionTapeSender n) ∧
    (∀ n < 12, (exhaustionArm merge bad).owner n = exhaustionTapeOwner n ∧
      (exhaustionArm merge bad).event n = exhaustionTapeEvent n ∧
      (exhaustionArm merge bad).senderEvent n = exhaustionTapeWire n) :=
  let splice := exhaustionSplice merge bad
  (exhaustionPrefix merge bad).joinBefore (exhaustionArmTail merge bad) splice.1 splice.2.1 splice.2.2

private def ExhaustionTailEvent (e : RuleRunner.Event) : Prop :=
  e = .fleet .tick ∨ (∃ id, e = .fleet (.start key id)) ∨
    (∃ id, e = .fleet (.send id)) ∨ (∃ id, e = .fleet (.timeout id))

private theorem exhaustionAfter (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (later : 12 ≤ n) :
    let r := exhaustionArm merge bad
    r.owner n = .daemon ∧ r.senderEvent n = none ∧
    ExhaustionTailEvent (r.event n) := by
  let p := exhaustionPrefix merge bad
  let tail := exhaustionArmTail merge bad
  let z := exhaustionSplice merge bad
  let j := n - 12
  have sample : n = 12 + j := by dsimp [j]; omega
  change (p.join tail z.1 z.2.1 z.2.2).owner n = .daemon ∧
    (p.join tail z.1 z.2.1 z.2.2).senderEvent n = none ∧
    ExhaustionTailEvent ((p.join tail z.1 z.2.1 z.2.2).event n)
  rw [sample]
  rw [p.joinOwnerAtTail tail z.1 z.2.1 z.2.2 j,
    p.joinSenderEventAtTail tail z.1 z.2.1 z.2.2 j, p.joinEventAtTail tail z.1 z.2.1 z.2.2 j]
  cases bad
  · exact ⟨rfl, rfl, RetryLoop.runEvents (exhaustionGoodSeed merge) launchMail j⟩
  · refine ⟨rfl, rfl, ?_⟩
    change ExhaustionTailEvent (if j % 2 = 0 then .fleet (.start key 4) else .fleet .tick)
    unfold ExhaustionTailEvent
    by_cases even : j % 2 = 0
    · exact .inr (.inl ⟨4, ite_eq_left even⟩)
    · exact .inl (ite_eq_right even)

private def exhaustionScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 7 => some (.senderAccepted (.grant 3))
  | _ => none

private def exhaustionInputs : InputTrace := FairContinuation.sampleScript exhaustionScript (fun _ => true) {}

@[local simp] private theorem exhaustionInputAt (n : Nat) : exhaustionInputs.at n = exhaustionScript n := by
  simp [exhaustionInputs]

attribute [local simp] exhaustionTapeEvent exhaustionTapeOwner exhaustionTapeWire exhaustionScript
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc RuleRunner.EligibilityVerdict.event

@[local simp] private theorem launchCreateEvent : grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[local simp] private theorem launchVerdictEvent : grantLaunchEvent 1 = .eligibility grantLaunchVerdict := rfl
@[local simp] private theorem launchReserveEvent : grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[local simp] private theorem launchCommitEvent : grantLaunchEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
@[local simp] private theorem launchStartEvent : grantLaunchEvent 4 = .fleet (.start key 3) := rfl
@[local simp] private theorem launchSendEvent : grantLaunchEvent 5 = .fleet (.send 3) := rfl
@[local simp] private theorem launchOwners : grantLaunchOwner 0 = .dispatch ∧ grantLaunchOwner 1 = .dispatch ∧
    grantLaunchOwner 2 = .daemon ∧ grantLaunchOwner 3 = .dispatch ∧ grantLaunchOwner 4 = .daemon ∧
    grantLaunchOwner 5 = .daemon := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

local macro "exhaustion_indices " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail)

private theorem exhaustionPastCommands (n : Nat) (later : 12 ≤ n) : exhaustionScript n = none := by
  exhaustion_indices n <;> first | omega | rfl

local macro "exhaustion_samples " n:ident "," merge:ident "," bad:ident : tactic =>
  `(tactic|
    (by_cases early : $n < 12
     · obtain ⟨owner, event, wire⟩ := (exhaustionBefore $merge $bad).2 $n early
       rcases $n:ident with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail <;>
         first | omega | simp_all
     · obtain ⟨owner, wire, taken⟩ := exhaustionAfter $merge $bad $n (by omega)
       have noInput := exhaustionPastCommands $n (by omega)
       unfold ExhaustionTailEvent at taken
       rcases taken with event | ⟨_, event⟩ | ⟨_, event⟩ | ⟨_, event⟩ <;> simp_all))

private theorem exhaustionFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (exhaustionArm merge bad) exhaustionInputs := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, ?_⟩
  · intro n entry; exhaustion_samples n, merge, bad
  · intro n entry native seen
    exhaustion_samples n, merge, bad
    all_goals
      rw [← seen] at native
      exact native
  · intro n id; exhaustion_samples n, merge, bad
  · intro n stop; exhaustion_samples n, merge, bad
  · intro n id; exhaustion_samples n, merge, bad
  · intro n ask; exhaustion_samples n, merge, bad
  · intro n ep; exhaustion_samples n, merge, bad
  · intro n ep; exhaustion_samples n, merge, bad
  · intro n id; exhaustion_samples n, merge, bad
  · intro n; exhaustion_samples n, merge, bad
  · intro n e; exhaustion_samples n, merge, bad
  · intro n req; exhaustion_samples n, merge, bad
  · intro n req; exhaustion_samples n, merge, bad
  · intro n req; exhaustion_samples n, merge, bad
  · intro n e; exhaustion_samples n, merge, bad
  · intro n e owner seen command
    exhaustion_samples n, merge, bad
    all_goals
      rw [← seen] at command
      exact command
  · rw [((exhaustionBefore merge bad).1 0 (by decide)).1]
    rfl

theorem exhaustionArmsCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (exhaustionArm merge bad) exhaustionInputs := by
  refine ⟨exhaustionFits merge bad, ?_, ?_, ?_⟩
  · intro n id; exhaustion_samples n, merge, bad
  · intro n stop; exhaustion_samples n, merge, bad
  · intro n req
    by_cases early : n < 12
    · exhaustion_indices n <;> try omega
      all_goals simp
      intro same
      subst req
      refine ⟨7, Nat.le_refl _, ?_⟩
      rw [((exhaustionBefore merge bad).1 7 (by decide)).1]
      intro impossible
      cases impossible
    · simp only [exhaustionInputAt, exhaustionPastCommands n (by omega), reduceCtorEq, false_implies]

theorem exhaustionArmsBoot (merge : OpaqueMerge.State) (bad : Bool) :
    Boots (exhaustionArm merge bad) := by
  obtain ⟨state, sender⟩ := (exhaustionBefore merge bad).1 0 (by decide)
  unfold Boots
  dsimp only
  rw [state, sender]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

private theorem exhaustionAtCut (merge : OpaqueMerge.State) (bad : Bool) :
    (exhaustionArm merge bad).state 12 = retryDue merge :=
  ((exhaustionBefore merge bad).1 12 (by decide)).1

theorem exhaustionOriginalSends (merge : OpaqueMerge.State) (b : Boundary) :
    SentArchitect (exhaustionArm merge false) b 12 key := by
  let p := exhaustionPrefix merge false
  let tail := exhaustionArmTail merge false
  let z := exhaustionSplice merge false
  have allocated : (exhaustionArm merge false).state 13 = RetryLoop.allocated (retryDue merge) 4 :=
    p.joinStateAtTail tail z.1 z.2.1 z.2.2 1
  have sent : (exhaustionArm merge false).state 14 = RetryLoop.sent (retryDue merge) 4 :=
    p.joinStateAtTail tail z.1 z.2.1 z.2.2 2
  have send : (exhaustionArm merge false).event 13 = .fleet (.send 4) :=
    p.joinEventAtTail tail z.1 z.2.1 z.2.2 1
  refine ⟨12, Nat.le_refl _, 4, ReleaseRetry.startTicket (retryDue merge) key, rfl, rfl, ?_, 13, by decide, ?_⟩
  · refine ⟨?_, .inl ⟨rfl, (configuredExhaustionTrigger merge _ b 12 (exhaustionAtCut merge false)).1⟩⟩
    unfold StartWritten
    rw [exhaustionAtCut, allocated]
    exact ⟨rfl, rfl, rfl⟩
  · unfold StartSent Seen
    rw [send, sent]
    exact ⟨rfl, rfl, rfl⟩

theorem exhaustionMutantMisses (merge : OpaqueMerge.State) (b : Boundary) :
    MissedOwedStart (exhaustionArm merge true) b 12 key := by
  let p := exhaustionPrefix merge true
  let tail := exhaustionArmTail merge true
  let z := exhaustionSplice merge true
  have same (m : Nat) (after : 12 ≤ m) :
      (exhaustionArm merge true).state m = (exhaustionTail merge).state (m - 12) := by
    let j := m - 12
    have idx : m = 12 + j := by dsimp [j]; omega
    calc
      _ = (exhaustionArm merge true).state (12 + j) := congrArg (exhaustionArm merge true).state idx
      _ = _ := p.joinStateAtTail tail z.1 z.2.1 z.2.2 j
  refine ⟨(configuredExhaustionTrigger merge _ b 12 (exhaustionAtCut merge true)).1, ?_⟩
  intro m after
  obtain ⟨ready, current, wait, mode, _⟩ := (exhaustedMutantKeepsOwedStart merge b).2
    (m - 12) (Nat.zero_le _)
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rw [same m after]; exact ready
  · rw [show IssueReplaced (exhaustionArm merge true) m key ↔ IssueReplaced (exhaustionTail merge) (m - 12) key from by
      unfold IssueReplaced; rw [same m after]]
    exact current
  · unfold CurrentWait
    rw [same m after]
    exact wait
  · intro x y before afterRow
    rw [exhaustionAtCut] at before
    rw [same m after] at afterRow
    exact mode x y before afterRow
  · rintro ⟨id, ticket, _, _, changeAt, _⟩
    obtain ⟨missing, written, _⟩ := changeAt
    rw [same m after] at missing
    rw [same (m + 1) (by omega)] at written
    have immutable : (timed ((exhaustionTail merge).state (m + 1 - 12))).starts id =
        (timed ((exhaustionTail merge).state (m - 12))).starts id := rfl
    rw [immutable, missing] at written
    cases written
private theorem exhaustionRecordedAttempt (merge : OpaqueMerge.State) {id : SessionId} {a : Attempt}
    (found : (world (retryDue merge)).daemon.attempts id = some a) : id = 3 ∧ a = ⟨key, .architect, .ended⟩ := by
  change put (put (fun _ : SessionId => none) 3 (some ⟨key, .architect, .pending⟩))
    3 (some ⟨key, .architect, .ended⟩) id = some a at found
  by_cases initial : id = 3
  · subst id
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · simp [put, initial] at found

private theorem onlyExhaustionRow (merge : OpaqueMerge.State) {i : IssueId} {x : Issue}
    (present : (world (retryDue merge)).dispatch.issues i = some x) : i = 0 ∧ x = row := by
  by_cases here : i = 0
  · subst i
    exact ⟨rfl, (Option.some.inj present).symm⟩
  · change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some row) i = some x at present
    simp [put, here] at present

private theorem exhaustionOnlySlot (merge : OpaqueMerge.State) (subject : EscalationKey)
    (held : (fleet (retryDue merge)).hasAdmittedSlot subject) : subject = key := by
  obtain ⟨r, member, same, _⟩ := held
  have fixed : r = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := List.mem_singleton.mp member
  subst r
  exact same.symm

private theorem exhaustionNoChoice (merge : OpaqueMerge.State) (subject : EscalationKey) (since : Nat) :
    ¬ (retryDue merge).native.choice.candidate subject since := by
  have noReady (sample : Nat) (early : sample ≤ 4) : ¬ NativeChoice.ready (grantLaunchState merge sample).fleet subject := by
    rintro ⟨_, id, _, live⟩
    rcases sample with _ | _ | _ | _ | _ | sample <;> first | omega | cases live
  have erase {s : NativeChoice.State} {before after : TimedFleet.State}
      (unoffered : ¬ s.candidate subject since) (unready : ¬ NativeChoice.ready after subject) :
      ¬ (s.capture before after).candidate subject since := by
    rintro (⟨old, _⟩ | ⟨now, _⟩)
    · exact unoffered old
    · exact unready now
  have at0 : ¬ (grantLaunchState merge 0).native.choice.candidate subject since := by intro impossible; cases impossible
  have at1 : ¬ (grantLaunchState merge 1).native.choice.candidate subject since := erase at0 (noReady 1 (by decide))
  have at2 : ¬ (grantLaunchState merge 2).native.choice.candidate subject since := erase at1 (noReady 2 (by decide))
  have at3 : ¬ (grantLaunchState merge 3).native.choice.candidate subject since := erase at2 (noReady 3 (by decide))
  have at4 : ¬ (grantLaunchState merge 4).native.choice.candidate subject since := erase at3 (noReady 4 (by decide))
  exact at4

private theorem exhaustionSlotGuards (merge : OpaqueMerge.State) : SettledTail.SlotGuards (retryDue merge) := by
  refine ⟨?_, ?_, fun _ subject since candidate _ => exhaustionNoChoice merge subject since candidate⟩
  · intro r held reason
    have fixed : r = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := List.mem_singleton.mp held
    subst r
    rcases reason with ⟨why, refused⟩ | ⟨issue, present, stale | done | backlog | icebox | triage⟩
    · cases refused
    · have same := (onlyExhaustionRow merge present).2
      subst issue
      exact stale rfl
    all_goals
      have same := (onlyExhaustionRow merge present).2
      subst issue
      contradiction
  · intro subject id next move
    cases move
    cases ‹V7.Step _ _ (.workerIntent _ _) _›
    expose_names
    cases ‹(world (retryDue merge)).dispatch.work _ _ = some _›

private theorem exhaustionCalm (merge : OpaqueMerge.State) :
    SettledTail.Calm (retryDue merge) launchMail := by
  refine {
    unattached := rfl, ungapped := rfl, untracked := rfl, unbuffered := rfl, unqueued := rfl,
    noReleaseActor := rfl, noSavedReady := (fun _ => rfl), ready := ⟨0, rfl⟩,
    attemptsEnded := (fun _ _ hit => congrArg Attempt.phase (exhaustionRecordedAttempt merge hit).2),
    noCandidates := ?_, noEligibleAge := (fun _ => rfl), noRetry := ?_,
    noPersonWait := (fun _ => rfl), noAskIntent := (fun _ => rfl), noReport := (fun _ => rfl),
    noWorkChoice := (fun _ => rfl), noWorkRequests := (fun _ => rfl),
    noParentPending := (fun _ => rfl), noParentOwed := (fun _ => rfl), noParentChoice := (fun _ => rfl),
    noParentDecision := (fun _ => rfl), noWorkerFailure := (fun _ => rfl), noWorkerDue := (fun _ _ => rfl),
    finalizationRecorded := (by intro _ _ h; cases h), finalizationPublished := (by intro _ _ h; cases h),
    drainControlEmpty := (fun _ => rfl), grantAnswered := ?_,
    terminalAnswered := (by intro _ _ h; cases h), mailReceived := ?_,
    mailNotOffered := ?_, mailNotExpired := (by intro req; simp [launchMail, GrantMailbox.received, put]) }
  · rintro i x route ⟨⟨found, _⟩, _, candidate⟩
    obtain ⟨rfl, _⟩ := onlyExhaustionRow merge found
    exact candidate _ (List.mem_cons_self ..) rfl
  · intro child
    right
    intro current
    have link := current.1
    change put (fun _ : IssueId => none) 0 none child.child.issue = some child.parent.issue at link
    by_cases root : child.child.issue = 0 <;> simp [put, root] at link
  · intro id res held _ unanswered
    by_cases exactId : id = 3
    · subst id; cases unanswered
    · change put (fun _ : Nat => none) 3 (some _) id = some res at held
      simp [put, exactId] at held
  · intro req answer
    cases req with
    | work id => exact (answer rfl).elim
    | terminal id => exact (answer rfl).elim
    | parent id => exact (answer rfl).elim
    | grant id =>
      by_cases exactId : id = 3
      · subst id
        intro absent
        cases absent
      · change (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩ : Admission.Reply)) id).map _ ≠ none at answer
        exact (answer (by simp [put, exactId])).elim
  · intro req
    cases req with
    | work | terminal | parent => rfl
    | grant id =>
      by_cases exactId : id = 3
      · subst id; rfl
      · simp [launchMail, GrantMailbox.received, GrantMailbox.offered, put, exactId]

theorem exhaustedMutantTemporal (merge : OpaqueMerge.State) : Temporal (exhaustionTail merge) :=
  SettledTail.temporalWithOneStart (exhaustionCalm merge) (exhaustionSlotGuards merge)
    .exhaustedArchitect (by intro impossible; cases impossible) key (exhaustionOnlySlot merge)
    (exhaustionTail merge) rfl (fun n => ⟨2 + n / 2, rfl⟩) (fun _ => rfl)
    (exhaustedMutantActuallyServesStart merge) (exhaustedMutantClockRuns merge)

private abbrev originalRetryTail (merge : OpaqueMerge.State) :=
  RetryLoop.run (exhaustionGoodSeed merge) launchMail

private abbrev retrySample (merge : OpaqueMerge.State) (n : Nat) := (originalRetryTail merge).state n

private theorem retryServiceFrame (merge : OpaqueMerge.State) (n : Nat) :
    SettledTail.ServiceFrame (retrySample merge n) launchMail ∧
      SettledTail.DutyGuards (retrySample merge n) ∧ SettledTail.SlotGuards (retrySample merge n) := by
  let t := retrySample merge n
  have seed := exhaustionCalm merge
  have held := exhaustionSlotGuards merge
  obtain ⟨transport, records, parent, native⟩ := RetryLoop.runServiceViews (exhaustionGoodSeed merge) launchMail n
  obtain ⟨occupied, replies, dispatch⟩ := RetryLoop.runKeepsAdmissionFrame (exhaustionGoodSeed merge) launchMail n
  simp only [RetryLoop.serviceTransportView, Prod.mk.injEq] at transport
  simp only [RetryLoop.serviceWorldView, Prod.mk.injEq] at records
  simp only [RetryLoop.serviceParentView, Prod.mk.injEq] at parent
  simp only [RetryLoop.serviceNativeView, Prod.mk.injEq] at native
  obtain ⟨attached, gap, request, buffer, queued, actor, ready, release⟩ := transport
  obtain ⟨agents, wait, grants, work, workReply, terminal, terminalReply, eligibility⟩ := records
  obtain ⟨age, pending, owed, refused, parentChoice, decision⟩ := parent
  obtain ⟨worker, duties, finalization, drain, cancels, choice⟩ := native
  refine ⟨?_, ?_, ?_⟩
  · refine {
      unattached := attached.trans seed.unattached, ungapped := gap.trans seed.ungapped,
      untracked := request.trans seed.untracked, unbuffered := buffer.trans seed.unbuffered,
      unqueued := queued.trans seed.unqueued, noReleaseActor := actor.trans seed.noReleaseActor,
      noSavedReady := fun id => (congrFun ready id).trans (seed.noSavedReady id),
      ready := ?_, noCandidates := ?_, noEligibleAge := fun k => (congrFun age k).trans (seed.noEligibleAge k),
      noReport := ?_, noWorkChoice := ?_, noWorkRequests := fun id => (congrFun work id).trans (seed.noWorkRequests id),
      noParentChoice := fun k => (congrFun parentChoice k).trans (seed.noParentChoice k),
      noParentDecision := fun k => (congrFun decision k).trans (seed.noParentDecision k),
      noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_,
      drainControlEmpty := fun i => (congrFun drain i).trans (seed.drainControlEmpty i),
      grantAnswered := ?_, terminalAnswered := ?_, mailReceived := ?_,
      mailNotOffered := seed.mailNotOffered, mailNotExpired := seed.mailNotExpired,
      noWorkerCancellation := fun id => (congrFun cancels id).trans (seed.noWorkerCancellation id) }
    · rw [release]; exact seed.ready
    · rintro i row route ⟨⟨found, managed, published⟩, candidate, fresh⟩
      change (world t).dispatch.issues i = some row at found
      change (fleet t).eligibility i = some _ at published
      rw [dispatch] at found
      rw [eligibility] at published
      exact seed.noCandidates i row route ⟨⟨found, managed, published⟩, candidate,
        fun res member => fresh res (by
          change res ∈ (fleet t).occupied
          rw [occupied]
          exact member)⟩
    · intro id; rw [agents]; exact seed.noReport id
    · intro id; rw [agents]; exact seed.noWorkChoice id
    · intro id; rw [duties]; exact seed.noWorkerFailure id
    · intro id since; rw [worker]; exact seed.noWorkerDue id since
    · intro k result; rw [finalization]; exact seed.finalizationRecorded k result
    · intro k result; rw [finalization]; exact seed.finalizationPublished k result
    · intro id res; rw [grants, replies]; exact seed.grantAnswered id res
    · intro id req; rw [terminal, terminalReply]; exact seed.terminalAnswered id req
    · intro req answer
      apply seed.mailReceived req
      have same : DurableReply t req = DurableReply (retryDue merge) req := by
        cases req with
        | work id => exact congrArg (fun f => (f id).map ReplyPayload.work) workReply
        | grant id => exact congrArg (fun f => (f id).map ReplyPayload.grant) replies
        | terminal id => exact congrArg (fun f => (f id).map ReplyPayload.terminal) terminalReply
        | parent id =>
          change (match (fleet t).engine.refused id with
            | some () => some ReplyPayload.parentRefused
            | none => ((fleet t).engine.owed id).map ReplyPayload.parentCommitted) = _
          rw [refused, owed]
          rfl
      exact same ▸ answer
  · refine ⟨?_, ?_, ?_, ?_⟩
    · rintro issue ⟨id, _, _, registered, _⟩
      change (world t).daemon.personWaits issue = some id at registered
      rw [wait, seed.noPersonWait] at registered
      cases registered
    · intro id ask found
      rw [agents, seed.noAskIntent] at found
      cases found
    · intro duty record found
      rw [pending, seed.noParentPending] at found
      cases found
    · intro duty present
      rw [owed, seed.noParentOwed] at present
      exact (present rfl).elim
  · refine ⟨?_, ?_, ?_⟩
    · intro reservation member reason
      apply held.noRelease reservation (by simpa only [occupied] using member)
      rcases reason with ⟨why, denied⟩ | ⟨row, found, expired⟩
      · exact .inl ⟨why, by simpa only [replies] using denied⟩
      · exact .inr ⟨row, by simpa only [dispatch] using found, expired⟩
    · intro subject id next move
      cases move
      cases ‹V7.Step _ _ (.workerIntent _ _) _›
      have fact : ∃ req committed, (world t).dispatch.work subject.issue req = some committed :=
        ⟨_, _, by assumption⟩
      obtain ⟨req, committed, fact⟩ := fact
      rw [dispatch] at fact
      cases fact
    · intro time subject since candidate _
      exact exhaustionNoChoice merge subject since (by simpa only [choice] using candidate)

private theorem retryOnlyKey (merge : OpaqueMerge.State) (n : Nat) (subject : EscalationKey)
    (held : (fleet (retrySample merge n)).hasAdmittedSlot subject) : subject = key := by
  obtain ⟨occupied, replies, _⟩ := RetryLoop.runKeepsAdmissionFrame (exhaustionGoodSeed merge) launchMail n
  obtain ⟨res, member, same, route⟩ := held
  apply exhaustionOnlySlot merge subject
  refine ⟨res, occupied ▸ member, same, ?_⟩
  rw [← replies]
  exact route

private theorem retryHasNoParent (merge : OpaqueMerge.State) (n : Nat) (duty : ParentDutyKey) :
    ¬ duty.current (world (retrySample merge n)) := by
  intro current
  have dispatch := (RetryLoop.runKeepsAdmissionFrame (exhaustionGoodSeed merge) launchMail n).2.2
  have related := current.1
  rw [dispatch] at related
  change put (fun _ : IssueId => none) 0 none duty.child.issue = some duty.parent.issue at related
  by_cases root : duty.child.issue = 0 <;> simp [put, root] at related

private def FixedAddress (event : RuleRunner.Event) (id : SessionId) : Prop :=
  timedEvent event = some (.send id) ∨ timedEvent event = some (.timeout id) ∨
    timedEvent event = some (.retire id) ∨ event = .queueExpired id ∨ event = .retireOlder id

private def timedCutoff : TimedFleet.Event → Nat
  | .send id | .timeout id | .retire id => 5 * (id + 1)
  | _ => 0

private theorem timedCutoffCovers {label : RuleRunner.Event} {event : TimedFleet.Event} {id : SessionId}
    (seen : timedEvent label = some event) (address : FixedAddress label id) :
    5 * (id + 1) ≤ timedCutoff event := by
  rcases address with send | timeout | retire | rfl | rfl
  · cases Option.some.inj (seen.symm.trans send); exact Nat.le_refl _
  · cases Option.some.inj (seen.symm.trans timeout); exact Nat.le_refl _
  · cases Option.some.inj (seen.symm.trans retire); exact Nat.le_refl _
  · cases seen
  · cases seen

private theorem retryDaemons (merge : OpaqueMerge.State) {selects : RuleRunner.Event → Prop}
    (need : FairContinuation.NativeNeed .daemon selects) : Services (originalRetryTail merge) .daemon selects := by
  have quiet {select : RuleRunner.Event → Prop} (cutoff : Nat)
      (chosen : ∀ e, select e → Engine.V7.Proofs.R12b.daemonSelected e)
      (noStart : ∀ e id, select e → timedEvent e ≠ some (.start key id))
      (bounds : ∀ e id, select e → FixedAddress e id → 5 * (id + 1) ≤ cutoff) :
      Services (originalRetryTail merge) .daemon select := by
    intro n recurs
    obtain ⟨m, later, event, target, hit, move, _⟩ := recurs (max n cutoff) (Nat.le_max_left ..)
    let t := retrySample merge m
    have past : ∀ id, FixedAddress event id → 5 * (id + 1) ≤ m :=
      fun id addressed => Nat.le_trans (bounds event id hit addressed)
        (Nat.le_trans (Nat.le_max_right ..) later)
    have quietReader := RetryLoop.runNeverRunning (exhaustionGoodSeed merge) launchMail m
    have pending : ∀ id ticket, FixedAddress event id → ¬ t.fleet.pending id ticket :=
      fun id ticket address =>
        RetryLoop.runEventuallyNoPending (exhaustionGoodSeed merge) launchMail id m (past id address) ticket
    have frame : SettledTail.AttemptGuards (atClock t t.fleet.now) event :=
      ⟨quietReader, fun id ticket addressed => pending id ticket (by
        rcases addressed with a | a | a | a
        · exact .inl a
        · exact .inr (.inl a)
        · exact .inr (.inr (.inl a))
        · exact .inr (.inr (.inr (.inl a)))),
        fun id attempt addressed found =>
          RetryLoop.runEventuallyEnded (exhaustionGoodSeed merge) launchMail id m
            (past id (.inr (.inr (.inr (.inr addressed))))) attempt found⟩
    have actual : RuleRunner.Step Original (atClock t t.fleet.now) .daemon event target := move
    obtain ⟨closed, duties, slots⟩ := retryServiceFrame merge m
    apply (SettledTail.daemonQuiet (profile := .original) closed duties slots
      (by intro impossible; cases impossible) frame ?_ (fun d _ _ _ current => retryHasNoParent merge m d current)
      actual (chosen event hit)).elim
    intro subject id next labelled launch
    cases launch
    have slot : (fleet t).startsOpen ∧ (fleet t).hasAdmittedSlot subject := by assumption
    rw [retryOnlyKey merge m subject slot.2] at labelled
    exact noStart event id hit labelled
  cases need with
  | start subject =>
    by_cases same : subject = key
    · subst subject; exact RetryLoop.runServesStart (exhaustionGoodSeed merge) launchMail
    · apply quiet 0 (fun _ ⟨id, hit⟩ => Or.inr (Or.inl ⟨subject, id, hit⟩))
      · intro e id ⟨i, hit⟩ other
        cases Option.some.inj (hit.symm.trans other)
        contradiction
      · intro e id hit address
        obtain ⟨i, hit⟩ := hit
        rcases address with send | timeout | retire | rfl | rfl <;> first
        | cases Option.some.inj (hit.symm.trans send)
        | cases Option.some.inj (hit.symm.trans timeout)
        | cases Option.some.inj (hit.symm.trans retire)
        | cases hit
  | daemonTimed event known =>
    apply quiet (timedCutoff event) (fun _ hit => Or.inl ⟨event, hit, known⟩)
      (bounds := fun _ _ seen address => timedCutoffCovers seen address)
    intro e id knownLabel startLabel
    cases Option.some.inj (knownLabel.symm.trans startLabel)
    cases known
  | enqueue work =>
    apply quiet 0 (fun _ ⟨id, hit⟩ => Or.inr (Or.inr (Or.inl ⟨id, work, hit⟩)))
    · rintro _ _ ⟨_, hit⟩ started; cases Option.some.inj (hit.symm.trans started)
    · rintro e id ⟨_, hit⟩ addressed
      exact timedCutoffCovers hit addressed
  | expire id =>
    refine quiet (5 * (id + 1)) ?_ ?_ ?_
    · rintro _ rfl; exact Or.inr (Or.inr (Or.inr trivial))
    · rintro _ _ rfl h; cases h
    · rintro _ other rfl hits
      rcases hits with a | a | a | a | a <;> cases a
      exact Nat.le_refl _
  | retire id =>
    refine quiet (5 * (id + 1)) ?_ ?_ ?_
    · rintro _ rfl; exact Or.inr (Or.inr (Or.inr trivial))
    · rintro _ _ rfl h; cases h
    · rintro _ other rfl hits
      rcases hits with a | a | a | a | a <;> cases a
      exact Nat.le_refl _
  | reconnect =>
    refine quiet 0 ?_ ?_ ?_
    · rintro _ ⟨_, rfl⟩; exact Or.inr (Or.inr (Or.inr trivial))
    · rintro _ _ ⟨_, rfl⟩ h; cases h
    · rintro _ _ ⟨_, rfl⟩ (a | a | a | a | a) <;> cases a
  | _ =>
    refine quiet 0 ?_ ?_ ?_
    · rintro _ rfl; exact Or.inr (Or.inr (Or.inr trivial))
    · rintro _ _ rfl h; cases h
    · rintro _ _ rfl (a | a | a | a | a) <;> cases a

private theorem originalRetryTemporal (merge : OpaqueMerge.State) : Temporal (originalRetryTail merge) := by
  apply SettledTail.temporalFromFrames .original (originalRetryTail merge) rfl ?_
    (retryDaemons merge) (RetryLoop.runClock (exhaustionGoodSeed merge) launchMail)
  intro n
  obtain ⟨records, duties, slots⟩ := retryServiceFrame merge n
  exact ⟨retrySample merge n, (retrySample merge n).fleet.now, rfl, records, duties, slots,
    (by intro impossible; cases impossible), RetryLoop.runNeverRunning (exhaustionGoodSeed merge) launchMail n⟩

private theorem exhaustionReleaseCarry (merge : OpaqueMerge.State) (bad : Bool) :
    (exhaustionPrefix merge bad).ReleaseCarry := by
  intro n before episode active _
  exhaustion_indices n <;> first | omega | cases active

private theorem exhaustionArmsTemporal (merge : OpaqueMerge.State) (bad : Bool) :
    Temporal (exhaustionArm merge bad) := by
  let splice := exhaustionSplice merge bad
  have fair : Temporal (exhaustionArmTail merge bad) := by
    cases bad
    · exact originalRetryTemporal merge
    · exact exhaustedMutantTemporal merge
  exact (exhaustionPrefix merge bad).temporalJoin (exhaustionArmTail merge bad) splice.1 splice.2.1 splice.2.2
    (exhaustionReleaseCarry merge bad) fair

private theorem exhaustionMutantPast (merge : OpaqueMerge.State) (m : Nat) (later : 12 ≤ m) :
    (exhaustionArm merge true).state m = (exhaustionTail merge).state (m - 12) := by
  let splice := exhaustionSplice merge true
  let j := m - 12
  have atIndex : m = 12 + j := by dsimp [j]; omega
  exact (congrArg (exhaustionArm merge true).state atIndex).trans
    ((exhaustionPrefix merge true).joinStateAtTail (exhaustionArmTail merge true) splice.1 splice.2.1 splice.2.2 j)

private theorem joinedExhaustionAvailability (merge : OpaqueMerge.State) (b : Boundary) :
    JointLaunchAvailability (exhaustionArm merge true) b (.architect key) := by
  intro first recurrent k later
  obtain ⟨m, atLeast, enabled⟩ := recurrent (max k 12) (Nat.le_trans later (Nat.le_max_left ..))
  have atCut := exhaustionMutantPast merge m (Nat.le_trans (Nat.le_max_right ..) atLeast)
  refine ⟨m, Nat.le_trans (Nat.le_max_left ..) atLeast, enabled, ?_, ?_⟩
  · rw [atCut]
    intro cursor present
    cases present
  · rw [atCut]
    intro crashed
    cases crashed

private theorem joinedExhaustionRefutes (merge : OpaqueMerge.State) (b : Boundary) :
    ¬ SessionRecovery (exhaustionArm merge true) b := by
  apply missedStartBreaksSessionRecovery (exhaustionMutantMisses merge b) (joinedExhaustionAvailability merge b)
  intro m later
  rw [exhaustionMutantPast merge m later]
  exact (cut merge).notWaiting

private theorem exhaustionOnlyFault : SingleFault mutant := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro p member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst p <;> exact fun impossible => impossible rfl

theorem exhaustedArchitectOfOriginal (original : CertifiedOriginal Temporal SessionRecovery) : r12_11_exhaustedArchitect := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := exhaustionArm merge false
  let bad := exhaustionArm merge true
  let input := exhaustionInputs
  have goodBoot := exhaustionArmsBoot merge false
  have goodCausal := exhaustionArmsCausal merge false
  have goodFair := exhaustionArmsTemporal merge false
  have badFair := exhaustionArmsTemporal merge true
  refine ⟨exhaustionOnlyFault, original, good, bad, input, input, 12, (key, 3), goodBoot,
    exhaustionArmsBoot merge true, goodCausal, exhaustionArmsCausal merge true, rfl,
    ⟨rfl, rfl, fun _ _ => rfl, fun _ _ _ _ _ _ => Iff.rfl⟩, ?_, ?_, ?_, goodFair, badFair,
    configuredExhaustionTrigger merge good (project good input) 12 (exhaustionAtCut merge false),
    configuredExhaustionTrigger merge bad (project bad input) 12 (exhaustionAtCut merge true),
    exhaustionOriginalSends merge (project good input), exhaustionMutantMisses merge (project bad input),
    original good input goodBoot goodCausal goodFair, joinedExhaustionRefutes merge (project bad input)⟩
  · exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  · intro n early
    obtain ⟨g, gs⟩ := (exhaustionBefore merge false).1 n early
    obtain ⟨b, bs⟩ := (exhaustionBefore merge true).1 n early
    exact ⟨g.trans b.symm, gs.trans bs.symm⟩
  · intro n early
    obtain ⟨g, ge, gs⟩ := (exhaustionBefore merge false).2 n early
    obtain ⟨b, be, bs⟩ := (exhaustionBefore merge true).2 n early
    exact ⟨g.trans b.symm, ge.trans be.symm, gs.trans bs.symm⟩

#print axioms exhaustedArchitectOfOriginal

#print axioms originalRetryTemporal

#print axioms retryServiceFrame

#print axioms exhaustedMutantTemporal


#print axioms exhaustionArmsBoot
#print axioms exhaustionArmsCausal
#print axioms exhaustionOriginalSends
#print axioms exhaustionMutantMisses

#print axioms exhaustionArm

#print axioms exhaustedMutantClockRuns
#print axioms exhaustedMutantKeepsOwedStart
#print axioms exhaustedMutantRefutesSessionRecovery

end Engine.V7.Contracts.Proofs.R12a2.ArchitectExhaustion
