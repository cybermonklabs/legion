import Cores.Workflow.Step

/-!
# Three faults in a plan with several merges

The cases come from `internal/core/workflow/several_merges_merger_test.go` at `3e34672a`.
Each fault changes the copy at the operation that would make the wrong decision. The controls
also run the corresponding reports through `Workflow.step`.
-/

namespace Workflow.Faults.SeveralMerges

open Workflow

private def mergerClaim : String := "LEG-7/merger"
private def implementerClaim : String := "LEG-7/implementer"
private def implA : String := "LEG-7/impl-a"
private def implB : String := "LEG-7/impl-b"

private def lineStep (phase role claim : String) (implements : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements }

private def mergeStep : LineStep := lineStep Merging Merger mergerClaim

private def run (task : String) (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task, place, role, claim, entry, given := true }

private def base : State :=
  { (default : State) with issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect" }

private def taskA (s : State) : Task := s.tasks.getD 0 default
private def taskB (s : State) : Task := s.tasks.getD 1 default

private def mergerStarts (effects : List Effect) (task : String) : Nat :=
  (effects.filter fun f => f.kind == EffectOweTask && f.owe.task == task && f.owe.role == Merger).length

private def took (effects : List Effect) (task : String) (number : Int64) : Bool :=
  effects.any fun f => f.kind == EffectTakeMerge && f.step.task == task && f.merge.number == number

private def refused (effects : List Effect) (code : String) : Bool :=
  effects.any fun f => f.kind == EffectRefuse && f.refuse.status == 409 && f.refuse.code == code

/-! ## Restoring the exemption from the agent's wait -/

/-- `enter` with the old exemption: a step at a merge never waits for an agent. -/
def enterMergingExempt (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) (fresh : Bool) : Stepping := Id.run do
  let st := clearSignOff (forgetRunningAgent st t.id) t
  let (holds, st) := holdsStart st t movedBack carried ended reason
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if step.phase != Merging && agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason, fresh } st.«at»
    return tellEnded st ended
  return enterReady st t step claim movedBack carried reason ended false default fresh

/-- `a`'s merger is at work. In a loaded snapshot its agent row is for `a`'s implementer, not its merger. -/
private def agentCase (known : Bool) : State :=
  { base with
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "b1", number := 12, task := "b" }
    tasks := [
      { (default : Task) with
        id := "a", «at» := 2, state := TaskRunning, passedHead := "a1",
        line := [lineStep Implementing Implementer implA true, mergeStep] },
      { (default : Task) with
        id := "b", «at» := 1, state := TaskRunning, pullState := PullRequestOpen,
        pullHead := "b1", line := [lineStep Implementing Implementer implB true, mergeStep] }]
    runs := [run "a" 2 Merger mergerClaim 1, run "b" 1 Implementer implB 1]
    runningAgentsKnown := known
    runningAgents := if known then [
      { task := "a", place := 2, agent := "", claimAgent := implA, childrenHeld := false },
      { task := "b", place := 1, agent := "", claimAgent := implB, childrenHeld := false }] else []
    lastEffect := 10 }

private def implementationReport : Report :=
  { (default : Report) with
    key := "impl-b-pass", claim := implB, role := Implementer, task := "b", generation := 3,
    serving := 3, entry := 1, commit := "b1", record := "rec-impl-b", version := 1, session := "s-impl-b",
    body := "{\"head\":\"h2\",\"note\":\"done\"}" }

private def bPass : Event := NewReport 200 implementationReport

/-- The point of the move after it put `b` at place 2 and before calling `enter`. -/
private def mergeEntry (known : Bool) : Stepping :=
  let s := agentCase known
  let r := implementationReport
  let row := { (rowAt s.rows "b" 1 Implementer) with
    claim := r.claim, commit := r.commit,
    record := r.record, version := r.version, report := r.body, session := r.session, completed := bPass.«at» }
  { s := { s with
      tasks := [taskA s, { taskB s with «at» := 2 }], rows := [row],
      applied := [{ key := r.key, report := r.body }], movedAt := bPass.«at» },
    effects := [], «at» := bPass.«at» }

