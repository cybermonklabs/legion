import Cores.ProgressLine.Workflow.JoinWaitingRules

namespace ProgressLine
open _root_.Workflow

/-!
# LateReportJoinWait: today's late report takes a task out of its join wait with no joined head

ClassifyLateCompletion's case "X's planner, then X's own implementation" (origin/infra-6532/classify-late-completion
1a3bf457, `TestLateCompletionOfAReaddedTasksStoppedRun`; ProgressProof's ReportG2): X, stopped at place 1, removed and
given again, waits for its first join; the run of its planner from before the stop ended, and its worker completes it.
The completion route reads the claim's latest run of the generation, so the report reaches the core as a report of X's
planner, current at X's place. ClassifyLateCompletion measured it SHARED: taken on #10082 600e9942 and on main b81e3d87.
LEGION's ruling of 2026-12-19 18:27:35Z is rule 9a (`JoinWaitingRules`).

- `lateWait`: X stands at place 1, its planner's step, which attests nothing; it runs and waits for its join at attempt
  1 with no joined head. Task a, the input X needs, is done. The run of X's planner at entry 1 is in the record and not
  open.
- `reportToday`, `stepToday`: the plant, today's report (1921529e's): rule 17 takes a report that only rule 9a refuses
  (`afterTaken`, the path `report_afterTaken` reads for a taken report); every other report is the copy's.
- `route_today`: under the plant the late report is taken with no refusal and its key spent, and X leaves its join wait
  for its implementer's step at place 2, with no wait and joined head "": its join never ended.
- `route`: under the copy the same report is refused 409 HANDOFF_JOIN_WAITING, the state as it was but for the
  allocator: the key unspent, X at place 1 still waiting for its join.
- `route_attests`: the same on a plan that attests. The planner's step attests nothing, so `attestationOf` returns
  before its ATTESTATION_WAITING and the plant takes the report; the copy refuses it.
- `control_open`: the same facts while the run is open and no wait stands (`openNoWait`): rule 9a does not hold, and
  the plant and the copy take the report alike: X moves to place 2, the key spent, no refusal.
- `control_stopped`: X stopped (the core reads a stopped task as held, and the stop writes no wait): rule 9a does not
  hold, and the plant and the copy refuse the report alike, 409 HANDOFF_NOT_CURRENT_PHASE, the key spent, X held.
- `refutes`: `join_waiting_refused_step` refuses the plant.
- `head_required_cx`: on the merged copy (`infra-6532/progress`, which tests rule 16b, `HeadMissing`), rule 16b's arm of
  `InvalidOutcome` as it stood before rule 9a (`HeadRequiredBefore9a`) is false: at `headWait` (a plan that attests, X's
  line its planner's step alone) the late report meets every premise of that arm and is refused 409
  HANDOFF_JOIN_WAITING. The arm is restated with `¬ JoinWaiting`, as rules 11 to 16a are.
-/

namespace Workflow.Faults.LateReportJoinWait

open Workflow _root_.ProgressLine.Workflow.JoinWaitingRules

/-! ## The plant: today's report -/

/-- Rules 10 to 16b, the refusals past rule 8 that the copy's `report` tested before rule 9a (1921529e's, with rule 16b,
`HeadMissing`, which the combined copy `infra-6532/progress` b460ad8b tests between rules 16 and 16a). -/
def RefusedLaterToday (s : State) (r : Report) : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∨ s.lingers = true ∨ ReturnRefused s r ∨ ForwardFenced s r ∨
  AttestationRefused s r ∨ BodyMismatch s r ∨ RatingMismatch s r ∨ HeadMissing s r ∨ NoPullMerge s r

instance (s : State) (r : Report) : Decidable (RefusedLaterToday s r) := by
  unfold RefusedLaterToday; infer_instance

