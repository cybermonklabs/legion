import Engine.Proofs.R12b2.WorkerLaunch

namespace Engine.V7.Proofs.R12b2.WorkerClockControls

open Engine.V6 Contracts TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def heartbeatFault : Rules := { fleet := .restartsWorkerProgressOnHeartbeat }
private def budgetFault : Rules := { fleet := .ignoresSpentWorkerBudget }

private def ticked (s : RuleRunner.State) : RuleRunner.State :=
  let t := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := t, native := s.native.captureFleet s.fleet .tick t }

private theorem clockStep (rules : Rules) {s : RuleRunner.State}
    (configured : s.native.limits = some {}) (gap : s.gap = none) (unattached : s.modeIssue = none)
    (empty : s.native.pendingInput = none) :
    RuleRunner.Step rules s .daemon (.fleet .tick) (ticked s) := by
  have timing : rules.permitsNativeFleet s .tick (ticked s).fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, empty]
  have drain : rules.permitsDrainFleet s .tick (ticked s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have kept : s.keepsMode (ticked s).fleet := by
    intro i atIssue
    rw [unattached] at atIssue
    cases atIssue
  exact .fleet _ (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode kept) gap trivial
    (Or.inr (by simp [TimedFleet.ParentCapacityControls.removedRule])) timing drain

private def dueSample (merge : OpaqueMerge.State) : RuleRunner.State := ticked (WorkerLaunch.runningState merge)

private theorem heartbeat (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (dueSample merge) .agent (.workerClock (.heartbeat 7)) (dueSample merge) ∧
    RuleRunner.Step heartbeatFault (dueSample merge) .agent (.workerClock (.heartbeat 7))
      { dueSample merge with fleet := heartbeatFault.afterWorkerClock (dueSample merge).fleet (.heartbeat 7) } := by
  let s := dueSample merge
  have worker : NativeWorker.Step {} s.native.spent s.native.sessionProvenance s.native.workers s.fleet .agent
      (.heartbeat 7) s.native.workers s.fleet := .heartbeat _ _ 7 key rfl
  exact ⟨.workerClock _ {} rfl worker (by intro i h; cases h),
    .workerClock _ {} rfl worker (by intro i h; cases h)⟩

/-- The worker came from an empty boot and a real activation of its durable
work. A genuine heartbeat at a later clock sample changes only the mutant. -/
theorem bootedHeartbeatFork (merge : OpaqueMerge.State) :
    ∃ before bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      (world before).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      (world before).daemon.clocks 7 = some 0 ∧
      RuleRunner.Step Original before .agent (.workerClock (.heartbeat 7)) before ∧
      RuleRunner.Step heartbeatFault before .agent (.workerClock (.heartbeat 7)) bad ∧
      (world bad).daemon.clocks 7 = some 1 ∧ bad.native.spent = before.native.spent := by
  obtain ⟨boot, _, _, _, _⟩ := WorkerLaunch.runningWorkerFromBoot merge
  exact ⟨dueSample merge, _, .next boot (clockStep Original rfl rfl rfl rfl), rfl, rfl,
    (heartbeat merge).1, (heartbeat merge).2, rfl, rfl⟩

/-- Both arms reach the budget after metering a real worker turn. The selected
fault removes exhaustion but keeps the clock and metering; its first tick
past the bound has the same live worker and an even larger debit. -/
theorem bootedBudgetFork (merge : OpaqueMerge.State) :
    ∃ before ended later : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      (world before).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      before.native.spent 7 = 1 ∧
      RuleRunner.Step Original before .daemon (.workerClock (.exhaust 7)) ended ∧
      (world ended).daemon.attempts 7 = some ⟨key, .worker, .ended⟩ ∧
      (∀ p t, ¬ RuleRunner.Step budgetFault before p (.workerClock (.exhaust 7)) t) ∧
      RuleRunner.Step budgetFault before .daemon (.fleet .tick) later ∧
      later.native.spent 7 = 2 ∧ (world later).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by
  obtain ⟨boot, _, _, _, _⟩ := WorkerLaunch.runningWorkerFromBoot merge
  have exhaust : RuleRunner.Step Original (dueSample merge) .daemon (.workerClock (.exhaust 7)) _ :=
    .workerClock _ {} rfl (.exhaust _ _ 7 key rfl (Nat.le_refl 1)) (by intro i h; cases h)
  refine ⟨dueSample merge, _, ticked (dueSample merge), .next boot (clockStep Original rfl rfl rfl rfl),
    rfl, rfl, exhaust, rfl, ?_, clockStep budgetFault rfl rfl rfl rfl, rfl, rfl⟩
  intro p t step
  cases step
  exact (by assumption : False)

#print axioms bootedHeartbeatFork
#print axioms bootedBudgetFork

end Engine.V7.Proofs.R12b2.WorkerClockControls
