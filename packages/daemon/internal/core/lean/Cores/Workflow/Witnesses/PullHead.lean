import Cores.Workflow.PullHeadRules

/-!
# The states of a pull request that moved after the pass and of an approval behind the head (INFRA-6532)

The progress proof's exclusions `PullMovedAfterPass` and `ApprovalNotAtHead` each name a state the copy at
`infra-6532/settle-fixpoint` e35f4e35 leaves with no next move (`local/progress-open-exclusions.md`, items 1 and 2;
`Cores/Workflow/ProgressCloseCx.lean:255-269` and `:517-544` on `infra-6532/progress` at 248b4b43, ported here word for
word). Under LEGION's decisions of 2026-12-18 08:34Z the settle moves each:

- `pullMoved_moves`: task `a` implements, passed at `h1`, the read of its own head `h1` stands, and its own pull request
  is open at `h2`. The settle returns it to its implementation: running at place 1, its count of returns raised, its
  implementer's start owed (M1).
- `approvalBehind_moves`: the merge task `m` waits at its gate at its review, approved at `h1`, while its own pull
  request stands at `h2`. The settle enters its review again: running at place 1, waiting for nothing, its reviewer's
  start owed (M1).
- `attesterMoved_rejoins`: a passed task `r` that implements nothing (a review that attests `d`), its own pull request
  moved from `h1` to `h2`. The settle rejoins it: running at its review, waiting for the join of its next attempt
  (M5), a join asked.

`gate_moved_rejoins`, the trace both exclusions share in every state Go can load: `m` = [review, merge] needs `d` and
waits at its review for the merge's gate, joined at `h1`, its pull request open at `h1` and its review approved at `h1`,
while another task is open, so the gate is shut. One GitHub write moves `m`'s pull request to `h2` and puts a person's
approval at `h2` on its reviewer row (`EngineWrite.gitHub`; `GitHubWrite`, `Fact.lean:103-115` on
`infra-6532/progress`); the other task then finishes. The approval is of the pull request's head, so the review is not
entered again; before the decisions `m` moved on, `passAttested` recorded no head for a waiting task, the gate stayed
shut on `passedHeadCurrent`, and `m` waited forever. Now `rejoinsUnread` looks at the merge task at its gate
(GateRules' change for `GateUnreadable`, merged here) and takes it as moved: the settle rejoins `m` (M5).
`gate_atHead_moves` is the control: the same state before the push (pull request and approval at `h1`) moves `m` on to
its merge.

`readAnswer_guard`: the engine's guard (`PullHeadRules.ReadAnswerOK`) refuses the read answer the progress proof's
`fact_pullMovedAfterPass` writes (the pull request moved to `h2` before the read of `h1` was answered), and takes the
same answer where the pull request stands at `h1`.
-/

namespace Workflow.Witnesses.PullHead

open Workflow Workflow.PullHeadRules Workflow.SettleAttest Workflow.Rows

/-! ## The steps -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", attests := true }

def reviewPlain : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-! ## A pull request that moved after the pass (`ProgressCloseCx.lean:253-269`) -/

/-- Task `a` implements, passed at `h1`, joined at `h1`, and the read of its own head `h1` stands; its own pull
request is open at `h2`. -/
def movedTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h1", joinedHead := "h1",
    joinedInputs := [{ key := "head:a", head := "h1" }], pullState := PullRequestOpen, pullHead := "h2",
    readComparedKnown := true }

/-- The run of `a`'s implementation, entry 1, stands in the generation's runs. -/
def implRun : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true,
                         phase := Implementing }

def pullMoved : State :=
  { (default : State) with attests := true, tasks := [movedTask], runs := [implRun], runningAgentsKnown := true }

/-- Before the read of `a`'s head is answered: `a`'s read is due. -/
def pullMovedUnread : State := { pullMoved with tasks := [{ movedTask with joinedInputs := [] }] }

/-- The answer of the read of `a`'s head `h1` (`movedFact`, `ProgressCloseCx.lean:272-274`). -/
def movedAnswer : List Input := [{ key := "head:a", head := "h1" }]

/-- A covered own head with no compared-input read and no current run. -/
def coveredUnreadTask : Task :=
  { movedTask with pullHead := "h1", readComparedKnown := false }

def coveredUnread : State :=
  { pullMoved with tasks := [coveredUnreadTask], runs := [] }

