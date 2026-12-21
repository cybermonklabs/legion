import Cores.Workflow.Witnesses.OwnHeadRead

/-!
# The table of the merge's gate for a task whose own pull request merged (LEGION, 2026-12-17 04:13Z)

LEGION's decision of 2026-12-17 04:13Z (INFRA-3570), after cybermonklabs/legion#9982's review: a task that merges and
whose own pull request merged to main stands as merged at its merge's gate, so its merge moves the issue to verifying
also where the read of its own head lacks one of its inputs (the spec's R7 and R24 at v104); a merge into another
issue's branch is no merge of the task's work (v105). Each case is read on the copy's step at a `Settle`.

The fixture: a plan that attests; `a` implements and is done at `head-a`; `m` implements, needs `a`, merges, and waits
for attestation at its implementing place 1, before its merge at place 2, its implementer's row completed at `h`, its
pass at `h`; the read of `h` stands, it compared `a@head-a`, and it lacks `a` (`lackingRead`) or holds it
(`holdingRead`). The issue's pull request, which the move into the merge reads, is `m`'s own pull request #7 in the
state its case names.

- `merged_lacking_moves`: `m`'s pull request merged to main, the read lacking `a`: the gate lets `m` through, and its
  merge takes the merge already made: `m` is verifying at its merge, the phase-finished notice, `take_merge` of #7 and
  the end of its step. Before the decision `m` waited there forever (`Faults/MergedGateWaits.lean`).
- `merged_holding_moves`: the same with the read holding `a`: the same answer, as before the decision.
- `open_lacking_returns`: `m`'s pull request open, the read lacking `a`: the settle returns `m` to its implementation
  step, its count of returns raised, its start owed carrying `h` as the head that failed (LEGION 2026-12-16 22:53Z).
- `issue_base_lacking_returns`: `m`'s pull request merged into another issue's branch, the read lacking `a`: no merge
  of `m`'s work (v105), so the settle returns `m` as in `open_lacking_returns`, and it does not stand as merged.
- `merged_unread_moves`: `m`'s pull request merged to main and no read of `h`: `m` stands as merged at the gate whatever
  a read would find, so it moves as in `merged_lacking_moves`, and no read of `h` is asked: no read of its head can send
  merged work back (main's `mergeAttested`, `workflow/attestation.go:867-871` at cybermonklabs/legion#9982's 22fa0ba1).
- `merged_lacking_moves` meets the loader's contract (`MergedGate.GatePullLoaded`, LEGION 2026-12-17 05:01Z: a
  `Settle` loads the own pull request of a task at its merge's gate). The same gate with no pull request loaded takes
  the same merge, since the move reads `m`'s own pull request (LEGION 2026-12-18 01:51Z):
  `Witnesses/MergedGateUnloaded.lean`'s `unloaded_takes_merge`.
- `issue_base_passed_returns`: #9982's `c`, passed with its read lacking `a`, its pull request merged into another
  issue's branch: it does not stand as on main (v105), so the settle returns it, where `read_lacking_input_keeps_passed`
  leaves `c` whose pull request merged to main.
-/

namespace Workflow.Witnesses.MergedGate

open Workflow Workflow.Witnesses.OwnHeadRead

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- The read of `h` that found `a` missing. -/
def lackingRead : List Input := [{ key := "head:m", head := "h" }]

/-- The read of `h` that found `a` at `head-a`. -/
def holdingRead : List Input := [{ key := "a", head := "head-a" }, { key := "head:m", head := "h" }]

/-- `m` at the merge's gate, with the record `inputs`, its own pull request in state `pull` at `h`, merged into another
issue's branch where `intoBase`. A read of `h`, where `inputs` holds one, compared `a@head-a`. -/
def mTask (inputs : List Input) (pull : String) (intoBase : Bool) : Task :=
  { (default : Task) with
    id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"], passedHead := "h",
    joinedHead := "h", joinedInputs := inputs, pullState := pull, pullHead := "h",
    pullMergedIntoIssueBase := intoBase, pullRepo := "o/r", pullNumber := 7, line := [implStep, mergeStep],
    readCompared := carried, readComparedKnown := true }

/-- `m`'s own pull request #7 as the issue's. -/
def mPull (pull : String) (intoBase : Bool) : PullRequest :=
  { (default : PullRequest) with
    state := pull, head := "h", repo := "o/r", number := 7, task := "m", mergedIntoIssueBase := intoBase }

def atGate (inputs : List Input) (pull : String) (intoBase : Bool) (issuePull : PullRequest) : State :=
  { (default : State) with
    attests := true, issue := "L-1", generation := 1, owner := "arch",
    tasks := [aTask, mTask inputs pull intoBase],
    pullRequest := issuePull,
    rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1, commit := "h" }],
    runs := [{ (default : Run) with
      task := "m", place := 1, role := Implementer, claim := "impl-m", entry := 1, given := true }] }

