import Cores.Workflow.Stepping

/-!
# `Workflow` merger: the exact copy of `internal/core/workflow/merger.go`
-/

namespace Workflow

def dropMergerDebt (debts : List MergerDebt) (task : String) : List MergerDebt :=
  debts.filter (fun d => d.task != task)

/-- The exact entry still owed may complete after the last merge closes
(`workflow/merger.go`, `5a03e5a6`). -/
def lateMergerCompletion (s : State) (t : Task) (r : Report) (entry : Run) (current : Bool) : Bool :=
  !current && r.role == Merger && s.mergerOwed.any (fun d => d.task == t.id && d.entry == entry.entry)

def mergerCompleted (st : Stepping) (t : Task) (r : Report) (entry : Run) : Stepping :=
  let receipt : MergerReceipt :=
    { claim := r.claim, commit := r.commit, generation := st.s.generation, entry := entry.entry, task := t.id }
  let st := { st with s.mergerOwed := dropMergerDebt st.s.mergerOwed t.id }
  let st := { st with s.receipts := put st.s.receipts receipt fun x y =>
      (compare x.claim y.claim).then <| (compare x.commit y.commit).then <|
        (compare x.generation y.generation).then <| (compare x.entry y.entry).then (compare x.task y.task) }
  (emit st { (default : Effect) with kind := EffectJudgeClose }).2

def newestReceipt (receipts : List MergerReceipt) (claim commit : String) : MergerReceipt := Id.run do
  let mut newest : MergerReceipt := default
  for receipt in receipts do
    if receipt.claim == claim && receipt.commit == commit &&
        (compare receipt.generation newest.generation).then (compare receipt.entry newest.entry) == .gt then
      newest := receipt
  return newest

/-- A legacy receipt has no task of its own (`merger.go:75–81` at `3e34672a`). -/
def receiptTask (receipt : MergerReceipt) (r : Report) : String :=
  if receipt.task == "" then r.task else receipt.task

def recoversByReceipt (s : State) (r : Report) : Bool :=
  let receipt := newestReceipt s.receipts r.claim r.commit
  let (ti, found) := taskIndex s.tasks (receiptTask receipt r)
  r.serving == 0 && r.role == Merger && found && receipt.generation != 0 &&
    receipt.generation == s.generation &&
    (let phase := standing (s.tasks.getD ti default)
     phase == Verifying || (phase == Done && s.tasks.any (fun t => t.state != TaskDone)))

def noRunWords (issue : String) (generation : Int64) (p : Phase) (holds : String) : String :=
  s!"this completion belongs to no run of {issue}: {holds}; nothing was recorded. Push nothing further, end this turn without completing and tell the architect; if the daemon queues this claim a generation-{generation} {p} task (none may: this run's phase can be another claim's) and its work and handoff are already done, call the same handoff_complete in that task's turn, and never redo the work or write a second handoff"

def recordedEarlierWords (issue : String) (recorded current : Int64) : String :=
  s!"this completion belongs to no run of {issue}: the daemon already recorded it as the merger's completion of generation {recorded}, and {issue} is now on generation {current}; nothing was recorded. That completion stands: end this turn without completing, and do not send it again"

/-- The words of the refusal of a merger's repeat its receipt says was taken (`servesNoRun`). The completion route
answers `HANDOFF_ALREADY_RECORDED` in its own words (`api/handoff.go:593-594` at 0d2156a2); these are the core's. -/
def alreadyRecordedWords (issue : String) (generation : Int64) : String :=
  s!"this completion of {issue} was already received: the daemon recorded it as the merger's completion of generation {generation}; this call changed nothing"

/-- Go's `servesNoRun` (`merger.go`). A repeat of a merger's completion recorded in this generation is
refused with 409 `HANDOFF_ALREADY_RECORDED` and remains unspent while the task named by the receipt
verifies, or is done while another task is not done (`recoversByReceipt`). -/
def servesNoRun (st : Stepping) (t : Task) (r : Report) : State × List Effect := Id.run do
  if recoversByReceipt st.s r then
    return refuse st 409 "HANDOFF_ALREADY_RECORDED" (alreadyRecordedWords st.s.issue st.s.generation)
  let g := (newestReceipt st.s.receipts r.claim r.commit).generation
  if r.role == Merger && g != 0 && g < st.s.generation then
    return refuse st 409 "HANDOFF_NO_RUN" (recordedEarlierWords st.s.issue g st.s.generation)
  return refuse st 409 "HANDOFF_NO_RUN" (noRunWords st.s.issue st.s.generation (standing t) r.claimHolds)

end Workflow
