import Classify.Model

/-!
# The workflow's use of the fold

The facts `internal/workflow` applies to a pull request's record through the fold, each with the
fold's calls its handler makes and the fields beside them it writes (`workflow/pullrequest.go`,
`review.go`): `pullRequestSynchronized`, `closed`, `push`, the checks fact, the reopen of
`pullRequestOpened`, and the merge-verdict read. The proofs state the fold's promises over `step`,
and the comparison (`classify_lean_test.go`) applies each fact to the Go and to this copy and holds
the two records equal after it, so the glue the proofs read is the glue the Go test runs.

What the handlers do that this leaves out is outside the fold: the record's lookup and its write,
the base a synchronize names, the notices and the review round they ask for, a deletion push the
push handler drops before the fold sees it (`step` takes it, a stronger premise for the proofs),
and a merged record, which every handler leaves as it is.
-/

namespace Classify

/-- A fact of the workflow that reaches the fold. -/
inductive Input where
  | push (p : Push)
  | sync (head before sender : String) (t : Time)
  | close (head : String) (t : Time)
  | settle (c : Settlement)
  | reopen (head : String) (t : Time)
  | read (v : Verdict)
  deriving DecidableEq, Repr, Inhabited

/-- `pullRequestSynchronized`: late by GitHub's clock, it only names its move; otherwise it moves
the head or names its move, and keeps the later clock. -/
def synchronize (pr : PR) (head before sender : String) (t : Time) : PR :=
  let named : Named := { before := before, sha := head, sender := sender, time := t }
  if lateLifecycle t pr.headUpdatedAt then nameMove pr named
  else
    let pr := if movesBy pr head then advancePullRequestHead pr { before := before, sender := sender, time := t, since := zeroTime } head
      else nameMove pr named
    { pr with headUpdatedAt := latestClock pr.headUpdatedAt t }

/-- `closed`: a close older than the record changes nothing; otherwise it moves the head to the
one it names, records the pull request closed and keeps the later clock. -/
def closeAt (pr : PR) (head : String) (t : Time) : PR :=
  if lateLifecycle t pr.headUpdatedAt then pr
  else
    let pr := if head != "" && head != pr.ci.head then advancePullRequestHead pr noArrival head else pr
    { pr with state := stateClosed, headUpdatedAt := latestClock pr.headUpdatedAt t }

/-- The reopen of `pullRequestOpened`: one older than the record, or one no newer than a record
already open (the reopen that opened it, delivered again), changes nothing. Otherwise the record is
built afresh, open, with the head, the pushes, the moves, the run and the remembered fences
`Reopen` leaves, an empty fence, no verdict, and the later clock. -/
def reopenAt (pr : PR) (head : String) (t : Time) : PR :=
  if lateLifecycle t pr.headUpdatedAt || (pr.state == stateOpen && !decide (t > pr.headUpdatedAt)) then pr
  else
    let carried := reopen pr head
    { carried with ci := { carried.ci with fence := reopenedFence }, verdict := unreadVerdict, state := stateOpen,
                   headUpdatedAt := latestClock pr.headUpdatedAt t }

/-- One fact of the workflow. -/
def step (pr : PR) : Input → PR
  | .push p => applyPush pr p
  | .sync h b s t => synchronize pr h b s t
  | .close h t => closeAt pr h t
  | .settle c => (applyCheckSettlement pr c).1
  | .reopen h t => reopenAt pr h t
  | .read v => { pr with verdict := v }

def runFrom (pr : PR) (xs : List Input) : PR := xs.foldl step pr

/-- The record `pullRequestOpened` writes for a pull request opened at `h` at GitHub's clock `t`:
open, an empty list of failing checks, and every other field Go's zero. -/
def openedPR (h : String) (t : Time) : PR :=
  { ci := { head := h, fence := { emptyFence with failing := some [] }, settled := none }, headUpdatedAt := t,
    pushes := none, moves := none, run := none, verdict := unreadVerdict, state := stateOpen }

end Classify
