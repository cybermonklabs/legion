import Cores.Workflow.ProgressStalls

/-!
# The review handler's write against progress on #10082's core (INFRA-6532)

#10082's engine review handler (`Engine.review`, `workflow/review.go`, and its round settles) is the write
`EngineWrite.reviewWrite` (`Fact.lean`), which admits any state: its model is the after-cutover pull request's
(SHARED, the classification's row "Review handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t,
1)"; p-after-cutover's "the review handler as an engine write", `infra-6532/review-handler`). Each step of the proof
that reads it is a `sorry` naming that row (`ProgressWrites.writeKeeps`, `ProgressHolds.write_keeps_unheld`). This
module is that row's route: two facts the engine makes, from a state that keeps `Inv` and `Kept` where every open task
has a next move, through the handler's write. On #10082's copy it ended where an open task had none; the unstood
rejoin now settles it, and every open task keeps a next move (`reviewWrite_rejoins`).

The route is b66fed97's `ReviewHandler.handler_leaves_unstood` (the reviewer's own request for changes before it
completes), whose write is the state b66fed97's model of the handler computed, and the state the core's own rejection
writes (`ProgressCloseRoute.fact1_route`) but for the row, which no report completed:

* `rvBefore`: `a` implements and passed at `a1`, the read of its own head standing; `m` implements nothing, needs `a`,
  reviews (attesting `a`) then merges, and stands idle at its review, its reviewer's run open and its report owed (M3);
  `a` waits for its attester `m` (M6).
* Fact 1 (`rvFact1`): the handler's write (`rvHandled`, an `EngineWrite.reviewWrite`): `m`'s row holds the reviewer's
  request for changes at `m1`, not completed; `m`'s evidence fails `a` at `a1`; `a` is returned to its implementation;
  `m` waits for its attestation; the issue moved. Then the engine hands the core `a`'s start (`Events.AwaitAgent`),
  which its agent is free to take, so the core owes it. The state it leaves, `rvAfter1`, keeps `Inv` and `Kept`, and
  every open task has a next move: `a` its owed start (M1), `m` waits on its need `a` (M6).
* Fact 2 (`rvFact2`): the engine's start of `a`'s run, its delivery, and `a`'s implementer's completion at `a1`: `a`
  passes. `m`'s join is ready, and its row is not completed and requests changes. #10082's settle skipped a wait whose
  work does not stand (`Step.lean:493-494` there), before any rejoin, and left `a` and `m` with no next move. The
  settle now rejoins `m`, which implements nothing (`UnstoodRules.pass_rejoins_unstood`): `m` waits for the join of its
  next attempt (M5) and `a` waits on its attester `m` (M6), so every open task has a next move
  (`reviewWrite_rejoins`).
-/

namespace Workflow
namespace Progress
namespace Stalls

/-! ## The fixture -/

def rvImplStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true }

def rvReviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-9/reviewer", attests := true }

def rvMergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-9/merger" }

