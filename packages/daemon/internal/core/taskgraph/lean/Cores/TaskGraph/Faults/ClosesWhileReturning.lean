import Cores.TaskGraph.Faults.Return

/-! Planted fault: the close does not ask whether the pass returns work, so the issue closes over the
failures that it gives back. -/

namespace TaskGraph.Faults.ClosesWhileReturning

def faulty : Issue → List Action := fun i : Issue =>
  if SelectsDefault i then [selectDefault]
  else i.slots.flatMap (slotActions i) ++ Decide { i with slots := [] }

theorem breaks_closeOnlyWhenSettled : ¬ CloseOnlyWhenSettled faulty := fun h =>
  (h failedIssue (by decide)).2.2.2 failedSlot failedRetry (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide failedIssue = [giveBack failedSlot failedRetry] ∧
      faulty failedIssue = [giveBack failedSlot failedRetry, requestClose] := by
  decide

end TaskGraph.Faults.ClosesWhileReturning
