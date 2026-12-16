import Cores.Workflow.Rows.SettleWakeRepeat

/-!
# The planted fault of the repeated red settlement: the copy at ce5315f7 returns the task again

Task `a` stands at its implementation step at head `a1`. A red settlement (`lint`) returns it: the implementer's
start is owed, one round counted. A newer red settlement of the same head (`build` and `lint`) finds `a` still
current, so the copy's `head_failed` moots the owed start, owes the implementer again and counts a second round
(`double_return`). `RepeatRule` therefore fails for the copy (`refutes_copy`).
-/

namespace Workflow.Faults.SettleWakeRepeatToday

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.SettleWake

/-- The newer settlement of head `a1`: `build` and `lint` failing. -/
def again : Read := { settledAt "a1" [implStep] with failing := ["build", "lint"] }

/-- Reachable: two red settlements of one head start the implementer twice and count two rounds. -/
theorem double_return :
    startsOf implClaim (composeWith step ruleWake atImplementation 200 (settledAt "a1" [implStep])) +
        startsOf implClaim (composeWith step ruleWake
          (composeWith step ruleWake atImplementation 200 (settledAt "a1" [implStep])).core.1 300 again) = 2 ∧
      (taskAfter (composeWith step ruleWake
          (composeWith step ruleWake atImplementation 200 (settledAt "a1" [implStep])).core.1 300 again).core.1
          "a").rounds = 2 := by
  decide

/-- info: 'Workflow.Faults.SettleWakeRepeatToday.double_return' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms double_return

theorem refutes_copy : ¬ RepeatRule step ruleWake := by
  intro h
  have hf : CIFailure atImplementation (settledAt "a1" [implStep]) := by decide
  have hsame : SameHead (settledAt "a1" [implStep]) again := by decide
  have h1 := (h atImplementation 200 300 (settledAt "a1" [implStep]) again atImplementation_contract hf hsame).1
  exact absurd h1 (by decide)

/-- info: 'Workflow.Faults.SettleWakeRepeatToday.refutes_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_copy

end Workflow.Faults.SettleWakeRepeatToday
