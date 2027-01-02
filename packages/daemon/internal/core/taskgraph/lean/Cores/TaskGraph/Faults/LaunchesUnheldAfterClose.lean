import Cores.TaskGraph.Faults.Loop

/-! Planted fault: a launch on a closed issue asks for `afterClose` without `own`, so a retro that no team
took before the close starts after it. -/

namespace TaskGraph.Faults.LaunchesUnheldAfterClose

def faulty : Issue → List Action := withLoop fun i s =>
  slotActions (if GoesOn i s then { i with runnable := true, admitted := true } else i) s

def issue : Issue :=
  { closed := true, teamRun := "ours", slots := [{ key := "a", role := "retro", ready := true }] }

theorem breaks_launchNeedsTheIssue : ¬ LaunchNeedsTheIssue faulty := fun h =>
  absurd ((h issue).2 (by decide) _ (.head _) (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.LaunchesUnheldAfterClose
