import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the first `continue` tests only for an empty key, so a task that another team run holds
starts a second time. -/

namespace TaskGraph.Faults.TakesAnotherTeams

def faulty : Issue → List Action := withLoop fun i s =>
  slotActions i { s with teamRun := if s.teamRun = i.teamRun then s.teamRun else "" }

def issue : Issue :=
  { running with slots := [{ key := "a", teamRun := "theirs", ready := true }] }

theorem breaks_neverAnotherTeams : ¬ NeverAnotherTeams faulty := fun h =>
  absurd ((h issue (by decide) _ (.head _)).1 (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.TakesAnotherTeams
