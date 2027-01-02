import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the close asks for `len(actions) == 0` too, so a pass that launches or releases a task
leaves a due close out, and no field says why. -/

namespace TaskGraph.Faults.ClosesOnlyAlone

def faulty : Issue → List Action := fun i : Issue =>
  if i.slots.flatMap (slotActions i) = [] then Decide i
  else Decide { i with selectedWork := [], allTasksCancelled := false }

def issue : Issue :=
  { running with slots := [{ key := "a", ready := true }], selectedWork := [{ finished := true }] }

theorem breaks_closeAskedOrWaits : ¬ CloseAskedOrWaits faulty := by
  intro h
  rcases h issue (by decide) with h | h
  · revert h; decide
  · cases h with
    | workReturns h =>
      obtain ⟨s, hs, r, due⟩ := h
      obtain rfl : s = { key := "a", ready := true } := by simpa [issue] using hs
      exact due.holds.1 rfl
    | _ => simp_all [issue, running]

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [⟨.launch, "a", "", none⟩, requestClose] ∧
      faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.ClosesOnlyAlone
