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
the base a synchronize names, the notices and the review round they ask for, the reads they ask
for, a deletion push the push handler drops before the fold sees it (`step` takes it, a stronger
premise for the proofs), a read the merge-verdict handler drops (of another head, or not newer
than the record's read or its merge-read fence: `step` takes every read), a synchronize from a
head read whose record changed since, a close GitHub made before the issue's run began, and a
merged record, which every handler leaves as it is.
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

/-- `pullRequestSynchronized`: late by GitHub's clock, it only names its move; a move that starts
elsewhere at the record's own clock asks for a read of the head and changes nothing
(`SynchronizeNeedsHeadRead`); otherwise it moves the head or names its move, and keeps the later
clock. -/
def synchronize (pr : PR) (head before sender : String) (t : Time) : PR :=
  let named : Named := { before := before, sha := head, sender := sender, time := t }
  if lateLifecycle t pr.headUpdatedAt then nameMove pr named
  else if synchronizeNeedsHeadRead pr named && sameInstant t pr.headUpdatedAt then pr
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
already open (the reopen that opened it, delivered again), changes nothing. Otherwise it opens
the record `Reopen` leaves, with an empty fence, no verdict and the later clock. The store keeps
the merge-read fence, and the workflow carries the prior forward observation. The fold keeps the
pull request's identity, base and task; updating them from workflow scope is outside it. -/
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

/-- The proofs' starting record: open at `h` and GitHub's clock `t`, with no failures or prior
forward observation. The identity fields default to zero; the constructor does not look them up. -/
def openedPR (h : String) (t : Time) : PR :=
  { ci := { head := h, fence := { emptyFence with failing := some [] }, settled := none }, headUpdatedAt := t,
    pushes := none, moves := none, run := none, verdict := unreadVerdict, mergeReadFence := zeroTime,
    state := stateOpen }

end Classify