private def enterB (enterFn : Stepping → Task → Bool → Handoff → String → Notice → Bool → Stepping)
    (known : Bool) : Stepping :=
  let q := mergeEntry known
  let s := agentCase known
  let b := taskB s
  let r := implementationReport
  let (ended, _) := endingOf s b Implementing (q.s.rows.headD default) (run "b" 1 Implementer implB 1)
  let carried : Handoff := { (default : Handoff) with
    word := "implement", version := r.version, role := r.role,
    session := r.session, head := r.commit, body := r.body }
  enterFn q (taskB q.s) false carried "" ended false

/-- With or without a loaded snapshot, `b`'s merge waits while `a` holds the merger. -/
def MergerEntryWaits (enterFn : Stepping → Task → Bool → Handoff → String → Notice → Bool → Stepping) : Prop :=
  ∀ known : Bool, (taskB (enterB enterFn known).s).wait = WaitAgent ∧ mergerStarts (enterB enterFn known).effects "b" = 0

theorem merger_exemption_fires (known : Bool) :
    (taskB (enterB enterMergingExempt known).s).wait = "" ∧
    mergerStarts (enterB enterMergingExempt known).effects "b" = 1 := by
  cases known <;> decide +kernel

theorem merger_exemption_refutes : ¬ MergerEntryWaits enterMergingExempt := by
  intro h
  unfold MergerEntryWaits at h
  have hw := (h true).1
  rw [(merger_exemption_fires true).1] at hw
  exact (by decide +kernel : "" ≠ WaitAgent) hw

private def waiting (known : Bool) : State × List Effect := Workflow.step (agentCase known) bPass

private def aDone (s : State) : State :=
  { s with
    tasks := [{ taskA s with state := TaskDone }, taskB s],
    runningAgents := s.runningAgents.filter (fun o => o.task != "a") }

private def released (known : Bool) : State × List Effect :=
  Workflow.step (aDone (waiting known).1) (NewAgentAvailable 300 3)

private def githubMergedB : State :=
  let s := agentCase false
  { s with
    tasks := [taskA s, { taskB s with pullState := PullRequestMerged, pullRepo := "o/r", pullNumber := 12 }],
    pullRequest := { s.pullRequest with state := PullRequestMerged, repo := "o/r" } }

/-- The report parks `b`; release while `a` works does nothing. Once `a` is done, release starts `b` once.
A merge already made by GitHub is taken without a wait or a merger start. -/
theorem merger_exemption_control :
    MergerEntryWaits (fun st t movedBack carried reason ended fresh =>
      Workflow.enter st t movedBack carried reason ended fresh) ∧
    (∀ known : Bool,
      (taskB (waiting known).1).«at» = 2 ∧ (taskB (waiting known).1).wait = WaitAgent ∧
      mergerStarts (waiting known).2 "b" = 0 ∧
      (waiting known).2.any (fun f => f.kind == EffectAwaitAgent && f.owe.task == "b") = true ∧
      (Workflow.step (waiting known).1 (NewAgentAvailable 250 3)).2 = [] ∧
      (taskB (released known).1).wait = "" ∧ mergerStarts (released known).2 "b" = 1 ∧
      (released known).1.agentWaiters = [] ∧
      (released known).1.runningAgents = [] ∧
      mergerStarts (Workflow.step (released known).1 (NewAgentAvailable 301 3)).2 "b" = 0) ∧
    (let out := Workflow.step githubMergedB bPass
     (taskB out.1).«at» = 2 ∧ (taskB out.1).state = TaskDone ∧ (taskB out.1).wait = "" ∧
       took out.2 "b" 12 = true ∧ mergerStarts out.2 "b" = 0) := by
  refine ⟨?_, ?_, ?_⟩
  · unfold MergerEntryWaits
    intro known
    cases known <;> decide +kernel
  · intro known
    cases known <;> decide +kernel
  · decide +kernel

