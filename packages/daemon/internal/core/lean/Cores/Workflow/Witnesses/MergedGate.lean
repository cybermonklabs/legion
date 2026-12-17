import Cores.Workflow.Witnesses.OwnHeadRead

/-!
# The table of the merge's gate for a task whose own pull request merged (LEGION, 2026-12-17 04:13Z)

LEGION's decision of 2026-12-17 04:13Z (INFRA-3570), after cybermonklabs/legion#9982's review: a task that merges and
whose own pull request merged to main stands as merged at its merge's gate, so its merge moves the issue to verifying
also where the read of its own head lacks one of its inputs (the spec's R7 and R24 at v104); a merge into another
issue's branch is no merge of the task's work (v105). Each case is read on the copy's step at a `Settle`.

The fixture: a plan that attests; `a` implements and is done at `head-a`; `m` implements, needs `a`, merges, and waits
for attestation at its implementing place 1, before its merge at place 2, its implementer's row completed at `h`, its
pass at `h`; the read of `h` stands, and lacks `a` (`lackingRead`) or holds it (`holdingRead`). The issue's pull request,
which the move into the merge reads, is `m`'s own pull request #7 in the state its case names.

- `merged_lacking_moves`: `m`'s pull request merged to main, the read lacking `a`: the gate lets `m` through, and its
  merge takes the merge already made: `m` is verifying at its merge, the phase-finished notice, `take_merge` of #7 and
  the end of its step. Before the decision `m` waited there forever (`Faults/MergedGateWaits.lean`).
- `merged_holding_moves`: the same with the read holding `a`: the same answer, as before the decision.
- `open_lacking_returns`: `m`'s pull request open, the read lacking `a`: the settle returns `m` to its implementation
  step, its count of returns raised, its start owed carrying `h` as the head that failed (LEGION 2026-12-16 22:53Z).
- `issue_base_lacking_returns`: `m`'s pull request merged into another issue's branch, the read lacking `a`: no merge
  of `m`'s work (v105), so the settle returns `m` as in `open_lacking_returns`, and it does not stand as merged.
- `merged_unread_moves`: `m`'s pull request merged to main and no read of `h`: `m` stands as merged at the gate whatever
  a read would find, so it moves as in `merged_lacking_moves`; the read of `h` is still asked first, as wherever the
  gate is read (LEGION 2026-12-15 22:33Z).
- `merged_unloaded_owes_merger`: as `merged_lacking_moves`, but the state holds no pull request of the issue (what the
  runner loads for a `Settle` where no task is held for its children): the gate lets `m` through and its merge is
  entered as a merge not yet made: the merger is owed at place 2.
- `issue_base_passed_returns`: #9982's `c`, passed with its read lacking `a`, its pull request merged into another
  issue's branch: it does not stand as on main (v105), so the settle returns it, where `read_lacking_input_keeps_passed`
  leaves `c` whose pull request merged to main.
-/

namespace Workflow.Witnesses.MergedGate

open Workflow Workflow.Witnesses.OwnHeadRead

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- The read of `h` that found `a` missing. -/
def lackingRead : List Input := [{ key := "head:m", head := "h" }]

/-- The read of `h` that found `a` at `head-a`. -/
def holdingRead : List Input := [{ key := "a", head := "head-a" }, { key := "head:m", head := "h" }]

/-- `m` at the merge's gate, with the record `inputs`, its own pull request in state `pull` at `h`, merged into another
issue's branch where `intoBase`. -/
def mTask (inputs : List Input) (pull : String) (intoBase : Bool) : Task :=
  { (default : Task) with
    id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"], passedHead := "h",
    joinedHead := "h", joinedInputs := inputs, pullState := pull, pullHead := "h",
    pullMergedIntoIssueBase := intoBase, line := [implStep, mergeStep] }

/-- `m`'s own pull request #7 as the issue's. -/
def mPull (pull : String) (intoBase : Bool) : PullRequest :=
  { (default : PullRequest) with
    state := pull, head := "h", repo := "o/r", number := 7, task := "m", mergedIntoIssueBase := intoBase }

def atGate (inputs : List Input) (pull : String) (intoBase : Bool) (issuePull : PullRequest) : State :=
  { (default : State) with
    attests := true, issue := "L-1", generation := 1, owner := "arch",
    tasks := [aTask, mTask inputs pull intoBase],
    pullRequest := issuePull,
    rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1, commit := "h" }],
    runs := [{ (default : Run) with
      task := "m", place := 1, role := Implementer, claim := "impl-m", entry := 1, given := true }] }

/-- `m`'s pull request merged to main, the read lacking `a`. -/
def mergedLacking : State := atGate lackingRead PullRequestMerged false (mPull PullRequestMerged false)

/-- `m`'s pull request merged to main, the read holding `a`. -/
def mergedHolding : State := atGate holdingRead PullRequestMerged false (mPull PullRequestMerged false)

/-- What the start of a returned `m` carries: its own head as the head that failed. -/
def mFailed : FailedInput := { (default : FailedInput) with task := "m", place := 1, input := "m", head := "h" }

def mergedLackingOut : State × List Effect := step mergedLacking (NewSettle 100)

