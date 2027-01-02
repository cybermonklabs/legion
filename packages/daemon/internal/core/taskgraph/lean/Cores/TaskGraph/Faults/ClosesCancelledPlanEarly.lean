import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the word that the plan cancelled every task goes before the test for unfinished work,
so the issue closes while the merger of a cancelled task still works. -/

namespace TaskGraph.Faults.ClosesCancelledPlanEarly

def faulty : Issue → List Action := fun i : Issue =>
  Decide (if i.allTasksCancelled then { i with selectedWork := [] } else i)

def issue : Issue :=
  { running with selectedWork := [{}], allTasksCancelled := true }

theorem breaks_closeOnlyWhenSettled : ¬ CloseOnlyWhenSettled faulty := fun h =>
  absurd (h issue (by decide)).2.2.1 (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [requestClose] := by
  decide

end TaskGraph.Faults.ClosesCancelledPlanEarly
