import Cores.TaskGraph.Faults.Loop

/-! Planted fault: `selectedWorkFinished` passes over an unfinished task with `continue` in place of
`return false`, so the first finished task closes the issue. -/

namespace TaskGraph.Faults.ClosesUnfinished

def faulty : Issue → List Action := fun i : Issue =>
  Decide { i with selectedWork := i.selectedWork.filter fun t => t.cancelled || t.finished }

def issue : Issue :=
  { running with selectedWork := [{ finished := true }, {}] }

theorem breaks_closeOnlyWhenSettled : ¬ CloseOnlyWhenSettled faulty := fun h =>
  absurd (h issue (by decide)).2.2.1 (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [] ∧ faulty issue = [requestClose] := by
  decide

end TaskGraph.Faults.ClosesUnfinished