theorem merged_lacking_moves :
    (mergedLackingOut.1.tasks.getD 1 default).«at» = 2 ∧
    (mergedLackingOut.1.tasks.getD 1 default).state = TaskVerifying ∧
    (mergedLackingOut.1.tasks.getD 1 default).wait = "" ∧ (mergedLackingOut.1.tasks.getD 1 default).pass = 0 ∧
    mergedLackingOut.2.map (·.kind) = [EffectNotice, EffectTakeMerge, EffectEndStep] ∧
    (mergedLackingOut.2.getD 1 default).merge.number = 7 ∧ (mergedLackingOut.2.getD 1 default).step.task = "m" ∧
    (mergedLackingOut.2.getD 1 default).step.place = 2 := by
  decide +kernel

def mergedHoldingOut : State × List Effect := step mergedHolding (NewSettle 100)

theorem merged_holding_moves :
    (mergedHoldingOut.1.tasks.getD 1 default).«at» = 2 ∧
    (mergedHoldingOut.1.tasks.getD 1 default).state = TaskVerifying ∧
    (mergedHoldingOut.1.tasks.getD 1 default).wait = "" ∧
    mergedHoldingOut.2 = mergedLackingOut.2 := by
  decide +kernel

/-- What a returned `m` reads: running at place 1, its count of returns raised, waiting for nothing, its start owed at
place 1 moved back, carrying `h` as the head that failed. -/
def ReturnedM (o : State × List Effect) : Prop :=
  (o.1.tasks.getD 1 default).state = TaskRunning ∧ (o.1.tasks.getD 1 default).«at» = 1 ∧
    (o.1.tasks.getD 1 default).pass = 1 ∧ (o.1.tasks.getD 1 default).wait = "" ∧
    o.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (o.2.getD 0 default).owe.task = "m" ∧
    (o.2.getD 0 default).owe.place = 1 ∧ (o.2.getD 0 default).owe.movedBack = true ∧
    (o.2.getD 0 default).owe.failed = mFailed

instance (o : State × List Effect) : Decidable (ReturnedM o) := by unfold ReturnedM; infer_instance

def openLackingOut : State × List Effect :=
  step (atGate lackingRead PullRequestOpen false (mPull PullRequestOpen false)) (NewSettle 100)

theorem open_lacking_returns : ReturnedM openLackingOut := by
  decide +kernel

def issueBaseLackingOut : State × List Effect :=
  step (atGate lackingRead PullRequestMerged true (mPull PullRequestMerged true)) (NewSettle 100)

theorem issue_base_lacking_returns : ReturnedM issueBaseLackingOut := by
  decide +kernel

def mergedUnreadOut : State × List Effect :=
  step (atGate [] PullRequestMerged false (mPull PullRequestMerged false)) (NewSettle 100)

theorem merged_unread_moves :
    (mergedUnreadOut.1.tasks.getD 1 default).«at» = 2 ∧
    (mergedUnreadOut.1.tasks.getD 1 default).state = TaskVerifying ∧
    mergedUnreadOut.2.map (·.kind) = [EffectReadInputs, EffectNotice, EffectTakeMerge, EffectEndStep] ∧
    (mergedUnreadOut.2.getD 0 default).inputs = { task := "m", attempt := 0, position := 1, entry := 1 } := by
  decide +kernel

def mergedUnloadedOut : State × List Effect :=
  step (atGate lackingRead PullRequestMerged false default) (NewSettle 100)

theorem merged_unloaded_owes_merger :
    (mergedUnloadedOut.1.tasks.getD 1 default).«at» = 2 ∧
    (mergedUnloadedOut.1.tasks.getD 1 default).state = TaskRunning ∧
    (mergedUnloadedOut.1.tasks.getD 1 default).wait = "" ∧
    mergedUnloadedOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (mergedUnloadedOut.2.getD 0 default).owe.task = "m" ∧ (mergedUnloadedOut.2.getD 0 default).owe.place = 2 ∧
    (mergedUnloadedOut.2.getD 0 default).owe.role = Merger := by
  decide +kernel

/-- #9982's `c`, passed with its read lacking `a`, its pull request merged into another issue's branch. -/
def cIssueBase : State :=
  { withC lacking PullRequestMerged with
    tasks := [aTask, { cTask lacking PullRequestMerged with pullMergedIntoIssueBase := true }] }

def cIssueBaseOut : State × List Effect := step cIssueBase (NewSettle 100)

theorem issue_base_passed_returns :
    (cIssueBaseOut.1.tasks.getD 1 default).state = TaskRunning ∧ (cIssueBaseOut.1.tasks.getD 1 default).«at» = 1 ∧
    (cIssueBaseOut.1.tasks.getD 1 default).pass = 1 ∧
    cIssueBaseOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (cIssueBaseOut.2.getD 0 default).owe.failed = cFailed := by
  decide +kernel

/-- info: 'Workflow.Witnesses.MergedGate.merged_lacking_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_lacking_moves
/-- info: 'Workflow.Witnesses.MergedGate.merged_holding_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_holding_moves
/-- info: 'Workflow.Witnesses.MergedGate.open_lacking_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_lacking_returns
/--
info: 'Workflow.Witnesses.MergedGate.issue_base_lacking_returns' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms issue_base_lacking_returns
/-- info: 'Workflow.Witnesses.MergedGate.merged_unread_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_unread_moves
/--
info: 'Workflow.Witnesses.MergedGate.merged_unloaded_owes_merger' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merged_unloaded_owes_merger
/--
info: 'Workflow.Witnesses.MergedGate.issue_base_passed_returns' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms issue_base_passed_returns

end Workflow.Witnesses.MergedGate
