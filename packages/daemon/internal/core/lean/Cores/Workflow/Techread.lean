import Cores.Workflow.Review

/-!
# `Workflow` technical read: the exact copy of `internal/core/workflow/techread.go`
-/

namespace Workflow

def technicalReadOwed (s : State) (t : Task) (row : Row) : Bool :=
  !s.outOfWorkflow && standing t == Reviewing && reviewedConflictingHead row s.pullRequest &&
    !owedMergeForward s s.pullRequest Reviewing

def deferredStuck (pr : PullRequest) (row : Row) : DeferredStuck :=
  { repo := pr.repo, number := pr.number, head := pr.head, record := row.record, version := row.version }

/-- `reviewround.IsHead`: forty bytes, each a digit or `a` to `f`. Forty such characters are forty
such bytes, and any other character is no such byte. -/
def isHead (commit : String) : Bool :=
  commit.toList.length == 40 && commit.toList.all fun c => ('0' ≤ c && c ≤ '9') || ('a' ≤ c && c ≤ 'f')

def putReviewRead (reviews : List ReviewRead) (read : ReviewRead) : List ReviewRead :=
  put reviews read fun x y => compare x.claim y.claim

def reviewedHead (s : State) (row : Row) (entry : Run) (r : Report) : Row :=
  if r.role == Reviewer then
    { row with reviews := putReviewRead row.reviews { claim := entry.claim, head := r.commit, entry := entry.entry },
               reviewedHead := r.commit }
  else if keepsOneCommit s r.role then
    if r.commit != "" then { row with reviewedHead := r.commit } else row
  else if !isHead r.commit then row
  else { row with reviews := putReviewRead row.reviews { claim := entry.claim, head := r.commit, entry := entry.entry },
                  reviewedHead := r.commit }

end Workflow
