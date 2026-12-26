/-
Specification source: cedar-policy/cedar-spec at revision
031ba9512ee863f709a3497b19133da7186c64ab, directory `cedar-lean`
(https://github.com/cedar-policy/cedar-spec).
-/

module

public import CipherProof.Statements.Slice

@[expose] public section

namespace CipherProof

open Cedar.Spec

/--
The engine keeps each subset in a Go map, which promises no iteration order. So this quantifies over
every list whose members are the kept members of the revision, whatever its order.
-/
def CipherSubsetSound : Prop :=
  ∀ (req : Request) (entities : Entities) (ps view : Policies),
    (∀ p : Policy, p ∈ view ↔ p ∈ ps ∧ cipherKeeps req.action req.resource p = true) →
    isAuthorized req entities view = isAuthorized req entities ps

end CipherProof
