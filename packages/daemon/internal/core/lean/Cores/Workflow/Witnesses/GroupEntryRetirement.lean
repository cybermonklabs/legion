import Cores.Workflow.Step

namespace Workflow.Witnesses.GroupEntryRetirement

private def task : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning
  line := [{ (default : LineStep) with phase := StepPhase, role := "first", claim := "first" },
           { (default : LineStep) with phase := StepPhase, role := "second", claim := "second", together := true }] }

private def oldRun : OpenRun := { (default : OpenRun) with
  task := "a", place := 1, role := "first", claim := "old", entry := 1, generation := 3 }

private def initial (rs : List OpenRun) : Stepping :=
  { s := { (default : State) with tasks := [task], generation := 3, openRuns := rs }, effects := [], «at» := 200 }

private def oldEntry (B : Stepping) : Stepping :=
  let W := { task with groupTaken := [], groupReturnTo := 0 }
  enterMembers
    (mootAgentTask { B with s.tasks := B.s.tasks.set 0 W, s.runningAgents := [] } task.id Core.EntrySuperseded)
    W true default "retry" (groupOf W) default

private def newEntry (B : Stepping) : Stepping :=
  let members := groupOf task
  let R := endGroupEntryRuns { B with s.tasks := B.s.tasks.set 0 task, s.runningAgents := [] } task
    (members.getLastD task.«at»)
  let W := { task with groupTaken := [], groupReturnTo := 0 }
  enterMembers (mootAgentTask { R with s.tasks := B.s.tasks.set 0 W } task.id Core.EntrySuperseded)
    W true default "retry" members default

private def actual (B : Stepping) : Stepping :=
  enter { B with s.tasks := B.s.tasks.set 0 task } task true default "retry" default

/-- Grouped entry stops an old run at the destination before it starts the members again. -/
theorem witness :
    let B := initial [oldRun]
    (retroHoldOf B.s task).2 = false ∧ childrenHold B task (default : Notice).phase = false ∧
      (grouped task && isStepPlace task task.«at») = true ∧ (actual B).out = (newEntry B).out ∧
      (actual B).effects ≠ (oldEntry B).effects ∧ oldRun ∉ (actual B).s.openRuns ∧
      ((actual B).effects.head?).any (fun e => e.kind == EffectEndStep && e.step.result == ResultStopped &&
        e.step.claim == oldRun.claim && e.step.generation == oldRun.generation && namesRun e.step oldRun) = true := by
  decide +kernel

/-- With no old open run, the same grouped entry matches both formulas. -/
theorem control :
    let B := initial []
    (grouped task && isStepPlace task task.«at») = true ∧
      (actual B).out = (newEntry B).out ∧ (actual B).out = (oldEntry B).out := by
  decide +kernel

/-- info: 'Workflow.Witnesses.GroupEntryRetirement.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

namespace Cause

private def task : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning
  line := [{ (default : LineStep) with role := Planner, phase := Planning, claim := "p" },
           { (default : LineStep) with role := Implementer, phase := Implementing, claim := "i", implements := true },
           { (default : LineStep) with role := Tester, phase := Testing, claim := "t", together := true }] }

private def oldRun : OpenRun := { (default : OpenRun) with
  task := "a", place := 2, role := Implementer, claim := "i", entry := 1, generation := 3 }

private def owed : Owed := { (default : Owed) with
  effect := 4, task := "a", place := 2, role := Implementer, claim := "i", entry := 1 }

private def input (withOld : Bool) : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, lastEffect := 10, tasks := [task], owed := [owed]
  openRuns := if withOld then [oldRun] else []
  runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true }] }

private def event : Event := NewReport 200 { (default : Report) with
  key := "planner-1", task := "a", role := Planner, claim := "p", generation := 3, serving := 3, entry := 1
  verdict := VerdictPass, commit := "head", body := "{}" }

private def output (withOld : Bool) : State × List Effect := step (input withOld) event

