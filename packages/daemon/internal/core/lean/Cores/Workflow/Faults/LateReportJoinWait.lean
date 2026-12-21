import Cores.Workflow.JoinWaitingRules

/-!
# LateReportJoinWait: a late report takes a task out of its join wait with no joined head

X, stopped at place 1, removed and given again, waits for its first join; the run of its planner from before the stop
ended, and its worker completes it. The completion route reads the claim's latest run of the generation, so the report
reaches the core as a report of X's planner, of X's own run at X's place (rule 9a passes it), and current. Without rule
9b the core took it (`JoinWaitingRules`).

- `lateWait`: X stands at place 1, its planner's step, which attests nothing; it runs and waits for its join at attempt
  1 with no joined head. Task a, the input X needs, is done. The run of X's planner at entry 1 is in the record and not
  open.
- `reportPlant`, `stepPlant`: the plant, which bypasses rule 9b only for a report in its case that no later rule
  refuses: rule 17 takes such a report (`afterTaken`, the path `report_afterTaken` reads for a taken report); every other
  report, those rule 9b and a later rule both refuse among them, is the copy's.
- `route_plant`: under the plant the late report is taken with no refusal and its key spent, and X leaves its join wait
  for its implementer's step at place 2, with no wait and joined head "": its join never ended.
- `route`: under the copy the same report is refused 409 HANDOFF_JOIN_WAITING, the state as it was but for the
  allocator: the key unspent, X at place 1 still waiting for its join.
- `route_attests`: the same on a plan that attests. The planner's step attests nothing, so `attestationOf` returns
  before its ATTESTATION_WAITING and the plant takes the report; the copy refuses it.
- `control_open`: the same facts while the run is open and no wait stands (`openNoWait`): rule 9b does not hold, and
  the plant and the copy take the report alike: X moves to place 2, the key spent, no refusal.
- `control_stopped`: X stopped (the core reads a stopped task as held, and the stop writes no wait): rule 9b does not
  hold, and the plant and the copy refuse the report alike, 409 HANDOFF_NOT_CURRENT_PHASE, the key spent, X held.
- `refutes`: `join_waiting_refused_step` refuses the plant.
-/

namespace Workflow.Faults.LateReportJoinWait

open Workflow Workflow.JoinWaitingRules

/-! ## The plant: rule 9b bypassed where no later rule refuses -/

/-- Rules 10 to 16, the refusals past rule 9a that the copy tests without rule 9b. -/
def RefusedLaterPlant (s : State) (r : Report) : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∨ s.lingers = true ∨ ReturnRefused s r ∨ ForwardFenced s r ∨
  AttestationRefused s r ∨ BodyMismatch s r ∨ RatingMismatch s r

instance (s : State) (r : Report) : Decidable (RefusedLaterPlant s r) := by
  unfold RefusedLaterPlant; infer_instance

/-- What rule 9b alone refuses: a report in rule 9b's case that no rule from 10 to 16 refuses, which rule 17 takes
without rule 9b. -/
def TakenPlant (s : State) (r : Report) : Prop := JoinWaits s r ∧ ¬ RefusedLaterPlant s r

instance (s : State) (r : Report) : Decidable (TakenPlant s r) := by unfold TakenPlant; infer_instance

/-- The report without rule 9b: rule 17 takes what only rule 9b refuses (`afterTaken`, the path `report_afterTaken`
reads for a taken report), and every other report is the copy's. -/
def reportPlant (s : State) (t : Core.Time) (r : Report) : State × List Effect :=
  if TakenPlant s r then report.settleStep (afterTaken s t r) else report s t r

/-- The copy's `step` with the report without rule 9b. -/
def stepPlant (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport then reportPlant s e.«at» e.report else step s e

/-! ## The state -/

def plannerStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def inputStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ia", implements := true }

/-- Task a, the input X needs, done at `head-a`. -/
def taskA : Task :=
  { (default : Task) with id := "a", line := [inputStep], «at» := 1, state := TaskDone, passedHead := "head-a" }

/-- X at place 1, its planner's step, waiting for its join at attempt 1 with no joined head. -/
def taskX : Task :=
  { (default : Task) with id := "x", line := [plannerStep, implStep], «at» := 1, state := TaskRunning,
                          needs := ["a"], wait := WaitJoin, joinAttempt := 1 }

/-- The run of X's planner at entry 1, from before the join. -/
def plannerRun : Run :=
  { (default : Run) with task := "x", place := 1, role := Planner, claim := "p", entry := 1, given := true,
                         phase := Planning }

def plannerOpen : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "x", place := 1, role := Planner, claim := "p", entry := 1 }

/-- Before the late report: X waits for its join, and the run of its planner is in the record and not open. -/
def lateWait : State :=
  { (default : State) with
    issue := "L-1", generation := 3, owner := "L-1/architect", tasks := [taskA, taskX], runningAgentsKnown := true,
    lastEffect := 4, runs := [plannerRun] }

/-- The completion of X's planner's run, entry 1 of generation 3. -/
def lateReport : Report :=
  { (default : Report) with
    key := "planner-late", claim := "p", role := Planner, task := "x", generation := 3, serving := 3, entry := 1,
    record := "rec-plan", version := 1, session := "s-p", body := "plan" }