/-- `m`'s pull request merged to main, the read lacking `a`. -/
def mergedLacking : State := atGate lackingRead PullRequestMerged false (mPull PullRequestMerged false)

/-- `m`'s pull request merged to main, the read holding `a`. -/
def mergedHolding : State := atGate holdingRead PullRequestMerged false (mPull PullRequestMerged false)

/-- What the start of a returned `m` carries: its own head as the head that failed, and the input `a@head-a` it lacks. -/
def mFailed : FailedInput :=
  { (default : FailedInput) with task := "m", place := 1, input := "m", head := "h", lacking := carried }

def mergedLackingOut : State × List Effect := step mergedLacking (NewSettle 100)

theorem merged_lacking_moves :
    (mergedLackingOut.1.tasks.getD 1 default).«at» = 2 ∧
    (mergedLackingOut.1.tasks.getD 1 default).state = TaskVerifying ∧
    (mergedLackingOut.1.tasks.getD 1 default).wait = "" ∧ (mergedLackingOut.1.tasks.getD 1 default).pass = 0 ∧
    mergedLackingOut.2.map (·.kind) = [EffectNotice, EffectTakeMerge, EffectEndStep] ∧
    (mergedLackingOut.2.getD 1 default).merge.number = 7 ∧ (mergedLackingOut.2.getD 1 default).step.task = "m" ∧
    (mergedLackingOut.2.getD 1 default).step.place = 2 := by
  decide +kernel

def mergedHoldingOut : State × List Effect := step mergedHolding (NewSettle 100)

theorem merged_holding_moves :
    (mergedHoldingOut.1.tasks.getD 1 default).«at» = 2 ∧
    (mergedHoldingOut.1.tasks.getD 1 default).state = TaskVerifying ∧
    (mergedHoldingOut.1.tasks.getD 1 default).wait = "" ∧
    mergedHoldingOut.2 = mergedLackingOut.2 := by
  decide +kernel

/-- What a returned `m` reads: running at place 1, its count of returns raised, waiting for nothing, its start owed at
place 1 moved back, carrying `h` as the head that failed. -/
def ReturnedM (o : State × List Effect) : Prop :=
  (o.1.tasks.getD 1 default).state = TaskRunning ∧ (o.1.tasks.getD 1 default).«at» = 1 ∧
    (o.1.tasks.getD 1 default).pass = 1 ∧ (o.1.tasks.getD 1 default).wait = "" ∧
    o.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (o.2.getD 0 default).owe.task = "m" ∧
    (o.2.getD 0 default).owe.place = 1 ∧ (o.2.getD 0 default).owe.movedBack = true ∧
    (o.2.getD 0 default).owe.failed = mFailed

instance (o : State × List Effect) : Decidable (ReturnedM o) := by unfold ReturnedM; infer_instance

def openLackingOut : State × List Effect :=
  step (atGate lackingRead PullRequestOpen false (mPull PullRequestOpen false)) (NewSettle 100)

