import Cores.Workflow.Rows.InputsOf

/-!
# R7's return, whole: every failed step of a task that implements returns as R7 says

`ReturnRule` states the return of a failed step of a task that implements, a fix or not:

- a first self-attesting failure that cannot return goes on without counting a return;
- a rerun failure that names no target goes back to the last implementation and counts one return;
- otherwise the work returns to the named step, the first earlier implementation, or the failed
  step itself, and counts one return;
- a counted return or a forward move into a working step owes or holds its destination's start;
- the phase-finished notice is told, or the owner is told that the task awaits its children;
- the failed early row is stamped before normal entry at the destination;
- no other task changes; the run ends failed, setting a return place only on a counted return.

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

/-- A counted rerun failure goes to the last implementation; otherwise the ordinary return
destination applies, including when the report names a place explicitly. -/
def ReturnsAfterFailure (st : Stepping) (T : Task) (rt dest : Int64) : Prop :=
  if returnAgain st T rt then dest = lastImplementation T else ReturnsTo T rt dest

/-- The step's last effect ends its run failed, returning to `dest`. -/
def EndsFailed (effects : List Effect) (dest : Int64) : Prop :=
  ∃ e, effects.getLast? = some e ∧ e.kind = EffectEndStep ∧ e.step.result = ResultFailed ∧ e.step.returnedTo = dest

/-- A function shaped as `returnWork`: the stepping, the failed task's index, the step the report names (0 none),
the report it carries, the move's reason, the phase-finished notice and the run's step record. -/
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
    let B := earlyFailureBase st T
    let out := rw st ti rt c reason ended worked
    let T' := out.s.tasks.getD ti default
    if returnGoesOn st T rt then
      T'.«at» = T.«at» + 1 ∧ T'.pass = T.pass ∧
      (Working T (T.«at» + 1) → starts T.id st < starts T.id out) ∧
      (∀ j, j ≠ ti → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      EndsFailed out.effects worked.returnedTo ∧
      (ended.kind ≠ "" → ∃ e ∈ out.effects, e.kind = EffectNotice ∧
        (e.notice = ended ∨ (e.notice.kind = NoticeAwaitingChildren ∧ e.notice.task = T.id))) ∧
      out.s.rows = (goOnTail B ti c reason ended worked).s.rows
    else
      ReturnsAfterFailure st T rt T'.«at» ∧ T'.pass = T.pass + 1 ∧ starts T.id st < starts T.id out ∧
      (∀ j, j ≠ ti → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      EndsFailed out.effects T'.«at» ∧
      (ended.kind ≠ "" → ∃ e ∈ out.effects, e.kind = EffectNotice ∧
        (e.notice = ended ∨ (e.notice.kind = NoticeAwaitingChildren ∧ e.notice.task = T.id))) ∧
      out.s.rows = (backTail B ti T (returnDestination st T rt) c reason ended worked).s.rows

/-! ## Effects kept and added -/

theorem mem_emit_self (st : Stepping) (e : Effect) : { e with id := st.s.lastEffect + 1 } ∈ (emit st e).2.effects := by
  simp [emit]

theorem mem_emit_of_mem {st : Stepping} {x : Effect} (e : Effect) (h : x ∈ st.effects) : x ∈ (emit st e).2.effects := by
  simp [emit, h]

/-! ## The phase-finished notice -/

/-- The phase-finished notice `n`, or the owner's word that task `id` awaits its children. -/
def isTold (n : Notice) (id : String) (e : Effect) : Bool :=
  e.kind == EffectNotice && (e.notice == n || (e.notice.kind == NoticeAwaitingChildren && e.notice.task == id))

theorem moot_not_told (n : Notice) (id : String) : ∀ e : Effect, e.kind = EffectMoot → isTold n id e = false := by
  intro e h; simp [isTold, h, EffectMoot, EffectNotice]

macro "told_kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [isTold, EffectNotice, EffectMoot, EffectOpen, EffectOweTask,
    EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds, EffectEndStep,
    EffectPost, EffectTell, String.reduceBEq, count_mk, beq_self_eq_true, Bool.or_true, Bool.true_or, Bool.and_true,
    Bool.or_false, Bool.false_or, Bool.and_false, Bool.false_and, Bool.true_and, Bool.false_eq_true, ↓reduceIte,
    Nat.add_zero, and_false, false_and, and_true, true_and, ite_self])

