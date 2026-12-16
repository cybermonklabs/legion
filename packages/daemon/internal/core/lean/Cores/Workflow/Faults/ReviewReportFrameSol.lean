import Cores.Workflow.Rows.ReportPath

/-! A no-running-task frame is not an exact finishAttested outcome. -/
namespace Workflow.Faults.ReviewReportFrameSol

open Workflow Workflow.Rows Workflow.Rows.ReportPath

/-- Wrong: every passed task is finished, without checking any attestation predicate. -/
def promote (t : Task) : Task :=
  if t.state == TaskPassed then { t with state := TaskDone, wait := "" } else t

theorem promote_frame (t : Task) : DoneOrSame t (promote t) := by
  unfold promote
  split
  · rename_i h
    exact Or.inr ⟨by simpa using h, rfl⟩
  · exact Or.inl rfl

theorem promote_key (t : Task) : key (promote t) = key t := by
  unfold promote
  split <;> rfl

theorem promote_running (t : Task) (h : t.state = TaskRunning) : promote t = t := by
  simp [promote, h, TaskRunning, TaskPassed]

theorem promoted_get (l : List Task) (j : Nat) : (l.map promote).getD j default = promote (l.getD j default) := by
  simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
  cases l[j]? with
  | none => simp only [Option.map_none, Option.getD_none]; rfl
  | some t => simp only [Option.map_some, Option.getD_some]

def recorded (st : Stepping) (ti : Nat) : Effect :=
  { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectRecordDefect, defect := defectFor st.s (st.s.tasks.getD ti default) }

def spam (st : Stepping) : Effect :=
  { (default : Effect) with id := st.s.lastEffect + 1 + 1, kind := EffectTell, tell := { claim := "LEG-7/implementer", role := Implementer, task := "d", why := "Unrelated notification." } }

def after (st : Stepping) (ti : Nat) : Stepping :=
  let base := { st with s.tasks := st.s.tasks.map promote }
  let out := (emit base (recorded st ti)).2
  (emit out (spam st)).2

theorem after_effects (st : Stepping) (ti : Nat) : (after st ti).effects = st.effects ++ [recorded st ti, spam st] := by
  simp [after, emit, recorded, spam, List.append_assoc]

theorem after_tasks (st : Stepping) (ti : Nat) : (after st ti).s.tasks = st.s.tasks.map promote := rfl

theorem after_get (st : Stepping) (ti j : Nat) :
    (after st ti).s.tasks.getD j default = promote (st.s.tasks.getD j default) := by
  rw [after_tasks, promoted_get]

theorem after_starts (st : Stepping) (ti : Nat) (i : String) : starts i (after st ti) = starts i st := by
  simp [starts, count, after_effects, recorded, spam, isStart, EffectRecordDefect, EffectTell,
    EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

def DefectCase (st : Stepping) (ti : Nat) : Prop :=
  failedOf st.s (st.s.tasks.getD ti default) ≠ [] ∧
  ∀ x ∈ failedOf st.s (st.s.tasks.getD ti default), Workflow.Rows.HeadFailed.OnMain (taskOf st.s.tasks x).1

instance (st : Stepping) (ti : Nat) : Decidable (DefectCase st ti) := by
  unfold DefectCase
  infer_instance

def overFinish : Workflow.Rows.FailedFix.ReturnFn := fun st ti rt c reason round ended worked =>
  if DefectCase st ti then after st ti else returnWork st ti rt c reason round ended worked

def passX : Attestation := { failA with task := "x", sourceHead := "x1", verdict := VerdictPass }
def reportedF : Row :=
  { (default : Row) with task := "f", place := 1, role := Tester, claim := "LEG-7/tester", commit := "f1", verdict := VerdictFail, summary := "a breaks", report := "{}", completed := 200, failedTasks := ["a"] }
def fixture : Stepping :=
  { s := { gateIssue with evidence := [failA, passX], rows := [reportedF] }, effects := [], «at» := 200 }

theorem valid_defect_fixture : Contract fixture.s ∧ Attesting fixture.s 2 ∧ DefectCase fixture 2 := by
  unfold Contract ImplementsAtSteps Attesting DefectCase
  decide

theorem unearned_finish_and_unrelated_tell :
    let good := returnWork fixture 2 0 default "" false fEnded fWorked
    let bad := overFinish fixture 2 0 default "" false fEnded fWorked
    (good.s.tasks.getD 1 default).state = TaskPassed ∧
    (bad.s.tasks.getD 1 default).state = TaskDone ∧
    bad.effects.any (fun e => e.kind == EffectTell && e.tell.why == "Unrelated notification.") = true ∧
    bad.effects.any (fun e => e.kind == EffectEndStep) = false := by
  decide

#print axioms unearned_finish_and_unrelated_tell

end Workflow.Faults.ReviewReportFrameSol
