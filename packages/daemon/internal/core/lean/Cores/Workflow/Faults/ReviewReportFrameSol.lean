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

theorem overfinish_report_rule : ReportPathRule overFinish := by
  intro st ti c reason round ended worked hc ha
  constructor
  · intro hne hall
    have hcase : DefectCase st ti := ⟨hne, hall⟩
    have heq : overFinish st ti 0 c reason round ended worked = after st ti := by
      unfold overFinish
      rw [ite_eq_left hcase]
    rw [heq]
    refine ⟨⟨[recorded st ti, spam st], after_effects st ti, ?_, recorded st ti, by simp, rfl, rfl⟩, ?_, ?_, ?_⟩
    · simp [recorded, spam, isDefect, EffectRecordDefect, EffectTell]
    · rw [after_tasks]
      simp
    · intro j hj
      rw [after_get]
      exact promote_frame _
    · intro i hi
      exact after_starts st ti i
  · intro hnot
    have hcase : ¬ DefectCase st ti := fun h => hnot h.2
    have heq : overFinish st ti 0 c reason round ended worked = returnWork st ti 0 c reason round ended worked := by
      unfold overFinish
      rw [ite_eq_right hcase]
    rw [heq]
    exact (report_path_rule st ti c reason round ended worked hc ha).2 hnot

theorem overfinish_defect_frame : DefectFrame overFinish := by
  intro st ti c reason round ended worked hc ha T failed out hne hall hended hworked
  have hcase : DefectCase st ti := ⟨hne, hall⟩
  have heq : out = after st ti := by
    unfold out overFinish
    rw [ite_eq_left hcase]
  rw [heq]
  refine ⟨?_, ?_, ?_, rfl, rfl, ⟨[recorded st ti, spam st], after_effects st ti, ?_⟩, ?_⟩
  · rw [after_tasks]
    simp
  · intro j hj hrun
    rw [after_get]
    exact promote_running _ hrun
  · intro j hj
    rw [after_get]
    exact ⟨promote_key _, promote_frame _⟩
  · intro e he n hn hne'
    simp only [List.mem_cons, List.not_mem_nil, or_false] at he
    rcases he with rfl | rfl
    · have hnamed : named (recorded st ti) = some T.id := record_defect_named st T st.s
      rw [hnamed] at hn
      exact False.elim (hne' (Option.some.inj hn).symm)
    · exact Or.inl rfl
  · intro i hi
    exact after_starts st ti i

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

#print axioms overfinish_report_rule
#print axioms overfinish_defect_frame
#print axioms unearned_finish_and_unrelated_tell

end Workflow.Faults.ReviewReportFrameSol
