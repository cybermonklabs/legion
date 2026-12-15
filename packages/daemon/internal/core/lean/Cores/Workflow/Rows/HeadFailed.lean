import Cores.Workflow.Rows.InputsOf

/-!
# Row 1 of INFRA-3570's design: a failed head leaves no task unable to move

A CI check or the merge fails at the head of a task T (`head_failed`, with LEGION's rulings of 18:45Z
and 18:53Z, and its gap review of 19:22Z):

- At a head that is not T's current head (its own pull request's head), the event is stale and changes
  nothing.
- A task that implements returns to the place a failed step that names no step returns it to (its first
  implementation step, `returnPlace`), as one counted return, its passed head cleared.
- A task that implements nothing (an integration task), where the work of every task it reads is on main
  (done, with its own merge), records a defect and ends cancelled (R16's disposition): not merged and with
  no pass.
- Otherwise each task it reads that may go back (passed, or done with no merge of its own: its work reaches
  main only through T) returns, counted; T waits, passed, with its join cleared, so the settle joins it again
  and reruns it from its first attesting step once its inputs passed (every attestation of the old head is
  stale; the steps before the first attesting step attest nothing of it and do not run again).

`HeadFailedRule` states this over any step function; `head_failed_rule` proves it of the copy's `step`.
Its last clause is the guarantee: after a `head_failed` at T's current head, some work returns, or a defect is
recorded and T is cancelled; a task T reads whose work is not on main either returns or has not finished.
`Faults/HeadFailedIgnored.lean` refutes the rule for today's core, which ignores the event.
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

abbrev StepFn := State → Event → State × List Effect

/-- The task `hf` names, as the step finds it. -/
abbrev named (s : State) (hf : HeadFailed) : Task := s.tasks.getD (taskIndex s.tasks hf.task).1 default

/-- The event names its task's current head, where the task can fail: the task is the state's, the tree
does not linger, the head is the task's own pull request's head, and the task runs or waits for
attestation at a step of its line. -/
def CurrentHead (s : State) (hf : HeadFailed) : Prop :=
  hf.task ∈ s.tasks.map (·.id) ∧ s.lingers = false ∧ hf.head ≠ "" ∧ hf.head = (named s hf).pullHead ∧
    ((named s hf).state = TaskRunning ∨ (named s hf).state = TaskPassed) ∧ (stepAt (named s hf) (named s hf).«at»).2 = true

instance (s : State) (hf : HeadFailed) : Decidable (CurrentHead s hf) := by unfold CurrentHead; infer_instance

/-- The work of `X` is on main: it is done, and its line holds its own merge. -/
abbrev OnMain (X : Task) : Prop := onMain X = true

/-- The place a task that implements returns to is a step place that its start can be owed at. -/
def ReturnsToStep (T : Task) : Prop :=
  (∃ j, ImplBefore T j) ∨
    ((stepAt T T.«at»).1.phase ≠ Accepting ∧ (stepAt T T.«at»).1.phase ≠ Retro ∧ (stepAt T T.«at»).1.phase ≠ Merging)

def countDefects (effects : List Effect) : Nat := effects.countP isDefect

def countStarts (id : String) (effects : List Effect) : Nat := effects.countP (isStart id)

/-- Row 1's rule for `head_failed`. -/
def HeadFailedRule (step : StepFn) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), Contract s →
    let out := step s (NewHeadFailed at_ hf)
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    let inputs := implementationInputs s.tasks T
    (¬ CurrentHead s hf → out = (s, [])) ∧
    (CurrentHead s hf →
      (implements T = true → ReturnsToStep T →
        out.1.tasks.length = s.tasks.length ∧
        T'.«at» = (returnPlace T 0).1 ∧ T'.pass = T.pass + 1 ∧ T'.rounds = T.rounds + 1 ∧
        0 < countStarts T.id out.2 ∧ countDefects out.2 = 0 ∧
        ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧
        countDefects out.2 = 1 ∧ T'.state = TaskCancelled ∧ T'.passedHead = "" ∧
        (∃ e ∈ out.2, e.kind = EffectCancelTask ∧ e.defect.task = T.id) ∧ (∀ i, countStarts i out.2 = 0) ∧
        ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → ¬ (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧
        countDefects out.2 = 0 ∧ T'.state = TaskPassed ∧ T'.wait = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ j < s.tasks.length, j ≠ ti →
          (Goes inputs (s.tasks.getD j default) →
            Returned true (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            0 < countStarts (s.tasks.getD j default).id out.2) ∧
          (¬ Goes inputs (s.tasks.getD j default) → out.1.tasks.getD j default = s.tasks.getD j default)) ∧
        ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 ∧
          (Goes inputs (taskOf s.tasks x).1 ∨
            ((taskOf s.tasks x).1.state ≠ TaskPassed ∧ isDone (taskOf s.tasks x).1 = false))))

/-! ## The proof -/

theorem step_headFailed (s : State) (at_ : Core.Time) (hf : HeadFailed) :
    step s (NewHeadFailed at_ hf) = headFailed s at_ hf := by
  unfold step NewHeadFailed
  simp [EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAgentWaitsWithdrawn, EventAwaitAgent,
    EventSettle, EventSettleStart, EventWorkPoint, EventHeadFailed]

/-- `endFailedRun` writes no task and emits at most an `end_step`. -/
theorem endFailedRun_spec (st : Stepping) (t : Option StepRecord) (r : Int64) :
    (endFailedRun st t r).s.tasks = st.s.tasks ∧ defects (endFailedRun st t r) = defects st ∧
      ∀ i, starts i (endFailedRun st t r) = starts i st := by
  unfold endFailedRun
  refine ⟨?_, ?_, fun i => ?_⟩
  all_goals
    repeat' split
    all_goals first | rfl | (simp only [defects, starts, count_emit]; kinds)

theorem endFailedRun_keeps (st : Stepping) (t : Option StepRecord) (r : Int64) :
    ∀ e ∈ st.effects, e ∈ (endFailedRun st t r).effects := by
  intro e he
  unfold endFailedRun
  repeat' split
  all_goals first | exact he | (simp only [emit, List.mem_append]; exact Or.inl he)

theorem emitTells_eq (tells : List Effect) (x : Stepping) :
    Id.run (forIn tells x fun e r => pure (ForInStep.yield (emit r e).2)) =
      (forIn tells x fun e r => pure (ForInStep.yield (emit r e).2) : Id Stepping) := rfl

/-- Entering `u`, written at `k`, then marking the rerun's start fresh and emitting quiet tells: only `k`
written, `u`'s key kept there, no defect recorded, `u`'s start owed or held, no start removed. -/
theorem enterTail_spec (st : Stepping) (k : Nat) (u : Task) (id : String) (tells : List Effect) (again : Bool)
    (c : Handoff) (reason : String) (n : Notice) (hkk : (taskIndex st.s.tasks u.id).1 = k) (hk : k < st.s.tasks.length)
    (hid : (st.s.tasks.getD k default).id = u.id)
    (ha : (stepAt u u.«at»).1.phase ≠ Accepting) (hr : (stepAt u u.«at»).1.phase ≠ Retro)
    (hm : (stepAt u u.«at»).1.phase ≠ Merging) (htells : Quiet tells) :
    let out := rerunTail (enter { st with s.tasks := putTask st.s.tasks k u } u true c reason n) st.effects.length
      id u again tells
    Frame k (putTask st.s.tasks k u) out.s.tasks ∧ key (out.s.tasks.getD k default) = key u ∧
      defects out = defects st ∧ starts u.id st < starts u.id out ∧ ∀ i, starts i st ≤ starts i out := by
  intro out
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k u }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put hid
  have hidx : (taskIndex st1.s.tasks u.id).1 = k := by rw [taskIndex_of_ids _ hids, hkk]
  have hget : st1.s.tasks.getD k default = u := by
    show (putTask st.s.tasks k u).getD k default = u
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hkey : key u = key (st1.s.tasks.getD (taskIndex st1.s.tasks u.id).1 default) := by rw [hidx, hget]
  have hframe := enter_frame st1 u true c reason n hkey
  rw [hidx] at hframe
  have hdef := defects_enter st1 u true c reason n
  have hst := enter_starts st1 u true c reason n hkey ha hr hm
  have hge := fun i => starts_enter_ge i st1 u true c reason n
  obtain ⟨hTt, hTd⟩ := rerunTail_spec isDefect (fun e h => quiet_defect h) isDefect_fresh
    (enter st1 u true c reason n) st.effects.length id u again tells htells
  have hTs := fun i => (rerunTail_spec (isStart i) (fun e h => quiet_start i h) (isStart_fresh i)
    (enter st1 u true c reason n) st.effects.length id u again tells htells).2
  simp only [defects, starts] at hTd hTs hdef hst hge ⊢
  have h1 : count isDefect st1 = count isDefect st := rfl
  have h1s : ∀ i, count (isStart i) st1 = count (isStart i) st := fun _ => rfl
  refine ⟨?_, ?_, ?_, ?_, fun i => ?_⟩
  · rw [hTt]; exact hframe
  · rw [hTt, hframe.key_eq k, hget]
  · rw [hTd, hdef, h1]
  · rw [hTs, ← h1s]; exact hst
  · rw [hTs, ← h1s]; exact hge i

