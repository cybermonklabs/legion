import Cores.Workflow.Rows.FailedFix
import Cores.Workflow.Rows.HeadFailed

/-!
# Row 5 of INFRA-3570's design, whole: every failed step of a task that implements returns as R7 says

`FailedFixRule` (`Rows/FailedFix.lean`) states where a failed fix goes and that it counts, and the
other-family review (`Faults/ReviewModelSol.lean`) built step functions that meet it while dropping the
return's start, its notices and the cap's tells (F1), counting a named return the caller did not count
(F2), and doing nothing for a failed step that is no fix (F3). `ReturnRule` states the return whole, for
every failed step of a task that implements, a fix or not:

- the work goes where R7 and row 5 say (`ReturnsTo`), its count of returns rises by one;
- it counts one round exactly where the rule counts one (`Counts`): the caller counts a review round, or
  the report names no step and the failed step is a fix or runs again; else its rounds stay;
- the destination's start is owed or held (one more start of the task among the effects);
- the phase-finished notice is told, or the owner is told that the task awaits its children;
- where the round reaches the cap (doc.go, "To count a review round"), the owner is told the pull request is
  blocked, and, the first time at that cap, the cap's message is posted and each agent of the task's typed
  steps is told;
- no defect is recorded, no other task changes, and the failed run ends failed, naming the destination.

`return_rule` proves it of the copy's `returnWork`.
-/

namespace Workflow.Rows.ReturnRule

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.HeadFailed

set_option linter.unusedSimpArgs false

/-- Place `p` of `T` is a working step: neither the acceptance, the retro nor the merge. -/
def Working (T : Task) (p : Int64) : Prop :=
  (stepAt T p).1.phase ≠ Accepting ∧ (stepAt T p).1.phase ≠ Retro ∧ (stepAt T p).1.phase ≠ Merging

/-- The rule counts a round for the return: the caller counts a review round, or the report names no step
and the failed step is a fix or no implementation step stands before it (it runs again). -/
def Counts (T : Task) (rt : Int64) (round : Bool) : Prop :=
  round = true ∨ (¬ 0 < rt ∧ ((stepAt T T.«at»).1.implements = true ∨ ¬ ∃ j, ImplBefore T j))

/-- The effects tell the owner that `T`'s pull request is blocked, and, where `told`, post the cap's message
and tell each of `agents`. -/
def CapSeen (owner : String) (T : Task) (told : Bool) (agents : List CapAgent) (effects : List Effect) : Prop :=
  (∃ e ∈ effects, e.kind = EffectNotice ∧ e.notice.kind = NoticePullRequestBlocked ∧ e.notice.to = owner ∧
    e.notice.task = T.id) ∧
  (told = true → (∃ e ∈ effects, e.kind = EffectPost) ∧
    ∀ a ∈ agents, ∃ e ∈ effects, e.kind = EffectTell ∧ e.tell.claim = a.claim ∧ e.tell.task = T.id)

/-- The task the count of the round reads for the cap's agents: `T` returned to `d`, its round counted and
the cap told. -/
def capTask (s : State) (T : Task) (d : Int64) : Task :=
  { T with wait := "", «at» := d, pass := T.pass + 1, rounds := T.rounds + 1, capTold := s.roundCap }

