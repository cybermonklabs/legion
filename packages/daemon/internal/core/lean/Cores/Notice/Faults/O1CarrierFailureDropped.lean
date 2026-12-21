import Cores.Notice.Carrier
import Cores.Notice.Cases

namespace Notice.Faults.O1CarrierFailureDropped

open Notice.Cases

private def dropped : CarrierStep := fun l s e =>
  { carrierStep l s e with outage := none }

private def before : State := after [ctlUp, .raise 1 r1 .plain 0]

/-- A failed issue write still needs a shared outage contribution after the notice has left. -/
theorem refutes : ¬ CarrierFailureFeedsOutage dropped := by
  intro h
  have hf := (h l before (.failed 1 .issue 1)).2
  cases hf

/-- Both failed carriers use the same project outage output; neither sends the notice again. -/
theorem control :
    lastEffects [ctlUp, .raise 1 r1 .plain 0] = [.issue 1, .alert 1] ∧
    (carrierStep l before (.failed 1 .issue 1)).outage = some ⟨1, .issue⟩ ∧
    (carrierStep l before (.failed 1 .alert 1)).outage = some ⟨1, .alert⟩ ∧
    (carrierStep l before (.failed 1 .issue 1)).effects = [] ∧
    (carrierStep l before (.failed 1 .alert 1)).effects = [] ∧
    (carrierStep l before (.failed 1 .issue 1)).state.notices = [] ∧
    (carrierStep l before (.failed 1 .alert 1)).state.notices = [] := by
  decide +kernel

/--
info: 'Notice.Faults.O1CarrierFailureDropped.refutes' does not depend on any axioms
-/
#guard_msgs in #print axioms refutes

end Notice.Faults.O1CarrierFailureDropped
