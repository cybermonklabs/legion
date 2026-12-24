import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.StopContinuation
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.R12a.FiniteInputs
import Engine.Proofs.R12a.RebootFrame
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a.StartFork

open Engine.V6 TimedFleet RuleRunner

def key : EscalationKey := ⟨0, 0⟩
def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ticket : StartClock := ⟨key, .architect, 1⟩
def fault : Rules := { fleet := .skipsArchitectRecovery }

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
  let next := (retainRecovery s s.fleet.fleet).fleet
  { s with fleet := next, native := s.native.captureFleet s.fleet rebootEvent next }

private theorem rebootStep (rules : Rules) (merge : OpaqueMerge.State) (parent : rules.parent = .original) :
    RuleRunner.Step rules (before merge) .daemon (.fleet rebootEvent) (rebooted merge) := by
  let s := before merge
  let next := (retainRecovery s s.fleet.fleet).fleet
  have drain : rules.permitsDrainFleet s (.base (.engine (.engine .reboot))) next := by
    have cfg : s.native.limits = some {} := rfl
    simp only [Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial)
    trivial trivial)) (by intro _ attached; cases attached) rfl trivial (Or.inl parent) ⟨trivial, trivial⟩ drain

theorem rebootPreservesGrant (merge : OpaqueMerge.State) (rules : Rules)
    (parent : rules.parent = .original) :
    RuleRunner.Step rules (grantLaunchState merge 4) .daemon
      (.fleet (.base (.engine (.engine .reboot))))
      (retainRecovery (grantLaunchState merge 4) (grantLaunchState merge 4).fleet.fleet) := by
  let s := before merge
  let next := (retainRecovery s s.fleet.fleet).fleet
  let d := s.native.drain
  have sameDrain : d.afterFleet s.fleet rebootEvent next = d := by
    apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, addr⟩
    cases kind <;> exact ⟨rfl, rfl⟩
  have metered : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    have blank (id : SessionId) : (world s).daemon.attempts id = none := rfl
    funext id
    simp [NativeTiming.meters, blank]
  have native : s.native.captureFleet s.fleet rebootEvent next = s.native := by
    change { s.native with
      spent := NativeTiming.meters s.fleet s.native.spent s.fleet.now
      drain := d.afterFleet s.fleet rebootEvent next } = s.native
    rw [sameDrain, metered]
  have result := rebootStep rules merge parent
  change RuleRunner.Step rules s .daemon (.fleet rebootEvent)
    { s with fleet := next, native := s.native.captureFleet s.fleet rebootEvent next } at result
  rw [native] at result
  exact result

#print axioms rebootPreservesGrant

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

