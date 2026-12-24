import Engine.Proofs.R12b2.WorkerMeter
import Engine.Proofs.R9.QuietSample

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

/-- The worker-source edge records both the exact clock window and the
open obligation in the same successor state. -/
theorem workerSourceOpensDuty {rules : Rules} (r : Runner rules) (input : InputTrace)
    {n attempt since owed : Nat} (taken : r.event n = .workerDueSource (.commit attempt since owed)) :
    ∃ key, (world (r.state n)).daemon.attempts attempt = some ⟨key, .worker, .running⟩ ∧
      (project r input).sourceCommit n = some (.session attempt since, key, owed) ∧
      DutyOpen (r.state (n + 1)) key (.work owed) := by
  have step := (r.nativeStepAt n _ taken (by intro _ impossible; cases impossible)).workerDueEffect
  obtain ⟨_, key, emitted, running, _, _⟩ := step.commitExactly
  obtain ⟨actual, emitted', seen, _, obligation, undecided⟩ := step.committed
  have same : key = actual := Option.some.inj (emitted.symm.trans emitted')
  subst actual
  exact ⟨key, running, (projectedRunningWorkerSource r input n _ attempt since owed key taken seen).1,
    ⟨_, obligation, rfl, undecided⟩⟩

/-- At an exact exhaustion edge for the live worker, the spent-budget
conclusion can use that sample without relating any other attempt. -/
theorem workerExhaustionFinishes {rules : Rules} (r : Runner rules) (input : InputTrace)
    {n id : Nat} {key : EscalationKey}
    (running : (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (exhausted : (project r input).workerExhausted n id) :
    (world (r.state (n + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩ := by
  obtain ⟨actual, _, _, found, ended⟩ := exhausted
  have same : key = actual := congrArg Attempt.key (Option.some.inj (running.symm.trans found))
  subst actual
  exact ended

/-- If the exact source remains serviceable, Dispatch fairness supplies
the commit, not merely the daemon's due marker. -/
theorem workerSourceOfRecurringOffer {rules : Rules} (r : Runner rules) (input : InputTrace)
    (fair : Temporal r) {n id since : Nat} {key : EscalationKey}
    (offered : ∀ k ≥ n, ∃ m ≥ k, ∃ owed t,
      RuleRunner.Step (r.policy m) (r.state m) .dispatch (.workerDueSource (.commit id since owed)) t ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.workerDueSource (.commit id since owed)))
    (stillExact : ∀ m ≥ n, (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .running⟩) :
    ∃ m ≥ n, ∃ owed, (project r input).sourceCommit m = some (.session id since, key, owed) ∧
      DutyOpen (r.state (m + 1)) key (.work owed) := by
  obtain ⟨m, later, _, owed, label⟩ := fair.2.1.2.2.2.1 id since n (by
    intro k early
    obtain ⟨m, later, owed, t, step, urgent⟩ := offered k early
    exact ⟨m, later, _, t, ⟨owed, rfl⟩, step, urgent⟩)
  obtain ⟨actual, running, source, opened⟩ := workerSourceOpensDuty r input label
  have same : key = actual := congrArg Attempt.key (Option.some.inj ((stillExact m later).symm.trans running))
  subst actual
  exact ⟨m, later, owed, source, opened⟩

#print axioms workerSourceOfRecurringOffer

/-- Fairness discharges a spent worker that remains serviceable arbitrarily
late. Retirement and other ways to lose eligibility need separate evidence. -/
theorem workerExhaustionOfRecurringOffer {rules : Rules} (r : Runner rules) (input : InputTrace)
    (fair : Temporal r) {n id : Nat} {key : EscalationKey}
    (offered : ∀ k ≥ n, ∃ m ≥ k, ∃ t,
      RuleRunner.Step (r.policy m) (r.state m) .daemon (.workerClock (.exhaust id)) t ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.workerClock (.exhaust id)))
    (stillExact : ∀ m ≥ n, (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (fresh : ∀ m ≥ n, (r.state m).native.workers.exhausted id = none) :
    ∃ m ≥ n, (project r input).workerExhausted m id ∧
      (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩ := by
  obtain ⟨m, later, _, label⟩ := fair.1.2.2.2.2.2.2.2.1 id n (by
    intro k early
    obtain ⟨m, later, t, step, urgent⟩ := offered k early
    exact ⟨m, later, _, t, rfl, step, urgent⟩)
  have exhausted := projectedAutonomousWorkerExhaustion r input m id label (fresh m later)
  exact ⟨m, later, exhausted, workerExhaustionFinishes r input (stillExact m later) exhausted⟩

private theorem originalExhaustionOffer (s : RuleRunner.State) (limits : NativeTiming.Limits) (id : Nat)
    (key : EscalationKey) (configured : s.native.limits = some limits)
    (running : (world s).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (budget : limits.workerBudget key.issue ≤ s.native.spent id)
    (mode : s.keepsMode s.fleet) (quiet : s.native.pendingInput = none) :
    ∃ t, RuleRunner.Step Original s .daemon (.workerClock (.exhaust id)) t ∧
      RuleRunner.NativeUrgency.permits Original s (.workerClock (.exhaust id)) := by
  have keep : s.keepsMode (NativeWorker.endAttempt s.fleet id key) := by
    intro issue attached
    exact mode issue attached
  have normal : Original.allowsNormal s.native := by
    unfold RuleRunner.Rules.allowsNormal
    rw [quiet]
    trivial
  exact ⟨_, .workerClock s limits configured (.exhaust _ _ id key running budget) keep, Or.inr (Or.inl normal)⟩

private theorem spendNeverDecreases (r : Runner Original) (id : Nat) {n m : Nat} (later : n ≤ m) :
    (r.state n).native.spent id ≤ (r.state m).native.spent id := by
  induction later with
  | refl => exact Nat.le_refl _
  | @step k _ ih => exact Nat.le_trans ih (workerSpentNondecreasing r k id)

/-- If no edge ends a spent worker, its autonomous handler stays available
at quiet samples. Fairness must then take that exact handler. -/
theorem persistentSpentWorkerExhausts (r : Runner Original) (input : InputTrace)
    (fair : Temporal r) {n id : Nat} {key : EscalationKey} {limits : NativeTiming.Limits}
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (budget : limits.workerBudget key.issue ≤ (r.state n).native.spent id)
    (running : ∀ k ≥ n, (world (r.state k)).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (mode : ∀ k ≥ n, (r.state k).keepsMode (r.state k).fleet)
    (fresh : ∀ k ≥ n, (r.state k).native.workers.exhausted id = none) :
    ∃ m ≥ n, (project r input).workerExhausted m id ∧
      (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩ := by
  apply workerExhaustionOfRecurringOffer r input fair _ running fresh
  intro k later
  obtain ⟨m, after, quiet⟩ := Contracts.Proofs.R9.nextQuietSample r limits k configured
  have past := Nat.le_trans later after
  have spend := Nat.le_trans budget (spendNeverDecreases r id past)
  obtain ⟨t, step, urgent⟩ := originalExhaustionOffer (r.state m) limits id key (configured m)
    (running m past) spend (mode m past) quiet
  exact ⟨m, after, t, step, urgent⟩

#print axioms persistentSpentWorkerExhausts

#print axioms workerExhaustionOfRecurringOffer

#print axioms workerSourceOpensDuty
#print axioms workerExhaustionFinishes

end Engine.V7.Proofs.R12b2
