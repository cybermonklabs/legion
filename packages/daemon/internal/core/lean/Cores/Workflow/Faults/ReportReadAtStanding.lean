import Cores.Workflow.CaseRules

/-!
# ReportReadAtStanding: every report read at the place its task stands at

`atStanding` reads every report at `rolePlace`, the step the task stands at where the report's role works it, whatever
step its own run is of. Entry numbers count per issue and role, so the entry a tester's claim serves can be its run of another
testing step of the same task. On `twoTesterSteps` (Go's fixture of that name, `core/workflow/step_report_place_test.go`)
the tester's pass of entry 1 is of its run of step 3, and the task stands at step 4: doc.go's place is 3 and
`atStanding`'s is 4, so `reportPlace_rule` stated over `atStanding` is false (`refutes`). Read at 4, the pass of entry 1
passes rule 8 (one entry behind step 4's run, at the head the pull request stands at), and only rule 9a's own-run check,
which finds its run of entry 1 at step 3, refuses it; on `hidden`, where that run is gone, a reading at 4 takes it
(`refutes_without_route`).

`refutes_without_route`: `withoutRoute` reads every report at the place of its run at its entry, else at `rolePlace`, and
never at the step the route resolved for it (`Report.place`). On `hidden`, `twoTesterSteps` with no run of entry 1 (step
3 entered again, and the state keeps each place's run of its highest entry alone), the pass of entry 1 the route resolved
to step 3 finds no run at its entry: `withoutRoute` reads it at 4 and doc.go's place is 3.

`controls`: the pass of entry 2, of the run of step 4, is read at 4 by both; the copy's step refuses the pass of entry 1
`HANDOFF_NOT_CURRENT_STEP` (rule 9a: its phase is the task's, its place is not the task's), its key unspent and the state
as it was but for the effect allocator, and takes the pass of entry 2, moving the task to step 5. On `hidden` the copy
reads the routed pass of entry 1 at step 3 and refuses it the same way.
-/

namespace Workflow.Faults.ReportReadAtStanding

open Workflow Workflow.CaseRules

/-- Every report read at `rolePlace`, whatever step its own run is of. -/
def atStanding (_ : State) (t : Task) (r : Report) : Int64 := rolePlace t r.role

/-- Every report read at the place of its run at its entry, never at the step the route resolved for it. -/
def withoutRoute (s : State) (t : Task) (r : Report) : Int64 := entryPlaceOf s t r

/-- Task `a`'s line: the tester works two testing steps, 3 and 4. -/
def line : List LineStep := [
  { (default : LineStep) with phase := Planning, role := Planner, claim := "LEG-7/planner" },
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/implementer", implements := true },
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester" },
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester" },
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-7/reviewer" }]

def runOf (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry, given := true }

/-- Task `a` at step 4: the tester's pass of step 3, its run of entry 1, was taken at 150, and its run of step 4 is of
entry 2. The pull request stands at `h2`. -/
def twoTesterSteps : State :=
  { (default : State) with
    issue := "LEG-7", generation := 3,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with id := "a", line, «at» := 4, state := TaskRunning }],
    runs := [runOf 1 Planner "LEG-7/planner" 1, runOf 2 Implementer "LEG-7/implementer" 1, runOf 3 Tester "LEG-7/tester" 1,
      runOf 4 Tester "LEG-7/tester" 2],
    rows := [{ (default : Row) with
      task := "a", place := 3, role := Tester, claim := "LEG-7/tester", commit := "h2", verdict := VerdictPass,
      completed := 150 }] }

def pass (key : String) (entry : Int64) : Report :=
  { (default : Report) with
    key, claim := "LEG-7/tester", role := Tester, task := "a", generation := 3, serving := 3, entry, commit := "h2",
    verdict := VerdictPass, summary := "tests pass", body := "{\"head\":\"h2\",\"verdict\":\"pass\"}", record := "rec-test",
    version := 1, session := "s-tester" }

def stepThree : Report := pass "tester-step-3-again" 1

def stepFour : Report := pass "tester-step-4" 2

def task : Task := twoTesterSteps.tasks.getD 0 default

/-- `twoTesterSteps` with no run of entry 1: step 3 was entered again, and the state keeps each place's run of its highest
entry alone, so it holds no run of the entry the tester's claim serves. -/
def hidden : State :=
  { twoTesterSteps with runs := twoTesterSteps.runs.filter fun run => !(run.place == 3 && run.entry == 1) }

/-- The pass of entry 1, which the route resolved to step 3. -/
def stepThreeRouted : Report := { (pass "tester-step-3-routed" 1) with place := 3 }

theorem controls :
    reportPlaceOf twoTesterSteps task stepThree = 3 ∧ atStanding twoTesterSteps task stepThree = 4 ∧
    reportPlaceOf twoTesterSteps task stepFour = 4 ∧ atStanding twoTesterSteps task stepFour = 4 ∧
    (step twoTesterSteps (NewReport 300 stepThree)).2.map (fun e => (e.kind, e.refuse.code, e.refuse.words)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP", notCurrentStepWords Tester "a" "LEG-7" 4 Testing)] ∧
    (step twoTesterSteps (NewReport 300 stepThree)).1 =
      { twoTesterSteps with lastEffect := twoTesterSteps.lastEffect + 1 } ∧
    ((step twoTesterSteps (NewReport 300 stepFour)).1.tasks.getD 0 default).«at» = 5 ∧
    reportPlaceOf hidden task stepThreeRouted = 3 ∧ withoutRoute hidden task stepThreeRouted = 4 ∧
    (step hidden (NewReport 300 stepThreeRouted)).2.map (fun e => (e.kind, e.refuse.code, e.refuse.words)) =
      [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP", notCurrentStepWords Tester "a" "LEG-7" 4 Testing)] ∧
    (step hidden (NewReport 300 stepThreeRouted)).1 = { hidden with lastEffect := hidden.lastEffect + 1 } := by
  decide +kernel

theorem refutes : ¬ ∀ (s : State) (t : Task) (r : Report), atStanding s t r = reportPlaceOf s t r := by
  intro h
  have h1 := h twoTesterSteps task stepThree
  revert h1
  decide +kernel

theorem refutes_without_route : ¬ ∀ (s : State) (t : Task) (r : Report), withoutRoute s t r = reportPlaceOf s t r := by
  intro h
  have h1 := h hidden task stepThreeRouted
  revert h1
  decide +kernel

/-- info: 'Workflow.Faults.ReportReadAtStanding.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.ReportReadAtStanding.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReportReadAtStanding.refutes_without_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_without_route

end Workflow.Faults.ReportReadAtStanding