/-- The old covered-head premise is insufficient: this task is unreadable and its implementation returns. -/
theorem coveredUnread_returns :
    ownHeadCovered coveredUnreadTask = true ∧ joinedCurrent coveredUnread.tasks coveredUnreadTask = true ∧
    implementationInputs coveredUnread.tasks coveredUnreadTask = [] ∧ readStands coveredUnread coveredUnreadTask = false ∧
    unreadable coveredUnread coveredUnreadTask = true ∧ returnsLacking coveredUnread coveredUnreadTask = true ∧
    UnreadRules.movedCase coveredUnread coveredUnreadTask = false ∧
    ((settle coveredUnread 300).1.tasks.getD 0 default).state = TaskRunning ∧
    (settle coveredUnread 300).1.owed.any (fun o => o.task == "a" && o.role == Implementer) = true := by
  decide +kernel

/-! ## An approval that is not at the head (`ProgressCloseCx.lean:516-544`) -/

/-- Task `d` implements and is done. -/
def doneInput : Task :=
  { (default : Task) with id := "d", line := [implStep], «at» := 1, state := TaskDone, passedHead := "hd", joinedHead := "hd" }

/-- The merge task `m` needs `d`; it waits at its merge's gate at its review, place 1, joined at `h1` (its own head's
read stands, and `d` at `hd`); its own pull request has no recorded state and stands at `h2`. -/
def approvedMerge : Task :=
  { (default : Task) with
    id := "m", line := [reviewPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["d"], joinedHead := "h1", joinedInputs := [{ key := "d", head := "hd" }, { key := "head:m", head := "h1" }],
    pullHead := "h2", readCompared := [{ key := "d", head := "hd" }], readComparedKnown := true }

/-- The run of `m`'s review, entry 1, stands in the generation's runs. -/
def reviewRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Reviewer, claim := "r", entry := 1, given := true,
                         phase := Reviewing }

