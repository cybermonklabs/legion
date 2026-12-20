import Cores.Workflow.Step

/-!
# The report alone decides a step of a task whose own work is on main

INFRA-3570 spec v135, "A review round" ("No review on GitHub decides a round or passes the step"; "Work on main")
and its line 658 ("A step that attests and fails a task whose work is already on main ... makes no call: its fail
stands, and Legion records the defect from it"), as LEGION ruled on 2026-12-20 at 11:43:33Z, 11:46:41Z and 12:06:10Z.
A pass records nothing and the task moves on; a fail records the defect of each failed task on main and the task
moves on, its run ending failed, and the step's agent is told once, under the told record of the fail. No request
for changes on GitHub, on the task's own pull request or a linked one, records a defect, decides the round, holds the
completion, or refuses it.

Each case is Go's `TestTheReportAloneDecidesAStepOfWorkOnMain` (`work_on_main_verdict_table_test.go`) at the same
state and event: with `m`'s work on main by the loader's ancestry fact (`case_*`), and the control, the same state
without the fact, which is the rule for work not on main, unchanged (`control_*`).
-/

namespace Workflow.Witnesses.WorkOnMainVerdict

open Workflow

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true,
                                type := TypeImplementation }
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true, type := TypeTesting }
def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

def decision (state head : String) : ReviewDecision :=
  { (default : ReviewDecision) with state, head, body := "review body" }

def linkedRejected : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "l1", repo := "o/r", number := 13, mergeState := MergeStateClean,
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "l1", body := "L: fix this" } }

/-- Go's `msImplementing` with `m`'s own pull request open, `m` at place 2 of `line`, whose step there is of `role`
worked by `claim`, its row there holding decision `d`; and the ancestry fact `onMain` on `m`. -/
def start (line : List LineStep) (role claim : String) (d : ReviewDecision) (linked : List PullRequest)
    (attests onMain : Bool) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests, movedAt := 100,
    pullRequest := { (default : PullRequest) with
      state := PullRequestOpen, head := "m1", repo := "o/r", number := 12, task := "m", mergeState := MergeStateClean },
    tasks := [{ (default : Task) with
      id := "m", line, «at» := 2, state := TaskRunning, passedHead := "m1", joinedHead := "m1",
      joinedInputs := [{ key := "head:m", head := "m1" }], readComparedKnown := true, pullState := PullRequestOpen,
      pullHead := "m1", passedHeadOnMain := onMain }],
    runs := [{ (default : Run) with task := "m", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "m", place := 2, role, claim, entry := 1, given := true }],
    rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, commit := "m1", completed := 50 },
             { (default : Row) with task := "m", place := 2, role, decision := d }],
    linked }

/-- Go's `wovReview`: `m`'s reviewer's completion at `m1` with `verdict`. -/
def review (verdict : String) : Event :=
  NewReport 200 { (default : Report) with
    key := "rev-1", claim := "v", role := Reviewer, task := "m", generation := 3, serving := 3, entry := 1, commit := "m1",
    summary := "review", body := "{\"review\":1}", record := "rec-rev", version := 1, session := "s-rev", verdict }

/-- Go's `msTesterReport "m" "m1" []`: `m`'s tester's fail at `m1`. -/
def testFail : Event :=
  NewReport 200 { (default : Report) with
    key := "test-1", claim := "t", role := Tester, task := "m", generation := 3, serving := 3, entry := 1, commit := "m1",
    verdict := VerdictFail, summary := "tests fail", body := "{\"test\":1}", record := "rec-test", version := 1,
    session := "s-test" }

/-- Go's `wovOutcome`: the refusal's code; each recorded defect (task, role, head); each told record's key; each role
message (claim, body); the end of `m`'s run (result, returned to); whether the answer waits on the round; and `m`'s
place, state and pass. -/
structure Outcome where
  refused : List String
  defects : List (String × String × String)
  told : List String
  tells : List (String × String)
  ended : List (String × Int64)
  waits : Bool
  place : Int64
  state : TaskState
  pass : Int64
  deriving DecidableEq, Repr

def outcome (out : State × List Effect) : Outcome :=
  let m := (out.1.tasks.find? (·.id == "m")).getD default
  { refused := (out.2.filter (·.kind == EffectRefuse)).map (·.refuse.code)
    defects := (out.2.filter (·.kind == EffectRecordDefect)).map fun e => (e.defect.task, e.defect.role, e.defect.head)
    told := out.1.told.map (·.key)
    tells := (out.2.filter (·.kind == EffectRoleMessage)).map fun e => (e.message.to, e.message.body)
    ended := (out.2.filter fun e => e.kind == EffectEndStep && e.step.task == "m").map fun e => (e.step.result, e.step.returnedTo)
    waits := out.2.any fun e => e.kind == EffectRound || e.kind == EffectNotice && e.notice.kind == NoticeReviewStuck
    place := m.«at», state := m.state, pass := m.pass }

def implTest : List LineStep := [implStep, testStep]
def implReview : List LineStep := [implStep, reviewStep]
def implReviewMerge : List LineStep := [implStep, reviewStep, mergeStep]

/-- The told record of a fail given at `m1` on `m`'s own pull request. -/
def ownTold : String := "L-7:3:m:1:0:task m's pull request:m1"

def ownFailTell : String :=
  "The fail of task m's step at head m1 stands, and task m's own work is already on main, so no return can take that work back. " ++
    "Legion recorded a defect of the issue for it, which the issue's next change carries."

