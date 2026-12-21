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
  if entry.role != r.role || !entry.reviewType || !entry.given || r.entry != entry.entry then row
  else if keepsOneCommit s r.role then
    if r.commit != "" then { row with reviewedHead := r.commit } else row
  else if !isHead r.commit then row
  else { row with reviews := putReviewRead row.reviews { claim := entry.claim, head := r.commit, entry := entry.entry },
                  reviewedHead := r.commit }

/-- Go's `reportReviewed` (`techread.go` at infra-6532/t-g1-wom-p2-go ab3771a5): `row` keeping the commit a reviewer's
report read where the report alone decides its review step, as the engine's `recordReview` keeps the builtin reviewer's:
the report's commit becomes the row's reviewed commit and is filed in its reviews under the claim and entry of the run
the report is of. Only the entry that stands moves it, from a given run of the report's role, and a report that names
no commit moves nothing; a run with no claim keeps the commit alone. -/
def reportReviewed (row : Row) (entry : Run) (r : Report) : Row :=
  if r.commit == "" || entry.role != r.role || !entry.given || r.entry != entry.entry then row
  else
    let row := if entry.claim != "" then
        { row with reviews := putReviewRead row.reviews { claim := entry.claim, head := r.commit, entry := entry.entry } }
      else row
    { row with reviewedHead := r.commit }

end Workflow
