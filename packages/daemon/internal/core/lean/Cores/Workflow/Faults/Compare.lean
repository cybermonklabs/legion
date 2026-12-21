import Cores.Workflow.Step

/-!
# Planted comparison faults

The Go comparison runs each plant against Go's `Step` and must name the first event and field
that differ. Each plant runs the current model and corrupts just one field in its answer:

- `stepMovedAt`: a taken report leaves `State.movedAt` as it was. The report writes that timestamp,
  but no report transition reads it, so restoring the input value is the same fault as omitting
  the write. A refused report already leaves it as it was.
- `stepMovedBack`: a return's `owe_task` effect carries `movedBack := false`, including after
  an agent wait. The run and any held start keep their movement flag. `owe` records only the
  effect ID and the run's identity in `State.owed`, not the flag.
- `stepUnspentDropped`: a refusal spends its fact (`Refusal.unspent := false`), so a move back's
  fenced refusal is answered as an ordinary one.
-/

namespace Workflow.Faults.Compare

def stepMovedAt (s : State) (e : Event) : State × List Effect :=
  let (next, effects) := step s e
  if e.kind == EventReport then ({ next with movedAt := s.movedAt }, effects)
  else (next, effects)

def stepMovedBack (s : State) (e : Event) : State × List Effect :=
  let (next, effects) := step s e
  if e.kind == EventReport || e.kind == EventPullRequest || e.kind == EventAgentAvailable ||
      (e.kind == EventWorkPoint && e.point.kind == "start") then
    (next, effects.map fun f =>
      if f.kind == EffectOweTask then { f with owe.movedBack := false } else f)
  else (next, effects)

def stepUnspentDropped (s : State) (e : Event) : State × List Effect :=
  let (next, effects) := step s e
  (next, effects.map fun f =>
    if f.kind == EffectRefuse then { f with refuse.unspent := false } else f)

end Workflow.Faults.Compare
