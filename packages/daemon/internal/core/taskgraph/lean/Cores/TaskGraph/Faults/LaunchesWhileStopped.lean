import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `issue.Stopped ||` is gone from the test that ends a slot's work, so a stopped issue keeps
starting its tasks. -/

namespace TaskGraph.Faults.LaunchesWhileStopped

def faulty : Issue → List Action := withLoop fun i s => slotActions { i with stopped := false } s

def issue : Issue :=
  { running with stopped := true, slots := [{ key := "a", ready := true }] }

theorem breaks_launchNeedsTheIssue : ¬ LaunchNeedsTheIssue faulty := fun h =>
  absurd ((h issue).2 (by decide) _ (.head _) (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.LaunchesWhileStopped
