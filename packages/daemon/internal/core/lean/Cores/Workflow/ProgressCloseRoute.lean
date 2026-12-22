import Cores.Workflow.ProgressStalls

/-!
# The route to an attester's failed own evidence, which #10082's close leaves (INFRA-6532)

INFRA-6532, the stall `Close.StaleOwnEvidence` (`ProgressClose.lean`; the classification's row "Stale-evidence rerun,
its two guards, rules 16 and 20"; after-cutover PR: stale evidence, `infra-6532/stale-evidence`): an open attesting task
that implements nothing and is not on main, whose own evidence for an input it attests is stale or a verdict other than
a pass at that input's current passed head. On b66fed97 the settle's stale-evidence rerun (LEGION 2026-12-18 07:39Z)
rejoined such an attester, and this route ended at fact 2 with every open task moving (`route_ends` there). #10082's
copy has no such rerun: fact 2's close leaves the attester waiting at its gate, and the route reaches the stall from a
state where every open task has a next move (`route_stalls`).

The fixture `r0` is row8-check.md's case (b1) with the input not on main: task `a` implements, passed at `a1`, the read
of its own head standing, its own pull request open at `a1` (so `onMainByOwnPullRequest a = false`); task `c`
implements nothing, needs `a`, reviews (attesting) then merges, its own row approved at `c1` (its own pull request
#12's head), while the linked pull request #13 requests changes; `c`'s reviewer's report is owed.

* Fact 1 (`acts1`, the reviewer's report): the round is rejected by #13 (`reviewRound`); `rejectedAttestation` writes a
  fail of `a` at `a1` by `c` and returns; `returnWork` makes `c` wait for attestation and returns `a` (revocable) to its
  implementation step, its start owed. The state it leaves, `r1`, keeps `Inv` and `Kept`, and every open task has a
  next move: `a` its owed start (M1), `c` waits on its need `a` (M6).
* Fact 2 (`acts2`): the engine's start of `a`'s implementer run (`EngineWrite.startRun`), the start's delivery, then
  `a`'s implementer's completion at the same commit `a1`. `report` moves `a` on (`letsImplementationMove` of the issue's
  open pull request) and `passAttested` passes it at `a1`. `c`'s evidence still holds the fail of `a` at `a1`, a verdict
  other than a pass at `a`'s current passed head. #10082's settle rejoins `c` only where its row failed or its join is
  stale (`Step.lean:495-498`), neither here, and moves it on through its review (approved at its pull request's head)
  to its merge's gate, which waits for `a`. So `c` waits at its gate for `a`, and `a`'s finish waits for its attester
  `c`, which does not cover it: neither has a next move, and the result is in `StaleOwnEvidence` (`route_stalls`).
-/

namespace Workflow.Progress.Close.Route

open Workflow Workflow.Progress
open Workflow.Progress.Stalls (Stalls no_move_all)

/-! ## The fixture -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: implements, passed at `a1`, the read of its own head standing, its own pull request open at `a1`: not on
main. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1",
    readComparedKnown := true }

/-- `c`: implements nothing, needs `a`, reviews (attesting) then merges; its join took `a1` into `c1`, its own pull
request #12 open at `c1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    attestationTargets := some ["a"],
    joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "c1" }

/-- `c`'s own pull request #12, the issue's. -/
def ownPull : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c", mergeState := "clean" }

/-- The linked pull request #13, open, with changes requested at `l1`. -/
def linkedRejected : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "l1", repo := "o/r", number := 13, mergeState := "clean",
    decision := { (default : ReviewDecision) with state := DecisionChangesRequested, head := "l1", body := "L: fix this" } }

/-- `c`'s reviewer's run at place 1, open in the issue's generation. -/
def reviewerRun : OpenRun :=
  { generation := 3, task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, retroOpen := false }

/-- Case (b1) with `a` not on main: `c`'s reviewer row holds the reviewer's own approval at `c1`, the linked pull
request requests changes; `c`'s reviewer's report is owed. -/
def r0 : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, pullRequest := ownPull, tasks := [aTask, cTask],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
    rows := [{ (default : Row) with
      task := "c", place := 1, role := Reviewer,
      decision := { (default : ReviewDecision) with state := DecisionApproved, head := "c1", body := "review body" } }],
    linked := [linkedRejected], openRuns := [reviewerRun] }

