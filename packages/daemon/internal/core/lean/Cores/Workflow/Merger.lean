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

/-- A merger's repeat of a completion taken in this generation. The task stands verifying, or done at the merge that
ended it where another merging task had not merged (LEGION's rule of 2026-12-17 23:11Z: a merge ends its task, not the
issue). -/
def recoversByReceipt (s : State) (r : Report) : Bool :=
  let (ti, found) := taskIndex s.tasks r.task
  let t := s.tasks.getD ti default
  let g := (newestReceipt s.receipts r.claim r.commit).generation
  r.serving == 0 && r.role == Merger && found &&
    (standing t == Verifying || standing t == Done && t.line.any (fun step => step.phase == Merging)) && g != 0 &&
    g == s.generation

def noRunWords (issue : String) (generation : Int64) (p : Phase) (holds : String) : String :=
  s!"this completion belongs to no run of {issue}: {holds}; nothing was recorded. Push nothing further, end this turn without completing and tell the architect; if the daemon queues this claim a generation-{generation} {p} task (none may: this run's phase can be another claim's) and its work and handoff are already done, call the same handoff_complete in that task's turn, and never redo the work or write a second handoff"

def recordedEarlierWords (issue : String) (recorded current : Int64) : String :=
  s!"this completion belongs to no run of {issue}: the daemon already recorded it as the merger's completion of generation {recorded}, and {issue} is now on generation {current}; nothing was recorded. That completion stands: end this turn without completing, and do not send it again"

def servesNoRun (st : Stepping) (t : Task) (r : Report) : State × List Effect := Id.run do
  if recoversByReceipt st.s r then
    return (st.s, [])
  let g := (newestReceipt st.s.receipts r.claim r.commit).generation
  if r.role == Merger && g != 0 && g < st.s.generation then
    return refuse st 409 "HANDOFF_NO_RUN" (recordedEarlierWords st.s.issue g st.s.generation)
  return refuse st 409 "HANDOFF_NO_RUN" (noRunWords st.s.issue st.s.generation (standing t) r.claimHolds)

end Workflow