theorem open_lacking_returns : ReturnedM openLackingOut := by
  decide +kernel

def issueBaseLackingOut : State × List Effect :=
  step (atGate lackingRead PullRequestMerged true (mPull PullRequestMerged true)) (NewSettle 100)

theorem issue_base_lacking_returns : ReturnedM issueBaseLackingOut := by
  decide +kernel

def mergedUnreadOut : State × List Effect :=
  step (atGate [] PullRequestMerged false (mPull PullRequestMerged false)) (NewSettle 100)

theorem merged_unread_moves :
    (mergedUnreadOut.1.tasks.getD 1 default).«at» = 2 ∧
    (mergedUnreadOut.1.tasks.getD 1 default).state = TaskVerifying ∧
    mergedUnreadOut.2.map (·.kind) = [EffectNotice, EffectTakeMerge, EffectEndStep] := by
  decide +kernel

/-- #9982's `c`, passed with its read lacking `a`, its pull request merged into another issue's branch. -/
def cIssueBase : State :=
  { withC lacking PullRequestMerged with
    tasks := [aTask, { cTask lacking PullRequestMerged with pullMergedIntoIssueBase := true }] }

def cIssueBaseOut : State × List Effect := step cIssueBase (NewSettle 100)

theorem issue_base_passed_returns :
    (cIssueBaseOut.1.tasks.getD 1 default).state = TaskRunning ∧ (cIssueBaseOut.1.tasks.getD 1 default).«at» = 1 ∧
    (cIssueBaseOut.1.tasks.getD 1 default).pass = 1 ∧
    cIssueBaseOut.2.map (·.kind) = [EffectOweTask, EffectOpen] ∧ (cIssueBaseOut.2.getD 0 default).owe.failed = cFailed := by
  decide +kernel

/-- info: 'Workflow.Witnesses.MergedGate.merged_lacking_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_lacking_moves
/-- info: 'Workflow.Witnesses.MergedGate.merged_holding_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_holding_moves
/-- info: 'Workflow.Witnesses.MergedGate.open_lacking_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_lacking_returns
/--
info: 'Workflow.Witnesses.MergedGate.issue_base_lacking_returns' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms issue_base_lacking_returns
/-- info: 'Workflow.Witnesses.MergedGate.merged_unread_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_unread_moves
/--
info: 'Workflow.Witnesses.MergedGate.issue_base_passed_returns' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms issue_base_passed_returns

/-! ## A co-read does not make its other attester a prerequisite -/

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", attests := true }

def aGate (readsB : Bool) : Task :=
  let inputs : List Input := if readsB then [{ key := "b", head := "hb" }] else []
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation, line := [implStep, mergeStep],
    needs := if readsB then ["b"] else [], passedHead := "ha", joinedHead := "ha",
    joinedInputs := inputs ++ [{ key := "head:a", head := "ha" }], readCompared := inputs,
    readComparedKnown := true }

def bInput (done : Bool) : Task :=
  { (default : Task) with
    id := "b", «at» := 1, state := if done then TaskDone else TaskPassed, passedHead := "hb", line := [implStep] }

def coReadEvidence (aHead : String) : List Attestation :=
  [{ (default : Attestation) with
      task := "a", attester := "t", position := 1, entry := 1, attempt := 1,
      sourceHead := aHead, readHead := "ht", verdict := VerdictPass },
   { (default : Attestation) with
      task := "b", attester := "t", position := 1, entry := 1, attempt := 1,
      sourceHead := "hb", readHead := "ht", verdict := VerdictPass }]

/-- C needs A's merge. T reads A and B, and U needs C before it can attest B. -/
def coReadGate (readsB : Bool) (evidence : List Attestation) : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [aGate readsB, bInput readsB,
        { (default : Task) with id := "c", state := TaskRunning, needs := ["a"], line := [implStep] },
        { (default : Task) with id := "u", state := TaskRunning, needs := ["b", "c"], line := [testStep] },
        { (default : Task) with
          id := "t", «at» := 1, state := TaskRunning, joinAttempt := 1, needs := ["a", "b"], line := [testStep] }],
      evidence },
    effects := [], «at» := 100 }