/-- The plan's needs: `a` below `c`. -/
def rank (id : String) : Nat := if id == "c" then 1 else 0

/-! ## The facts -/

/-- `c`'s reviewer's completion at `c1`, naming no task. -/
def reviewerReport : Report :=
  { (default : Report) with
    key := "rev-1", claim := "v", role := Reviewer, task := "c", generation := 3, serving := 3, entry := 1,
    commit := "c1", summary := "review", body := "{\"review\":1}", record := "rec-rev",
    version := 1, session := "s-rev" }

def reported : Event := NewReport 200 reviewerReport

/-- Fact 1: the reviewer's report; then its close. -/
def acts1 : List Act := [.event reported]

def r1 : State := factOf step r0 acts1 210 [] []

/-- `a`'s implementer's run at place 1, entry 2 (the entry `returnInput`'s `enter` raised), in the generation. -/
def aRun : OpenRun :=
  { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2, retroOpen := false }

/-- The engine's start of `a`'s run (`EngineWrite.startRun`). -/
def started (s : State) : State := { s with openRuns := s.openRuns ++ [aRun] }

/-- `a`'s implementer's completion of entry 2 at the same commit `a1`. -/
def implReport : Report :=
  { (default : Report) with
    key := "impl-2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "a1", summary := "again", body := "{\"impl\":2}", record := "rec-impl",
    version := 1, session := "s-impl" }

/-- Fact 2 scopes the stored pull request to `a`, starts and delivers its run, then reports at `a1`. -/
def acts2 (s : State) : List Act :=
  let loaded := loadReportHead s implReport.task implReport.commit
  [.write loaded, .write (started loaded), .event (NewDelivered 250 1), .event (NewReport 260 implReport)]

def r2 : State := factOf step r1 (acts2 r1) 300 [] []

/-! ## Helpers -/

/-- A state of two tasks: each open task of it is one of the two. -/
theorem two_tasks {s : State} {P : Task → Prop} (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default])
    (h0 : P (s.tasks.getD 0 default)) (h1 : P (s.tasks.getD 1 default)) : ∀ t ∈ s.tasks, P t := by
  intro t ht
  rw [hl] at ht
  cases ht with
  | head => exact h0
  | tail _ ht =>
    cases ht with
    | head => exact h1
    | tail _ ht => cases ht

/-! ## Before the route: `r0` -/

theorem r0_inv : Inv r0 := by inv_dec rank

theorem r0_kept : Kept r0 := kept_empty rfl

/-- `c`'s reviewer's report is owed (M3). -/
theorem r0_report (reaches : Notice → Prop) : NextMove reaches r0 (r0.tasks.getD 1 default) :=
  .report (by decide +kernel) (by decide +kernel)

/-- Every open task of `r0` has a next move: `c` its report (M3); `a` passed and waits for its attester `c`, which has
not covered it (M6). -/
theorem r0_progressing (reaches : Notice → Prop) : Progressing reaches r0 := by
  intro _ t ⟨ht, _⟩
  have hc := r0_report reaches
  refine two_tasks (P := NextMove reaches r0) (by decide +kernel) ?_ hc t ht
  exact .waitsOn (u := r0.tasks.getD 1 default) (by decide +kernel)
    (WaitsFor.attester (x := (r0.tasks.getD 0 default).id) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel)) hc

/-! ## Fact 1: the reviewer's report -/

theorem acts1_ok : FactActs step 210 [] [] r0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, trivial⟩ <;> decide +kernel