/-- `a` implements; it passed at `a1`, the read of its own head standing, its own pull request open at `a1`. -/
def rvInput : Task :=
  { (default : Task) with
    id := "a", line := [rvImplStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1",
    readComparedKnown := true }

/-- `m` implements nothing: it needs `a`, joined at `a1` on its head `m1`, and its line is a review that attests `a`,
then the merge. It stands at its review. -/
def rvReviewer : Task :=
  { (default : Task) with
    id := "m", line := [rvReviewStep, rvMergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "m1" }

/-- Generation 2 of an attesting plan: `m`'s reviewer runs entry 1 of its review, its run open, its row not written;
`a`'s implementer ran entry 1. -/
def rvBefore : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    runningAgentsKnown := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", number := 9, task := "m" },
    tasks := [rvInput, rvReviewer],
    runs := [ran "a" Implementer "LEG-9/impl" 1 1, ran "m" Reviewer "LEG-9/reviewer" 1 1],
    openRuns := [{ (default : OpenRun) with
                   generation := 2, task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1 }] }

/-- `m` needs `a`. -/
def rvRank (x : String) : Nat := if x = "m" then 1 else 0

/-- **The handler's write** (b66fed97's `ReviewHandler.afterReview`): the reviewer's request for changes of `m1`,
submitted before it completes, recorded on `m`'s row (its decision and the head it read), not completed; `m`'s evidence
fails `a` at `a1` and `a` is returned to its implementation, its count of returns raised, its start handed off; `m`
waits for its attestation; the issue moved at 200. -/
def rvHandled : State :=
  { rvBefore with
    movedAt := 200,
    tasks := [{ rvInput with state := TaskRunning, pass := 1 }, { rvReviewer with wait := WaitAttestation }],
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", reviewedHead := "m1",
      reviews := [{ claim := "LEG-9/reviewer", head := "m1", entry := 1 }],
      decision := { (default : ReviewDecision) with
        state := DecisionChangesRequested, head := "m1", body := "a is wrong" } }],
    evidence := [{ (default : Attestation) with
      task := "a", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "m1",
      verdict := VerdictFail }] }

/-- The start of `a`'s implementation the handler's transition hands the core (`startWith`, `Events.AwaitAgent`). -/
def rvStart : Owe :=
  { (default : Owe) with
    claim := "LEG-9/impl", role := Implementer, task := "a", place := 1, phase := Implementing, movedBack := true }

/-- Fact 1: the handler's write and the hand-off of `a`'s start; then the close. -/
def rvFact1 : List Act := [.write rvHandled, .event (NewAwaitAgent 200 rvStart)]

def rvAfter1 : State := factOf step rvBefore rvFact1 210 [] []

/-- `a`'s implementer's run at place 1, entry 2 (the entry the hand-off's `enterReady` raised), in the generation. -/
def rvRun : OpenRun :=
  { generation := 2, task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 2, retroOpen := false }

/-- `a`'s implementer's completion of entry 2 at the same commit `a1`. -/
def rvImplReport : Report :=
  { (default : Report) with
    key := "impl-2", claim := "LEG-9/impl", role := Implementer, task := "a", generation := 2, serving := 2, entry := 2,
    commit := "a1", summary := "again", body := "{\"impl\":2}", record := "rec-impl",
    version := 1, session := "s-impl" }

/-- Fact 2: the start of `a`'s run, its delivery (effect 1, fact 1's owe), `a`'s implementer's report at `a1`; then the
close. -/
def rvFact2 (s : State) : List Act :=
  [.write { s with openRuns := s.openRuns ++ [rvRun] }, .event (NewDelivered 250 1), .event (NewReport 260 rvImplReport)]

def rvAfter2 : State := factOf step rvAfter1 (rvFact2 rvAfter1) 300 [] []

/-! ## The route -/

/-- A state of two tasks: each open task of it is one of the two. -/
theorem rv_two {s : State} {P : Task → Prop} (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default])
    (h0 : P (s.tasks.getD 0 default)) (h1 : P (s.tasks.getD 1 default)) : ∀ t ∈ s.tasks, P t := by
  intro t ht
  rw [hl] at ht
  cases ht with
  | head => exact h0
  | tail _ ht =>
    cases ht with
    | head => exact h1
    | tail _ ht => cases ht

/-- Every open task of `rvBefore` has a next move: `m` its report (M3); `a` waits for its attester `m` (M6). -/
theorem rvBefore_progressing (reaches : Notice → Prop) : Progressing reaches rvBefore := by
  intro _ t ⟨ht, _⟩
  have hm : NextMove reaches rvBefore (rvBefore.tasks.getD 1 default) := .report (by decide +kernel) (by decide +kernel)
  refine rv_two (P := NextMove reaches rvBefore) (by decide +kernel) ?_ hm t ht
  exact .waitsOn (u := rvBefore.tasks.getD 1 default) (by decide +kernel)
    (WaitsFor.attester (x := (rvBefore.tasks.getD 0 default).id) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)) hm

