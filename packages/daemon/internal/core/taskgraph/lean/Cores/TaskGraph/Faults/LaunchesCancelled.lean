import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `slot.Cancelled ||` is gone from the test that ends a slot's work, so a cancelled task
starts. -/

namespace TaskGraph.Faults.LaunchesCancelled

def faulty : Issue → List Action := withLoop fun i s => slotActions i { s with cancelled := false }

def issue : Issue :=
  { running with slots := [{ key := "a", cancelled := true, ready := true }] }

theorem breaks_launchOnlyWhenDue : ¬ LaunchOnlyWhenDue faulty := fun h =>
  absurd (h issue (by decide) _ (.head _) (by decide)).1 (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.LaunchesCancelled
