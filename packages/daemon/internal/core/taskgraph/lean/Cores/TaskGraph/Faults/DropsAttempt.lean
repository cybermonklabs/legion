import Cores.TaskGraph.Faults.Loop

/-! Planted fault: the action is `Action{Task: slot.Key}`, so a launch or a release names no attempt. -/

namespace TaskGraph.Faults.DropsAttempt

def faulty : Issue → List Action := withLoop fun i s => (slotActions i s).map ({ · with attempt := "" })

def issue : Issue :=
  { running with slots := [{ key := "a", teamRun := "ours", attempt := "1", launchReady := true }] }

theorem breaks_actionsNameSlots : ¬ ActionsNameSlots faulty := fun h =>
  absurd (h issue ⟨.launch, "a", ""⟩ (by decide)) (by decide)

/-- The control: what the copy and the fault do with the same issue. -/
theorem valid :
    Decide issue = [⟨.launch, "a", "1"⟩] ∧ faulty issue = [⟨.launch, "a", ""⟩] := by
  decide

end TaskGraph.Faults.DropsAttempt