/-! ## Clearing every debt when one merger completes -/

private def fullLine : List LineStep :=
  [lineStep Planning Planner "LEG-7/planner", lineStep Implementing Implementer implementerClaim true,
   lineStep Testing Tester "LEG-7/tester", lineStep Reviewing Reviewer "LEG-7/reviewer",
   lineStep Retro Implementer implementerClaim, mergeStep]

private def fullTask (id : String) (place : Int64) : Task :=
  { (default : Task) with id, line := fullLine, «at» := place, state := TaskRunning }

private def debtA : MergerDebt := { task := "a", entry := 1 }
private def debtB : MergerDebt := { task := "b", entry := 2 }
private def receiptA : MergerReceipt := { claim := mergerClaim, commit := "m1", generation := 3, entry := 1, task := "a" }
private def receiptB : MergerReceipt := { claim := mergerClaim, commit := "m2", generation := 3, entry := 2, task := "b" }
private def mergerRunA : Run := run "a" 6 Merger mergerClaim 1

private def mergerReportA : Report :=
  { (default : Report) with
    key := "merger", claim := mergerClaim, role := Merger, task := "a", generation := 3,
    serving := 3, entry := 1, commit := "m1", summary := "merged" }

private def mergerReportB : Report := { mergerReportA with key := "merger-b", task := "b", entry := 2, commit := "m2" }

private def debtCase : State :=
  { base with
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h2" }
    tasks := [
      { fullTask "a" 6 with
        state := TaskDone, pullState := PullRequestMerged, pullHead := "m1",
        pullRepo := "acme/widgets", pullNumber := 11 },
      { fullTask "b" 6 with
        state := TaskVerifying, pullState := PullRequestMerged, pullHead := "m2",
        pullRepo := "acme/widgets", pullNumber := 12 }]
    runs := [mergerRunA, run "b" 6 Merger mergerClaim 2]
    mergerOwed := [debtA, debtB] }

private def debtCompletion : Stepping := { s := debtCase, effects := [], «at» := 200 }

/-- The receipt and close judgment are unchanged, but completing any merger clears all debts. -/
def mergerCompletedClearsAll (st : Stepping) (t : Task) (r : Report) (entry : Run) : Stepping :=
  let out := mergerCompleted st t r entry
  { out with s.mergerOwed := [] }

def CompletionKeepsOtherMergerDebt (complete : Stepping → Task → Report → Run → Stepping) : Prop :=
  (complete debtCompletion (taskA debtCase) mergerReportA mergerRunA).s.mergerOwed = [debtB]

/-- The fault leaves `a`'s receipt, but `b` now has no debt on which to take its completion. -/
theorem clear_all_debts_fires :
    let out := mergerCompletedClearsAll debtCompletion (taskA debtCase) mergerReportA mergerRunA
    out.s.mergerOwed = [] ∧ out.s.receipts = [receiptA] ∧
      refused (Workflow.step out.s (NewReport 220 mergerReportB)).2 "HANDOFF_NOT_CURRENT_PHASE" = true := by
  decide +kernel

theorem clear_all_debts_refutes : ¬ CompletionKeepsOtherMergerDebt mergerCompletedClearsAll := by
  unfold CompletionKeepsOtherMergerDebt
  decide +kernel

