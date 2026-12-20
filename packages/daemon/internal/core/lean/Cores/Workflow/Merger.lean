import Cores.Workflow.Stepping

/-!
# `Workflow` merger: the exact copy of `internal/core/workflow/merger.go`
-/

namespace Workflow

def mergerCompleted (st : Stepping) (r : Report) (entry : Run) : Stepping :=
  let receipt : MergerReceipt := { claim := r.claim, commit := r.commit, generation := st.s.generation, entry := entry.entry }
  let st := { st with s.receipts := put st.s.receipts receipt fun x y =>
    (compare x.claim y.claim).then <| (compare x.commit y.commit).then <|
      (compare x.generation y.generation).then (compare x.entry y.entry) }
  (emit st { (default : Effect) with kind := EffectJudgeClose }).2

def newestReceipt (receipts : List MergerReceipt) (claim commit : String) : MergerReceipt := Id.run do
  let mut newest : MergerReceipt := default
  for receipt in receipts do
    if receipt.claim == claim && receipt.commit == commit &&
        (compare receipt.generation newest.generation).then (compare receipt.entry newest.entry) == .gt then
      newest := receipt
  return newest

def recoversByReceipt (s : State) (r : Report) : Bool :=
  let (ti, found) := taskIndex s.tasks r.task
  let g := (newestReceipt s.receipts r.claim r.commit).generation
  r.serving == 0 && r.role == Merger && found && standing (s.tasks.getD ti default) == Verifying && g != 0 &&
    g == s.generation

def noRunWords (issue : String) (generation : Int64) (p : Phase) (holds : String) : String :=
  s!"this completion belongs to no run of {issue}: {holds}; nothing was recorded. Push nothing further, end this turn without completing and tell the architect; if the daemon queues this claim a generation-{generation} {p} task (none may: this run's phase can be another claim's) and its work and handoff are already done, call the same handoff_complete in that task's turn, and never redo the work or write a second handoff"

def recordedEarlierWords (issue : String) (recorded current : Int64) : String :=
  s!"this completion belongs to no run of {issue}: the daemon already recorded it as the merger's completion of generation {recorded}, and {issue} is now on generation {current}; nothing was recorded. That completion stands: end this turn without completing, and do not send it again"

/-- The words of the refusal of a merger's repeat its receipt says was taken (`servesNoRun`). The completion route
answers `HANDOFF_ALREADY_RECORDED` in its own words (`api/handoff.go:593-594` at 0d2156a2); these are the core's. -/
def alreadyRecordedWords (issue : String) (generation : Int64) : String :=
  s!"this completion of {issue} was already received: the daemon recorded it as the merger's completion of generation {generation}; this call changed nothing"

/-- The words of MERGE_NO_PULL_REQUEST: a merger's completion of a merge while the record holds no pull request of the
task's own (LEGION 2026-12-18 23:26Z, INFRA-6532). The completion names no pull request, so the merger opens one from
the task's branch, or tells the architect where that branch holds nothing to merge. -/
def mergeNoPullRequestWords (issue task : String) : String :=
  let work := if task == "" then issue else s!"task {task} of {issue}"
  s!"the record holds no pull request of {work}, so this completion of its merge has no merge to report: open the pull request of that work from its task's branch and complete the merge again, or, where that branch holds nothing main lacks, tell the architect; nothing was recorded"

/-- The tell of a merger still working a merge whose task's own pull request is now `pr`, newly opened (LEGION
2026-12-19 00:08:46Z, INFRA-6532 rule 2). -/
def mergerNewPullWords (issue task : String) (pr : PullRequest) : String :=
  s!"task {task} of {issue} has a new pull request of its own, {pr.repo}#{pr.number} at {pr.head}: merge that one, not the pull request your task named"

/-- Go's `servesNoRun` (`merger.go`). A merger's repeat its receipt says was taken in this generation, its task still
in verifying (`recoversByReceipt`), is refused 409 `HANDOFF_ALREADY_RECORDED`, unspent: the explicit refusal the
route's `AnswerOf` reads, where at 0d2156a2 the step answered nothing and `AnswerOf` inferred the code from "unspent
and no effects" (`corerun/workflowcore/workflowcore.go:264-266`; LEGION, 2026-12-18 23:12Z, INFRA-6532 (c)). -/
def servesNoRun (st : Stepping) (t : Task) (r : Report) : State × List Effect := Id.run do
  if recoversByReceipt st.s r then
    return refuse st 409 "HANDOFF_ALREADY_RECORDED" (alreadyRecordedWords st.s.issue st.s.generation)
  let g := (newestReceipt st.s.receipts r.claim r.commit).generation
  if r.role == Merger && g != 0 && g < st.s.generation then
    return refuse st 409 "HANDOFF_NO_RUN" (recordedEarlierWords st.s.issue g st.s.generation)
  return refuse st 409 "HANDOFF_NO_RUN" (noRunWords st.s.issue st.s.generation (standing t) r.claimHolds)

end Workflow
