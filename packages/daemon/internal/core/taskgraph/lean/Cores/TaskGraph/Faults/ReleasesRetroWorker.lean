import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `&& !retroWorkerAfterClose` is gone from the test that ends a slot's work, so a
closed issue takes the slot of an agent that still works an open retro. -/

namespace TaskGraph.Faults.ReleasesRetroWorker

def faulty : Issue → List Action := withLoop fun i s =>
  slotActions i { s with retroWorker := false }

def issue : Issue :=
  { closed := true, teamRun := "ours",
    slots := [{ key := "a", role := "tester", teamRun := "ours", attempt := "1", retroWorker := true }] }

theorem breaks_releaseOnlyWhenEnded : ¬ ReleaseOnlyWhenEnded faulty := fun h =>
  absurd (h issue (by decide) _ (.head _) (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.release, "a", "1", none⟩] := by
  decide

end TaskGraph.Faults.ReleasesRetroWorker
