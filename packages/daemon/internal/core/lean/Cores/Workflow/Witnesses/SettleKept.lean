import Cores.Workflow.C5Frames
import Cores.Workflow.Step

namespace Workflow.Witnesses.SettleKept

private def implementer : LineStep := { (default : LineStep) with
  phase := Implementing, role := Implementer, claim := "i", implements := true }

private def tester : LineStep := { (default : LineStep) with
  phase := Testing, role := Tester, claim := "t" }

private def reviewer (joined : Bool) : LineStep := { (default : LineStep) with
  phase := Reviewing, role := Reviewer, claim := "r", together := joined }

private def task (joined : Bool) : Task := { (default : Task) with
  id := "a", «at» := 2, state := TaskRunning, line := [implementer, tester, reviewer joined] }

private def oldRun : OpenRun := { (default : OpenRun) with
  generation := 3, task := "a", place := 2, role := Tester, claim := "prior", entry := 1 }

private def foreignRun : OpenRun := { oldRun with task := "b" }

private def entryInput (joined : Bool) : Stepping :=
  { s := { (default : State) with generation := 3, tasks := [task joined], openRuns := [oldRun, foreignRun] },
    effects := [], «at» := 200 }

private def completedRow : Row := { (default : Row) with
  task := "a", place := 1, role := Implementer, claim := "i", completed := 100, verdict := VerdictPass, commit := "head" }

private def settleInput (joined : Bool) : Stepping :=
  let x := entryInput joined
  let t := { task joined with «at» := 1, wait := WaitAttestation }
  { x with s := { x.s with attests := true, tasks := [t], rows := [completedRow] } }

private def namesEnd (r : OpenRun) (e : Effect) : Bool :=
  e.kind == EffectEndStep && (e.step.generation != 0 || e.step.result == ResultStopped) &&
    e.step.generation == r.generation && e.step.claim == r.claim && namesRun e.step r

private def stops (r : OpenRun) (e : Effect) : Bool :=
  namesEnd r e && e.step.result == ResultStopped

private def priorEnd : Effect := { (default : Effect) with
  id := 1, kind := EffectEndStep, step := { (default : StepRecord) with
    task := oldRun.task, place := oldRun.place, role := oldRun.role, claim := oldRun.claim,
    entry := oldRun.entry, generation := oldRun.generation, result := ResultFailed } }

private def prefixed (x : Stepping) : Stepping :=
  { x with s.lastEffect := 1, effects := [priorEnd] }

/-- A joined entry stops its previous run at the destination, not another task's run. -/
theorem entry_witness :
    let x := entryInput true
    let y := enterGroup x (task true) false default "" default
    grouped (task true) = true ∧ x.s.openRuns = [oldRun, foreignRun] ∧
      y.s.openRuns = [foreignRun] ∧ (y.effects.drop x.effects.length).any (stops oldRun) = true := by
  decide +kernel

theorem entry_control :
    let x := entryInput false
    grouped (task false) = false ∧
      (enter x (task false) false default "" default).s.openRuns = x.s.openRuns := by
  decide +kernel

/-- Attestation settle can advance into a group and stop the old run there before the run-end pass. -/
theorem settle_witness :
    let x := settleInput true
    x.s.openRuns = [oldRun, foreignRun] ∧
      ((settlePass x).s.tasks.headD default).«at» = 2 ∧
      (settlePass x).s.openRuns = [foreignRun] ∧
      (settleAttestations x).s.openRuns = [foreignRun] ∧
      ((settlePass x).effects.drop x.effects.length).any (stops oldRun) = true ∧
      ((settleAttestations x).effects.drop x.effects.length).any (stops oldRun) = true := by
  decide +kernel

theorem settle_control :
    let x := settleInput false
    ((settlePass x).s.tasks.headD default).«at» = 2 ∧
      (settlePass x).s.openRuns = x.s.openRuns ∧
      (settleAttestations x).s.openRuns = x.s.openRuns := by
  decide +kernel

/-- An already named end accounts for the old run without a second end. -/
theorem prior_entry :
    let x := prefixed (entryInput true)
    let y := enterGroup x (task true) false default "" default
    x.s.openRuns = [oldRun, foreignRun] ∧ y.s.openRuns = [foreignRun] ∧
      (y.effects.drop x.effects.length).any (namesEnd oldRun) = false ∧
      y.effects.any (namesEnd oldRun) = true ∧ y.effects.any (stops oldRun) = false := by
  decide +kernel

theorem prior_settle :
    let x := prefixed (settleInput true)
    let y := settleAttestations x
    x.s.openRuns = [oldRun, foreignRun] ∧ y.s.openRuns = [foreignRun] ∧
      (y.effects.drop x.effects.length).any (namesEnd oldRun) = false ∧
      y.effects.any (namesEnd oldRun) = true ∧ y.effects.any (stops oldRun) = false := by
  decide +kernel

