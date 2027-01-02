import Cores.TaskGraph.Props

/-! `Decide` with another body for its loop over the slots, for the faults that change that body. -/

namespace TaskGraph.Faults

def withLoop (body : Issue → Slot → List Action) (i : Issue) : List Action :=
  if SelectsDefault i then [selectDefault]
  else
    let actions := i.slots.flatMap (body i)
    actions ++ if actions.any (·.kind == .giveBack) then [] else Decide { i with slots := [] }

/-- An issue that may run its slots. -/
def running : Issue := { runnable := true, admitted := true, selected := true, teamRun := "ours" }

end TaskGraph.Faults
