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

/-- A fresh retry of a held start holds it again fresh (LEGION's answer to Q5): the earlier wait ended, one
`await_agent` whose start is fresh, one open; a plain retry of it changes nothing. -/
theorem retry_holds_fresh :
    (retryAt heldA { implementerRetry with fresh := true }).2.map (fun f => (f.kind, f.owe.fresh)) =
      [(EffectMoot, false), (EffectAwaitAgent, true), (EffectOpen, false)] ∧
    (retryAt heldA { implementerRetry with fresh := true }).1.agentWaiters.map (·.start.fresh) = [true] ∧
    retryAt heldA implementerRetry = (heldA, []) ∧
    retryAt (retryAt heldA { implementerRetry with fresh := true }).1 { implementerRetry with fresh := true } =
      ((retryAt heldA { implementerRetry with fresh := true }).1, []) := by
  decide +kernel

/-! ## The lost worker -/

def lostTester : WorkerLost := { claim := "t", role := Tester }

/-- LEGION 2026-12-17 23:11Z: the tester's session ended with its entry delivered: its entry is owed again, with its
open, owned by the issue's owner; where the core owes it already, nothing changes. -/
theorem worker_lost_owes :
    (step (at_ 3) (NewWorkerLost 200 lostTester)).2.map (fun f => (f.kind, f.owe.entry, f.open.owner)) =
      [(EffectOweEntry, 1, ""), (EffectOpen, 0, "L-1/architect")] ∧
    step { at_ 3 with owed := [{ effect := 5, claim := "t", task := "a", place := 3, role := Tester, entry := 1 }] }
      (NewWorkerLost 200 lostTester) =
      ({ at_ 3 with owed := [{ effect := 5, claim := "t", task := "a", place := 3, role := Tester, entry := 1 }] }, []) ∧
    step (at_ 3) (NewWorkerLost 200 { lostTester with role := Reviewer }) = (at_ 3, []) := by
  decide +kernel

/-- info: 'Workflow.S6Cases.tester_moves_back' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tester_moves_back
/-- info: 'Workflow.S6Cases.retry_holds_fresh' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_holds_fresh
/-- info: 'Workflow.S6Cases.worker_lost_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms worker_lost_owes

end Workflow.S6Cases
