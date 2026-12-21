import Cores.PlanAlign.Anchors
import Cores.PlanAlign.Gaps

namespace Cores.PlanAlign

/-- Keep matching identities as anchors, then treat paired steps in each gap as changes. -/
def alignPlanSteps (old : List OldPlanStep) (next : List PlanStepKey) : List Pair :=
  render 0 0 old.length next.length (anchors old next)

/-- Each old index occurs exactly once, in ascending order when additions are omitted. -/
theorem align_previous (old : List OldPlanStep) (next : List PlanStepKey) :
    (alignPlanSteps old next).filterMap Prod.fst = List.range' 0 old.length := by
  simpa [alignPlanSteps] using render_previous (anchors_ordered old next)

/-- Each new index occurs exactly once, in ascending order when removals are omitted. -/
theorem align_next (old : List OldPlanStep) (next : List PlanStepKey) :
    (alignPlanSteps old next).filterMap Prod.snd = List.range' 0 next.length := by
  simpa [alignPlanSteps] using render_next (anchors_ordered old next)

theorem align_anchor_mem {old : List OldPlanStep} {next : List PlanStepKey} {a : Anchor}
    (h : a ∈ anchors old next) :
    ((some a.previous, some a.next) : Pair) ∈ alignPlanSteps old next :=
  render_anchor_mem h

end Cores.PlanAlign
