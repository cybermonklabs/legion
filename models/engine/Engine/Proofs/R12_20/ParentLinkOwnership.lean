import Engine.Proofs.Ownership.Authority

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts

/-- The full composed runner keeps both authoritative parent tables unchanged
on every non-Dispatch edge, including the routed and sender cases. -/
theorem parentLinkGenerationOwnedByDispatch (r : Runner Original) (n : Nat)
    (owner : r.owner n ≠ .dispatch) :
    (world (r.state (n + 1))).dispatch.parents = (world (r.state n)).dispatch.parents ∧
    (world (r.state (n + 1))).dispatch.parentLinkGenerations =
      (world (r.state n)).dispatch.parentLinkGenerations := by
  have frame := (Contracts.Ownership.singleOwner r n).1 (.core .parent) owner
  exact ⟨congrArg Prod.fst frame, congrArg Prod.snd frame⟩

#print axioms parentLinkGenerationOwnedByDispatch

end Engine.V7.Proofs.R12_20
