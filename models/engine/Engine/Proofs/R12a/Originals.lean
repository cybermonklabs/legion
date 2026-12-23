import Engine.Proofs.R12a.ParentCurrency
import Engine.Proofs.R12a.ReportCurrent
import Engine.Proofs.R12a.ReleaseSafety
import Engine.Proofs.R12a.StopArrival
import Engine.Proofs.R12a.StaleRelease

namespace Engine.V7.Contracts.Proofs.R12a

/-- Combine the approved progress certificates with the composed runner's
local currency properties. No extra hypothesis is imposed on either run. -/
theorem originalRobustnessOfR9 (start : R9A) (duties : R9B) : CertifiedOriginal Temporal robustness := by
  intro r input boot causal fair
  exact ⟨(start r input boot causal fair).1, (duties r input boot causal fair).1,
    originalReportCurrent r, originalReleaseSafe r, originalParentCurrency r⟩

theorem oldReleaseControlOfR9 (start : R9A) (duties : R9B) : r12_06_oldRelease :=
  oldReleaseControlOfRobustness (originalRobustnessOfR9 start duties)

theorem originalIdentityOfCertificates (ownership : R9Ownership) (start : R9A)
    (epoch : CertifiedOriginal Temporal (fun r _ => EpochSafe r)) : CertifiedOriginal Temporal identity := by
  intro r input boot causal fair
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact ⟨ownership r input boot causal trivial, (start r input boot causal fair).1.1,
    epoch r input boot causal fair, originalRetirement r configured (project r input)⟩

#print axioms originalRobustnessOfR9
#print axioms oldReleaseControlOfR9
#print axioms originalIdentityOfCertificates

end Engine.V7.Contracts.Proofs.R12a
