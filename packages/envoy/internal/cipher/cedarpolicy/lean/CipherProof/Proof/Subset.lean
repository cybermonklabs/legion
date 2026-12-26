/-
Specification source: cedar-policy/cedar-spec at revision
031ba9512ee863f709a3497b19133da7186c64ab, directory `cedar-lean`
(https://github.com/cedar-policy/cedar-spec).
-/

module

public import CipherProof.Statements.Subset
public import CipherProof.Proof.Slice
public import Cedar.Thm.Authorization

@[expose] public section

namespace CipherProof

open Cedar.Spec Cedar.Thm

theorem cipher_subset_sound : CipherSubsetSound := by
  intro req entities ps view h
  have members : ∀ p, p ∈ view ↔ p ∈ cipherSlice req.action req.resource ps := by
    intro p
    rw [h p, cipherSlice, List.mem_filter]
  rw [order_and_dup_independent req entities view (cipherSlice req.action req.resource ps)
    (And.intro (fun _ hp => (members _).mp hp) (fun _ hp => (members _).mpr hp))]
  exact cipher_slice_sound req entities ps

end CipherProof