theorem told_waitAgent (n : Notice) (id : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : count (isTold n id) st ≤ count (isTold n id) (waitAgent st t step start since) := by
  have := count_mootAgentTask (isTold n id) (moot_not_told n id) st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, count, emit, List.countP_append, List.countP_singleton]
  simp only [count] at this
  omega

theorem told_takeMerge (n : Notice) (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (hn : (n.kind != "") = true) : count (isTold n id) st < count (isTold n id) (takeMerge st t step claim n) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_emit, count_mk, count_tellEnded, hn]
  told_kinds
  omega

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

set_option maxHeartbeats 2000000 in
theorem told_enterReady (n : Notice) (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (fromAgent : Bool) (failed : FailedInput) (hn : (n.kind != "") = true) :
    count (isTold n id) st < count (isTold n id) (enterReady st t step claim mb c reason n fromAgent failed) := by
  have htm := fun x => told_takeMerge n id x t step claim hn
  have hmo := fun x m b => count_mootOwed (isTold n id) (moot_not_told n id) x m b
  have hma := fun x i b => count_mootAgentTask (isTold n id) (moot_not_told n id) x i b
  cases fromAgent
  all_goals
    unfold enterReady
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite_emit, count_ite_emit_id, count_ite,
      count_ite', count_emit, count_tellEnded, count_forget, count_remember, count_rememberHeld, hmo, hma, count_mk, hn,
      owe, Bool.not_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    told_kinds
    repeat' split
    all_goals first
      | omega
      | (refine Nat.lt_of_le_of_lt ?_ (htm _); simp only [hmo, hma, count_mk]; omega)
      | (first
          | refine Nat.lt_of_lt_of_le ?_ (count_ite_ge _ _ _ ?_)
          | refine Nat.lt_of_lt_of_le ?_ (count_ite_ge_id _ _ _ ?_)
         all_goals
           simp only [count_emit, count_tellEnded, count_remember, count_mk, hn, owe, hmo, hma]
           told_kinds
           omega)

theorem holdsStart_told (n : Notice) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (hn : (n.kind != "") = true) :
    ((holdsStart st t mb c n).1 = true ∧ count (isTold n t.id) st < count (isTold n t.id) (holdsStart st t mb c n).2) ∨
      ((holdsStart st t mb c n).1 = false ∧ count (isTold n t.id) (holdsStart st t mb c n).2 = count (isTold n t.id) st) := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals
    first
      | (right; exact ⟨rfl, rfl⟩)
      | (left; refine ⟨rfl, ?_⟩
         simp only [count_ite, count_ite', count_emit, count_mk, count_tellEnded, hn]
         told_kinds
         first | omega | (split <;> omega))

set_option maxHeartbeats 2000000 in
/-- Entering `t` tells the phase-finished notice `n`, or that `t` awaits its children. -/
theorem told_enter (n : Notice) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (hn : (n.kind != "") = true) : count (isTold n t.id) st < count (isTold n t.id) (enter st t mb c reason n) := by
  have hs := holdsStart_told n (forgetRunningAgent st t.id) t mb c hn
  rw [show count (isTold n t.id) (forgetRunningAgent st t.id) = count (isTold n t.id) st from count_forget _ _ _] at hs
  have hw := fun x a b d e => told_waitAgent n t.id x a b d e
  have hr := fun a b c' d e f g h i => told_enterReady n t.id a b c' d e f g h i hn
  have hmo := fun x m b => count_mootOwed (isTold n t.id) (moot_not_told n t.id) x m b
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = p at hs ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hs ⊢
  rcases hs with ⟨rfl, hc⟩ | ⟨rfl, hc⟩
  · simp only [↓reduceIte, count_rememberHeld]; exact hc
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals
      first
        | (simp only [count_tellEnded, count_mk, hn]; told_kinds; omega)
        | (simp only [count_tellEnded, hn]; told_kinds
           apply Nat.lt_succ_of_le
           refine Nat.le_trans ?_ (hw _ _ _ _ _)
           simp only [hmo]
           try simp only [count_ite', count_mk]
           first | omega | (split <;> omega))
        | exact Nat.lt_of_le_of_lt (Nat.le_of_eq hc.symm) (hr _ _ _ _ _ _ _ _ _)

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

private theorem entryIndex_after_put (st : Stepping) (k : Nat) (u : Task)
    (hkk : (taskIndex st.s.tasks u.id).1 = k) (hk : k < st.s.tasks.length)
    (hid : (st.s.tasks.getD k default).id = u.id) :
    let ts := putTask st.s.tasks k u
    (taskIndex ts u.id).1 = k ∧ ts.getD k default = u := by
  intro ts
  have hids : ts.map (·.id) = st.s.tasks.map (·.id) := ids_put hid
  refine ⟨by rw [taskIndex_of_ids _ hids, hkk], ?_⟩
  simp [ts, putTask, List.getD_eq_getElem?_getD, hk]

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
  obtain ⟨hidx, hget⟩ := entryIndex_after_put st k u hkk hk hid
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

theorem returnDestination_spec (st : Stepping) (T : Task) (rt : Int64)
    (himp : implements T = true) (hok : (stepAt T T.«at»).2 = true)
    (hN : T.line.length < 2 ^ 62) (hsteps : ImplementsAtSteps T) (hw : Working T T.«at»)
    (hwrt : 0 < rt → Working T rt) :
    ReturnsAfterFailure st T rt (returnDestination st T rt) ∧ Working T (returnDestination st T rt) := by
  cases ha : returnAgain st T rt with
  | false =>
    simp only [ReturnsAfterFailure, returnDestination, ha, Bool.false_eq_true, ↓reduceIte]
    have hr := (returnPlace_spec T rt hok hN).1
    exact ⟨hr, working_dest T rt _ hsteps hN hw hwrt hr⟩
  | true =>
    simp only [ReturnsAfterFailure, returnDestination, ha, ↓reduceIte]
    obtain ⟨hstep, hlast⟩ := lastImplementation_spec T hN
    have hi := (hstep (hlast himp)).2
    obtain ⟨ha, hr, hm, -⟩ := hsteps _ (mem_of_stepAt hi) hi
    exact ⟨rfl, ha, hr, hm⟩

theorem return_rule : ReturnRule returnWork := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  have hne0 := (returnPlace_spec (st.s.tasks.getD ti default) rt hok hN).2
  by_cases hgo : returnGoesOn st (st.s.tasks.getD ti default) rt = true
  · simp only [hgo, ↓reduceIte]
    let T := st.s.tasks.getD ti default
    let B := earlyFailureBase st T
    let L := leftFrom B T (T.«at» + 1)
    let U : Task := { T with wait := "", «at» := T.«at» + 1 }
    let S : Stepping := { L with s.tasks := putTask L.s.tasks ti U }
    let E := enter S U false c reason ended
    let ef : Effect := { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultFailed } }
    have hmove := returnWork_goesOn_eq st ti rt c reason ended worked
      (returnAttested_implements c himp) hne0 hgo
    have hout : returnWork st ti rt c reason ended worked = (emit E ef).2 := by
      simpa only [goOnTail, earlyFailureBase_tasks] using hmove
    rw [hout]
    have hL : L.s.tasks = st.s.tasks := (leftFrom_tasks B T _).trans (earlyFailureBase_tasks st T)
    obtain ⟨hidx, hget⟩ := entryIndex_after_put L ti U (by rw [hL]; exact hfirst)
      (by rw [hL]; exact hti) (by rw [hL])
    have hk : key U = key (S.s.tasks.getD (taskIndex S.s.tasks U.id).1 default) := by rw [hidx, hget]
    have hfr := enter_frame S U false c reason ended hk
    rw [hidx] at hfr
    have he : key ((emit E ef).2.s.tasks.getD ti default) = key U := by
      rw [emit_tasks, hfr.key_eq ti]
      exact congrArg key hget
    simp only [key, Prod.mk.injEq] at he
    refine ⟨he.2.1, he.2.2.1, ?_, fun j hj => ?_, ?_, ?_, ?_⟩
    · intro hw'
      have hs := enter_starts S U false c reason ended hk hw'.1 hw'.2.1 hw'.2.2
      have hm : count (isStart T.id) L = count (isStart T.id) st :=
        (count_leftFrom _ (moot_not_start T.id) B T _).trans
          (congrArg (fun es => es.countP (isStart T.id)) (earlyFailureBase_effects st T))
      have hef : isStart T.id { ef with id := E.s.lastEffect + 1 } = false := by
        simp [isStart, ef, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
      show count (isStart T.id) st < count (isStart T.id) (emit E ef).2
      rw [count_emit, hef, ← hm]
      exact hs
    · rw [emit_tasks, ← hL]
      exact (hfr.2.1 j hj).trans (putTask_getD_ne hj)
    · exact ⟨{ ef with id := E.s.lastEffect + 1 }, by simp [emit], rfl, rfl, rfl⟩
    · intro hn
      have hn' : (ended.kind != "") = true := by simpa using hn
      have htold := told_enter ended S U false c reason hn'
      obtain ⟨e, he, hp⟩ := List.countP_pos_iff.mp (Nat.lt_of_le_of_lt (Nat.zero_le _) htold)
      refine ⟨e, mem_emit_of_mem _ he, ?_⟩
      simp only [isTold, Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at hp
      exact hp
    · exact (congrArg (fun x : Stepping => x.s.rows) (hout.symm.trans hmove))
  have hg := Bool.of_not_eq_true hgo
  simp only [hg, Bool.false_eq_true, ↓reduceIte]
  have heq := returnWork_eq st ti rt c reason ended worked (returnAttested_implements c himp) hne0 hg
  let T := st.s.tasks.getD ti default
  obtain ⟨hspec, hwd⟩ := returnDestination_spec st T rt himp hok hN hsteps hw hwrt
  let B := earlyFailureBase st T
  let P := returnDestination st T rt
  let L := leftFrom B T P
  have hLt : L.s.tasks = st.s.tasks :=
    (leftFrom_tasks B T P).trans (earlyFailureBase_tasks st T)
  have hLs : ∀ id, count (isStart id) L = count (isStart id) st := fun id => by
    exact (count_leftFrom _ (moot_not_start id) B T P).trans
      (congrArg (fun es => es.countP (isStart id)) (earlyFailureBase_effects st T))
  let T2 : Task := { T with wait := "", «at» := P, pass := T.pass + 1 }
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P }
  let E := enter { L with s.tasks := putTask L.s.tasks ti T2 } T2 true c reason ended
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  have hout : returnWork st ti rt c reason ended worked = (emit E endE).2 := heq
  rw [hout]
  have hs : stepAt T2 T2.«at» = stepAt T P := rfl
  have hkk : (taskIndex L.s.tasks T2.id).1 = ti := by rw [hLt]; exact hfirst
  obtain ⟨hfr, hkey, hst⟩ := enterAt_spec L ti T2 c reason ended hkk (by rw [hLt]; exact hti)
    (by rw [hLt]) (by rw [hs]; exact hwd.1) (by rw [hs]; exact hwd.2.1) (by rw [hs]; exact hwd.2.2)
  have hk : key ((emit E endE).2.s.tasks.getD ti default) = key T2 := by rw [emit_tasks]; exact hkey
  simp only [key, Prod.mk.injEq] at hk
  have hat : ((emit E endE).2.s.tasks.getD ti default).«at» = P := hk.2.1
  have hendStart : isStart T.id { endE with id := E.s.lastEffect + 1 } = false := by
    simp [isStart, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  refine ⟨hat ▸ hspec, hk.2.2.1, ?_, fun j hj => ?_, ?_, ?_, ?_⟩
  · show count (isStart T.id) st < count (isStart T.id) (emit E endE).2
    rw [count_emit, hendStart, ← hLs]
    exact hst
  · rw [emit_tasks, ← hLt]
    exact (hfr.2.1 j hj).trans (putTask_getD_ne hj)
  · exact ⟨{ endE with id := E.s.lastEffect + 1 }, by simp [emit], rfl, rfl, hat.symm⟩
  · intro hn
    have hn' : (ended.kind != "") = true := by simpa using hn
    have htold := told_enter ended { L with s.tasks := putTask L.s.tasks ti T2 } T2 true c reason hn'
    obtain ⟨e, he, hp⟩ := List.countP_pos_iff.mp (Nat.lt_of_le_of_lt (Nat.zero_le _) htold)
    refine ⟨e, mem_emit_of_mem _ he, ?_⟩
    simp only [isTold, Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at hp
    exact hp
  · rfl

/-- info: 'Workflow.Rows.ReturnRule.return_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_rule

end Workflow.Rows.ReturnRule
