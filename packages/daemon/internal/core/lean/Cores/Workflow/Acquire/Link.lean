import Cores.Workflow.Acquire
import Cores.Codec

/-!
# `Workflow.Acquire.Link`: the export Go's `internal/core/workflow/acquirelean` links

`cores_workflow_acquire` answers type number 0 with the decision `acquire` makes of an encoded
`workflow.AcquireRequest`: its outcome's string, holder and existing-work flag, in the order
`workflow.AcquireDecision` declares them. Type number 1 answers `takenInMayStart` of two Booleans. Type number 2 answers
`acknowledgeTakeover` of a request followed by the session string and a UInt64 revision, and
returns its outcome's string. `acquire_leancopy_test.go` compares all three with Go.
-/

namespace Workflow.Acquire.Link

open Codec

private instance : Wire UInt64 where
  put := putU64
  get := getU64
  get_put := getU64_putU64

private instance : Wire Claim where
  put c rest := Wire.put c.token <| Wire.put c.issue <| Wire.put c.role <| Wire.put c.session <|
    Wire.put c.state <| Wire.put c.unstarted <| Wire.put c.live <| Wire.put c.kind rest
  get bs := do
    let (token, bs) ← Wire.get bs
    let (issue, bs) ← Wire.get bs
    let (role, bs) ← Wire.get bs
    let (session, bs) ← Wire.get bs
    let (state, bs) ← Wire.get bs
    let (unstarted, bs) ← Wire.get bs
    let (live, bs) ← Wire.get (α := Bool) bs
    let (kind, bs) ← Wire.get bs
    pure (Claim.mk token issue role session state unstarted live kind, bs)
  get_put c rest := by simp [bind, Option.bind]

private instance : Wire Start where
  put s rest := Wire.put s.issue <| Wire.put s.role <| Wire.put s.acting <| Wire.put s.kind rest
  get bs := do
    let (issue, bs) ← Wire.get bs
    let (role, bs) ← Wire.get bs
    let (acting, bs) ← Wire.get bs
    let (kind, bs) ← Wire.get bs
    pure ({ issue, role, acting, kind }, bs)
  get_put s rest := by simp [bind, Option.bind]

private instance : Wire Acknowledgement where
  put a rest := Wire.put a.operation <| Wire.put a.issue <| Wire.put a.tree <| Wire.put a.parent <|
    Wire.put a.session <| Wire.put a.revision rest
  get bs := do
    let (operation, bs) ← Wire.get bs
    let (issue, bs) ← Wire.get bs
    let (tree, bs) ← Wire.get bs
    let (parent, bs) ← Wire.get bs
    let (session, bs) ← Wire.get bs
    let (revision, bs) ← Wire.get bs
    pure ({ operation, issue, tree, parent, session, revision }, bs)
  get_put a rest := by simp [bind, Option.bind]

private instance : Wire Request where
  put r rest := Wire.put r.issue <| Wire.put r.tree <| Wire.put r.within <| Wire.put r.done <|
    Wire.put r.pending <| Wire.put r.plannedBy <| Wire.put r.children <|
    Wire.put r.includeChildren <| Wire.put r.claims <| Wire.put r.starts <|
    Wire.put r.operation <| Wire.put r.parent <| Wire.put r.revision <| Wire.put r.acknowledgements rest
  get bs := do
    let (issue, bs) ← Wire.get (α := String) bs
    let (tree, bs) ← Wire.get (α := String) bs
    let (within, bs) ← Wire.get (α := String) bs
    let (done, bs) ← Wire.get (α := Bool) bs
    let (pending, bs) ← Wire.get (α := String) bs
    let (plannedBy, bs) ← Wire.get (α := List String) bs
    let (children, bs) ← Wire.get (α := List String) bs
    let (includeChildren, bs) ← Wire.get (α := Bool) bs
    let (claims, bs) ← Wire.get (α := List Claim) bs
    let (starts, bs) ← Wire.get (α := List Start) bs
    let (operation, bs) ← Wire.get (α := String) bs
    let (parent, bs) ← Wire.get (α := String) bs
    let (revision, bs) ← Wire.get (α := UInt64) bs
    let (acknowledgements, bs) ← Wire.get (α := List Acknowledgement) bs
    pure (Request.mk issue tree within done pending plannedBy children includeChildren claims starts
      operation parent revision acknowledgements, bs)
  get_put r rest := by simp [bind, Option.bind]

/-- `workflow.AcquireDecision` as Go reads it: the outcome by its string. -/
private structure Answer where
  outcome : String
  holder : String
  existingWork : Bool

private instance : Wire Answer where
  put a rest := Wire.put a.outcome <| Wire.put a.holder <| Wire.put a.existingWork rest
  get bs := do
    let (outcome, bs) ← Wire.get bs
    let (holder, bs) ← Wire.get bs
    let (existingWork, bs) ← Wire.get bs
    pure ({ outcome, holder, existingWork }, bs)
  get_put a rest := by simp [bind, Option.bind]

@[export cores_workflow_acquire]
def roundTrip (kind : UInt32) (b : ByteArray) : Option ByteArray :=
  if kind == 0 then
    (decode (α := Request) b).map fun r =>
      let d := acquire r
      encode ({ outcome := d.outcome.text, holder := d.holder, existingWork := d.existingWork } : Answer)
  else if kind == 1 then do
    let (takenIn, bs) ← Wire.get (α := Bool) b.data.toList
    let (selected, bs) ← Wire.get (α := Bool) bs
    guard bs.isEmpty
    pure (encode (takenInMayStart takenIn selected))
  else if kind == 2 then do
    let (r, bs) ← Wire.get (α := Request) b.data.toList
    let (session, bs) ← Wire.get (α := String) bs
    let (revision, bs) ← Wire.get (α := UInt64) bs
    guard bs.isEmpty
    pure (encode (acknowledgeTakeover r session revision).text)
  else none

end Workflow.Acquire.Link
