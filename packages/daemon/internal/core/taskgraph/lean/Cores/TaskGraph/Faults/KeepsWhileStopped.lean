import Cores.TaskGraph.Props

/-! Planted fault: `Decide` returns at once on a stopped issue, so the tasks that its team holds are never
given back, and no field says why. -/

namespace TaskGraph.Faults.KeepsWhileStopped

def faulty : Issue → List Action := fun i : Issue => if i.stopped then [] else Decide i

def issue : Issue :=
  { stopped := true, teamRun := "ours", slots := [{ key := "a", teamRun := "ours", attempt := "1" }] }

theorem breaks_silenceHasReasons : ¬ SilenceHasReasons faulty := by
  intro h
  cases ((h issue).mp (by decide)).2.1 _ (.head _) <;> simp_all [issue]

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [⟨.release, "a", "1", none⟩] ∧ faulty issue = [] := by
  decide

end TaskGraph.Faults.KeepsWhileStopped
