import Cores.Workflow.Rows.PlanContract
import Cores.Workflow.Rows.EnterFields
import Cores.Workflow.Rows.RunEnd

/-!
# The arms of a current `head_failed`, field by field

What the review of rule 2 (H2, H3) asked the arms to state beyond `head_failed_rule`: the returned task's
state, wait and cleared passed head; the cancelled task's fields, the one defect and the one cancel with the
same `{Task, Place, Why}`; and the `end_step` of the task's open run, named whole, as the last effect.
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

theorem countRound_fields (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    (countRound s t pr p).1.passedHead = t.passedHead ∧ (countRound s t pr p).1.state = t.state ∧
      (countRound s t pr p).1.wait = t.wait := by
  unfold countRound
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl⟩

/-- In the arm of a task that implements, the task returned stands running or waiting on its children, with
no wait or the agent's wait, and its passed head cleared. -/
theorem impl_fields (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : PlanContract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = true) :
    let T' := (branches s at_ hf).1.tasks.getD (taskIndex s.tasks hf.task).1 default
    T'.passedHead = "" ∧ (T'.state = TaskRunning ∨ T'.state = TaskAwaitingChildren) ∧
      (T'.wait = "" ∨ T'.wait = WaitAgent) := by
  simp only []
  obtain ⟨⟨hnd, hsteps, hN⟩, hfirst⟩ := hc
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  have hret := returnsToStep_of_contract _ (hsteps _ hTmem) (hfirst _ hTmem) himp (hN _ hTmem) h.2.2.2.2.2
  obtain ⟨hPt, -, -⟩ := prefixOf_spec s at_ (named s hf)
  generalize hTdef : named s hf = T at himp hret hTmem hPt ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf.head hf.kind
  let target := (returnPlace T 0).1
  let again := target == T.«at»
  let T1 : Task := { T with «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
                            reruns := if again = true then T.reruns + 1 else 0 }
  let ct := countRound P.s T1 (ownPull T) T.«at»
  obtain ⟨hcid, hcat, -, -, hcline⟩ := countRound_key P.s T1 (ownPull T) T.«at»
  obtain ⟨hcp, hcs, hcw⟩ := countRound_fields P.s T1 (ownPull T) T.«at»
  let E := enter { P with s.tasks := putTask P.s.tasks ti ct.1 } ct.1 true default why default
  let L := rerunTail E P.effects.length T.id ct.1 again ct.2
  let R := endFailedRun L (openRunOf s T) target
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, ↓reduceIte]
    exact implCode_eq P ti ct.1 ct.2 again T.id why (openRunOf s T) target
  rw [hout]
  have hs : stepAt ct.1 ct.1.«at» = stepAt T target := by
    rw [hcat, stepAt_congr hcline]; exact stepAt_congr rfl _
  obtain ⟨-, hr, hm⟩ := target_phases T (hsteps T hTmem) (hN T hTmem) hret
  have hkl : ti < (putTask P.s.tasks ti ct.1).length := by
    show ti < (putTask (prefixOf s at_ T).s.tasks ti ct.1).length
    rw [putTask, List.length_set, hPt]; exact hti
  have hids : (putTask P.s.tasks ti ct.1).map (·.id) = P.s.tasks.map (·.id) := ids_put (by
    show ((prefixOf s at_ T).s.tasks.getD ti default).id = ct.1.id
    rw [hPt, hcid, hTti])
  have hkk : (taskIndex (putTask P.s.tasks ti ct.1) ct.1.id).1 = ti := by
    rw [taskIndex_of_ids _ hids, hcid]
    show (taskIndex (prefixOf s at_ T).s.tasks T.id).1 = ti
    rw [hPt, ← hTti, hTid, htidef]
  have hget : (putTask P.s.tasks ti ct.1).getD ti default = ct.1 := putTask_getD_same (by rw [hPt] at *; simpa [putTask] using hkl)
  have hent := enter_fields { P with s.tasks := putTask P.s.tasks ti ct.1 } ct.1 true default why default ti hkk hkl hget
    (by rw [hs]; exact hr) (by rw [hs]; exact hm)
  have hRt : R.s.tasks = E.s.tasks := by
    show (endFailedRun L _ _).s.tasks = _
    rw [(endFailedRun_spec L _ _).1]
    exact rerunTail_tasks _ _ _ _ _ _
  rw [hRt]
  obtain ⟨hp, hst, hw⟩ := hent
  refine ⟨hp.trans (hcp.trans rfl), ?_, ?_⟩
  · rcases hst with h1 | h1
    · exact Or.inl (h1.trans (hcs.trans rfl))
    · exact Or.inr h1
  · rcases hw with h1 | h1
    · exact Or.inl (h1.trans (hcw.trans rfl))
    · exact Or.inr h1

/-- The `end_step` effect of id `i` recording `r`. -/
def endEffect (i : Core.EffectID) (r : StepRecord) : Effect := { (default : Effect) with id := i, kind := EffectEndStep, step := r }

