import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `!issue.Admitted ||` joins the test that ends a slot's work, so an issue that waits for
admission takes its tasks from their agents. -/

namespace TaskGraph.Faults.ReleasesUnadmitted

def faulty : Issue → List Action := withLoop fun i s => slotActions { i with stopped := i.stopped || !i.admitted } s

def issue : Issue :=
  { running with admitted := false, slots := [{ key := "a", teamRun := "ours", attempt := "1" }] }

theorem breaks_releaseOnlyWhenEnded : ¬ ReleaseOnlyWhenEnded faulty := fun h =>
  absurd (h issue (by decide) _ (.head _) (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.release, "a", "1", none⟩] := by
  decide

end TaskGraph.Faults.ReleasesUnadmitted
