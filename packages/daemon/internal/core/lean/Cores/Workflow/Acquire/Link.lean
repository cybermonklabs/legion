import Cores.Workflow.Acquire
import Cores.Codec

/-!
# `Workflow.Acquire.Link`: the export Go's `internal/core/workflow/acquirelean` links

`cores_workflow_acquire` answers type number 0 with the decision `acquire` makes of an encoded
`workflow.AcquireRequest`: its outcome's string, its holder and its held rows, in the order
`workflow.AcquireDecision` declares them. It answers type number 1 with `takenInMayStart` of two
encoded Booleans. `acquire_leancopy_test.go` compares both with the Go.
-/

namespace Workflow.Acquire.Link

open Codec

private instance : Wire Claim where
  put c rest := Wire.put c.token <| Wire.put c.issue <| Wire.put c.role <| Wire.put c.session <|
    Wire.put c.state <| Wire.put c.unstarted rest
  get bs := do
    let (token, bs) ← Wire.get bs
    let (issue, bs) ← Wire.get bs
    let (role, bs) ← Wire.get bs
    let (session, bs) ← Wire.get bs
    let (state, bs) ← Wire.get bs
    let (unstarted, bs) ← Wire.get bs
    pure ({ token, issue, role, session, state, unstarted }, bs)
  get_put c rest := by simp [bind, Option.bind]

private instance : Wire Start where
  put s rest := Wire.put s.row <| Wire.put s.issue <| Wire.put s.role <| Wire.put s.acting rest
  get bs := do
    let (row, bs) ← Wire.get bs
    let (issue, bs) ← Wire.get bs
    let (role, bs) ← Wire.get bs
    let (acting, bs) ← Wire.get bs
    pure ({ row, issue, role, acting }, bs)
  get_put s rest := by simp [bind, Option.bind]

private instance : Wire Request where
  put r rest := Wire.put r.issue <| Wire.put r.tree <| Wire.put r.within <| Wire.put r.done <|
    Wire.put r.pending <| Wire.put r.plannedBy <| Wire.put r.children <|
    Wire.put r.includeChildren <| Wire.put r.claims <| Wire.put r.starts rest
  get bs := do
    let (issue, bs) ← Wire.get bs
    let (tree, bs) ← Wire.get bs
    let (within, bs) ← Wire.get bs
    let (done, bs) ← Wire.get bs
    let (pending, bs) ← Wire.get bs
    let (plannedBy, bs) ← Wire.get bs
    let (children, bs) ← Wire.get bs
    let (includeChildren, bs) ← Wire.get bs
    let (claims, bs) ← Wire.get bs
    let (starts, bs) ← Wire.get bs
    pure ({ issue, tree, within, done, pending, plannedBy, children, includeChildren, claims, starts }, bs)
  get_put r rest := by simp [bind, Option.bind]

/-- `workflow.AcquireDecision` as Go reads it: the outcome by its string. -/
private structure Answer where
  outcome : String
  holder : String
  hold : List Int64

private instance : Wire Answer where
  put a rest := Wire.put a.outcome <| Wire.put a.holder <| Wire.put a.hold rest
  get bs := do
    let (outcome, bs) ← Wire.get bs
    let (holder, bs) ← Wire.get bs
    let (hold, bs) ← Wire.get bs
    pure ({ outcome, holder, hold }, bs)
  get_put a rest := by simp [bind, Option.bind]

@[export cores_workflow_acquire]
def roundTrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  if kind == 0 then
    (decode (α := Request) b).map fun r =>
      let d := acquire r
      encode ({ outcome := d.outcome.text, holder := d.holder, hold := d.hold } : Answer)
  else if kind == 1 then do
    let (takenIn, bs) ← Wire.get (α := Bool) b.data.toList
    let (selected, bs) ← Wire.get (α := Bool) bs
    guard bs.isEmpty
    pure (encode (takenInMayStart takenIn selected))
  else none

end Workflow.Acquire.Link
