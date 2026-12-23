import Engine.Proofs.R12a.Originals
import Engine.Proofs.R12a.ParentFair
import Engine.Proofs.R12a.ReportFair

namespace Engine.V7.Contracts.Proofs.R12a

/-- The same universal original discharges the original arm of each of the
three exact controls. The named owner certificates remain explicit here. -/
theorem row06OfR9 (start : R9A) (duties : R9B) :
    CertifiedOriginal Temporal robustness ∧ r12_06_oldReport ∧ r12_06_oldRelease ∧
      r12_06_oldParent staleParentRules := by
  have original := originalRobustnessOfR9 start duties
  exact ⟨original, ReportFork.exactLateReportOfRobustness original,
    oldReleaseControlOfRobustness original, ParentFair.exactParentOfRobustness original⟩

#print axioms row06OfR9

end Engine.V7.Contracts.Proofs.R12a
