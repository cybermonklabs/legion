/-
`CipherSubsetSound`, for a module that also imports Perennial.

Cedar's proofs and Iris each declare `List.Equiv`, so no module can load both. The import of the proof
is private: a module that imports this one loads the statement and not Cedar's proofs.
-/

module

public import CipherProof.Statements.Subset
import CipherProof.Proof.Subset

public section

namespace CipherProof

theorem subset_answers : CipherSubsetSound :=
  cipher_subset_sound

end CipherProof
