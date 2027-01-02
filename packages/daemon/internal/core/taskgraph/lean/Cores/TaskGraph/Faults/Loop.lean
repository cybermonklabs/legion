import Cores.TaskGraph.Props

/-! `Decide` with another body for its loop over the slots, for the faults that change that body. -/

namespace TaskGraph.Faults

def withLoop (body : Issue → Slot → List Action) (i : Issue) : List Action :=
  if SelectsDefault i then [selectDefault]
  else
    let actions := i.slots.flatMap (body i)
    actions ++ if actions.any (·.kind == .giveBack) then [] else Decide { i with slots := [] }

/-- With the body of `Decide`, `withLoop` is `Decide`, so a fault differs from it only in its body. -/
example : withLoop slotActions = Decide := by
  funext i
  have hb : (i.runnable && i.admitted && !i.selected && !i.defaultBlocked) = decide (SelectsDefault i) := by
    simp [Bool.and_assoc]
  simp only [withLoop, Decide, hb, decide_eq_true_eq]
  by_cases hd : SelectsDefault i
  · rw [ite_eq_left hd, ite_eq_left hd]; rfl
  · rw [ite_eq_right hd, ite_eq_right hd]
    cases (i.slots.flatMap (slotActions i)).any (·.kind == .giveBack) <;> simp [hd]

/-- An issue that may run its slots. -/
def running : Issue := { runnable := true, admitted := true, selected := true, teamRun := "ours" }

end TaskGraph.Faults
