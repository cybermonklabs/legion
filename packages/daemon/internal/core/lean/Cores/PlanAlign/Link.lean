import Cores.PlanAlign
import Cores.Codec

namespace Cores.PlanAlign.Link

open Codec

private instance : Wire PlanStepKey where
  put s rest := Wire.put s.role (Wire.put s.key rest)
  get bs := do
    let (role, bs) ← Wire.get bs
    let (key, bs) ← Wire.get bs
    pure (⟨role, key⟩, bs)
  get_put s rest := by simp [bind, Option.bind]

private instance : Wire OldPlanStep where
  put s rest := Wire.put s.identity (Wire.put s.running (Wire.put s.started rest))
  get bs := do
    let (identity, bs) ← Wire.get bs
    let (running, bs) ← Wire.get bs
    let (started, bs) ← Wire.get bs
    pure (⟨identity, running, started⟩, bs)
  get_put s rest := by simp [bind, Option.bind]

private structure Input where
  old : List OldPlanStep
  next : List PlanStepKey

private instance : Wire Input where
  put x rest := Wire.put x.old (Wire.put x.next rest)
  get bs := do
    let (old, bs) ← Wire.get bs
    let (next, bs) ← Wire.get bs
    pure (⟨old, next⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

private structure OutputPair where
  previous : Int64
  next : Int64

private instance : Wire OutputPair where
  put x rest := Wire.put x.previous (Wire.put x.next rest)
  get bs := do
    let (previous, bs) ← Wire.get bs
    let (next, bs) ← Wire.get bs
    pure (⟨previous, next⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

private def encodeIndex : Option Nat → Int64
  | some i => Int64.ofNat i
  | none => -1

/-- The alignment comparison uses type number zero and returns the Go indices, with `-1` absent. -/
@[export cores_plan_align_roundtrip]
def roundTrip (kind : UInt32) (b : ByteArray) : Option ByteArray := do
  if kind != 0 then none else
    let x ← decode (α := Input) b
    let pairs : List OutputPair := (alignPlanSteps x.old x.next).map fun (i, j) =>
      ⟨encodeIndex i, encodeIndex j⟩
    pure (encode pairs)

end Cores.PlanAlign.Link