private def mootsOld (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.by_ == Core.RunEnd && f.moot.episode == owed.effect

private def endsOld (f : Effect) : Bool :=
  f.kind == EffectEndStep && f.step.result == ResultStopped && namesRun f.step oldRun

/-- The move from a serial step ends the old run at the joined destination, not at an input group member. -/
theorem destination_run_witness :
    groupOf task = [1] ∧ event.kind = EventReport ∧ ((output true).1.tasks.getD 0 default).«at» = 2 ∧
      (output true).2.any mootsOld = true ∧ (output true).2.any endsOld = true ∧
      ((output true).2.filter fun f => f.kind == EffectEndStep && f.step.role == Implementer).map (·.step.place) = [2] := by
  decide +kernel

/-- Without the old open run, the same move enters the destination without a run-end withdrawal. -/
theorem no_old_run_control :
    ((output false).1.tasks.getD 0 default).«at» = 2 ∧
      (output false).2.any mootsOld = false ∧ (output false).2.any endsOld = false := by
  decide +kernel

/-- info: 'Workflow.Witnesses.GroupEntryRetirement.Cause.destination_run_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms destination_run_witness
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.Cause.no_old_run_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms no_old_run_control

end Cause

namespace ReturnOrder

private def implementer : LineStep :=
  { (default : LineStep) with role := Implementer, phase := Implementing, claim := "i", implements := true }

private def task (joined : Bool) : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning
  line := [implementer, { (default : LineStep) with role := Tester, phase := Testing, claim := "t", together := joined }] }

private def run : OpenRun := { (default : OpenRun) with
  task := "a", place := 1, role := Implementer, claim := "i", entry := 1, generation := 3 }

private def initial (joined : Bool) : Stepping :=
  { s := { (default : State) with tasks := [task joined], generation := 3, openRuns := [run] },
    effects := [], «at» := 200 }

private def worked (g : Int64) : StepRecord := { (default : StepRecord) with
  task := "a", place := 1, role := Implementer, claim := "i", entry := 1, generation := g }

private def pre (joined : Bool) : Stepping :=
  { initial joined with s.tasks := [{ task joined with pass := 1 }] }

private def finish (g : Int64) : Effect :=
  { (default : Effect) with kind := EffectEndStep, step := { worked g with result := ResultFailed, returnedTo := 1 } }

private def oldTail (joined : Bool) (g : Int64) : Stepping :=
  (emit (enter (pre joined) { task joined with pass := 1 } true default "retry" default) (finish g)).2

private def newTail (joined : Bool) (g : Int64) : Stepping :=
  if g != 0 && grouped (task joined) then
    enter (emit (pre joined) (finish g)).2 { task joined with pass := 1 } true default "retry" default
  else oldTail joined g

private def actual (joined : Bool) (g : Int64) : Stepping :=
  returnWork (initial joined) 0 1 default "retry" default (worked g)

/-- A named end precedes the new entries at a joined destination. It is no longer the final effect. -/
theorem grouped_named_witness :
    (actual true 3).out = (newTail true 3).out ∧ (actual true 3).effects ≠ (oldTail true 3).effects ∧
      (actual true 3).effects.head? = some { finish 3 with id := 1 } ∧
      ((actual true 3).effects.getLast?).any (·.kind == EffectEndStep) = false := by
  decide +kernel

theorem unnamed_control :
    (actual true 0).out = (oldTail true 0).out ∧
      ((actual true 0).effects.getLast?).any (fun f => f.kind == EffectEndStep && f.step.result == ResultFailed) = true := by
  decide +kernel

theorem serial_named_control :
    grouped (task false) = false ∧ implements (task false) = true ∧
      (actual false 3).out = (newTail false 3).out ∧
      ((actual false 3).effects.getLast?).any (fun f => f.kind == EffectEndStep && f.step.result == ResultFailed) = true := by
  decide +kernel

theorem serial_unnamed_control :
    (actual false 0).out = (oldTail false 0).out ∧
      ((actual false 0).effects.getLast?).any (fun f => f.kind == EffectEndStep && f.step.result == ResultFailed) = true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.grouped_named_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms grouped_named_witness
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.unnamed_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms unnamed_control
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.serial_named_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms serial_named_control
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.ReturnOrder.serial_unnamed_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms serial_unnamed_control

end ReturnOrder

namespace AwaitCause

private def impl : LineStep :=
  { (default : LineStep) with role := Implementer, phase := Implementing, claim := "i", implements := true }

private def task : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning
  line := [impl, { (default : LineStep) with role := Tester, phase := Testing, claim := "t", together := true }] }

private def run : OpenRun := { (default : OpenRun) with
  task := "a", place := 1, role := Implementer, claim := "i", entry := 1, generation := 3 }

private def owed : Owed := { (default : Owed) with
  effect := 1, task := "a", place := 1, role := Implementer, claim := "i", entry := 1 }

