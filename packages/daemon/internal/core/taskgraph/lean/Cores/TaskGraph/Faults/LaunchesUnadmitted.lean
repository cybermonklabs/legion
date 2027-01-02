import Cores.TaskGraph.Faults.Loop

/-! Planted fault: a launch asks for `issue.Runnable` alone, so an issue with no slot in its project starts
its tasks. -/

namespace TaskGraph.Faults.LaunchesUnadmitted

def faulty : Issue → List Action := withLoop fun i s => slotActions { i with admitted := true } s

def issue : Issue :=
  { running with admitted := false, slots := [{ key := "a", ready := true }] }

theorem breaks_launchNeedsTheIssue : ¬ LaunchNeedsTheIssue faulty := fun h =>
  absurd ((h issue).2 (by decide) _ (.head _) (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.LaunchesUnadmitted
