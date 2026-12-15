import Cores.Workflow.Rows.HeadFailedArms
import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Rows.ChangeGuard

/-!
# Row 1, whole: a failed head, with every field the rule names

The second review (`Faults/ReviewHeadFailedSol.lean`) built step functions that meet `HeadFailedRule` while
owing a start with the wrong fields or twice, leaving the implementing task passed with its old head, ending
no run, or reading `ReturnsToStep` as a hypothesis. `HeadFailedWhole` states, under the plan's contract
(`PlanContract`, which now carries `ImplFirst` from `plan/validate.go:930-940`):

- a stale head changes nothing;
- the task's open run, if it has one, ends: the last effect is its `end_step`, named whole (`endOf`);
- a task that implements returns to its first implementation step: one counted return, its passed head
  cleared, running or waiting on its children, no wait or the agent's wait; exactly one start of it and none
  of any other task, carrying the rule's spec, each followed by its obligation; no defect, no other task
  changed;
- a task whose every input is on main: one `record_defect` and one `cancel_task`, both naming the same
  `{Task, Place, Why}`; the task cancelled with no wait, no passed head and no join; no start owed;
- otherwise each input that merges only through the task returns, counted, running or waiting on its children;
  the task waits passed with its join cleared; no defect.

`head_failed_whole` proves it of the copy's `step`.
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows Workflow.Rows.ReturnRule

set_option linter.unusedSimpArgs false

theorem specOf_congr {s1 s2 : State} {t1 t2 : Task} (c : Handoff) (reason : String) (hr : s1.runs = s2.runs)
    (he : s1.entries = s2.entries) (hi : t1.id = t2.id) (ha : t1.«at» = t2.«at») (hl : t1.line = t2.line) :
    specOf s1 t1 c reason = specOf s2 t2 c reason := by
  unfold specOf nextEntry
  rw [hr, he, hi, ha, stepAt_congr hl]

theorem wrong_le_starts (sp : StartSpec) (st : Stepping) : count (wrongStart sp) st ≤ starts sp.task st := by
  unfold count starts
  apply List.countP_mono_left
  intro e _ h
  simp only [wrongStart, Bool.and_eq_true] at h
  exact h.1

theorem opensAfter_nil : OpensAfter [] := fun k e h => by simp at h

theorem prefix_opens (s : State) (at_ : Core.Time) (T : Task) : OpensAfter (prefixOf s at_ T).effects :=
  opensAfter_forget _ _ (opensAfter_mootOwed _ _ _ opensAfter_nil)

theorem prefix_runs (s : State) (at_ : Core.Time) (T : Task) :
    (prefixOf s at_ T).s.runs = s.runs ∧ (prefixOf s at_ T).s.entries = s.entries := by
  obtain ⟨h1, h2⟩ := forget_runs (mootOwed { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id)
    Core.EntrySuperseded) T.id
  obtain ⟨h3, h4⟩ := mootOwed_runs { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id) Core.EntrySuperseded
  exact ⟨h1.trans h3, h2.trans h4⟩

