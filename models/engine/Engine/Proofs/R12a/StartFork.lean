import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.R12a.StopClock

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
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩⟩ permit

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
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩⟩ permit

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
      simp [NativeDrain.captureQueue, NativeDrain.authors, empty]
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

end Engine.V7.Contracts.Proofs.R12a.StartFork
