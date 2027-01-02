import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the last test is `slot.Ready || slot.LaunchReady`, without `own`, so an attempt that no
team holds starts. -/

namespace TaskGraph.Faults.LaunchesUnheld

def faulty : Issue → List Action := withLoop fun i s => slotActions i { s with ready := s.ready || s.launchReady }

def issue : Issue :=
  { running with slots := [{ key := "a", attempt := "1", launchReady := true }] }

theorem breaks_launchOnlyWhenDue : ¬ LaunchOnlyWhenDue faulty := fun h =>
  absurd (h issue (by decide) _ (.head _) (by decide)).2.2 (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.launch, "a", "1", none⟩] := by
  decide

end TaskGraph.Faults.LaunchesUnheld