private def input : State := { (default : State) with
  issue := "L-7", generation := 3, lastEffect := 1, tasks := [task], openRuns := [run], owed := [owed] }

private def handoff : Owe := { (default : Owe) with
  task := "a", place := 1, role := Implementer, phase := Implementing, claim := "i" }

private def event : Event := NewAwaitAgent 200 handoff
private def st : Stepping := { s := input, effects := [], «at» := 200 }

private def mootsRun (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.by_ == Core.RunEnd && f.moot.episode == owed.effect

/-- A hand-off can meet the entry predicate without authorizing the old-run retirement that a raw move emits. -/
theorem synthetic_entry :
    (taskIndex input.tasks task.id) = (0, true) ∧ input.tasks.getD 0 default = task ∧ grouped task = true ∧
      task.id = handoff.task ∧ task.«at» = handoff.place ∧ task.state = TaskRunning ∧
      (stepAt task task.«at»).2 = true ∧ (stepAt task task.«at»).1.role = handoff.role ∧
      (stepAt task task.«at»).1.phase = handoff.phase ∧ claimOf input task task.«at» = handoff.claim ∧
      (enter st task false default "" default).effects.any mootsRun = true ∧
      event.kind ≠ EventReport ∧ event.kind ≠ EventPullRequest ∧ event.kind ≠ EventSettle ∧ event.kind ≠ EventSettleStart := by
  decide +kernel

/-- The real hand-off starts the sibling but keeps the old run and emits no retirement withdrawal. -/
theorem await_control :
    run ∈ (step input event).1.openRuns ∧ (step input event).2.any mootsRun = false ∧
      (step input event).2.any (fun f => f.kind == EffectOweTask && f.owe.task == task.id && f.owe.place == 2) = true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.GroupEntryRetirement.AwaitCause.synthetic_entry' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms synthetic_entry
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.AwaitCause.await_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms await_control

private def duplicate : State := { input with tasks := [task, task] }

private def rawReturn (s : State) : Stepping :=
  returnWork { s, effects := [], «at» := 200 } 0 1 default "retry" default default

/-- The old return premise says nothing for duplicate ids, even under the AwaitAgent label. -/
theorem synthetic_return :
    ¬ (duplicate.tasks.map (·.id)).Nodup ∧ (rawReturn duplicate).effects.any mootsRun = true ∧
      event.kind ≠ EventReport ∧ event.kind ≠ EventPullRequest ∧ event.kind ≠ EventSettle ∧ event.kind ≠ EventSettleStart := by
  decide +kernel

/-- The real AwaitAgent handler on that input does not retire the old run. -/
theorem duplicate_await_control :
    run ∈ (step duplicate event).1.openRuns ∧ (step duplicate event).2.any mootsRun = false := by
  decide +kernel

/-- info: 'Workflow.Witnesses.GroupEntryRetirement.AwaitCause.synthetic_return' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms synthetic_return
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.AwaitCause.duplicate_await_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms duplicate_await_control

end AwaitCause

namespace BusyMootCause

private def implementation : LineStep := { (default : LineStep) with
  role := Implementer, phase := Implementing, claim := "I/impl", agent := "impl", implements := true }

private def input (joined : Bool) (oldRole : String) : State :=
  let test : LineStep := { (default : LineStep) with
    role := Tester, phase := Testing, claim := "I/tester", agent := "tester", together := joined }
  let t : Task := { (default : Task) with
    id := "t", «at» := 1, state := TaskRunning, line := [implementation, test] }
  let blocker : Task :=
    { (default : Task) with id := "u", «at» := 1, state := TaskRunning, line := [implementation] }
  { (default : State) with
    issue := "I", generation := 1, lastEffect := 2, runningAgentsKnown := true, tasks := [t, blocker]
    rows := [{ (default : Row) with task := "t", place := 1, role := Implementer, commit := "held", completed := 1 }]
    runningAgents := [{ (default : AgentOccupant) with task := "u", place := 1, agent := "impl", claimAgent := "I/impl" }]
    owed := [{ (default : Owed) with task := "t", place := 1, role := oldRole, claim := "I/old", effect := 2 }] }

private def closePull : Event :=
  NewPullRequest 3 { (default : PullRequestEvent) with
    task := "t", own := true, pullRequest := { (default : PullRequest) with state := PullRequestClosed } }

private def withdrawn (role : String) (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded && f.moot.episode == 2 &&
    f.moot.subject == subjectOf "I" "t" 1 role 0

private def candidate (role : String) (f : Effect) : Bool :=
  (f.kind == EffectOweTask || f.kind == EffectAwaitAgent) && f.owe.task == "t" && f.owe.place == 1 && f.owe.role == role

/-- A busy joined member withdraws an old owe at its place, even when its current role differs. -/
theorem different_role_witness :
    let s := input true "old-role"
    let effs := (step s closePull).2
    grouped (s.tasks.getD 0 default) = true ∧ (stepAt (s.tasks.getD 0 default) 1).1.role = Implementer ∧
      effs.any (withdrawn "old-role") = true ∧ effs.any (candidate "old-role") = false ∧
      effs.any (fun f => f.kind == EffectAwaitAgent && candidate Implementer f) = true ∧
      effs.any (fun f => f.kind == EffectJoin || f.kind == EffectTakeMerge) = false := by
  decide +kernel

/-- A matching-role joined wait still withdraws the owe. A serial wait retains the old role filter. -/
theorem same_role_and_serial_control :
    let serial := (step (input false "old-role") closePull).2
    let matching := (step (input true Implementer) closePull).2
    serial.any (withdrawn "old-role") = false ∧ matching.any (withdrawn Implementer) = true ∧
      matching.any (candidate Implementer) = true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.GroupEntryRetirement.BusyMootCause.different_role_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms different_role_witness
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.BusyMootCause.same_role_and_serial_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms same_role_and_serial_control

end BusyMootCause

namespace Budget

private def task : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning
  line := [{ (default : LineStep) with role := Implementer, phase := Implementing, claim := "i", implements := true },
           { (default : LineStep) with role := Tester, phase := Testing, claim := "t", together := true }] }

private def old : OpenRun := { (default : OpenRun) with
  task := "a", place := 1, role := Implementer, claim := "i", entry := 1, generation := 3 }

private def source (runs : List OpenRun) : Stepping :=
  { s := { (default : State) with
      tasks := [task], generation := 3, lastEffect := 9223372036854775600, openRuns := runs }
    effects := [], «at» := 200 }

private def oldBound (st : Stepping) (n : Nat) : Prop :=
  let S := (st.s.tasks.map (·.line.length)).sum
  0 ≤ st.s.lastEffect.toInt ∧
    st.s.lastEffect.toInt + (((n + 1) * (st.s.owed.length + st.s.agentWaiters.length + 2 * n + 5 + S) *
      (1 + S) ^ 2 : Nat) : Int) < 2 ^ 63 - 1

private def out (st : Stepping) : Stepping := returnInput st "a" 1 default default

/-- Distinct old runs at a single joined destination can use more ids than the old bound allowed. -/
theorem named_runs_exhaust_old_bound :
    let st := source ((List.range 220).map fun j => { old with entry := Int64.ofNat (j + 1) })
    oldBound st 1 ∧ (out st).effects.length ≥ 220 ∧ (out st).s.lastEffect.toInt < 0 := by
  unfold oldBound
  decide +kernel

/-- Without old runs, the same input re-enters and no id wraps. -/
theorem no_old_runs_control :
    let st := source []
    oldBound st 1 ∧ ((out st).s.tasks.getD 0 default).pass = 1 ∧
      (out st).effects.length < 10 ∧ 0 < (out st).s.lastEffect.toInt := by
  unfold oldBound
  decide +kernel

/-- info: 'Workflow.Witnesses.GroupEntryRetirement.Budget.named_runs_exhaust_old_bound' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms named_runs_exhaust_old_bound
/-- info: 'Workflow.Witnesses.GroupEntryRetirement.Budget.no_old_runs_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms no_old_runs_control

end Budget

end Workflow.Witnesses.GroupEntryRetirement

namespace Workflow.SettleAttestJoinedRetirement

private def t : Task := { (default : Task) with
  id := "a", «at» := 1, state := TaskRunning, wait := WaitAttestation,
  line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
    { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", together := true }] }

private def old : OpenRun := { (default : OpenRun) with
  task := "a", place := 2, role := Tester, claim := "t", entry := 2, generation := 3 }

private def completion : Row := { (default : Row) with
  task := "a", place := 1, role := Implementer, commit := "h", verdict := VerdictPass, completed := 1 }

private def implementation : Run := { (default : Run) with
  task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

private def debt : Owed := { (default : Owed) with
  task := "a", place := 2, role := Tester, entry := 2, claim := "t", effect := 4 }

private def source (withOld : Bool) : Stepping :=
  { s := { (default : State) with
      issue := "I", generation := 3, attests := true, lastEffect := 10, tasks := [t],
      rows := [completion], runs := [implementation],
      openRuns := if withOld then [old] else [],
      owed := if withOld then [debt] else [] }, effects := [], «at» := 200 }

private def isEnd (f : Effect) : Bool :=
  f.kind == EffectEndStep && f.step.result == ResultStopped && namesRun f.step old

private def isRunMoot (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.kind == ObligationStep && f.moot.by_ == Core.RunEnd

/-- An attestation release can enter a joined destination and end the destination's open run. -/
theorem old_no_run_end_false :
    let out := settleAttestations (source true)
    grouped t = false ∧ grouped { t with «at» := 2 } = true ∧
    (out.s.tasks.getD 0 default).«at» = 2 ∧ out.effects.any isEnd = true ∧ out.effects.any isRunMoot = true := by
  decide +kernel

/-- The same attestation release, without the retirement row, still advances but issues no run end. -/
theorem no_old_run_control :
    let out := settleAttestations (source false)
    (out.s.tasks.getD 0 default).«at» = 2 ∧ out.effects.any isEnd = false ∧ out.effects.any isRunMoot = false := by
  decide +kernel

/-- info: 'Workflow.SettleAttestJoinedRetirement.old_no_run_end_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_no_run_end_false
/-- info: 'Workflow.SettleAttestJoinedRetirement.no_old_run_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_old_run_control

end Workflow.SettleAttestJoinedRetirement

/-! ### Witness: a group's entry writes a row for each member (`entry_rows`)

The statement `entry_rows` had before groups, "the rows as they were, or one row of the entered task put", is false for
a group's entry: task `a`'s line joins its tester at 2 to its implementation at 1, and its entry at 1 enters both
members, each writing its own row (`enteredRow`), so the rows of `a` at 1 and at 2 both change, and one put writes one
row's place. The control: the same task on a line that joins no step writes only its row at 1. -/

namespace Workflow.SettleAttest.GroupRows

def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i" }

def testStep (joined : Bool) : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", together := joined }

/-- Task `a` at its implementation, running, its tester joined to it or not. -/
def task (joined : Bool) : Task :=
  { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [implStep, testStep joined] }

/-- The rows of `a`'s implementation and test, each with a commit. -/
def rows : List Row :=
  [{ (default : Row) with task := "a", place := 1, role := Implementer, claim := "i", commit := "c1" },
   { (default : Row) with task := "a", place := 2, role := Tester, claim := "t", commit := "c2" }]

def before (joined : Bool) : Stepping :=
  { s := { (default : State) with generation := 1, tasks := [task joined], rows := rows }, effects := [], «at» := 100 }

def entered (joined : Bool) : Stepping := enter (before joined) (task joined) false default "" default

/-- The witness and the control. -/
theorem rows_of_members :
    (grouped (task true) && isStepPlace (task true) 1) = true ∧
    (rowAt (entered true).s.rows "a" 1 Implementer).commit = "" ∧
    (rowAt (entered true).s.rows "a" 2 Tester).commit = "" ∧
    (grouped (task false) && isStepPlace (task false) 1) = false ∧
    (rowAt (entered false).s.rows "a" 1 Implementer).commit = "" ∧
    (rowAt (entered false).s.rows "a" 2 Tester).commit = "c2" := by
  decide +kernel

theorem rows_of_members_serial :
    (grouped (task false) && isStepPlace (task false) 1) = false ∧
    (rowAt (entered false).s.rows "a" 1 Implementer).commit = "" ∧
    (rowAt (entered false).s.rows "a" 2 Tester).commit = "c2" :=
  rows_of_members.2.2.2

private def historical (joined : Bool) : Stepping :=
  let x : LineStep := { (default : LineStep) with phase := StepPhase, role := "x", claim := "x" }
  let y : LineStep := { (default : LineStep) with phase := StepPhase, role := "y", claim := "y" }
  let task : Task := { (default : Task) with
    id := "a", «at» := 3, state := TaskRunning, line := [x, y, x, { y with together := joined }] }
  let rows : List Row := [
    { (default : Row) with
      task := "a", place := 1, role := "x", reviews := [{ claim := "x", head := "x1", entry := 1 }] },
    { (default : Row) with
      task := "a", place := 2, role := "y", reviews := [{ claim := "y", head := "y1", entry := 1 }] }]
  let s : State := { (default : State) with
    issue := "L-7", generation := 1, tasks := [task], planRoles := ["x", "y"], rows }
  { s, effects := [], «at» := 100 }

private def historicalEntry (joined : Bool) : Stepping :=
  let st := historical joined
  enter st (st.s.tasks.getD 0 default) false default "" default

/-- With both destination keys absent, a group inserts two rows. A map inserts neither. -/
theorem two_absent_keys :
    ((historical true).s.rows.length = 2 ∧
      (rowOf (historical true).s.rows "a" 3 "x").2 = false ∧
      (rowOf (historical true).s.rows "a" 4 "y").2 = false) ∧
    ((historicalEntry true).s.rows.length = 4 ∧
      (rowOf (historicalEntry true).s.rows "a" 3 "x").2 = true ∧
      (rowOf (historicalEntry true).s.rows "a" 4 "y").2 = true) ∧
    ((historicalEntry false).s.rows.length = 3 ∧
      (rowOf (historicalEntry false).s.rows "a" 3 "x").2 = true ∧
      (rowOf (historicalEntry false).s.rows "a" 4 "y").2 = false) := by
  decide +kernel

/-- info: 'Workflow.SettleAttest.GroupRows.rows_of_members' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rows_of_members
/-- info: 'Workflow.SettleAttest.GroupRows.rows_of_members_serial' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rows_of_members_serial
/-- info: 'Workflow.SettleAttest.GroupRows.two_absent_keys' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_absent_keys

end Workflow.SettleAttest.GroupRows

namespace Workflow.SignOffEventRetirementBoundary

private def acceptance : LineStep :=
  { (default : LineStep) with role := Architect, phase := Accepting, owner := true }

private def tester : LineStep :=
  { (default : LineStep) with role := Tester, phase := Testing, claim := "t" }

private def reviewer : LineStep :=
  { (default : LineStep) with role := Reviewer, phase := Reviewing, claim := "v", together := true }

private def a : Task :=
  { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := [acceptance, tester, reviewer] }

private def old : OpenRun :=
  { (default : OpenRun) with task := "a", place := 3, role := Reviewer, claim := "v", entry := 2, generation := 3 }

private def owed : Owed :=
  { (default : Owed) with task := "a", place := 3, role := Reviewer, claim := "v", entry := 2, effect := 4 }

private def s : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, lastEffect := 10,
    tasks := [a], owed := [owed], openRuns := [old] }

private def retires (f : Effect) : Bool :=
  f.kind == EffectEndStep && f.step.result == ResultStopped && namesRun f.step old &&
    f.step.generation == old.generation && f.step.claim == old.claim

private def withdraws (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.kind == ObligationStep && f.moot.by_ == Core.RunEnd && f.moot.episode == 4

private def mismatched : Event := NewSignOff 200 "missing"
private def matched : Event := NewSignOff 200 "a"
private def signed : Stepping :=
  { s := { s with rows := putRow s.rows (signedOffRow s a 200) }, effects := [], «at» := 200 }

/-- The raw sign-off and raw settle retire the old run, but the mismatched event's sign-off judge refuses. -/
theorem mismatched_task_refutes_admitted_context :
    mismatched.kind = EventSignOff ∧ (signOffJudged s mismatched.signOffTask).1 ≠ "" ∧
    (signOff s 200 "a").2.any retires = true ∧ (signOff s 200 "a").2.any withdraws = true ∧
    (settleSignOffs signed).effects.any retires = true ∧ (settleSignOffs signed).effects.any withdraws = true ∧
    (settleAttestations signed).out = signOff s 200 "a" := by
  decide +kernel

/-- The matching event admits the task and produces the same retirement effects. -/
theorem matched_task_control :
    s.tasks[0]? = some a ∧ signOffJudged s matched.signOffTask = ("", "", 0) ∧
    (Workflow.step s matched).2.any retires = true ∧ (Workflow.step s matched).2.any withdraws = true := by
  decide +kernel

/-- info: 'Workflow.SignOffEventRetirementBoundary.mismatched_task_refutes_admitted_context' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms mismatched_task_refutes_admitted_context
/-- info: 'Workflow.SignOffEventRetirementBoundary.matched_task_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound] -/
#guard_msgs in #print axioms matched_task_control

end Workflow.SignOffEventRetirementBoundary
