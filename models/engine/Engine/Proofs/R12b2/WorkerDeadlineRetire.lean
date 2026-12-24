import Engine.Proofs.R12b2.WorkerDeadlineStatement

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

/-- Mode retirement itself records neither budget exhaustion nor logical
issue replacement. The following finite frame does not assert reachability. -/
theorem staleWorkerCanRetire {s : RuleRunner.State} {id : SessionId} {key : EscalationKey} {row : Issue}
    (running : (world s).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (current : (world s).dispatch.issues key.issue = some row)
    (stale : s.staleNativeIncumbent id ⟨key, .worker, .running⟩) :
    ∃ t, RuleRunner.Step Original s .daemon (.retireOlder id) t ∧
      (world t).daemon.attempts id = some ⟨key, .worker, .ended⟩ ∧
      t.native = s.native ∧ (world t).dispatch = (world s).dispatch := by
  let t : RuleRunner.State := { s with fleet := NativeTiming.retireOlder s.fleet id ⟨key, .worker, .running⟩ }
  have step : RuleRunner.Step Original s .daemon (.retireOlder id) t :=
    .retireOlder _ _ _ _ running current (Or.inr stale) (by decide : AttemptPhase.running ≠ .ended)
  have frame := step.runningRetirementFrame running rfl
  exact ⟨t, step, frame.1, frame.2.2.2.1, frame.2.2.2.2.2.2.1⟩

def SpentBudgetProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerBudget key.issue ≤ b.workerSpent n id →
    ∃ m ≥ n, IssueReplaced r m key ∨
      (b.workerExhausted m id ∧
       (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩)

theorem spentBudgetClause {rules : Rules} (r : Runner rules) (b : Boundary) :
    CombinedWorkerDeadline r b → SpentBudgetProgress r b :=
  fun deadline => deadline.2.1

/-- To refute spent-budget progress, a trace needs a real retirement event
and an unchanged issue thereafter, not just the existence of a stale stamp. -/
theorem spentModeRetirementMissesBudget {rules : Rules} (r : Runner rules) (input : InputTrace)
    {n id : Nat} {key : EscalationKey}
    (running : (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩)
    (spent : (project r input).workerBudget key.issue ≤ (project r input).workerSpent n id)
    (taken : r.event n = .retireOlder id)
    (neverReplaced : ∀ m ≥ n, ¬ IssueReplaced r m key)
    (ended : ∀ m > n, (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .ended⟩) :
    ¬ SpentBudgetProgress r (project r input) := by
  intro budget
  obtain ⟨m, later, replaced | ⟨⟨actual, fresh, recorded, live, _⟩, _⟩⟩ := budget n id key running spent
  · exact neverReplaced m later replaced
  · by_cases same : m = n
    · subst m
      have step := r.nativeStepAt n _ taken (by intro _ impossible; cases impossible)
      have frame := step.runningRetirementFrame running rfl
      rw [frame.2.2.2.1, fresh] at recorded
      cases recorded
    · have eq := (ended m (Nat.lt_of_le_of_ne later (Ne.symm same))).symm.trans live
      cases eq

#print axioms staleWorkerCanRetire
#print axioms spentModeRetirementMissesBudget

end Engine.V7.Proofs.R12b2