/-- What rule 9a alone refuses: a report in rule 9a's case that no rule from 10 to 16b refuses, which rule 17 took. -/
def TakenToday (s : State) (r : Report) : Prop := JoinWaits s r ∧ ¬ RefusedLaterToday s r

instance (s : State) (r : Report) : Decidable (TakenToday s r) := by unfold TakenToday; infer_instance

/-- Today's report: rule 17 takes what only rule 9a refuses (`afterTaken`, the path `report_afterTaken` reads for a
taken report), and every other report is the copy's. -/
def reportToday (s : State) (t : Core.Time) (r : Report) : State × List Effect :=
  if TakenToday s r then report.settleStep (afterTaken s t r) else report s t r

/-- The copy's `step` with today's report. -/
def stepToday (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport then reportToday s e.«at» e.report else step s e

/-! ## ClassifyLateCompletion's state -/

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
    write := WriteWritten, record := "rec-plan", version := 1, session := "s-p", body := "plan" }

def e1 : Event := NewReport 200 lateReport

/-- Rule 9a's case holds of the late report at `lateWait`, and no rule from 10 to 16b refuses it. -/
theorem case_holds : JoinWaits lateWait lateReport ∧ TakenToday lateWait lateReport := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ## The routes -/

/-- **The fault, as the plant reaches it**: the late report is taken with no refusal and its key spent, and X leaves
its join wait for its implementer's step at place 2, running with no wait and joined head "", its join attempt 1
never ended. -/
theorem route_today :
    (stepToday lateWait e1).2.any (fun f => f.kind == EffectRefuse) = false ∧
      (appliedOf (stepToday lateWait e1).1.applied "planner-late").2 = true ∧
      taskX.wait = WaitJoin ∧
      ((stepToday lateWait e1).1.tasks.getD 1 default).id = "x" ∧
      ((stepToday lateWait e1).1.tasks.getD 1 default).«at» = 2 ∧
      ((stepToday lateWait e1).1.tasks.getD 1 default).state = TaskRunning ∧
      ((stepToday lateWait e1).1.tasks.getD 1 default).wait = "" ∧
      ((stepToday lateWait e1).1.tasks.getD 1 default).joinedHead = "" ∧
      ((stepToday lateWait e1).1.tasks.getD 1 default).joinAttempt = 1 := by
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

/-- **The same on a plan that attests**: the planner's step attests nothing, so today's `attestationOf` refuses nothing
and the plant takes the report (X at place 2 with no wait); the copy refuses it 409 HANDOFF_JOIN_WAITING, unspent. -/
theorem route_attests :
    TakenToday attestsWait lateReport ∧
      ((stepToday attestsWait e1).1.tasks.getD 1 default).«at» = 2 ∧
      ((stepToday attestsWait e1).1.tasks.getD 1 default).wait = "" ∧
      (step attestsWait e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] ∧
      (step attestsWait e1).1 = { attestsWait with lastEffect := 5 } := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The controls -/

/-- The same facts while the run of X's planner is open and X waits for nothing. -/
def openNoWait : State :=
  { lateWait with tasks := [taskA, { taskX with wait := "" }], openRuns := [plannerOpen] }

/-- **Control, the run open and no wait**: rule 9a does not hold, and the plant and the copy take the report alike: the
key spent, no refusal, X at its implementer's step at place 2. -/
theorem control_open :
    ¬ JoinWaits openNoWait lateReport ∧ stepToday openNoWait e1 = step openNoWait e1 ∧
      (appliedOf (step openNoWait e1).1.applied "planner-late").2 = true ∧
      (step openNoWait e1).2.any (fun f => f.kind == EffectRefuse) = false ∧
      ((step openNoWait e1).1.tasks.getD 1 default).«at» = 2 := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- X stopped: the core reads a stopped task as held, and the owner's stop writes no wait. -/
def stopped : State :=
  { lateWait with tasks := [taskA, { taskX with state := TaskHeld, wait := "" }] }

