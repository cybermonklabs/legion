import Cores.TaskGraph.Faults.Return
import Cores.TaskGraph.Proofs

/-! Planted fault: a CI failure waits for the members of its round too, so the task hears of it only
after the last of them, and no reason of `SlotWaits` says why. -/

namespace TaskGraph.Faults.HoldsCIReturn

def faulty : Issue → List Action := withLoop fun i s =>
  if (roundOf i s.attempt).all fun round => round.members.all (memberSettled i round) then slotActions i s
  else slotActions { i with ciFailures := [] } s

def slot : Slot := { failedSlot with launchReady := false }

def issue : Issue := { failedIssue with slots := [slot], selectedWork := [] }

theorem breaks_slotActsOrWaits : ¬ SlotActsOrWaits faulty := by
  intro h
  rcases h issue (by decide) slot (.head _) with h | h | ⟨r, h⟩ | h
  · revert h; decide
  · revert h; decide
  · have h' : faulty issue = [] := by decide
    simp [h'] at h
  · have due := returnOnlyWhenDue issue (by decide) slot (.head _) failedRetry (by decide)
    cases h <;> simp_all [issue, slot, failedIssue, failedSlot, running]

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [giveBack slot failedRetry] ∧ faulty issue = [] := by
  decide

end TaskGraph.Faults.HoldsCIReturn
