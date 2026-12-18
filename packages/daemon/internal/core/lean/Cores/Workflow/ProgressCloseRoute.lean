import Cores.Workflow.ProgressCloseCx
import Cores.Workflow.ProgressFact

/-!
# The copy's route to `FailedAtHead`: a linked rejection of an input not on main, then the input's pass at the same head

INFRA-6532, the close's finding `Close.FailedAtHead` (`ProgressClose.lean`): an open attesting task whose own evidence
for an input it attests is a verdict other than a pass at that input's current passed head. This module shows that
today's copy (`step`, rows 7 and 8 fixed) reaches it by facts the engine can apply, from a state that keeps the
invariant and where every open task has a next move.

The fixture `r0` is row8-check.md's case (b1) with the input not on main: task `a` implements, passed at `a1`, its own
pull request open at `a1` (so `onMainByOwnPullRequest a = false`); task `c` implements nothing, needs `a`, reviews
(attesting) then merges, its own row approved at `c1` (its own pull request #12's head), while the linked pull request
#13 requests changes; `c`'s reviewer's report is owed.

* Fact 1 (`acts1`, the reviewer's report): the round is rejected by #13 (`reviewRound`); `rejectedAttestation`
  (`Review.lean:425-455`) takes its second branch (one input, decided, `c`'s joined head is the decision's head and
  reads `a` at `a1`; `a` not on main, so `onMainFailure` is false) and writes a fail of `a` at `a1` by `c`, and returns;
  `returnWork` (`Step.lean:385-404`) through `returnAttested` (`Step.lean:357-374`) makes `c` wait for attestation and
  `returnInputs` returns `a` (revocable) to its implementation step, its start owed. The state it leaves, `r1`, keeps
  `Inv`, and every open task has a next move: `a` its owed start (M1), `c` waits on its need `a` (M6).
* Fact 2 (`acts2`): the engine's start of `a`'s implementer run (`EngineWrite.startRun`), the start's delivery, then
  `a`'s implementer's completion at the same commit `a1`. `report` moves `a` on (`letsImplementationMove` of the issue's
  open pull request, `Step.lean:670-671`) and `passAttested` passes it at `a1`. `c`'s evidence still holds the fail of
  `a` at `a1`: the settle (`settleAttestations`, `Step.lean:451-488`) does not rejoin `c` (its row is not rejected, its
  join is current) and moves it on (`Step.lean:486`, its review approved at its pull head), where `passAttested`'s gate
  (`mergeAttested`) waits for `a`, so `c` waits for attestation again. `a`'s finish waits for `c`'s coverage, which
  needs a pass of `a` only `c`'s review run again could write; `c`'s gate and need wait for `a`. The state it leaves,
  `r2`, keeps `Inv` and is `FailedAtHead`, not `OwnAttestationStale`, and neither task has a next move.
* Facts 3 and 4: GitHub merges `a`'s own pull request to main (`EngineWrite.gitHub`), so `a` stands on main
  (finished); the close asks the read of `c`'s head (M4); its answer (`EngineWrite.readAnswer`) leaves `c` waiting with
  the fail of the finished `a` at its current head, no next move, `FailedAtHead` again (`r4`).
-/

namespace Workflow.Progress.Close.Route

open Workflow Workflow.Progress
open Workflow.Progress.Close.Cx (no_move_all not_progressing_of closeOK_nil)

/-! ## The fixture -/

def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, type := TypeImplementation }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: implements, passed at `a1`, its own pull request open at `a1`: not on main. -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1" }

/-- `c`: implements nothing, needs `a`, reviews (attesting) then merges; its join took `a1` into `c1`, its own pull
request #12 open at `c1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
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
    commit := "c1", summary := "review", body := "{\"review\":1}", write := WriteWritten, record := "rec-rev",
    version := 1, session := "s-rev" }

def reported : Event := NewReport 200 reviewerReport

/-- Fact 1: the reviewer's report; then its close. -/
def acts1 : List Act := [.event reported]

def r1 : State := factOf step r0 acts1 210 []