/-- info: 'Workflow.Witnesses.SettleKept.entry_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_witness
/-- info: 'Workflow.Witnesses.SettleKept.entry_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_control
/-- info: 'Workflow.Witnesses.SettleKept.settle_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_witness
/-- info: 'Workflow.Witnesses.SettleKept.settle_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_control
/-- info: 'Workflow.Witnesses.SettleKept.prior_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms prior_entry
/-- info: 'Workflow.Witnesses.SettleKept.prior_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms prior_settle

end Workflow.Witnesses.SettleKept

namespace Workflow.Witnesses.DuplicateIdRetry

private def sibling (id : String) : Task :=
  { (default : Task) with
    id, «at» := 1, state := TaskRunning, line := [
      { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
      { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", together := true }] }

private def selected : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning, line := [
      { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" }] }

private def old : OpenRun :=
  { (default : OpenRun) with task := "a", place := 2, role := Implementer, claim := "i", entry := 2, generation := 3 }

private def input (firstId : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [sibling firstId, selected], openRuns := [old], owed := [
      { (default : Owed) with task := "a", place := 2, role := Implementer, claim := "i", entry := 2, effect := 4 }] }

private def ev := NewRetry 200 { (default : Retry) with role := Reviewer, reason := "retry" }

private def stops (f : Effect) : Bool :=
  f.kind == EffectEndStep && f.step.result == ResultStopped && namesRun f.step old &&
    f.step.generation == old.generation && f.step.claim == old.claim

private def moots (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.kind == ObligationStep && f.moot.by_ == Core.RunEnd && f.moot.episode == 4 &&
    f.moot.subject == subjectOf "L-7" "a" 2 Implementer 2

private def owesReview (f : Effect) : Bool :=
  f.kind == EffectOweTask && f.owe.task == "a" && f.owe.place == 1 && f.owe.role == Reviewer

/-- The role scan chooses the serial task, but the entry reloads the first task of that duplicate id. -/
theorem witness :
    retryJudge (input "a") ev.«at» ev.retry = .enter 1 false "retry" ∧
    (input "a").tasks[1]? = some selected ∧ grouped selected = false ∧
    ¬ ((input "a").tasks.map (·.id)).Nodup ∧
    (step (input "a") ev).2.any stops = true ∧ (step (input "a") ev).2.any moots = true := by
  decide +kernel

/-- Renaming only the first task lets the same retry enter the selected reviewer without a run-end withdrawal. -/
theorem control :
    retryJudge (input "b") ev.«at» ev.retry = .enter 1 false "retry" ∧
    ((input "b").tasks.map (·.id)).Nodup ∧
    (step (input "b") ev).2.any stops = false ∧ (step (input "b") ev).2.any moots = false ∧
    (step (input "b") ev).2.any owesReview = true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.DuplicateIdRetry.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness
/-- info: 'Workflow.Witnesses.DuplicateIdRetry.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Witnesses.DuplicateIdRetry

namespace Workflow.Witnesses.DuplicateIdBackward

private def sibling (id : String) : Task :=
  { (default : Task) with
    id, «at» := 1, state := TaskRunning, line := [
      { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
      { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", together := true }] }

private def selected : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning, line := [
      { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
      { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }

private def old : OpenRun :=
  { (default : OpenRun) with task := "a", place := 2, role := Implementer, claim := "i", entry := 2, generation := 3 }

private def input (id : String) : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 5,
    tasks := [sibling id, selected], openRuns := [old], owed := [
      { (default : Owed) with task := "a", place := 2, role := Implementer, claim := "i", entry := 2, effect := 4 }] }

private def ev := NewBackward 200 { (default : Backward) with role := Merger, to := Planning, returnTo := 1 }

private def stops (f : Effect) : Bool :=
  f.kind == EffectEndStep && f.step.result == ResultStopped && namesRun f.step old &&
    f.step.generation == old.generation && f.step.claim == old.claim

private def moots (f : Effect) : Bool :=
  f.kind == EffectMoot && f.moot.kind == ObligationStep && f.moot.by_ == Core.RunEnd && f.moot.episode == 4 &&
    f.moot.subject == subjectOf "L-7" "a" 2 Implementer 2

private def owesPlanning (f : Effect) : Bool :=
  f.kind == EffectOweTask && f.owe.task == "a" && f.owe.place == 1 && f.owe.role == Planner

theorem witness :
    backwardJudge (input "a") ev.backward = .applied 1 1 ∧
    (input "a").tasks[1]? = some selected ∧ grouped (memberView selected 1) = false ∧
    ¬ ((input "a").tasks.map (·.id)).Nodup ∧
    (step (input "a") ev).2.any stops = true ∧ (step (input "a") ev).2.any moots = true := by
  decide +kernel

theorem control :
    backwardJudge (input "b") ev.backward = .applied 1 1 ∧
    ((input "b").tasks.map (·.id)).Nodup ∧
    (step (input "b") ev).2.any stops = false ∧ (step (input "b") ev).2.any moots = false ∧
    (step (input "b") ev).2.any owesPlanning = true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.DuplicateIdBackward.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness
/-- info: 'Workflow.Witnesses.DuplicateIdBackward.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Witnesses.DuplicateIdBackward
