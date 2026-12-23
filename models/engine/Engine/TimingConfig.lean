import Engine.Model

namespace Engine.V7.NativeTiming

/-- The configuration is part of the runner's boot state, not an argument to a
    timer handler. Zero is representable; a zero limit adds no slack. -/
structure Limits where
  admission : IssueId → Nat := fun _ => 1
  failure : IssueId → Nat := fun _ => 1
  replace : IssueId → Nat := fun _ => 1
  stop : IssueId → Nat := fun _ => 1
  stopFeed : IssueId → Nat := fun _ => 1
  worker : IssueId → Nat := fun _ => 1
  workerBudget : IssueId → Nat := fun _ => 1
  choice : IssueId → Nat := fun _ => 1

end Engine.V7.NativeTiming
