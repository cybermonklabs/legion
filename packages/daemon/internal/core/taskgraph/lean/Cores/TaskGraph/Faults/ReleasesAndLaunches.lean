import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the `continue` after a release is gone, so the slot that was just given back starts
again in the same pass. -/

namespace TaskGraph.Faults.ReleasesAndLaunches

def faulty : Issue → List Action := withLoop fun i s =>
  slotActions i s ++
    if slotActions i s = [release s] ∧ (i.runnable && i.admitted || GoesOn i s) ∧ (s.ready || s.launchReady)
    then [launch s] else []

def issue : Issue :=
  { running with slots := [{ key := "a", teamRun := "ours", attempt := "1", launchReady := true, cancelled := true }] }

theorem breaks_oneActionEach : ¬ OneActionEach faulty := fun h =>
  absurd (h issue (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [⟨.release, "a", "1"⟩] ∧ faulty issue = [⟨.release, "a", "1"⟩, ⟨.launch, "a", "1"⟩] := by
  decide

end TaskGraph.Faults.ReleasesAndLaunches
