import Cores.Workflow.S6Guarantees
import Cores.Workflow.StartHandedOff

/-!
# The S6 requests on cases of today's engine tests

Each case is the copy's answer to a move back, a retry or a lost worker on a state of the witnesses
(`Witness.at_`: task `a` on the line planner, implementer, tester, reviewer, retro, merger), matched to the engine test
whose behaviour it keeps (`packages/daemon/internal/workflow`, at `infra-3570/daemon-cutover`), with today's words.
-/

namespace Workflow.S6Cases

open Workflow Workflow.Witness

/-! ## The move back -/

/-- The tester's move back of task `a` to implementing, with its reason. -/
def testerBack : Backward :=
  { (default : Backward) with
    task := "a", role := Tester, to := Implementing, reason := "the head fails", by_ := "t", entry := 1 }

def backAt (s : State) (b : Backward) : State × List Effect := step s (NewBackward 200 b)

/-- Task `a`'s own pull request merged to main. -/
def mergedAt3 : State := { at_ 3 with tasks := [{ task with «at» := 3, pullState := PullRequestMerged }] }

/-- `engine_test.go:999` `TestABackwardMoveOfAMergedIssueIsRefused`: a merged change never moves back. -/
theorem merged_refused :
    (backAt mergedAt3 testerBack).2.map (·.refuse.code) = ["BACKWARD_REFUSED"] ∧
    (backAt mergedAt3 testerBack).2.map (·.refuse.words) = [backwardMergedWords Tester "L-7" Implementing] ∧
    (backAt mergedAt3 testerBack).1.tasks = mergedAt3.tasks := by
  decide +kernel

/-- Task `a`'s passed head on main by the loader's ancestry fact, its own pull request not merged. -/
def outsideAt3 : State := { at_ 3 with tasks := [{ task with «at» := 3, passedHeadOnMain := true }] }

/-- The copy's one predicate of "on main" (`onMain`) on the move back: a task whose passed head
a person merged outside its own pull request is refused as a merged change and moves nothing. -/
theorem outside_refused :
    (backAt outsideAt3 testerBack).2.map (·.refuse.code) = ["BACKWARD_REFUSED"] ∧
    (backAt outsideAt3 testerBack).2.map (·.refuse.words) = [backwardMergedWords Tester "L-7" Implementing] ∧
    (backAt outsideAt3 testerBack).1.tasks = outsideAt3.tasks := by
  decide +kernel

/-- `engine_test.go:1072` `TestABackwardMovesNoticeNamesTheMoveAndItsReason` and `backward_reason_test.go:26`
`TestABackwardMoveThatKeepsItsStatusPostsItsReasonAsAMessage`: the tester's move back enters implementing moved back,
counts one return, tells the owner the move in its words, ends the tester's run failed and returned, and posts the
reason. -/
theorem tester_moves_back :
    (backAt (at_ 3) testerBack).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectPost] ∧
    (backAt (at_ 3) testerBack).1.tasks.map (fun t => (t.«at», t.pass)) = [(2, 1)] ∧
    ((backAt (at_ 3) testerBack).2.getD 0 default).owe.movedBack = true ∧
    ((backAt (at_ 3) testerBack).2.getD 2 default).notice.why = backwardNoticeWords Implementing Tester "the head fails" ∧
    ((backAt (at_ 3) testerBack).2.getD 3 default).step.result = ResultFailed ∧
    ((backAt (at_ 3) testerBack).2.getD 3 default).step.returnedTo = 2 ∧
    ((backAt (at_ 3) testerBack).2.getD 4 default).message.body =
      "Legion moved this issue from testing back to implementing at the tester's request: the head fails." := by
  decide +kernel

/-- `backward_entry_test.go:14` `TestAMoveBackOfAnEntryRaisedSinceMovesNothing`: a move back of an entry behind the one
the phase stands on moves nothing. -/
theorem stale_entry_refused :
    (backAt reentered testerBack).2.map (·.refuse.words) = [backwardStaleWords "L-7" Tester Testing 2 1] ∧
    (backAt reentered testerBack).1.tasks = reentered.tasks := by
  decide +kernel

/-- `accepting_test.go:214` `TestAPlannersBackwardMoveFromAcceptingIsRefused`: a role that does not run the step moves
nothing. -/
theorem not_the_role_refused :
    (backAt (at_ 3) { testerBack with role := Reviewer, by_ := "v" }).2.map (·.refuse.words) =
      [backwardNotTheRoleWords Testing "L-7" "the tester's" Reviewer Implementing] := by
  decide +kernel

/-- `engine_test.go:696` `TestABackwardMoveNoRowServesIsRefused`: no earlier place runs as the phase named. -/
theorem no_row_refused :
    (backAt (at_ 3) { testerBack with to := Reviewing }).2.map (·.refuse.words) =
      [backwardUnservedWords Testing Reviewing Tester "L-7"] := by
  decide +kernel

