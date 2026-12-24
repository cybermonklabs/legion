import Engine.Model

namespace Engine.V7.NativeTiming

/-- The configuration is part of the runner's boot state, not an argument to a
    timer handler. Zero is representable; a zero limit adds no slack. -/
structure Limits where
  failure : IssueId → Nat := fun _ => 1
  stop : IssueId → Nat := fun _ => 1
  stopFeed : IssueId → Nat := fun _ => 1
  /-- R49: how many attempts of one worker run may fail; the failure that
  reaches it exhausts the run. A count, not a timer. -/
  workerBudget : Nat := 1

end Engine.V7.NativeTiming
