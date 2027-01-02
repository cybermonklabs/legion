import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `slot.RetroWorker` joins `afterClose` in place of a test of its own, so a closed
issue starts a task again on the agent of an open retro. -/

namespace TaskGraph.Faults.LaunchesRetroWorker

def faulty : Issue → List Action := withLoop fun i s =>
  slotActions i { s with continueAfterClose := s.continueAfterClose || s.retroWorker }

def heldByRetroWorker : Slot :=
  { key := "a", role := "tester", teamRun := "ours", attempt := "1", launchReady := true, retroWorker := true }

def issue : Issue :=
  { closed := true, teamRun := "ours", slots := [heldByRetroWorker] }

theorem breaks_launchNeedsTheIssue : ¬ LaunchNeedsTheIssue faulty := fun h =>
  absurd ((h issue).2 (by decide) _ (.head _) (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.launch, "a", "1", none⟩] := by
  decide

end TaskGraph.Faults.LaunchesRetroWorker
