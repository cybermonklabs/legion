import Cores.TaskGraph.Props

/-! `Decide` with another body for its loop over the slots, for the faults that change that body. -/

namespace TaskGraph.Faults

def withLoop (body : Issue → Slot → List Action) (i : Issue) : List Action :=
  (if SelectsDefault i then [] else i.slots.flatMap (body i)) ++ Decide { i with slots := [] }

/-- An issue that may run its slots. -/
def running : Issue := { runnable := true, admitted := true, selected := true, teamRun := "ours" }

end TaskGraph.Faults