/-- `a` clears only its debt; its no-run repeat gets the already-recorded reply. `b` clears its own
entry 2 and gets its own receipt. With just one debt, the plant and the copy both clear it. -/
theorem clear_all_debts_control :
    CompletionKeepsOtherMergerDebt mergerCompleted ∧
    (let first := Workflow.step debtCase (NewReport 200 mergerReportA)
     let again := Workflow.step first.1 (NewReport 210 { mergerReportA with
       key := "merger-again", serving := 0,
       entry := 0, claimHolds := "this claim holds no task at all, and LEG-7 is on generation 3 in verifying" })
     let last := Workflow.step first.1 (NewReport 220 mergerReportB)
     first.1.mergerOwed = [debtB] ∧ first.1.receipts = [receiptA] ∧
       refused again.2 "HANDOFF_ALREADY_RECORDED" = true ∧ again.1.mergerOwed = [debtB] ∧
       last.1.mergerOwed = [] ∧ last.1.receipts = [receiptA, receiptB]) ∧
    (let q := { debtCompletion with s.mergerOwed := [debtA] }
     (mergerCompleted q (taskA q.s) mergerReportA mergerRunA).s.mergerOwed = [] ∧
       (mergerCompletedClearsAll q (taskA q.s) mergerReportA mergerRunA).s.mergerOwed = []) ∧
    (let s := (Workflow.step debtCase (NewReport 200 mergerReportA)).1
     let retry := { mergerReportA with serving := 0, task := "missing" }
     recoversByReceipt s retry = true ∧
       recoversByReceipt { s with tasks := s.tasks.map (fun t => { t with state := TaskDone }) } retry = false ∧
       recoversByReceipt { s with receipts := [{ receiptA with task := "" }] } { retry with task := "b" } = true ∧
       (Workflow.step { debtCase with mergerOwed := [debtB] } (NewReport 200 mergerReportA)).1.mergerOwed = [debtB]) := by
  refine ⟨?_, ?_, ?_, ?_⟩
  · unfold CompletionKeepsOtherMergerDebt
    decide +kernel
  · decide +kernel
  · decide +kernel
  · decide +kernel

/-! ## Verifying before the last take -/

private def firstTakeCase : State :=
  { base with
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h2", repo := "acme/widgets", number := 12 }
    tasks := [
      { fullTask "a" 5 with pullState := PullRequestMerged, pullRepo := "acme/widgets", pullNumber := 12 },
      { fullTask "b" 2 with passedHead := "b1" }]
    runs := [run "a" 5 Implementer implementerClaim 2, mergerRunA] }

private def retroReport : Report :=
  { (default : Report) with
    key := "retro", claim := implementerClaim, role := Implementer, task := "a",
    generation := 3, serving := 3, entry := 2, commit := "h2", summary := "retro", rating := 4,
    reason := "fit" }

private def firstTake : State × List Effect := Workflow.step firstTakeCase (NewReport 300 retroReport)

private def lastTakeCase : State :=
  let s := firstTake.1
  { s with
    tasks := [taskA s, { taskB s with «at» := 5, pullState := PullRequestMerged, pullRepo := "acme/widgets", pullNumber := 13 }],
    runs := s.runs ++ [run "b" 5 Implementer implementerClaim 3] }

private def lastTake : State × List Effect :=
  Workflow.step lastTakeCase (NewReport 500 { retroReport with key := "retro-b", task := "b", entry := 3, rating := 5 })

private def firstTakeEntry : Stepping :=
  { s := { firstTakeCase with
      tasks := [{ taskA firstTakeCase with «at» := 6 }, taskB firstTakeCase] },
    effects := [], «at» := 300 }

/-- The take still emits its effect and records the correct debt but skips the last-task test. -/
def takeMergeAlwaysVerifying (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) : Stepping :=
  let st := forgetRunningAgent st t.id
  let entry := entryRun st.s.runs t.id t.«at» step.role
  let (ti, _) := taskIndex st.s.tasks t.id
  let debt := mergerDebtAfterTake st.s.mergerOwed t.id entry
  let st := { st with s.mergerOwed := debt, s.tasks := putTask st.s.tasks ti { t with state := TaskVerifying } }
  let st := tellEnded st ended
  (emit st { (default : Effect) with
    kind := EffectTakeMerge
    step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role, claim }
    merge := { repo := t.pullRepo, number := t.pullNumber } }).2