/-- `a`'s implementer's run at place 1, entry 2 (the entry `returnInput`'s `enter` raised), in the generation. -/
def aRun : OpenRun :=
  { generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2, retroOpen := false }

/-- The engine's start of `a`'s run (`EngineWrite.startRun`). -/
def started (s : State) : State := { s with openRuns := s.openRuns ++ [aRun] }

/-- `a`'s implementer's completion of entry 2 at the same commit `a1`. -/
def implReport : Report :=
  { (default : Report) with
    key := "impl-2", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "a1", summary := "again", body := "{\"impl\":2}", write := WriteWritten, record := "rec-impl",
    version := 1, session := "s-impl" }

/-- Fact 2: the start of `a`'s run, its delivery (effect 1, the `owe_task` of fact 1), `a`'s implementer's report at
`a1`; then its close. -/
def acts2 (s : State) : List Act :=
  [.write (started s), .event (NewDelivered 250 1), .event (NewReport 260 implReport)]

def r2 : State := factOf step r1 (acts2 r1) 300 []

/-- GitHub's write that merges `a`'s own pull request to main (`EngineWrite.gitHub`; the issue's pull request, the
linked ones and the rows unchanged). -/
def mergedA (s : State) : State :=
  { s with tasks := s.tasks.set 0 { (s.tasks.getD 0 default) with pullState := PullRequestMerged } }

/-- Fact 3: `a`'s own pull request merges to main; then its close. -/
def acts3 (s : State) : List Act := [.write (mergedA s)]

def r3 : State := factOf step r2 (acts3 r2) 400 []

/-- What the read of `c`'s head that fact 3's close asks answers: `a` at `a1` and `c`'s own head `c1`. -/
def answer : List Input := [{ key := "a", head := "a1" }, { key := "head:c", head := "c1" }]

/-- The engine's write of the read's answer into `c` (`EngineWrite.readAnswer`). -/
def readOf (s : State) : State := withTask s 1 { (s.tasks.getD 1 default) with joinedInputs := answer }

/-- Fact 4: the read's answer; then its close. -/
def acts4 (s : State) : List Act := [.write (readOf s)]

def r4 : State := factOf step r3 (acts4 r3) 500 []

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

/-- A fact's close leaves an issue that wants agents with an open task that has no next move: `FactKeepsProgress`
fails for the step. -/
theorem refute_of {s : State} {acts : List Act} {at_ : Core.Time} (hI : Inv s) (hA : FactActs step at_ [] s [] acts)
    (hP : ¬ Progressing (fun _ => True) (factOf step s acts at_ [])) : ¬ FactKeepsProgress step :=
  fun h => hP (h (fun _ => True) s acts at_ [] hI hA (fun _ _ _ => trivial)).2

/-! ## Before the route: `r0` -/

theorem r0_inv : Inv r0 := by inv_dec rank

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

theorem acts1_ok : FactActs step 210 [] r0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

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

/-- Every open task of `r1` has a next move: `a` its owed start (M1); `c` waits on its need `a` (M6). -/
theorem r1_progressing (reaches : Notice → Prop) : Progressing reaches r1 := by
  intro _ t ⟨ht, _⟩
  have ha : NextMove reaches r1 (r1.tasks.getD 0 default) := .owed (by decide +kernel) (by decide +kernel)
  refine two_tasks (P := NextMove reaches r1) (by decide +kernel) ha ?_ t ht
  exact .waitsOn (u := r1.tasks.getD 0 default) (by decide +kernel)
    (WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)) ha

/-! ## Fact 2: `a` passes again at `a1` -/

theorem acts2_ok : FactActs step 300 [] r1 [] (acts2 r1) := by
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun r1 aRun (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 2 as the copy takes it: `a` passed at `a1`; `c` waits for attestation, its evidence still the fail of `a` at
`a1`; its row approved at its pull head `c1` and its join current; no start is owed and no run is open. -/
theorem fact2_route :
    (r2.tasks.getD 0 default).state = TaskPassed ∧ (r2.tasks.getD 0 default).passedHead = "a1" ∧
      (r2.tasks.getD 1 default).state = TaskRunning ∧ (r2.tasks.getD 1 default).wait = WaitAttestation ∧
      r2.evidence = r1.evidence ∧ joinedCurrent r2.tasks (r2.tasks.getD 1 default) = true ∧
      r2.owed = [] ∧ r2.openRuns = [] := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- No task of `r2` waits for nothing, for its agent or a join, or has its read due: `a`'s own head's read stands, and
`c`'s need `a` is not done. -/
theorem r2_none : ∀ x ∈ r2.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
    ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue r2 x) := by
  decide +kernel

/-- `a` and `c` wait for each other: `a`'s attestation reads its attester `c`, which does not cover it, and `c`'s need
and gate wait for `a`, which is not done. -/
theorem r2_cycle :
    WaitsFor r2 (r2.tasks.getD 0 default) (r2.tasks.getD 1 default) ∧
      WaitsFor r2 (r2.tasks.getD 1 default) (r2.tasks.getD 0 default) :=
  ⟨WaitsFor.attester (x := (r2.tasks.getD 0 default).id) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      AttestReach.self (by decide +kernel) (by decide +kernel) (by decide +kernel),
    WaitsFor.need (by decide +kernel) (by decide +kernel) (by decide +kernel)⟩

/-- **The route reaches `FailedAtHead`.** The state fact 2 leaves keeps the invariant; `c`'s own evidence for `a` is a
fail at `a`'s current passed head `a1` (`FailedAtHead`), which is not stale (`OwnAttestationStale` is false); and `c`
(and `a`) has no next move, whatever notices reach. -/
theorem r2_stuck :
    Inv r2 ∧ FailedAtHead r2 ∧ ¬ OwnAttestationStale r2 ∧ ¬ Progressing (fun _ => True) r2 :=
  ⟨by inv_dec rank, by decide +kernel, by decide +kernel,
    not_progressing_of (t := r2.tasks.getD 1 default) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (fun hn => no_move_all r2_none _ hn (by decide +kernel))⟩