/-- Where the task runs its step with no wait and a run of it stands, a current `head_failed` ends that run:
the step's last effect is its `end_step`, failed, returning to the task's first implementation step where
it implements, and to no step otherwise. -/
theorem end_last (s : State) (at_ : Core.Time) (hf : HeadFailed) (hrun : HasOpenRun s (named s hf)) :
    ∃ i, (branches s at_ hf).2.getLast? = some (endEffect i (endOf s (named s hf)
        (if implements (named s hf) = true then (returnPlace (named s hf) 0).1 else 0))) := by
  generalize hTdef : named s hf = T at hrun ⊢
  have hTti : s.tasks.getD (taskIndex s.tasks hf.task).1 default = T := hTdef
  unfold branches
  simp only [hTti]
  by_cases himp : implements T = true
  · obtain ⟨r, hr, hre⟩ := openRunOf_some s T hrun (returnPlace T 0).1
    simp only [himp, ↓reduceIte, hr, implCode_eq]
    exact ⟨_, (endFailedRun_last _ r _).trans (by rw [← hre]; rfl)⟩
  · obtain ⟨r, hr, hre⟩ := openRunOf_some s T hrun 0
    have himp' : implements T = false := by simpa using himp
    simp only [himp', Bool.false_eq_true, ↓reduceIte, hr]
    split
    · exact ⟨_, (endFailedRun_last _ r _).trans (by rw [← hre]; rfl)⟩
    · exact ⟨_, (endFailedRun_last _ r _).trans (by rw [← hre]; rfl)⟩

/-- The defect a cancel records and names, by the rule's words. -/
def cancelDefect (s : State) (hf : HeadFailed) : Defect :=
  { task := (named s hf).id, place := (named s hf).«at»,
    why := headFailedDefectWords s.issue (named s hf).id hf.head hf.kind }

/-- The cancel arm, whole: one `record_defect` and one `cancel_task`, both naming the same defect; the task
cancelled with no wait, no passed head and no join. -/
theorem cancel_whole (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    let out := branches s at_ hf
    let T' := out.1.tasks.getD (taskIndex s.tasks hf.task).1 default
    (∃ e ∈ out.2, e.kind = EffectRecordDefect ∧ e.defect = cancelDefect s hf) ∧
    (∃ e ∈ out.2, e.kind = EffectCancelTask ∧ e.defect = cancelDefect s hf) ∧
    out.2.countP (fun e => e.kind == EffectCancelTask) = 1 ∧
    T'.state = TaskCancelled ∧ T'.wait = "" ∧ T'.passedHead = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] := by
  simp only []
  obtain ⟨hti, -⟩ := taskIndex_mem h.1
  obtain ⟨hPt, -, -⟩ := prefixOf_spec s at_ (named s hf)
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = true :=
    List.all_eq_true.mpr hall
  unfold cancelDefect
  generalize hTdef : named s hf = T at himp hallb hPt ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let d : Defect := { task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf.head hf.kind }
  let de : Effect := { (default : Effect) with kind := EffectRecordDefect, defect := d }
  let P1 := (emit P de).2
  let cancelled := { T with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
  let ce : Effect := { (default : Effect) with kind := EffectCancelTask, defect := d }
  let P2 := (emit { P1 with s.tasks := putTask P1.s.tasks ti cancelled } ce).2
  let R := endFailedRun P2 (openRunOf s T) 0
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, hallb, Bool.false_eq_true, ↓reduceIte]
    rfl
  rw [hout]
  obtain ⟨hEt, -, -⟩ := endFailedRun_spec P2 (openRunOf s T) 0
  have hP2t : P2.s.tasks = putTask s.tasks ti cancelled := by
    show putTask P.s.tasks ti cancelled = _
    rw [hPt]
  have hT' : R.s.tasks.getD ti default = cancelled := by rw [hEt, hP2t, putTask_getD_self hti]
  have hP2e : P2.effects = P.effects ++ [{ de with id := P.s.lastEffect + 1 }, { ce with id := P1.s.lastEffect + 1 }] := by
    simp [P2, P1, emit]
  have hRe : R.effects = P2.effects ∨ ∃ x, R.effects = P2.effects ++ [x] ∧ x.kind = EffectEndStep := by
    show (endFailedRun P2 (openRunOf s T) 0).effects = P2.effects ∨
      ∃ x, (endFailedRun P2 (openRunOf s T) 0).effects = P2.effects ++ [x] ∧ x.kind = EffectEndStep
    cases openRunOf s T with
    | none => exact Or.inl rfl
    | some r => exact Or.inr ⟨endEffect (P2.s.lastEffect + 1) { r with returnedTo := 0 }, rfl, rfl⟩
  have hPc : P.effects.countP (fun e => e.kind == EffectCancelTask) = 0 := by
    have hmo := count_mootOwed (fun e => e.kind == EffectCancelTask)
      (fun e h => by simp [h, EffectMoot, EffectCancelTask]) { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id)
      Core.EntrySuperseded
    have hfo := count_forget (fun e => e.kind == EffectCancelTask)
      (mootOwed { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id) Core.EntrySuperseded) T.id
    simp only [count] at hmo hfo
    show (forgetRunningAgent _ T.id).effects.countP _ = 0
    rw [hfo, hmo]
    rfl
  refine ⟨⟨{ de with id := P.s.lastEffect + 1 }, ?_, rfl, rfl⟩, ⟨{ ce with id := P1.s.lastEffect + 1 }, ?_, rfl, rfl⟩,
    ?_, by rw [hT'], by rw [hT'], by rw [hT'], by rw [hT'], by rw [hT']⟩
  · rcases hRe with he | ⟨x, he, -⟩ <;> rw [he] <;> simp [hP2e]
  · rcases hRe with he | ⟨x, he, -⟩ <;> rw [he] <;> simp [hP2e]
  · have hdc : (de.kind == EffectCancelTask) = false := by simp [de, EffectRecordDefect, EffectCancelTask]
    have hcc : (ce.kind == EffectCancelTask) = true := by simp [ce]
    rcases hRe with he | ⟨x, he, hx⟩
    · rw [he, hP2e]
      simp only [List.countP_append, hPc, List.countP_cons, List.countP_nil]
      simp [hdc, hcc]
    · rw [he, hP2e]
      have hxc : (x.kind == EffectCancelTask) = false := by rw [hx]; decide
      simp only [List.countP_append, hPc, List.countP_cons, List.countP_nil]
      simp [hdc, hcc, hxc]

end Workflow.Rows.HeadFailed
