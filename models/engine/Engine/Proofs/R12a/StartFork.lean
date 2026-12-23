import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.StopContinuation
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a.StartFork

open Engine.V6 TimedFleet RuleRunner

private def key : EscalationKey := ⟨0, 0⟩
private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def fault : Rules := { fleet := .skipsArchitectRecovery }

private def before (merge : OpaqueMerge.State) := grantLaunchState merge 4
private def afterSkip (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := before merge
  { s with native := s.native.captureFleet s.fleet (.start key 3) s.fleet }

private theorem noArchitect (merge : OpaqueMerge.State) : ¬ LiveOrReplacing (world (before merge)) key := by
  rintro ⟨id, attempt, missing, _⟩
  cases missing

private theorem authorizedSlot (merge : OpaqueMerge.State) : (fleet (before merge)).hasAdmittedSlot key :=
  ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩

private theorem actualStart (merge : OpaqueMerge.State) :
    TimedFleet.Step (before merge).fleet .daemon (.start key 3) (grantLaunchState merge 5).fleet := by
  let s := before merge
  have noWait : ¬ (world s).openPersonWait key := by rintro ⟨_, _, _, absent, _⟩; cases absent
  exact .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ key 3 issue 0 rfl rfl (Or.inl rfl)
    (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, authorizedSlot merge⟩)
    (Nat.le_refl 0) (noArchitect merge) rfl rfl

private theorem skippedStart (merge : OpaqueMerge.State) :
    RuleRunner.Step fault (before merge) .daemon (.fleet (.start key 3)) (afterSkip merge) := by
  let s := before merge
  have permit : fault.permitsDrainFleet s (.start key 3) s.fleet := by
    change s.native.drain.permitsFleet s.fleet (.start key 3) s.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (3 = id ∧ 0 = i ∧ s.fleet.starts id = none) && false then _ else none) = some effect at queued
      simp at queued
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  exact .fleet s (.skipsArchitectRecovery _ _ _ _ rfl (actualStart merge)) (by intro _ mode; cases mode)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl,
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ known => by cases known⟩ permit

private def rebootEvent : TimedFleet.Event := .base (.engine (.engine .reboot))
private def rebooted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := before merge
  { s with native := s.native.captureFleet s.fleet rebootEvent s.fleet }

private theorem rebootStep (rules : Rules) (merge : OpaqueMerge.State) (parent : rules.parent = .original) :
    RuleRunner.Step rules (before merge) .daemon (.fleet rebootEvent) (rebooted merge) := by
  let s := before merge
  have drain : rules.permitsDrainFleet s (.base (.engine (.engine .reboot))) s.fleet := by
    have cfg : s.native.limits = some {} := rfl
    simp only [Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial)
    trivial trivial)) (by intro _ attached; cases attached) rfl trivial (Or.inl parent) ⟨trivial, trivial⟩ drain

/-- The fault selects a real enabled architect start and leaves the ticket
unwritten. Both arms reach this cut through the configured grant tape. -/
theorem configuredStartRecoveryFork (merge : OpaqueMerge.State) :
    (∀ n < 4, ComposedStep fault (grantLaunchState merge n) {} (grantLaunchOwner n) (grantLaunchEvent n)
      none (grantLaunchState merge (n + 1)) {}) ∧
    RuleRunner.Step Original (before merge) .daemon (.fleet (.start key 3)) (grantLaunchState merge 5) ∧
    RuleRunner.Step Original (grantLaunchState merge 5) .daemon (.fleet (.send 3)) (grantLaunchState merge 6) ∧
    RuleRunner.Step fault (before merge) .daemon (.fleet (.start key 3)) (afterSkip merge) ∧
    (timed (grantLaunchState merge 5)).starts 3 = some ticket ∧
    (timed (grantLaunchState merge 6)).sent 3 = some () ∧
    (∀ id, (timed (afterSkip merge)).starts id = none) := by
  refine ⟨?_, grantLaunchStep merge 4 (by decide), grantLaunchStep merge 5 (by decide), skippedStart merge,
    rfl, rfl, fun _ => rfl⟩
  intro n cutoff
  have source : n ≤ 6 := by omega
  have target : n + 1 ≤ 6 := by omega
  have early : n < 6 := by omega
  have exactRules : LaunchProfile.skippedRecovery.rules = fault := rfl
  simpa only [architectTapeState, architectTapeEvent, architectTapeOwner, source, target, early, ite_true, exactRules]
    using architectTapeStep merge .skippedRecovery n (by omega)

