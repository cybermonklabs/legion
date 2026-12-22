import Cores.Workflow.RoundObligation

/-!
# GitHub's own answer asks no read of GitHub's merge state

CoreDeletions gap 9: the deleted engine asked no read on GitHub's own answer (`askMergeState`, 3e5132c7
`workflow/review.go:1926-1929`: "GitHub's own answer does not ask"; its switch, `:1945-1984`, has no case for the read's
own fact). What a read answers is the daemon's ladder's to follow, and the next fact of the issue asks again. The
ladder reads an `unknown` answer, and a `blocked` one with part of the answer missing, again on its own pacing
(`daemon/merge_state_reads.go:287-331` and `:345-353`, `classify.MergeAnswerIncomplete`), and a new ask restarts it at
once (`mergeStateEnds`, `daemon/merge_state_reads.go:242-251`): a core that asked at each answer would have the ladder
read a `blocked` or `behind` head without end. So at a read of GitHub's merge state (`CauseMergeState`) the round ends
its obligation (`endRound`) and asks no `read_merge_state`. Since CoreDeletions-2's 4acf7572 (Go `approval.go:676-701`
at ee7c1f79) it asks none at any other fact either: the engine's `askMergeState` asks each read a fact owes.

The issue is `RoundObligation.Witness`'s: task `a` at its review, its reviewer's approval of `h2` in its row, so the
round waits on GitHub's merge state of `acme/app#7`.

- `blocked_asks_no_read`: GitHub answers `blocked` with a review request open: the owner and the reviewer are told the
  round is stuck, the round still waits on GitHub, and the step asks no read.
- `behind_asks_no_read`: GitHub answers `behind`: the same.
- `change_asks_no_read`: the same pull request carried by a change of another cause (its checks) leaves the round
  waiting, told the same way, and the step asks no read. Restated from `change_asks_read`, where the round asked it at
  every fact but GitHub's own answer before 4acf7572.
-/

namespace Workflow.Witnesses.MergeStateAnswer

open Workflow Workflow.RoundObligation.Witness

/-- The authorized approval of `h2`, before any merge-state answer. -/
def approvalCompletion : State × List Effect :=
  step (state 0 (pull "") []) (NewReport 200 { reviewerReport with verdict := VerdictPass })

/-- Task `a`'s own pull request at `h2` as a read of GitHub's merge state leaves the record: GitHub's merge state
`mergeState`, mergeable, the head's checks concluded, one review request open, the evidence read with the state. -/
def answered (mergeState : String) : PullRequest :=
  { pull mergeState with mergeability := MergeabilityMergeable, headChecks := HeadChecksConcluded, checks := "ci",
                         reviewRequestsRead := true, reviewRequests := 1, stateReadAt := 100, evidenceReadAt := 100 }

/-- Task `a` after the reviewer approved `h2`: the round waits on GitHub's merge state. -/
def before : State := approvalCompletion.1

/-- A pull request event of task `a`'s own pull request `pr`, with `cause`. -/
def event (cause : String) (pr : PullRequest) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := pr, tells := false, cause }

/-- `blocked` with a review request open: the round is stuck on the merge state, and the owner and the reviewer are
told; the round still waits on GitHub. GitHub's own answer asks no read: the step asks none. -/
theorem blocked_asks_no_read :
    let out := step before (event CauseMergeState (answered MergeStateBlocked))
    before.pullRequest.approval = { yes := true, head := "h2" } ∧
      roundWaits before (before.tasks.getD 0 default) = true ∧
      roundWaits out.1 (out.1.tasks.getD 0 default) = true ∧
      out.2.map (·.kind) = [EffectRoleMessage, EffectNotice] := by
  decide +kernel

/-- `behind`: the round is stuck on the merge state and told; it still waits on GitHub, and the step asks no read. -/
theorem behind_asks_no_read :
    let out := step before (event CauseMergeState (answered "behind"))
    roundWaits out.1 (out.1.tasks.getD 0 default) = true ∧
      out.2.map (·.kind) = [EffectRoleMessage, EffectNotice] := by
  decide +kernel

/-- A change of the same pull request's checks leaves the round waiting on GitHub, told the same way, and the step asks
no read of GitHub's merge state (4acf7572). -/
theorem change_asks_no_read :
    let out := step before (event "checks" (answered MergeStateBlocked))
    roundWaits out.1 (out.1.tasks.getD 0 default) = true ∧
      out.2.map (·.kind) = [EffectRoleMessage, EffectNotice] := by
  decide +kernel

/-- info: 'Workflow.Witnesses.MergeStateAnswer.blocked_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms blocked_asks_no_read
/-- info: 'Workflow.Witnesses.MergeStateAnswer.behind_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms behind_asks_no_read
/-- info: 'Workflow.Witnesses.MergeStateAnswer.change_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms change_asks_no_read

end Workflow.Witnesses.MergeStateAnswer
