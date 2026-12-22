import Engine.Model

namespace Engine

/-- Dispatch gives check subjects stable, opaque identities. The daemon never
    interprets a subject as a commit, merge candidate, or deployment. -/
structure CheckSubject where
  check : CheckId
  subject : Nat
  deriving DecidableEq, Repr

inductive DeliveryResult where
  | open | mergedOutsideProtectedBase | mergedIntoProtectedBase
  deriving DecidableEq, Repr

structure DeliveryRequest where
  id : Nat
  requiresAfterMerge : Bool
  afterMerge : Option CheckSubject
  deriving DecidableEq, Repr

inductive DeliveryBasis where
  | repository (requests : List DeliveryRequest)
  | noRepository (deliveryCheck : CheckSubject)
  deriving DecidableEq, Repr

structure ApprovedVerification where
  revision : Nat
  agreed : List CheckSubject
  delivery : DeliveryBasis
  deriving DecidableEq, Repr

structure CloseBasis where
  issueRevision : Nat := 0
  verification : Option ApprovedVerification := none
  results : Table CheckSubject CheckState := fun _ => none
  deliveryResults : Table Nat DeliveryResult := fun _ => none
  openDefects : List Nat := []
  openRequests : List Nat := []

def CloseBasis.holds (b : CloseBasis) (currentRevision : Nat) : Prop :=
  b.issueRevision = currentRevision ∧
  ∃ v, b.verification = some v ∧
    (∀ c ∈ v.agreed, b.results c = some .holds) ∧
    (match v.delivery with
      | .noRepository c => b.results c = some .holds
      | .repository requests => requests ≠ [] ∧ ∀ pr ∈ requests,
          b.deliveryResults pr.id = some .mergedIntoProtectedBase ∧
            (pr.requiresAfterMerge = true → ∃ c, pr.afterMerge = some c ∧ b.results c = some .holds)) ∧
    b.openDefects = [] ∧ b.openRequests = []

end Engine