/-- `m`'s review row is completed and approved at `h1`. -/
def approvalBehind : State :=
  { (default : State) with
    attests := true, tasks := [doneInput, approvedMerge], runs := [reviewRun], runningAgentsKnown := true,
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, completed := 5, commit := "h1",
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h1" } }] }

/-! ## A passed attester whose own pull request moved -/

/-- Task `r` reviews `d` and attests it, implements nothing, passed at place 1, joined at `h1` (the read of its own
head `h1` stands, and `d` at `hd`); its own pull request is open at `h2`. -/
def movedAttester : Task :=
  { (default : Task) with
    id := "r", line := [reviewStep], «at» := 1, state := TaskPassed, needs := ["d"], passedHead := "h1",
    joinedHead := "h1", joinedInputs := [{ key := "d", head := "hd" }, { key := "head:r", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readCompared := [{ key := "d", head := "hd" }],
    readComparedKnown := true }

/-- The run of `r`'s review, entry 1, stands in the generation's runs. -/
def attesterRun : Run :=
  { (default : Run) with task := "r", place := 1, role := Reviewer, claim := "r", entry := 1, given := true,
                         phase := Reviewing }

def attesterMoved : State :=
  { (default : State) with
    attests := true, tasks := [doneInput, movedAttester], runs := [attesterRun], runningAgentsKnown := true }

/-! ## The merge task at its gate after a push with an approval of the new head -/

/-- `m` = [review, merge] needs `d` and waits at its review for the merge's gate, joined at `h1` (the read of its own
head `h1` stands, and `d` at `hd`); its own pull request is open at `head`. -/
def gateTask (head : String) : Task :=
  { (default : Task) with
    id := "m", line := [reviewPlain, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
    needs := ["d"], joinedHead := "h1", joinedInputs := [{ key := "d", head := "hd" }, { key := "head:m", head := "h1" }],
    pullState := PullRequestOpen, pullHead := head, readCompared := [{ key := "d", head := "hd" }],
    readComparedKnown := true }

/-- `m`'s reviewer row, completed at `h1`, with an approval of `head` (a person's, `person`). -/
def gateRow (head : String) (person : Bool) : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, completed := 5, commit := "h1",
    decision := { (default : ReviewDecision) with state := DecisionApproved, head, person } }

/-- After the push: `m`'s pull request at `h2`, a person's approval at `h2`, every other task done. -/
def gateMoved : State :=
  { (default : State) with
    attests := true, tasks := [doneInput, gateTask "h2"], runs := [reviewRun], runningAgentsKnown := true,
    rows := [gateRow "h2" true] }

/-- Before the push: `m`'s pull request and its approval at `h1`, every other task done. -/
def gateAtHead : State :=
  { (default : State) with
    attests := true, tasks := [doneInput, gateTask "h1"], runs := [reviewRun], runningAgentsKnown := true,
    rows := [gateRow "h1" false] }

/-- An implementing task whose unreported review has a person's approval at its current head. -/
def heldApproval : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, generation := 3,
    pullRequest := { (default : PullRequest) with
      state := PullRequestOpen, head := "h1", repo := "o/r", number := 12, task := "z",
      mergeState := MergeStateClean },
    tasks := [{ (default : Task) with
      id := "z", line := [implStep, reviewPlain, mergeStep],
      «at» := 2, state := TaskRunning, wait := WaitAttestation, passedHead := "h1", joinedHead := "h1",
      joinedInputs := [{ key := "head:z", head := "h1" }], pullState := PullRequestOpen, pullHead := "h1",
      readComparedKnown := true }],
    runs := [{ (default : Run) with
      task := "z", place := 2, role := Reviewer, claim := "r",
      entry := 1, given := true, phase := Reviewing }],
    rows := [{ (default : Row) with
      task := "z", place := 2, role := Reviewer, completed := 5,
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h1", person := true } }] }

/-- Re-entry preserves the person's approval for the new review, without counting the old completion. -/
theorem heldApproval_reenters :
    ((settle heldApproval 300).1.tasks.getD 0 default).wait = "" ∧
    ((settle heldApproval 300).1.tasks.getD 0 default).«at» = 2 ∧
    ((settle heldApproval 300).1.rows.getD 0 default).decision =
      { (default : ReviewDecision) with state := DecisionApproved, head := "h1", person := true } ∧
    ((settle heldApproval 300).1.rows.getD 0 default).completed = 0 ∧
    (settle heldApproval 300).1.owed.any (fun o => o.task == "z" && o.place == 2 && o.role == Reviewer) = true := by
  decide +kernel

/-- The approval waits for a report and decides the round when that report names the approved head. -/
theorem heldApproval_decides_round :
    let s := (settle heldApproval 300).1
    let row := rowAt s.rows "z" 2 Reviewer
    (pullRound 301 row row.decision (some s.pullRequest) true).outcome = .roundOpen ∧
    (pullRound 301 { row with commit := "h1", record := "new" } row.decision
      (some s.pullRequest) true).outcome = .roundApproved := by
  decide +kernel

/-! ## The states keep the rows' contract and are in the decided cases -/

theorem pullMoved_contract : Contract pullMoved := by
  unfold Contract ImplementsAtSteps
  decide +kernel

theorem approvalBehind_contract : Contract approvalBehind := by
  unfold Contract ImplementsAtSteps
  decide +kernel

theorem attesterMoved_contract : Contract attesterMoved := by
  unfold Contract ImplementsAtSteps
  decide +kernel

theorem gateMoved_contract : Contract gateMoved := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- `a` is in the decided return case. -/
theorem pullMoved_case : MovedCase pullMoved (pullMoved.tasks.getD 0 default) := by decide +kernel

/-- `m` is in the decided case of a review entered again. -/
theorem approvalBehind_case : ReentersReview approvalBehind (approvalBehind.tasks.getD 1 default) := by
  decide +kernel

/-- `r` is in the decided rejoin case. -/
theorem attesterMoved_case : MovedAttesterCase attesterMoved (attesterMoved.tasks.getD 1 default) := by
  decide +kernel

/-! ## The settle moves each state of the sheet -/

/-- The Settle event's answer (`step` at `EventSettle`, Go's `settle`). -/
def settled (s : State) : State × List Effect := settle s 300

/-- `pullMoved`: the settle returns `a` to its implementation, running at place 1 and waiting for nothing, its count
of returns raised, and owes its implementer's start there (M1). Before the decisions the settle left the state as it
was (`Faults.PullMovedStays.control`). -/
theorem pullMoved_moves :
    ((settled pullMoved).1.tasks.getD 0 default).state = TaskRunning ∧
    ((settled pullMoved).1.tasks.getD 0 default).wait = "" ∧
    ((settled pullMoved).1.tasks.getD 0 default).«at» = 1 ∧
    ((settled pullMoved).1.tasks.getD 0 default).pass = 1 ∧
    (settled pullMoved).1.owed.any (fun o => o.task == "a" && o.place == 1 && o.role == Implementer) = true := by
  decide +kernel

/-- `approvalBehind`: the settle enters `m`'s review again, running at place 1 and waiting for nothing, and owes its
reviewer's start there (M1). Before the decisions the settle left the state as it was
(`Faults.ApprovalBehindWaits.control`). -/
theorem approvalBehind_moves :
    ((settled approvalBehind).1.tasks.getD 1 default).state = TaskRunning ∧
    ((settled approvalBehind).1.tasks.getD 1 default).wait = "" ∧
    ((settled approvalBehind).1.tasks.getD 1 default).«at» = 1 ∧
    (settled approvalBehind).1.owed.any (fun o => o.task == "m" && o.place == 1 && o.role == Reviewer) = true := by
  decide +kernel

/-- `attesterMoved`: the settle rejoins `r`, running at its review and waiting for the join of its next attempt (M5),
and asks that join. -/
theorem attesterMoved_rejoins :
    ((settled attesterMoved).1.tasks.getD 1 default).state = TaskRunning ∧
    ((settled attesterMoved).1.tasks.getD 1 default).wait = WaitJoin ∧
    ((settled attesterMoved).1.tasks.getD 1 default).«at» = 1 ∧
    (settled attesterMoved).2.any (fun f => f.kind == EffectJoin && f.join.task == "r") = true := by
  decide +kernel

/-! ## The merge task at its gate after a push with an approval of the new head -/

/-- `m` is in the decided rejoin case at its gate, and not in the case of a review entered again: its approval is of
its pull request's head. -/
theorem gateMoved_case :
    MovedAttesterCase gateMoved (gateMoved.tasks.getD 1 default) ∧
      ¬ ReentersReview gateMoved (gateMoved.tasks.getD 1 default) := by
  decide +kernel

/-- `gateMoved`: the merge task `m`, implementing nothing, waits at its gate after the push moved its pull request to
`h2` with a person's approval at `h2`. Its pull request moved after its pass, and `rejoinsUnread` looks at the merge
task at its gate (GateRules' change for `GateUnreadable`, merged here), so the settle rejoins `m`: running at its
review, waiting for the join of its next attempt (M5), a join asked. Before the decisions the settle left the state as
it was (`Faults.PullMovedStays.refutes_gate`). -/
theorem gate_moved_rejoins :
    ((settled gateMoved).1.tasks.getD 1 default).state = TaskRunning ∧
    ((settled gateMoved).1.tasks.getD 1 default).wait = WaitJoin ∧
    ((settled gateMoved).1.tasks.getD 1 default).«at» = 1 ∧
    (settled gateMoved).2.any (fun f => f.kind == EffectJoin && f.join.task == "m") = true := by
  decide +kernel

/-- The control of `gate_moved_rejoins`: before the push, the pull request and the approval at `h1`, the settle moves
`m` on: it passes its review and stands at its merge, place 2. The rejoin is the moved pull request's alone. -/
theorem gate_atHead_moves :
    ((settled gateAtHead).1.tasks.getD 1 default).«at» = 2 ∧
    ((settled gateAtHead).1.tasks.getD 1 default).wait ≠ WaitAttestation := by
  decide +kernel

/-! ## The answer of the read of a task's head -/

/-- The engine's guard refuses the read answer of the progress proof's `fact_pullMovedAfterPass` (`a`'s pull request
open at `h2`, the read of `h1`), and takes the same answer where the pull request stands at `h1`. -/
theorem readAnswer_guard :
    ¬ ReadAnswerOK pullMovedUnread 0 movedAnswer ∧
    ReadAnswerOK { pullMovedUnread with tasks := [{ movedTask with joinedInputs := [], pullHead := "h1" }] } 0
      movedAnswer := by
  decide +kernel

/-- info: 'Workflow.Witnesses.PullHead.pullMoved_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullMoved_moves
/-- info: 'Workflow.Witnesses.PullHead.coveredUnread_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms coveredUnread_returns
/-- info: 'Workflow.Witnesses.PullHead.heldApproval_reenters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms heldApproval_reenters
/-- info: 'Workflow.Witnesses.PullHead.heldApproval_decides_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms heldApproval_decides_round

end Workflow.Witnesses.PullHead
