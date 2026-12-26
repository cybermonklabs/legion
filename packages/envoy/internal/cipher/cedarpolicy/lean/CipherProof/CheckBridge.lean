/-
The axiom readout for the claims about the shipped Go.

It matters more here than on the Cedar side. `proofgen` emits declarations that carry `sorry`
— twelve in the generated proofs of this package and eight in cedar-go's `types` — so a theorem
over the translation can rest on `sorryAx` through a generated lemma without anything in its own
proof saying so. This prints what each claim actually rests on.
-/

module

public import CipherProof.Proof.Bridge
public import CipherProof.Statements.Compile

@[expose] public section

#print axioms Perennial.CipherBridge.wp_scopeCanMatch
#print axioms Perennial.CipherBridge.wp_scopeCanMatch_action
#print axioms Perennial.CipherBridge.wp_scopeCanMatch_resource
#print axioms Perennial.CipherBridge.wp_scopeCanMatch_eq
#print axioms Perennial.CipherBridge.wp_scopeCanMatch_other
#print axioms Perennial.CipherBridge.wp_scopeCanMatch_nil

#print axioms Perennial.CipherBridge.EntityUIDHolds.inj
#print axioms Perennial.CipherBridge.EntityUIDHolds.fields_beq
#print axioms Perennial.CipherBridge.EntityUIDHolds.sample
#print axioms Perennial.CipherBridge.segmented_engineTypeNames
#print axioms Perennial.CipherBridge.GoScopeKeeps.iff_canMatch
#print axioms Perennial.CipherBridge.GoKeeps.iff_cipherKeeps
#print axioms Perennial.CipherBridge.RetainsExactlyGo.cedar
#print axioms Perennial.CipherBridge.effectiveView_of_none
