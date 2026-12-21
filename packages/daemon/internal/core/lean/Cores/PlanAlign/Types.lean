import Init

namespace Cores.PlanAlign

structure PlanStepKey where
  role : String
  key : String
  deriving DecidableEq, BEq, Repr

structure OldPlanStep where
  identity : PlanStepKey
  running : Bool
  started : Bool
  deriving DecidableEq, BEq, Repr

structure Anchor where
  previous : Nat
  next : Nat
  step : OldPlanStep
  deriving DecidableEq, BEq, Repr

/-- A missing old index is an addition; a missing new index is a removal. -/
abbrev Pair := Option Nat × Option Nat

/-- Anchors move forward from `(i,j)` and stop strictly before `(m,n)`. -/
def Ordered (i j m n : Nat) : List Anchor → Prop
  | [] => i ≤ m ∧ j ≤ n
  | a :: rest => i ≤ a.previous ∧ j ≤ a.next ∧ Ordered (a.previous + 1) (a.next + 1) m n rest

end Cores.PlanAlign
