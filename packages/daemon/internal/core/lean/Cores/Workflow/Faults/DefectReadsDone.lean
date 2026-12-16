import Cores.Workflow.Rows.ReportPath
import Cores.Workflow.Faults.HeadFailedIgnored

/-!
# Row 1a's examples, and the planted fault: a done input counts as merged (the rule before 1a)

Before row 1a, a failed step of a task that implements nothing recorded a defect where each input it failed was done
(`isDone`), whether or not the input merges on its own. An input done with no merge of its own reaches main only
through the task that read it, so its failure must send it back, not record a defect. `returnWorkReadsDone` is the
copy's `returnWork` with that reading, and `refutes` shows that `ReportPathRule` does not hold of it. The examples run
the copy's `step` on a tester's fail report for each kind of input.
-/

namespace Workflow.Faults.DefectReadsDone

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Rows.FailedFix Workflow.Rows.HeadFailed
  Workflow.Rows.ReportPath Workflow.Faults.HeadFailedIgnored

/-- The copy's `defectOf`, but each failed input counts as merged where it is done. -/
def defectOfReadsDone (s : State) (t : Task) (returnTo : Int64) : String × Bool := Id.run do
  let (step, ok) := stepAt t t.«at»
  if implements t || !ok || !step.attests then
    return ("", false)
  let summary := (rowAt s.rows t.id t.«at» step.role).summary
  if (attestedInputs s t t.«at»).length == 0 then
    return (noInputDefectWords s.issue t.id t.«at» step.role summary, returnTo == 0)
  let (entry, _) := entryRun s.runs t.id t.«at» step.role
  let failed := failedInputs s t t.«at» entry.entry
  for id in failed do
    let (input, found) := taskOf s.tasks id
    if !found || !isDone input then
      return ("", false)
  return (doneInputsDefectWords s.issue t.id t.«at» step.role summary failed, failed.length > 0)

/-- The copy's `returnWork`, reading `defectOfReadsDone`. -/
def returnWorkReadsDone (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (round : Bool) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let (why, isDefect) := defectOfReadsDone st.s (st.s.tasks.getD ti default) returnTo
  if isDefect then
    let t := st.s.tasks.getD ti default
    let st := (emit st { (default : Effect) with
      kind := EffectRecordDefect, defect := { task := t.id, place := t.«at», why } }).2
    return moveOn st ti carried ended { worked with result := ResultFailed }
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (returned, st) := returnAttested st ti carried round
  if returned then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let (target, counts) := returnPlace t returnTo
  if target == 0 then
    return st
  t := { t with wait := "" }
  let worked := { worked with result := ResultFailed, returnedTo := target }
  let «from» := t.«at»
  t := { t with «at» := target, pass := t.pass + 1 }
  let mut tells : List Effect := []
  if round || counts then
    let (counted, told) := countRound st.s t st.s.pullRequest «from»
    t := counted
    tells := told
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enter st t true carried reason ended
  for e in tells do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- `f`'s tester failed `a` in its run's entry and `f`'s join attempt, as a tester's fail report keeps it. -/
def failsAKept : Attestation :=
  { task := "a", attester := "f", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "f1",
    verdict := VerdictFail, report := "" }

/-- Input `a` done with no merge of its own; `f`'s tester failed it. -/
def throughFFailed : Stepping :=
  { s := { integration aThroughF with evidence := [failsAKept] }, effects := [], «at» := 200 }

/-- The rule before 1a records a defect where `a`, done but merged only through `f`, must return. -/
theorem refutes : ¬ ReportPathRule returnWorkReadsDone := by
  intro h
  have hc : Contract throughFFailed.s := by unfold Contract ImplementsAtSteps; decide
  have hb := ((h throughFFailed 1 default "" false default default hc (by decide)).2 (by decide)).1
  exact absurd hb (by decide)

/-- Reachable: a tester's fail report on `f` names `a`, done with no merge of its own; `a` returns to its implementer,
running and counted, its start owed, and no defect is recorded. -/
theorem through_f_input_returns :
    let out := step (integration aThroughF) (NewReport 200 failsA)
    (out.1.tasks.getD 0 default).state = TaskRunning ∧ (out.1.tasks.getD 0 default).«at» = 1 ∧
      (out.1.tasks.getD 0 default).pass = 1 ∧ (out.1.tasks.getD 0 default).rounds = 1 ∧
      countDefects out.2 = 0 ∧ 0 < countStarts "a" out.2 := by
  decide

/-- Reachable: the same report where `a` is on main records exactly one defect, at `f`'s tester, and `a` stays done. -/
theorem on_main_one_defect :
    let out := step (integration aOnMain) (NewReport 200 failsA)
    countDefects out.2 = 1 ∧
      out.2.any (fun e => e.kind == EffectRecordDefect && e.defect.task == "f" && e.defect.place == 1) ∧
      out.1.tasks.getD 0 default = aOnMain := by
  decide

/-- info: 'Workflow.Faults.DefectReadsDone.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.DefectReadsDone.through_f_input_returns' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms through_f_input_returns
/--
info: 'Workflow.Faults.DefectReadsDone.on_main_one_defect' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms on_main_one_defect

end Workflow.Faults.DefectReadsDone
