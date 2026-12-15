import Cores.Workflow.Faults.DefectReadsDone

/-! Report path (b) leaves returned-input holds, dependencies and start identity free. -/
namespace Workflow.Faults.ReviewReportInputSol

open Workflow Workflow.Rows Workflow.Rows.ReportPath

abbrev fixture := Workflow.Faults.DefectReadsDone.throughFFailed

def wrongEffect (e : Effect) : Effect :=
  if e.kind == EffectOweTask then { e with owe := { e.owe with place := 99, role := "wrong-role", claim := "wrong-claim" } } else e

def modify (out : Stepping) : Stepping :=
  { out with s.tasks := putTask out.s.tasks 0 { out.s.tasks.getD 0 default with state := TaskAwaitingChildren, wait := WaitAgent, needs := ["unrelated"] }, effects := out.effects.map wrongEffect }

noncomputable def badInput : Workflow.Rows.FailedFix.ReturnFn := by
  classical
  exact fun st ti rt c reason round ended worked =>
    if st = fixture ∧ ti = 1 then modify (returnWork st ti rt c reason round ended worked) else returnWork st ti rt c reason round ended worked

theorem selected (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice) (worked : StepRecord) :
    badInput fixture 1 rt c reason round ended worked = modify (returnWork fixture 1 rt c reason round ended worked) := by
  classical
  simp [badInput]

theorem other_case (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord) (h : ¬ (st = fixture ∧ ti = 1)) :
    badInput st ti rt c reason round ended worked = returnWork st ti rt c reason round ended worked := by
  classical
  unfold badInput
  rw [ite_eq_right h]

theorem wrong_start (i : String) (e : Effect) : isStart i (wrongEffect e) = isStart i e := by
  unfold wrongEffect
  split <;> rfl

theorem wrong_kind (e : Effect) : (wrongEffect e).kind = e.kind := by
  unfold wrongEffect
  split <;> rfl

theorem modified_starts (out : Stepping) (i : String) : starts i (modify out) = starts i out := by
  unfold modify starts count
  rw [List.countP_map]
  congr 1
  funext e
  exact wrong_start i e

theorem modified_defects (out : Stepping) : defects (modify out) = defects out := by
  unfold modify defects count
  rw [List.countP_map]
  congr 1
  funext e
  exact congrArg (fun k => k == EffectRecordDefect) (wrong_kind e)

theorem modified_length (out : Stepping) : (modify out).s.tasks.length = out.s.tasks.length := by
  simp [modify, putTask]

theorem modified_ne (out : Stepping) (j : Nat) (h : j ≠ 0) :
    (modify out).s.tasks.getD j default = out.s.tasks.getD j default :=
  Workflow.Rows.HeadFailed.putTask_getD_ne h

theorem modified_self (out : Stepping) (h : 0 < out.s.tasks.length) :
    (modify out).s.tasks.getD 0 default =
      { out.s.tasks.getD 0 default with state := TaskAwaitingChildren, wait := WaitAgent, needs := ["unrelated"] } :=
  Workflow.Rows.HeadFailed.putTask_getD_self h

theorem modified_returned (out : Stepping) (h0 : 0 < out.s.tasks.length) (counts : Bool) (x : Task)
    (h : Returned counts x (out.s.tasks.getD 0 default)) :
    Returned counts x ((modify out).s.tasks.getD 0 default) := by
  rw [modified_self out h0]
  exact h

theorem modified_entered (out : Stepping) (h0 : 0 < out.s.tasks.length) (x : Task)
    (h : InputEntered x (out.s.tasks.getD 0 default)) :
    InputEntered x ((modify out).s.tasks.getD 0 default) := by
  rw [modified_self out h0]
  exact ⟨h.1, Or.inr rfl, Or.inr rfl⟩

theorem bad_input_report_rule : ReportPathRule badInput := by
  intro st ti c reason round ended worked hc ha
  classical
  by_cases h : st = fixture ∧ ti = 1
  · obtain ⟨rfl, rfl⟩ := h
    rw [selected]
    have hnot : ¬ ∀ x ∈ failedOf fixture.s (fixture.s.tasks.getD 1 default),
        Workflow.Rows.HeadFailed.OnMain (taskOf fixture.s.tasks x).1 := by decide
    constructor
    · intro _ hall
      exact False.elim (hnot hall)
    · intro hn
      obtain ⟨hd, hlen, ht, hf⟩ := (report_path_rule fixture 1 c reason round ended worked hc ha).2 hn
      let out := returnWork fixture 1 0 c reason round ended worked
      have hlenOut : out.s.tasks.length = fixture.s.tasks.length := hlen
      have h0 : 0 < out.s.tasks.length := by rw [hlenOut]; decide
      refine ⟨(modified_defects out).trans hd, (modified_length out).trans hlenOut,
        (modified_ne out 1 (by decide)).trans ht, ?_⟩
      · intro j hlt hne
        by_cases hz : j = 0
        · subst j
          have hold := hf 0 (by decide) (by decide)
          constructor
          · intro hg
            obtain ⟨hr, he, hs⟩ := hold.1 hg
            exact ⟨modified_returned out h0 _ _ hr, modified_entered out h0 _ he,
              Nat.lt_of_lt_of_le hs (Nat.le_of_eq ((modified_starts out _).symm))⟩
          · intro hng
            exact False.elim (hng (by decide))
        · have hlt3 : j < 3 := hlt
          have hne1 : j ≠ 1 := hne
          have hj : j = 2 := by omega
          subst j
          have hold := hf 2 (by decide) (by decide)
          constructor
          · intro hg
            have hng : ¬ Goes (failedOf fixture.s (fixture.s.tasks.getD 1 default))
                (fixture.s.tasks.getD 2 default) := by decide
            exact False.elim (hng hg)
          · intro hng
            exact (modified_ne out 2 (by decide)).trans (hold.2 hng)
  · rw [other_case st ti 0 c reason round ended worked h]
    exact report_path_rule st ti c reason round ended worked hc ha

theorem bad_input_defect_frame : DefectFrame badInput := by
  intro st ti c reason round ended worked hc ha
  classical
  by_cases h : st = fixture ∧ ti = 1
  · obtain ⟨rfl, rfl⟩ := h
    have hnot : ¬ ∀ x ∈ failedOf fixture.s (fixture.s.tasks.getD 1 default),
        Workflow.Rows.HeadFailed.OnMain (taskOf fixture.s.tasks x).1 := by decide
    exact fun _ hall _ _ => False.elim (hnot hall)
  · rw [other_case st ti 0 c reason round ended worked h]
    exact defect_frame st ti c reason round ended worked hc ha

theorem arbitrary_input_wait_and_start :
    let out := badInput fixture 1 0 default "" false default default
    (out.s.tasks.getD 0 default).state = TaskAwaitingChildren ∧
    (out.s.tasks.getD 0 default).wait = WaitAgent ∧
    (out.s.tasks.getD 0 default).needs = ["unrelated"] ∧
    out.effects.any (fun e => e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) = false ∧
    out.effects.any (fun e => e.kind == EffectOweTask && e.owe.task == "a" && e.owe.place == 99) = true := by
  rw [selected]
  decide

#print axioms bad_input_report_rule
#print axioms bad_input_defect_frame
#print axioms arbitrary_input_wait_and_start

end Workflow.Faults.ReviewReportInputSol