theorem taskIndex_found_iff (l : List Task) (id : String) : (taskIndex l id).2 = true ↔ id ∈ l.map (·.id) := by
  cases hi : firstIndex id (l.map (·.id)) with
  | none => simp [taskIndex_eq, hi, firstIndex_none hi]
  | some k =>
    have hg := firstIndex_some_get hi
    simp only [taskIndex_eq, hi, Option.map_some, Option.getD_some, true_iff]
    exact List.mem_of_getElem? hg

/-- The common start of a current `head_failed`: the task's owed starts withdrawn, its running agent
forgotten. -/
abbrev prefixOf (s : State) (at_ : Core.Time) (T : Task) : Stepping :=
  forgetRunningAgent (mootOwed { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id) Core.EntrySuperseded) T.id

theorem prefixOf_spec (s : State) (at_ : Core.Time) (T : Task) :
    (prefixOf s at_ T).s.tasks = s.tasks ∧ defects (prefixOf s at_ T) = 0 ∧ ∀ i, starts i (prefixOf s at_ T) = 0 := by
  refine ⟨by rw [forgetRunningAgent_tasks, mootOwed_tasks], ?_, fun i => ?_⟩
  · simp only [defects, prefixOf, count_forget, count_mootOwed _ moot_not_defect]; rfl
  · simp only [starts, prefixOf, count_forget, count_mootOwed _ (moot_not_start i)]; rfl