/-- Fact 1 meets the fact's contract: the handler's write is an engine write (`reviewWrite`) whose result meets the
loader's contract, holds no hold and keeps the running steps; the hand-off is the start of `a`'s step. -/
theorem rvFact1_ok : FactActs step 210 [] [] rvBefore [] rvFact1 := by
  refine ⟨trivial, [], [], .reviewWrite _ _, by contract_dec rvRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Every open task of `rvAfter1` has a next move: `a` its owed start (M1); `m` waits on its need `a` (M6). -/
theorem rvAfter1_progressing (reaches : Notice → Prop) : Progressing reaches rvAfter1 := by
  intro _ t ⟨ht, _⟩
  have ha : NextMove reaches rvAfter1 (rvAfter1.tasks.getD 0 default) := .owed (by decide +kernel) (by decide +kernel)
  refine rv_two (P := NextMove reaches rvAfter1) (by decide +kernel) ha ?_ t ht
  exact .waitsOn (u := rvAfter1.tasks.getD 0 default) (by decide +kernel)
    (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha

theorem rvFact2_ok : FactActs step 300 [] [] rvAfter1 [] (rvFact2 rvAfter1) := by
  refine ⟨trivial, [], [(rvRun.task, rvRun.place)], .startRun rvAfter1 rvRun (by decide +kernel) (by decide +kernel),
    by contract_dec rvRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The review handler's write, its route now settled** (`EngineWrite.reviewWrite`; the classification's row "Review
handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t, 1)"). From `rvBefore`, which keeps `Inv` and
`Kept` and where every open task has a next move, fact 1 (the handler's write, then the hand-off of `a`'s start) meets
the fact's contract and leaves `rvAfter1`, where every open task has a next move. From it, fact 2 meets the fact's
contract and leaves `rvAfter2`, which keeps `Inv` and `Kept`. `m`'s work there does not stand, the settle rejoins it,
and every open task has a next move: `m` its join (M5), `a` waits on its attester `m` (M6). On #10082's copy this route
stalled. The write itself still admits any state: its steps are the gap pending t-g1-rha. -/
theorem reviewWrite_rejoins :
    Inv rvBefore ∧ Kept rvBefore ∧ (∀ reaches, Progressing reaches rvBefore) ∧ EngineWrite rvBefore rvHandled [] [] ∧
      FactActs step 210 [] [] rvBefore [] rvFact1 ∧ Inv rvAfter1 ∧ (∀ reaches, Progressing reaches rvAfter1) ∧
      FactActs step 300 [] [] rvAfter1 [] (rvFact2 rvAfter1) ∧ Inv rvAfter2 ∧ Kept rvAfter2 ∧
      Close.WorkUnstood rvAfter2 (rvAfter2.tasks.getD 1 default) ∧ (rvAfter2.tasks.getD 1 default).wait = WaitJoin ∧
      ∀ reaches, Progressing reaches rvAfter2 := by
  refine ⟨by inv_dec rvRank, by decide +kernel, rvBefore_progressing, .reviewWrite _ _, rvFact1_ok,
    by inv_dec rvRank, rvAfter1_progressing, rvFact2_ok, by inv_dec rvRank, by decide +kernel,
    by unfold Close.WorkUnstood; decide +kernel, by decide +kernel, fun reaches => ?_⟩
  intro _ t ⟨ht, _⟩
  have hm : NextMove reaches rvAfter2 (rvAfter2.tasks.getD 1 default) := .join (by decide +kernel) (by decide +kernel)
  refine rv_two (P := NextMove reaches rvAfter2) (by decide +kernel) ?_ hm t ht
  exact .waitsOn (u := rvAfter2.tasks.getD 1 default) (by decide +kernel)
    (WaitsFor.attester (x := (rvAfter2.tasks.getD 0 default).id) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)) hm

/-- info: 'Workflow.Progress.Stalls.reviewWrite_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewWrite_rejoins

end Stalls
end Progress
end Workflow
