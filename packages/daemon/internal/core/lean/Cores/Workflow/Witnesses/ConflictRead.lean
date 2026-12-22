import Cores.Workflow.RoundObligation

/-!
# The reads of GitHub's merge state that end a deferred technical read at a conflicting head

INFRA-3570's review round, "A report at a conflicting head": "A read that GitHub would merge from, or one that confirms
the conflict once the head's checks concluded, ends that wait." The read's own answer decides it: a read that answers
`MERGEABLE`, or one that answers `CONFLICTING` at the head the record holds conflicting with the head's checks
concluded. The conflict the record already holds does not: a read that answers `UNKNOWN` keeps that mark (the engine's
`mergeability`, `workflow/review.go:310-329`) and confirms nothing.

The issue is `RoundObligation.Witness`'s, and the deferral is the one `Faults/RoundObligation.lean` reads: task `a` at
its review, its reviewer completed at `h2`, which the record holds conflicting, and the technical read deferred to
GitHub's merge state (the report's `deferredStuck`). The record confirmed the conflict while a check of the head ran.

- (a) `unknown_read_keeps_deferral`: a read that answers mergeability `UNKNOWN` and merge state `unknown`, the head's
  checks concluded: the deferral stays, nobody is told, and the round still waits on GitHub. The read asks no read of
  its own (GitHub's own answer asks none, CoreDeletions gap 9): the daemon's ladder reads an `unknown` answer again on
  its own pacing (`daemon/merge_state_reads.go:287-331`).
- (b) `conflict_read_ends_deferral`: the read after it, which confirms the conflict (`CONFLICTING`, the head's checks
  concluded): the deferral ends, and the owner is told the round is stuck, once.
- `mergeable_read_ends_deferral`: a read that answers `MERGEABLE` (the engine releases the conflict at the head) ends the
  deferral at (a)'s state too, and the owner is told once.
-/

namespace Workflow.Witnesses.ConflictRead

open Workflow Workflow.RoundObligation.Witness

/-- Task `a`'s own pull request as the record holds it after a read of GitHub's merge state: open at `h2`, the
conflict at `h2` on record (`conflictingHead`), the read's answer `mergeability`, its merge state `mergeState` and the
head's checks `checks`. -/
def recorded (mergeability mergeState checks : String) : PullRequest :=
  { conflictPull with mergeability, mergeState, headChecks := checks }

/-- The reviewer's row, completed at `h2`, its technical read deferred to GitHub's merge state of the conflicting head
(the report's `deferredStuck`). -/
def deferredRow : Row :=
  { reviewRow with decision := { (default : ReviewDecision) with deferred := deferredStuck conflictPull reviewRow } }

/-- Task `a` at its review, the read deferred; the record holds the conflict at `h2`, confirmed while a check of the
head ran. -/
def before : State := state 0 (recorded MergeabilityConflicting "dirty" HeadChecksRunning) [deferredRow]

/-- The read of GitHub's merge state at `at_` that the record takes as `pr`. -/
def mergeStateRead (at_ : Core.Time) (pr : PullRequest) : Event :=
  NewPullRequest at_ { task := "a", pullRequest := pr, tells := false, cause := CauseMergeState }

/-- (a)'s read: mergeability `UNKNOWN`, merge state `unknown`, the head's checks concluded. The record keeps the
conflict at `h2`. -/
def unknownRead : Event := mergeStateRead 300 (recorded MergeabilityUnknown MergeStateUnknown HeadChecksConcluded)

/-- (b)'s read: it confirms the conflict, the head's checks concluded. -/
def conflictRead : Event := mergeStateRead 400 (recorded MergeabilityConflicting "dirty" HeadChecksConcluded)

/-- A read GitHub would merge from: the engine releases the conflict at the head (`conflictingHead` cleared). -/
def mergeableRead : Event :=
  mergeStateRead 300 { recorded MergeabilityMergeable MergeStateBlocked HeadChecksConcluded with conflictingHead := "" }

/-- The reviewer's row of task `a` in `s`. -/
def reviewerRow (s : State) : Row := rowAt s.rows "a" 2 Reviewer

/-- The kinds of the notices among `effects`. -/
def notices (effects : List Effect) : List String :=
  (effects.filter fun f => f.kind == EffectNotice).map (·.notice.kind)

/-- The state after (a)'s read. -/
def afterUnknown : State := (step before unknownRead).1

/-- (a): the read that answers mergeability `UNKNOWN` and merge state `unknown`, with the head's checks concluded, at
the head the record holds conflicting: the deferral stays, nobody is told, and the round still waits on GitHub. The
step emits nothing: GitHub's own answer asks no read, and the daemon's ladder reads `unknown` again on its own. -/
theorem unknown_read_keeps_deferral :
    let out := step before unknownRead
    (reviewerRow before).decision.deferred ≠ default ∧
      conflictRound out.1.pullRequest = true ∧ out.1.pullRequest.headChecks = HeadChecksConcluded ∧
      (reviewerRow out.1).decision.deferred = (reviewerRow before).decision.deferred ∧
      notices out.2 = [] ∧ roundWaits out.1 (out.1.tasks.getD 0 default) = true ∧
      out.2 = [] := by
  decide +kernel

/-- (b): the read after (a)'s, which confirms the conflict with the head's checks concluded: the deferral ends, the
owner is told the round is stuck once, and the round no longer waits on GitHub. -/
theorem conflict_read_ends_deferral :
    let out := step afterUnknown conflictRead
    (reviewerRow afterUnknown).decision.deferred ≠ default ∧
      (reviewerRow out.1).decision.deferred = default ∧ notices out.2 = [NoticeReviewStuck] ∧
      roundWaits out.1 (out.1.tasks.getD 0 default) = false := by
  decide +kernel

/-- A read GitHub would merge from ends the deferral at (a)'s state too, and the owner is told once. -/
theorem mergeable_read_ends_deferral :
    let out := step before mergeableRead
    (reviewerRow out.1).decision.deferred = default ∧ notices out.2 = [NoticeReviewStuck] := by
  decide +kernel

/-- info: 'Workflow.Witnesses.ConflictRead.unknown_read_keeps_deferral' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unknown_read_keeps_deferral
/-- info: 'Workflow.Witnesses.ConflictRead.conflict_read_ends_deferral' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms conflict_read_ends_deferral
/--
info: 'Workflow.Witnesses.ConflictRead.mergeable_read_ends_deferral' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms mergeable_read_ends_deferral

end Workflow.Witnesses.ConflictRead
