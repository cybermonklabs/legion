import Cores.Workflow.DispositionTransfer

/-!
# TransferUnrecorded: today's give of the issue's branch, which records no disposition

INFRA-6532, guarantee 8's disposition part. Today's `AssignTaskBranch` (`record/plan_tasks.go:16-134` at daemon-cutover
1f57adef and at main 689380f4) gives a re-admitted generation's first start the issue's branch, which holds the head the
earlier run left (`DispositionTransfer.lean`), and records nothing (`DispositionTransfer.today`). In LEGION's case
(`addedFirst`: the earlier run's `a` left `ha` on `legion/<KEY>`; the new generation's plan holds `0`, which sorts first
and left nothing, and `a`), `0` starts first and takes `legion/<KEY>`: `ha` is now held by `0`, and no disposition binds
it.

- `refutes : ¬ StartsCover today`, and `refutes_step : ¬ StepCovers today`: the statements `decided_starts_cover` and
  `decided_step` prove for the decided rule, refuted for today's.
- `control`: the same check passes on the same case under the decided rule (`0` takes the issue's branch with the
  transfer of `ha` keyed by `a` at generation 1 and bound to `0`), and passes today's rule where the head's own task
  starts first (`ownFirst`): the check fails for the missing disposition, not for every give of the issue's branch.
-/

namespace Workflow.Faults.TransferUnrecorded

open Workflow Workflow.DispositionTransfer

/-- `addedFirst` after `0`'s start under today's rule: `0` holds the issue's branch, and nothing is recorded. -/
theorem today_takes : starts today addedFirst ["0"] =
    { addedFirst with rows := [⟨"0", some .issue⟩, ⟨"a", none⟩], gave := [(.issue, false)] } := by decide

/-- Today's rule fails the guarantee over a re-admitted generation's starts. -/
theorem refutes : ¬ StartsCover today := fun h =>
  absurd (h addedFirst ["0", "a"] cases_readmitted.1) (by decide)

/-- Today's give fails the step the decided rule keeps. -/
theorem refutes_step : ¬ StepCovers today := fun h =>
  absurd (h addedFirst (write today addedFirst "0" .issue) "0" .issue (readmitted_covers cases_readmitted.1).1
    (readmitted_covers cases_readmitted.1).2 (by decide)).2 (by decide)

/-- The earlier run's `a` left `ha` on the issue's branch, and `a` sorts first in the new generation's plan. -/
def ownFirst : Names :=
  { rows := [⟨"a", none⟩, ⟨"z", none⟩], gave := [], carried := [], left := [⟨1, "a", .issue, "ha"⟩], dispositions := [] }

/-- The control: on LEGION's case the decided rule covers `ha` by the plan's transfer disposition, and where the head's
own task starts first today's rule covers it with nothing recorded. -/
theorem control :
    AllCovered (starts decided addedFirst ["0", "a"]) ∧
      (starts decided addedFirst ["0", "a"]).dispositions = [⟨⟨1, "a"⟩, "ha", .issue, .transferred, "0"⟩] ∧
      Readmitted ownFirst ∧ AllCovered (starts today ownFirst ["a", "z"]) ∧
      (starts today ownFirst ["a", "z"]).dispositions = [] := by decide

/-- info: 'Workflow.Faults.TransferUnrecorded.today_takes' does not depend on any axioms -/
#guard_msgs in #print axioms today_takes
/-- info: 'Workflow.Faults.TransferUnrecorded.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.TransferUnrecorded.refutes_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes_step
/-- info: 'Workflow.Faults.TransferUnrecorded.control' depends on axioms: [propext] -/
#guard_msgs in #print axioms control

end Workflow.Faults.TransferUnrecorded
