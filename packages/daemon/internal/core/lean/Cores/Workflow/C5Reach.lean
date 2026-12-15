import Cores.Workflow.ProofsBase

/-! # C5Reach: event-relative entry set

The entry set of a step is the set of `(task, place)` pairs that the event enters.
For a report event, it includes the report's selected task at its next place (moveOn,
returnWork, settleRound), and any task waiting for attestation that settleAttestations
enters. For a pull request event, it includes the selected task at its next place (moveOn).

This module re-exports `ProofsBase.report_taken` as `Finishes` for C5's use, since C5
already imports C5Reach. The entry-set predicates live in C5Frames and are checked
directly in the strengthened `moot_only_at_withdrawal` proof by the `Ok` invariant.
-/

namespace Workflow.C5Reach

/-- info: 'Workflow.report_taken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.report_taken

end Workflow.C5Reach
