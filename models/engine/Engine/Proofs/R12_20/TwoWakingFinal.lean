import Engine.Proofs.R12_20.TwoWakingScript
import Engine.Proofs.R12_20.TwoWakingQuiet

/-! Row 20 `twoWakingParents`: the exact control from the certified original
and the aggregate parent premise. -/

namespace Engine.V7.Proofs.R12_20.TwoWaking

open Engine.V6 Contracts

theorem twoWakingParentsOfParentRemedy (original : CertifiedOriginal Temporal ParentRemedy) :
    r12_20_twoWakingParents :=
  twoWakingOfMatchedTemporal original twoWakingPairTemporal.1 twoWakingPairTemporal.2

#print axioms twoWakingParentsOfParentRemedy

end Engine.V7.Proofs.R12_20.TwoWaking
