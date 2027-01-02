import Cores.TaskGraph.Faults.Loop

/-! Planted fault: a `break` follows the first launch, so a ready task behind it gets nothing, and no field
says why. -/

namespace TaskGraph.Faults.LaunchesOneAtATime

/-- The slots up to the first that launches. -/
def upToLaunch (i : Issue) : List Slot → List Slot
  | [] => []
  | s :: rest => if slotActions i s = [launch s] then [s] else s :: upToLaunch i rest

def faulty (i : Issue) : List Action := Decide { i with slots := upToLaunch i i.slots }

def issue : Issue :=
  { running with slots := [{ key := "a", ready := true }, { key := "b", ready := true }] }

theorem breaks_slotActsOrWaits : ¬ SlotActsOrWaits faulty := by
  intro h
  rcases h issue (by decide) { key := "b", ready := true } (by decide) with h | h | ⟨r, h⟩ | h
  · revert h; decide
  · revert h; decide
  · have h' : faulty issue = [launch { key := "a", ready := true }] := by decide
    simp [h', launch, giveBack] at h
  · cases h <;> simp_all [issue, running]

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [⟨.launch, "a", "", none⟩, ⟨.launch, "b", "", none⟩] ∧
      faulty issue = [⟨.launch, "a", "", none⟩] := by
  decide

end TaskGraph.Faults.LaunchesOneAtATime