/-- Row 5 and R7, whole, for a failed step of a task that implements. -/
def ReturnRule (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool) (ended : Notice)
    (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason round ended worked
    let T' := out.s.tasks.getD ti default
    ReturnsTo T rt T'.«at» ∧ T'.pass = T.pass + 1 ∧
    (Counts T rt round → T'.rounds = T.rounds + 1) ∧ (¬ Counts T rt round → T'.rounds = T.rounds) ∧
    starts T.id st < starts T.id out ∧ defects out = defects st ∧
    (∀ j, j ≠ ti → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    EndsFailed out.effects T'.«at» ∧
    (ended.kind ≠ "" → ∃ e ∈ out.effects, e.kind = EffectNotice ∧
      (e.notice = ended ∨ (e.notice.kind = NoticeAwaitingChildren ∧ e.notice.task = T.id))) ∧
    (Counts T rt round → openMergeForHead st.s.pullRequest = false →
      (st.s.roundCap > 0 && T.rounds + 1 - T.conflictRounds >= st.s.roundCap) = true →
      CapSeen st.s.owner T (T.capTold != st.s.roundCap) (capAgents st.s (capTask st.s T T'.«at»)) out.effects)

/-! ## Effects kept and added -/

theorem mem_emit_self (st : Stepping) (e : Effect) : { e with id := st.s.lastEffect + 1 } ∈ (emit st e).2.effects := by
  simp [emit]

theorem mem_emit_of_mem {st : Stepping} {x : Effect} (e : Effect) (h : x ∈ st.effects) : x ∈ (emit st e).2.effects := by
  simp [emit, h]

theorem tellsLoop_cons (e : Effect) (rest : List Effect) (x : Stepping) :
    tellsLoop (e :: rest) x = tellsLoop rest (emit x e).2 := by
  unfold tellsLoop
  simp only [List.forIn_cons, id_run, id_bind, id_pure]

theorem tells_loop_mem : ∀ (tells : List Effect) (x : Stepping),
    (∀ f ∈ x.effects, f ∈ (tellsLoop tells x).effects) ∧
    ∀ e ∈ tells, ∃ i, { e with id := i } ∈ (tellsLoop tells x).effects
  | [], _ => ⟨fun _ hf => hf, fun _ he => by cases he⟩
  | e :: rest, x => by
    have ih := tells_loop_mem rest (emit x e).2
    rw [tellsLoop_cons]
    refine ⟨fun f hf => ih.1 f (mem_emit_of_mem e hf), fun e' he' => ?_⟩
    rcases List.mem_cons.mp he' with rfl | he'
    · exact ⟨_, ih.1 _ (mem_emit_self x e')⟩
    · exact ih.2 e' he'

/-- A loop that appends one element per item keeps what it started with and holds each item's element. -/
theorem forIn_append_mem {α β : Type} (l : List α) (init : List β) (g : α → β) :
    (∀ b ∈ init, b ∈ Id.run (forIn (m := Id) l init (fun a r => pure (ForInStep.yield (r ++ [g a]))))) ∧
    ∀ a ∈ l, g a ∈ Id.run (forIn (m := Id) l init (fun a r => pure (ForInStep.yield (r ++ [g a])))) := by
  induction l generalizing init with
  | nil => exact ⟨fun b hb => hb, fun a ha => by cases ha⟩
  | cons x xs ih =>
    have h := ih (init ++ [g x])
    simp only [List.forIn_cons, id_run, id_bind, id_pure] at h ⊢
    refine ⟨fun b hb => h.1 b (List.mem_append_left _ hb), fun a ha => ?_⟩
    rcases List.mem_cons.mp ha with rfl | ha
    · exact h.1 _ (List.mem_append_right _ (List.mem_singleton_self _))
    · exact h.2 a ha

/-! ## The cap's tells -/

theorem countRound_cap (s : State) (t : Task) (pr : PullRequest) (p : Int64) (hm : openMergeForHead pr = false)
    (hc : (s.roundCap > 0 && t.rounds + 1 - t.conflictRounds >= s.roundCap) = true) :
    CapSeen s.owner t (t.capTold != s.roundCap)
      (capAgents s { t with rounds := t.rounds + 1, capTold := s.roundCap }) (countRound s t pr p).2 := by
  unfold countRound CapSeen
  simp only [Id.run_bind, id_pure, id_run, id_bind, hm, Bool.false_eq_true, ↓reduceIte, hc, Bool.true_and,
    Bool.not_true, Bool.not_false]
  by_cases ht : (t.capTold != s.roundCap) = true
  · simp only [ht, ↓reduceIte]
    refine ⟨⟨_, (forIn_append_mem _ _ _).1 _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl, rfl, rfl,
      rfl⟩, ?_⟩
    try intro _
    exact ⟨⟨_, (forIn_append_mem _ _ _).1 _ (List.mem_append_left _
      (List.mem_append_right _ (List.mem_singleton_self _))), rfl⟩,
      fun a ha => ⟨_, (forIn_append_mem _ _ _).2 a ha, rfl, rfl, rfl⟩⟩
  · simp only [ht, Bool.false_eq_true, ↓reduceIte]
    refine ⟨⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl, rfl⟩, ?_⟩
    simp

theorem capSeen_lift {o : String} {T : Task} {b : Bool} {ag : List CapAgent} {tells effs : List Effect}
    (h : CapSeen o T b ag tells) (hm : ∀ e ∈ tells, ∃ i, { e with id := i } ∈ effs) : CapSeen o T b ag effs := by
  obtain ⟨⟨e, he, h1⟩, h2⟩ := h
  obtain ⟨i, hi⟩ := hm e he
  refine ⟨⟨_, hi, h1⟩, fun hb => ?_⟩
  obtain ⟨⟨p, hp, hp1⟩, hall⟩ := h2 hb
  obtain ⟨j, hj⟩ := hm p hp
  refine ⟨⟨_, hj, hp1⟩, fun a ha => ?_⟩
  obtain ⟨q, hq, hq1⟩ := hall a ha
  obtain ⟨k, hk⟩ := hm q hq
  exact ⟨_, hk, hq1⟩

/-! ## The phase-finished notice -/

/-- The phase-finished notice `n`, or the owner's word that task `id` awaits its children. -/
def isTold (n : Notice) (id : String) (e : Effect) : Bool :=
  e.kind == EffectNotice && (e.notice == n || (e.notice.kind == NoticeAwaitingChildren && e.notice.task == id))

theorem moot_not_told (n : Notice) (id : String) : ∀ e : Effect, e.kind = EffectMoot → isTold n id e = false := by
  intro e h; simp [isTold, h, EffectMoot, EffectNotice]

macro "told_kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [isTold, EffectNotice, EffectMoot, EffectOpen, EffectOweTask,
    EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds, EffectRecordDefect, EffectEndStep,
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

theorem counts_iff (T : Task) (rt : Int64) (round : Bool) (hok : (stepAt T T.«at»).2 = true)
    (hN : T.line.length < 2 ^ 62) : Counts T rt round ↔ (round || (returnPlace T rt).2) = true := by
  obtain ⟨-, -, hcf, hcn, hcr⟩ := returnPlace_spec T rt hok hN
  unfold Counts
  by_cases hr : 0 < rt
  · simp [hr, hcr hr]
  · by_cases hex : ∃ j, ImplBefore T j
    · rw [hcf hr hex]; simp [hr, hex, failedFix]
    · rw [hcn hr hex]; simp [hr, hex]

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
  intro st ti rt c reason round ended worked hti hfirst himp hok hN hsteps hw hwrt
  simp only []
  generalize hTdef : st.s.tasks.getD ti default = T at himp hok hN hsteps hw hwrt hfirst
  obtain ⟨hspec, hne, -, -, -⟩ := returnPlace_spec T rt hok hN
  have heq := returnWork_eq st ti rt c reason round ended worked (by rw [hTdef]; exact defectOf_implements rt himp)
    (returnAttested_implements c round (by rw [hTdef]; exact himp)) (by rw [hTdef]; exact hne)
  rw [hTdef] at heq
  let P := returnPlace T rt
  let T2 : Task := { T with wait := "", «at» := P.1, pass := T.pass + 1,
                            reruns := if (P.1 == T.«at») = true then T.reruns + 1 else 0 }
  let ct := if (round || P.2) = true then countRound st.s T2 st.s.pullRequest T.«at» else (T2, [])
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P.1 }
  let E := enter { st with s.tasks := putTask st.s.tasks ti ct.1 } ct.1 true c reason ended
  let R := rerunTells E.s ct.1 (P.1 == T.«at»)
  let M := if R.1 = true then markFresh E st.effects.length ct.1.id else E
  let L := rerunTail E st.effects.length ct.1.id ct.1 (P.1 == T.«at») ct.2
  have hL : L = tellsLoop (ct.2 ++ R.2) M := rfl
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  have hout : returnWork st ti rt c reason round ended worked = (emit L endE).2 := heq
  rw [hout]
  have hct : ct.1.id = T.id ∧ ct.1.«at» = P.1 ∧ ct.1.pass = T.pass + 1 ∧
      ((round || P.2) = true → ct.1.rounds = T.rounds + 1) ∧ ((round || P.2) = false → ct.1.rounds = T.rounds) ∧
      ct.1.line = T.line ∧ Quiet ct.2 := by
    by_cases hc : (round || P.2) = true
    · have hk := countRound_key st.s T2 st.s.pullRequest T.«at»
      have hq := countRound_tells st.s T2 st.s.pullRequest T.«at»
      have hct : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
      rw [hct]
      exact ⟨hk.1, hk.2.1, hk.2.2.1, fun _ => hk.2.2.2.1, fun h => (by rw [hc] at h; cases h), hk.2.2.2.2, hq⟩
    · have hct : ct = (T2, []) := by simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
      rw [hct]
      exact ⟨rfl, rfl, rfl, fun h => absurd h hc, fun _ => rfl, rfl, fun e he => by cases he⟩
  obtain ⟨hcid, hcat, hcpass, hcr1, hcr0, hcline, hq⟩ := hct
  have hwd : Working T P.1 := working_dest T rt P.1 hsteps hN hw hwrt hspec
  have hs : stepAt ct.1 ct.1.«at» = stepAt T P.1 := by rw [hcat, stepAt_congr hcline]
  have hkk : (taskIndex st.s.tasks ct.1.id).1 = ti := by rw [hcid]; exact hfirst
  obtain ⟨hfr, hkey, hdef, hst, -⟩ := enterTail_spec st ti ct.1 ct.1.id ct.2 (P.1 == T.«at») c reason ended hkk hti
    (by rw [hcid, hTdef]) (by rw [hs]; exact hwd.1) (by rw [hs]; exact hwd.2.1) (by rw [hs]; exact hwd.2.2) hq
  have hM : ∀ p : Effect → Bool, (∀ e : Effect, p { e with owe.fresh := true } = p e) → count p M = count p E := by
    intro p hp
    show count p (if R.1 = true then markFresh E st.effects.length ct.1.id else E) = count p E
    split
    · exact count_markFresh p hp E _ _
    · rfl
  have hk : key ((emit L endE).2.s.tasks.getD ti default) = key ct.1 := by rw [emit_tasks]; exact hkey
  simp only [key, Prod.mk.injEq] at hk
  have hat : ((emit L endE).2.s.tasks.getD ti default).«at» = P.1 := hk.2.1.trans hcat
  have hendDef : isDefect { endE with id := L.s.lastEffect + 1 } = false := by
    simp [isDefect, endE, EffectEndStep, EffectRecordDefect]
  have hendStart : isStart T.id { endE with id := L.s.lastEffect + 1 } = false := by
    simp [isStart, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  have hcounts := counts_iff T rt round hok hN
  have hnc : ¬ Counts T rt round → (round || P.2) = false := fun h => by
    cases hb : (round || P.2)
    · rfl
    · exact absurd (hcounts.mpr hb) h
  refine ⟨hat ▸ hspec, hk.2.2.1.trans hcpass, fun h => hk.2.2.2.1.trans (hcr1 (hcounts.mp h)),
    fun h => hk.2.2.2.1.trans (hcr0 (hnc h)), ?_, ?_, fun j hj => ?_, ?_, ?_, ?_⟩
  · show count (isStart T.id) st < count (isStart T.id) (emit L endE).2
    rw [count_emit, hendStart]
    have hmv : ∀ X : Stepping, starts ct.1.id st < starts ct.1.id X → starts T.id st < starts T.id X :=
      fun X h => hcid ▸ h
    exact hmv L hst
  · show count isDefect (emit L endE).2 = count isDefect st
    rw [count_emit, hendDef]
    exact hdef
  · rw [emit_tasks]
    exact (hfr.2.1 j hj).trans (putTask_getD_ne hj)
  · exact ⟨{ endE with id := L.s.lastEffect + 1 }, by simp [emit], rfl, rfl, hat.symm⟩
  · intro hn
    have hn' : (ended.kind != "") = true := by simpa using hn
    have htold := told_enter ended { st with s.tasks := putTask st.s.tasks ti ct.1 } ct.1 true c reason hn'
    rw [← hM (isTold ended ct.1.id) (fun _ => rfl)] at htold
    obtain ⟨e, he, hp⟩ := List.countP_pos_iff.mp (Nat.lt_of_le_of_lt (Nat.zero_le _) htold)
    refine ⟨e, mem_emit_of_mem _ (hL ▸ (tells_loop_mem (ct.2 ++ R.2) M).1 e he), ?_⟩
    simp only [isTold, Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at hp
    rw [hcid] at hp
    exact hp
  · intro hC hm hcap
    have hc : (round || P.2) = true := hcounts.mp hC
    have hct' : ct = countRound st.s T2 st.s.pullRequest T.«at» := by simp only [ct, hc, ↓reduceIte]
    have hcs := countRound_cap st.s T2 st.s.pullRequest T.«at» hm hcap
    rw [← hct'] at hcs
    have hag : capAgents st.s (capTask st.s T ((emit L endE).2.s.tasks.getD ti default).«at») =
        capAgents st.s { T2 with rounds := T2.rounds + 1, capTold := st.s.roundCap } := by
      rw [hat]; exact capAgents_congr rfl rfl
    rw [hag]
    exact capSeen_lift hcs (fun e he => (fun ⟨i, hi⟩ => ⟨i, mem_emit_of_mem _ (hL ▸ hi)⟩)
      ((tells_loop_mem (ct.2 ++ R.2) M).2 e (List.mem_append_left _ he)))

/-- info: 'Workflow.Rows.ReturnRule.return_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_rule

end Workflow.Rows.ReturnRule