/-- **Control, a stopped task's report**: rule 9a does not hold (no report is current at a held task), and the plant
and the copy refuse the report alike, 409 HANDOFF_NOT_CURRENT_PHASE with its key spent; X stays held at place 1. -/
theorem control_stopped :
    ¬ JoinWaits stopped lateReport ∧ stepToday stopped e1 = step stopped e1 ∧
      (step stopped e1).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_NOT_CURRENT_PHASE")] ∧
      (appliedOf (step stopped e1).1.applied "planner-late").2 = true ∧
      (step stopped e1).1.tasks = stopped.tasks := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The plant, refuted -/

/-- Rule 9a refuses the plant: at `lateWait` the late report is in rule 9a's case, and the plant spends its key, where
rule 9a leaves the state as it was but for the allocator. -/
theorem refutes : ¬ JoinWaitingRefused stepToday := by
  intro h
  have hr := h lateWait e1 rfl case_holds.1
  have ha := congrArg State.applied hr.1
  have hs := route_today.2.1
  rw [ha] at hs
  exact absurd hs (by decide +kernel)

/-! ## The old rule-16b arm, refuted on the merged copy -/

/-- Rule 16b's arm of `InvalidOutcome` as `infra-6532/progress` b460ad8b stated it, before rule 9a: a report that rules
10 to 16 pass, current or left its phase, whose taking passes a step whose pass records no head (`HeadMissing`), is
refused 400 HANDOFF_HEAD_REQUIRED. The merged copy restates it with `¬ JoinWaiting` (rule 9a comes first). -/
def HeadRequiredBefore9a (rep : State → Core.Time → Report → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Judged s r → Current s r ∨ Left s r → s.lingers = false →
    ¬ ReturnRefused s r → ¬ ForwardFenced s r → ¬ AttestationRefused s r → ¬ BodyMismatch s r →
    ¬ RatingMismatch s r → HeadMissing s r → Refused s 400 "HANDOFF_HEAD_REQUIRED" (rep s t r)

/-- `lateWait` on a plan that attests, where X's line is its planner's step alone: the pass of X's place is the last
step of its line, so it records a head (`passRecordsHead`), and the late report carries no commit (`HeadMissing`). -/
def headWait : State :=
  { lateWait with attests := true, tasks := [taskA, { taskX with line := [plannerStep] }] }

/-- **The old rule-16b arm is false on the merged copy** (the kernel's counterexample to `HeadRequiredBefore9a`): at
`headWait` the late report meets every premise of the old arm, rule 9a's case among them, and the copy refuses it 409
HANDOFF_JOIN_WAITING, not 400 HANDOFF_HEAD_REQUIRED. -/
theorem head_required_cx :
    JoinWaits headWait lateReport ∧ HeadMissing headWait lateReport ∧
      (report headWait 200 lateReport).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] ∧
      ¬ HeadRequiredBefore9a report := by
  have hj : JoinWaits headWait lateReport := by decide +kernel
  have hh : HeadMissing headWait lateReport := by decide +kernel
  have he : (report headWait 200 lateReport).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
      [(EffectRefuse, 409, "HANDOFF_JOIN_WAITING")] := by decide +kernel
  refine ⟨hj, hh, he, fun h => ?_⟩
  obtain ⟨-, f, hf, -, -, -, hc⟩ := h headWait 200 lateReport hj.1 (Or.inl hj.2.1) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) hh
  rw [hf] at he
  simp only [List.map_cons, List.map_nil, List.cons.injEq, Prod.mk.injEq, and_true] at he
  rw [hc] at he
  exact absurd he.2.2 (by decide)

/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.case_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_holds
/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.route_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_today
/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route
/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.route_attests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_attests
/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.control_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_open
/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.control_stopped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_stopped
/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'ProgressLine.Workflow.Faults.LateReportJoinWait.head_required_cx' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms head_required_cx

end Workflow.Faults.LateReportJoinWait

end ProgressLine
