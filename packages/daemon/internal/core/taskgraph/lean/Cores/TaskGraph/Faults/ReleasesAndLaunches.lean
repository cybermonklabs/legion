import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the `continue` that ends the turn of a slot whose work is over is gone, so the slot
that was just given back starts again in the same pass. -/

namespace TaskGraph.Faults.ReleasesAndLaunches

def faulty : Issue → List Action := withLoop fun i s =>
  (if Ended i s then slotActions i s else []) ++
    slotActions { i with stopped := false } { s with cancelled := false, releasing := false, retroWorker := true }

def issue : Issue :=
  { running with slots := [{ key := "a", teamRun := "ours", attempt := "1", launchReady := true, cancelled := true }] }

theorem breaks_oneActionEach : ¬ OneActionEach faulty := fun h =>
  absurd (h issue (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [⟨.release, "a", "1", none⟩] ∧
      faulty issue = [⟨.release, "a", "1", none⟩, ⟨.launch, "a", "1", none⟩] := by
  decide

end TaskGraph.Faults.ReleasesAndLaunches
