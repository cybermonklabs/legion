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

/-- Go's `wovReview`: `task`'s reviewer's completion at `commit` with `verdict`, failing the tasks of `failed`. -/
def reviewOf (task commit verdict : String) (failed : List String) : Event :=
  NewReport 200 { (default : Report) with
    key := "rev-1", claim := "v", role := Reviewer, task, generation := 3, serving := 3, entry := 1, commit,
    summary := "review", body := "{\"review\":1}", record := "rec-rev", version := 1, session := "s-rev", verdict,
    failedTasks := failed }

/-- Go's `wovReview "m" "m1" verdict`: `m`'s reviewer's completion at `m1` with `verdict`, naming no task. -/
def review (verdict : String) : Event :=
  reviewOf "m" "m1" verdict []

/-- Go's `msTesterReport "m" "m1" []`: `m`'s tester's fail at `m1`. -/
def testFail : Event :=
  NewReport 200 { (default : Report) with
    key := "test-1", claim := "t", role := Tester, task := "m", generation := 3, serving := 3, entry := 1, commit := "m1",
    verdict := VerdictFail, summary := "tests fail", body := "{\"test\":1}", record := "rec-test", version := 1,
    session := "s-test" }

/-- Go's `wovOutcome`: the refusal's code; each recorded defect (task, role, head); each told record's key; each role
message (claim, body); the end of `task`'s run (result, returned to); whether the answer waits on the round; and `task`'s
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

def outcomeOf (task : String) (out : State × List Effect) : Outcome :=
  let t := (out.1.tasks.find? (·.id == task)).getD default
  { refused := (out.2.filter (·.kind == EffectRefuse)).map (·.refuse.code)
    defects := (out.2.filter (·.kind == EffectRecordDefect)).map fun e => (e.defect.task, e.defect.role, e.defect.head)
    told := out.1.told.map (·.key)
    tells := (out.2.filter (·.kind == EffectRoleMessage)).map fun e => (e.message.to, e.message.body)
    ended := (out.2.filter fun e => e.kind == EffectEndStep && e.step.task == task).map fun e => (e.step.result, e.step.returnedTo)
    waits := out.2.any fun e => e.kind == EffectRound || e.kind == EffectNotice && e.notice.kind == NoticeReviewStuck
    place := t.«at», state := t.state, pass := t.pass }

/-- `outcomeOf` the case task `m`. -/
def outcome (out : State × List Effect) : Outcome :=
  outcomeOf "m" out

/-- Go's `wovAttested`: each attestation `attester` keeps of its place `place`, as (task, verdict). -/
def attested (s : State) (attester : String) (place : Int64) : List (String × String) :=
  (s.evidence.filter fun a => a.attester == attester && a.position == place).map fun a => (a.task, a.verdict)

