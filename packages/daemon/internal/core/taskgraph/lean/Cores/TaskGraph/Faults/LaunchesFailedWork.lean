import Cores.TaskGraph.Faults.Return
import Cores.TaskGraph.Proofs

/-! Planted fault: the launch comes before the test for a return, so a task starts again without the
failures of its last attempt. -/

namespace TaskGraph.Faults.LaunchesFailedWork

def faulty : Issue → List Action := withLoop fun i s =>
  match slotActions { i with failureAttempts := [] } s with
  | [] => slotActions i s
  | actions => actions

theorem breaks_launchOnlyWhenDue : ¬ LaunchOnlyWhenDue faulty := fun h =>
  (h failedIssue (by decide) failedSlot (.head _) (by decide)).2.1
    ⟨_, returnOnlyWhenDue failedIssue (by decide) failedSlot (.head _) failedRetry (by decide)⟩

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide failedIssue = [giveBack failedSlot failedRetry] ∧
      faulty failedIssue = [launch failedSlot, requestClose] := by
  decide

end TaskGraph.Faults.LaunchesFailedWork
