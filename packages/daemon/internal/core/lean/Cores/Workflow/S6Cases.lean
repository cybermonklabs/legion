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
      [stepMovedWords Tester "L-7" "t" "u"] := by
  decide +kernel

/-- `hold_test.go:309` `TestARetryInALingeringTreeKeepsTheHoldAndItsReason`: a lingering tree restarts nothing. -/
theorem retry_lingering_refused :
    (retryAt { at_ 3 with lingers := true } testerRetry).2.map (·.refuse.code) = ["TREE_LINGERING"] := by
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

/-! ## A retry of a parent held for its children

A parent held for its children waits before its retro on either line, so a retry reads it as the retro's, the
implementer's (`retryRole`): the implementer is told its hold, and every other role that its step is
not its own. -/

/-- The runs of task `a`'s steps before its retro, each entered once. -/
def heldRuns : List Run := [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1]

/-- Task `a` held for its children at its retro's own place 5, `L-9` beneath it still in the workflow. -/
def heldAtRetro : State :=
  { at_ 5 with tasks := [{ task with «at» := 5, state := TaskHeldForChildren }], runs := heldRuns, beneath := ["L-9"] }

/-- The same parent on the line of the retro beside the merge, which holds no retro place: held at its merge, place 5. -/
def heldBesideMerge : State :=
  { heldAtRetro with
    tasks := [{ task with
      «at» := 5, state := TaskHeldForChildren,
      line := [stepOf Planning Planner "p", stepOf Implementing Implementer "i" true, stepOf Testing Tester "t",
        stepOf Reviewing Reviewer "v", stepOf Merging Merger "m"] }] }

/-- The operator's retry of the claim of `role`. -/
def roleRetry (role claim : String) : Retry := { (default : Retry) with role, claim, reason := "again" }

/-- The roles of `TestAParentHeldForItsChildrenIsReadAsOnTheOldLine`'s retries, each with its claim. -/
def retriedRoles : List (String × String) :=
  [(Planner, "p"), (Implementer, "i"), (Tester, "t"), (Reviewer, "v"), (Merger, "m")]

/-- The code of `stepFn`'s answer to the retry of each of `retriedRoles` on `s`, "" for none. -/
def retryCodes (stepFn : State → Event → State × List Effect) (s : State) : List String :=
  retriedRoles.map fun (role, claim) => ((stepFn s (NewRetry 200 (roleRetry role claim))).2.map (·.refuse.code)).headD ""

/-- Each retry of a held parent moves no task of `s`. -/
def retriesMoveNothing (s : State) : Bool :=
  retriedRoles.all fun (role, claim) => (retryAt s (roleRetry role claim)).1.tasks == s.tasks

/-- `held_for_children_lines_test.go:1157` `TestAParentHeldForItsChildrenIsReadAsOnTheOldLine`, its row of the
operator's retry of each role's claim: on both lines, the parent held at its retro and the parent held at its merge
beside the retro, the implementer is refused `HELD_FOR_CHILDREN` in the hold's words, which name what the parent waits
before, the one difference of the lines; the planner, tester, reviewer and merger are refused `PHASE_NOT_RESTARTED`;
no retry moves a task. -/
theorem held_parent_retried_on_both_lines :
    retryCodes step heldAtRetro =
      ["PHASE_NOT_RESTARTED", "HELD_FOR_CHILDREN", "PHASE_NOT_RESTARTED", "PHASE_NOT_RESTARTED", "PHASE_NOT_RESTARTED"] ∧
    retryCodes step heldBesideMerge = retryCodes step heldAtRetro ∧
    (retryAt heldAtRetro (roleRetry Implementer "i")).2.map (·.refuse.words) =
      [retryHeldParentWords heldAtRetro (heldAtRetro.tasks.getD 0 default)] ∧
    (retryAt heldBesideMerge (roleRetry Implementer "i")).2.map (·.refuse.words) =
      [retryHeldParentWords heldBesideMerge (heldBesideMerge.tasks.getD 0 default)] ∧
    (heldBefore (heldAtRetro.tasks.getD 0 default)).1 = "its retro" ∧
    (heldBefore (heldBesideMerge.tasks.getD 0 default)).1 = "its merge and its retro" ∧
    retriesMoveNothing heldAtRetro = true ∧ retriesMoveNothing heldBesideMerge = true := by
  decide +kernel

