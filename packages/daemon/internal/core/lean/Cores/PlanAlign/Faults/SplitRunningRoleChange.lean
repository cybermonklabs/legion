import Cores.PlanAlign

namespace Cores.PlanAlign.Faults.SplitRunningRoleChange

/-- Fault: a change to a running step's next role ends its attempt and adds a new step. -/
def split (old : List OldPlanStep) (next : List PlanStepKey) : List Pair :=
  (alignPlanSteps old next).flatMap fun pair =>
    match pair with
    | (some i, some j) =>
      match old[i]?, next[j]? with
      | some a, some b =>
        if a.running && a.identity.role != b.role then [(some i, none), (none, some j)] else [pair]
      | _, _ => [pair]
    | _ => [pair]

private def oldSteps : List OldPlanStep :=
  [⟨⟨"implementer", ""⟩, true, true⟩, ⟨⟨"tester", ""⟩, false, false⟩]

private def newSteps : List PlanStepKey := [⟨"X", ""⟩, ⟨"tester", ""⟩]

theorem running_role_change_retains_attempt :
    alignPlanSteps oldSteps newSteps = [(some 0, some 0), (some 1, some 1)] := by decide

theorem split_running_role_change_refuted :
    split oldSteps newSteps = [(some 0, none), (none, some 0), (some 1, some 1)] ∧
      split oldSteps newSteps ≠ alignPlanSteps oldSteps newSteps := by decide

end Cores.PlanAlign.Faults.SplitRunningRoleChange
