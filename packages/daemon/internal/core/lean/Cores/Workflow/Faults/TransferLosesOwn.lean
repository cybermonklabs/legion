import Cores.Workflow.DispositionTransfer

/-!
# TransferLosesOwn: plan version 122's transfer disposition with today's names, which loses the first task's own head

INFRA-6532, guarantee 8's disposition part; Main's (2) of 2026-12-18. `DispositionTransfer.planOnly` records the plan's
transfer disposition (dispatch://INFRA-3570/artifact/plan-md, version 122, p-disposition) but gives names as today's
`AssignTaskBranch` does (`record/plan_tasks.go:71-121` at 1f57adef and 689380f4): by start order, which is the task ids'
order (`record/plan.go:1103-1104`). In the swap (`swap`: the earlier run's `a` left `ha` on `legion/<KEY>`, and `0`, which
a later version added and which sorts first, left `h0` on `legion/<KEY>.0`; `swap_reachable` reaches it), `0` starts first
and takes the issue's branch, the transfer of `ha` to `0` recorded; `h0` is left on `legion/<KEY>.0` with no task and no
disposition: `0` holds another branch, and no task of the generation takes that name again.

- `refutes : ¬ StartsCover planOnly`, and `refutes_step : ¬ StepCovers planOnly`.
- `lost`: the state that run leaves: `0` on the issue's branch, `a` on `legion/<KEY>.a`, one transfer, and no row
  holding `legion/<KEY>.0`.
- `control`: the plan's rule covers LEGION's case, where the first task left nothing; and the decided rule covers the
  swap, each task taking its own branch again with nothing transferred. The check fails for the lost head, not for the
  plan's transfer.
-/

namespace Workflow.Faults.TransferLosesOwn

open Workflow Workflow.DispositionTransfer

/-- The state the plan's rule leaves after the swap's starts: `h0` is on a name no row holds, and its own task holds
another. -/
theorem lost :
    starts planOnly swap ["0", "a"] =
      { swap with rows := [⟨"0", some .issue⟩, ⟨"a", some (.give "a" 1)⟩],
                  gave := [(.issue, false), (.give "a" 1, false)],
                  dispositions := [⟨⟨1, "a"⟩, "ha", .issue, .transferred, "0"⟩] } ∧
      holderIn (starts planOnly swap ["0", "a"]).rows (.give "0" 1) = none ∧
      ¬ Covered (starts planOnly swap ["0", "a"]) ⟨1, "0", .give "0" 1, "h0"⟩ := by decide

/-- The plan's rule alone fails the guarantee over a re-admitted generation's starts. -/
theorem refutes : ¬ StartsCover planOnly := fun h =>
  absurd (h swap ["0", "a"] cases_readmitted.2) (by decide)

/-- The plan's rule alone fails the step the decided rule keeps. -/
theorem refutes_step : ¬ StepCovers planOnly := fun h =>
  absurd (h swap (write planOnly swap "0" .issue) "0" .issue (readmitted_covers cases_readmitted.2).1
    (readmitted_covers cases_readmitted.2).2 (by decide)).2 (by decide)

/-- The control: the plan's rule covers LEGION's case, and the decided rule covers the swap. -/
theorem control :
    AllCovered (starts planOnly addedFirst ["0", "a"]) ∧ AllCovered (starts decided swap ["0", "a"]) ∧
      (starts decided swap ["0", "a"]).dispositions = [] := by decide

/-- info: 'Workflow.Faults.TransferLosesOwn.lost' does not depend on any axioms -/
#guard_msgs in #print axioms lost
/-- info: 'Workflow.Faults.TransferLosesOwn.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.TransferLosesOwn.refutes_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes_step
/-- info: 'Workflow.Faults.TransferLosesOwn.control' does not depend on any axioms -/
#guard_msgs in #print axioms control

end Workflow.Faults.TransferLosesOwn