/-- Go's `wovIntegration`: `c`, which implements nothing and whose one step reviews `a`: `a` passed at `a1` with its own
pull request open, `c` joined at `c1` with `a` at `a1`, `c`'s own pull request open at `c1`, and `c`'s reviewer's row
holding `d`; and the ancestry fact `onMain` on `a`. -/
def integration (d : ReviewDecision) (onMain : Bool) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    pullRequest := { (default : PullRequest) with
      state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c", mergeState := MergeStateClean },
    tasks := [{ (default : Task) with
                id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
                joinedInputs := [{ key := "head:a", head := "a1" }], readComparedKnown := true,
                pullState := PullRequestOpen, pullHead := "a1", passedHeadOnMain := onMain },
              { (default : Task) with
                id := "c", line := [reviewStep], «at» := 1, state := TaskRunning, needs := ["a"], joinedHead := "c1",
                joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1, pullState := PullRequestOpen,
                pullHead := "c1" }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [{ (default : Row) with task := "c", place := 1, role := Reviewer, decision := d }] }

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

/-! ## A pass while GitHub requests changes on `m`'s own pull request records nothing and moves on (G6)

Its pass attests `m`, so `m` is done, as an approved round leaves it (`approveAttestation`, then `finishAttested`). -/

theorem case_pass_beside_own_request :
    outcome (step (start implReview Reviewer "v" (decision DecisionChangesRequested "m1") [] true true) (review VerdictPass)) =
      { moved [(ResultPassed, 0)] 2 TaskDone with told := [ownTold], tells := [("v", ownRequestTell)] } := by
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

/-- Go's `wovReview "m" "m1" VerdictFail "m"`: `m`'s reviewer's fail at `m1`, naming `m`. -/
def failNamingM : Event := reviewOf "m" "m1" VerdictFail ["m"]

/-! ## A fail naming `m` while GitHub approves is taken and records one defect (G5) -/

theorem case_fail_beside_approval :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m1") [] true true) failNamingM) =
      { moved [(ResultFailed, 0)] 2 TaskPassed with defects := [("m", Reviewer, "m1")], told := [ownTold],
                                                     tells := [("v", ownFailTell)] } := by
  decide +kernel

theorem control_fail_beside_approval :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m1") [] true false) failNamingM) =
      { moved [] 2 TaskRunning with refused := ["FAILED_TASKS_NEED_REJECTION"] } := by
  decide +kernel

/-! ## A pass with no decision on GitHub, or an approval of another head, moves on, done (G4) -/

theorem case_pass_undecided :
    outcome (step (start implReview Reviewer "v" default [] true true) (review VerdictPass)) =
      moved [(ResultPassed, 0)] 2 TaskDone := by
  decide +kernel

theorem control_pass_undecided :
    outcome (step (start implReview Reviewer "v" default [] true false) (review VerdictPass)) =
      { moved [] 2 TaskRunning with waits := true } := by
  decide +kernel

theorem case_pass_approval_other_head :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m0") [] true true) (review VerdictPass)) =
      moved [(ResultPassed, 0)] 2 TaskDone := by
  decide +kernel

theorem control_pass_approval_other_head :
    outcome (step (start implReview Reviewer "v" (decision DecisionApproved "m0") [] true false) (review VerdictPass)) =
      { moved [] 2 TaskRunning with waits := true } := by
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
      { moved [(ResultFailed, 0)] 2 TaskPassed with defects := [("m", Tester, "m1")],
                                                     told := ["L-7:3:m:tester:1:0:task m's pull request:m1"],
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

/-! ## The integration case: `c` reviews `a` alone, and `a`'s work is on main (G5 and G6)

`a`'s work is on main, so GitHub does not decide `c`'s step and `c`'s report does (LEGION 2026-12-20 18:41Z: for an
attester the work is its inputs). A request for changes on `c`'s own pull request decides nothing: `c`'s reviewer is told
once, in words that name the request and leave the verdict to the agent, and `c`'s pass moves it past its one step. A fail
of `a` beside an approval of `c` is taken, records `a`'s defect, tells `c`'s reviewer once, and `c` goes on past its one
step, its run ending failed. The controls, `a` not on main, are GitHub's rounds: the request fails `a` and returns it. -/

/-- The told record of a tell at `c1` on `c`'s own pull request. -/
def integrationTold : String := "L-7:3:c:1:1:task c's pull request:c1"

def inputFailTell : String :=
  "The fail of task c's step at head c1 stands, and the work of the tasks it fails, [a], is already on main, so no return can take that work back. " ++
    "Legion recorded a defect of the issue for each, which the issue's next change carries."

def inputRequestTell : String :=
  "A review of task c's pull request at head c1 requested changes in task c's step, and every task the request fails, [a], " ++
    "is already on main, so no return can take that work back. Nothing was sent back. Complete this step with your verdict: a pass records nothing, " ++
    "and a fail records a defect of the issue for each task it fails, which the issue's next change carries; name the tasks it fails where the step attests more than one."

theorem case_integration_pass_beside_request :
    outcomeOf "c" (step (integration (decision DecisionChangesRequested "c1") true) (reviewOf "c" "c1" VerdictPass [])) =
      { moved [(ResultPassed, 0)] 1 TaskPassed with told := [integrationTold], tells := [("v", inputRequestTell)] } := by
  decide +kernel

theorem control_integration_pass_beside_request :
    outcomeOf "c" (step (integration (decision DecisionChangesRequested "c1") false) (reviewOf "c" "c1" VerdictPass [])) =
      moved [(ResultFailed, 0)] 1 TaskRunning := by
  decide +kernel

theorem case_integration_fail_beside_approval :
    outcomeOf "c" (step (integration (decision DecisionApproved "c1") true) (reviewOf "c" "c1" VerdictFail ["a"])) =
      { moved [(ResultFailed, 0)] 1 TaskPassed with defects := [("a", Reviewer, "c1")], told := [integrationTold],
                                                     tells := [("v", inputFailTell)] } := by
  decide +kernel

theorem control_integration_fail_beside_approval :
    outcomeOf "c" (step (integration (decision DecisionApproved "c1") false) (reviewOf "c" "c1" VerdictFail ["a"])) =
      { moved [] 1 TaskRunning with refused := ["FAILED_TASKS_NEED_REJECTION"] } := by
  decide +kernel

/-! ## A reviewer's pass of work on main attests it

Go's `TestAReviewersPassOfWorkOnMainAttestsIt`: its report alone decides the round, so no approval on GitHub turns its
read into a pass (`approveAttestation`), and the task's cover at its own finish (`attesterCovered`) holds on the report.
The control, `m`'s work not on main, keeps the read the round's approval waits for. -/

theorem case_reviewer_pass_attests :
    attested (step (start implReview Reviewer "v" default [] true true) (review VerdictPass)).1 "m" 2 =
      [("m", VerdictPass)] := by
  decide +kernel

theorem control_reviewer_pass_attests :
    attested (step (start implReview Reviewer "v" default [] true false) (review VerdictPass)).1 "m" 2 =
      [("m", VerdictRead)] := by
  decide +kernel

/-! ## A reviewer's verdict on work not on main is read as none

Go's `TestAReviewersVerdictOnWorkNotOnMainIsReadAsNone`: the round stays GitHub's (`verdictOf`; INFRA-3570 plan task
p-mc-review-pass widens the read), so a completion of `task` at `commit` from `s` with the verdict fail or pass answers
as one with none, in what it moves, refuses, records, tells and attests. The `guard_` cases hold before the rule too:
there a request for changes, or a plan that does not attest, already read the verdict as none. -/

def readAsNone (s : State) (task commit : String) (place : Int64) : Prop :=
  ∀ verdict ∈ [VerdictFail, VerdictPass],
    outcomeOf task (step s (reviewOf task commit verdict [])) = outcomeOf task (step s (reviewOf task commit "" [])) ∧
      attested (step s (reviewOf task commit verdict [])).1 task place =
        attested (step s (reviewOf task commit "" [])).1 task place

instance (s : State) (task commit : String) (place : Int64) : Decidable (readAsNone s task commit place) := by
  unfold readAsNone; infer_instance

theorem case_none_beside_approval :
    readAsNone (start implReview Reviewer "v" (decision DecisionApproved "m1") [] true false) "m" "m1" 2 := by
  decide +kernel

theorem guard_none_beside_request :
    readAsNone (start implReview Reviewer "v" (decision DecisionChangesRequested "m1") [] true false) "m" "m1" 2 := by
  decide +kernel

theorem case_none_undecided :
    readAsNone (start implReview Reviewer "v" default [] true false) "m" "m1" 2 := by
  decide +kernel

theorem guard_none_beside_approval_no_attest :
    readAsNone (start implReview Reviewer "v" (decision DecisionApproved "m1") [] false false) "m" "m1" 2 := by
  decide +kernel

theorem case_none_integration_beside_approval :
    readAsNone (integration (decision DecisionApproved "c1") false) "c" "c1" 1 := by
  decide +kernel

/-! ## A review of work on main passes at its report's head

Go's `TestAReviewOfWorkOnMainPassesAtItsReportsHead` (spec v135, "A review round": "The report of the step's agent
moves the commit that the review step read to the head at which the agent reported"): `m`'s reviewer passes at `m1`
beside an approval of `m0`, and its run ends at `m1` and `m`'s joined head is `m1` (`endingOf`, `passAttested`). The
control is the same approval at `m0` on work not on main, which GitHub still decides: the reviewer's completion at `m1`
meets a round stuck on the approval set aside, and ends nothing. The fault the case catches is the approval's head
written over the report's for work on main. -/

/-- The commit each end of `m`'s run names, and `m`'s joined head. -/
def endedAt (out : State × List Effect) : List String × String :=
  ((out.2.filter fun e => e.kind == EffectEndStep && e.step.task == "m").map (·.step.commit),
    ((out.1.tasks.find? (·.id == "m")).getD default).joinedHead)

theorem case_review_passes_at_report_head :
    endedAt (step (start implReview Reviewer "v" (decision DecisionApproved "m0") [] true true) (review VerdictPass)) =
      (["m1"], "m1") := by
  decide +kernel

theorem control_review_passes_at_report_head :
    endedAt (step (start implReview Reviewer "v" (decision DecisionApproved "m0") [] true false) (review "")) =
      ([], "m1") := by
  decide +kernel

/-! ## An approved review with a fail verdict is taken as with none

Go's `TestApprovedReviewWithAFailVerdictIsTakenAsWithNone` (`approval_fail_input_test.go`): `d` reviews `a`, which passed
at `h1`, its reviewer's row approved at `h2`; `d`'s own work is not on main, so its reviewer's verdict gives the step
nothing yet (LEGION, 2026-12-20 12:42:04Z), and the report with the verdict fail is refused nothing and answers with the
effects of the report with none. The control is `TestApprovedReviewNamingItsInputFailedIsRefused`: the report that names
`a` failed is refused FAILED_TASKS_NEED_REJECTION, since GitHub still decides `d`'s round. -/

def approvedReview : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := MergeStateClean },
    tasks := [{ (default : Task) with
                id := "a", «at» := 1, state := TaskPassed, passedHead := "h1",
                line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "i",
                                                     implements := true }] },
              { (default : Task) with
                id := "d", «at» := 1, state := TaskRunning, needs := ["a"],
                line := [{ (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v",
                                                     attests := true }] }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "d", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [{ (default : Row) with
               task := "d", place := 1, role := Reviewer,
               decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" } }] }

/-- Go's `reviewerReportAt "h1"` with `verdict` and `failed`. -/
def reviewerAt (verdict : String) (failed : List String) : Event :=
  NewReport 200 { (default : Report) with
    key := Reviewer ++ "-1", claim := "v", role := Reviewer, task := "d", generation := 3, serving := 3, entry := 1,
    commit := "h1", body := "{}", record := "rec", version := 1, session := "s", verdict, failedTasks := failed }

theorem case_fail_verdict_beside_approval_as_none :
    (step approvedReview (reviewerAt VerdictFail [])).2.all (·.kind != EffectRefuse) = true ∧
      (step approvedReview (reviewerAt VerdictFail [])).2.map (·.kind) =
        (step approvedReview (reviewerAt "" [])).2.map (·.kind) := by
  decide +kernel

theorem control_naming_failed_beside_approval_refused :
    ((step approvedReview (reviewerAt "" ["a"])).2.filter (·.kind == EffectRefuse)).map (·.refuse.code) =
      ["FAILED_TASKS_NEED_REJECTION"] := by
  decide +kernel

/-! ## On main an approval on GitHub does not pass the step without the report

The last case of Go's `TestAReviewOfWorkOnMainPassesAtItsReportsHead` (spec v135, "A review round": "No review on GitHub
decides a round or passes the step"): `x` waits at its gate, its own pull request merged (so its work is on main), and
its reviewer's row holds an approval at `x2` with no completed report; the settle waits for the report and ends nothing
(`settleAttestations`). The control is its second control: the same gate off main (`x`'s pull request open), its
reviewer's row reported at `x0` and approved at `x1`, which the settle ends at the approval's head `x1`, as GitHub still
decides it. -/

/-- Go's `msWaitingAt` (`msWaitingOpen` where `pull` is open): `id`, of `line`, waits for its attestation at place
`place`, passed and joined at `x1`, its own pull request in state `pull` at `pullHead`, and `row` the row of its step
there. -/
def waitingAt (id : String) (line : List LineStep) (place : Int64) (pull pullHead : String) (row : Row) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    pullRequest := { (default : PullRequest) with
      state := pull, head := pullHead, repo := "o/r", number := 12, task := id, mergeState := MergeStateClean },
    tasks := [{ (default : Task) with
      id, line, «at» := place, state := TaskRunning, wait := WaitAttestation, passedHead := "x1", joinedHead := "x1",
      pullState := pull, pullHead }],
    runs := [{ (default : Run) with task := id, place, role := row.role, claim := row.claim, entry := 1, given := true }],
    rows := [row] }

/-- `x`'s reviewer's row at place 2: its report's commit and time of completion, and an approval at `head`. -/
def approvedRow (commit : String) (completed : Core.Time) (head : String) : Row :=
  { (default : Row) with
    task := "x", place := 2, role := Reviewer, claim := "v", commit, completed, decision := decision DecisionApproved head }

/-- The commit each end of `task`'s run names. -/
def endsOf (task : String) (out : State × List Effect) : List String :=
  (out.2.filter fun e => e.kind == EffectEndStep && e.step.task == task).map (·.step.commit)

theorem case_approval_without_report_waits_on_main :
    endsOf "x" (step (waitingAt "x" implReview 2 PullRequestMerged "x2" (approvedRow "" 0 "x2")) (NewSettle 300)) = [] := by
  decide +kernel

theorem control_approval_ends_at_its_head_off_main :
    endsOf "x" (step (waitingAt "x" implReview 2 PullRequestOpen "x1" (approvedRow "x0" 250 "x1")) (NewSettle 300)) =
      ["x1"] := by
  decide +kernel

/-! ## Off main an attester's review passes at its approval's head

Go's `TestAnAttestersReviewPassesAtItsApprovalHeadOffMain` (`passAttested`): `c` reviews `a`, whose work is not on main,
`c`'s own pull request approved at `c1`, and `c`'s reviewer reports at `a1`. The round passes on the approval, and `c`'s
step ends, `c` passed and joined at `c1`, its own approved head, not at `a1`, the head its report read. It held before the
rule too: the fault it catches is `passAttested` reading the report's head off main. -/

/-- Whether `task`'s run ended, and `task`'s passed and joined heads. -/
def passedAt (task : String) (out : State × List Effect) : Bool × String × String :=
  let t := (out.1.tasks.find? (·.id == task)).getD default
  (out.2.any fun e => e.kind == EffectEndStep && e.step.task == task, t.passedHead, t.joinedHead)

theorem guard_attester_review_passes_at_approval_head :
    passedAt "c" (step (integration (decision DecisionApproved "c1") false) (reviewOf "c" "a1" "" [])) =
      (true, "c1", "c1") := by
  decide +kernel

/-! ## Off main a reviewer's fail with no decision tells the owner the review is stuck

Go's `TestAReviewerFailOffMainWithNoDecisionTellsTheStuckRound`: off main a reviewer's verdict is read as none
(`verdictOf`), so its fail with no decision on GitHub leaves the round undecided, and Legion tells the owner the
review-stuck notice, as for a completion with no verdict (the control). The wait is not silent. It held before the rule
too (`dt-20261220t171614-aefbca80-run-compare-2985`): the fault it catches is the stuck round told to nobody. -/

/-- Whether the step told someone the review-stuck notice. -/
def toldStuck (out : State × List Effect) : Bool :=
  out.2.any fun e => e.kind == EffectNotice && e.notice.kind == NoticeReviewStuck && e.notice.to != ""

theorem guard_reviewer_fail_off_main_tells_stuck :
    toldStuck (step (start implReview Reviewer "v" default [] true false) (review VerdictFail)) = true := by
  decide +kernel

theorem control_reviewer_none_off_main_tells_stuck :
    toldStuck (step (start implReview Reviewer "v" default [] true false) (review "")) = true := by
  decide +kernel

/-! ## The linked tell keys on the head the linked review decided at

Go's `TestTheLinkedTellKeysOnTheDecisionHeadNotTheMovedPullHead` (`rejectedPull`): `m`'s work is on main and its round
holds a linked request for changes decided at `l1`, the linked pull request's head since moved to `l2`. The told key
names `l1`, as the engine's does, so one linked request tells once. -/

def movedLinked : PullRequest := { linkedRejected with head := "l2" }

theorem guard_linked_tell_keys_on_decision_head :
    (step (start implReviewMerge Reviewer "v" (decision DecisionApproved "m1") [movedLinked] true true)
      (review VerdictPass)).1.told.any (·.key == "L-7:3:m:1:0:o/r#13:l1") = true := by
  decide +kernel

/-! ## An attester's fail verdict of work on main, naming nothing, records one defect (M1)

Go's `an_integration_fail_verdict_of_work_on_main_naming_nothing_records_one_defect` and
`an_integration_fail_verdict_beside_a_github_request_of_work_on_main_records_one_defect` (LEGION 2026-12-20 18:36Z):
where GitHub does not decide the step (`githubDecides` false: `c`'s own work is not on main, but `a`, the one input it
attests, is), the report decides, so the reviewer's verdict is read there (`verdictOf`). `c`'s reviewer completes with
verdict fail and names no task: the fail of `c`'s one input stands, `a`'s defect is recorded, `c`'s reviewer is told once,
and `c` goes on past its one step, its run ending failed, with no decision on GitHub and beside a request for changes
alike. The controls, `a` not on main, are rounds GitHub decides: the verdict is read as none, so with no decision the
round waits, and beside the request the request fails `a` and returns it. -/

theorem case_integration_fail_verdict_naming_nothing :
    outcomeOf "c" (step (integration default true) (reviewOf "c" "c1" VerdictFail [])) =
      { moved [(ResultFailed, 0)] 1 TaskPassed with defects := [("a", Reviewer, "c1")], told := [integrationTold],
                                                     tells := [("v", inputFailTell)] } := by
  decide +kernel

theorem control_integration_fail_verdict_naming_nothing :
    outcomeOf "c" (step (integration default false) (reviewOf "c" "c1" VerdictFail [])) =
      { moved [] 1 TaskRunning with waits := true } := by
  decide +kernel

theorem case_integration_fail_verdict_beside_request :
    outcomeOf "c" (step (integration (decision DecisionChangesRequested "c1") true) (reviewOf "c" "c1" VerdictFail [])) =
      { moved [(ResultFailed, 0)] 1 TaskPassed with defects := [("a", Reviewer, "c1")], told := [integrationTold],
                                                     tells := [("v", inputFailTell)] } := by
  decide +kernel

theorem control_integration_fail_verdict_beside_request :
    outcomeOf "c" (step (integration (decision DecisionChangesRequested "c1") false) (reviewOf "c" "c1" VerdictFail [])) =
      moved [(ResultFailed, 0)] 1 TaskRunning := by
  decide +kernel

/-! ## A reviewer's pass naming a failed task is refused as a tester's is (L3)

Go's `TestAReviewersPassNamingAFailedTaskIsRefusedAsATestersIs` (LEGION 2026-12-20 18:36Z): a reviewer's completion whose
verdict is pass and that names failed tasks contradicts itself, and is refused FAILED_TASKS_NEED_FAILURE, the tester's
rule reused (`reportFails`: a reviewer's names count as a fail only without a pass verdict). `c` reviews `a`, `a` not on
main, with no decision; `c`'s reviewer passes naming `a`. The controls: the tester's same report (`c` tests `a`) is
refused the same code, and a reviewer's completion with no verdict naming `a` is taken as a fail of `a`, kept in `c`'s
evidence. The fault it catches is a reviewer's explicit pass taken as a fail because it named a task, which on main would
record a defect against the reviewer's pass. -/

/-- The codes of the refusals a step answers with. -/
def refusedOf (out : State × List Effect) : List String :=
  (out.2.filter (·.kind == EffectRefuse)).map (·.refuse.code)

/-- `integration` with `c` testing `a` instead of reviewing it. -/
def testerIntegration : State :=
  { integration default false with
    tasks := (integration default false).tasks.map fun u => if u.id == "c" then { u with line := [testStep] } else u,
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    rows := [] }

/-- `c`'s tester's completion at `commit` with `verdict`, failing the tasks of `failed`. -/
def testOf (commit verdict : String) (failed : List String) : Event :=
  NewReport 200 { (default : Report) with
    key := "test-1", claim := "t", role := Tester, task := "c", generation := 3, serving := 3, entry := 1, commit,
    summary := "test", body := "{\"test\":1}", record := "rec-test", version := 1, session := "s-test", verdict,
    failedTasks := failed }

theorem case_reviewer_pass_naming_refused :
    refusedOf (step (integration default false) (reviewOf "c" "c1" VerdictPass ["a"])) =
      ["FAILED_TASKS_NEED_FAILURE"] := by
  decide +kernel

theorem control_tester_pass_naming_refused :
    refusedOf (step testerIntegration (testOf "c1" VerdictPass ["a"])) = ["FAILED_TASKS_NEED_FAILURE"] := by
  decide +kernel

theorem control_reviewer_naming_without_verdict_taken :
    refusedOf (step (integration default false) (reviewOf "c" "c1" "" ["a"])) = [] ∧
      attested (step (integration default false) (reviewOf "c" "c1" "" ["a"])).1 "c" 1 = [("a", VerdictFail)] := by
  decide +kernel

/-! ## A report-decided attester passes at the head its review read

Go's `TestAReportDecidedAttesterPassesAtTheHeadItsReviewRead` (`passedReviewHead`): `c` reviews `a`, `a` on main, so
`c`'s report decides its step; `c` joined at `c1`, its own pull request stands at `c1`, GitHub's approval is at `c0`, and
`c`'s reviewer reports at `c1`. `c` passes and ends at `c1`, its joined head, the head its review read, not at the
set-aside approval's head. The control, `a` off main: GitHub decides the step, its approval is behind `c`'s head, so the
round waits and nothing ends. -/

/-- The commits each end of `c`'s run names, and `c`'s joined head. -/
def cEndedAt (out : State × List Effect) : List String × String :=
  (endsOf "c" out, ((out.1.tasks.find? (·.id == "c")).getD default).joinedHead)

theorem case_attester_passes_at_head_review_read :
    cEndedAt (step (integration (decision DecisionApproved "c0") true) (reviewOf "c" "c1" VerdictPass [])) =
      (["c1"], "c1") := by
  decide +kernel

theorem control_attester_round_waits_off_main :
    endsOf "c" (step (integration (decision DecisionApproved "c0") false) (reviewOf "c" "c1" VerdictPass [])) = [] := by
  decide +kernel

/-! ## An approval does not stand a report-decided attester's step

Go's `TestAnApprovalDoesNotStandAReportDecidedAttestersStep` (the settle's early wait reads `githubDecides`): `c` waits
for its attestation at its review, its reviewer's row approved at `c1`, `c`'s pull request's head, with no completion.
With `a` on main GitHub does not decide `c`'s step, so the approval stands nothing and the settle moves nothing. The
control, `a` off main: GitHub decides it, and its approval at the head moves `c` on. -/

/-- `integration` with `c` waiting for its attestation, its reviewer's row holding `d` and no completion. -/
def waitingIntegration (d : ReviewDecision) (onMain : Bool) : State :=
  { integration d onMain with
    tasks := (integration d onMain).tasks.map fun u => if u.id == "c" then { u with wait := WaitAttestation } else u }

/-- Whether the step ended `c`'s run. -/
def cEnded (out : State × List Effect) : Bool :=
  out.2.any fun e => e.kind == EffectEndStep && e.step.task == "c"

theorem case_approval_stands_nothing_on_main :
    cEnded (step (waitingIntegration (decision DecisionApproved "c1") true) (NewSettle 300)) = false := by
  decide +kernel

theorem control_approval_moves_off_main :
    cEnded (step (waitingIntegration (decision DecisionApproved "c1") false) (NewSettle 300)) = true := by
  decide +kernel

/-! ## A pass naming a task beside a request for changes is refused

The L3 test's new rows: `c`'s reviewer passes naming `a` beside a request for changes on GitHub. Off main the request
would have turned the pass into a fail of `a` (`reportFails`); the report's own pass that names a task is refused
FAILED_TASKS_NEED_FAILURE before its failure is read. With `a` on main it was refused before too (`guard_`). -/

theorem case_pass_naming_beside_request_refused :
    refusedOf (step (integration (decision DecisionChangesRequested "c1") false) (reviewOf "c" "c1" VerdictPass ["a"])) =
      ["FAILED_TASKS_NEED_FAILURE"] := by
  decide +kernel

theorem guard_pass_naming_beside_request_refused_on_main :
    refusedOf (step (integration (decision DecisionChangesRequested "c1") true) (reviewOf "c" "c1" VerdictPass ["a"])) =
      ["FAILED_TASKS_NEED_FAILURE"] := by
  decide +kernel

/-! ## A push after the review's pass

Go's `wovPushed` fixture: `c` on `line`, waiting for its attestation, its reviewer's row completed at `c1` and holding
`d`, its own pull request pushed to `c2` outside Legion where `pushed` holds, and `onMain` on `a`.

- `guard_push_after_approval_holds_github_decided`: Go's `TestAPushAfterTheApprovalHoldsTheGitHubDecidedAttester`. `a`
  off main, so GitHub decides `c`'s step; its approval at `c1` names a head the pull request left, so the settle holds
  `c` at its review: no end, no join. It held before the push fix too (a guard). The control moves `c` on, no push.
- `case_push_after_report_sends_back_to_review`: Go's `TestAPushAfterTheReportSendsAReportDecidedAttesterBackToReview`.
  `a` on main, so `c`'s report decides its step, but only for `c1`, the head its review read: once its pull request
  left it, the settle joins `c` again (attempt 2) for a review of `c2`, and no merge is taken. The control, no push,
  keeps `c` at its gate at `c1`, not joined again. -/

/-- Go's `wovPushed line d pushed`, with the ancestry fact `onMain` on `a`. -/
def pushedIntegration (line : List LineStep) (d : ReviewDecision) (pushed onMain : Bool) : State :=
  let s := integration d onMain
  { s with
    pullRequest := if pushed then { s.pullRequest with head := "c2" } else s.pullRequest,
    tasks := s.tasks.map fun u =>
      if u.id == "c" then { u with line, wait := WaitAttestation, pullHead := if pushed then "c2" else u.pullHead } else u,
    rows := s.rows.map fun r => { r with commit := "c1", record := "rec-rev", completed := 250 } }

/-- Whether the step asked any join. -/
def joinedAny (out : State × List Effect) : Bool :=
  out.2.any (·.kind == EffectJoin)

/-- The settle of `c` at its review, GitHub deciding (`a` off main), after a push where `pushed` holds. -/
def githubPushed (pushed : Bool) : State × List Effect :=
  step (pushedIntegration [reviewStep] (decision DecisionApproved "c1") pushed false) (NewSettle 300)

theorem guard_push_after_approval_holds_github_decided :
    cEnded (githubPushed true) = false ∧ joinedAny (githubPushed true) = false := by
  decide +kernel

theorem control_no_push_moves_github_decided :
    cEnded (githubPushed false) = true := by
  decide +kernel

/-- The settle of `c` at its review before its merge, its report deciding (`a` on main), after a push where `pushed`
holds. -/
def reportPushed (pushed : Bool) : State × List Effect :=
  step (pushedIntegration [reviewStep, mergeStep] default pushed true) (NewSettle 300)

/-- `c` as the step leaves it. -/
def cAfter (out : State × List Effect) : Task :=
  (out.1.tasks.find? (·.id == "c")).getD default

theorem case_push_after_report_sends_back_to_review :
    (reportPushed true).2.any (·.kind == EffectTakeMerge) = false ∧ (cAfter (reportPushed true)).joinAttempt = 2 ∧
      (cAfter (reportPushed true)).wait ≠ WaitAttestation ∧ joinedAny (reportPushed true) = true := by
  decide +kernel

theorem control_no_push_keeps_report_decided_at_gate :
    (cAfter (reportPushed false)).joinAttempt = 1 ∧ (cAfter (reportPushed false)).joinedHead = "c1" ∧
      joinedAny (reportPushed false) = false := by
  decide +kernel

/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_pass_beside_own_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_pass_beside_own_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_pass_beside_own_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_pass_beside_own_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_fail_without_request_no_attest' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_fail_without_request_no_attest
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_fail_without_request_no_attest' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_fail_without_request_no_attest
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_fail_beside_approval' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_fail_beside_approval
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_fail_beside_approval' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_fail_beside_approval
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_pass_undecided' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms case_pass_undecided
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_pass_undecided' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_pass_undecided
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_pass_approval_other_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_pass_approval_other_head
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_pass_approval_other_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_pass_approval_other_head
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_pass_beside_linked_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_pass_beside_linked_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_pass_beside_linked_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_pass_beside_linked_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_tester_fail_tells_once' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_tester_fail_tells_once
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_tester_fail_tells_once' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_tester_fail_tells_once
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_fail_beside_own_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_fail_beside_own_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_fail_beside_own_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_fail_beside_own_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_integration_pass_beside_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_integration_pass_beside_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_integration_pass_beside_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_integration_pass_beside_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_beside_approval' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_integration_fail_beside_approval
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_beside_approval' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_integration_fail_beside_approval
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_reviewer_pass_attests' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_reviewer_pass_attests
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_pass_attests' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_reviewer_pass_attests
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_none_beside_approval' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_none_beside_approval
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.guard_none_beside_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_none_beside_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_none_undecided' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms case_none_undecided
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.guard_none_beside_approval_no_attest' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_none_beside_approval_no_attest
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_none_integration_beside_approval' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_none_integration_beside_approval
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_review_passes_at_report_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_review_passes_at_report_head
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_review_passes_at_report_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_review_passes_at_report_head
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_fail_verdict_beside_approval_as_none' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_fail_verdict_beside_approval_as_none
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_naming_failed_beside_approval_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_naming_failed_beside_approval_refused
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_approval_without_report_waits_on_main' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_approval_without_report_waits_on_main
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_approval_ends_at_its_head_off_main' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_approval_ends_at_its_head_off_main
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.guard_attester_review_passes_at_approval_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_attester_review_passes_at_approval_head
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.guard_reviewer_fail_off_main_tells_stuck' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_reviewer_fail_off_main_tells_stuck
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_none_off_main_tells_stuck' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_reviewer_none_off_main_tells_stuck
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.guard_linked_tell_keys_on_decision_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_linked_tell_keys_on_decision_head
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_verdict_naming_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_integration_fail_verdict_naming_nothing
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_verdict_naming_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_integration_fail_verdict_naming_nothing
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_integration_fail_verdict_beside_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_integration_fail_verdict_beside_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_integration_fail_verdict_beside_request' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_integration_fail_verdict_beside_request
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_reviewer_pass_naming_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_reviewer_pass_naming_refused
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_tester_pass_naming_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_tester_pass_naming_refused
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_reviewer_naming_without_verdict_taken' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_reviewer_naming_without_verdict_taken
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_attester_passes_at_head_review_read' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_attester_passes_at_head_review_read
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_attester_round_waits_off_main' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_attester_round_waits_off_main
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_approval_stands_nothing_on_main' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_approval_stands_nothing_on_main
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_approval_moves_off_main' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_approval_moves_off_main
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_pass_naming_beside_request_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_pass_naming_beside_request_refused
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.guard_pass_naming_beside_request_refused_on_main' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_pass_naming_beside_request_refused_on_main
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.guard_push_after_approval_holds_github_decided' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_push_after_approval_holds_github_decided
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_no_push_moves_github_decided' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_no_push_moves_github_decided
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.case_push_after_report_sends_back_to_review' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms case_push_after_report_sends_back_to_review
/--
info: 'Workflow.Witnesses.WorkOnMainVerdict.control_no_push_keeps_report_decided_at_gate' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms control_no_push_keeps_report_decided_at_gate

/-! ## A report-decided review records the commit it read (INFRA-6532 t-g1-wom phase 2, Go ab3771a5)

Go's `TestAReportDecidedReviewRecordsTheCommitItRead` (`core/workflow/report_reviewed_test.go`): `m` implements and then
reviews, at its review, its reviewer's run given at entry 1 under claim `v`, on a plan that does not attest. -/

/-- `m`'s reviewer's completion at `m2`, with no verdict, after `start` with the ancestry fact `onMain` on `m`. -/
def reportedReview (onMain : Bool) : State × List Effect :=
  step (start implReview Reviewer "v" default [] false onMain) (reviewOf "m" "m2" "" [])

/-- **The case.** `m`'s work on main: the report alone decides its review step, so it is the review the history holds
as read: the commit it names, `m2`, is the row's reviewed commit, filed in its reviews under the run's claim and entry,
and the report moves `m` on. Before ab3771a5 the report moved `m` and recorded no reviewed commit. The control is
`control_report_reviewed`. -/
theorem case_report_reviewed :
    (rowAt (reportedReview true).1.rows "m" 2 Reviewer).reviewedHead = "m2" ∧
    (rowAt (reportedReview true).1.rows "m" 2 Reviewer).reviews = [{ claim := "v", head := "m2", entry := 1 }] ∧
    (reportedReview true).2.all (·.kind != EffectRefuse) ∧
    ¬ ((outcome (reportedReview true)).place = 2 ∧ (outcome (reportedReview true)).state = TaskRunning) := by
  decide +kernel

/-- **The control.** `m`'s work off main: GitHub decides, the completion meets an undecided round and moves nothing, and
no reviewed commit is written (the reviewer's own review on GitHub records it in the engine). -/
theorem control_report_reviewed :
    (rowAt (reportedReview false).1.rows "m" 2 Reviewer).reviewedHead = "" ∧
    (rowAt (reportedReview false).1.rows "m" 2 Reviewer).reviews = [] ∧
    (outcome (reportedReview false)).place = 2 := by
  decide +kernel

end Workflow.Witnesses.WorkOnMainVerdict
