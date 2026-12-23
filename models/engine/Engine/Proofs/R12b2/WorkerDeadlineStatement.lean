import Engine.Contracts

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

/-- The proposed statement changes only the timing of the exact source
opening. Future activity, replacement, and exhaustion still start at n. -/
def RevisedWorkerDeadline {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n id key since, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    (world (r.state n)).daemon.clocks id = some since →
    since + b.workerLimit key.issue ≤ (timed (r.state n)).now →
    (∃ m ≥ n, (b.workerActivity m id ∧ ¬ b.stillWorking m id ∧ ¬ b.keepRunning m id) ∨
      IssueReplaced r m key ∨ b.workerExhausted m id) ∨
    ∃ m obligation, b.sourceCommit m = some (.session id since, key, obligation) ∧
      DutyOpen (r.state (m + 1)) key (.work obligation)) ∧
  (∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerBudget key.issue ≤ b.workerSpent n id →
    ∃ m ≥ n, IssueReplaced r m key ∨
      (b.workerExhausted m id ∧
       (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩)) ∧
  (∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerSpent n id ≤ b.workerSpent (n + 1) id ∧
    ((b.stillWorking n id ∨ b.keepRunning n id) → ¬ b.workerActivity n id ∧
      (world (r.state (n + 1))).daemon.clocks id = (world (r.state n)).daemon.clocks id))

def RevisedDeadlines {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9B r b ∧ DeadlineStable r ∧ RevisedWorkerDeadline r b

/-- A source-opening observation identifies the same attempt, clock stamp,
logical issue/run and obligation. Equal stamps on that attempt/run are
intentionally the same window, not separate deliveries. -/
theorem sourceWindowIdentity (b : Boundary) {m id since obligation id' since' obligation' : Nat}
    {key key' : EscalationKey}
    (here : b.sourceCommit m = some (.session id since, key, obligation))
    (another : b.sourceCommit m = some (.session id' since', key', obligation')) :
    id = id' ∧ since = since' ∧ key = key' ∧ obligation = obligation' := by
  have same := here.symm.trans another
  cases same
  exact ⟨rfl, rfl, rfl, rfl⟩

#print axioms sourceWindowIdentity

end Engine.V7.Proofs.R12b2
