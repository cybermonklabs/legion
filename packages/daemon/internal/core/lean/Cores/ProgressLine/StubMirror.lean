import Cores.Workflow.Step

/-! Diagnostic only: names and signatures missing from main's mirror.
These opaque bodies permit a dependency census; they prove nothing and must not enter the integration branch.
-/

namespace ProgressLine.Workflow
open _root_.Workflow

opaque ownEvidenceStaleAt (s : State) (t : Task) (p : Int64) (id : String) : Bool := by sorry
opaque ownEvidenceStale (s : State) (t : Task) : Bool := by sorry
opaque reenterReview (st : Stepping) (ti : Nat) : Stepping := by sorry
opaque settlePass (st : Stepping) : Stepping := by sorry
opaque rerunDone (st : Stepping) : Stepping := by sorry
opaque settlePassDone (st : Stepping) : Stepping := by sorry
opaque settleRounds : Nat → Stepping → Stepping := by sorry
opaque runsAt (tasks : List Task) (p : Phase) (role : String) : Bool := by sorry
opaque appliedOf (applied : List Applied) (key : String) : Applied × Bool := by sorry
opaque WriteKeyReused : String := by sorry
opaque WriteFailed : String := by sorry
opaque passesHeadless (s : State) (t : Task) (stands : Phase) (row : Row) (r : Report) : Bool := by sorry
opaque passHead (t : Task) (step : LineStep) (row : Row) : String := by sorry
opaque retryChangedWords (issue : String) : String := by sorry
opaque writeFailedWords (issue : String) : String := by sorry
opaque joinWaitingWords (issue task : String) : String := by sorry
opaque mergeNoPullRequestWords (issue task : String) : String := by sorry
opaque EventRestart : EventKind := by sorry
opaque NewRestart (at_ : Core.Time) : Event := by sorry
opaque WriteNone : String := by sorry
opaque WriteWritten : String := by sorry
opaque atMergePull (st : Stepping) (t : Task) (pr : PullRequest) : Stepping := by sorry
opaque endMergeRun (st : Stepping) (r : OpenRun) : Stepping := by sorry
opaque openMergeRun (s : State) (t : Task) : Option OpenRun := by sorry
opaque carriedUnmerged (u : Task) : Bool := by sorry
opaque gateReadLacksHead (s : State) (t : Task) : Bool := by sorry
opaque heldAttestationHeads (s : State) (t : Task) : Bool := by sorry
opaque joinIds (tasks : List Task) (t : Task) : List String := by sorry
opaque passHeadOf (t : Task) (row : Row) : String := by sorry
opaque passRecordsHead (s : State) (t : Task) : Bool := by sorry
opaque pullMovedAfterPass (t : Task) : Bool := by sorry
opaque recorded (s : State) (r : Report) : Bool := by sorry
opaque rerunStep (s0 : State) (st : Stepping) (t : Task) : Stepping := by sorry
opaque rerunsDone (s : State) (t : Task) : Bool := by sorry

end ProgressLine.Workflow

namespace Workflow.Report
opaque write (r : Report) : String := by sorry
end Workflow.Report

namespace Workflow.Task
opaque endedUnmerged (t : Task) : Bool := by sorry
end Workflow.Task