/-- The arm of `headFailed` for a task that implements, from its count of the round on, as the copy writes
it, so that `headFailed_current` compares like with like. -/
def implCode (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool) (id why : String)
    (ran : Option StepRecord) (target : Int64) : State × List Effect := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks ti counted }
  let owed := st.effects.length
  st := enter st counted true default why default
  let (fresh, rerunTold) := rerunTells st.s counted again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := endFailedRun st ran target
  return (st.s, st.effects)

theorem implCode_eq (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool)
    (id why : String) (ran : Option StepRecord) (target : Int64) :
    implCode st ti counted tells again id why ran target =
      let r := endFailedRun (rerunTail (enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default
        why default) st.effects.length id counted again tells) ran target
      (r.s, r.effects) := by
  unfold implCode rerunTail markFresh tellsLoop
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  generalize enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default why default = E
  generalize rerunTells E.s counted again = R
  obtain ⟨fresh, told⟩ := R
  cases fresh
  · rfl
  · generalize oweFreshFrom E.effects st.effects.length id = r
    obtain ⟨effects, waited, held⟩ := r
    cases waited <;> cases held <;> rfl

/-- `headFailed` past its guard, branch by branch, as the copy writes it. -/
def branches (s : State) (at_ : Core.Time) (hf : HeadFailed) : State × List Effect :=
  let ti := (taskIndex s.tasks hf.task).1
  let t := s.tasks.getD ti default
  let why := headFailedWords s.issue t.id hf.head hf.kind
  let P := prefixOf s at_ t
  if implements t then
    let target := (returnPlace t 0).1
    let again := target == t.«at»
    let ct := countRound P.s { t with «at» := target, state := TaskRunning, wait := "", pass := t.pass + 1,
                                      passedHead := "", reruns := if again = true then t.reruns + 1 else 0 }
      (ownPull t) t.«at»
    implCode P ti ct.1 ct.2 again t.id why (openRunOf s t) target
  else if (implementationInputs s.tasks t).all (fun id => onMain (taskOf s.tasks id).1) then
    let defectWhy := headFailedDefectWords s.issue t.id hf.head hf.kind
    let P1 := (emit P { (default : Effect) with
      kind := EffectRecordDefect, defect := { task := t.id, place := t.«at», why := defectWhy } }).2
    let cancelled := { t with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
    let P2 := (emit { P1 with s.tasks := putTask P1.s.tasks ti cancelled } { (default : Effect) with
      kind := EffectCancelTask, defect := { task := t.id, place := t.«at», why := defectWhy } }).2
    let r := endFailedRun P2 (openRunOf s t) 0
    (r.s, r.effects)
  else
    let waiting := { t with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [] }
    let r := endFailedRun (returnInputs { P with s.tasks := putTask P.s.tasks ti waiting } (implementationInputs s.tasks t)
      { (default : FailedInput) with task := t.id, place := t.«at» } true default why) (openRunOf s t) 0
    (r.s, r.effects)

set_option maxHeartbeats 2000000 in
theorem headFailed_current (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf) :
    headFailed s at_ hf = branches s at_ hf := by
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  have e1 := (taskIndex_found_iff _ _).mpr hm
  have e3 : (hf.head == "") = false := by simpa using hne
  have e4 : (hf.head != (named s hf).pullHead) = false := by simpa using hph
  have e5 : ((named s hf).state == TaskRunning || (named s hf).state == TaskPassed) = true := by
    rcases hrun with h | h <;> rw [h] <;> decide
  simp only [named] at e4 e5 hok
  unfold headFailed branches
  simp only [Id.run_bind, id_pure, id_run, id_bind, e1, hl, e3, e4, e5, hok, Bool.not_true, Bool.or_false,
    Bool.false_or, Bool.false_eq_true, ↓reduceIte]
  rfl

theorem putTask_getD_ne {l : List Task} {k j : Nat} {u : Task} (h : j ≠ k) : (putTask l k u).getD j default = l.getD j default := by
  simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem putTask_getD_self {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u := by
  simp [putTask, List.getD_eq_getElem?_getD, h]

/-- The place a task that implements returns to is a step place of its line, neither the acceptance, the
retro nor the merge. -/
theorem target_phases (T : Task) (hT : ImplementsAtSteps T) (hN : T.line.length < 2 ^ 62) (hret : ReturnsToStep T) :
    (stepAt T (returnPlace T 0).1).1.phase ≠ Accepting ∧ (stepAt T (returnPlace T 0).1).1.phase ≠ Retro ∧
      (stepAt T (returnPlace T 0).1).1.phase ≠ Merging := by
  obtain ⟨hs1, hs2⟩ := returnTarget_spec T hN
  have h0 : ¬ (0 : Int64) > 0 := by decide
  by_cases hex : ∃ j, ImplBefore T j
  · obtain ⟨j, hq, hjb, -⟩ := hs1 hex
    have hne : (returnTarget T != 0) = true := by
      rw [hq]; simpa using ofNat_ne_zero (show j + 1 < 2 ^ 63 by have := hjb.1; omega)
    have hp : (returnPlace T 0).1 = returnTarget T := by simp only [returnPlace, h0, hne, ↓reduceIte]
    rw [hp, hq, stepAt_place T hjb.1 hN]
    obtain ⟨_, _, himp, hr, hm⟩ := hjb
    exact ⟨(hT _ (mem_of_getD_implements himp) himp).1, hr, hm⟩
  · rcases hret with h | h
    · exact absurd h hex
    · have hz : (returnTarget T != 0) = false := by simp [hs2 hex]
      have hp : (returnPlace T 0).1 = T.«at» := by simp only [returnPlace, h0, hz, Bool.false_eq_true, ↓reduceIte]
      rw [hp]
      exact h

theorem branch_impl (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = true) (hret : ReturnsToStep (named s hf)) :
    let out := branches s at_ hf
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    out.1.tasks.length = s.tasks.length ∧ T'.«at» = (returnPlace T 0).1 ∧ T'.pass = T.pass + 1 ∧
      T'.rounds = T.rounds + 1 ∧ 0 < countStarts T.id out.2 ∧ countDefects out.2 = 0 ∧
      ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default := by
  simp only []
  obtain ⟨hnd, hsteps, hN⟩ := hc
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  obtain ⟨hPt, hPd, hPs⟩ := prefixOf_spec s at_ (named s hf)
  generalize hTdef : named s hf = T at himp hret hTmem hPt hPd hPs ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf.head hf.kind
  let target := (returnPlace T 0).1
  let again := target == T.«at»
  let T1 : Task := { T with «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
                            reruns := if again = true then T.reruns + 1 else 0 }
  let ct := countRound P.s T1 (ownPull T) T.«at»
  obtain ⟨hcid, hcat, hcpass, hcrounds, hcline⟩ := countRound_key P.s T1 (ownPull T) T.«at»
  have hq : Quiet ct.2 := countRound_tells P.s T1 (ownPull T) T.«at»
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
  obtain ⟨ha, hr, hm⟩ := target_phases T (hsteps T hTmem) (hN T hTmem) hret
  have hkk : (taskIndex P.s.tasks ct.1.id).1 = ti := by
    rw [hPt, hcid]; show (taskIndex s.tasks T.id).1 = ti; rw [← hTti, hTid, htidef]
  obtain ⟨hfr, hkey, hdef, hst, -⟩ := enterTail_spec P ti ct.1 T.id ct.2 again default why default hkk
    (by rw [hPt]; exact hti) (by rw [hPt, hcid, hTti]) (by rw [hs]; exact ha) (by rw [hs]; exact hr)
    (by rw [hs]; exact hm) hq
  obtain ⟨hEt, hEd, hEs⟩ := endFailedRun_spec L (openRunOf s T) target
  have hk : key (R.s.tasks.getD ti default) = key ct.1 := by rw [hEt]; exact hkey
  simp only [key, Prod.mk.injEq] at hk
  rw [hcid] at hst
  refine ⟨?_, hk.2.1.trans hcat, hk.2.2.1.trans hcpass, hk.2.2.2.1.trans hcrounds, ?_, ?_, fun j hj => ?_⟩
  · rw [hEt, hfr.1]; simp only [putTask, List.length_set]; exact congrArg List.length hPt
  · show 0 < starts T.id R
    rw [hEs]; rw [hPs] at hst; exact hst
  · show defects R = 0
    rw [hEd, hdef, hPd]
  · rw [hEt, hfr.2.1 j hj, putTask_getD_ne hj, hPt]

theorem branch_cancel (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    let out := branches s at_ hf
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    out.1.tasks.length = s.tasks.length ∧ countDefects out.2 = 1 ∧ T'.state = TaskCancelled ∧ T'.passedHead = "" ∧
      (∃ e ∈ out.2, e.kind = EffectCancelTask ∧ e.defect.task = T.id) ∧ (∀ i, countStarts i out.2 = 0) ∧
      ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default := by
  simp only []
  obtain ⟨hti, -⟩ := taskIndex_mem h.1
  obtain ⟨hPt, hPd, hPs⟩ := prefixOf_spec s at_ (named s hf)
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = true :=
    List.all_eq_true.mpr hall
  generalize hTdef : named s hf = T at himp hallb hPt hPd hPs ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let defectWhy := headFailedDefectWords s.issue T.id hf.head hf.kind
  let P1 := (emit P { (default : Effect) with
    kind := EffectRecordDefect, defect := { task := T.id, place := T.«at», why := defectWhy } }).2
  let cancelled := { T with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
  let ce : Effect := { (default : Effect) with
    kind := EffectCancelTask, defect := { task := T.id, place := T.«at», why := defectWhy } }
  let P2 := (emit { P1 with s.tasks := putTask P1.s.tasks ti cancelled } ce).2
  let R := endFailedRun P2 (openRunOf s T) 0
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, hallb, Bool.false_eq_true, ↓reduceIte]
    rfl
  rw [hout]
  obtain ⟨hEt, hEd, hEs⟩ := endFailedRun_spec P2 (openRunOf s T) 0
  have hP2t : P2.s.tasks = putTask s.tasks ti cancelled := by
    show putTask P1.s.tasks ti cancelled = _
    show putTask P.s.tasks ti cancelled = _
    rw [hPt]
  refine ⟨?_, ?_, ?_, ?_, ⟨{ ce with id := P1.s.lastEffect + 1 }, endFailedRun_keeps P2 (openRunOf s T) 0 _ ?_, rfl, rfl⟩,
    fun i => ?_, fun j hj => ?_⟩
  · rw [hEt, hP2t]; simp [putTask]
  · show defects R = 1
    rw [hEd]
    show count isDefect (emit _ ce).2 = 1
    rw [count_emit]
    show count isDefect (emit P _).2 + _ = 1
    rw [count_emit]
    simp only [defects] at hPd
    rw [hPd]
    kinds
    simp [ce, EffectCancelTask]
  · rw [hEt, hP2t, putTask_getD_self hti]
  · rw [hEt, hP2t, putTask_getD_self hti]
  · simp [P2, emit]
  · show starts i R = 0
    rw [hEs]
    show count (isStart i) (emit _ ce).2 = 0
    rw [count_emit]
    show count (isStart i) (emit P _).2 + _ = 0
    rw [count_emit]
    have := hPs i
    simp only [starts] at this
    rw [this]
    simp [ce, isStart, EffectCancelTask, EffectRecordDefect, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  · rw [hEt, hP2t, putTask_getD_ne hj]

theorem mem_set_cases {l : List Task} {i : Nat} {v u : Task} (h : u ∈ l.set i v) : u = v ∨ u ∈ l := by
  rcases List.mem_or_eq_of_mem_set h with h | h
  · exact Or.inr h
  · exact Or.inl h

theorem contract_put (s : State) (hc : Contract s) {ti : Nat} {T u : Task} (hT : s.tasks.getD ti default = T)
    (hid : u.id = T.id) (hline : u.line = T.line) (hTmem : T ∈ s.tasks) (s' : State)
    (hs' : s'.tasks = putTask s.tasks ti u) : Contract s' := by
  obtain ⟨hnd, hsteps, hN⟩ := hc
  unfold Contract
  rw [hs']
  refine ⟨?_, fun v hv => ?_, fun v hv => ?_⟩
  · rw [ids_put (by rw [hT, hid])]; exact hnd
  · rcases mem_set_cases hv with rfl | hv
    · intro step hs; rw [hline] at hs; exact hsteps T hTmem step hs
    · exact hsteps v hv
  · rcases mem_set_cases hv with rfl | hv
    · rw [hline]; exact hN T hTmem
    · exact hN v hv

theorem branch_wait (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ¬ ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    let out := branches s at_ hf
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    let inputs := implementationInputs s.tasks T
    out.1.tasks.length = s.tasks.length ∧
      countDefects out.2 = 0 ∧ T'.state = TaskPassed ∧ T'.wait = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ j < s.tasks.length, j ≠ ti →
          (Goes inputs (s.tasks.getD j default) →
            Returned true (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            0 < countStarts (s.tasks.getD j default).id out.2) ∧
          (¬ Goes inputs (s.tasks.getD j default) → out.1.tasks.getD j default = s.tasks.getD j default)) ∧
        ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 ∧
          (Goes inputs (taskOf s.tasks x).1 ∨
            ((taskOf s.tasks x).1.state ≠ TaskPassed ∧ isDone (taskOf s.tasks x).1 = false)) := by
  simp only []
  have hc' := hc
  obtain ⟨hnd, hsteps, hN⟩ := hc'
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  obtain ⟨hPt, hPd, hPs⟩ := prefixOf_spec s at_ (named s hf)
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = false := by
    cases hb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1)
    · rfl
    · exact absurd (fun x hx => List.all_eq_true.mp hb x hx) hall
  obtain ⟨hind, hinm⟩ := implementationInputs_spec s.tasks (named s hf) hnd
  generalize hTdef : named s hf = T at himp hallb hPt hPd hPs hTmem hall hind hinm ⊢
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
  obtain ⟨hlen, hjs, hdef, hge⟩ := returnInputs_spec X inputs base true default why hXc hind hinX
  obtain ⟨hEt, hEd, hEs⟩ := endFailedRun_spec RI (openRunOf s T) 0
  have hTnot : T.id ∉ inputs := by
    intro hm
    obtain ⟨u, hu, hue, huimp⟩ := hinm T.id hm
    have h1 := taskOf_getD hnd hu
    have h2 := taskOf_getD hnd hTmem
    rw [hue] at h1
    rw [h1] at h2
    rw [h2] at huimp
    rw [huimp] at himp
    cases himp
  have hXlen : X.s.tasks.length = s.tasks.length := by rw [hXt]; simp [putTask]
  have hXti : X.s.tasks.getD ti default = waiting := by rw [hXt, putTask_getD_self hti]
  have hXj : ∀ j, j ≠ ti → X.s.tasks.getD j default = s.tasks.getD j default := fun j hj => by
    rw [hXt, putTask_getD_ne hj]
  have hXs : ∀ i, starts i X = 0 := fun i => hPs i
  have hT' : R.s.tasks.getD ti default = waiting := by
    rw [hEt, (hjs ti (by rw [hXlen]; exact hti)).2 (fun hg => hTnot (by rw [hXti] at hg; exact hg.1)), hXti]
  have hexists : ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 := by
    apply Classical.byContradiction
    intro hn
    apply hall
    intro x hx
    apply Classical.byContradiction
    intro hno
    exact hn ⟨x, hx, hno⟩
  refine ⟨by rw [hEt, hlen, hXlen], ?_, by rw [hT'], by rw [hT'], by rw [hT'], by rw [hT'], fun j hj hne => ?_, ?_⟩
  · show defects R = 0
    rw [hEd, hdef]; exact hPd
  · have hjX := hjs j (by rw [hXlen]; exact hj)
    rw [hXj j hne] at hjX
    refine ⟨fun hg => ?_, fun hg => ?_⟩
    · obtain ⟨hret, hst, -⟩ := hjX.1 hg
      refine ⟨?_, ?_⟩
      · show Returned true (s.tasks.getD j default) (R.s.tasks.getD j default)
        rw [show R.s.tasks = RI.s.tasks from hEt]; exact hret
      · show 0 < starts _ R
        rw [hEs]; rw [hXs] at hst; exact hst
    · show R.s.tasks.getD j default = _
      rw [hEt]; exact hjX.2 hg
  · obtain ⟨x, hx, hno⟩ := hexists
    refine ⟨x, hx, hno, ?_⟩
    obtain ⟨u, hu, hue, huimp⟩ := hinm x hx
    have hxu : (taskOf s.tasks x).1 = u := by rw [← hue]; exact taskOf_getD hnd hu
    rw [hxu] at hno ⊢
    have hlast := (lastImplementation_spec u (hN u hu)).2 huimp
    cases hr : returnable u
    · right
      simp only [OnMain, Bool.not_eq_true] at hno
      unfold returnable at hr
      unfold onMain at hno
      cases hd : isDone u <;> cases hm : merges u <;> simp_all
    · left
      exact ⟨hue ▸ hx, hr, hlast⟩

theorem head_failed_rule : HeadFailedRule step := by
  intro s at_ hf hc
  have hc' := hc
  obtain ⟨hnd, hsteps, hN⟩ := hc'
  simp only [step_headFailed]
  refine ⟨fun h => ?_, fun h => ?_⟩
  · unfold headFailed
    simp only [Id.run_bind, id_pure, id_run, id_bind]
    split
    · rfl
    · rename_i hg
      exfalso
      apply h
      simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, bne_iff_ne, ne_eq, not_or, Bool.not_eq_false,
        Decidable.not_not] at hg
      obtain ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩ := hg
      exact ⟨(taskIndex_found_iff _ _).mp (by simpa using h1), by simpa using h2, h3, h4, by simpa using h5,
        by simpa using h6⟩
  · rw [headFailed_current s at_ hf h]
    exact ⟨fun himp hret => branch_impl s at_ hf hc h himp hret,
      fun himp hall => branch_cancel s at_ hf h himp hall,
      fun himp hall => branch_wait s at_ hf hc h himp hall⟩

/-- info: 'Workflow.Rows.HeadFailed.head_failed_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms head_failed_rule

end Workflow.Rows.HeadFailed
