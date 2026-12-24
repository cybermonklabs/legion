import Engine.Proofs.R12b2.WorkerDeadlineEarlyEnd
import Engine.Proofs.R12b2.WorkerDeadlineTrace
import Engine.Proofs.R12b2.WorkerDeadlineControls
import Engine.Proofs.R12b2.WorkerDeadlineModeTail
import Engine.Proofs.R12b2.WorkerDeadlineNoResponse

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

theorem priorSourceMeetsRetirementDeadline (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ¬ WorkerDeadline r (project r input) ∧ WorkerDeadlineWithRetirement r (project r input) := by
  obtain ⟨r, boot, fit, fair, old, combined⟩ := WorkerDeadlineTrace.belowBudgetEndMeetsCombinedWorkerDeadline merge
  exact ⟨r, _, boot, fit, fair, old, combinedImpliesRetirement combined⟩

theorem ordinaryEndMeetsRetirementDeadline (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ¬ WorkerDeadline r (project r input) ∧ WorkerDeadlineWithRetirement r (project r input) := by
  obtain ⟨r, boot, fit, fair, old, _, combined⟩ := WorkerDeadlineEarlyEnd.earlyEndMeetsCombinedWorkerDeadline merge
  exact ⟨r, _, boot, fit, fair, old, combinedImpliesRetirement combined⟩

#print axioms priorSourceMeetsRetirementDeadline
#print axioms ordinaryEndMeetsRetirementDeadline

end Engine.V7.Proofs.R12b2