/-- A is both a merging task and an implementation input of T and C. -/
theorem merging_input_reached :
    let s := (coReadGate false []).s
    let a := s.tasks.getD 0 default
    let c := s.tasks.getD 2 default
    let t := s.tasks.getD 4 default
    merges a = true ∧ a.id ∈ c.needs ∧ a.id ∈ t.needs ∧
      a.id ∈ implementationInputs s.tasks c ∧ a.id ∈ implementationInputs s.tasks t := by
  decide +kernel

/-- The gate can open while C and U still have no step. -/
theorem co_read_does_not_hold_a :
    (mergeAttested (coReadGate false (coReadEvidence "ha")) 0).1 = true := by
  decide +kernel

/-- The gate still waits without T's current evidence, or without U's evidence when A reads B. -/
theorem gate_waits_for_relevant_evidence :
    (mergeAttested (coReadGate false []) 0).1 = false ∧
    (mergeAttested (coReadGate false (coReadEvidence "old-ha")) 0).1 = false ∧
    (mergeAttested (coReadGate true (coReadEvidence "ha")) 0).1 = false := by
  decide +kernel

/-- The gate with its outer wait narrowed, but with recursive co-reads still expanding its attestation scope. -/
def coReadRecursion (st : Stepping) (ti : Nat) : Bool × Stepping :=
  let f := finishAttested st
  let t := f.s.tasks.getD ti default
  let g := if onMain t then f else queueAttestationRead f f.s t
  let s := g.s
  (!s.tasks.any (fun u => u.id != t.id && reads s.tasks t.id u.id && !inputDone u) &&
    (onMain t || (passedHeadCurrent s t && inputsDone s.tasks t && joinedCurrent s.tasks t &&
      taskAttested s t.id && attesterCovered s t && containsAttestationHeads s t)), g)

/-- A has reached passed here to isolate recursion from the old reader's refusal of a head at its gate. -/
def coReadPassed : Stepping :=
  let x := coReadGate false (coReadEvidence "ha")
  { x with s.tasks := x.s.tasks.set 0 { aGate false with state := TaskPassed } }

/-- The narrowed outer loop has no blocker. T is covered on the first walk, which adds B;
the second walk reaches U and shuts the gate. -/
theorem co_read_recursion_fires :
    (let s := (finishAttested coReadPassed).s
     let a := s.tasks.getD 0 default
     s.tasks.any (fun u => u.id != a.id && reads s.tasks a.id u.id && !inputDone u) = false ∧
     attestedPass s ["a"] = some (["a", "b"], true) ∧ attestedPass s ["a", "b"] = none) ∧
    (coReadRecursion coReadPassed 0).1 = false := by
  decide +kernel

/-- With the same input and outer wait check, the copy opens where recursive co-reads hold the gate shut. -/
theorem co_read_recursion_refuted :
    (coReadRecursion coReadPassed 0).1 ≠ (mergeAttested coReadPassed 0).1 := by
  have opens : (mergeAttested coReadPassed 0).1 = true := by decide +kernel
  rw [co_read_recursion_fires.2, opens] <;> decide

/-- info: 'Workflow.Witnesses.MergedGate.co_read_recursion_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms co_read_recursion_refuted

/-- info: 'Workflow.Witnesses.MergedGate.co_read_recursion_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms co_read_recursion_fires

/-- info: 'Workflow.Witnesses.MergedGate.co_read_does_not_hold_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms co_read_does_not_hold_a
/--
info: 'Workflow.Witnesses.MergedGate.gate_waits_for_relevant_evidence' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms gate_waits_for_relevant_evidence

end Workflow.Witnesses.MergedGate
