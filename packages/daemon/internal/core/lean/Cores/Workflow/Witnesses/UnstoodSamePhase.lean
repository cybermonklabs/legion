import Cores.Workflow.ProgressStalls

/-!
# A report of another step of the same phase leaves an implementing task waiting unstood (INFRA-6532, t-g1-rhb)

`Progress.Close.WorkNotStanding` (a task that implements waits for its attestation at a step that is no review, whose
row is not completed and holds no reviewer's own approval) is reachable on #10082's core from a state that keeps `Inv`
and `Kept`, through one report that meets the fact's contract (`EventOK`). So no invariant every core event keeps
excludes it, and the branch of `Close.closeProgress_step` that splits on it is a stall.

The core takes a report as current where the phase of the run it names is the phase its task stands at
(`report`, `Step.lean:784-785`: `current := reported == stands`; `reportedPhase`, `Stepping.lean:268-279`), and the row it
completes is the one of the reporter's role (`rolePlace t r.role`, `Step.lean:748-749, 822, 828`). Where the task stands
at another step of the same phase whose role differs, the report completes the earlier step's row and moves the task
from the step it stands at (`moveOn`, `Step.lean:871-872`); at the task's last step its merge's gate holds it
(`passAttested`, `Attest.lean:943-948`), waiting at a step whose own row no report completed. Go's `report` makes the
same reading (`core/workflow/step.go:139-140`).

* `s0`: `z` implements and merges; its line is its implementer, a test by its tester, a test by its `qa`, and its merge.
  Its implementer and its tester reported; `z` stands at its `qa` test, place 3, the `qa`'s run open and its report owed
  (M3). No task waits for its attestation.
* Fact 1: `z`'s tester reports again on its run of place 2 (entry 1, verdict pass). The report is current (its run's
  phase is the phase `z` stands at), completes the tester's row, and moves `z` from its `qa` test: the gate is shut (the
  read of `z`'s head at `h2` does not stand), so `z` waits for its attestation at place 3, whose row is not written. The
  result `f1` keeps `Inv` and `Kept`, `z`'s read is due (M4), and `f1` is in `WorkNotStanding`.
* Fact 2: the read's answer (`EngineWrite.readAnswer`). The settle leaves `z` waiting (`settlePass`, `Step.lean:567-568`)
  and `z` has no next move; the result keeps `Inv` and `Kept` and is in `WorkNotStanding`.

`qa_reports_control`: the same move made by the `qa`'s own report completes the row of the step `z` waits at, and the
result is outside `WorkNotStanding`.

`noRunRole_reaches`: the same reading with a role that has no step on the task's line and a claim that has no run:
`reportedPhase` answers the phase the task stands at, so a tester's pass moves `y` from its implementation, its last
step, and `y` waits for its attestation there, its implementer's row not written.
-/

namespace Workflow.Witnesses.UnstoodSamePhase

open Workflow Workflow.Progress

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def testA : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

def testB : LineStep := { (default : LineStep) with phase := Testing, role := "qa", claim := "q" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `z` implements and merges, passed its implementation at `h1`, the read of its own head standing at `h1`; it stands at
its `qa` test, place 3; its own pull request is open at `h2`. -/
def z0 : Task :=
  { (default : Task) with
    id := "z", line := [implStep, testA, testB, mergeStep], «at» := 3, state := TaskRunning,
    passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:z", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readComparedKnown := true }

def runOf (place : Int64) (role claim : String) (phase : Phase) : Run :=
  { (default : Run) with task := "z", place, role, claim, entry := 1, given := true, phase }

/-- Generation 3 of an attesting plan: `z`'s implementer and tester ran entry 1 and reported; its `qa` runs entry 1 of
place 3, its run open and its row not written. -/
def s0 : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, generation := 3, tasks := [z0],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", task := "z" },
    runs := [runOf 1 Implementer "i" Implementing, runOf 2 Tester "t" Testing, runOf 3 "qa" "q" Testing],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "z", place := 3, role := "qa", claim := "q", entry := 1 }],
    rows := [{ (default : Row) with task := "z", place := 1, role := Implementer, claim := "i", commit := "h1",
                                    completed := 100 },
             { (default : Row) with task := "z", place := 2, role := Tester, claim := "t", commit := "h2",
                                    verdict := VerdictPass, completed := 200 }] }

