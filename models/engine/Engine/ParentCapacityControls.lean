import Engine.AdmissionRuleControls

/-!
# The parent-obligation fault selector

R62: repeated failure of a child architect opens an obligation for the parent
architect. `dropsChildFailureDuty` takes out that daemon enqueue; every other
native event is kept. Row 11 (`childFailure`) selects it.
-/

namespace Engine.V7.TimedFleet.ParentCapacityControls

open Engine.V6

inductive Variant where
  | original | dropsChildFailureDuty
  deriving DecidableEq, Repr

@[simp] def childFailureEnqueue : Event → Prop
  | .base (.engine (.enqueue key)) => key.cause = .childArchitectFailed
  | _ => False

/-- The gate a shared runner applies to native fleet steps: the mutant keeps
    every native event except the removed enqueue. -/
def Variant.keeps (variant : Variant) (e : Event) : Prop :=
  variant = .original ∨
    match variant, e with
    | .dropsChildFailureDuty, e => ¬ childFailureEnqueue e
    | .original, _ => True

theorem childFailureKeepsExactlyOtherEvents (e : Event) :
    Variant.dropsChildFailureDuty.keeps e ↔ ¬ childFailureEnqueue e := by
  simp [Variant.keeps]

#print axioms childFailureKeepsExactlyOtherEvents

theorem originalKeeps (e : Event) : Variant.original.keeps e := Or.inl rfl

abbrev enqueueEvent (key : ParentDutyKey) : Event := .base (.engine (.enqueue key))

end Engine.V7.TimedFleet.ParentCapacityControls