/-- Fact 1 as the copy takes it: the report owes `a`'s start (its return to its implementation step), opens its
obligation and ends `c`'s step failed; `c`'s evidence holds a fail of `a` at `a1`, read at `c1`; `a` runs again at its
implementation step, its start owed, and `c` waits for attestation. -/
theorem fact1_route :
    (step r0 reported).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
      r1.evidence = [{ task := "a", attester := "c", position := 1, entry := 1, attempt := 1, sourceHead := "a1",
                       readHead := "c1", verdict := VerdictFail, report := "rec-rev" }] ∧
      (r1.tasks.getD 0 default).state = TaskRunning ∧ (r1.tasks.getD 0 default).«at» = 1 ∧
      (r1.tasks.getD 0 default).passedHead = "a1" ∧ StartOwed r1 (r1.tasks.getD 0 default) ∧
      (r1.tasks.getD 1 default).wait = WaitAttestation := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r1_inv : Inv r1 := by inv_dec rank

/-- `r1`'s one attestation is a fail, so it keeps `Kept` (no pass without a read head). -/
theorem r1_kept : Kept r1 := by decide +kernel

/-- Every open task of `r1` has a next move: `a` its owed start (M1); `c` waits on its need `a` (M6). -/
theorem r1_progressing (reaches : Notice → Prop) : Progressing reaches r1 := by
  intro _ t ⟨ht, _⟩
  have ha : NextMove reaches r1 (r1.tasks.getD 0 default) := .owed (by decide +kernel) (by decide +kernel)
  refine two_tasks (P := NextMove reaches r1) (by decide +kernel) ha ?_ t ht
  exact .waitsOn (u := r1.tasks.getD 0 default) (by decide +kernel)
    (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha

/-! ## Fact 2: `a` passes again at `a1` -/

theorem acts2_ok : FactActs step 300 [] [] r1 [] (acts2 r1) := by
  let loaded := loadReportHead r1 implReport.task implReport.commit
  refine ⟨trivial, [], [], loadReportHead_write _ _ _ (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun loaded aRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, trivial⟩ <;> decide +kernel

/-- **Fact 2's close leaves `c` at its gate.** `a` passed at `a1`; `c`'s evidence still fails `a` at `a1`, its current
passed head; #10082's settle does not rejoin `c` (its row neither failed nor requested changes, its join current) and
moves it on through its approved review to its merge's gate, which waits for `a`. -/
theorem fact2_waits :
    (r2.tasks.getD 0 default).state = TaskPassed ∧ (r2.tasks.getD 0 default).passedHead = "a1" ∧
      (r2.tasks.getD 1 default).state = TaskRunning ∧ (r2.tasks.getD 1 default).wait = WaitAttestation ∧
      r2.evidence = r1.evidence := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The route reaches the stall `StaleOwnEvidence`.** From `r1`, which keeps `Inv` and `Kept` and where every open
task has a next move (`r1_progressing`; it is reached from `r0`, likewise, by fact 1), fact 2 meets the fact's
contract, and its result keeps `Inv` and `Kept`, is in `StaleOwnEvidence`, and leaves `a` with no next move: `a` waits
for its attester `c`, and `c`, at its gate, for `a`. -/
theorem route_stalls :
    Stalls r1 (acts2 r1) 300 [] [] (r2.tasks.getD 0 default) ∧ Inv r2 ∧ Kept r2 ∧ StaleOwnEvidence r2 := by
  refine ⟨⟨r1_inv, r1_kept, acts2_ok, by decide +kernel, by decide +kernel, by decide +kernel,
    fun _ h => no_move_all (by decide +kernel) _ h (by decide +kernel)⟩, by inv_dec rank, by decide +kernel,
    by decide +kernel⟩

/-- info: 'Workflow.Progress.Close.Route.r0_progressing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r0_progressing
/-- info: 'Workflow.Progress.Close.Route.r1_progressing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r1_progressing
/-- info: 'Workflow.Progress.Close.Route.acts1_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts1_ok
/-- info: 'Workflow.Progress.Close.Route.fact2_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact2_waits
/-- info: 'Workflow.Progress.Close.Route.route_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_stalls

end Workflow.Progress.Close.Route