/-! ## A parent moved back out of merging is told the move that held it -/

/-- `implementer reviewer` with its retro and its merge: a plan with no acceptance step. -/
def mergeLine : List LineStep :=
  [stepOf Implementing Implementer "i" true, stepOf Reviewing Reviewer "v", stepOf Retro Implementer "i",
   stepOf Merging Merger "m"]

/-- Task `a` at its merge, place 4, each place before it entered once, `L-9` beneath it in the workflow. -/
def mergingParent : State :=
  { at_ 4 with
    tasks := [{ (default : Task) with id := "a", line := mergeLine, «at» := 4, state := TaskRunning }],
    runs := [run 1 Implementer "i" 1, run 2 Reviewer "v" 1, run 3 Implementer "i" 2, run 4 Merger "m" 1],
    beneath := ["L-9"] }

/-- The merger's move back into the retro. -/
def mergerBack : Backward :=
  { (default : Backward) with role := Merger, to := Retro, reason := "the retro missed a finding" }

/-- The move back, which holds the parent before its retro for `L-9`. -/
def movedBackHeld : State × List Effect := step mergingParent (NewBackward 200 mergerBack)

/-- `L-9` left, and `L-11`, a Dispatch child never released, holds the parent. -/
def childLeft : State :=
  { movedBackHeld.1 with beneath := [], openChildren := [{ key := "L-11", status := "backlog", cycle := "" }] }

/-- The settle after the child's leave, which tells the hold of `L-11` again for the same run. -/
def retold : State × List Effect := step childLeft (NewSettle 300)

/-- The settle once no child holds the parent: the release. -/
def releasedAfterMove : State × List Effect := step { retold.1 with openChildren := [] } (NewSettle 400)

/-- The words of each retro-held notice of `effs`. -/
def heldNoticeWords (effs : List Effect) : List String :=
  (effs.filter (·.notice.kind == NoticeRetroHeld)).map (·.notice.why)

/-- The engine's first notice of `TestAParentMovedBackOutOfMergingIsToldTheMoveThatHeldIt`, on `L-7` and `L-9`. -/
def movedBackBeneathWords : String :=
  "L-7 moved back from merging, and Legion holds it before its retro while these issues beneath it are still in the " ++
    "workflow: L-9. A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. " ++
    "Run each one to done, or end it. " ++ heldParentRetroStarts ++ " " ++ endChildWords

/-- Its second notice, of the open Dispatch child `L-11`. -/
def movedBackOpenWords : String :=
  "L-7 moved back from merging, and Legion holds it before its retro while these Dispatch children of it are open: " ++
    "L-11 (backlog). A parent is accepted after its children, a child that runs as a tree of its own included: run " ++
    "each one to done, releasing one that was never released. A child of another project is not yours to release or " ++
    "end: it runs as the top of a tree of its own, in its own project, once it has the legion label, and its own " ++
    "architect or a person moves it. A child that runs as a tree of its own is moved by its own architect or a person. " ++
    heldParentRetroStarts ++ " " ++ endChildWords

/-- `retro_hold_test.go:325` `TestAParentMovedBackOutOfMergingIsToldTheMoveThatHeldIt`: the merger's move back holds
the parent before its retro, the task carrying the move (`retroHeldMovedBack`), and its owner's notice names the move
back out of merging; the settle after the child's leave tells the hold of the open child for the same run in the words
of the same move; the release, once nothing holds the parent, clears the move. -/
theorem moved_back_hold_told :
    movedBackHeld.1.tasks.map (fun t => (t.«at», t.state, t.retroHeldMovedBack)) = [(3, TaskHeldForChildren, true)] ∧
    heldNoticeWords movedBackHeld.2 = [movedBackBeneathWords] ∧
    retold.1.tasks.map (fun t => (t.state, t.retroHeldMovedBack)) = [(TaskHeldForChildren, true)] ∧
    heldNoticeWords retold.2 = [movedBackOpenWords] ∧
    releasedAfterMove.1.tasks.map (fun t => (t.«at», t.state, t.retroHeldMovedBack)) = [(3, TaskRunning, false)] := by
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
/-- info: 'Workflow.S6Cases.held_parent_retried_on_both_lines' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_parent_retried_on_both_lines
/-- info: 'Workflow.S6Cases.moved_back_hold_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moved_back_hold_told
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