/-- **Progress over a fact fails for the copy's step on this route**: fact 2, from `r1` (which keeps the invariant
and where every open task has a next move), meets its contract and leaves `c` with no next move. -/
theorem route_refutes : ¬ FactKeepsProgress step :=
  refute_of r1_inv acts2_ok r2_stuck.2.2.2

/-- The same over the run of facts 1 and 2 from `r0`. -/
theorem route_run_refutes : ¬ RunKeepsProgress step := by
  intro h
  exact r2_stuck.2.2.2 (h (fun _ => True) r0 [(acts1, 210, []), (acts2 r1, 300, [])] r0_inv
    ⟨acts1_ok, acts2_ok, trivial⟩ 2 (by decide) (by decide) (fun _ _ _ => trivial))

/-- The close's exclusions (`Close.Excluded`) leave `r2` out: it is `FailedAtHead`. -/
theorem route_not_excluded : ¬ Excluded r2 := fun h => h.failedAtHead r2_stuck.2.1

/-! ## Facts 3 and 4: `a` merges to main, then the read of `c`'s head answers -/

/-- GitHub's write of the tasks' own pull requests alone. -/
theorem gitHub_tasks (s : State) (ts : List Task) (h : GitHubWrite s s.pullRequest s.rows ts) :
    EngineWrite s { s with tasks := ts } (mergeTakes s s.pullRequest) [] :=
  EngineWrite.gitHub s s.pullRequest s.linked s.rows ts h

theorem r2_inv : Inv r2 := r2_stuck.1

set_option maxRecDepth 100000 in
theorem acts3_ok : FactActs step 400 [] r2 [] (acts3 r2) := by
  refine ⟨trivial, _, [], gitHub_tasks r2 (mergedA r2).tasks (by unfold GitHubWrite; decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- Fact 3 as the copy takes it: `a` stands on main (finished); `c` waits for attestation with the fail of `a` at
`a1`, and its read is due (M4): the close asked it. -/
theorem fact3_route (reaches : Notice → Prop) :
    Finished (r3.tasks.getD 0 default) = true ∧ (r3.tasks.getD 1 default).wait = WaitAttestation ∧
      r3.evidence = r1.evidence ∧ NextMove reaches r3 (r3.tasks.getD 1 default) :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, .read (by decide +kernel) (by decide +kernel)⟩

theorem r3_inv : Inv r3 := by inv_dec rank

set_option maxRecDepth 100000 in
/-- Every open task of `r3` has a next move: `a` is finished, `c`'s read is due (M4). -/
theorem r3_progressing (reaches : Notice → Prop) : Progressing reaches r3 := by
  intro _ t ⟨ht, hf⟩
  have hl : r3.tasks = [r3.tasks.getD 0 default, r3.tasks.getD 1 default] := by decide +kernel
  rw [hl] at ht
  cases ht with
  | head => exact absurd hf (by decide +kernel)
  | tail _ ht =>
    cases ht with
    | head => exact (fact3_route reaches).2.2.2
    | tail _ ht => cases ht

theorem acts4_ok : FactActs step 500 [] r3 [] (acts4 r3) := by
  refine ⟨trivial, [], [], .readAnswer r3 1 answer (by decide +kernel) (by decide +kernel) (by decide +kernel),
    by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem r4_none : ∀ x ∈ r4.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
    ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue r4 x) := by
  decide +kernel

/-- **The route reaches `FailedAtHead` with the input finished.** After the read's answer `a` stands on main and `c`
waits for attestation, its own evidence for `a` a fail at `a`'s current passed head; `c` has no next move. -/
theorem r4_stuck :
    Inv r4 ∧ Finished (r4.tasks.getD 0 default) = true ∧ FailedAtHead r4 ∧ ¬ OwnAttestationStale r4 ∧
      ¬ Progressing (fun _ => True) r4 :=
  ⟨by inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel,
    not_progressing_of (t := r4.tasks.getD 1 default) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (fun hn => no_move_all r4_none _ hn (by decide +kernel))⟩

/-- Fact 4, from `r3` (which keeps the invariant and where every open task has a next move), meets its contract and
leaves `c` with no next move. -/
theorem route_finished_refutes : ¬ FactKeepsProgress step :=
  refute_of r3_inv acts4_ok r4_stuck.2.2.2.2

theorem route_finished_not_excluded : ¬ Excluded r4 := fun h => h.failedAtHead r4_stuck.2.2.1

/-- info: 'Workflow.Progress.Close.Route.r0_progressing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r0_progressing
/-- info: 'Workflow.Progress.Close.Route.r1_progressing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r1_progressing
/-- info: 'Workflow.Progress.Close.Route.r2_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r2_stuck
/-- info: 'Workflow.Progress.Close.Route.route_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_refutes
/-- info: 'Workflow.Progress.Close.Route.route_run_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_run_refutes
/-- info: 'Workflow.Progress.Close.Route.route_not_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_not_excluded
/-- info: 'Workflow.Progress.Close.Route.r4_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms r4_stuck
/--
info: 'Workflow.Progress.Close.Route.route_finished_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms route_finished_refutes
/--
info: 'Workflow.Progress.Close.Route.route_finished_not_excluded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms route_finished_not_excluded

end Workflow.Progress.Close.Route
