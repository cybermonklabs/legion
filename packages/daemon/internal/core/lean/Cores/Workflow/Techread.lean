import Cores.Workflow.Review

/-!
# `Workflow` technical read: the exact copy of `internal/core/workflow/techread.go`
-/

namespace Workflow

def technicalReadOwed (s : State) (t : Task) (row : Row) : Bool :=
  let (place, step, reviewing) := currentReviewStep t
  !s.outOfWorkflow && reviewing && place == t.«at» && reviewedConflictingHead row s.pullRequest &&
    !owedMergeForward s s.pullRequest step.phase

def deferredStuck (pr : PullRequest) (row : Row) : DeferredStuck :=
  { repo := pr.repo, number := pr.number, head := pr.head, record := row.record, version := row.version }

/-- `reviewround.IsHead`: forty bytes, each a digit or `a` to `f`. Forty such characters are forty
such bytes, and any other character is no such byte. -/
def isHead (commit : String) : Bool :=
  commit.toList.length == 40 && commit.toList.all fun c => ('0' ≤ c && c ≤ '9') || ('a' ≤ c && c ≤ 'f')

def putReviewRead (reviews : List ReviewRead) (read : ReviewRead) : List ReviewRead :=
  put reviews read fun x y => compare x.claim y.claim

/-- Only the given review run's own report can record its technical read. -/
def reviewedHead (s : State) (row : Row) (entry : Run) (r : Report) : Row :=
  if entry.role != r.role || !entry.reviewType || !entry.given || r.entry != entry.entry then row
  else if keepsOneCommit s r.role then
    if r.commit != "" then { row with reviewedHead := r.commit } else row
  else if !isHead r.commit then row
  else { row with reviews := putReviewRead row.reviews { claim := entry.claim, head := r.commit, entry := entry.entry },
                  reviewedHead := r.commit }

end Workflow
