import Engine.Proofs.R12a.GrantTape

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

end Engine.V7.Contracts.Proofs.R12a.StartFork
