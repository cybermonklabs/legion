import Cores.PlanAlign

namespace Cores.PlanAlign

private def role (r : String) : PlanStepKey := ⟨r, ""⟩

theorem running_wins_crossed_anchors :
    alignPlanSteps [⟨role "a", false, true⟩, ⟨role "b", true, true⟩] [role "b", role "a"] =
      [(some 0, none), (some 1, some 0), (none, some 1)] := by decide

theorem gap_pairs_first_not_running :
    alignPlanSteps [⟨role "a", false, false⟩, ⟨role "b", true, true⟩, ⟨role "c", false, false⟩]
      [role "x"] = [(some 0, some 0), (some 1, none), (some 2, none)] := by decide

end Cores.PlanAlign