def e1 : Event := NewReport 200 lateReport

/-- Rule 9b's case holds of the late report at `lateWait`, and no rule from 10 to 16 refuses it. -/
theorem case_holds : JoinWaits lateWait lateReport ∧ TakenPlant lateWait lateReport := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ## The routes -/

/-- **The fault, as the plant reaches it**: the late report is taken with no refusal and its key spent, and X leaves
its join wait for its implementer's step at place 2, running with no wait and joined head "", its join attempt 1
never ended. -/
theorem route_plant :
    (stepPlant lateWait e1).2.any (fun f => f.kind == EffectRefuse) = false ∧
      (appliedOf (stepPlant lateWait e1).1.applied "planner-late").2 = true ∧
      taskX.wait = WaitJoin ∧
      ((stepPlant lateWait e1).1.tasks.getD 1 default).id = "x" ∧
      ((stepPlant lateWait e1).1.tasks.getD 1 default).«at» = 2 ∧
      ((stepPlant lateWait e1).1.tasks.getD 1 default).state = TaskRunning ∧
      ((stepPlant lateWait e1).1.tasks.getD 1 default).wait = "" ∧
      ((stepPlant lateWait e1).1.tasks.getD 1 default).joinedHead = "" ∧
      ((stepPlant lateWait e1).1.tasks.getD 1 default).joinAttempt = 1 := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The route under the copy**: the late report is refused 409 HANDOFF_JOIN_WAITING, the state as it was but for the
allocator: its key unspent and X at place 1, still waiting for its join. -/
theorem route :
    (step lateWait e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] ∧
      (step lateWait e1).1 = { lateWait with lastEffect := 5 } ∧
      (appliedOf (step lateWait e1).1.applied "planner-late").2 = false ∧
      (step lateWait e1).1.tasks.getD 1 default = taskX := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `lateWait` on a plan that attests. -/
def attestsWait : State := { lateWait with attests := true }

/-- **The same on a plan that attests**: the planner's step attests nothing, so `attestationOf` refuses nothing and the
plant takes the report (X at place 2 with no wait); the copy refuses it 409 HANDOFF_JOIN_WAITING, unspent. -/
theorem route_attests :
    TakenPlant attestsWait lateReport ∧
      ((stepPlant attestsWait e1).1.tasks.getD 1 default).«at» = 2 ∧
      ((stepPlant attestsWait e1).1.tasks.getD 1 default).wait = "" ∧
      (step attestsWait e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] ∧
      (step attestsWait e1).1 = { attestsWait with lastEffect := 5 } := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The controls -/

/-- The same facts while the run of X's planner is open and X waits for nothing. -/
def openNoWait : State :=
  { lateWait with tasks := [taskA, { taskX with wait := "" }], openRuns := [plannerOpen] }

/-- **Control, the run open and no wait**: rule 9b does not hold, and the plant and the copy take the report alike: the
key spent, no refusal, X at its implementer's step at place 2. -/
theorem control_open :
    ¬ JoinWaits openNoWait lateReport ∧ stepPlant openNoWait e1 = step openNoWait e1 ∧
      (appliedOf (step openNoWait e1).1.applied "planner-late").2 = true ∧
      (step openNoWait e1).2.any (fun f => f.kind == EffectRefuse) = false ∧
      ((step openNoWait e1).1.tasks.getD 1 default).«at» = 2 := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- X stopped: the core reads a stopped task as held, and the owner's stop writes no wait. -/
def stopped : State :=
  { lateWait with tasks := [taskA, { taskX with state := TaskHeld, wait := "" }] }

/-- **Control, a stopped task's report**: rule 9b does not hold (no report is current at a held task), and the plant
and the copy refuse the report alike, 409 HANDOFF_NOT_CURRENT_PHASE with its key spent; X stays held at place 1. -/
theorem control_stopped :
    ¬ JoinWaits stopped lateReport ∧ stepPlant stopped e1 = step stopped e1 ∧
      (step stopped e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_NOT_CURRENT_PHASE")] ∧
      (appliedOf (step stopped e1).1.applied "planner-late").2 = true ∧
      (step stopped e1).1.tasks = stopped.tasks := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The plant, refuted -/

/-- Rule 9b refuses the plant: at `lateWait` the late report is in rule 9b's case, and the plant spends its key, where
rule 9b leaves the state as it was but for the allocator. -/
theorem refutes : ¬ JoinWaitingRefused stepPlant := by
  intro h
  have hr := h lateWait e1 rfl case_holds.1
  have ha := congrArg State.applied hr.1
  have hs := route_plant.2.1
  rw [ha] at hs
  exact absurd hs (by decide +kernel)

/-- info: 'Workflow.Faults.LateReportJoinWait.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'Workflow.Faults.LateReportJoinWait.route_plant' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_plant
/-- info: 'Workflow.Faults.LateReportJoinWait.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route
/-- info: 'Workflow.Faults.LateReportJoinWait.route_attests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_attests
/-- info: 'Workflow.Faults.LateReportJoinWait.control_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_open
/-- info: 'Workflow.Faults.LateReportJoinWait.control_stopped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_stopped
/-- info: 'Workflow.Faults.LateReportJoinWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.LateReportJoinWait