/-- The start the implementing arm owes, by the rule: one of the task, none of another, carrying the spec of
its return to its first implementation step, each followed by its obligation. -/
theorem impl_start (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : PlanContract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = true) :
    let out := branches s at_ hf
    let T := named s hf
    let why := headFailedWords s.issue T.id hf.head hf.kind
    (∀ i, countStarts i out.2 = one T.id i) ∧
    out.2.countP (wrongStart (specOf s { T with «at» := (returnPlace T 0).1 } default why)) = 0 ∧
    OpensAfter out.2 := by
  simp only []
  obtain ⟨⟨hnd, hsteps, hN⟩, hfirst⟩ := hc
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  have hret := returnsToStep_of_contract _ (hsteps _ hTmem) (hfirst _ hTmem) himp (hN _ hTmem) h.2.2.2.2.2
  obtain ⟨hPt, -, hPs⟩ := prefixOf_spec s at_ (named s hf)
  have hPo := prefix_opens s at_ (named s hf)
  obtain ⟨hPr, hPe⟩ := prefix_runs s at_ (named s hf)
  generalize hTdef : named s hf = T at himp hret hTmem hPt hPs hPo hPr hPe ⊢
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
  have hq : Quiet ct.2 := countRound_tells P.s T1 (ownPull T) T.«at»
  let st1 : Stepping := { P with s.tasks := putTask P.s.tasks ti ct.1 }
  let E := enter st1 ct.1 true default why default
  let L := rerunTail E P.effects.length T.id ct.1 again ct.2
  let R := endFailedRun L (openRunOf s T) target
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, ↓reduceIte]
    exact implCode_eq P ti ct.1 ct.2 again T.id why (openRunOf s T) target
  rw [hout]
  have hs : stepAt ct.1 ct.1.«at» = stepAt T target := by
    rw [hcat, stepAt_congr hcline]; try exact stepAt_congr rfl _
  obtain ⟨ha, hr, hm⟩ := target_phases T (hsteps T hTmem) (hN T hTmem) hret
  have hids : st1.s.tasks.map (·.id) = P.s.tasks.map (·.id) := ids_put (by
    show ((prefixOf s at_ T).s.tasks.getD ti default).id = ct.1.id
    rw [hPt, hcid, hTti])
  have hkk : (taskIndex st1.s.tasks ct.1.id).1 = ti := by
    rw [taskIndex_of_ids _ hids, hcid]
    show (taskIndex (prefixOf s at_ T).s.tasks T.id).1 = ti
    rw [hPt, ← hTti, hTid, htidef]
  have hget : st1.s.tasks.getD ti default = ct.1 := by
    show (putTask (prefixOf s at_ T).s.tasks ti ct.1).getD ti default = ct.1
    rw [hPt]; exact putTask_getD_self hti
  have hk : key ct.1 = key (st1.s.tasks.getD (taskIndex st1.s.tasks ct.1.id).1 default) := by rw [hkk, hget]
  have ha' : (stepAt ct.1 ct.1.«at»).1.phase ≠ Accepting := by rw [hs]; exact ha
  have hr' : (stepAt ct.1 ct.1.«at»).1.phase ≠ Retro := by rw [hs]; exact hr
  have hm' : (stepAt ct.1 ct.1.«at»).1.phase ≠ Merging := by rw [hs]; exact hm
  obtain ⟨-, -, hEs⟩ := endFailedRun_spec L (openRunOf s T) target
  have hspec : specOf s { T with «at» := target } default why = specOf st1.s ct.1 default why :=
    specOf_congr default why hPr.symm hPe.symm hcid.symm hcat.symm hcline.symm
  refine ⟨fun i => ?_, ?_, ?_⟩
  · show starts i R = one T.id i
    rw [hEs]
    have h1 := starts_enter_exact i st1 ct.1 true default why default hk ha' hr' hm'
    have h2 := (rerunTail_spec (isStart i) (fun e h => quiet_start i h) (isStart_fresh i) E P.effects.length T.id
      ct.1 again ct.2 hq).2
    simp only [starts] at h1 h2 ⊢
    rw [h2, h1, hcid]
    have h0 : count (isStart i) st1 = 0 := hPs i
    rw [h0, Nat.zero_add]
  · rw [hspec]
    show count (wrongStart (specOf st1.s ct.1 default why)) (endFailedRun L (openRunOf s T) target) = 0
    have h1 := wrong_enter st1 ct.1 default why default hk ha' hr' hm'
    have h2 := (rerunTail_spec (wrongStart (specOf st1.s ct.1 default why)) (fun e h => quiet_wrong _ h) (fun _ => rfl)
      E P.effects.length T.id ct.1 again ct.2 hq).2
    have h3 : count (wrongStart (specOf st1.s ct.1 default why)) (endFailedRun L (openRunOf s T) target) =
        count (wrongStart (specOf st1.s ct.1 default why)) L := by
      unfold endFailedRun
      split
      · rfl
      · rw [count_emit]; simp [wrongStart, isStart, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    rw [h3, h2, h1]
    have h4 := wrong_le_starts (specOf st1.s ct.1 default why) st1
    have h5 : starts (specOf st1.s ct.1 default why).task st1 = 0 := hPs _
    omega
  · show OpensAfter (endFailedRun L (openRunOf s T) target).effects
    have hL : OpensAfter L.effects :=
      opensAfter_rerunTail E _ _ _ _ ct.2 hq (opensAfter_enter st1 ct.1 true default why default hPo)
    unfold endFailedRun
    split
    · exact hL
    · exact opensAfter_emit _ _ (by simp [EffectEndStep, EffectOweTask, EffectAwaitAgent]) hL

/-- In the arm where some input is not on main, each input that returns stands running or waiting on its
children, with no wait or the agent's wait, its passed head kept. -/
theorem wait_inputs (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ¬ ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    ∀ j < s.tasks.length, j ≠ (taskIndex s.tasks hf.task).1 →
      Goes (implementationInputs s.tasks (named s hf)) (s.tasks.getD j default) →
      InputEntered (s.tasks.getD j default) ((branches s at_ hf).1.tasks.getD j default) := by
  have hc' := hc
  obtain ⟨hnd, hsteps, hN⟩ := hc'
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  obtain ⟨hPt, -, -⟩ := prefixOf_spec s at_ (named s hf)
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = false := by
    cases hb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1)
    · rfl
    · exact absurd (fun x hx => List.all_eq_true.mp hb x hx) hall
  obtain ⟨hind, hinm⟩ := implementationInputs_spec s.tasks (named s hf) hnd
  generalize hTdef : named s hf = T at himp hallb hPt hTmem hall hind hinm ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf.head hf.kind
  let waiting := { T with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [] }
  let inputs := implementationInputs s.tasks T
  let base : FailedInput := { (default : FailedInput) with task := T.id, place := T.«at» }
  let X : Stepping := { P with s.tasks := putTask P.s.tasks ti waiting }
  let RI := returnInputs X inputs base true default why
  let R := endFailedRun RI (openRunOf s T) 0
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, hallb, Bool.false_eq_true, ↓reduceIte]
    rfl
  rw [hout]
  have hXt : X.s.tasks = putTask s.tasks ti waiting := by show putTask P.s.tasks ti waiting = _; rw [hPt]
  have hXc : Contract X.s := contract_put s hc (u := waiting) hTti rfl rfl hTmem X.s hXt
  have hinX : ∀ id ∈ inputs, id ∈ X.s.tasks.map (·.id) := by
    intro id hid
    rw [hXt, ids_put (by rw [hTti])]
    obtain ⟨u, hu, rfl, -⟩ := hinm id hid
    exact List.mem_map_of_mem hu
  obtain ⟨-, hjs, -, -⟩ := returnInputs_spec X inputs base true default why hXc hind hinX
  obtain ⟨hEt, -, -⟩ := endFailedRun_spec RI (openRunOf s T) 0
  have hXlen : X.s.tasks.length = s.tasks.length := by rw [hXt]; simp [putTask]
  intro j hj hne hg
  have hXj : X.s.tasks.getD j default = s.tasks.getD j default := by rw [hXt, putTask_getD_ne hne]
  have hjX := hjs j (by rw [hXlen]; exact hj)
  rw [hXj] at hjX
  show InputEntered _ (R.s.tasks.getD j default)
  rw [hEt]
  exact (hjX.1 hg).2.2