/-- `deployment_step_test.go:1338` `TestABackwardMoveNamesItsPlaceWithReturnTo`: returnTo names the place, whose phase
must be the one the move names. -/
theorem return_to_planning :
    (backAt (at_ 3) { testerBack with to := Planning, returnTo := 1 }).1.tasks.map (·.«at») = [1] ∧
    (backAt (at_ 3) { testerBack with returnTo := 1 }).2.map (·.refuse.words) =
      [backwardReturnPhaseWords 1 1 Planner "a" Planning Implementing] ∧
    (backAt (at_ 3) { testerBack with returnTo := 3, to := Testing }).2.map (·.refuse.code) = ["BACKWARD_REFUSED"] := by
  decide +kernel

/-! ## Each step named as its plan names it

The engine's refusals of a move back name a step by its plan's word (`record.PlanStep.Role`, the copy's `stepWord`), and
list a task's steps as its plan writes them (`plan.Words`, `role:key`, the copy's `stepListWord`). The owner's
acceptance is a step whose line role is its architect, and the plan names it `acceptance:owner`. -/

/-- The steps of `deployment_step_test.go:1338` `TestABackwardMoveNamesItsPlaceWithReturnTo`, `implementer checker linter
acceptance:owner`, each role the deployment defines a step that runs as step, with the checker's step keyed `k` where
`keyed`: `implementer checker:k linter acceptance:owner`. -/
def ownerLine (keyed : Bool) : List LineStep :=
  [ { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    { (default : LineStep) with phase := StepPhase, role := "checker", claim := "c", key := if keyed then "k" else "" },
    { (default : LineStep) with phase := StepPhase, role := "linter", claim := "l" },
    { (default : LineStep) with
      phase := Accepting, role := Architect, claim := "L-1/architect", type := "acceptance", owner := true,
      key := "owner" } ]

/-- Task `a` of `ownerLine keyed` running at `place`, its owner's acceptance at place 4. -/
def ownerAt (keyed : Bool) (place : Int64) : State :=
  { at_ 4 with
    tasks := [{ (default : Task) with id := "a", line := ownerLine keyed, «at» := place, state := TaskRunning }],
    runs := [] }

/-- The owner's move back of the task it accepts to `to`, naming step `n` with returnTo. -/
def ownerBack (to : Phase) (n : Int64) : Backward :=
  { (default : Backward) with role := Architect, to, returnTo := n, reason := "the check missed a case" }

/-- The engine's refusal of the owner's move that names its own step, returnTo 4, word for word
(`deployment_step_test.go:1351-1353`, on the issue `L-7`). -/
def acceptanceNotBeforeWords : String :=
  "returnTo is 4, and step 4 (acceptance) of task a of L-7 is not before step 4 (acceptance), the step that moves " ++
    "back; send the move again naming an earlier step, or without returnTo; nothing was recorded"

/-- The engine's refusal of a move that names returnTo 1 for task `a` of `implementer checker:k linter
acceptance:owner` at no step of its line, its steps listed as the plan writes them (`plan.Words`). -/
def keyedListWords : String :=
  "returnTo is 1, and task a of L-7 has no step that runs as admitted now (its steps are implementer checker:k " ++
    "linter acceptance:owner), so this move names no step of the task to return to; send the move again without " ++
    "returnTo; nothing was recorded"

/-- `deployment_step_test.go:1338` `TestABackwardMoveNamesItsPlaceWithReturnTo`, each of its rows: at the owner's
acceptance of `implementer checker linter acceptance:owner`, the owner's move to step with returnTo 2 goes to the
checker's step and with returnTo 3 to the linter's; a to that is not the phase the named step runs as is refused, and
so is returnTo 4, the step that moves back, each in the engine's words, which name the owner's acceptance `acceptance`,
its plan's word, and not `architect`, its line's role; a refused move moves no task. -/
theorem owner_names_acceptance :
    (backAt (ownerAt false 4) (ownerBack StepPhase 2)).1.tasks.map (·.«at») = [2] ∧
    (backAt (ownerAt false 4) (ownerBack StepPhase 3)).1.tasks.map (·.«at») = [3] ∧
    (backAt (ownerAt false 4) (ownerBack Implementing 2)).2.map (·.refuse.words) =
      ["returnTo 2 names step 2 (checker) of task a, which runs as step, and to names implementing; this move changed nothing."] ∧
    (backAt (ownerAt false 4) (ownerBack Implementing 2)).1.tasks = (ownerAt false 4).tasks ∧
    (backAt (ownerAt false 4) (ownerBack StepPhase 4)).2.map (·.refuse.words) = [acceptanceNotBeforeWords] ∧
    (backAt (ownerAt false 4) (ownerBack StepPhase 4)).1.tasks = (ownerAt false 4).tasks := by
  decide +kernel

/-- The list of a task's steps writes each step as its plan does, `role:key` where the step has a key, and the role
alone where it has none (`plan/plan.go:58-63`): task `a`, standing at place 5, past its line, at no step of it, is
refused a move that names a step, in a list that writes the checker's key `k` where the plan keys it, and the owner's
key always; a refusal that names one step names it by its plan's word alone, `checker`, with no key. -/
theorem keyed_steps_listed :
    (backAt (ownerAt true 5) (ownerBack Implementing 1)).2.map (·.refuse.words) = [keyedListWords] ∧
    (backAt (ownerAt false 5) (ownerBack Implementing 1)).2.map (·.refuse.words) =
      ["returnTo is 1, and task a of L-7 has no step that runs as admitted now (its steps are implementer checker " ++
        "linter acceptance:owner), so this move names no step of the task to return to; send the move again without " ++
        "returnTo; nothing was recorded"] ∧
    (backAt (ownerAt true 4) (ownerBack Implementing 2)).2.map (·.refuse.words) =
      ["returnTo 2 names step 2 (checker) of task a, which runs as step, and to names implementing; this move changed nothing."] := by
  decide +kernel

/-- `deployment_step_test.go:611` `TestAMoveBackFromTheRetroOrTheMergeNamesItsStepWithReturnTo`: the merger's move
back out of the merge carries the open defects first (`carry_defects`), and ends no retro beside the merge. -/
theorem merger_carries_defects :
    (backAt (at_ 6) { testerBack with role := Merger, by_ := "m" }).2.map (·.kind) =
      [EffectCarryDefects, EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectPost] ∧
    ((backAt (at_ 6) { testerBack with role := Merger, by_ := "m" }).2.getD 0 default).step.place = 6 := by
  decide +kernel

/-- `awaiting_children_test.go:731`: the architect's move back is fenced on the generation its route read. -/
theorem stale_generation_refused :
    (backAt (at_ 3) { testerBack with role := Architect, generation := 2 }).2.map (·.refuse.code) =
      ["BACKWARD_STALE_GENERATION"] := by
  decide +kernel

/-! ## The retry -/

def retryAt (s : State) (r : Retry) : State × List Effect := step s (NewRetry 200 r)

def testerRetry : Retry := { (default : Retry) with role := Tester, claim := "t", reason := "again" }

/-- A refusal emits only its answer; the effect counter is the only state it changes. -/
private def retryRefusedUnchanged (s : State) (r : Retry) (code : String) : Prop :=
  let out := retryAt s r
  out.2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) = [(EffectRefuse, 409, code)] ∧
  { out.1 with lastEffect := s.lastEffect } = s

private instance (s : State) (r : Retry) (code : String) : Decidable (retryRefusedUnchanged s r code) := by
  unfold retryRefusedUnchanged
  infer_instance

/-- `entry_test.go:179` `TestAHeldPhasesRetryRaisesNoEntry`: a retry of a step that runs free owes its entry again,
raising none, fresh where it asks for a fresh session; where the core owes it already, it re-sends it with no second
open. -/
theorem retry_owes_entry :
    (retryAt (at_ 3) { testerRetry with fresh := true }).2.map (fun f => (f.kind, f.owe.entry, f.owe.fresh)) =
      [(EffectOweEntry, 1, true), (EffectOpen, 0, false)] ∧
    (retryAt (at_ 3) { testerRetry with fresh := true }).1.runs = (at_ 3).runs ∧
    (retryAt { at_ 3 with owed := [{ effect := 5, claim := "t", task := "a", place := 3, role := Tester, entry := 1 }] }
      testerRetry).2.map (fun f => (f.kind, f.owe.resent)) = [(EffectOweEntry, true)] := by
  decide +kernel

/-- `claims_of_a_task_test.go:68`: a retry asked of a claim that no longer works the step restarts nothing. -/
theorem retry_other_claim_refused :
    (retryAt (at_ 3) { testerRetry with claim := "u" }).2.map (·.refuse.words) =
      [stepMovedWords Tester "L-7" "t" "u"] ∧
    retryRefusedUnchanged (at_ 3) { testerRetry with claim := "u" } "PHASE_NOT_RESTARTED" := by
  decide +kernel

/-- A retry of the step's real worker in a lingering tree is refused without changing the saved state. -/
theorem retry_lingering_refused :
    (retryAt { at_ 3 with lingers := true } testerRetry).2.map (·.refuse.code) = ["TREE_LINGERING"] ∧
    retryRefusedUnchanged { at_ 3 with lingers := true } testerRetry "TREE_LINGERING" := by
  decide +kernel

/-- Task `a` holding its implementer start for its busy agent (`StartHandedOff.busy_waits`). -/
def heldA : State := (step StartHandedOff.busy StartHandedOff.handOff).1

def implementerRetry : Retry := { (default : Retry) with role := Implementer, claim := "i", reason := "again" }

/-- A fresh retry of a held start holds it again fresh: the earlier wait ended, one
`await_agent` whose start is fresh, one open; a plain retry of it changes nothing. -/
theorem retry_holds_fresh :
    (retryAt heldA { implementerRetry with fresh := true }).2.map (fun f => (f.kind, f.owe.fresh)) =
      [(EffectMoot, false), (EffectAwaitAgent, true), (EffectOpen, false)] ∧
    (retryAt heldA { implementerRetry with fresh := true }).1.agentWaiters.map (·.start.fresh) = [true] ∧
    retryAt heldA implementerRetry = (heldA, []) ∧
    retryAt (retryAt heldA { implementerRetry with fresh := true }).1 { implementerRetry with fresh := true } =
      ((retryAt heldA { implementerRetry with fresh := true }).1, []) := by
  decide +kernel

/-- Task `a` at its tester's step, place 3, no run of which was ever entered (a store from before runs). -/
def unentered : State := { at_ 3 with runs := (at_ 3).runs.take 2 }

/-- `step_s6_test.go` `TestStepRetryOfAStepNoRunEnteredOwesItsStart`: the
retry of a step no run entered owes the step's start as a move's entry does: the tester's step 3 owed at a new entry 1,
fresh as the retry asks, with its open, and the tester's run of entry 1 entered. -/
theorem retry_enters_unentered :
    (retryAt unentered testerRetry).2.map (fun f => (f.kind, f.owe.entry, f.owe.fresh)) =
      [(EffectOweTask, 1, false), (EffectOpen, 0, false)] ∧
    (retryAt unentered { testerRetry with fresh := true }).2.map (fun f => (f.kind, f.owe.entry, f.owe.fresh)) =
      [(EffectOweTask, 1, true), (EffectOpen, 0, false)] ∧
    (retryAt unentered { testerRetry with fresh := true }).2.map (fun f => (f.owe.role, f.owe.place)) =
      [(Tester, 3), ("", 0)] ∧
    (entryRun (retryAt unentered testerRetry).1.runs "a" 3 Tester).1.entry = 1 ∧
    (entryRun (retryAt unentered testerRetry).1.runs "a" 3 Tester).2 = true ∧
    (entryRun (retryAt unentered { testerRetry with fresh := true }).1.runs "a" 3 Tester).1.entry = 1 ∧
    (entryRun (retryAt unentered { testerRetry with fresh := true }).1.runs "a" 3 Tester).2 = true := by
  decide +kernel

/-! ## Recovery of one named member of a join -/

private def reviewMember : LineStep := { (stepOf Reviewing Reviewer "v") with together := true, agent := "shared" }

private def reviewJoinTask : Task :=
  { task with «at» := 3, line := line.take 3 ++
      [reviewMember, { (stepOf StepPhase "checker" "c") with together := true }] ++ line.drop 4 }

private def leadDebt : Owed := { effect := 5, claim := "t", task := "a", place := 3, role := Tester, entry := 7 }
private def siblingDebt : Owed := { effect := 6, claim := "c", task := "a", place := 5, role := "checker", entry := 9 }
private def reviewRun : Run := { (run 4 Reviewer "v" 11) with phase := Reviewing }

/-- The tester leads at place 3; the reviewer has an unreported run at place 4, and the checker
has a separate start owed at place 5. Only the reviewer's entry needs recovery. -/
private def reviewJoin : State :=
  { at_ 3 with
    tasks := [reviewJoinTask],
    runs := (at_ 2).runs ++ [{ (run 3 Tester "t" 7) with phase := Testing }, reviewRun,
      { (run 5 "checker" "c" 9) with phase := StepPhase }],
    rows := [{ (default : Row) with task := "a", place := 3, role := Tester, claim := "t" },
      { (default : Row) with task := "a", place := 4, role := Reviewer, claim := "v" }],
    openRuns := [{ generation := 3, task := "a", place := 4, role := Reviewer, claim := "v", entry := 11,
      retroOpen := false }],
    owed := [leadDebt, siblingDebt], lastEffect := 6,
    lostWorkers := [{ claim := "v", task := "a", place := 4, entry := 11, n := 1, «at» := 100 }] }

private def reviewRetry : Retry :=
  { (default : Retry) with task := "a", role := Reviewer, claim := "v", generation := 3, place := 4, entry := 11 }

/-- A scoped retry owes the existing member's entry, then only resends it on a second request.
Neither retry withdraws the tester's or checker's start or changes any run or loss point. -/
theorem scoped_retry_owes_only_named_member :
    let out := retryAt reviewJoin reviewRetry
    let again := step out.1 (NewRetry 201 reviewRetry)
    let start := out.2.getD 0 default
    let opened := (out.2.getD 1 default).open
    let wanted := [leadDebt, siblingDebt, { effect := 7, claim := "v", task := "a", place := 4, role := Reviewer,
      entry := 11 }]
    out.2.map (·.kind) = [EffectOweEntry, EffectOpen] ∧
    start.owe =
      { (default : Owe) with task := "a", place := 4, phase := Reviewing, role := Reviewer, claim := "v", entry := 11 } ∧
    (opened.kind, opened.subject, opened.episode) = (ObligationStep, "L-7/a/4/reviewer/11", 7) ∧
    out.1 = { reviewJoin with owed := wanted, lastEffect := 8 } ∧
    again.2.map (·.kind) = [EffectOweEntry] ∧
    (again.2.getD 0 default).owe = { start.owe with resent := true } ∧
    again.1 = { out.1 with lastEffect := 9 } := by
  decide +kernel

/-- The ordinary tester retry on the same join still resends the lead's owed entry alone. -/
theorem retry_join_lead_control :
    let out := retryAt reviewJoin testerRetry
    out.2.map (·.kind) = [EffectOweEntry] ∧
    (out.2.getD 0 default).owe =
      { (default : Owe) with task := "a", place := 3, phase := Testing, role := Tester, claim := "t", entry := 7,
        reason := "again", resent := true } ∧
    out.1 = { reviewJoin with lastEffect := 7 } := by
  decide +kernel

private def waitingReview : State :=
  { reviewJoin with lastEffect := 7, agentWaiters := [{
      generation := 3, task := "a", place := 4, role := Reviewer, claim := "v", agent := "shared", claimAgent := "v",
      since := 150, episode := 7,
      start := { (default : Owe) with task := "a", place := 4, role := Reviewer, claim := "v", phase := Reviewing } }] }

/-- Wrong selectors, a missing or superseded run, a reported member and a member waiting for its
agent cannot restart. Even the matching member is refused while the tree lingers. -/
theorem scoped_retry_refuses_ineligible_members :
    retryRefusedUnchanged reviewJoin { reviewRetry with generation := 2 } "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged reviewJoin { reviewRetry with task := "left" } "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged reviewJoin { reviewRetry with place := 3 } "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged reviewJoin { reviewRetry with claim := "v-old" } "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged reviewJoin { reviewRetry with entry := 0 } "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged { reviewJoin with tasks := [{ task with «at» := 3 }] } reviewRetry "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged { reviewJoin with runs := reviewJoin.runs.filter (·.place != 4) }
      reviewRetry "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged { reviewJoin with runs := reviewJoin.runs.map fun u =>
        if u.place == 4 then { u with entry := 12 } else u } reviewRetry "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged { reviewJoin with lastEffect := 7, owed := reviewJoin.owed ++
        [{ effect := 7, claim := "v", task := "a", place := 4, role := Reviewer, entry := 12 }] }
      reviewRetry "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged { reviewJoin with tasks := [{ reviewJoinTask with groupTaken := [4] }] }
      reviewRetry "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged { reviewJoin with rows := reviewJoin.rows.map fun row =>
        if row.place == 4 then { row with completed := 150, commit := "h2", decision := approved } else row }
      reviewRetry "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged waitingReview reviewRetry "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged { reviewJoin with lingers := true } reviewRetry "TREE_LINGERING" := by
  decide +kernel

/-! ## The lost worker -/

def lostTester : WorkerLost := { claim := "t", role := Tester }

/-- The tester's session ended with its entry delivered: its entry is owed again, with its
open, owned by the issue's owner; where the core owes it already, nothing changes. -/
theorem worker_lost_owes :
    (step (at_ 3) (NewWorkerLost 200 lostTester)).2.map (fun f => (f.kind, f.owe.entry, f.open.owner)) =
      [(EffectOweEntry, 1, ""), (EffectOpen, 0, "L-1/architect")] ∧
    step { at_ 3 with owed := [{ effect := 5, claim := "t", task := "a", place := 3, role := Tester, entry := 1 }] }
      (NewWorkerLost 200 lostTester) =
      ({ at_ 3 with owed := [{ effect := 5, claim := "t", task := "a", place := 3, role := Tester, entry := 1 }] }, []) ∧
    step (at_ 3) (NewWorkerLost 200 { lostTester with role := Reviewer }) = (at_ 3, []) := by
  decide +kernel

/-! ## The lost worker's bound -/

/-- An hour, in the milliseconds of `Core.Time`. -/
def hour : Core.Time := 3600000

/-- The time of the tester's third lost session: 5 hours. -/
def lostAt : Core.Time := 5 * hour

/-- The `n`th point the core keeps of the tester's lost sessions at entry 1 of task `a`'s step at `place`, `ago` before
`lostAt`. -/
def testerPoint (n place : Int64) (ago : Core.Time) : LostWorker :=
  { claim := "t", task := "a", place, entry := 1, «at» := lostAt - ago, n }

/-- Task `a` at its tester's step keeping two points of the tester's lost sessions at `place`, `first` and `second`
before the third. -/
def lostTwice (place : Int64) (first second : Core.Time) : State :=
  { at_ 3 with lostWorkers := [testerPoint 1 place first, testerPoint 2 place second] }

/-- The two earlier ends at the tester's step, a second or two before the third. -/
def lostRecently : State := lostTwice 3 2000 1000

/-- The two earlier ends at the tester's step, hours before the third. -/
def lostHoursAgo : State := lostTwice 3 (3 * hour) (hour + 1000)

/-- The two earlier ends of the tester's claim at the run of another step, place 2. -/
def lostAtOtherStep : State := lostTwice 2 2000 1000

/-- The third end of the tester's session, at `lostAt`, under the limit 3 (the deployment's `launch_failure_limit`). -/
def lostThird (s : State) : State × List Effect := step s (NewWorkerLost lostAt { lostTester with limit := 3 })

/-- The tester's entry 1 at task `a`'s step 3, which the architect's notice names. -/
def testerOwe : Owe :=
  { (default : Owe) with claim := "t", role := Tester, task := "a", place := 3, phase := Testing, entry := 1 }

/-- `step_s6_test.go` `TestStepWorkerLostStopsAtItsLimit`: the third end of the tester's session at its step's run, a
second after the others, under the limit 3, owes the entry no more: it emits the architect's worker-restarts-stopped
notice of task `a` at place 3 alone, in the words that name the limit, and keeps the third point. -/
theorem worker_lost_stops :
    (lostThird lostRecently).2.map (fun f => (f.kind, f.notice.kind, f.notice.to, f.notice.task, f.notice.place)) =
      [(EffectNotice, NoticeRestartsStopped, "L-1/architect", "a", 3)] ∧
    (lostThird lostRecently).2.map (·.notice.why) = [restartsStoppedWords "L-7" testerOwe 3] ∧
    (lostThird lostRecently).1.lostWorkers = lostRecently.lostWorkers ++ [testerPoint 3 3 0] := by
  decide +kernel

/-- The same end hours after the others stops the same way: the count of a run's points has no time window. -/
theorem worker_lost_stops_hours_later :
    (lostThird lostHoursAgo).2.map (fun f => (f.kind, f.notice.kind, f.notice.to, f.notice.task, f.notice.place)) =
      [(EffectNotice, NoticeRestartsStopped, "L-1/architect", "a", 3)] ∧
    (lostThird lostHoursAgo).1.lostWorkers = lostHoursAgo.lostWorkers ++ [testerPoint 3 3 0] := by
  decide +kernel

/-- The control of `worker_lost_stops`: the same end with the earlier points of the claim's run of another step owes
the entry again, with its open, since each run of a step counts from none, and keeps the end as the first point of its
own run. -/
theorem worker_lost_reowes_other_step :
    (lostThird lostAtOtherStep).2.map (fun f => (f.kind, f.owe.entry)) = [(EffectOweEntry, 1), (EffectOpen, 0)] ∧
    (lostThird lostAtOtherStep).1.lostWorkers = lostAtOtherStep.lostWorkers ++ [testerPoint 1 3 0] := by
  decide +kernel

/-- The `n`th point the core keeps of the tester's lost sessions at `entry` of task `a`'s step 3, `ago` before
`lostAt`. -/
def testerEntryPoint (n entry : Int64) (ago : Core.Time) : LostWorker :=
  { claim := "t", task := "a", place := 3, entry, «at» := lostAt - ago, n }

/-- Task `a` at its tester's step, which a move entered again (entry 2), keeping two points of the tester's lost
sessions at the entry before it. -/
def lostAtOtherEntry : State :=
  { reentered with lostWorkers := [testerEntryPoint 1 1 2000, testerEntryPoint 2 1 1000] }

/-- The second control of `worker_lost_stops`, at one place: the earlier points of the tester's run of entry 1 do not
count toward the bound of its run of entry 2, which the step entered again, so the same end owes that entry again,
with its open, and keeps it as the first point of entry 2's run. The key of a point is its claim, task, place and
entry; a count that drops the entry stops this end instead. -/
theorem worker_lost_reowes_other_entry :
    (lostThird lostAtOtherEntry).2.map (fun f => (f.kind, f.owe.entry)) = [(EffectOweEntry, 2), (EffectOpen, 0)] ∧
    (lostThird lostAtOtherEntry).1.lostWorkers = lostAtOtherEntry.lostWorkers ++ [testerEntryPoint 1 2 0] := by
  decide +kernel

/-- The controller can retry the same entry after automatic restarts stop. Its delivery preserves
the loss count, so the next loss still stops automatic restarts and tells the architect. -/
theorem retry_at_loss_limit_keeps_count :
    let capped := (lostThird lostRecently).1
    let retried := step capped (NewRetry (lostAt + 100) testerRetry)
    let delivered := (step retried.1 (NewDelivered (lostAt + 500) (retried.2.getD 0 default).id)).1
    let again := step delivered (NewWorkerLost (lostAt + 1000) { lostTester with limit := 3 })
    capped.tasks = lostRecently.tasks ∧ capped.runs = lostRecently.runs ∧ capped.owed = [] ∧
    retried.2.map (fun f => (f.kind, f.owe.claim, f.owe.task, f.owe.place, f.owe.role, f.owe.entry, f.owe.resent)) =
      [(EffectOweEntry, "t", "a", 3, Tester, 1, false), (EffectOpen, "", "", 0, "", 0, false)] ∧
    retried.1.tasks = capped.tasks ∧ retried.1.runs = capped.runs ∧ retried.1.lostWorkers = capped.lostWorkers ∧
    delivered.owed = [] ∧ delivered.lostWorkers = capped.lostWorkers ∧
    again.2.map (fun f => (f.kind, f.notice.kind, f.notice.to, f.notice.place, f.notice.why)) =
      [(EffectNotice, NoticeRestartsStopped, "L-1/architect", 3, restartsStoppedWords "L-7" testerOwe 3)] ∧
    again.1.tasks = capped.tasks ∧ again.1.runs = capped.runs ∧ again.1.owed = [] ∧
    again.1.lostWorkers = capped.lostWorkers ++ [{ (testerPoint 4 3 0) with «at» := lostAt + 1000 }] := by
  decide +kernel

/-! ## A start held for the issue's open children -/

/-- Task `a` at its tester's step, place 3, while the Dispatch child `L-11` of the issue is open. -/
def childOpen : State := { at_ 3 with openChildren := [{ key := "L-11", status := "backlog", cycle := "" }] }

/-- The tester's retry of its step while `L-11` is open, as the engine's retry of the phase did
(`childrenHoldingSamePhaseStart`): it holds the start for the children, one `await_children` whose owe carries the
retry's reason and whose cause is that reason, then the owner's awaiting-children notice; task `a` awaits its children
at place 3. -/
theorem retry_awaits_children :
    (retryAt childOpen testerRetry).2.map (·.kind) = [EffectAwaitChildren, EffectNotice] ∧
    ((retryAt childOpen testerRetry).2.getD 0 default).owe.place = 3 ∧
    ((retryAt childOpen testerRetry).2.getD 0 default).owe.reason = "again" ∧
    ((retryAt childOpen testerRetry).2.getD 0 default).notice.why = "again" ∧
    (retryAt childOpen testerRetry).1.tasks.map (fun t => (t.«at», t.state)) = [(3, TaskAwaitingChildren)] := by
  decide +kernel

/-- The tester's move back to implementing while `L-11` is open. -/
def heldBack : State × List Effect := backAt childOpen testerBack

/-- The move back while `L-11` is open holds the start at implementing for the children, as main's engine held its own
move (`holdForChildren`): its `await_children`, moved back, carries the move's own reason on its owe, which the held
task names, and the move's notice words as the cause, which name the wait; task `a` awaits its children at place 2. -/
theorem moved_back_held_names_reason :
    (heldBack.2.getD 0 default).kind = EffectAwaitChildren ∧
    (heldBack.2.getD 0 default).owe.movedBack = true ∧
    (heldBack.2.getD 0 default).owe.reason = "the head fails" ∧
    (heldBack.2.getD 0 default).notice.why = backwardNoticeWords Implementing Tester "the head fails" ∧
    heldBack.1.tasks.map (fun t => (t.«at», t.state)) = [(2, TaskAwaitingChildren)] := by
  decide +kernel

/-- The move back held for `L-11` posts no reason: the wait, named by the move's words, stands in for the move, as main's
engine posted none for a move its children's guard held; the same move with no child open posts it. -/
theorem moved_back_held_posts_nothing :
    heldBack.2.map (·.kind) = [EffectAwaitChildren, EffectNotice, EffectEndStep] ∧
    (backAt (at_ 3) testerBack).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep, EffectPost] := by
  decide +kernel

/-! ## A fail names each step as its plan names it

The report's fail check (`returnRefusal`) names a step as the engine's one judge of a named place does
(`workflow/line.go:811-838` at `origin/main` `2847aebb`, `returnStep` with `failReport`): by its plan's word. -/

/-- Task `a` of `planner implementer tester acceptance:owner`, at its tester's step 3, each step before it and its own
entered once. -/
def ownerAfterTester : State :=
  { at_ 3 with
    tasks := [{ (default : Task) with
      id := "a", «at» := 3, state := TaskRunning,
      line := [stepOf Planning Planner "p", stepOf Implementing Implementer "i" true, stepOf Testing Tester "t",
        { (default : LineStep) with
          phase := Accepting, role := Architect, claim := "L-1/architect", type := "acceptance", owner := true,
          key := "owner" }] }] }

/-- The tester's fail naming returnTo 4, the owner's acceptance after its own step. -/
def failToAcceptance : Report := { tester VerdictFail with returnTo := 4 }

/-- The engine's refusal of that fail, word for word (`returnStep`'s not-before refusal with `failReport`, on `L-7`). -/
def failAcceptanceWords : String :=
  "returnTo is 4, and step 4 (acceptance) of task a of L-7 is not before step 3 (tester), the step that failed; " ++
    "send the fail again naming an earlier step, or without returnTo; this report moved nothing"

/-- The tester's fail that names the owner's acceptance is refused in the engine's words, which name that step
`acceptance`, its plan's word, and not `architect`, its line's role; it moves no task. -/
theorem fail_names_acceptance :
    (step ownerAfterTester (NewReport 200 failToAcceptance)).2.map (fun f => (f.refuse.code, f.refuse.words)) =
      [("RETURN_REFUSED", failAcceptanceWords)] ∧
    (step ownerAfterTester (NewReport 200 failToAcceptance)).1.tasks = ownerAfterTester.tasks := by
  decide +kernel

/-! ## A retry cannot bypass a saved terminal start -/

/-- A default task with included child work, about to enter its retro or its merge. The merge
line has no separate retro place. The same entry guard that handles the ordinary start saves it. -/
private def waitingTerminal (phase : Phase) : State :=
  let line := if phase == Retro then line else line.filter (·.phase != Retro)
  let t := { task with line, «at» := 5 }
  let s := { at_ 4 with tasks := [t], beneath := ["L-9"] }
  (enter { s, effects := [], «at» := 150 } t false default "" default).s

/-- The ordinary retry of the real role at either saved terminal start leaves the native child
wait intact. It neither enters the start nor retries the obsolete implementer projection of a merge. -/
theorem retry_refuses_terminal_child_wait :
    let retro := waitingTerminal Retro
    let merge := waitingTerminal Merging
    retro.tasks.map (·.state) = [TaskAwaitingChildren] ∧
    merge.tasks.map (·.state) = [TaskAwaitingChildren] ∧
    retro.childrenWait.start = Retro ∧ merge.childrenWait.start = Merging ∧
    retryRefusedUnchanged retro { implementerRetry with task := "a" } "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged merge { (default : Retry) with task := "a", role := Merger, claim := "m" }
      "PHASE_NOT_RESTARTED" ∧
    retryRefusedUnchanged merge { implementerRetry with task := "a" } "PHASE_NOT_RESTARTED" := by
  decide +kernel

/-- Settle restores task `b`'s attestation wait once no task verifies. It keeps the saved terminal
start for admission even when its child is gone, and it keeps the loss points. -/
theorem settle_releases_verifying_keeps_terminal_wait_and_losses :
    let terminal := waitingTerminal Retro
    let b := { task with id := "b", «at» := 3, wait := WaitVerifying }
    let s := { terminal with beneath := [], tasks := terminal.tasks ++ [b], lostWorkers := lostRecently.lostWorkers }
    step s (NewSettle 300) = ({ s with tasks := terminal.tasks ++ [{ b with wait := WaitAttestation }] }, []) := by
  decide +kernel

/-- info: 'Workflow.S6Cases.tester_moves_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tester_moves_back
/-- info: 'Workflow.S6Cases.retry_holds_fresh' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_holds_fresh
/-- info: 'Workflow.S6Cases.worker_lost_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worker_lost_owes
/-- info: 'Workflow.S6Cases.owner_names_acceptance' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owner_names_acceptance
/-- info: 'Workflow.S6Cases.keyed_steps_listed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keyed_steps_listed
/-- info: 'Workflow.S6Cases.fail_names_acceptance' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fail_names_acceptance
/-- info: 'Workflow.S6Cases.retry_refuses_terminal_child_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_refuses_terminal_child_wait
/-- info: 'Workflow.S6Cases.scoped_retry_owes_only_named_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms scoped_retry_owes_only_named_member
/-- info: 'Workflow.S6Cases.scoped_retry_refuses_ineligible_members' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms scoped_retry_refuses_ineligible_members
/-- info: 'Workflow.S6Cases.retry_at_loss_limit_keeps_count' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_at_loss_limit_keeps_count
/-- info: 'Workflow.S6Cases.settle_releases_verifying_keeps_terminal_wait_and_losses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_releases_verifying_keeps_terminal_wait_and_losses
/-- info: 'Workflow.S6Cases.outside_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outside_refused
/-- info: 'Workflow.S6Cases.retry_enters_unentered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_enters_unentered
/-- info: 'Workflow.S6Cases.worker_lost_stops' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worker_lost_stops
/-- info: 'Workflow.S6Cases.worker_lost_stops_hours_later' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worker_lost_stops_hours_later
/-- info: 'Workflow.S6Cases.worker_lost_reowes_other_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worker_lost_reowes_other_step
/-- info: 'Workflow.S6Cases.retry_awaits_children' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_awaits_children
/-- info: 'Workflow.S6Cases.moved_back_held_names_reason' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_back_held_names_reason
/-- info: 'Workflow.S6Cases.moved_back_held_posts_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_back_held_posts_nothing

end Workflow.S6Cases
