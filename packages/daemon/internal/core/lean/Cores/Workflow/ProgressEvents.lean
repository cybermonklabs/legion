import Cores.Workflow.ProgressClose

namespace Workflow.ProgressEntry

open Progress

/-- The group entry branch needs a join in the task's line. -/
theorem enterRest_group_has_join {t : Task} (hg : (grouped t && isStepPlace t t.«at») = true) :
    ∃ lineStep ∈ t.line, lineStep.together = true :=
  grouped_has_join (Bool.and_eq_true_iff.mp hg).1

/-- info: 'Workflow.ProgressEntry.enterRest_group_has_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterRest_group_has_join


end Workflow.ProgressEntry

namespace Workflow.ProgressEvents

open Progress

/-- The pull request's group settle needs a join in the affected task's line. -/
theorem groupEvent_has_join {s : State} {p : PullRequestEvent} (h : groupEvent s p = true) :
    ∃ lineStep ∈ (s.tasks.getD (taskIndex s.tasks p.task).1 default).line, lineStep.together = true := by
  unfold groupEvent at h
  exact grouped_has_join (Bool.and_eq_true_iff.mp h).2

/-- info: 'Workflow.ProgressEvents.groupEvent_has_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms groupEvent_has_join


end Workflow.ProgressEvents

namespace Workflow.ProgressReport

open Progress

/-- The standing-member report branch needs a join in the reporting task's line. -/
theorem report_member_has_join {s : State} {ti : Nat} {m : Int64}
    (hs : memberStanding (s.tasks.getD ti default) m = true) :
    ∃ lineStep ∈ (s.tasks.getD ti default).line, lineStep.together = true :=
  grouped_has_join (memberStanding_parts hs).2.2.1

/-- info: 'Workflow.ProgressReport.report_member_has_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_member_has_join


end Workflow.ProgressReport
