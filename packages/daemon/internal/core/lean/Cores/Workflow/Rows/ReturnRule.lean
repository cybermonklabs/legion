import Cores.Workflow.Rows.InputsOf

/-!
# R7's return, whole: every failed step of a task that implements returns as R7 says

`ReturnRule` states the return of a failed step of a task that implements, a fix or not:

- the work goes where R7 says (`ReturnsTo`): to the step the report names; else to the first step of the type
  implementation before the failed one; else to the failed step itself, which runs again; its count of returns rises
  by one;
- the destination's start is owed or held (one more start of the task among the effects);
- where the destination's start is held for the task's open children, the owner is told that the task awaits them;
  no move tells the owner that the failed step finished (INFRA-8378 R1): the case "the phase-finished notice is told"
  no longer exists, and `NoPhaseFinished` proves it of every step;
- no other task changes, and the failed run ends failed, naming the destination.

`return_rule` proves it of the copy's `returnWork`.
-/

namespace Workflow.Rows.ReturnRule

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-- Where a failure of `t`'s step that names `rt` sends the work, by R7: the step `rt` names where it names one;
else the first step of the type implementation before `t`'s; else, where none stands before it, `t`'s own step,
which runs again. -/
def ReturnsTo (t : Task) (rt dest : Int64) : Prop :=
  (0 < rt → dest = rt) ∧
  (¬ 0 < rt → (∃ j, ImplBefore t j) → ∃ j, dest = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i < j, ¬ ImplBefore t i) ∧
  (¬ 0 < rt → (¬ ∃ j, ImplBefore t j) → dest = t.«at»)

/-- The step's last effect ends its run failed, returning to `dest`. -/
def EndsFailed (effects : List Effect) (dest : Int64) : Prop :=
  ∃ e, effects.getLast? = some e ∧ e.kind = EffectEndStep ∧ e.step.result = ResultFailed ∧ e.step.returnedTo = dest

/-- A function shaped as `returnWork`: the stepping, the failed task's index, the step the report names (0 none),
the report it carries, the move's reason, the step the failure ended (read by the wait on children) and the run's step
record. -/
abbrev ReturnFn := Stepping → Nat → Int64 → Handoff → String → Notice → StepRecord → Stepping

/-- Place `p` of `T` is a working step: neither the acceptance, the retro nor the merge. -/
def Working (T : Task) (p : Int64) : Prop :=
  (stepAt T p).1.phase ≠ Accepting ∧ (stepAt T p).1.phase ≠ Retro ∧ (stepAt T p).1.phase ≠ Merging

