import Engine.Proofs.R9A.Certificate
import Engine.Proofs.R9.R9BAssembly
import Engine.Proofs.R9.NoStrandingLocal
import Engine.Proofs.R9BSilent.SilentReplacement
import Engine.Proofs.R12a.GrantCrash
import Engine.Proofs.R12a.WakeFair
import Engine.Proofs.R12a.Row06

namespace Engine.V7.Contracts.Proofs.R12a

/-- Combine the owner’s no-stranding proof with the parent timer property. -/
theorem r9BWithSilent (silent : CertifiedOriginal Temporal SilentReplacement) : R9B := by
  intro r input boot causal service
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact ⟨R9.r9BOfSilentReplacement r input boot causal service (silent r input boot causal service),
    R9.certifiedParentTimerSafe r input configured⟩

theorem row01OfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    R9A ∧ r12_01_startOwed ∧ r12_01_grantCrash :=
  StartFork.row01OfR9A (R9A.r9AOfLiveDelivery live)

theorem row02OfSilentReplacement (silent : CertifiedOriginal Temporal SilentReplacement) :
    R9B ∧ r12_02_answerWithoutArchitect ∧
      r12_02_replaceDuringWait { fleet := .replacesPersonWait } ∧
      r12_02_dropWaitSlot { fleet := .releasesSlotOnRegisteredWait } :=
  PersonWaitTape.row02OfR9B (r9BWithSilent silent)

theorem row06OfRemainingServices (live : CertifiedOriginal Temporal LiveDelivery)
    (silent : CertifiedOriginal Temporal SilentReplacement) :
    CertifiedOriginal Temporal robustness ∧ r12_06_oldReport ∧ r12_06_oldRelease ∧
      r12_06_oldParent staleParentRules :=
  row06OfR9 (R9A.r9AOfLiveDelivery live) (r9BWithSilent silent)

theorem row02 :
    R9B ∧ r12_02_answerWithoutArchitect ∧
      r12_02_replaceDuringWait { fleet := .replacesPersonWait } ∧
      r12_02_dropWaitSlot { fleet := .releasesSlotOnRegisteredWait } :=
  row02OfSilentReplacement R9BSilent.certifiedSilentReplacement

theorem row06OfLiveDelivery (live : CertifiedOriginal Temporal LiveDelivery) :
    CertifiedOriginal Temporal robustness ∧ r12_06_oldReport ∧ r12_06_oldRelease ∧
      r12_06_oldParent staleParentRules :=
  row06OfRemainingServices live R9BSilent.certifiedSilentReplacement

#print axioms r9BWithSilent
#print axioms row01OfLiveDelivery
#print axioms row02OfSilentReplacement
#print axioms row06OfRemainingServices
#print axioms row02
#print axioms row06OfLiveDelivery

end Engine.V7.Contracts.Proofs.R12a