/-- The tester's report again on its run of place 2, entry 1: a pass at `h2`. -/
def testerAgain : Report :=
  { (default : Report) with
    key := "z-test-again", claim := "t", role := Tester, task := "z", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict := VerdictPass, body := "tested" }

/-- The `qa`'s own report on its run of place 3, entry 1: a pass at `h2`, with no report body, since a test's report
is the tester's (`handoffOf`, `Stepping.lean:139-142`). -/
def qaReport : Report := { testerAgain with key := "z-qa", claim := "q", role := "qa", body := "" }

def fact1 : List Act := [.event (NewReport 250 testerAgain)]

def f1 : State := factOf step s0 fact1 300 [] []

/-- The read's answer: `z`'s own head at `h2`. -/
def answer : List Input := [{ key := "head:z", head := "h2" }]

def answered : State := withTask f1 0 (answeredTask f1 (f1.tasks.getD 0 default) answer "d")

def fact2 : List Act := [.write answered]

def f2 : State := factOf step f1 fact2 400 [] []

/-- A state of one task: each task of it is that one. -/
theorem one {s : State} {P : Task → Prop} (hl : s.tasks = [s.tasks.getD 0 default]) (h0 : P (s.tasks.getD 0 default)) :
    ∀ t ∈ s.tasks, P t := by
  intro t ht
  rw [hl] at ht
  cases ht with
  | head => exact h0
  | tail _ ht => cases ht

/-- **The report reaches the configuration.** From `s0`, where no task waits for its attestation, the tester's report
again meets the event's contract and leaves `z` waiting for its attestation at its `qa` test, whose row is not
written: the state is in `WorkNotStanding`. -/
theorem report_reaches :
    (∀ t ∈ s0.tasks, t.wait ≠ WaitAttestation) ∧ EventOK s0 (NewReport 250 testerAgain) ∧
      IdsPositive (step s0 (NewReport 250 testerAgain)).2 ∧
      ((step s0 (NewReport 250 testerAgain)).1.tasks.getD 0 default).«at» = 3 ∧
      ((step s0 (NewReport 250 testerAgain)).1.tasks.getD 0 default).wait = WaitAttestation ∧
      (rowAt (step s0 (NewReport 250 testerAgain)).1.rows "z" 3 "qa").completed = 0 ∧
      (rowAt (step s0 (NewReport 250 testerAgain)).1.rows "z" 2 Tester).completed = 250 ∧
      Close.WorkNotStanding (step s0 (NewReport 250 testerAgain)).1 := by
  decide +kernel

/-- **The control.** The `qa`'s own report makes the same move: `z` waits for its attestation at place 3, whose row the
report completed, outside `WorkNotStanding`. -/
theorem qa_reports_control :
    ((step s0 (NewReport 250 qaReport)).1.tasks.getD 0 default).wait = WaitAttestation ∧
      ((step s0 (NewReport 250 qaReport)).1.tasks.getD 0 default).«at» = 3 ∧
      (rowAt (step s0 (NewReport 250 qaReport)).1.rows "z" 3 "qa").completed = 250 ∧
      ¬ Close.WorkNotStanding (step s0 (NewReport 250 qaReport)).1 := by
  decide +kernel