/-- R7, whole, for a failed step of a task that implements. -/
def ReturnRule (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (ended : Notice) (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason ended worked
    let T' := out.s.tasks.getD ti default
    ReturnsTo T rt T'.«at» ∧ T'.pass = T.pass + 1 ∧ starts T.id st < starts T.id out ∧
    (∀ j, j ≠ ti → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    EndsFailed out.effects T'.«at» ∧
    (childrenHold st { T with «at» := T'.«at» } ended.phase = true →
      ∃ e ∈ out.effects, e.kind = EffectNotice ∧ e.notice.kind = NoticeAwaitingChildren ∧ e.notice.task = T.id)

/-! ## Effects kept and added -/

theorem mem_emit_self (st : Stepping) (e : Effect) : { e with id := st.s.lastEffect + 1 } ∈ (emit st e).2.effects := by
  simp [emit]

theorem mem_emit_of_mem {st : Stepping} {x : Effect} (e : Effect) (h : x ∈ st.effects) : x ∈ (emit st e).2.effects := by
  simp [emit, h]

/-! ## The owner's word that the task awaits its children -/

/-- The owner's word that task `id` awaits its children. -/
def isAwaiting (id : String) (e : Effect) : Bool :=
  e.kind == EffectNotice && e.notice.kind == NoticeAwaitingChildren && e.notice.task == id

theorem childrenHold_forget (st : Stepping) (task : String) (t : Task) (p : Phase) :
    childrenHold (forgetRunningAgent st task) t p = childrenHold st t p := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

theorem childrenHold_put (st : Stepping) (k : Nat) (u t : Task) (p : Phase) :
    childrenHold { st with s.tasks := putTask st.s.tasks k u } t p = childrenHold st t p := by
  simp only [childrenHold, putTask, List.length_set]

/-- A start at a place that is neither the retro nor the merge, where the open children hold it, waits for them. -/
theorem holdsStart_children (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (hheld : (heldBefore t).2 = false) (hch : childrenHold st t n.phase = true) :
    holdsStart st t mb c n = (true, awaitChildren st (taskIndex st.s.tasks t.id).1 t mb c n) := by
  have hro : retroHoldOf st.s t = (default, false) := by
    unfold retroHoldOf
    simp [hheld]
  unfold holdsStart
  dsimp only [Id.run, pure, bind]
  rw [hro]
  simp [hch]

/-- The wait on open children tells the owner that the task awaits them. -/
theorem awaits_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    count (isAwaiting t.id) st < count (isAwaiting t.id) (awaitChildren st ti t mb c n) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk]
  simp (config := { decide := true }) only [isAwaiting, EffectNotice, EffectAwaitChildren, NoticeAwaitingChildren,
    String.reduceBEq, beq_self_eq_true, Bool.and_true, Bool.true_and, Bool.false_and, Bool.and_false,
    Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
  repeat' split
  all_goals omega

theorem count_ite_emit (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (if c then (emit X E).2 else X) = count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) := by
  by_cases hc : c
  · simp only [hc, ↓reduceIte, true_and, count_emit]
  · simp only [hc, ↓reduceIte, false_and, Nat.add_zero]

theorem count_ite_emit_id (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (@ite (Id Stepping) c _ (emit X E).2 X) =
      count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) :=
  count_ite_emit p X E

theorem count_ite_ge (p : Effect → Bool) {c : Prop} [Decidable c] (X Y : Stepping) (h : count p X ≤ count p Y) :
    count p X ≤ count p (if c then Y else X) := by
  by_cases hc : c
  · simp only [hc, ↓reduceIte]; exact h
  · simp only [hc, ↓reduceIte]; exact Nat.le_refl _

theorem count_ite_ge_id (p : Effect → Bool) {c : Prop} [Decidable c] (X Y : Stepping) (h : count p X ≤ count p Y) :
    count p X ≤ count p (@ite (Id Stepping) c _ Y X) := count_ite_ge p X Y h

/-- Entering `t` at a place that is neither its retro nor its merge, where its open children hold the start there,
tells the owner that `t` awaits them. -/
theorem enter_awaits (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging)
    (hch : childrenHold st t n.phase = true) :
    count (isAwaiting t.id) st < count (isAwaiting t.id) (enter st t mb c reason n) := by
  have hheld : (heldBefore t).2 = false := by
    unfold heldBefore
    have hr' : ((stepAt t t.«at»).1.phase == Retro) = false := by simpa using hr
    have hm' : ((stepAt t t.«at»).1.phase == Merging) = false := by simpa using hm
    simp [hr', hm']
  have hH := holdsStart_children (forgetRunningAgent st t.id) t mb c n hheld
    (by rw [childrenHold_forget]; exact hch)
  have hA := awaits_awaitChildren (forgetRunningAgent st t.id)
    (taskIndex (forgetRunningAgent st t.id).s.tasks t.id).1 t mb c n
  rw [count_forget] at hA
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize hp : holdsStart (forgetRunningAgent st t.id) t mb c n = p
  rw [hH] at hp
  subst hp
  dsimp only
  simp only [↓reduceIte, count_rememberHeld]
  exact hA

/-! ## The theorem -/

theorem returnAttested_implements {st : Stepping} {ti : Nat} (c : Handoff)
    (h : implements (st.s.tasks.getD ti default) = true) : returnAttested st ti c = (false, st) := by
  unfold returnAttested
  simp only [id_pure, id_run, h, Bool.or_true, Bool.true_or, ↓reduceIte]

/-- `returnPlace` read as the rule, for a task that stands at a step place. -/
theorem returnPlace_spec (t : Task) (rt : Int64) (hok : (stepAt t t.«at»).2 = true) (hN : t.line.length < 2 ^ 62) :
    ReturnsTo t rt (returnPlace t rt) ∧ returnPlace t rt ≠ 0 := by
  obtain ⟨hs1, hs2⟩ := returnTarget_spec t hN
  have hat := at_ne_zero_of_stepAt hok
  by_cases hr : 0 < rt
  · have hrp : returnPlace t rt = rt := by
      have hr' : rt > 0 := hr
      simp only [returnPlace, hr', ↓reduceIte]
    rw [hrp]
    refine ⟨⟨fun _ => rfl, fun h => absurd hr h, fun h => absurd hr h⟩, ?_⟩
    intro h0
    have h0' : rt = 0 := h0
    rw [h0'] at hr
    exact absurd hr (by decide)
  · have hr' : ¬ rt > 0 := hr
    by_cases hex : ∃ j, ImplBefore t j
    · obtain ⟨j, hq, hjb, hfirst⟩ := hs1 hex
      have hj : (j : Nat) + 1 < 2 ^ 63 := by have := hjb.1; omega
      have hne : returnTarget t ≠ 0 := by rw [hq]; exact ofNat_ne_zero hj
      have hne' : (returnTarget t != 0) = true := by simpa using hne
      have hrp : returnPlace t rt = returnTarget t := by
        simp only [returnPlace, hr', hne', ↓reduceIte]
      rw [hrp]
      exact ⟨⟨fun h => absurd h hr, fun _ _ => ⟨j, hq, hjb, hfirst⟩, fun _ h => absurd hex h⟩, hne⟩
    · have h0 : (returnTarget t != 0) = false := by simp [hs2 hex]
      have hrp : returnPlace t rt = t.«at» := by
        simp only [returnPlace, hr', h0, Bool.false_eq_true, ↓reduceIte]
      rw [hrp]
      exact ⟨⟨fun h => absurd h hr, fun _ h => absurd h hex, fun _ _ => rfl⟩, hat⟩

theorem putTask_getD_ne {l : List Task} {k j : Nat} {u : Task} (h : j ≠ k) :
    (putTask l k u).getD j default = l.getD j default := by
  simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

/-- Entering `u`, written at `k`: only `k` written, `u`'s key kept there, and `u`'s start owed or held. -/
theorem enterAt_spec (st : Stepping) (k : Nat) (u : Task) (c : Handoff) (reason : String) (n : Notice)
    (hkk : (taskIndex st.s.tasks u.id).1 = k) (hk : k < st.s.tasks.length)
    (hid : (st.s.tasks.getD k default).id = u.id)
    (ha : (stepAt u u.«at»).1.phase ≠ Accepting) (hr : (stepAt u u.«at»).1.phase ≠ Retro)
    (hm : (stepAt u u.«at»).1.phase ≠ Merging) :
    let out := enter { st with s.tasks := putTask st.s.tasks k u } u true c reason n
    Frame k (putTask st.s.tasks k u) out.s.tasks ∧ key (out.s.tasks.getD k default) = key u ∧
      starts u.id st < starts u.id out := by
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
  exact ⟨hframe, by rw [hframe.key_eq k, hget], enter_starts st1 u true c reason n hkey ha hr hm⟩

theorem working_dest (T : Task) (rt d : Int64) (hsteps : ImplementsAtSteps T) (hN : T.line.length < 2 ^ 62)
    (hw : Working T T.«at») (hwrt : 0 < rt → Working T rt) (hd : ReturnsTo T rt d) : Working T d := by
  obtain ⟨h1, h2, h3⟩ := hd
  by_cases hr : 0 < rt
  · rw [h1 hr]; exact hwrt hr
  · by_cases hex : ∃ j, ImplBefore T j
    · obtain ⟨j, rfl, hjb, -⟩ := h2 hr hex
      unfold Working
      rw [stepAt_place T hjb.1 hN]
      obtain ⟨_, _, himp, hre, hme⟩ := hjb
      exact ⟨(hsteps _ (mem_of_getD_implements himp) himp).1, hre, hme⟩
    · rw [h3 hr hex]; exact hw

theorem return_rule : ReturnRule returnWork := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  generalize hTdef : st.s.tasks.getD ti default = T at himp hok hN hsteps hw hwrt hfirst
  obtain ⟨hspec, hne⟩ := returnPlace_spec T rt hok hN
  have heq := returnWork_eq st ti rt c reason ended worked
    (returnAttested_implements c (by rw [hTdef]; exact himp)) (by rw [hTdef]; exact hne)
  rw [hTdef] at heq
  let P := returnPlace T rt
  let T2 : Task := { T with wait := "", «at» := P, pass := T.pass + 1 }
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P }
  let E := enter { st with s.tasks := putTask st.s.tasks ti T2 } T2 true c reason ended
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  have hout : returnWork st ti rt c reason ended worked = (emit E endE).2 := heq
  rw [hout]
  have hwd : Working T P := working_dest T rt P hsteps hN hw hwrt hspec
  have hs : stepAt T2 T2.«at» = stepAt T P := rfl
  have hkk : (taskIndex st.s.tasks T2.id).1 = ti := hfirst
  obtain ⟨hfr, hkey, hst⟩ := enterAt_spec st ti T2 c reason ended hkk hti
    (by rw [hTdef]) (by rw [hs]; exact hwd.1) (by rw [hs]; exact hwd.2.1) (by rw [hs]; exact hwd.2.2)
  have hk : key ((emit E endE).2.s.tasks.getD ti default) = key T2 := by rw [emit_tasks]; exact hkey
  simp only [key, Prod.mk.injEq] at hk
  have hat : ((emit E endE).2.s.tasks.getD ti default).«at» = P := hk.2.1
  have hendStart : isStart T.id { endE with id := E.s.lastEffect + 1 } = false := by
    simp [isStart, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  refine ⟨hat ▸ hspec, hk.2.2.1, ?_, fun j hj => ?_, ?_, ?_⟩
  · show count (isStart T.id) st < count (isStart T.id) (emit E endE).2
    rw [count_emit, hendStart]
    exact hst
  · rw [emit_tasks]
    exact (hfr.2.1 j hj).trans (putTask_getD_ne hj)
  · exact ⟨{ endE with id := E.s.lastEffect + 1 }, by simp [emit], rfl, rfl, hat.symm⟩
  · intro hch
    rw [hat] at hch
    have hch2 : childrenHold { st with s.tasks := putTask st.s.tasks ti T2 } T2 ended.phase = true := by
      rw [childrenHold_put]
      exact hch
    have hlt := enter_awaits { st with s.tasks := putTask st.s.tasks ti T2 } T2 true c reason ended
      (by rw [hs]; exact hwd.2.1) (by rw [hs]; exact hwd.2.2) hch2
    obtain ⟨e, he, hp⟩ := List.countP_pos_iff.mp (Nat.lt_of_le_of_lt (Nat.zero_le _) hlt)
    refine ⟨e, mem_emit_of_mem _ he, ?_⟩
    simp only [isAwaiting, Bool.and_eq_true, beq_iff_eq] at hp
    exact ⟨hp.1.1, hp.1.2, hp.2⟩

/-- info: 'Workflow.Rows.ReturnRule.return_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_rule

end Workflow.Rows.ReturnRule
