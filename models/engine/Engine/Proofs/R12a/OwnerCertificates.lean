import Engine.Proofs.R9A.Certificate
import Engine.Proofs.R9.R9B
import Engine.Proofs.R12a.GrantCrash
import Engine.Proofs.R12a.WakeFair
import Engine.Proofs.R12a.Row06

namespace Engine.V7.Contracts.Proofs.R12a

theorem row01 : R9A ∧ r12_01_startOwed ∧ r12_01_grantCrash :=
  StartFork.row01OfR9A R9A.certifiedR9A

theorem row02 :
    R9B ∧ r12_02_answerWithoutArchitect ∧
      r12_02_replaceDuringWait { fleet := .replacesPersonWait } ∧
      r12_02_dropWaitSlot { fleet := .releasesSlotOnRegisteredWait } :=
  PersonWaitTape.row02OfR9B R9.certifiedR9B

theorem row06 :
    CertifiedOriginal Temporal robustness ∧ r12_06_oldReport ∧ r12_06_oldRelease ∧
      r12_06_oldParent staleParentRules :=
  row06OfR9 R9A.certifiedR9A R9.certifiedR9B

#print axioms row01
#print axioms row02
#print axioms row06

end Engine.V7.Contracts.Proofs.R12a
