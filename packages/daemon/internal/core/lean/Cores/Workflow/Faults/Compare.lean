import Cores.Workflow.Step

/-!
# Planted comparison faults

Each plant calls `Workflow.step` and changes one output field. The Go comparison must name
both the first event that differs and the changed field.
-/

namespace Workflow.Faults.Compare

/-- A taken report leaves `movedAt` unchanged. Nothing in the report or its settle reads the timestamp it writes. -/
def stepMovedAt (s : State) (e : Event) : State × List Effect :=
  let (s', effects) := step s e
  if e.kind == EventReport then ({ s' with movedAt := s.movedAt }, effects) else (s', effects)

/-- The owed return loses its `movedBack` flag. The run keeps it, including when resumed after an agent wait. -/
def stepMovedBack (s : State) (e : Event) : State × List Effect :=
  let (s', effects) := step s e
  (s', effects.map fun f =>
    if f.kind == EffectOweTask && f.owe.movedBack then { f with owe.movedBack := false } else f)

/-- A fenced refusal that leaves its fact unspent is answered as an ordinary one. -/
def stepUnspentDropped (s : State) (e : Event) : State × List Effect :=
  let (s', effects) := step s e
  (s', effects.map fun f => if f.kind == EffectRefuse then { f with refuse.unspent := false } else f)

end Workflow.Faults.Compare