/-- `y` implements and merges; its line is its implementer and its merge, so its implementation is its last step. It
stands at its implementation, its implementer's run open and its row not written; the read of its own head stands at
`h1`, its own pull request open at `h2`. -/
def y0 : Task :=
  { (default : Task) with
    id := "y", line := [implStep, mergeStep], «at» := 1, state := TaskRunning,
    joinedHead := "h1", joinedInputs := [{ key := "head:y", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readComparedKnown := true }

def sImpl : State :=
  { s0 with
    tasks := [y0], rows := [],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", task := "y" },
    runs := [{ runOf 1 Implementer "i" Implementing with task := "y" }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "y", place := 1, role := Implementer, claim := "i", entry := 1 }] }

/-- A tester's pass on `y`, its claim `x` running no run of the issue. -/
def testerNoRun : Report :=
  { (default : Report) with
    key := "y-x", claim := "x", role := Tester, task := "y", generation := 3, serving := 3, commit := "h2",
    verdict := VerdictPass }

/-- **A role with no step and a claim with no run.** From `sImpl`, which keeps `Inv` and where no task waits for its
attestation, the tester's pass meets the event's contract and leaves `y` waiting for its attestation at its
implementation, whose row is not written: the state is in `WorkNotStanding`. -/
theorem noRunRole_reaches :
    Inv sImpl ∧ (∀ t ∈ sImpl.tasks, t.wait ≠ WaitAttestation) ∧ EventOK sImpl (NewReport 250 testerNoRun) ∧
      IdsPositive (step sImpl (NewReport 250 testerNoRun)).2 ∧
      ((step sImpl (NewReport 250 testerNoRun)).1.tasks.getD 0 default).«at» = 1 ∧
      ((step sImpl (NewReport 250 testerNoRun)).1.tasks.getD 0 default).wait = WaitAttestation ∧
      Close.WorkNotStanding (step sImpl (NewReport 250 testerNoRun)).1 :=
  ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

theorem s0_progressing (reaches : Notice → Prop) : Progressing reaches s0 := by
  intro _ t ⟨ht, _⟩
  exact one (P := NextMove reaches s0) (by decide +kernel) (.report (by decide +kernel) (by decide +kernel)) t ht

theorem fact1_ok : FactActs step 300 [] [] s0 [] fact1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem f1_progressing (reaches : Notice → Prop) : Progressing reaches f1 := by
  intro _ t ⟨ht, _⟩
  exact one (P := NextMove reaches f1) (by decide +kernel) (.read (by decide +kernel) (by decide +kernel)) t ht

theorem answered_write : EngineWrite f1 answered [] [] :=
  .readAnswer f1 0 answer "d" (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem fact2_ok : FactActs step 400 [] [] f1 [] fact2 := by
  refine ⟨trivial, [], [], answered_write, by contract_dec (fun _ => 0), by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨rfl, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **Stall: a report of another step of the same phase.** From `s0`, which keeps `Inv` and `Kept`, where every open
task has a next move and no task waits for its attestation, fact 1 (the tester's report again) meets the fact's contract
and leaves `f1`, which keeps `Inv` and `Kept`, where every open task has a next move, and which is in `WorkNotStanding`;
from it fact 2 (the read's answer) meets the fact's contract and leaves `z` with no next move, the result keeping `Inv`
and `Kept` and in `WorkNotStanding`. -/
theorem samePhase_stalls :
    Inv s0 ∧ Progress.Kept s0 ∧ (∀ reaches, Progressing reaches s0) ∧ FactActs step 300 [] [] s0 [] fact1 ∧
      Inv f1 ∧ Progress.Kept f1 ∧ (∀ reaches, Progressing reaches f1) ∧ Close.WorkNotStanding f1 ∧
      Stalls.Stalls f1 fact2 400 [] [] (f2.tasks.getD 0 default) ∧ Inv f2 ∧ Progress.Kept f2 ∧
      Close.WorkNotStanding f2 := by
  refine ⟨by inv_dec (fun _ => 0), by decide +kernel, s0_progressing, fact1_ok, by inv_dec (fun _ => 0),
    by decide +kernel, f1_progressing, by decide +kernel,
    ⟨by inv_dec (fun _ => 0), by decide +kernel, fact2_ok, by decide +kernel, by decide +kernel, by decide +kernel,
      fun _ h => Stalls.no_move_all (by decide +kernel) _ h (by decide +kernel)⟩,
    by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel⟩

/-- info: 'Workflow.Witnesses.UnstoodSamePhase.report_reaches' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_reaches
/--
info: 'Workflow.Witnesses.UnstoodSamePhase.qa_reports_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms qa_reports_control
/--
info: 'Workflow.Witnesses.UnstoodSamePhase.samePhase_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms samePhase_stalls
/--
info: 'Workflow.Witnesses.UnstoodSamePhase.noRunRole_reaches' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms noRunRole_reaches

end Workflow.Witnesses.UnstoodSamePhase
