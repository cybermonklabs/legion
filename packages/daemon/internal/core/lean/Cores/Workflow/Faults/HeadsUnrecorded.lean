import Cores.Workflow.Proofs

/-!
# HeadsUnrecorded: a step passes at no head, and the copy records "" as the task's passed head

Go's completion route holds the implementer, the merger and a role of the deployment to a commit
(`api/handoff.go:351-353`) and a step that attests an input to one (`api/attestation.go:63-66`); nothing holds the
planner, or a tester or reviewer at a step that attests nothing, to one. A task that implements nothing records its
passed head at its last step (`core/workflow/attest.go:710-723`, `passAttested`): the row's commit, else the approved
head at a review, else the task's own pull request's head, and Legion opens that pull request only where the task's
branch holds a commit its base lacks (`daemon/outbox_task_branch.go:219-223`). So the planner's completion of such a
task's last step, naming no commit and with no own pull request, passes the task at the head "".

The copy refused that completion under rule 16b (`HANDOFF_HEAD_REQUIRED`), and this module planted the copy's `report`
before the rule (e35f4e35) and refuted it with the rule as a property of a report function (`HeadRule`). The owner
withdrew rule 16b on 2026-12-20 (LEGION 18:28Z): no Go refuses a pass at no commit, so the copy takes the headless pass
exactly as Go does, and the copy is that plant. `HeadRule`, the copy's proof of it (`rule`) and the plant's refutation
(`refutes`) went with the rule. The module now witnesses the pass the copy takes:

- `taken`: on `before ""` (task `p` implements nothing, needs the done `u`, and runs its one step, the planner's, with
  no pull request of its own), the copy takes the planner's completion naming no commit: no refusal, the key spent,
  and `p` passed at the head "".
- `controls`: the copy takes the same completion naming `p2`, or with `p`'s own pull request open at `p1`, and records
  that head as `p`'s passed head.
-/

namespace Workflow.Faults.HeadsUnrecorded

open Workflow

def cPlanner : String := "LEG-8/planner"

/-- `u` implements and is done at `u1`. -/
def doneInput : Task :=
  { (default : Task) with
    id := "u",
    line := [{ (default : LineStep) with
               phase := Implementing, role := Implementer, claim := "LEG-8/impl", implements := true }],
    «at» := 1, state := TaskDone, passedHead := "u1", joinedHead := "u1",
    joinedInputs := [{ key := "head:u", head := "u1" }] }

/-- `p` implements nothing: it needs `u`, joined at `u1`, and its one step is the planner's. `pull` is the state of
its own pull request, "" for none, at `p1`. -/
def planTask (pull : String) : Task :=
  { (default : Task) with
    id := "p", line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := cPlanner }],
    «at» := 1, state := TaskRunning, needs := ["u"], joinedHead := "u1",
    joinedInputs := [{ key := "u", head := "u1" }], joinAttempt := 1, pullState := pull,
    pullHead := if pull == "" then "" else "p1" }

/-- The plan attests; the planner's run of `p`'s step is entry 1. -/
def before (pull : String) : State :=
  { (default : State) with
    issue := "LEG-8", tree := "LEG-8", generation := 2, owner := "LEG-8/architect", attests := true,
    tasks := [doneInput, planTask pull],
    runs := [{ (default : Run) with
               task := "p", place := 1, role := Planner, claim := cPlanner, entry := 1, given := true }] }

/-- The planner completes `p`'s step with its plan report, naming `commit`. -/
def planReport (commit : String) : Report :=
  { (default : Report) with
    key := "p-plan:" ++ commit, claim := cPlanner, role := Planner, task := "p", generation := 2, serving := 2,
    entry := 1, commit, summary := "planned", body := "{\"plan\":\"done\"}", write := WriteWritten,
    record := "rec-p", version := 1, session := "s-planner" }

/-- **The copy takes the headless pass**: on `before ""` the planner's completion naming no commit is taken with no
refusal, its key spent, and `p` passes at the head "". -/
theorem taken :
    (step (before "") (NewReport 200 (planReport ""))).2.any (fun f => f.kind == EffectRefuse) = false ∧
      (appliedOf (step (before "") (NewReport 200 (planReport ""))).1.applied "p-plan:").2 = true ∧
      ((step (before "") (NewReport 200 (planReport ""))).1.tasks.getD 1 default).state = TaskPassed ∧
      ((step (before "") (NewReport 200 (planReport ""))).1.tasks.getD 1 default).passedHead = "" := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- The controls: the copy takes the same completion naming `p2`, or with `p`'s own pull request open at `p1`, and
records that head as `p`'s passed head. -/
theorem controls :
    ((step (before "") (NewReport 200 (planReport "p2"))).1.tasks.getD 1 default).state = TaskPassed ∧
    ((step (before "") (NewReport 200 (planReport "p2"))).1.tasks.getD 1 default).passedHead = "p2" ∧
    ((step (before PullRequestOpen) (NewReport 200 (planReport ""))).1.tasks.getD 1 default).state = TaskPassed ∧
    ((step (before PullRequestOpen) (NewReport 200 (planReport ""))).1.tasks.getD 1 default).passedHead = "p1" := by
  decide +kernel

/-- info: 'Workflow.Faults.HeadsUnrecorded.taken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taken
/-- info: 'Workflow.Faults.HeadsUnrecorded.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls

end Workflow.Faults.HeadsUnrecorded
