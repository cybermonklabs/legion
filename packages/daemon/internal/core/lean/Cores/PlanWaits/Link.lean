import Cores.Codec
import Cores.PlanWaits.Model

/-!
# Plan-wait comparison archive

The Go input is one list of sorted task rows. The answer is a Boolean followed by one list of
visible rank rows, with no enclosing list length. Kind 0 is the only operation.
-/

namespace PlanWaits.Link

open Codec

instance : Wire Report where
  put x rest := Wire.put x.place <| Wire.put x.attests rest
  get bs := do
    let (place, bs) ← Wire.get bs
    let (attests, bs) ← Wire.get bs
    return (⟨place, attests⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Task where
  put x rest := Wire.put x.id <| Wire.put x.merges <| Wire.put x.parentID <|
    Wire.put x.needs <| Wire.put x.groups rest
  get bs := do
    let (id, bs) ← Wire.get bs
    let (merges, bs) ← Wire.get bs
    let (parentID, bs) ← Wire.get bs
    let (needs, bs) ← Wire.get bs
    let (groups, bs) ← Wire.get bs
    return (⟨id, merges, parentID, needs, groups⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire RankRow where
  put x rest := Wire.put x.taskID <| Wire.put x.eventKind <| Wire.put x.place <| Wire.put x.rank rest
  get bs := do
    let (taskID, bs) ← Wire.get bs
    let (eventKind, bs) ← Wire.get bs
    let (place, bs) ← Wire.get bs
    let (rank, bs) ← Wire.get bs
    return (⟨taskID, eventKind, place, rank⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

@[export cores_plan_waits_rank]
def rankBytes (kind : UInt32) (bytes : ByteArray) : Option ByteArray :=
  match kind with
  | 0 => do
    let tasks ← decode (α := List Task) bytes
    let (acyclic, rows) ← rank tasks
    return ⟨(Wire.put acyclic (Wire.put rows [])).toArray⟩
  | _ => none

end PlanWaits.Link