def idleAt (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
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
  apply NativeDrain.afterFleetUnchanged
  rintro i ⟨kind, id⟩
  refine ⟨?_, ?_⟩
  · cases kind <;> try rfl
    change (if decide (3 = id ∧ key.issue = i ∧ f.starts id = none) &&
        (f.starts id).any (fun q => decide (q.key = key)) then _ else none) = none
    simp [empty]
  · cases kind <;> rfl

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

def startRoundLabel (n : Nat) : RuleRunner.Event :=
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

def architectStop : TerminalRequest := .stop key (.architect 0) 0 3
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

def startSlot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

noncomputable def startReleased (merge : OpaqueMerge.State) : RuleRunner.State :=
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

def grantPayload : ReplyPayload := .grant (.committed ⟨0, 2⟩)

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

theorem recoveringAfterGrant (merge : OpaqueMerge.State) (n : Nat) (past : 4 ≤ n) (inside : n < 19)
    (engine : (recoveringPrefix merge).senderEvent n = none) :
    GrantRecoveryEvent ((recoveringPrefix merge).event n) := by
  have sample : n = 4 ∨ n = 5 ∨ n = 6 ∨ n = 7 ∨ n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨
      n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 := by omega
  rcases sample with h | h | h | h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst n <;> first | trivial | cases engine

theorem missedAfterGrant (merge : OpaqueMerge.State) (n : Nat) (past : 4 ≤ n) (inside : n < 16)
    (engine : (missedPrefix merge).senderEvent n = none) :
    GrantRecoveryEvent ((missedPrefix merge).event n) := by
  by_cases retry : n < 13
  · change GrantRecoveryEvent (missedEvent n)
    simp only [missedEvent, show ¬ n < 4 by omega, retry, ite_false, ite_true, startRoundLabel]
    split <;> trivial
  · have sample : n = 13 ∨ n = 14 ∨ n = 15 := by omega
    rcases sample with h | h | h <;> subst n <;> cases engine

#print axioms recoveringAfterGrant
#print axioms missedAfterGrant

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

theorem releasedAttemptsEnded (merge : OpaqueMerge.State) {id : SessionId} {a : Attempt}
    (found : (world (startReleased merge)).daemon.attempts id = some a) : a.phase = .ended := by
  let s := startStopBuffered merge
  have attempts : (world s).daemon.attempts id =
      if id = 3 then some ⟨key, .architect, .running⟩ else none := by
    change put (put (fun _ => none) 3 (some (⟨key, .architect, .pending⟩ : Attempt))) 3
      (some (⟨key, .architect, .running⟩ : Attempt)) id = _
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
  valid n := by
    simpa only [ite_self] using
      StopContinuation.unstampedClockTick Original (startReleased merge) n rfl rfl rfl {} rfl rfl rfl
        (fun _ _ found _ running => by cases running.symm.trans (releasedAttemptsEnded merge found))
        (grantAndStop grantPayload 6)

def finalMissedSender : SenderState := settleOne {} (.grant 3) grantPayload 3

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
  by_cases early : n ≤ 16
  · unfold missedRun
    rw [(((missedPrefix merge).joinBefore (missedTail merge) rfl rfl rfl).1 n early).1]
    by_cases loop : n ≤ 13
    · exact ⟨(n - 4) / 2, missedLoopState merge n after loop⟩
    · exact ⟨4, by
        change missedState merge n = _
        simp only [missedState, show ¬ n ≤ 4 by omega, ite_false]
        rw [Nat.min_eq_right (show 13 ≤ n by omega)] <;> rfl⟩
  · have index : n = 16 + (n - 16) := by omega
    rw [index]
    exact ⟨4 + (n - 16) / 2, by simp [missedRun, missedTail]⟩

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
    unfold recoveringRun missedRun
    rw [left, leftSender, right, rightSender]
    simp only [recoveringPrefix, recoveringState, missedPrefix, missedState, architectTapeState, early,
      show n ≤ 8 by omega, show n ≤ 6 by omega, show n - 13 = 0 by omega, ite_true, grantAndStop, settleOne, and_self]
  · intro n early
    obtain ⟨left, leftEvent, leftSender⟩ := good.2 n (by omega)
    obtain ⟨right, rightEvent, rightSender⟩ := bad.2 n (by omega)
    unfold recoveringRun missedRun
    rw [left, leftEvent, leftSender, right, rightEvent, rightSender]
    simp only [recoveringPrefix, missedPrefix, recoveringOwner, recoveringEvent, recoveringTag, missedOwner,
      missedEvent, missedTag, architectTapeOwner, architectTapeEvent, early, show n < 6 by omega,
      show n < 8 by omega, show n < 13 by omega, ite_true, and_self]

#print axioms recoveringRun
#print axioms missedRun
#print axioms missedClockFrame
#print axioms recoveringMatched

theorem recoveringNeverReleasing (merge : OpaqueMerge.State) (n episode : Nat) :
    (fleet ((recoveringPrefix merge).state n)).release ≠ .active episode := by
  intro active
  change (fleet (recoveringState merge n)).release = .active episode at active
  by_cases settled : 13 ≤ n
  · rw [recoveringReleased merge n settled] at active
    cases active
  · rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | omega | cases active

theorem missedNeverReleasing (merge : OpaqueMerge.State) (n episode : Nat) :
    (fleet ((missedPrefix merge).state n)).release ≠ .active episode := by
  intro active
  change (fleet (missedState merge n)).release = .active episode at active
  unfold missedState at active
  split at active
  · rcases n with _ | _ | _ | _ | _ | n <;> first | omega | cases active
  · cases active

theorem recoveringCarry (merge : OpaqueMerge.State) : (recoveringPrefix merge).ReleaseCarry :=
  fun n _ episode active _ => (recoveringNeverReleasing merge n episode active).elim

theorem missedCarry (merge : OpaqueMerge.State) : (missedPrefix merge).ReleaseCarry :=
  fun n _ episode active _ => (missedNeverReleasing merge n episode active).elim

#print axioms recoveringNeverReleasing
#print axioms missedNeverReleasing

#print axioms recoveringCarry
#print axioms missedCarry

def missedAt (n : Nat) : Option Input := if missedTakes n then recoveryScript n else none

def recoveringInput : InputTrace := FiniteInputs.input recoveryScript {}
def missedInput : InputTrace := FairContinuation.sampleScript recoveryScript missedTakes {}

theorem keepsMandatory (n : Nat) (entry : Input) (listed : recoveryScript n = some entry)
    (mandatory : ¬ ResponseInput entry) : missedTakes n = true := by
  by_cases suppressed : n = 6 ∨ n = 10 ∨ n = 17
  · rcases suppressed with rfl | rfl | rfl <;> cases listed <;> exact (mandatory trivial).elim
  · simp [missedTakes, show n ≠ 6 by omega, show n ≠ 10 by omega, show n ≠ 17 by omega]

local macro "check_start_wire_fields" : tactic =>
  `(tactic| simp [nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    Input.isNativeIntake, DispatchCommand, recoveryScript, missedAt, missedTakes, FiniteInputs.launchVerdictLabel] <;>
    first | (intro entry typed same; subst entry <;> exact typed) | exact ⟨6, by decide, rfl⟩)

private def RecoveringPoint (n : Nat) : Prop :=
  FiniteInputs.WirePoint recoveryScript n (recoveringOwner n) (recoveringEvent n) (recoveringTag n)

local macro "check_recovering_wire" : tactic =>
  `(tactic| (simp [RecoveringPoint, recoveringOwner, recoveringEvent, recoveringTag, architectTapeOwner,
    architectTapeEvent, grantLaunchOwner, FiniteInputs.launchEventEq, grantAndStopOwner, grantAndStopEvent,
    grantAndStopTag, SenderOwner]; constructor <;> check_start_wire_fields))

set_option linter.unusedSimpArgs false in
private theorem recoveringLaunchWire (n : Nat) (early : n < 8) : RecoveringPoint n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals check_recovering_wire

set_option linter.unusedSimpArgs false in
private theorem recoveringStopWire (n : Nat) (early : n < 5) : RecoveringPoint (n + 8) := by
  rcases n with _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals check_recovering_wire

set_option linter.unusedSimpArgs false in
private theorem recoveringReplyWire (n : Nat) (early : n < 6) : RecoveringPoint (n + 13) := by
  rcases n with _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals check_recovering_wire

private theorem recoveringWire (n : Nat) (early : n < 19) : RecoveringPoint n := by
  by_cases launch : n < 8
  · exact recoveringLaunchWire n launch
  by_cases stop : n < 13
  · have atN : n = n - 8 + 8 := by omega
    rw [atN]
    exact recoveringStopWire _ (by omega)
  · have atN : n = n - 13 + 13 := by omega
    rw [atN]
    exact recoveringReplyWire _ (by omega)

private def MissedPoint (n : Nat) : Prop :=
  FiniteInputs.WirePoint missedAt n (missedOwner n) (missedEvent n) (missedTag n)

local macro "normalize_missed_wire" : tactic =>
  `(tactic| simp [MissedPoint, missedOwner, missedEvent, missedTag, startRoundLabel, grantLaunchOwner,
    FiniteInputs.launchEventEq, settleOnePart, settleOneEvent, settleOneTag, SenderOwner])

local macro "check_missed_wire" : tactic =>
  `(tactic| (normalize_missed_wire; constructor <;> check_start_wire_fields))

set_option linter.unusedSimpArgs false in
private theorem missedEarlyWire (n : Nat) (early : n < 8) : MissedPoint n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals check_missed_wire

set_option linter.unusedSimpArgs false in
private theorem missedLateWire (n : Nat) (early : n < 8) : MissedPoint (n + 8) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals check_missed_wire

private theorem missedWire (n : Nat) (early : n < 16) : MissedPoint n := by
  by_cases near : n < 8
  · exact missedEarlyWire n near
  · have atN : n = n - 8 + 8 := by omega
    rw [atN]
    exact missedLateWire _ (by omega)

private theorem recoveryScriptLate {n : Nat} (late : 18 ≤ n) : recoveryScript n = none := by
  rw [show n = (n - 18) + 18 by omega]
  rfl

private theorem missedAtLate {n : Nat} (late : 16 ≤ n) : missedAt n = none := by
  by_cases silent : 18 ≤ n
  · simp [missedAt, recoveryScriptLate silent]
  · have left : n = 16 ∨ n = 17 := by omega
    rcases left with rfl | rfl <;> rfl

theorem recoveringWirePoint (merge : OpaqueMerge.State) (n : Nat) :
    FiniteInputs.WirePoint recoveryScript n ((recoveringRun merge).owner n)
      ((recoveringRun merge).event n) ((recoveringRun merge).senderEvent n) := by
  by_cases early : n < 19
  · obtain ⟨part, label, sender⟩ := ((recoveringPrefix merge).joinBefore (recoveringTail merge) rfl rfl rfl).2 n early
    unfold recoveringRun
    rw [part, label, sender]
    exact recoveringWire n early
  · obtain ⟨k, rfl⟩ : ∃ k, n = 19 + k := ⟨n - 19, by omega⟩
    simpa [recoveringRun, recoveringTail] using
      FiniteInputs.tickPoint recoveryScript (n := 19 + k) (recoveryScriptLate (by omega))

theorem missedWirePoint (merge : OpaqueMerge.State) (n : Nat) :
    FiniteInputs.WirePoint missedAt n ((missedRun merge).owner n)
      ((missedRun merge).event n) ((missedRun merge).senderEvent n) := by
  by_cases early : n < 16
  · obtain ⟨part, label, sender⟩ := ((missedPrefix merge).joinBefore (missedTail merge) rfl rfl rfl).2 n early
    unfold missedRun
    rw [part, label, sender]
    exact missedWire n early
  · obtain ⟨k, rfl⟩ : ∃ k, n = 16 + k := ⟨n - 16, by omega⟩
    have silent : missedAt (16 + k) = none := missedAtLate (by omega)
    by_cases even : k % 2 = 0
    · have point : FiniteInputs.WirePoint missedAt (16 + k) .daemon (.fleet (.start key 3)) none := by
        constructor <;> simp [silent, nativeInputAt, timedEvent, RuleRunner.Event.capturedFleet]
      simpa [missedRun, missedTail, startRoundLabel, even] using point
    · simpa [missedRun, missedTail, startRoundLabel, even] using FiniteInputs.tickPoint missedAt silent

theorem recoveringFits (merge : OpaqueMerge.State) : FitsInputs (recoveringRun merge) recoveringInput :=
  FiniteInputs.wireFits _ _ _ rfl (recoveringWirePoint merge)

theorem missedFits (merge : OpaqueMerge.State) : FitsInputs (missedRun merge) missedInput :=
  FiniteInputs.maskedWireFits _ _ _ _ rfl keepsMandatory (missedWirePoint merge)

#print axioms keepsMandatory
#print axioms recoveringWirePoint
#print axioms missedWirePoint
#print axioms recoveringFits
#print axioms missedFits

private theorem offeredOn {rules : Rules} (r : Runner rules) (b : Boundary) (merge : OpaqueMerge.State)
    {n clock : Nat} (frame : r.state n = idleAt merge clock) : OfferedStart r b n key := by
  unfold OfferedStart
  rw [frame]
  have noWait : ¬ (world (idleAt merge clock)).openPersonWait key := by
    rintro ⟨_, _, missing, _⟩
    cases missing
  refine ⟨⟨⟨issue, startSlot, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl, noWait,
      Or.inr ⟨_, rfl⟩⟩, noArchitect merge, ⟨issue, rfl, rfl, rfl, rfl, rfl⟩⟩,
    ⟨0, rfl⟩, Nat.zero_le _, issue, rfl, rfl, ?_⟩
  intro id a missing
  cases missing

theorem recoveringOffered (merge : OpaqueMerge.State) (b : Boundary) :
    OfferedStart (recoveringRun merge) b 4 key :=
  offeredOn _ b merge (clock := 0) rfl

theorem missedOffered (merge : OpaqueMerge.State) (b : Boundary) :
    OfferedStart (missedRun merge) b 4 key :=
  offeredOn _ b merge (clock := 0) rfl

theorem recoveringSent (merge : OpaqueMerge.State) : StartSent (recoveringRun merge) 5 3 key :=
  ⟨rfl, rfl, rfl⟩

theorem recoveringOutcome (merge : OpaqueMerge.State) (b : Boundary) : SentArchitect (recoveringRun merge) b 4 key :=
  ⟨4, Nat.le_refl _, 3, ticket, rfl, rfl,
    ⟨⟨rfl, rfl, rfl⟩, Or.inl ⟨rfl, recoveringOffered merge b⟩⟩,
    5, by decide, recoveringSent merge⟩

theorem missedOutcomeOfFrame {r : Runner fault} (merge : OpaqueMerge.State) (b : Boundary)
    (initial : r.state 4 = idleAt merge 0)
    (later : ∀ n ≥ 4, ∃ clock snapshot, r.state n = setRecovery (idleAt merge clock) snapshot) :
    MissedOwedStart r b 4 key := by
  refine ⟨offeredOn r b merge initial, ?_⟩
  intro m after
  obtain ⟨clock, _, frame⟩ := later m after
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rw [frame]; exact ⟨0, rfl⟩
  · rintro ⟨row, found, replaced⟩
    rw [frame] at found
    have same : issue = row := Option.some.inj found
    subst row
    rcases replaced with closed | ⟨stop, stopped, _⟩ | changed
    · cases closed
    · cases stopped
    · exact changed rfl
  · rintro ⟨id, ask, absent, _⟩
    rw [frame] at absent
    cases absent
  · intro x y first current
    rw [initial] at first
    rw [frame] at current
    have xIs : issue = x := Option.some.inj first
    have yIs : issue = y := Option.some.inj current
    exact congrArg Issue.modeEpoch (xIs.symm.trans yIs)
  · rintro ⟨id, wrote, _, _, submitted⟩
    have written := submitted.1.2.1
    obtain ⟨_, _, frameAfter⟩ := later (m + 1) (by omega)
    rw [frameAfter] at written
    cases written

private theorem missedAvailability {r : Runner fault} (merge : OpaqueMerge.State) (b : Boundary)
    (later : ∀ n ≥ 4, ∃ clock snapshot, r.state n = setRecovery (idleAt merge clock) snapshot) :
    JointLaunchAvailability r b (.architect key) := by
  intro first recurrent k late
  obtain ⟨m, past, runnable⟩ := recurrent (max k 4) (by omega)
  obtain ⟨_, _, frame⟩ := later m (by omega)
  refine ⟨m, by omega, runnable, ?_, ?_⟩
  · intro cursor found; rw [frame] at found; cases found
  · rw [frame]; intro crashed; cases crashed

theorem missedBreaksR9AOfFrame {r : Runner fault} (merge : OpaqueMerge.State) (b : Boundary)
    (initial : r.state 4 = idleAt merge 0)
    (later : ∀ n ≥ 4, ∃ clock snapshot, r.state n = setRecovery (idleAt merge clock) snapshot) :
    ¬ r9A r b := by
  intro progress
  have missed := missedOutcomeOfFrame merge b initial later
  obtain ⟨m, after, arrived⟩ := progress.1.1 4 key missed.1 (missedAvailability merge b later)
  obtain ⟨_, unchanged, noWait, sameEpoch, noStart⟩ := missed.2 m after
  rcases arrived with started | replaced | waiting | paused | ⟨x, y, first, later, different⟩
  · exact noStart started
  · exact unchanged replaced
  · obtain ⟨_, _, frame⟩ := later m after
    obtain ⟨_, _, absent, _⟩ := waiting
    rw [frame] at absent
    cases absent
  · obtain ⟨episode, active⟩ := paused
    have impossible := (active m (Nat.le_refl _)).1
    obtain ⟨_, _, frame⟩ := later m after
    rw [frame] at impossible
    cases impossible
  · exact different (sameEpoch x y first later)

theorem missedOutcome (merge : OpaqueMerge.State) (b : Boundary) : MissedOwedStart (missedRun merge) b 4 key :=
  missedOutcomeOfFrame merge b rfl fun n h => by
    obtain ⟨clock, exactFrame⟩ := missedClockFrame merge n h
    exact ⟨clock, none, exactFrame⟩

theorem missedBreaksR9A (merge : OpaqueMerge.State) (b : Boundary) : ¬ r9A (missedRun merge) b :=
  missedBreaksR9AOfFrame merge b rfl fun n h => by
    obtain ⟨clock, exactFrame⟩ := missedClockFrame merge n h
    exact ⟨clock, none, exactFrame⟩

#print axioms missedOutcomeOfFrame
#print axioms missedBreaksR9AOfFrame

#print axioms recoveringOutcome
#print axioms missedOutcome
#print axioms missedBreaksR9A

theorem recoveryReadyIndex {n id : Nat} (listed : recoveryScript n = some (.ready id)) :
    n = 6 ∧ id = 3 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases listed <;> exact ⟨rfl, rfl⟩

theorem recoveryStopIndex {n : Nat} {stop : StopReceipt}
    (listed : recoveryScript n = some (.stopFeed stop)) : n = 10 ∧ stop = architectStopFeed := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases listed <;> exact ⟨rfl, rfl⟩

theorem recoveryReplyIndex {n : Nat} {req : RequestRef}
    (listed : recoveryScript n = some (.senderAccepted req)) :
    (n = 14 ∧ req = .grant 3) ∨ (n = 17 ∧ req = .terminal 2) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases listed <;> first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr ⟨rfl, rfl⟩

theorem recoveryNoDuty {n : Nat} {duty : DutyId} {attempt : SessionId} :
    recoveryScript n ≠ some (.dutyTaken duty attempt) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    intro arrived <;> cases arrived

#print axioms recoveryReadyIndex
#print axioms recoveryStopIndex
#print axioms recoveryReplyIndex
#print axioms recoveryNoDuty

private theorem recoveryStopCommitted (merge : OpaqueMerge.State) :
    NewStop (recoveringRun merge) 9 architectStopFeed :=
  ⟨rfl, issue, issue.withStop key (.architect 0), rfl, rfl, rfl, (by intro impossible; cases impossible), rfl, rfl⟩

private theorem recoveringAt (n : Nat) : recoveringInput.at n = recoveryScript n :=
  FiniteInputs.atInput _ _ _

private theorem missedInputAt (n : Nat) : missedInput.at n = missedAt n :=
  FairContinuation.atSampleScript _ _ _ _

private theorem missedReadsScript {n : Nat} {entry : Input} (read : missedInput.at n = some entry) :
    recoveryScript n = some entry := by
  rw [missedInputAt] at read
  unfold missedAt at read
  split at read
  · exact read
  · cases read

private theorem readIfTaken (n : Nat) (takes : missedTakes n = true) : missedInput.at n = recoveringInput.at n := by
  rw [missedInputAt, recoveringAt]
  simp only [missedAt, takes, ite_true]

theorem recoveringCausal (merge : OpaqueMerge.State) : CausalInputs (recoveringRun merge) recoveringInput := by
  have fit := recoveringFits merge
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id received
    have listed := (recoveringAt n).symm.trans ((fit.2.1 n id).mpr received)
    obtain ⟨rfl, rfl⟩ := recoveryReadyIndex listed
    exact ⟨5, by decide, key, recoveringSent merge⟩
  · intro n stop received
    have listed := (recoveringAt n).symm.trans ((fit.2.2.1 n stop).mpr received)
    obtain ⟨rfl, rfl⟩ := recoveryStopIndex listed
    exact ⟨9, by decide, recoveryStopCommitted merge⟩
  · intro n req arrived
    rcases recoveryReplyIndex ((recoveringAt n).symm.trans arrived) with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨4, by decide, by intro absent; cases absent⟩
    · exact ⟨10, by decide, by intro absent; cases absent⟩

theorem missedCausal (merge : OpaqueMerge.State) : CausalInputs (missedRun merge) missedInput := by
  have fit := missedFits merge
  refine ⟨fit, ?_, ?_, ?_⟩
  · intro n id received
    have arrived := (fit.2.1 n id).mpr received
    obtain ⟨rfl, rfl⟩ := recoveryReadyIndex (missedReadsScript arrived)
    cases arrived
  · intro n stop received
    have arrived := (fit.2.2.1 n stop).mpr received
    obtain ⟨rfl, rfl⟩ := recoveryStopIndex (missedReadsScript arrived)
    cases arrived
  · intro n req arrived
    rcases recoveryReplyIndex (missedReadsScript arrived) with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨4, by decide, by intro absent; cases absent⟩
    · cases arrived

private theorem missedNeverSent (merge : OpaqueMerge.State) {n id : Nat} {k : EscalationKey}
    (sent : StartSent (missedRun merge) n id k) : False := by
  have receipt := sent.2.1
  by_cases after : 4 ≤ n + 1
  · obtain ⟨_, frame⟩ := missedClockFrame merge (n + 1) after
    rw [frame] at receipt
    cases receipt
  · rcases n with _ | _ | _ | n
    all_goals first | cases receipt | omega

private theorem missedNeverStopped (merge : OpaqueMerge.State) {n : Nat}
    (stop : NewStop (missedRun merge) n architectStopFeed) : False := by
  obtain ⟨_, _, row, _, found, _, _, stopped, _⟩ := stop
  by_cases after : 4 ≤ n + 1
  · obtain ⟨_, frame⟩ := missedClockFrame merge (n + 1) after
    rw [frame] at found
    cases Option.some.inj (show some issue = some row from found)
    cases stopped
  · rcases n with _ | _ | _ | n
    all_goals first | omega | (cases Option.some.inj found; cases stopped)

private theorem missedNeverTerminalReply (merge : OpaqueMerge.State) (n : Nat) :
    DurableReply ((missedRun merge).state n) (.terminal 2) = none := by
  by_cases after : 4 ≤ n
  · obtain ⟨_, frame⟩ := missedClockFrame merge n after
    rw [frame]
    rfl
  · rcases n with _ | _ | _ | _ | n <;> first | rfl | omega

theorem recoveryCausalArrivals (merge : OpaqueMerge.State) :
    CausalArrivals (recoveringRun merge) (missedRun merge) recoveringInput missedInput := by
  have reply {n : Nat} {req : RequestRef} (arrived : recoveringInput.at n = some (.senderAccepted req)) :
      (∃ m ≤ n, DurableReply ((missedRun merge).state m) req ≠ none) →
      missedInput.at n = recoveringInput.at n := by
    intro ⟨m, _, recorded⟩
    rcases recoveryReplyIndex ((recoveringAt n).symm.trans arrived) with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact readIfTaken 14 rfl
    · exact (recorded (missedNeverTerminalReply merge m)).elim
  have back {n : Nat} {entry : Input} (arrived : missedInput.at n = some entry) :
      recoveringInput.at n = missedInput.at n :=
    (recoveringAt n).trans ((missedReadsScript arrived).trans arrived.symm)
  refine ⟨?_, ?_, fun _ _ => reply, ?_, ?_, ?_, ?_, ?_⟩
  · rintro n id _ ⟨m, _, k, sent⟩
    exact (missedNeverSent merge sent).elim
  · exact fun _ _ arrived _ => back arrived
  · exact fun _ _ arrived _ => back arrived
  · rintro n stop arrived ⟨m, _, recorded⟩
    obtain ⟨rfl, rfl⟩ := recoveryStopIndex ((recoveringAt n).symm.trans arrived)
    exact (missedNeverStopped merge recorded).elim
  · exact fun _ _ arrived _ => back arrived
  · exact fun n _ _ arrived _ => (recoveryNoDuty ((recoveringAt n).symm.trans arrived)).elim
  · exact fun _ _ _ arrived _ => back arrived

theorem recoveringMatchedArrivals : MatchedArrivals recoveringInput missedInput 4 true := by
  apply FairContinuation.sampleScriptMatches
  · intro n early
    simp [missedTakes, show n ≠ 6 by omega, show n ≠ 10 by omega, show n ≠ 17 by omega]
  · intro n entry listed required
    exact (keepsMandatory n entry listed required).symm

#print axioms recoveringCausal
#print axioms missedCausal
#print axioms recoveryCausalArrivals
#print axioms recoveringMatchedArrivals

end Engine.V7.Contracts.Proofs.R12a.StartFork