private def takeA (take : Stepping → Task → LineStep → String → Notice → Stepping) : Stepping :=
  take firstTakeEntry (taskA firstTakeEntry.s) mergeStep mergerClaim default

def FirstTakeEndsOnlyItsTask (take : Stepping → Task → LineStep → String → Notice → Stepping) : Prop :=
  (taskA (takeA take).s).state = TaskDone ∧ (taskB (takeA take).s).state = TaskRunning

/-- The mutant takes `a`'s merge and records its entry, but makes `a` verify while `b` works. -/
theorem always_verifying_fires :
    let out := takeA takeMergeAlwaysVerifying
    (taskA out.s).state = TaskVerifying ∧ (taskB out.s).state = TaskRunning ∧
      out.s.mergerOwed = [debtA] ∧ took out.effects "a" 12 = true := by
  decide +kernel

theorem always_verifying_refutes : ¬ FirstTakeEndsOnlyItsTask takeMergeAlwaysVerifying := by
  unfold FirstTakeEndsOnlyItsTask
  decide +kernel

/-- The first report leaves only `a` done and its merger owed. A repeat takes nothing; then `b`'s
own (last) take enters verifying. Neither the real nor the faulty take changes `a` in that last case. -/
theorem always_verifying_control :
    FirstTakeEndsOnlyItsTask takeMerge ∧
    (taskA firstTake.1).«at» = 6 ∧ (taskA firstTake.1).state = TaskDone ∧
    (taskB firstTake.1).«at» = 2 ∧ (taskB firstTake.1).state = TaskRunning ∧
    firstTake.1.mergerOwed = [debtA] ∧ took firstTake.2 "a" 12 = true ∧
    (let again := Workflow.step firstTake.1 (NewReport 400 retroReport)
     again.1.tasks = firstTake.1.tasks ∧ again.1.mergerOwed = [debtA] ∧
       again.2.any (fun f => f.kind == EffectTakeMerge) = false) ∧
    (taskA lastTake.1).state = TaskDone ∧ (taskB lastTake.1).«at» = 6 ∧
    (taskB lastTake.1).state = TaskVerifying ∧ lastTake.1.mergerOwed = [debtA] ∧ took lastTake.2 "b" 13 = true ∧
    (let b := { taskB lastTakeCase with «at» := 6 }
     let q : Stepping := { s := { lastTakeCase with tasks := [taskA lastTakeCase, b] }, effects := [], «at» := 500 }
     let out := takeMergeAlwaysVerifying q b mergeStep mergerClaim default
     (taskA out.s).state = TaskDone ∧ (taskB out.s).state = TaskVerifying ∧ out.s.mergerOwed = [debtA]) := by
  refine ⟨?_, ?_⟩
  · unfold FirstTakeEndsOnlyItsTask
    decide +kernel
  · decide +kernel

/-- info: 'Workflow.Faults.SeveralMerges.merger_exemption_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_exemption_fires
/-- info: 'Workflow.Faults.SeveralMerges.merger_exemption_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_exemption_refutes
/-- info: 'Workflow.Faults.SeveralMerges.merger_exemption_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_exemption_control
/-- info: 'Workflow.Faults.SeveralMerges.clear_all_debts_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clear_all_debts_fires
/-- info: 'Workflow.Faults.SeveralMerges.clear_all_debts_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clear_all_debts_refutes
/-- info: 'Workflow.Faults.SeveralMerges.clear_all_debts_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms clear_all_debts_control
/-- info: 'Workflow.Faults.SeveralMerges.always_verifying_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms always_verifying_fires
/-- info: 'Workflow.Faults.SeveralMerges.always_verifying_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms always_verifying_refutes
/-- info: 'Workflow.Faults.SeveralMerges.always_verifying_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms always_verifying_control

end Workflow.Faults.SeveralMerges
