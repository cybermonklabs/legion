/-
The axiom readout the build must print. A theorem that depends on `sorryAx`, or on an axiom this
project did not mean to admit, shows here and in no other output of the build.
-/

module

public import CipherProof.Proof.Slice
public import CipherProof.Proof.Subset

@[expose] public section

#print axioms CipherProof.cipher_slice_sound
#print axioms CipherProof.cipher_slice_retains_exactly
#print axioms CipherProof.cipher_subset_sound
#print axioms CipherProof.cipher_slice_is_sound
#print axioms CipherProof.dropped_policy_evaluates_false
#print axioms Cedar.Thm.isAuthorized_eq_for_sound_policy_slice
#print axioms Cedar.Thm.asEntityUID_of_uid