def ownRequestTell : String :=
  "A review of task m's pull request at head m1 requested changes in task m's step. Task m's own work is already on main, " ++
    "and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. " ++
    "A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back."

def linkedRequestTell : String :=
  "A review of o/r#13 at head l1 requested changes in task m's step. Task m's own work is already on main, " ++
    "and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. " ++
    "A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back."

def moved (ended : List (String × Int64)) (place : Int64) (state : TaskState) : Outcome :=
  { refused := [], defects := [], told := [], tells := [], ended, waits := false, place, state, pass := 0 }

def returned : Outcome := { moved [(ResultFailed, 1)] 1 TaskRunning with pass := 1 }

/-! ## A pass while GitHub requests changes on `m`'s own pull request records nothing and moves on (G6) -/

theorem case_pass_beside_own_request :
    outcome (step (start implReview Reviewer "v" (decision DecisionChangesRequested "m1") [] true true) (review VerdictPass)) =
      { moved [(ResultPassed, 0)] 2 TaskPassed with told := [ownTold], tells := [("v", ownRequestTell)] } := by
  decide +kernel

theorem control_pass_beside_own_request :
    outcome (step (start implReview Reviewer "v" (decision DecisionChangesRequested "m1") [] true false) (review VerdictPass)) =
      returned := by
  decide +kernel

/-! ## A fail with no request for changes records one defect, on a plan that does not attest (G6) -/

theorem case_fail_without_request_no_attest :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m1") [] false true) (review VerdictFail)) =
      { moved [(ResultFailed, 0)] 2 TaskDone with defects := [("m", Reviewer, "m1")], told := [ownTold],
                                                   tells := [("v", ownFailTell)] } := by
  decide +kernel

theorem control_fail_without_request_no_attest :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m1") [] false false) (review VerdictFail)) =
      moved [(ResultPassed, 0)] 2 TaskDone := by
  decide +kernel

/-! ## A fail while GitHub approves is taken and records one defect (G5) -/

theorem case_fail_beside_approval :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m1") [] true true) (review VerdictFail)) =
      { moved [(ResultFailed, 0)] 2 TaskPassed with defects := [("m", Reviewer, "m1")], told := [ownTold],
                                                     tells := [("v", ownFailTell)] } := by
  decide +kernel

theorem control_fail_beside_approval :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m1") [] true false) (review VerdictFail)) =
      { moved [] 2 TaskRunning with refused := ["FAILED_TASKS_NEED_REJECTION"] } := by
  decide +kernel

/-! ## A pass with no decision on GitHub, or an approval of another head, moves on (G4) -/

theorem case_pass_undecided :
    outcome (step (start implReview Reviewer "v" default [] true true) (review VerdictPass)) =
      moved [(ResultPassed, 0)] 2 TaskPassed := by
  decide +kernel

theorem control_pass_undecided :
    (outcome (step (start implReview Reviewer "v" default [] true false) (review VerdictPass))).waits = true ∧
      (outcome (step (start implReview Reviewer "v" default [] true false) (review VerdictPass))).ended = [] := by
  decide +kernel

theorem case_pass_approval_other_head :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m0") [] true true) (review VerdictPass)) =
      moved [(ResultPassed, 0)] 2 TaskPassed := by
  decide +kernel

theorem control_pass_approval_other_head :
    (outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m0") [] true false) (review VerdictPass))).waits =
      true := by
  decide +kernel

/-! ## A request for changes on a linked pull request records nothing and decides nothing (G1 as ruled at 12:06:10Z) -/

theorem case_pass_beside_linked_request :
    outcome (step (start implReviewMerge Reviewer "v" (decision DecisionApproved "m1") [linkedRejected] true true)
      (review VerdictPass)) =
      { moved [(ResultPassed, 0)] 3 TaskRunning with told := ["L-7:3:m:1:0:o/r#13:l1"], tells := [("v", linkedRequestTell)] } := by
  decide +kernel

theorem control_pass_beside_linked_request :
    outcome (step (start implReviewMerge Reviewer "v" (decision DecisionApproved "m1") [linkedRejected] true false)
      (review VerdictPass)) = returned := by
  decide +kernel

/-! ## A tester's fail of work on main tells its agent once (G7) -/

theorem case_tester_fail_tells_once :
    outcome (step (start implTest Tester "t" default [] true true) testFail) =
      { moved [(ResultFailed, 0)] 2 TaskPassed with defects := [("m", Tester, "m1")], told := [ownTold],
                                                     tells := [("t", ownFailTell)] } := by
  decide +kernel

theorem control_tester_fail_tells_once :
    outcome (step (start implTest Tester "t" default [] true false) testFail) = returned := by
  decide +kernel

/-! ## A fail beside a request for changes at its head records one defect and tells once (G7) -/

theorem case_fail_beside_own_request :
    outcome (step (start implReview Reviewer "v" (decision DecisionChangesRequested "m1") [] true true) (review VerdictFail)) =
      { moved [(ResultFailed, 0)] 2 TaskPassed with defects := [("m", Reviewer, "m1")], told := [ownTold],
                                                     tells := [("v", ownFailTell)] } := by
  decide +kernel

theorem control_fail_beside_own_request :
    outcome (step (start implReview Reviewer "v" (decision DecisionChangesRequested "m1") [] true false) (review VerdictFail)) =
      returned := by
  decide +kernel

end Workflow.Witnesses.WorkOnMainVerdict
