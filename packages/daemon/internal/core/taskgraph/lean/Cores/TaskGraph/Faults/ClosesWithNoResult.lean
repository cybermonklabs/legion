import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `selectedWorkFinished` starts from `finished := true`, so a plan in which nothing finished
closes its issue. -/

namespace TaskGraph.Faults.ClosesWithNoResult

def faulty : Issue → List Action := fun i : Issue =>
  Decide { i with selectedWork := { finished := true } :: i.selectedWork }

def issue : Issue :=
  { running with selectedWork := [{ cancelled := true }] }

theorem breaks_closeOnlyWhenSettled : ¬ CloseOnlyWhenSettled faulty := fun h =>
  absurd (h issue (by decide)).2.2.1 (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [requestClose] := by
  decide

end TaskGraph.Faults.ClosesWithNoResult
