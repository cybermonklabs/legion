import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the test for the default selection follows the loop and asks for `len(actions) == 0`
too, so the tasks run without the default plan that is due. -/

namespace TaskGraph.Faults.SelectsDefaultLast

def faulty : Issue → List Action := fun i : Issue =>
  if i.slots.flatMap (slotActions i) = [] then Decide i else Decide { i with defaultBlocked := true }

def issue : Issue :=
  { running with selected := false, slots := [{ key := "a", ready := true }] }

theorem breaks_defaultSelectedAlone : ¬ DefaultSelectedAlone faulty := fun h =>
  absurd (h issue (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [selectDefault] ∧ faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.SelectsDefaultLast