/-! ## The whole statement -/

/-- Row 1's rule for `head_failed`, whole. -/
def HeadFailedWhole (step : StepFn) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), PlanContract s →
    let out := step s (NewHeadFailed at_ hf)
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    let inputs := implementationInputs s.tasks T
    let target := (returnPlace T 0).1
    let why := headFailedWords s.issue T.id hf.head hf.kind
    (¬ CurrentHead s hf → out = (s, [])) ∧
    (CurrentHead s hf →
      (HasOpenRun s T → ∃ i, out.2.getLast? = some (endEffect i (endOf s T (if implements T = true then target else 0)))) ∧
      (implements T = true →
        out.1.tasks.length = s.tasks.length ∧ T'.«at» = target ∧ T'.pass = T.pass + 1 ∧ T'.rounds = T.rounds + 1 ∧
        T'.passedHead = "" ∧ (T'.state = TaskRunning ∨ T'.state = TaskAwaitingChildren) ∧
        (T'.wait = "" ∨ T'.wait = WaitAgent) ∧
        (∀ i, countStarts i out.2 = one T.id i) ∧
        out.2.countP (wrongStart (specOf s { T with «at» := target } default why)) = 0 ∧ OpensAfter out.2 ∧
        countDefects out.2 = 0 ∧ ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧ countDefects out.2 = 1 ∧
        (∃ e ∈ out.2, e.kind = EffectRecordDefect ∧ e.defect = cancelDefect s hf) ∧
        (∃ e ∈ out.2, e.kind = EffectCancelTask ∧ e.defect = cancelDefect s hf) ∧
        out.2.countP (fun e => e.kind == EffectCancelTask) = 1 ∧
        T'.state = TaskCancelled ∧ T'.wait = "" ∧ T'.passedHead = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ i, countStarts i out.2 = 0) ∧ ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → ¬ (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧
        countDefects out.2 = 0 ∧ T'.state = TaskPassed ∧ T'.wait = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ j < s.tasks.length, j ≠ ti →
          (Goes inputs (s.tasks.getD j default) →
            Returned true (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            InputEntered (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            0 < countStarts (s.tasks.getD j default).id out.2) ∧
          (¬ Goes inputs (s.tasks.getD j default) → out.1.tasks.getD j default = s.tasks.getD j default)) ∧
        ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 ∧
          (Goes inputs (taskOf s.tasks x).1 ∨
            ((taskOf s.tasks x).1.state ≠ TaskPassed ∧ isDone (taskOf s.tasks x).1 = false))))

theorem head_failed_whole : HeadFailedWhole step := by
  intro s at_ hf hc
  have hold := head_failed_rule s at_ hf hc.1
  simp only [step_headFailed] at hold ⊢
  refine ⟨hold.1, fun h => ?_⟩
  rw [headFailed_current s at_ hf h]
  refine ⟨fun hrun => end_last s at_ hf hrun, fun himp => ?_, fun himp hall => ?_, fun himp hall => ?_⟩
  · have hc0 := hc.1
    obtain ⟨hnd, hsteps, hN⟩ := hc0
    obtain ⟨hti, -⟩ := taskIndex_mem h.1
    have hTmem := getD_mem hti
    have hret := returnsToStep_of_contract _ (hsteps _ hTmem) (hc.2 _ hTmem) himp (hN _ hTmem) h.2.2.2.2.2
    obtain ⟨hlen, hat, hp, hr, -, hd, hfr⟩ := branch_impl s at_ hf hc.1 h himp hret
    obtain ⟨hph, hst, hw⟩ := impl_fields s at_ hf hc h himp
    obtain ⟨hs, hwr, ho⟩ := impl_start s at_ hf hc h himp
    exact ⟨hlen, hat, hp, hr, hph, hst, hw, hs, hwr, ho, hd, hfr⟩
  · obtain ⟨hlen, hd, hst, hph, -, hs, hfr⟩ := branch_cancel s at_ hf h himp hall
    obtain ⟨hde, hce, hcc, -, hw, -, hjh, hji⟩ := cancel_whole s at_ hf h himp hall
    exact ⟨hlen, hd, hde, hce, hcc, hst, hw, hph, hjh, hji, hs, hfr⟩
  · obtain ⟨hlen, hd, hst, hw, hjh, hji, hjs, hex⟩ := branch_wait s at_ hf hc.1 h himp hall
    have hin := wait_inputs s at_ hf hc.1 h himp hall
    refine ⟨hlen, hd, hst, hw, hjh, hji, fun j hj hne => ⟨fun hg => ?_, (hjs j hj hne).2⟩, hex⟩
    obtain ⟨hret, hsts⟩ := (hjs j hj hne).1 hg
    exact ⟨hret, hin j hj hne hg, hsts⟩

/-- info: 'Workflow.Rows.HeadFailed.head_failed_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms head_failed_whole

end Workflow.Rows.HeadFailed
