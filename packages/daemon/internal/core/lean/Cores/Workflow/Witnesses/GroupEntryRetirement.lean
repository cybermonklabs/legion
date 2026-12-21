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

end Workflow.Witnesses.GroupEntryRetirement
