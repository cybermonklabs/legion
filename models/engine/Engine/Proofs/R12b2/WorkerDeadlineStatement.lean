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

/-- The daemon records receipt of the ordinary end. Distinct terminal,
retire, timeout and autonomous exhaustion edges cannot supply this label. -/
def OrdinaryWorkerEnd {rules : Rules} (r : Runner rules) (b : Boundary) (m id : Nat)
    (key : EscalationKey) (since : Nat) : Prop :=
  (r.event m).capturedFleet = some (.base (.engine (.engine (.attemptEnded id)))) ∧
  r.owner m = .daemon ∧
  (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
  (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩ ∧
  (world (r.state m)).daemon.clocks id = some since ∧
  (world (r.state (m + 1))).daemon.clocks id = (world (r.state m)).daemon.clocks id ∧
  b.workerSpent m id < b.workerBudget key.issue

def DueWorkerProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n id key since, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    (world (r.state n)).daemon.clocks id = some since →
    since + b.workerLimit key.issue ≤ (timed (r.state n)).now →
    (∃ m ≥ n, (b.workerActivity m id ∧ ¬ b.stillWorking m id ∧ ¬ b.keepRunning m id) ∨
      IssueReplaced r m key ∨ b.workerExhausted m id ∨ OrdinaryWorkerEnd r b m id key since) ∨
    ∃ m obligation, b.sourceCommit m = some (.session id since, key, obligation) ∧
      DutyOpen (r.state (m + 1)) key (.work obligation)

def SpentBudgetProgress {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerBudget key.issue ≤ b.workerSpent n id →
    ∃ m ≥ n, IssueReplaced r m key ∨
      (b.workerExhausted m id ∧
       (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩)

def WorkerMeterAndClockStable {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerSpent n id ≤ b.workerSpent (n + 1) id ∧
    ((b.stillWorking n id ∨ b.keepRunning n id) → ¬ b.workerActivity n id ∧
      (world (r.state (n + 1))).daemon.clocks id = (world (r.state n)).daemon.clocks id)

def CombinedWorkerDeadline {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  DueWorkerProgress r b ∧ SpentBudgetProgress r b ∧ WorkerMeterAndClockStable r b

/-- Credit only the stale-attempt retirement transition of this live worker. -/
def StaleWorkerRetirement {rules : Rules} (r : Runner rules) (m id : Nat) (key : EscalationKey) : Prop :=
  r.event m = .retireOlder id ∧
  (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .running⟩ ∧
  (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩

def DueWorkerWithRetirement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n id key since, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    (world (r.state n)).daemon.clocks id = some since →
    since + b.workerLimit key.issue ≤ (timed (r.state n)).now →
    (∃ m ≥ n, (b.workerActivity m id ∧ ¬ b.stillWorking m id ∧ ¬ b.keepRunning m id) ∨
      IssueReplaced r m key ∨ b.workerExhausted m id ∨ OrdinaryWorkerEnd r b m id key since ∨
      StaleWorkerRetirement r m id key) ∨
    ∃ m obligation, b.sourceCommit m = some (.session id since, key, obligation) ∧
      DutyOpen (r.state (m + 1)) key (.work obligation)

def SpentBudgetWithRetirement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  ∀ n id key, (world (r.state n)).daemon.attempts id = some ⟨key, .worker, .running⟩ →
    b.workerBudget key.issue ≤ b.workerSpent n id →
    ∃ m ≥ n, IssueReplaced r m key ∨
      (b.workerExhausted m id ∧
       (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .worker, .ended⟩) ∨
      StaleWorkerRetirement r m id key

def WorkerDeadlineWithRetirement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  DueWorkerWithRetirement r b ∧ SpentBudgetWithRetirement r b ∧ WorkerMeterAndClockStable r b

def DeadlinesWithRetirement {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  r9A r b ∧ r9B r b ∧ DeadlineStable r ∧ WorkerDeadlineWithRetirement r b

theorem combinedImpliesRetirement {rules : Rules} {r : Runner rules} {b : Boundary}
    (combined : CombinedWorkerDeadline r b) : WorkerDeadlineWithRetirement r b := by
  refine ⟨?_, ?_, combined.2.2⟩
  · intro n id key since running clock due
    obtain ⟨m, later, activity | replaced | exhausted | ended⟩ | source :=
      combined.1 n id key since running clock due
    · exact Or.inl ⟨m, later, Or.inl activity⟩
    · exact Or.inl ⟨m, later, Or.inr (Or.inl replaced)⟩
    · exact Or.inl ⟨m, later, Or.inr (Or.inr (Or.inl exhausted))⟩
    · exact Or.inl ⟨m, later, Or.inr (Or.inr (Or.inr (Or.inl ended)))⟩
    · exact Or.inr source
  · intro n id key running spent
    obtain ⟨m, later, replaced | exhausted⟩ := combined.2.1 n id key running spent
    · exact ⟨m, later, Or.inl replaced⟩
    · exact ⟨m, later, Or.inr (Or.inl exhausted)⟩

theorem staleRetirementExactIdentity {rules : Rules} {r : Runner rules} {m id other : Nat}
    {key otherKey : EscalationKey}
    (left : StaleWorkerRetirement r m id key) (right : StaleWorkerRetirement r m other otherKey) :
    id = other ∧ key = otherKey := by
  have same : id = other := RuleRunner.Event.retireOlder.inj (left.1.symm.trans right.1)
  subst other
  exact ⟨rfl, congrArg Attempt.key (Option.some.inj (left.2.1.symm.trans right.2.1))⟩

theorem staleRetirementOfEdge {rules : Rules} (r : Runner rules) {m id : Nat} {key : EscalationKey}
    (event : r.event m = .retireOlder id)
    (running : (world (r.state m)).daemon.attempts id = some ⟨key, .worker, .running⟩) :
    StaleWorkerRetirement r m id key := by
  have step := r.nativeStepAt m _ event (by intro _ impossible; cases impossible)
  exact ⟨event, running, (step.runningRetirementFrame running rfl).1⟩

#print axioms staleRetirementOfEdge

#print axioms combinedImpliesRetirement
#print axioms staleRetirementExactIdentity

theorem sourceTimingImpliesCombined {rules : Rules} {r : Runner rules} {b : Boundary}
    (sourceTiming : RevisedWorkerDeadline r b) : CombinedWorkerDeadline r b := by
  refine ⟨?_, sourceTiming.2⟩
  intro n id key since running clock due
  obtain ⟨m, later, activity | replaced | exhausted⟩ | source :=
    sourceTiming.1 n id key since running clock due
  · exact Or.inl ⟨m, later, Or.inl activity⟩
  · exact Or.inl ⟨m, later, Or.inr (Or.inl replaced)⟩
  · exact Or.inl ⟨m, later, Or.inr (Or.inr (Or.inl exhausted))⟩
  · exact Or.inr source

theorem originalTimingImpliesSourceTiming {rules : Rules} {r : Runner rules} {b : Boundary}
    (old : WorkerDeadline r b) : RevisedWorkerDeadline r b := by
  refine ⟨?_, old.2⟩
  intro n id key since running clock due
  obtain ⟨m, later, activity | replaced | exhausted | ⟨owed, source, opened⟩⟩ :=
    old.1 n id key since running clock due
  · exact Or.inl ⟨m, later, Or.inl activity⟩
  · exact Or.inl ⟨m, later, Or.inr (Or.inl replaced)⟩
  · exact Or.inl ⟨m, later, Or.inr (Or.inr exhausted)⟩
  · exact Or.inr ⟨m, owed, source, opened⟩

theorem ordinaryEndWindowIdentity {rules : Rules} {r : Runner rules} {b : Boundary}
    {m id other since otherSince : Nat} {key otherKey : EscalationKey}
    (endHere : OrdinaryWorkerEnd r b m id key since)
    (endThere : OrdinaryWorkerEnd r b m other otherKey otherSince) :
    id = other ∧ key = otherKey ∧ since = otherSince := by
  have atAttempt := endHere.1.symm.trans endThere.1
  cases atAttempt
  have atKey : key = otherKey := congrArg Attempt.key
    (Option.some.inj (endHere.2.2.1.symm.trans endThere.2.2.1))
  exact ⟨rfl, atKey, Option.some.inj (endHere.2.2.2.2.1.symm.trans endThere.2.2.2.2.1)⟩

theorem ordinaryEndExcludedAtBudget {rules : Rules} {r : Runner rules} {b : Boundary}
    {m id since : Nat} {key : EscalationKey} (spent : b.workerBudget key.issue ≤ b.workerSpent m id) :
    ¬ OrdinaryWorkerEnd r b m id key since :=
  fun ended => Nat.not_lt_of_ge spent ended.2.2.2.2.2.2

theorem ordinaryEndExcludesDaemonTermination {rules : Rules} {r : Runner rules} {b : Boundary}
    {m id since : Nat} {key : EscalationKey}
    (terminated : (∃ stop, r.event m = .applyStop stop) ∨ r.event m = .retireOlder id ∨
      r.event m = .fleet (.retire id) ∨ r.event m = .gap (.fleet (.retire id)) ∨
      r.event m = .fleet (.timeout id) ∨ r.event m = .gap (.fleet (.timeout id)) ∨
      r.event m = .fleet (.runtimeRefused id) ∨ r.event m = .gap (.fleet (.runtimeRefused id)) ∨
      r.event m = .workerClock (.exhaust id)) :
    ¬ OrdinaryWorkerEnd r b m id key since := by
  intro ended
  have label := ended.1
  rcases terminated with ⟨_, edge⟩ | edge | edge | edge | edge | edge | edge | edge | edge <;>
    rw [edge] at label <;> cases label

#print axioms ordinaryEndWindowIdentity
#print axioms ordinaryEndExcludedAtBudget
#print axioms ordinaryEndExcludesDaemonTermination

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