#print axioms configuredStartRecoveryFork
#print axioms rebootStep

private def idleAt (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  StopContinuation.clockSample (before merge) n

private def suppressedAt (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let s := idleAt merge n
  { s with native := s.native.captureFleet s.fleet (.start key 3) s.fleet }

private theorem actualStartAt (merge : OpaqueMerge.State) (n : Nat) :
    let s := idleAt merge n
    ∃ t, TimedFleet.Step s.fleet .daemon (.start key 3) t := by
  let s := idleAt merge n
  let t := StopContinuation.clockSample (grantLaunchState merge 5) n
  let next := { t.fleet with starts := put s.fleet.starts 3 (some ⟨key, .architect, n + 1⟩) }
  have noWait : ¬ (world s).openPersonWait key := by rintro ⟨_, _, _, absent, _⟩; cases absent
  have due : (0 : Nat) ≤ n := Nat.zero_le n
  refine ⟨next, .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ key 3 issue 0 rfl rfl (Or.inl rfl)
    (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, authorizedSlot merge⟩) due
    (noArchitect merge) rfl rfl⟩

private theorem skipFrame (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step fault (idleAt merge n) .daemon (.fleet (.start key 3)) (suppressedAt merge n) := by
  let s := idleAt merge n
  obtain ⟨t, actual⟩ := actualStartAt merge n
  have permit : fault.permitsDrainFleet s (.start key 3) s.fleet := by
    change s.native.drain.permitsFleet s.fleet (.start key 3) s.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (3 = id ∧ 0 = i ∧ s.fleet.starts id = none) && false then _ else none) = some effect at queued
      simp at queued
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  exact .fleet s (.skipsArchitectRecovery _ t _ _ rfl actual) (by intro _ mode; cases mode)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl,
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ known => by cases known⟩ permit

/-- Advancing the clock never removes the admission authority that selects
the mutant's skipped handler. The selected handler still writes no ticket. -/
theorem skippedStartAtAnyClock (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep fault (idleAt merge n) {} .daemon (.fleet (.start key 3)) none (suppressedAt merge n) {} ∧
    (∀ id, (timed (suppressedAt merge n)).starts id = none) ∧
    (timed (suppressedAt merge n)).now = n :=
  ⟨⟨skipFrame merge n, rfl, Or.inr (Or.inl trivial)⟩, fun _ => rfl, rfl⟩

#print axioms skippedStartAtAnyClock

private theorem startDrainUnchanged (s : NativeDrain.State) (f : TimedFleet.State)
    (empty : ∀ id, f.starts id = none) : s.afterFleet f (.start key 3) f = s := by
  have rows : (s.afterFleet f (.start key 3) f).rows = s.rows := by
    funext i
    apply NativeDrain.afterFleet_other
    rintro ⟨kind, id⟩
    refine ⟨?_, ?_⟩
    · cases kind <;> try rfl
      change (if decide (3 = id ∧ key.issue = i ∧ f.starts id = none) &&
          (f.starts id).any (fun q => decide (q.key = key)) then _ else none) = none
      simp [empty]
    · cases kind <;> rfl
  cases s with
  | mk control table => exact congrArg (NativeDrain.State.mk control) rows

private theorem suppressionStutters (merge : OpaqueMerge.State) (clock : Nat) :
    suppressedAt merge clock = idleAt merge clock := by
  let s := idleAt merge clock
  let old := s.native.releaseDebt
  have drain := startDrainUnchanged s.native.drain s.fleet (by intro _; rfl)
  have noDebt (gap : Nat) : ¬ old.architect gap key := fun h => h
  have sameDebt : { old with issued := fun id => old.issued id ∨
      id = 3 ∧ ∃ gap, s.fleet.fleet.release = .ready gap ∧ old.architect gap key } = old := by
    have same : (fun id => old.issued id ∨
      id = 3 ∧ ∃ gap, s.fleet.fleet.release = .ready gap ∧ old.architect gap key) = old.issued := by
      funext id
      apply propext
      constructor
      · rintro (issued | ⟨_, gap, _, due⟩)
        · exact issued
        · exact (noDebt gap due).elim
      · exact Or.inl
    rw [same]
  have native : s.native.captureFleet s.fleet (.start key 3) s.fleet = s.native := by
    change { s.native with
      drain := s.native.drain.afterFleet s.fleet (.start key 3) s.fleet
      releaseDebt := { old with issued := fun id => old.issued id ∨
        id = 3 ∧ ∃ gap, s.fleet.fleet.release = .ready gap ∧ old.architect gap key } } = s.native
    rw [drain, sameDebt]
  change { s with native := s.native.captureFleet s.fleet (.start key 3) s.fleet } = s
  rw [native]

theorem suppressedStartRound (merge : OpaqueMerge.State) (clock : Nat) (sender : SenderState) :
    ComposedStep fault (idleAt merge clock) sender .daemon (.fleet (.start key 3)) none
      (idleAt merge clock) sender ∧
    ComposedStep fault (idleAt merge clock) sender .daemon (.fleet .tick) none
      (idleAt merge (clock + 1)) sender := by
  have same := suppressionStutters merge clock
  have skipped := skipFrame merge clock
  rw [same] at skipped
  have noWorker {id a} (present : (world (before merge)).daemon.attempts id = some a) : False := by
    cases present
  exact ⟨⟨skipped, rfl, Or.inr (Or.inl trivial)⟩,
    StopContinuation.unstampedClockTick fault (before merge) clock rfl rfl rfl {} rfl rfl rfl
      (fun _ _ found _ _ => noWorker found) sender⟩

#print axioms suppressedStartRound

private def startRoundLabel (n : Nat) : RuleRunner.Event :=
  if n % 2 = 0 then .fleet (.start key 3) else .fleet .tick

def suppressedTail (merge : OpaqueMerge.State) (sender : SenderState) : Runner fault where
  state n := idleAt merge (n / 2)
  sender _ := sender
  owner _ := .daemon
  event := startRoundLabel
  senderEvent _ := none
  valid n := by
    obtain ⟨skipped, tick⟩ := suppressedStartRound merge (n / 2) sender
    by_cases even : n % 2 = 0
    · have same : (n + 1) / 2 = n / 2 := by omega
      simpa only [startRoundLabel, even, ite_true, same, Nat.not_lt_zero, ite_false] using skipped
    · have next : (n + 1) / 2 = n / 2 + 1 := by omega
      simpa only [startRoundLabel, even, next, Nat.not_lt_zero, ite_false] using tick

theorem skippedHandlerRecurs (merge : OpaqueMerge.State) (sender : SenderState) (first : Nat) :
    ∃ n ≥ first, Seen (suppressedTail merge sender) n (.start key 3) := by
  refine ⟨2 * first, by omega, ?_⟩
  have even : (2 * first) % 2 = 0 := by omega
  simp [Seen, suppressedTail, startRoundLabel, even, timedEvent, RuleRunner.Event.capturedFleet]

theorem suppressedTailKeepsNoTicket (merge : OpaqueMerge.State) (sender : SenderState) (n : Nat) :
    ∀ id, (timed ((suppressedTail merge sender).state n)).starts id = none := fun _ => rfl

#print axioms suppressedTail
#print axioms skippedHandlerRecurs
#print axioms suppressedTailKeepsNoTicket

private def architectStop : TerminalRequest := .stop key (.architect 0) 0 3
private def architectStopFeed : StopReceipt := ⟨key, .architect 0, 1⟩

private def startStopSubmitted (merge : OpaqueMerge.State) : RuleRunner.State :=
  StopContinuation.submit (architectRunning merge) 2 architectStop

private noncomputable def startStopCommitted (merge : OpaqueMerge.State) : RuleRunner.State :=
  StopContinuation.commit (startStopSubmitted merge) 2 key issue (.architect 0)

private noncomputable def startStopBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := startStopCommitted merge
  { s with native := s.native.ingest s.fleet.now (.stopFeed architectStopFeed) }

private noncomputable def startStopApplied (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := startStopBuffered merge
  { s with fleet := NativeTiming.applyStop s.fleet architectStopFeed
           native := { s.native with pendingInput := none } }

private def startSlot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private noncomputable def startReleased (merge : OpaqueMerge.State) : RuleRunner.State :=
  StopContinuation.releaseReservation (startStopApplied merge) startSlot

theorem startOriginalSettlement (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .agent (.fleet (.base (.terminal (.submit 2))))
      (startStopSubmitted merge) ∧
    RuleRunner.Step Original (startStopSubmitted merge) .dispatch (.fleet (.base (.terminal (.answer 2))))
      (startStopCommitted merge) ∧
    RuleRunner.Step Original (startStopCommitted merge) .daemon (.ingress (.stopFeed architectStopFeed))
      (startStopBuffered merge) ∧
    RuleRunner.Step Original (startStopBuffered merge) .daemon (.applyStop architectStopFeed)
      (startStopApplied merge) ∧
    RuleRunner.Step Original (startStopApplied merge) .daemon (.fleet (.base (.admission (.release 3))))
      (startReleased merge) := by
  let s := architectRunning merge
  have phase : StopContinuation.phaseRow s 2 key 0 := ⟨rfl, rfl, rfl, rfl, issue, rfl, rfl, rfl⟩
  have moves := StopContinuation.terminalStopEdges Original s 2 key issue (.architect 0) 3 {}
    rfl rfl (Or.inl rfl) rfl (fun _ _ => (architectReadyFromSent merge).2.2)
    rfl rfl phase rfl rfl rfl rfl rfl trivial
  have released := StopContinuation.releaseStoppedReservation Original (startStopApplied merge)
    startSlot (List.mem_cons_self ..) ⟨issue.withStop key (.architect 0), rfl, by decide⟩
    rfl rfl rfl {} rfl trivial rfl
  exact ⟨moves.1, moves.2.1, .ingress _ _ rfl, .applyStop _ _ rfl, released⟩

theorem architectStopCannotBeAuthoredWithoutStart (merge : OpaqueMerge.State) (clock : Nat) :
    ¬ architectStop.submittable (world (idleAt merge clock)) := by
  rintro ⟨x, found, _, _, _, authority⟩
  obtain ⟨_, noAttempt⟩ := authority 0 rfl
  cases noAttempt

#print axioms startOriginalSettlement
#print axioms architectStopCannotBeAuthoredWithoutStart

private def grantPayload : ReplyPayload := .grant (.committed ⟨0, 2⟩)

private noncomputable def recoveringState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 8 then architectTapeState merge n else
    match n with
    | 9 => startStopSubmitted merge
    | 10 => startStopCommitted merge
    | 11 => startStopBuffered merge
    | 12 => startStopApplied merge
    | _ => startReleased merge

private def recoveringOwner (n : Nat) : Part :=
  if n < 8 then architectTapeOwner n else
    match n with
    | 8 => .agent
    | 9 => .dispatch
    | 10 | 11 | 12 => .daemon
    | _ => grantAndStopOwner (n - 13)

private def recoveringEvent (n : Nat) : RuleRunner.Event :=
  if n < 8 then architectTapeEvent n else
    match n with
    | 8 => .fleet (.base (.terminal (.submit 2)))
    | 9 => .fleet (.base (.terminal (.answer 2)))
    | 10 => .ingress (.stopFeed architectStopFeed)
    | 11 => .applyStop architectStopFeed
    | 12 => .fleet (.base (.admission (.release 3)))
    | _ => grantAndStopEvent (n - 13)

private def recoveringTag (n : Nat) : Option SenderAction :=
  if n < 13 then none else grantAndStopTag (n - 13)

private theorem recoveryStartStep (merge : OpaqueMerge.State) (n : Nat) (early : n < 8) :
    ComposedStep Original (recoveringState merge n) (grantAndStop grantPayload (n - 13))
      (recoveringOwner n) (recoveringEvent n) (recoveringTag n)
      (recoveringState merge (n + 1)) (grantAndStop grantPayload (n + 1 - 13)) := by
  have first : n ≤ 8 := by omega
  have second : n + 1 ≤ 8 := by omega
  have noTag : n < 13 := by omega
  have profile : LaunchProfile.original.rules = Original := rfl
  simpa only [recoveringState, recoveringOwner, recoveringEvent, recoveringTag, first, second,
    early, noTag, ite_true, show n - 13 = 0 by omega, show n + 1 - 13 = 0 by omega, grantAndStop, profile]
    using architectTapeStep merge .original n early

private theorem recoveryStopStep (merge : OpaqueMerge.State) (n : Nat) (started : 8 ≤ n) (before : n < 13) :
    ComposedStep Original (recoveringState merge n) (grantAndStop grantPayload (n - 13))
      (recoveringOwner n) (recoveringEvent n) (recoveringTag n)
      (recoveringState merge (n + 1)) (grantAndStop grantPayload (n + 1 - 13)) := by
  have sample : n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 := by omega
  have steps := startOriginalSettlement merge
  rcases sample with j | j | j | j | j <;> subst n
  · exact ⟨steps.1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨steps.2.1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨steps.2.2.1, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨steps.2.2.2.1, rfl, Or.inr (Or.inr ⟨.stopFeed architectStopFeed, rfl, rfl⟩)⟩
  · exact ⟨steps.2.2.2.2, rfl, Or.inr (Or.inl trivial)⟩

private theorem recoveringReleased (merge : OpaqueMerge.State) (n : Nat) (late : 13 ≤ n) :
    recoveringState merge n = startReleased merge := by
  unfold recoveringState
  rw [ite_eq_right (by omega)]
  split <;> first | rfl | (exfalso; omega)

private theorem recoveryReplyStep (merge : OpaqueMerge.State) (n : Nat) (late : 13 ≤ n) (before : n < 19) :
    ComposedStep Original (recoveringState merge n) (grantAndStop grantPayload (n - 13))
      (recoveringOwner n) (recoveringEvent n) (recoveringTag n)
      (recoveringState merge (n + 1)) (grantAndStop grantPayload (n + 1 - 13)) := by
  let s := startReleased merge
  have grant : s.fleet.fleet.grants 3 = some startSlot := rfl
  have stop : s.fleet.fleet.finalRequests 2 = some architectStop := rfl
  have actual := grantAndStopEdges Original s grantPayload rfl
    (by intro missing; cases grant.symm.trans missing) (by intro missing; cases stop.symm.trans missing)
    rfl rfl (n - 13) (by omega)
  have owner : recoveringOwner n = grantAndStopOwner (n - 13) := by
    unfold recoveringOwner
    rw [ite_eq_right (by omega)]
    split <;> first | rfl | (exfalso; omega)
  have label : recoveringEvent n = grantAndStopEvent (n - 13) := by
    unfold recoveringEvent
    rw [ite_eq_right (by omega)]
    split <;> first | rfl | (exfalso; omega)
  rw [recoveringReleased merge n late, recoveringReleased merge (n + 1) (by omega), owner, label]
  simpa only [recoveringTag, show ¬ n < 13 by omega, ite_false, show n + 1 - 13 = (n - 13) + 1 by omega] using actual

noncomputable def recoveringPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 19 where
  state := recoveringState merge
  sender n := grantAndStop grantPayload (n - 13)
  owner := recoveringOwner
  event := recoveringEvent
  senderEvent := recoveringTag
  valid n before :=
    if early : n < 8 then recoveryStartStep merge n early
    else if cleanup : n < 13 then recoveryStopStep merge n (by omega) cleanup
    else recoveryReplyStep merge n (by omega) before

#print axioms recoveringPrefix

private def missedState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 4 then grantLaunchState merge n
  else idleAt merge ((min n 13 - 4) / 2)

private def missedEvent (n : Nat) : RuleRunner.Event :=
  if n < 4 then grantLaunchEvent n
  else if n < 13 then startRoundLabel (n - 4)
  else settleOneEvent (.grant 3) (n - 13)

private def missedOwner (n : Nat) : Part :=
  if n < 4 then grantLaunchOwner n
  else if n < 13 then .daemon
  else settleOnePart (.grant 3) (n - 13)

private def missedTag (n : Nat) : Option SenderAction :=
  if n < 13 then none else settleOneTag (.grant 3) (n - 13)

private theorem missedLoopState (merge : OpaqueMerge.State) (n : Nat) (lo : 4 ≤ n) (hi : n ≤ 13) :
    missedState merge n = idleAt merge ((n - 4) / 2) := by
  by_cases initial : n = 4
  · subst n; rfl
  · simp only [missedState, show ¬ n ≤ 4 by omega, ite_false, Nat.min_eq_left hi]

private theorem missedLoopStep (merge : OpaqueMerge.State) (n : Nat) (lo : 4 ≤ n) (hi : n < 13) :
    ComposedStep fault (missedState merge n) (settleOne {} (.grant 3) grantPayload (n - 13))
      (missedOwner n) (missedEvent n) (missedTag n)
      (missedState merge (n + 1)) (settleOne {} (.grant 3) grantPayload (n + 1 - 13)) := by
  have k : n + 1 - 4 = (n - 4) + 1 := by omega
  rw [missedLoopState merge n lo (by omega), missedLoopState merge (n + 1) (by omega) (by omega), k]
  have actual := (suppressedTail merge {}).valid (n - 4)
  simpa only [missedOwner, missedEvent, missedTag, hi, show ¬ n < 4 by omega, ite_true, ite_false,
    show n - 13 = 0 by omega, show n + 1 - 13 = 0 by omega, settleOne, suppressedTail,
    Nat.not_lt_zero] using actual

private theorem missedReplyStep (merge : OpaqueMerge.State) (n : Nat) (lo : 13 ≤ n) (hi : n < 16) :
    ComposedStep fault (missedState merge n) (settleOne {} (.grant 3) grantPayload (n - 13))
      (missedOwner n) (missedEvent n) (missedTag n)
      (missedState merge (n + 1)) (settleOne {} (.grant 3) grantPayload (n + 1 - 13)) := by
  let s := idleAt merge 4
  have existsGrant : s.fleet.fleet.grants 3 = some startSlot := rfl
  have actual := settleOneEdge fault s {} (.grant 3) grantPayload rfl
    (by intro _ impossible; cases impossible) (by intro missing; cases existsGrant.symm.trans missing)
    rfl rfl rfl rfl (n - 13) (by omega)
  have sample : n = 13 ∨ n = 14 ∨ n = 15 := by omega
  rcases sample with same | same | same <;> subst n <;> exact actual

noncomputable def missedPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix fault 16 where
  state := missedState merge
  sender n := settleOne {} (.grant 3) grantPayload (n - 13)
  owner := missedOwner
  event := missedEvent
  senderEvent := missedTag
  valid n before := by
    if early : n < 4 then
      have original := (configuredStartRecoveryFork merge).1 n early
      simpa only [missedState, missedOwner, missedEvent, missedTag, early, show n ≤ 4 by omega,
        show n + 1 ≤ 4 by omega, show n < 13 by omega, show n - 13 = 0 by omega,
        show n + 1 - 13 = 0 by omega, ite_true, settleOne] using original
    else if repeatStart : n < 13 then exact missedLoopStep merge n (by omega) repeatStart
    else exact missedReplyStep merge n (by omega) before

def recoveryScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.terminal (.submit 2))))
  | 10 => some (.stopFeed architectStopFeed)
  | 14 => some (.senderAccepted (.grant 3))
  | 17 => some (.senderAccepted (.terminal 2))
  | _ => none

def missedTakes (n : Nat) : Bool := !(n == 6 || n == 10 || n == 17)

#print axioms missedPrefix

private theorem releasedAttemptsEnded (merge : OpaqueMerge.State) {id : SessionId} {a : Attempt}
    (found : (world (startReleased merge)).daemon.attempts id = some a) : a.phase = .ended := by
  let s := startStopBuffered merge
  have attempts : (world s).daemon.attempts id =
      if id = 3 then some ⟨key, .architect, .running⟩ else none := by
    change put (put (fun _ => none) 3 (some ⟨key, .architect, .pending⟩)) 3
      (some ⟨key, .architect, .running⟩) id = _
    by_cases same : id = 3 <;> simp [put, same]
  change (world (startStopApplied merge)).daemon.attempts id = some a at found
  by_cases same : id = 3
  · subst id
    have retired := NativeTiming.applyStopExactly s.fleet architectStopFeed 3 ⟨key, .architect, .running⟩ rfl
    have identity : some (⟨key, .architect, .ended⟩ : Attempt) = some a := retired.symm.trans found
    cases Option.some.inj identity
    rfl
  · have blank : (world s).daemon.attempts id = none := by simpa only [same, ite_false] using attempts
    change ((world s).daemon.attempts id).map
      (fun attempt => if NativeTiming.retires architectStopFeed attempt then
        { attempt with phase := .ended } else attempt) = some a at found
    rw [blank] at found
    cases found

noncomputable def recoveringTail (merge : OpaqueMerge.State) : Runner Original where
  state n := StopContinuation.clockSample (startReleased merge) n
  sender _ := grantAndStop grantPayload 6
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n :=
    StopContinuation.unstampedClockTick Original (startReleased merge) n rfl rfl rfl {} rfl rfl rfl
      (fun _ _ found _ running => by cases running.symm.trans (releasedAttemptsEnded merge found)) _

private def finalMissedSender : SenderState := settleOne {} (.grant 3) grantPayload 3

def missedTail (merge : OpaqueMerge.State) : Runner fault where
  state n := idleAt merge (4 + n / 2)
  sender _ := finalMissedSender
  owner _ := .daemon
  event := startRoundLabel
  senderEvent _ := none
  valid n := by
    obtain ⟨skipped, tick⟩ := suppressedStartRound merge (4 + n / 2) finalMissedSender
    by_cases even : n % 2 = 0
    · have same : (n + 1) / 2 = n / 2 := by omega
      simpa only [startRoundLabel, even, ite_true, same, Nat.not_lt_zero, ite_false] using skipped
    · have next : 4 + (n + 1) / 2 = 4 + n / 2 + 1 := by omega
      simpa only [startRoundLabel, even, next, Nat.not_lt_zero, ite_false] using tick

noncomputable def recoveringRun (merge : OpaqueMerge.State) : Runner Original :=
  (recoveringPrefix merge).join (recoveringTail merge) rfl rfl rfl

noncomputable def missedRun (merge : OpaqueMerge.State) : Runner fault :=
  (missedPrefix merge).join (missedTail merge) rfl rfl rfl

theorem missedClockFrame (merge : OpaqueMerge.State) (n : Nat) (after : 4 ≤ n) :
    ∃ clock, (missedRun merge).state n = idleAt merge clock := by
  by_cases prefix : n ≤ 16
  · rw [((missedPrefix merge).joinBefore (missedTail merge) rfl rfl rfl).1 n prefix |>.1]
    by_cases loop : n ≤ 13
    · exact ⟨(n - 4) / 2, missedLoopState merge n after loop⟩
    · exact ⟨4, by
        change missedState merge n = _
        simp only [missedState, show ¬ n ≤ 4 by omega, ite_false, Nat.min_eq_right (by omega)]
        rfl⟩
  · have index : n = 16 + (n - 16) := by omega
    rw [index]
    exact ⟨_, by simp [missedRun, missedTail]⟩

theorem recoveringMatched (merge : OpaqueMerge.State) :
    (∀ n ≤ 4, (recoveringRun merge).state n = (missedRun merge).state n ∧
      (recoveringRun merge).sender n = (missedRun merge).sender n) ∧
    (∀ n < 4, (recoveringRun merge).owner n = (missedRun merge).owner n ∧
      (recoveringRun merge).event n = (missedRun merge).event n ∧
      (recoveringRun merge).senderEvent n = (missedRun merge).senderEvent n) := by
  have good := (recoveringPrefix merge).joinBefore (recoveringTail merge) rfl rfl rfl
  have bad := (missedPrefix merge).joinBefore (missedTail merge) rfl rfl rfl
  constructor
  · intro n early
    obtain ⟨left, leftSender⟩ := good.1 n (by omega)
    obtain ⟨right, rightSender⟩ := bad.1 n (by omega)
    rw [left, leftSender, right, rightSender]
    simp only [recoveringPrefix, recoveringState, missedPrefix, missedState, architectTapeState, early,
      show n ≤ 8 by omega, show n ≤ 6 by omega, show n - 13 = 0 by omega, ite_true, grantAndStop, settleOne]
  · intro n early
    obtain ⟨left, leftEvent, leftSender⟩ := good.2 n (by omega)
    obtain ⟨right, rightEvent, rightSender⟩ := bad.2 n (by omega)
    rw [left, leftEvent, leftSender, right, rightEvent, rightSender]
    simp only [recoveringPrefix, missedPrefix, recoveringOwner, recoveringEvent, recoveringTag, missedOwner,
      missedEvent, missedTag, architectTapeOwner, architectTapeEvent, early, show n < 6 by omega,
      show n < 8 by omega, show n < 13 by omega, ite_true, and_self]

#print axioms recoveringRun
#print axioms missedRun
#print axioms missedClockFrame
#print axioms recoveringMatched

end Engine.V7.Contracts.Proofs.R12a.StartFork
