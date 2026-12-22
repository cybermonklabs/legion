import Cores.Workflow.ProofsBase
import Cores.Workflow.ProofsAttest
import Cores.Workflow.SettleRepeat

/-!
# What the settle of the attestations may move: `settle_moves_frame`

`Proofs.lean` reads `settleAttestations`, the last act of every taken report, through `settle_moves_frame`
(INFRA-6532 R4): the settle keeps the keys, `movedAt` and every task's id, only adds effects, and
leaves each task unchanged or made done, or, where it waited for its attestation or implements nothing, leaves it
waiting for attestation or emits its `end_step`, `join` or review start. The separate verifying hold identifies the pass
that wrote only the wait and can follow an ordinary attestation wait. `settled_pass` proves the single-pass frame;
`settled_settle` follows the run's passes to the output. `SettleAttest.lean` proves what the rule makes each pass do.

The settle finds a task by its id (`taskIndex` answers the first task of that id), so where two
tasks share an id, one task's pass of the loop moves the other. `settle_moves_frame` takes distinct ids;
`settle_moves_false_dup` is a plan with a shared id where the statement fails.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

namespace SettleFrame

/-! ## Lists and loops -/

theorem set_getD_self {α : Type} [Inhabited α] : ∀ (l : List α) (i : Nat), l.set i (l.getD i default) = l
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    show (a :: l).set (i + 1) ((a :: l).getD (i + 1) default) = a :: l
    rw [List.getD_cons_succ, List.set_cons_succ, set_getD_self l i]

theorem getD_set_self {α : Type} [Inhabited α] {l : List α} {i : Nat} {a : α} (h : i < l.length) :
    (l.set i a).getD i default = a := by
  simp [List.getD_eq_getElem?_getD, h]

theorem getD_set_ne {α : Type} [Inhabited α] {l : List α} {i j : Nat} {x : α} (h : i ≠ j) :
    (l.set j x).getD i default = l.getD i default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem map_id_set {l : List Task} {i : Nat} {x : Task} (h : (l.getD i default).id = x.id) :
    (l.set i x).map (·.id) = l.map (·.id) := by
  rw [List.map_set]
  conv => rhs; rw [← set_getD_self l i, List.map_set]
  rw [h]

theorem getD_id {a b : List Task} (h : b.map (·.id) = a.map (·.id)) (i : Nat) :
    (b.getD i default).id = (a.getD i default).id := by
  have h' := congrArg (fun m => m[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases hb : b[i]? <;> cases ha : a[i]? <;> simp_all <;> rfl

theorem length_of_ids {a b : List Task} (h : b.map (·.id) = a.map (·.id)) : b.length = a.length := by
  simpa using congrArg List.length h

/-- A loop that never leaves early keeps an invariant that each pass, at its place in the list, keeps. -/
theorem forIn_pos {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      ∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') :
    P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact hb
  | cons a rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have ha : l.getD pre.length default = a := by rw [← hl]; simp
    obtain ⟨b', hf, hb'⟩ := hs pre.length hn b hb
    rw [ha] at hf
    rw [List.forIn_cons, hf]
    exact ih (pre ++ [a]) b' (by rw [← hl]; simp) (by simpa using hb')

/-- A loop that may leave early keeps an invariant every pass keeps. -/
theorem forIn_inv' {α β : Type} (I : β → Prop) (f : α → β → Id (ForInStep β))
    (hf : ∀ a x, I x → ∃ y, (f a x = pure (ForInStep.yield y) ∨ f a x = pure (ForInStep.done y)) ∧ I y) :
    ∀ (xs : List α) (b : β), I b → I (forIn xs b f).run
  | [], _, hb => hb
  | a :: xs, b, hb => by
    obtain ⟨y, hy | hy, hI⟩ := hf a b hb
    · rw [List.forIn_cons, hy]
      exact forIn_inv' I f hf xs y hI
    · rw [List.forIn_cons, hy]
      exact hI

theorem taskIndex_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem taskIndex_eq (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> simp

theorem taskIndex_found {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simp only [hf]
    simpa [List.getD_eq_getElem?_getD, hj] using hp

theorem taskIndex_bound {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, _, _⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simpa [hf] using hj

/-- With distinct ids, the task of an id is the one at its own place. -/
theorem taskIndex_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {n : Nat} (hn : n < l.length) :
    taskIndex l (l.getD n default).id = (n, true) := by
  rw [taskIndex_eq]
  have hf : l.findIdx? (fun t => t.id == (l.getD n default).id) = some n := by
    rw [List.findIdx?_eq_some_iff_getElem]
    refine ⟨hn, by simp [List.getD_eq_getElem?_getD, hn], fun j hj hc => ?_⟩
    have hj' : j < l.length := by omega
    have he : (l.map (·.id))[j]'(by simpa using hj') = (l.map (·.id))[n]'(by simpa using hn) := by
      simp only [List.getElem_map]
      simpa [List.getD_eq_getElem?_getD, hn] using hc
    have := (List.Nodup.getElem_inj hN).mp he
    omega
  rw [hf]

/-! ## What a part of the settle keeps -/

/-- `y` is the task `x`, or `x` made done from passed (Go's `finishAttested`). -/
def DoneOrSame (x y : Task) : Prop :=
  y = x ∨ x.state = TaskPassed ∧ y = { x with state := TaskDone, wait := "" }

theorem DoneOrSame.refl (x : Task) : DoneOrSame x x := Or.inl rfl

theorem done_ne_passed : TaskDone ≠ TaskPassed := by decide

theorem running_ne_passed : TaskRunning ≠ TaskPassed := by decide

theorem DoneOrSame.trans {x y z : Task} (h1 : DoneOrSame x y) (h2 : DoneOrSame y z) : DoneOrSame x z := by
  rcases h1 with rfl | ⟨hx, rfl⟩
  · exact h2
  · rcases h2 with rfl | ⟨hy, -⟩
    · exact Or.inr ⟨hx, rfl⟩
    · exact absurd hy done_ne_passed

theorem DoneOrSame.of_ne {x y : Task} (h : DoneOrSame x y) (hx : x.state ≠ TaskPassed) : y = x := by
  rcases h with h | ⟨hp, -⟩
  · exact h
  · exact absurd hp hx

/-- A task that is the same or made done is held for a verifying alike (`verifyingHeld`): a holdable task made done
is no longer holdable. -/
theorem DoneOrSame.held {x y : Task} (h : DoneOrSame x y) : DoneOrSame (verifyingHeld x) (verifyingHeld y) := by
  rcases h with rfl | ⟨hp, rfl⟩
  · exact DoneOrSame.refl _
  · have hx : holdable x = true := by simp [holdable, hp]
    have hd : ¬ holdable { x with state := TaskDone, wait := "" } = true := by
      simp [holdable, TaskDone, TaskPassed, TaskRunning]
    unfold verifyingHeld
    rw [if_pos hx, if_neg hd]
    exact Or.inr ⟨hp, rfl⟩

/-- What every part of the settle keeps: the keys, `movedAt`, the tasks' ids, and the effects it found. -/
def Keep (a b : Stepping) : Prop :=
  b.s.applied = a.s.applied ∧ b.s.movedAt = a.s.movedAt ∧ b.s.tasks.map (·.id) = a.s.tasks.map (·.id) ∧
    ∃ l, b.effects = a.effects ++ l

theorem Keep.refl (a : Stepping) : Keep a a := ⟨rfl, rfl, rfl, [], by simp⟩

theorem Keep.trans {a b c : Stepping} (h1 : Keep a b) (h2 : Keep b c) : Keep a c := by
  obtain ⟨a1, m1, i1, l1, e1⟩ := h1
  obtain ⟨a2, m2, i2, l2, e2⟩ := h2
  exact ⟨a2.trans a1, m2.trans m1, i2.trans i1, l1 ++ l2, by rw [e2, e1, List.append_assoc]⟩

theorem Keep.length {a b : Stepping} (h : Keep a b) : b.s.tasks.length = a.s.tasks.length :=
  length_of_ids h.2.2.1

/-- `b` keeps `a`'s tasks as they are. -/
def Same (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.applied = a.s.applied ∧ b.s.movedAt = a.s.movedAt ∧ ∃ l, b.effects = a.effects ++ l

theorem Same.refl (a : Stepping) : Same a a := ⟨rfl, rfl, rfl, [], by simp⟩

theorem Same.trans {a b c : Stepping} (h1 : Same a b) (h2 : Same b c) : Same a c := by
  obtain ⟨t1, a1, m1, l1, e1⟩ := h1
  obtain ⟨t2, a2, m2, l2, e2⟩ := h2
  exact ⟨t2.trans t1, a2.trans a1, m2.trans m1, l1 ++ l2, by rw [e2, e1, List.append_assoc]⟩

theorem Same.keep {a b : Stepping} (h : Same a b) : Keep a b := by
  obtain ⟨t, a1, m1, l, e⟩ := h
  exact ⟨a1, m1, by rw [t], l, e⟩

/-- `b` keeps `a`, and each of its tasks is `a`'s or made done. -/
def Whole (a b : Stepping) : Prop :=
  Keep a b ∧ ∀ i, DoneOrSame (a.s.tasks.getD i default) (b.s.tasks.getD i default)

theorem Whole.refl (a : Stepping) : Whole a a := ⟨Keep.refl a, fun _ => DoneOrSame.refl _⟩

theorem Whole.trans {a b c : Stepping} (h1 : Whole a b) (h2 : Whole b c) : Whole a c :=
  ⟨h1.1.trans h2.1, fun i => (h1.2 i).trans (h2.2 i)⟩

theorem Same.whole {a b : Stepping} (h : Same a b) : Whole a b :=
  ⟨h.keep, fun i => by rw [h.1]; exact DoneOrSame.refl _⟩

/-- `b` keeps `a`, and each of its tasks is `a`'s or made done, but for task `j`. -/
def Frame (j : Nat) (a b : Stepping) : Prop :=
  Keep a b ∧ ∀ i, i ≠ j → DoneOrSame (a.s.tasks.getD i default) (b.s.tasks.getD i default)

theorem Frame.refl (j : Nat) (a : Stepping) : Frame j a a := ⟨Keep.refl a, fun _ _ => DoneOrSame.refl _⟩

theorem Frame.trans {j : Nat} {a b c : Stepping} (h1 : Frame j a b) (h2 : Frame j b c) : Frame j a c :=
  ⟨h1.1.trans h2.1, fun i hi => (h1.2 i hi).trans (h2.2 i hi)⟩

theorem Whole.frame {a b : Stepping} (h : Whole a b) (j : Nat) : Frame j a b := ⟨h.1, fun i _ => h.2 i⟩

theorem Frame.same {j : Nat} {a b c : Stepping} (h1 : Frame j a b) (h2 : Same b c) : Frame j a c :=
  h1.trans (h2.whole.frame j)

theorem frame_set (a : Stepping) (j : Nat) (x : Task) (hx : (a.s.tasks.getD j default).id = x.id) :
    Frame j a { a with s.tasks := putTask a.s.tasks j x } :=
  ⟨⟨rfl, rfl, map_id_set hx, [], by simp⟩, fun _ hi => Or.inl (getD_set_ne hi)⟩

theorem frame_of_set {j : Nat} {a c : Stepping} (x : Task) (ht : c.s.tasks = a.s.tasks.set j x)
    (hx : (a.s.tasks.getD j default).id = x.id) (ha : c.s.applied = a.s.applied) (hm : c.s.movedAt = a.s.movedAt)
    (he : ∃ l, c.effects = a.effects ++ l) : Frame j a c :=
  ⟨⟨ha, hm, by rw [ht]; exact map_id_set hx, he⟩, fun _ hi => Or.inl (by rw [ht]; exact getD_set_ne hi)⟩

/-! ### The parts that move no task -/

theorem same_emit (a : Stepping) (e : Effect) : Same a (emit a e).2 := ⟨rfl, rfl, rfl, [_], rfl⟩

theorem same_tellEnded (a : Stepping) (n : Notice) : Same a (tellEnded a n) := by
  unfold tellEnded
  split
  · exact same_emit _ _
  · exact Same.refl _

theorem same_mootOwed (a : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : Same a (mootOwed a m by_) := by
  rw [mootOwed_eq]
  exact ⟨rfl, rfl, rfl, _, rfl⟩

theorem mootOwed_tasks (a : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed a m by_).s.tasks = a.s.tasks := (same_mootOwed a m by_).1

theorem same_leftFrom (a : Stepping) (t : Task) (d : Int64) : Same a (leftFrom a t d) := by
  unfold leftFrom
  split
  · exact same_mootOwed _ _ _
  · exact Same.refl _

theorem leftFrom_tasks (a : Stepping) (t : Task) (d : Int64) : (leftFrom a t d).s.tasks = a.s.tasks :=
  (same_leftFrom a t d).1

theorem same_owe (a : Stepping) (k : EffectKind) (o : Owe) : Same a (owe a k o) := by
  rw [owe_eq]
  exact ⟨rfl, rfl, rfl, _, rfl⟩

theorem same_forgetRunningAgent (a : Stepping) (task : String) : Same a (forgetRunningAgent a task) := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq a task
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem forgetRunningAgent_tasks (a : Stepping) (task : String) : (forgetRunningAgent a task).s.tasks = a.s.tasks :=
  (same_forgetRunningAgent a task).1

theorem same_rememberRunningAgent (a : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Same a (rememberRunningAgent a t step claim) := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq a t step claim
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem same_rememberHeldRetroAgent (a : Stepping) (task : String) : Same a (rememberHeldRetroAgent a task) := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq a task
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem same_mootAgentTask (a : Stepping) (task : String) (by_ : Core.Withdrawal) :
    Same a (mootAgentTask a task by_) := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq a task by_
  rw [h]
  exact ⟨rfl, rfl, rfl, m, rfl⟩

theorem mootAgentTask_tasks (a : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask a task by_).s.tasks = a.s.tasks := (same_mootAgentTask a task by_).1

theorem same_clearRejoinedRound (a : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    Same a (clearRejoinedRound a t place step) := by
  obtain ⟨rows, linked, h⟩ := clearRejoinedRound_frame a t place step
  rw [h]
  exact ⟨rfl, rfl, rfl, [], by simp⟩

theorem frame_takeMerge (st : Stepping) (t : Task) (line : LineStep) (claim : String) (n : Notice)
    (j : Nat) (hti : taskIndex st.s.tasks t.id = (j, true)) :
    Frame j st (takeMerge st t line claim n) := by
  have hid : (st.s.tasks.getD j default).id = t.id := by
    have h := taskIndex_found (show (taskIndex st.s.tasks t.id).2 = true by rw [hti])
    rw [hti] at h
    exact h
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  rw [hti]
  generalize entryRun st.s.runs t.id t.«at» line.role = er
  obtain ⟨entry, ran⟩ := er
  dsimp only
  refine Frame.same (Frame.same ?_ (same_tellEnded _ _)) (same_emit _ _)
  exact frame_of_set { t with state := TaskVerifying } rfl hid rfl rfl ⟨[], by simp⟩

theorem frame_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (j : Nat) (hti : taskIndex st.s.tasks t.id = (j, true)) :
    Frame j st (waitAgent st t step start since) := by
  have hid : (st.s.tasks.getD j default).id = t.id := by
    have h := taskIndex_found (show (taskIndex st.s.tasks t.id).2 = true by rw [hti])
    rw [hti] at h
    exact h
  have hM := same_mootAgentTask st t.id Core.EntrySuperseded
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  refine Frame.same ?_ (same_emit _ _)
  refine frame_of_set { t with wait := WaitAgent } ?_ hid ?_ ?_ ?_
  · dsimp only [emit]
    rw [hM.1, hti]
    rfl
  · exact hM.2.1
  · exact hM.2.2.1
  · exact (hM.trans (same_emit _ _)).2.2.2

theorem same_queue (st : Stepping) (s : State) (T : Task) : Same st (queueAttestationRead st s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact Same.refl _
    | exact same_emit _ _

theorem same_tellInputHead (st : Stepping) (input source verdict head : String) :
    Same st (tellInputHead st input source verdict head) := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (Same st) (Same.refl _) ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | exact h.trans (Same.trans ⟨rfl, rfl, rfl, [], by simp⟩ (same_emit _ _))

open Lean in
/-- The stepping a record `Stepping.mk` was updated from: an update copies its source's effects unchanged. -/
def recordBase? (x : Expr) : Option Expr :=
  match x.getArg! 1 with
  | .proj ``Workflow.Stepping 1 b => some b
  | e => if e.isAppOfArity ``Workflow.Stepping.effects 1 then some e.appArg! else none

open Lean Elab Tactic Meta in
/-- One step of `Same a b` by the head of `b`: `a` itself, a part that moves no task, or a record update of a base
that keeps its tasks, keys, `movedAt` and effects. Choosing by the head keeps the unifier from unfolding the parts. -/
elab "same_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  unless tgt.isAppOfArity ``Same 2 do
    throwError "same_step: the goal is not `Same a b`"
  let a := tgt.getArg! 0
  let x ← withTransparency .none <| whnf (tgt.getArg! 1)
  if x == a then
    evalTactic (← `(tactic| exact Same.refl _))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  if n == some ``Workflow.Stepping.mk then
    let some base := recordBase? x | throwError "same_step: record effects have no base"
    withMainContext do
      let h1 ← mkFreshExprSyntheticOpaqueMVar (← mkAppM ``Same #[a, base])
      let h2 ← mkFreshExprSyntheticOpaqueMVar (← mkAppM ``Same #[base, x])
      let proof ← mkAppM ``Same.trans #[h1, h2]
      (← getMainGoal).assign proof
      replaceMainGoal [h2.mvarId!, h1.mvarId!]
      evalTactic (← `(tactic| exact ⟨rfl, rfl, rfl, [], by simp⟩))
    return
  let tac ← (match n with
    | some ``Workflow.tellEnded => `(tactic| refine Same.trans ?_ (same_tellEnded _ _))
    | some ``Workflow.owe => `(tactic| refine Same.trans ?_ (same_owe _ _ _))
    | some ``Workflow.mootOwed => `(tactic| refine Same.trans ?_ (same_mootOwed _ _ _))
    | some ``Workflow.mootAgentTask => `(tactic| refine Same.trans ?_ (same_mootAgentTask _ _ _))
    | some ``Workflow.forgetRunningAgent => `(tactic| refine Same.trans ?_ (same_forgetRunningAgent _ _))
    | some ``Workflow.rememberRunningAgent => `(tactic| refine Same.trans ?_ (same_rememberRunningAgent _ _ _ _))
    | some ``Workflow.rememberHeldRetroAgent => `(tactic| refine Same.trans ?_ (same_rememberHeldRetroAgent _ _))
    | some ``Prod.snd => `(tactic| refine Same.trans ?_ (same_emit _ _))
    | some ``Workflow.Stepping.mk => throwError "same_step: unreachable record branch"
    | _ => throwError "same_step: no rule for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic tac

theorem frame_ite {j : Nat} {a A B : Stepping} {c : Prop} {d : Decidable c}
    (hA : c → Frame j a A) (hB : ¬c → Frame j a B) : Frame j a (@ite _ c d A B) := by
  cases d with
  | isTrue h => exact hA h
  | isFalse h => exact hB h

open Lean Elab Tactic Meta in
/-- Splits `Frame j a (if c then A else B)` on `c`. `split` also runs simp over the whole target, which on `enter`
runs out of steps. -/
elab "frame_split" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  unless tgt.isAppOfArity ``Frame 3 do
    throwError "frame_split: expected Frame"
  let body ← withTransparency .none <| whnf (tgt.getArg! 2)
  unless body.isAppOfArity ``ite 5 do
    throwError "frame_split: expected if, head {body.getAppFn}, arity {body.getAppNumArgs}"
  evalTactic (← `(tactic| refine frame_ite (fun _ => ?_) (fun _ => ?_)))

open Lean Elab Tactic Meta in
elab "frame_take" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  unless tgt.isAppOfArity ``Frame 3 do
    throwError "frame_take: expected Frame"
  let body ← withTransparency .none <| whnf (tgt.getArg! 2)
  unless body.isAppOfArity ``Workflow.takeMerge 5 do
    throwError "frame_take: expected takeMerge"
  evalTactic (← `(tactic| refine Frame.trans ?_ (frame_takeMerge _ _ _ _ _ _ ?_)))

/-! ### `finishAttested` makes passed tasks done -/

theorem pass_done_step (st x q : Stepping) (n : Nat) (hn : n < st.s.tasks.length) (hW : Whole st x)
    (hpos : ∀ k, n ≤ k → x.s.tasks.getD k default = st.s.tasks.getD k default) (hq : Same x q)
    (hp : (st.s.tasks.getD n default).state = TaskPassed) :
    Whole st { q with s.tasks := putTask q.s.tasks n { q.s.tasks.getD n default with state := TaskDone, wait := "" } } ∧
    ∀ k, n + 1 ≤ k →
      (putTask q.s.tasks n { q.s.tasks.getD n default with state := TaskDone, wait := "" }).getD k default =
        st.s.tasks.getD k default := by
  have hqx : q.s.tasks = x.s.tasks := hq.1
  have hln : n < q.s.tasks.length := by rw [hqx, hW.1.length]; exact hn
  have hqn : q.s.tasks.getD n default = st.s.tasks.getD n default := by rw [hqx]; exact hpos n (Nat.le_refl n)
  refine ⟨⟨(hW.1.trans hq.keep).trans ⟨rfl, rfl, map_id_set rfl, [], by simp⟩, fun i => ?_⟩, fun k hk => ?_⟩
  · by_cases hi : i = n
    · subst hi
      show DoneOrSame _ ((q.s.tasks.set i _).getD i default)
      rw [getD_set_self hln, hqn]
      exact Or.inr ⟨hp, rfl⟩
    · show DoneOrSame _ ((q.s.tasks.set n _).getD i default)
      rw [getD_set_ne hi, hqx]
      exact hW.2 i
  · show (q.s.tasks.set n _).getD k default = _
    rw [getD_set_ne (by omega), hqx]
    exact hpos k (by omega)

theorem start_of_same {st X : Stepping} (h : Same st X) :
    (X, 0).2 = 0 ∧ Whole st (X, 0).1 ∧ ∀ k, 0 ≤ k → (X, 0).1.s.tasks.getD k default = st.s.tasks.getD k default :=
  ⟨rfl, h.whole, fun _ _ => by rw [h.1]⟩

theorem whole_finishPass (st : Stepping) : Whole st (finishPass st) := by
  unfold finishPass
  refine (forIn_pos (P := fun n (p : Stepping × Nat) => p.2 = n ∧ Whole st p.1 ∧
      ∀ k, n ≤ k → p.1.s.tasks.getD k default = st.s.tasks.getD k default) _ _ _ ?_ ?_).2.1
  · refine start_of_same ?_
    refine forIn_invariant _ st _ (Same st) (Same.refl _) ?_
    intro _ x hx
    dsimp only
    split
    · exact hx
    · refine forIn_invariant _ x _ (Same st) hx ?_
      intro _ y hy
      split
      · exact hy.trans (same_tellInputHead _ _ _ _ _)
      · exact hy
  · rintro n hn ⟨x, i⟩ ⟨hi, hW, hpos⟩
    dsimp only at hi hW hpos ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hW, fun k hk => hpos k (by omega)⟩
    · rename_i hp
      have hp' : (st.s.tasks.getD i default).state = TaskPassed := by simpa using hp
      split
      · exact ⟨_, rfl, rfl, hW.trans (same_queue _ _ _).whole,
          fun k hk => by rw [(same_queue _ _ _).1]; exact hpos k (by omega)⟩
      · obtain ⟨h1, h2⟩ := pass_done_step st x _ i hn hW hpos (same_queue _ _ _) hp'
        exact ⟨_, rfl, rfl, h1, h2⟩

theorem whole_finishRounds : ∀ (fuel : Nat) (st : Stepping), Whole st (finishRounds fuel st)
  | 0, st => Whole.refl st
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact whole_finishPass st
    · exact (whole_finishPass st).trans (whole_finishRounds fuel _)

theorem whole_finishAttested (st : Stepping) : Whole st (finishAttested st) := whole_finishRounds _ st

/-- The gate's read (`mergeAttested`): none for a task whose work is on main, else `queueAttestationRead`. -/
theorem same_gateQueue (F : Stepping) (t : Task) :
    Same F (if onMain t = true then F else queueAttestationRead F F.s t) := by
  split
  · exact Same.refl _
  · exact same_queue _ _ _

theorem whole_mergeAttested (st : Stepping) (ti : Nat) : Whole st (mergeAttested st ti).2 := by
  unfold mergeAttested
  simp only [Id.run_bind]
  split
  · rename_i r heq
    revert heq
    refine forIn_inv' (fun x : Option (Bool × Stepping) × Unit => x.1 = some r → Whole st r.2) _ ?_ _ _ ?_
    · intro _ x _
      split
      · refine ⟨_, Or.inr rfl, fun h => ?_⟩
        cases h
        exact (whole_finishAttested st).trans (same_gateQueue _ _).whole
      · exact ⟨_, Or.inl rfl, fun h => by cases h⟩
    · intro h
      cases h
  · exact (whole_finishAttested st).trans (same_gateQueue _ _).whole

/-! ### `passAttested`: the pass recorded, then the merge's gate -/

/-- `passAttested`'s first part: the task with the pass recorded, and whether its wait changed. -/
def passRecorded (st : Stepping) (ti : Nat) : Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- `passAttested`'s second part: the merge's gate, then the wait left behind. -/
def passGate (st : Stepping) (ti : Nat) (lastStep : Bool) (t : Task) (changed : Bool) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := t
  let mut changed := changed
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

def lastStepOf (t : Task) : Bool := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)

/-- `passAttested`'s first part, then `k` of the task and whether its wait changed. -/
def recordThen {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) : α := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return k t changed

theorem recordThen_eq {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) :
    recordThen st ti k = k (passRecorded st ti).1 (passRecorded st ti).2 := by
  unfold recordThen passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem passAttested_eq (st : Stepping) (ti : Nat) :
    passAttested st ti = recordThen st ti (passGate st ti (lastStepOf (st.s.tasks.getD ti default))) := by
  unfold passAttested recordThen passGate lastStepOf
  rfl

theorem passRecorded_id (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.id = (st.s.tasks.getD ti default).id := by
  unfold passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem passRecorded_state (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.state = (st.s.tasks.getD ti default).state := by
  unfold passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem passGate_eq (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    passGate st j ls t ch =
      if (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true then
        if (!(mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).1) = true then
          (true, waitAttestation (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 j)
        else if (((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).wait != "")
            = true then
          (false, { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 with
            s.tasks := putTask (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks j
              { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default with
                wait := "" } })
        else (false, (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2)
      else if ch = true then (false, { st with s.tasks := putTask st.s.tasks j { t with wait := "" } })
      else (false, st) := by
  unfold passGate
  dsimp only
  -- Named, so that `rfl` does not try to reduce the gate's ancestry read on free tasks.
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M
  rfl

theorem frame_waitAttestation (st : Stepping) (j : Nat) : Frame j st (waitAttestation st j) := by
  unfold waitAttestation
  dsimp only
  split
  · have hS := (same_mootOwed st (fun o => o.task == (st.s.tasks.getD j default).id &&
      o.place == (st.s.tasks.getD j default).«at» &&
      o.role == (stepAt (st.s.tasks.getD j default) (st.s.tasks.getD j default).«at»).1.role)
      Core.EntrySuperseded).trans (same_forgetRunningAgent _ (st.s.tasks.getD j default).id)
    exact (hS.whole.frame j).trans (frame_set _ _ _ (by rw [hS.1]))
  · exact Frame.refl _ _

theorem passGate_frame (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool)
    (ht : (st.s.tasks.getD j default).id = t.id) : Frame j st (passGate st j ls t ch).2 := by
  have hM : Frame j st (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 :=
    (frame_set _ _ _ ht).trans ((whole_mergeAttested _ j).frame j)
  rw [passGate_eq]
  -- Named, the merge's result cannot be unfolded by the unifier in the `exact`s below.
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact hM.trans (frame_waitAttestation _ j)
    · split
      · exact hM.trans (frame_set _ _ _ rfl)
      · exact hM
  · split
    · exact frame_set _ _ _ ht
    · exact Frame.refl _ _

theorem passGate_held {st : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (hj : j < st.s.tasks.length)
    (h : (passGate st j ls t ch).1 = true) :
    ((passGate st j ls t ch).2.s.tasks.getD j default).wait = WaitAttestation ∧
    (t.state ≠ TaskPassed → ((passGate st j ls t ch).2.s.tasks.getD j default).state ≠ TaskPassed) := by
  rw [passGate_eq] at h ⊢
  split at h
  · split at h
    · simp only [↓reduceIte, *]
      have hA : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks.getD j default = t :=
        getD_set_self hj
      have hW := whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
      have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
        rw [hW.1.length]; simpa [putTask] using hj
      generalize (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 = M at hW hl
      have hMj : DoneOrSame t (M.s.tasks.getD j default) := by rw [← hA]; exact hW.2 j
      unfold waitAttestation
      dsimp only
      split
      · simp only [putTask, forgetRunningAgent_tasks, mootOwed_tasks, getD_set_self hl]
        refine ⟨?_, fun hs => ?_⟩
        · first | trivial | rfl
        · rw [hMj.of_ne hs]; exact hs
      · rename_i hw
        exact ⟨by simpa using hw, fun hs => by rw [hMj.of_ne hs]; exact hs⟩
    · split at h <;> exact absurd h Bool.false_ne_true
  · split at h <;> exact absurd h Bool.false_ne_true

theorem passAttested_frame (st : Stepping) (j : Nat) :
    Frame j st (passAttested st j).2 ∧
    ((passAttested st j).1 = true → j < st.s.tasks.length →
      ((passAttested st j).2.s.tasks.getD j default).wait = WaitAttestation ∧
      ((st.s.tasks.getD j default).state ≠ TaskPassed →
        ((passAttested st j).2.s.tasks.getD j default).state ≠ TaskPassed)) := by
  rw [passAttested_eq, recordThen_eq]
  refine ⟨passGate_frame _ _ _ _ _ (passRecorded_id st j).symm, fun h hj => ?_⟩
  obtain ⟨hw, hs⟩ := passGate_held hj h
  exact ⟨hw, fun h' => hs (by rw [passRecorded_state]; exact h')⟩

/-! ### `enter` moves the task of its id only -/

theorem frame_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice)
    (hid : (st.s.tasks.getD ti default).id = t.id) : Frame ti st (holdRetro st ti t hold n) := by
  unfold holdRetro
  dsimp only [Id.run, pure, bind]
  -- One branch per shape: trying the emit's step on the branch without it unfolds `tellEnded` and `emit`.
  split
  · refine Frame.same (Frame.same ?_ (same_tellEnded _ _)) (same_emit _ _)
    exact frame_set _ _ _ hid
  · refine Frame.same ?_ (same_tellEnded _ _)
    exact frame_set _ _ _ hid

theorem frame_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (hid : (st.s.tasks.getD ti default).id = t.id) : Frame ti st (awaitChildren st ti t mb c n) := by
  unfold awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine Frame.same ?_ (same_emit _ _)
    refine Frame.same ?_ (same_emit _ _)
    exact frame_of_set { t with state := TaskAwaitingChildren } rfl hid rfl rfl ⟨[], by simp⟩

theorem frame_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (hf : (taskIndex st.s.tasks t.id).2 = true) :
    Frame (taskIndex st.s.tasks t.id).1 st (holdsStart st t mb c n).2 := by
  have hid := taskIndex_found hf
  unfold holdsStart
  dsimp only [Id.run, pure, bind]
  generalize taskIndex st.s.tasks t.id = p at hid ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only at hid ⊢
  generalize retroHoldOf st.s t = q
  obtain ⟨hold, okr⟩ := q
  dsimp only
  repeat' split
  all_goals first
    | exact frame_holdRetro _ _ _ _ _ hid
    | exact frame_awaitChildren _ _ _ _ _ _ hid
    | exact frame_set _ _ _ hid
    | exact Frame.refl _ _

theorem frame_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) (j : Nat)
    (hti : taskIndex st.s.tasks t.id = (j, true)) :
    Frame j st (enterReady st t step claim mb c reason n fromAgent failed) := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' frame_split
  -- `Same.refl` only at reducible transparency: where it fails, default transparency unfolds the step functions first.
  all_goals first
    | (frame_take
       · refine Frame.same (Frame.refl j st) ?_; repeat' same_step; try with_reducible exact Same.refl _
       · simpa only [mootOwed_tasks, mootAgentTask_tasks] using hti)
    | (refine Frame.same (Frame.refl j st) ?_; repeat' same_step; try with_reducible exact Same.refl _; done)

set_option maxHeartbeats 1000000 in
theorem frame_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hf : (taskIndex st.s.tasks t.id).2 = true) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Frame (taskIndex st.s.tasks t.id).1 st (enter st t mb c reason n) := by
  have hid := taskIndex_found hf
  have hH : Frame (taskIndex st.s.tasks t.id).1 st (holdsStart (forgetRunningAgent st t.id) t mb c n).2 := by
    have h := frame_holdsStart (forgetRunningAgent st t.id) t mb c n (by rw [forgetRunningAgent_tasks]; exact hf)
    rw [forgetRunningAgent_tasks] at h
    exact ((same_forgetRunningAgent st t.id).whole.frame _).trans h
  unfold enter
  dsimp only [Id.run, pure, bind]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = p at hH ⊢
  obtain ⟨b, st'⟩ := p
  cases b
  · dsimp only at hH ⊢
    simp only [Bool.false_eq_true, ↓reduceIte]
    have hj : (st'.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id := by
      rw [getD_id hH.1.2.2.1]
      exact hid
    have hl : (taskIndex st.s.tasks t.id).1 < st'.s.tasks.length := by
      rw [hH.1.length]
      exact taskIndex_bound hf
    have hn : (st'.s.tasks.map (·.id)).Nodup := by rw [hH.1.2.2.1]; exact hN
    have hti : taskIndex st'.s.tasks t.id = ((taskIndex st.s.tasks t.id).1, true) := by
      simpa only [hj] using taskIndex_nodup hn hl
    have hti' : taskIndex st'.s.tasks (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default).id =
        ((taskIndex st.s.tasks t.id).1, true) := by
      rw [hti]
      dsimp only
      rw [hj]
      exact hti
    frame_split
    · refine Frame.same hH ?_
      repeat' same_step
      try exact Same.refl _
    frame_split
    · frame_split
      all_goals
        refine Frame.same ?_ (same_tellEnded _ _)
        refine Frame.trans ?_ (frame_waitAgent _ _ _ _ _ _ ?_)
        · refine Frame.same hH ?_; repeat' same_step; try exact Same.refl _
        · simpa only [mootOwed_tasks] using hti'
    · exact hH.trans (frame_enterReady _ _ _ _ _ _ _ _ _ _ _ hti')
  · exact hH.same (same_rememberHeldRetroAgent _ _)

/-! ### `moveOn` and `rejoinAttester` move the task at their index only -/

theorem emit_effect {a b : Stepping} (h : ∃ l, b.effects = a.effects ++ l) (e : Effect) :
    ∃ l, (emit b e).2.effects = a.effects ++ l ∧ { e with id := b.s.lastEffect + 1 } ∈ l := by
  obtain ⟨l, hl⟩ := h
  exact ⟨l ++ [{ e with id := b.s.lastEffect + 1 }], by simp [emit, hl], by simp⟩

/-- The `end_step` a move on emits last. -/
theorem end_frame {j : Nat} {st X : Stepping} (h : Frame j st X) (w : StepRecord) :
    Frame j st (emit X { (default : Effect) with kind := EffectEndStep, step := w }).2 ∧
    ∃ l, (emit X { (default : Effect) with kind := EffectEndStep, step := w }).2.effects =
      st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task := by
  obtain ⟨l, hl, hm⟩ := emit_effect h.1.2.2.2 { (default : Effect) with kind := EffectEndStep, step := w }
  exact ⟨h.same (same_emit _ _), l, hl, _, hm, rfl, rfl⟩

/-- The run `moveOn` ends is `w`'s, passed unless `w` names a result. -/
theorem worked_task (w : StepRecord) :
    (if (w.result == "") = true then { w with result := ResultPassed } else w).task = w.task := by
  split <;> rfl

theorem end_frame_worked {j : Nat} {st X : Stepping} (h : Frame j st X) (w : StepRecord) :
    let W := if (w.result == "") = true then { w with result := ResultPassed } else w
    Frame j st (emit X { (default : Effect) with kind := EffectEndStep, step := W }).2 ∧
    ∃ l, (emit X { (default : Effect) with kind := EffectEndStep, step := W }).2.effects =
      st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task := by
  intro W
  obtain ⟨hF, l, hl, f, hf, hk, ht⟩ := end_frame h W
  exact ⟨hF, l, hl, f, hf, hk, ht.trans (worked_task w)⟩

theorem moveOn_frame (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Frame j st (moveOn st j c n w) ∧
    ((((moveOn st j c n w).s.tasks.getD j default).wait = WaitAttestation ∧
      ((st.s.tasks.getD j default).state ≠ TaskPassed →
        ((moveOn st j c n w).s.tasks.getD j default).state ≠ TaskPassed)) ∨
     ∃ l, (moveOn st j c n w).effects = st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task) := by
  obtain ⟨hF, hH⟩ := passAttested_frame st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hF hH ⊢
  obtain ⟨held, st1⟩ := p
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    generalize hT : st1.s.tasks.getD j default = T
    have hM := same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hM ⊢
    have hF2 := hF.trans (hM.whole.frame j)
    have hT2 : st2.s.tasks.getD j default = T := by rw [hM.1, hT]
    have hl1 : j < st2.s.tasks.length := by rw [hM.1, hF.1.length]; exact hj
    have hN1 : (st2.s.tasks.map (·.id)).Nodup := by rw [hM.1, hF.1.2.2.1]; exact hN
    split
    · have hX := (hF2.trans ((same_forgetRunningAgent st2 T.id).whole.frame j)).trans
        ((frame_set _ j { T with state := doneState st2.s T } (by rw [forgetRunningAgent_tasks, hT2])).same
          (same_tellEnded _ n))
      exact ⟨(end_frame_worked hX w).1, Or.inr (end_frame_worked hX w).2⟩
    · have hY := hF2.trans (frame_set st2 j { T with «at» := T.«at» + 1 } (by rw [hT2]))
      have hN2 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        rw [putTask, map_id_set (by rw [hT2])]; exact hN1
      have hti : taskIndex ({ st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } } :
          Stepping).s.tasks ({ T with «at» := T.«at» + 1 } : Task).id = (j, true) := by
        have hl2 : j < (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).length := by
          simpa [putTask] using hl1
        have := taskIndex_nodup hN2 hl2
        simp only [putTask, getD_set_self hl1] at this ⊢
        exact this
      have hE := frame_enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n (by rw [hti]) hN2
      rw [hti] at hE
      have hX := hY.trans hE
      exact ⟨(end_frame_worked hX w).1, Or.inr (end_frame_worked hX w).2⟩
  · simp only [↓reduceIte]
    split
    · exact ⟨hF.same (same_emit _ _), Or.inr (end_frame_worked hF w).2⟩
    · exact ⟨hF, Or.inl (hH rfl hj)⟩

/-- A rejoin's leaf: owed tasks mooted, task `j` put back, its entered step's round cleared, and the `join` of its id
emitted. -/
theorem rejoin_leaf (st : Stepping) (j : Nat) (m : Owed → Bool) (by_ : Core.Withdrawal) (x : Task) (place : Int64)
    (step : LineStep) (e : Effect) (hx : (st.s.tasks.getD j default).id = x.id) (hk : e.kind = EffectJoin)
    (ht : e.join.task = (st.s.tasks.getD j default).id) {P : Prop} (hp : P) :
    Frame j st (emit (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
      x place step) e).2 ∧
    ((emit (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
        x place step) e).2 = st ∨
      P ∧ ∃ l, (emit (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
        x place step) e).2.effects = st.effects ++ l ∧
        ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) := by
  have hM := same_mootOwed st m by_
  have hX : Frame j st (clearRejoinedRound { mootOwed st m by_ with s.tasks := putTask (mootOwed st m by_).s.tasks j x }
      x place step) :=
    ((hM.whole.frame j).trans (frame_set _ _ _ (by rw [hM.1]; exact hx))).same (same_clearRejoinedRound _ _ _ _)
  obtain ⟨l, hl, hm⟩ := emit_effect hX.1.2.2.2 e
  exact ⟨hX.same (same_emit _ _), Or.inr ⟨hp, l, hl, _, hm, hk, ht⟩⟩

/-! ## The wait for a verifying (`waitVerifying`) -/

/-- The wait for a verifying writes the task at `ti` alone (`Frame`). -/
theorem waitVerifying_frame (st : Stepping) (ti : Nat) : Frame ti st (waitVerifying st ti) := by
  rcases waitVerifying_cases st ti with h | ⟨-, h⟩ <;> rw [h]
  · exact Frame.refl _ _
  · exact frame_set _ _ _ rfl

theorem rejoin_frame (st : Stepping) (j : Nat) (c : Bool := false) :
    Frame j st (rejoinAttester st j c) ∧
    (rejoinAttester st j c = st ∨
      (aTaskVerifies st.s.tasks = true ∧ holdable (st.s.tasks.getD j default) = true ∧
        (st.s.tasks.getD j default).wait ≠ WaitVerifying ∧
        rejoinAttester st j c = waitVerifying st j ∧
        (rejoinAttester st j c).s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying }) ∨
      (implements (st.s.tasks.getD j default) = false ∧ aTaskVerifies st.s.tasks = false ∧
        (j < st.s.tasks.length → ((rejoinAttester st j c).s.tasks.getD j default).wait = WaitJoin) ∧
        ∃ l, (rejoinAttester st j c).effects = st.effects ++ l ∧
          ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id)) := by
  have fromJoin (out : Stepping) (hv : aTaskVerifies st.s.tasks = false)
      (leaf : Frame j st out ∧ (out = st ∨ implements (st.s.tasks.getD j default) = false ∧
        ∃ l, out.effects = st.effects ++ l ∧
          ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))
      (hw : j < st.s.tasks.length → (out.s.tasks.getD j default).wait = WaitJoin) :
      Frame j st out ∧
      (out = st ∨
        (aTaskVerifies st.s.tasks = true ∧ holdable (st.s.tasks.getD j default) = true ∧
          (st.s.tasks.getD j default).wait ≠ WaitVerifying ∧ out = waitVerifying st j ∧
          out.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying }) ∨
        (implements (st.s.tasks.getD j default) = false ∧ aTaskVerifies st.s.tasks = false ∧
          (j < st.s.tasks.length → (out.s.tasks.getD j default).wait = WaitJoin) ∧
          ∃ l, out.effects = st.effects ++ l ∧
            ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id)) := by
    obtain ⟨frame, he | ⟨hi, hjoin⟩⟩ := leaf
    · exact ⟨frame, Or.inl he⟩
    · exact ⟨frame, Or.inr (Or.inr ⟨hi, hv, hw, hjoin⟩)⟩
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨Frame.refl _ _, Or.inl rfl⟩
  split
  · rename_i hv
    refine ⟨waitVerifying_frame st j, ?_⟩
    by_cases hw : (st.s.tasks.getD j default).wait = WaitVerifying
    · exact Or.inl (waitVerifying_of_not_holdable st j (Or.inr hw))
    rcases waitVerifying_cases st j with he | ⟨hp, he⟩
    · exact Or.inl he
    · by_cases hj : j < st.s.tasks.length
      · refine Or.inr (Or.inl ⟨hv, hp, hw, rfl, ?_⟩)
        rw [he]
        exact getD_set_self hj
      · left
        rw [he]
        have hs : putTask st.s.tasks j { st.s.tasks.getD j default with wait := WaitVerifying } =
            st.s.tasks := List.set_eq_of_length_le (Nat.le_of_not_lt hj)
        rw [hs]
  · rename_i hc hv
    have hi : implements (st.s.tasks.getD j default) = false := by
      revert hc
      cases implements (st.s.tasks.getD j default) <;> simp
    have hf : aTaskVerifies st.s.tasks = false := Bool.eq_false_iff.mpr hv
    refine fromJoin _ hf ?_ ?_
    · refine rejoin_leaf st j _ _ _ _ _ _ ?_ ?_ ?_ hi <;> rfl
    · intro hj
      rw [(same_emit _ _).1, (same_clearRejoinedRound _ _ _ _).1]
      dsimp only
      simp only [putTask, mootOwed_tasks, getD_set_self hj]

/-- A frame preserves the verifier unless it replaces that task. The finish can only replace passed tasks. -/
theorem verifies_frame {x y : Stepping} {n : Nat} (hF : Frame n x y) (hv : aTaskVerifies x.s.tasks = true)
    (hn : (x.s.tasks.getD n default).state = TaskVerifying → (y.s.tasks.getD n default).state = TaskVerifying) :
    aTaskVerifies y.s.tasks = true := by
  unfold aTaskVerifies at hv ⊢
  obtain ⟨t, ht, htv⟩ := List.any_eq_true.mp hv
  change (t.state == TaskVerifying) = true at htv
  obtain ⟨m, hm, rfl⟩ := List.getElem_of_mem ht
  have hm' : m < y.s.tasks.length := by rw [hF.1.length]; exact hm
  have hmv : (x.s.tasks.getD m default).state = TaskVerifying := by
    simpa only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm, Option.getD_some] using (beq_iff_eq.mp htv)
  have hyv : (y.s.tasks.getD m default).state = TaskVerifying := by
    by_cases h : m = n
    · subst m
      exact hn hmv
    · rcases hF.2 m h with e | ⟨hp, -⟩
      · rw [e]; exact hmv
      · rw [hmv] at hp; exact absurd hp (by decide)
  apply List.any_eq_true.mpr
  refine ⟨y.s.tasks[m], List.getElem_mem hm', ?_⟩
  apply beq_iff_eq.mpr
  simpa only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hm', Option.getD_some] using hyv

/-! ### A review entered again starts its step -/

/-- An effect that starts the step of the task `id`: its start owed, or held for a busy agent or for open children. -/
def StartsTask (id : String) (f : Effect) : Prop :=
  (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧ f.owe.task = id

/-- `b` holds `a`'s effects, then at least one that starts the step of the task `id`. -/
def StartsFrom (id : String) (a b : Stepping) : Prop :=
  ∃ l, b.effects = a.effects ++ l ∧ ∃ f ∈ l, StartsTask id f

theorem StartsFrom.grow {id : String} {a b c : Stepping} (h : StartsFrom id a b)
    (hc : ∃ l, c.effects = b.effects ++ l) : StartsFrom id a c := by
  obtain ⟨l, hl, f, hf, hs⟩ := h
  obtain ⟨l', hl'⟩ := hc
  exact ⟨l ++ l', by rw [hl', hl, List.append_assoc], f, List.mem_append_left _ hf, hs⟩

theorem StartsFrom.pre {id : String} {a b c : Stepping} (h0 : ∃ l, b.effects = a.effects ++ l)
    (h : StartsFrom id b c) : StartsFrom id a c := by
  obtain ⟨l0, hl0⟩ := h0
  obtain ⟨l, hl, f, hf, hs⟩ := h
  exact ⟨l0 ++ l, by rw [hl, hl0, List.append_assoc], f, List.mem_append_right _ hf, hs⟩

theorem startsFrom_emit {id : String} {a b : Stepping} (h : ∃ l, b.effects = a.effects ++ l) (e : Effect)
    (he : StartsTask id e) : StartsFrom id a (emit b e).2 := by
  obtain ⟨l, hl, hm⟩ := emit_effect h e
  exact ⟨l, hl, _, hm, he⟩

theorem awaitChildren_starts (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    StartsFrom t.id st (awaitChildren st ti t mb c n) := by
  unfold awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine StartsFrom.grow ?_ (same_emit _ _).2.2.2
    exact startsFrom_emit ⟨[], by simp⟩ _ ⟨Or.inr (Or.inr rfl), rfl⟩

theorem StartsFrom.of_effects {id : String} {a b c : Stepping} (h : StartsFrom id a b) (he : c.effects = b.effects) :
    StartsFrom id a c := by
  unfold StartsFrom
  rw [he]
  exact h

theorem waitAgent_starts (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    StartsFrom t.id st (waitAgent st t step start since) := by
  have hM := same_mootAgentTask st t.id Core.EntrySuperseded
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  refine StartsFrom.grow ?_ (same_emit _ _).2.2.2
  refine StartsFrom.of_effects (startsFrom_emit hM.2.2.2 _ ?_) rfl
  exact ⟨Or.inr (Or.inl rfl), rfl⟩

theorem owe_starts {a b : Stepping} (h : ∃ l, b.effects = a.effects ++ l) (o : Owe) :
    StartsFrom o.task a (owe b EffectOweTask o) := by
  obtain ⟨l, hl⟩ := h
  rw [owe_eq]
  refine ⟨l ++ owedEffects b.s EffectOweTask (b.s.lastEffect + 1) o, by rw [hl, List.append_assoc], ?_⟩
  refine ⟨{ (default : Effect) with id := b.s.lastEffect + 1, kind := EffectOweTask, owe := o }, ?_, Or.inl rfl, rfl⟩
  exact List.mem_append_right _ (by unfold owedEffects; exact List.mem_cons_self)

theorem enterReady_starts (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    StartsFrom t.id st (enterReady st t step claim mb c reason n false failed) := by
  have hmb : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  simp only [Bool.not_false, ↓reduceIte, hmb, Bool.false_and, Bool.false_eq_true]
  repeat' split
  all_goals
    refine StartsFrom.grow ?_ (same_tellEnded _ _).2.2.2
    refine StartsFrom.grow ?_ (same_rememberRunningAgent _ _ _ _).2.2.2
    refine owe_starts (?_ : Same st _).2.2.2 _
    repeat' same_step

/-- The review's hold-free start: a task standing at a review is no retro and no merge, so no retro holds it. -/
theorem heldBefore_review {t : Task} (hr : (stepAt t t.«at»).1.phase = Reviewing) : (heldBefore t).2 = false := by
  unfold heldBefore
  rw [hr]
  rfl

theorem holdsStart_free (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice)
    (hhb : (heldBefore t).2 = false) :
    holdsStart st t mb c n =
      if childrenHold st t n.phase = true then (true, awaitChildren st (taskIndex st.s.tasks t.id).1 t mb c n)
      else (false, st) := by
  have hro : retroHoldOf st.s t = (default, false) := by
    unfold retroHoldOf
    simp [hhb]
  unfold holdsStart
  dsimp only [Id.run, pure, bind]
  rw [hro]
  simp [hhb]

/-- The entry of a task standing at a review starts its step: its start owed, or held for a busy agent or for open
children. -/
theorem enter_starts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hr : (stepAt t t.«at»).1.phase = Reviewing)
    (ht : st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default = t) :
    StartsFrom t.id st (enter st t mb c reason n) := by
  have hF := same_forgetRunningAgent st t.id
  have hFt : (forgetRunningAgent st t.id).s.tasks = st.s.tasks := hF.1
  unfold enter
  dsimp only [Id.run, pure, bind]
  rw [holdsStart_free _ t mb c n (heldBefore_review hr)]
  by_cases hc : childrenHold (forgetRunningAgent st t.id) t n.phase = true
  · rw [if_pos hc]
    dsimp only
    rw [if_pos rfl]
    exact StartsFrom.grow (StartsFrom.pre hF.2.2.2 (awaitChildren_starts _ _ _ _ _ _))
      (same_rememberHeldRetroAgent _ _).2.2.2
  · rw [if_neg hc]
    dsimp only
    simp only [Bool.false_eq_true, ↓reduceIte]
    rw [hFt, ht, hr]
    simp only [show (Reviewing == Accepting) = false by decide, Bool.false_eq_true, ↓reduceIte]
    split
    · repeat' split
      all_goals
        refine StartsFrom.grow ?_ (same_tellEnded _ _).2.2.2
        refine StartsFrom.pre ?_ (waitAgent_starts _ _ _ _ _)
        refine (?_ : Same st _).2.2.2
        repeat' same_step
        all_goals exact ⟨rfl, hF.2.1, hF.2.2.1, hF.2.2.2⟩
    · exact StartsFrom.pre hF.2.2.2 (enterReady_starts _ _ _ _ _ _ _ _ _ (by rw [hr]; decide))

/-- Where the task at `j` is its id's first and stands at a review, enter it with its wait ended, then restore any
held approval to the entered rows. -/
theorem reenterReview_of_index (st : Stepping) (j : Nat)
    (hk : taskIndex st.s.tasks (st.s.tasks.getD j default).id = (j, true))
    (hr : (stepAt (st.s.tasks.getD j default) (st.s.tasks.getD j default).«at»).1.phase = Reviewing) :
    reenterReview st j =
      let t := { st.s.tasks.getD j default with wait := "" }
      let entered := enter { st with s.tasks := putTask st.s.tasks j t } t false default "" default
      { entered with s.rows := keepHeldApproval (rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role) entered.s.rows } := by
  unfold reenterReview
  exact if_pos ⟨hk, hr⟩

/-- Elsewhere the review entered again leaves the stepping. -/
theorem reenterReview_of_not (st : Stepping) (j : Nat)
    (h : ¬ (taskIndex st.s.tasks (st.s.tasks.getD j default).id = (j, true) ∧
      (stepAt (st.s.tasks.getD j default) (st.s.tasks.getD j default).«at»).1.phase = Reviewing)) :
    reenterReview st j = st := by
  unfold reenterReview
  exact if_neg h

/-- With distinct ids, a review entered again has the entered state with its held approval restored. -/
theorem reenterReview_eq (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length)
    (hN : (st.s.tasks.map (·.id)).Nodup)
    (hr : (stepAt (st.s.tasks.getD j default) (st.s.tasks.getD j default).«at»).1.phase = Reviewing) :
    reenterReview st j =
      let t := { st.s.tasks.getD j default with wait := "" }
      let entered := enter { st with s.tasks := putTask st.s.tasks j t } t false default "" default
      { entered with s.rows := keepHeldApproval (rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role) entered.s.rows } :=
  reenterReview_of_index st j (taskIndex_nodup hN hj) hr

theorem taskIndex_of_ids {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq, taskIndex_eq, e l, e l', h]

section

-- The frame reads projections of the entry, not its implementation; unfolding it here exhausts elaboration.
attribute [local irreducible] Workflow.enter

/-- The review entered again of a task that is its id's first and stands at a review emits a start of its step. -/
theorem reenter_starts_of (st : Stepping) (j : Nat)
    (hk : taskIndex st.s.tasks (st.s.tasks.getD j default).id = (j, true))
    (hr : (stepAt (st.s.tasks.getD j default) (st.s.tasks.getD j default).«at»).1.phase = Reviewing) :
    StartsFrom (st.s.tasks.getD j default).id st (reenterReview st j) := by
  have hj : j < st.s.tasks.length := by
    have := taskIndex_bound (l := st.s.tasks) (id := (st.s.tasks.getD j default).id) (by rw [hk])
    rwa [hk] at this
  rw [reenterReview_of_index st j hk hr]
  change StartsFrom (st.s.tasks.getD j default).id st
    (enter { st with s.tasks := putTask st.s.tasks j { st.s.tasks.getD j default with wait := "" } }
      { st.s.tasks.getD j default with wait := "" } false default "" default)
  generalize hT : st.s.tasks.getD j default = T at hr hk ⊢
  have hti : taskIndex (putTask st.s.tasks j { T with wait := "" }) ({ T with wait := "" } : Task).id = (j, true) := by
    rw [putTask, taskIndex_of_ids (map_id_set (by rw [hT]))]
    exact hk
  refine StartsFrom.pre ⟨[], by simp⟩ (enter_starts _ { T with wait := "" } false default "" default hr ?_)
  show (putTask st.s.tasks j { T with wait := "" }).getD (taskIndex (putTask st.s.tasks j { T with wait := "" })
    ({ T with wait := "" } : Task).id).1 default = _
  rw [hti]
  simp only [putTask, getD_set_self hj]

/-- R13's stale-pass rerun of a review: the task at `j`, standing at a review, enters it again; only task `j`
moves, and a start of its step is emitted. -/
theorem reenter_frame (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hr : (stepAt (st.s.tasks.getD j default) (st.s.tasks.getD j default).«at»).1.phase = Reviewing) :
    Frame j st (reenterReview st j) ∧ StartsFrom (st.s.tasks.getD j default).id st (reenterReview st j) := by
  generalize hT : st.s.tasks.getD j default = T at hr
  have hS := frame_set st j { T with wait := "" } (by rw [hT])
  have hN2 : ((putTask st.s.tasks j { T with wait := "" }).map (·.id)).Nodup := by
    rw [putTask, map_id_set (by rw [hT])]; exact hN
  have hl2 : j < (putTask st.s.tasks j { T with wait := "" }).length := by simpa [putTask] using hj
  have hti : taskIndex (putTask st.s.tasks j { T with wait := "" }) ({ T with wait := "" } : Task).id = (j, true) := by
    have := taskIndex_nodup hN2 hl2
    simp only [putTask, getD_set_self hj] at this ⊢
    exact this
  have hE := frame_enter { st with s.tasks := putTask st.s.tasks j { T with wait := "" } } { T with wait := "" } false
    default "" default (by rw [hti]) hN2
  rw [hti] at hE
  rw [reenterReview_eq st j hj hN (by rw [hT]; exact hr), hT]
  change Frame j st
      (enter { st with s.tasks := putTask st.s.tasks j { T with wait := "" } }
        { T with wait := "" } false default "" default) ∧
    StartsFrom T.id st
      (enter { st with s.tasks := putTask st.s.tasks j { T with wait := "" } }
        { T with wait := "" } false default "" default)
  refine ⟨hS.trans hE, StartsFrom.pre hS.1.2.2.2 ?_⟩
  refine enter_starts _ { T with wait := "" } false default "" default hr ?_
  show (putTask st.s.tasks j { T with wait := "" }).getD (taskIndex (putTask st.s.tasks j { T with wait := "" })
    ({ T with wait := "" } : Task).id).1 default = _
  rw [hti]
  simp only [putTask, getD_set_self hj]

end

/-! ## The settle's loop -/

/-- One settle pass may keep the task, make a passed task done, leave it waiting for attestation, emit its end,
rejoin or review start, or record a verifying hold. -/
def Moved (st0 x : Stepping) (m : List Effect) (j : Nat) : Prop :=
  x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
  (st0.s.tasks.getD j default).state = TaskPassed ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
  (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
   (((x.s.tasks.getD j default).wait = WaitAttestation ∧ (x.s.tasks.getD j default).state ≠ TaskPassed) ∨
    ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
             (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id) ∨
             StartsTask (st0.s.tasks.getD j default).id f)) ∨
  (holdable (st0.s.tasks.getD j default) = true ∧ aTaskVerifies x.s.tasks = true ∧
    (st0.s.tasks.getD j default).wait ≠ WaitVerifying ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with wait := WaitVerifying })

theorem verifyWait_done (t : Task) :
    ({ { t with wait := WaitVerifying } with state := TaskDone, wait := "" } : Task) =
      { t with state := TaskDone, wait := "" } := by
  cases t; rfl

theorem holdable_done (t : Task) : holdable { t with state := TaskDone, wait := "" } = false := by
  simp [holdable, TaskDone, TaskPassed, TaskRunning]

theorem Moved.done {st0 x y : Stepping} {m : List Effect} {j : Nat} (h : Moved st0 x m j)
    (hd : DoneOrSame (x.s.tasks.getD j default) (y.s.tasks.getD j default))
    (hv : aTaskVerifies x.s.tasks = true → aTaskVerifies y.s.tasks = true) (l : List Effect) :
    Moved st0 y (m ++ l) j := by
  rcases hd with hd | ⟨hp, hd⟩
  · unfold Moved
    rw [hd]
    rcases h with h | h | ⟨hpre, h⟩ | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · refine Or.inr (Or.inr (Or.inl ⟨hpre, ?_⟩))
      rcases h with h | ⟨f, hf, h⟩
      · exact Or.inl h
      · exact Or.inr ⟨f, List.mem_append_left _ hf, h⟩
    · exact Or.inr (Or.inr (Or.inr ⟨h.1, hv h.2.1, h.2.2⟩))
  · rcases h with h | h | ⟨hpre, h⟩ | ⟨-, -, -, h⟩
    · rw [h] at hp hd
      exact Or.inr (Or.inl ⟨hp, hd⟩)
    · rw [h.2] at hp
      exact absurd hp done_ne_passed
    · refine Or.inr (Or.inr (Or.inl ⟨hpre, ?_⟩))
      rcases h with h | ⟨f, hf, h⟩
      · exact absurd hp h.2
      · exact Or.inr ⟨f, List.mem_append_left _ hf, h⟩
    · rw [h] at hp hd
      rw [verifyWait_done] at hd
      exact Or.inr (Or.inl ⟨hp, hd⟩)

/-- `x` keeps `st0`'s keys, `movedAt` and ids, only adds effects, and moved each task as `Moved` says. -/
def Settled (st0 x : Stepping) : Prop :=
  x.s.applied = st0.s.applied ∧ x.s.movedAt = st0.s.movedAt ∧ x.s.tasks.map (·.id) = st0.s.tasks.map (·.id) ∧
    ∃ m, x.effects = st0.effects ++ m ∧ ∀ j, Moved st0 x m j

/-- The loop's invariant after `n` passes over the tasks `S` `finishAttested` left: settled so far, and each task
from place `n` on still `S`'s or made done. -/
def Inv (st0 : Stepping) (S : List Task) (n : Nat) (x : Stepping) : Prop :=
  Settled st0 x ∧ ∀ k, n ≤ k → DoneOrSame (S.getD k default) (x.s.tasks.getD k default)

theorem Inv.skip {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x) : Inv st0 S (n + 1) x :=
  ⟨h.1, fun k hk => h.2 k (by omega)⟩

theorem Inv.step {st0 x y : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x) (hF : Frame n x y)
    (hv : aTaskVerifies x.s.tasks = true → aTaskVerifies y.s.tasks = true)
    (hn : ∀ m l, y.effects = x.effects ++ l → Moved st0 x m n → Moved st0 y (m ++ l) n) :
    Inv st0 S (n + 1) y := by
  obtain ⟨⟨ha, hmv, hid, m, hm, hM⟩, hpos⟩ := h
  obtain ⟨⟨ya, ym, yid, l, hl⟩, hrest⟩ := hF
  refine ⟨⟨ya.trans ha, ym.trans hmv, yid.trans hid, m ++ l, by rw [hl, hm, List.append_assoc], fun j => ?_⟩,
    fun k hk => (hpos k (by omega)).trans (hrest k (by omega))⟩
  by_cases hj : j = n
  · subst hj
    exact hn m l hl (hM j)
  · exact (hM j).done (hrest j hj) hv l

theorem rejoin_step {st0 x : Stepping} {S : List Task} {n : Nat} {c : Bool} (h : Inv st0 S n x)
    (hS : aTaskVerifies x.s.tasks = true → holdable (x.s.tasks.getD n default) = true →
      (x.s.tasks.getD n default).wait ≠ WaitVerifying →
      (rejoinAttester x n c).s.tasks.getD n default = { x.s.tasks.getD n default with wait := WaitVerifying } →
      DoneOrSame (st0.s.tasks.getD n default) (S.getD n default)) :
    Inv st0 S (n + 1) (rejoinAttester x n c) := by
  obtain ⟨hF, hr⟩ := rejoin_frame x n c
  have hv : aTaskVerifies x.s.tasks = true → aTaskVerifies (rejoinAttester x n c).s.tasks = true := by
    intro hv
    rcases hr with he | ⟨-, -, -, -, he⟩ | ⟨-, hf, -⟩
    · rw [he]; exact hv
    · exact verifies_frame hF hv (fun h => by rw [he]; exact h)
    · exact absurd (hf.symm.trans hv) Bool.false_ne_true
  refine h.step hF hv fun m l hl hM => ?_
  rcases hr with hr | ⟨hvx, hp, hw, -, e⟩ | ⟨hi, -, -, l', hl', f, hf, hk, ht⟩
  · rw [hr] at hl ⊢
    exact hM.done (DoneOrSame.refl _) id l
  · have hx0 : DoneOrSame (st0.s.tasks.getD n default) (x.s.tasks.getD n default) :=
      (hS hvx hp hw e).trans (h.2 n (Nat.le_refl n))
    rcases hx0 with h0 | ⟨-, h0⟩
    · exact Or.inr (Or.inr (Or.inr ⟨by rwa [h0] at hp, hv hvx, by rwa [h0] at hw, by rw [e, h0]⟩))
    · rw [h0] at hp
      revert hp
      simp [holdable, TaskDone, TaskPassed, TaskRunning]
  · rw [hl'] at hl
    have hll := List.append_cancel_left hl
    subst hll
    have hid : (x.s.tasks.getD n default).id = (st0.s.tasks.getD n default).id := getD_id h.1.2.2.1 n
    refine Or.inr (Or.inr (Or.inl ⟨?_, Or.inr ⟨f, List.mem_append_right _ hf, Or.inr (Or.inl ⟨hk, ht.trans hid⟩)⟩⟩))
    rcases hM with hM | hM | ⟨hp, -⟩ | ⟨-, -, -, hM⟩
    · rw [hM] at hi
      exact Or.inr hi
    · rw [hM.2] at hi
      exact Or.inr hi
    · exact hp
    · rw [hM] at hi
      exact Or.inr hi

theorem move_step {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default))
    (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hr : (S.getD n default).state = TaskRunning) (hw : (S.getD n default).wait = WaitAttestation)
    (c : Handoff) (e : Notice) (w : StepRecord) (hwt : w.task = (S.getD n default).id) :
    Inv st0 S (n + 1) (moveOn x n c e w) := by
  obtain ⟨hF, hm⟩ := moveOn_frame x n c e w hn hN
  have hT : S.getD n default = st0.s.tasks.getD n default := by
    rcases hS n with h0 | ⟨-, h0⟩
    · exact h0
    · rw [h0] at hw
      have hne : ("" : String) ≠ WaitAttestation := by decide
      exact absurd hw hne
  have hpre : (st0.s.tasks.getD n default).wait = WaitAttestation := by rw [← hT]; exact hw
  have hx : x.s.tasks.getD n default = S.getD n default :=
    (h.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
  have hv : aTaskVerifies x.s.tasks = true → aTaskVerifies (moveOn x n c e w).s.tasks = true :=
    fun h => verifies_frame hF h fun hnv => by rw [hx, hr] at hnv; exact absurd hnv (by decide)
  refine h.step hF hv fun m l hl _ => Or.inr (Or.inr (Or.inl ⟨Or.inl hpre, ?_⟩))
  rcases hm with ⟨hw', hs⟩ | ⟨l', hl', f, hf, hk, ht⟩
  · exact Or.inl ⟨hw', hs (by rw [hx, hr]; exact running_ne_passed)⟩
  · rw [hl'] at hl
    have hll := List.append_cancel_left hl
    subst hll
    exact Or.inr ⟨f, List.mem_append_right _ hf, Or.inl ⟨hk, by rw [ht, hwt, hT]⟩⟩

/-- The review entered again keeps `Inv`: its start is an effect of the pass. -/
theorem reenter_step {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default))
    (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hr : (S.getD n default).state = TaskRunning) (hw : (S.getD n default).wait = WaitAttestation)
    (hp : (stepAt (S.getD n default) (S.getD n default).«at»).1.phase = Reviewing) :
    Inv st0 S (n + 1) (reenterReview x n) := by
  have hT : S.getD n default = st0.s.tasks.getD n default := by
    rcases hS n with h0 | ⟨-, h0⟩
    · exact h0
    · rw [h0] at hw
      have hne : ("" : String) ≠ WaitAttestation := by decide
      exact absurd hw hne
  have hpre : (st0.s.tasks.getD n default).wait = WaitAttestation := by rw [← hT]; exact hw
  have hx : x.s.tasks.getD n default = S.getD n default :=
    (h.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact running_ne_passed)
  obtain ⟨hF, l', hl', f, hf, hst⟩ := reenter_frame x n hn hN (by rw [hx]; exact hp)
  have hv : aTaskVerifies x.s.tasks = true → aTaskVerifies (reenterReview x n).s.tasks = true :=
    fun h => verifies_frame hF h fun hnv => by rw [hx, hr] at hnv; exact absurd hnv (by decide)
  refine h.step hF hv fun m l hl _ =>
    Or.inr (Or.inr (Or.inl ⟨Or.inl hpre, Or.inr ⟨f, ?_, Or.inr (Or.inr ?_)⟩⟩))
  · rw [hl'] at hl
    have hll := List.append_cancel_left hl
    subst hll
    exact List.mem_append_right _ hf
  · rw [hx, hT] at hst
    exact hst

theorem review_of_guard {p : Phase} {b c : Bool} (h : (p == Reviewing && b && c) = true) : p = Reviewing := by
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact h.1.1

theorem guard_bools {s w : String} {c d : Bool}
    (h : ¬ (s != TaskRunning || w != WaitAttestation || c || d) = true) : s = TaskRunning ∧ w = WaitAttestation := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h
  exact ⟨h.1.1.1, h.1.1.2⟩

theorem endingOf_task (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.task = t.id := by
  unfold endingOf
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- One pass of the settle meets `Settled`. -/
theorem settled_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Settled st (settlePass st) := by
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨rfl, rfl, rfl, [], by simp, fun _ => Or.inl rfl⟩
  · have hW := whole_finishAttested st
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩
      rcases hd j with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x) _ _ _ h0 ?_).1
    intro n hn x hx
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hx.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hx.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hx.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, rejoin_step hx (fun _ _ _ _ => hW.2 n)⟩
    split
    · exact ⟨_, rfl, hx.skip⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := guard_bools hB
    have hS := hW.2
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact hx.skip
      | with_reducible exact rejoin_step hx (fun _ _ _ _ => hS n)
      | with_reducible exact move_step hx hS hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _)
      | (rename_i hg; exact reenter_step hx hS hxl hxN hr hw (review_of_guard hg))

theorem pass_idle (st : Stepping) (h : st.s.attests = false ∨ st.s.lingers = true) : settlePass st = st := by
  unfold settlePass
  rcases h with h | h <;> simp [h]

/-- The task at the start of pass `k` is either the original task, or the result of an ordinary attestation wait.
That pass has a verifier and writes only the wait on this task. Later passes leave that task value in the output. -/
def HoldBy (a : Stepping) (j n : Nat) (out : Task) : Prop :=
  ∃ k, k < n ∧
    let before := SettleRepeat.passes k a
    let t := before.s.tasks.getD j default
    (t = a.s.tasks.getD j default ∨
      (((a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false) ∧
        t.wait = WaitAttestation ∧ t.state ≠ TaskPassed)) ∧
    holdable t = true ∧ t.wait ≠ WaitVerifying ∧ aTaskVerifies (settlePass before).s.tasks = true ∧
    (settlePass before).s.tasks.getD j default = { t with wait := WaitVerifying } ∧
    out = { t with wait := WaitVerifying }

/-- The verifying hold belongs to an actual pass of the repeated settle, not just to a task with the right wait. -/
def RepeatedHold (a : Stepping) (out : List Task) (j : Nat) : Prop :=
  ∃ n, (SettleRepeat.passes n a).s.tasks = out ∧ HoldBy a j n (out.getD j default)

theorem RepeatedHold.wait_eq {a : Stepping} {out : List Task} {j : Nat} (h : RepeatedHold a out j) :
    (out.getD j default).wait = WaitVerifying := by
  obtain ⟨n, -, k, -, -, -, -, -, -, e⟩ := h
  rw [e]

theorem RepeatedHold.eq_of_not_ordinary {a : Stepping} {out : List Task} {j : Nat}
    (h : RepeatedHold a out j)
    (hn : ¬ ((a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false)) :
    out.getD j default = { a.s.tasks.getD j default with wait := WaitVerifying } := by
  obtain ⟨n, -, k, -, hp | ⟨hp, -⟩, -, -, -, -, e⟩ := h
  · rw [e, hp]
  · exact absurd hp hn

/-- The original movement alternatives, or a verifying hold from one of the first `n` passes. -/
def MovedR (st0 x : Stepping) (m : List Effect) (j n : Nat) : Prop :=
  x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
  (st0.s.tasks.getD j default).state = TaskPassed ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
  (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
   (((x.s.tasks.getD j default).wait = WaitAttestation ∧ (x.s.tasks.getD j default).state ≠ TaskPassed) ∨
    ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
             (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id) ∨
             StartsTask (st0.s.tasks.getD j default).id f)) ∨
  HoldBy st0 j n (x.s.tasks.getD j default)

private theorem HoldBy.next {a : Stepping} {j n : Nat} {u v : Task}
    (h : HoldBy a j n u) (he : v = u) : HoldBy a j (n + 1) v := by
  obtain ⟨k, hk, h⟩ := h
  rw [he]
  exact ⟨k, by omega, h⟩

/-- Extend the frame by one real pass. A new hold uses the current pass input; an unchanged hold keeps the earlier
witness. -/
private theorem MovedR.step {a b : Stepping} {m l : List Effect} {j n : Nat}
    (h1 : MovedR a b m j n) (h2 : Moved b (settlePass b) l j)
    (hb : SettleRepeat.passes n a = b)
    (hid : (b.s.tasks.getD j default).id = (a.s.tasks.getD j default).id) :
    MovedR a (settlePass b) (m ++ l) j (n + 1) := by
  have hold (hp : ((b.s.tasks.getD j default).wait = WaitAttestation ∨
      implements (b.s.tasks.getD j default) = false)) :
      (a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false := by
    rcases h1 with he | ⟨-, he⟩ | ⟨hpre, -⟩ | ⟨k, -, hpre, -, -, -, -, he⟩
    · rwa [he] at hp
    · rw [he] at hp
      rcases hp with hw | hi
      · exact absurd hw (by decide : ("" : String) ≠ WaitAttestation)
      · exact Or.inr hi
    · exact hpre
    · rcases hpre with hsame | ⟨hpre, -⟩
      · rw [he, hsame] at hp
        rcases hp with hw | hi
        · exact absurd hw (by decide : WaitVerifying ≠ WaitAttestation)
        · exact Or.inr hi
      · exact hpre
  rcases h2 with he | ⟨hp, he⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | ⟨hh, hv, hnw, he⟩
  · rcases h1 with h | ⟨hp, h⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | h
    · exact Or.inl (he.trans h)
    · exact Or.inr (Or.inl ⟨hp, he.trans h⟩)
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inl (by rwa [he])⟩))
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inr ⟨f, List.mem_append_left _ hf, hkind⟩⟩))
    · exact Or.inr (Or.inr (Or.inr (h.next he)))
  · rcases h1 with h | ⟨-, h⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | ⟨k, -, hpre, -, -, -, -, h⟩
    · rw [h] at hp he
      exact Or.inr (Or.inl ⟨hp, he⟩)
    · rw [h] at hp
      exact absurd hp done_ne_passed
    · exact absurd hp hw.2
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inr ⟨f, List.mem_append_left _ hf, hkind⟩⟩))
    · rw [h] at hp he
      rcases hpre with hsame | ⟨-, -, hnp⟩
      · rw [hsame] at hp he
        rw [verifyWait_done] at he
        exact Or.inr (Or.inl ⟨hp, he⟩)
      · exact absurd hp hnp
  · exact Or.inr (Or.inr (Or.inl ⟨hold hpre, Or.inl hw⟩))
  · refine Or.inr (Or.inr (Or.inl ⟨hold hpre, Or.inr ⟨f, List.mem_append_right _ hf, ?_⟩⟩))
    rwa [← hid]
  · have newHold (hpre : b.s.tasks.getD j default = a.s.tasks.getD j default ∨
        (((a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false) ∧
          (b.s.tasks.getD j default).wait = WaitAttestation ∧ (b.s.tasks.getD j default).state ≠ TaskPassed)) :
        HoldBy a j (n + 1) ((settlePass b).s.tasks.getD j default) := by
      refine ⟨n, Nat.lt_succ_self n, ?_⟩
      dsimp only
      rw [hb]
      exact ⟨hpre, hh, hnw, hv, he, he⟩
    rcases h1 with h | ⟨-, h⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | h
    · exact Or.inr (Or.inr (Or.inr (newHold (Or.inl h))))
    · rw [h, holdable_done] at hh
      exact absurd hh Bool.false_ne_true
    · exact Or.inr (Or.inr (Or.inr (newHold (Or.inr ⟨hpre, hw⟩))))
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inr ⟨f, List.mem_append_left _ hf, hkind⟩⟩))
    · obtain ⟨k, -, -, -, -, -, -, h⟩ := h
      exact absurd (congrArg Task.wait h) hnw

/-- `x` keeps `st0`'s keys, `movedAt` and ids, only adds effects, and moved each task as `MovedR` says. -/
def SettledR (st0 x : Stepping) : Prop :=
  x.s.applied = st0.s.applied ∧ x.s.movedAt = st0.s.movedAt ∧ x.s.tasks.map (·.id) = st0.s.tasks.map (·.id) ∧
    ∃ m, x.effects = st0.effects ++ m ∧
      ∃ n, SettleRepeat.passes n st0 = x ∧ ∀ j, MovedR st0 x m j n

private theorem settled_passes (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ n, let x := SettleRepeat.passes n st
      x.s.applied = st.s.applied ∧ x.s.movedAt = st.s.movedAt ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
        ∃ m, x.effects = st.effects ++ m ∧ ∀ j, MovedR st x m j n
  | 0 => ⟨rfl, rfl, rfl, [], by simp [SettleRepeat.passes], fun _ => Or.inl rfl⟩
  | n + 1 => by
    dsimp only
    rw [SettleRepeat.passes_succ']
    let x := SettleRepeat.passes n st
    obtain ⟨ha, hmv, hid, m, hm, hM⟩ := settled_passes st hN n
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hid]; exact hN
    obtain ⟨ha', hmv', hid', l, hl, hM'⟩ := settled_pass x hxN
    exact ⟨ha'.trans ha, hmv'.trans hmv, hid'.trans hid, m ++ l, by rw [hl, hm, List.append_assoc],
      fun j => (hM j).step (hM' j) rfl (getD_id hid j)⟩

private theorem passes_add (a : Stepping) (n k : Nat) :
    SettleRepeat.passes (n + k) a = SettleRepeat.passes k (SettleRepeat.passes n a) := by
  induction n generalizing a with
  | zero => simp [SettleRepeat.passes]
  | succ n ih => simpa only [Nat.succ_add, SettleRepeat.passes] using ih (settlePass a)

/-- The settle runs a finite prefix of actual passes. The per-pass frame induction records which pass wrote a hold. -/
theorem settled_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettledR st (settleAttestations st) := by
  obtain ⟨n, hn⟩ := SettleRepeat.settle_rel (fun _ => True) (fun _ _ => True.intro)
    (fun a b => ∃ n, SettleRepeat.passes n a = b)
    (fun _ => ⟨0, rfl⟩)
    (fun a b c ⟨n, hb⟩ ⟨k, hc⟩ => ⟨n + k, by rw [passes_add, hb, hc]⟩)
    (fun _ _ => ⟨1, rfl⟩) st True.intro
  rw [← hn]
  obtain ⟨ha, hmv, hid, m, hm, hM⟩ := settled_passes st hN n
  exact ⟨ha, hmv, hid, m, hm, n, rfl, hM⟩

theorem settle_idle (st : Stepping) (h : st.s.attests = false ∨ st.s.lingers = true) : settleAttestations st = st :=
  SettleRepeat.settle_of_pass_eq (pass_idle st h)

theorem Moved.stated {st0 x : Stepping} {m : List Effect} {j : Nat} (h : Moved st0 x m j) :
    x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
    (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
     ((x.s.tasks.getD j default).wait = WaitAttestation ∨
      ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
               (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id) ∨
               ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                 f.owe.task = (st0.s.tasks.getD j default).id))) ∨
    (holdable (st0.s.tasks.getD j default) = true ∧ aTaskVerifies x.s.tasks = true ∧
      (st0.s.tasks.getD j default).wait ≠ WaitVerifying ∧
      x.s.tasks.getD j default = { st0.s.tasks.getD j default with wait := WaitVerifying }) := by
  rcases h with h | h | ⟨hp, ⟨hw, -⟩ | hf⟩ | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h.2)
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inl hw⟩))
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inr hf⟩))
  · exact Or.inr (Or.inr (Or.inr h))

theorem MovedR.stated {st0 x : Stepping} {m : List Effect} {j n : Nat}
    (h : MovedR st0 x m j n) (hx : SettleRepeat.passes n st0 = x) :
    x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
    (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
     ((x.s.tasks.getD j default).wait = WaitAttestation ∨
      ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
               (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id) ∨
               ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                 f.owe.task = (st0.s.tasks.getD j default).id))) ∨
    RepeatedHold st0 x.s.tasks j := by
  rcases h with h | h | ⟨hp, ⟨hw, -⟩ | hf⟩ | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h.2)
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inl hw⟩))
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inr hf⟩))
  · exact Or.inr (Or.inr (Or.inr ⟨n, congrArg (fun st => st.s.tasks) hx, h⟩))

def dupStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, implements := true }

def dupTask : Task := { (default : Task) with id := "x", line := [dupStep], «at» := 1, state := TaskRunning }

/-- Two running tasks of id `x` on an attesting plan: the first waits for nothing, the second for its attestation,
its implementer row at place 1 completed, so its work stands (doc.go:653). -/
def dupCase : Stepping :=
  { s := { (default : State) with
      attests := true, tasks := [dupTask, { dupTask with wait := WaitAttestation }],
      rows := [{ (default : Row) with task := "x", place := 1, role := Implementer, completed := 1 }] },
    effects := [], «at» := 0 }

/-- `dupCase`'s second task alone. -/
def soloCase : Stepping :=
  { dupCase with s.tasks := [{ dupTask with wait := WaitAttestation }] }

/-- A rejected attester whose rejoin is held only when the other task verifies. -/
private def rejoinHoldCase (other : TaskState) : Stepping :=
  let review : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }
  let attester := { dupTask with line := [review], wait := WaitAttestation }
  let otherTask : Task := { (default : Task) with id := "other", state := other }
  let row : Row := { (default : Row) with task := "x", place := 1, role := Reviewer, completed := 1, verdict := VerdictFail }
  { dupCase with s.tasks := [attester, otherTask], s.rows := [row] }

/-- The repeating settle witnesses the exact hold on the first pass. -/
example : RepeatedHold (rejoinHoldCase TaskVerifying) (settleAttestations (rejoinHoldCase TaskVerifying)).s.tasks 0 := by
  refine ⟨2, by decide +kernel, 0, by decide, Or.inl rfl, ?_⟩
  decide +kernel

/-- With no verifier the same rejoin emits a join and waits for it, rather than writing a verifying wait. -/
example :
    let out := settleAttestations (rejoinHoldCase TaskDone)
    (out.s.tasks.getD 0 default).wait = WaitJoin ∧
      out.effects.any (fun e => e.kind == EffectJoin && e.join.task == "x") = true := by
  decide +kernel

/-! ## The release of held retros and the join of carried joins keep every task's id -/

private theorem forIn_val_inv {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1
    | done y => exact h1

private theorem forIn_range_val_inv {β : Type} (P : β → Prop) {n : Nat} {init : β}
    {f : Nat → β → Id (ForInStep β)} (h0 : P init) (hf : ∀ i b, P b → P (Id.run (f i b)).value) :
    P (Id.run (forIn [:n] init f)) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact forIn_val_inv P h0 hf

private theorem stepAt_no_line {t : Task} {p : Int64} (h : t.line = []) : (stepAt t p).2 = false := by
  unfold stepAt
  rw [h]
  split
  · rfl
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, List.length_nil] at hc
    exact absurd (Int64.le_trans (Int64.not_lt.mp hc.1) (Int64.not_lt.mp hc.2)) (by decide)

/-- The release of the held retros keeps every task's id. -/
theorem releaseHeldRetro_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (releaseHeldRetro st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let P : Stepping → Prop := fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id)
  unfold Workflow.releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  refine forIn_range_val_inv P rfl fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  split
  · exact hb
  rename_i hguard
  split
  · exact hb
  generalize retroHoldOf b.s (b.s.tasks.getD ti default) = q
  obtain ⟨hold, holds⟩ := q
  dsimp only
  split
  · exact ((frame_holdRetro b ti _ hold default rfl).1.2.2.1).trans hb
  · have hstep : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hguard
      simpa using hguard.1
    have hlt : ti < b.s.tasks.length := by
      by_cases hn : ti < b.s.tasks.length
      · exact hn
      · have hd0 : b.s.tasks.getD ti default = default := by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none]
        rw [hd0, stepAt_no_line rfl] at hstep
        exact absurd hstep (by decide)
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id) =
        b.s.tasks.map (·.id) := map_id_set rfl
    have hlt' : ti < (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).getD ti default =
        { b.s.tasks.getD ti default with state := TaskRunning } := getD_set_self hlt
    have hN2 : ((putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id)).Nodup := by
      rw [hids2, hb]; exact hN
    have hidx : taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
        (b.s.tasks.getD ti default).id = (ti, true) := by
      have h1 := taskIndex_nodup hN2 hlt'
      rw [hget] at h1
      exact h1
    have hf : (taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
        (b.s.tasks.getD ti default).id).2 = true := by rw [hidx]
    exact ((frame_enter _ _ _ _ _ _ hf hN2).1.2.2.1).trans (hids2.trans hb)

/-- The carried joins keep every task's id. -/
theorem joinCarried_ids (st : Stepping) : (joinCarried st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let P : Stepping → Prop := fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id)
  unfold Workflow.joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  refine forIn_range_val_inv P rfl fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  generalize stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at» = q
  obtain ⟨step, ok⟩ := q
  dsimp only
  split
  · exact hb
  · show (putTask b.s.tasks ti { b.s.tasks.getD ti default with joinUnqueued := false }).map (·.id) = _
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with joinUnqueued := false }).map (·.id) =
        b.s.tasks.map (·.id) := map_id_set rfl
    exact hids2.trans hb

end SettleFrame

open SettleFrame in
/--
INFRA-6532 R4, what the settle of the attestations may move. On a plan that does not attest, or a tree that lingers,
it is nothing. Else it keeps the keys, `movedAt` and every task's id, only adds effects `m`, and leaves each task
as it was, or made done with its wait cleared (Go's `finishAttested`, which reads no wait), or, only where the task
waited for its attestation or implements nothing, waiting for its attestation or moved by an emitted end, join or
review start. `RepeatedHold` identifies a pass with a verifier that writes only the task's wait to `WaitVerifying`,
directly or after an ordinary attestation wait. `settle_moves` in `SettleAttest.lean` states what each pass must do.
`hN` is the input State's distinct-task-ids contract. The runner loads `State.tasks` from the
`plan_tasks` rows of `State.generation` only (`TestLoadOnlyIncludesTasksOfTheCurrentGeneration`,
`infra-3570/co-composed` at `c693bf2499b7`); the State type alone does not enforce that.
`register_plan` reads plans through
`plan.FromBlocks` (`packages/daemon/internal/api/plan.go:417`), which refuses a repeated id across
task or role blocks (`packages/daemon/internal/plan/blocks.go:46-53,66-69`; tested in
`packages/daemon/internal/plan/plan_test.go:294-302`). The store also keys `plan_tasks` by
`(issue, generation, task)` (`packages/daemon/internal/store/migrations/20261117034837_issue_plans.up.sql:75-95`).
The hypothesis is not implied by the Lean State type: `settle_moves_false_dup` shows why it is needed.
-/
theorem settle_moves_frame (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    let out := settleAttestations st
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      ∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
                      ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                        f.owe.task = (st.s.tasks.getD j default).id))) ∨
           RepeatedHold st out.s.tasks j := by
  intro out
  obtain ⟨ha, hm, hid, m, he, n, hx, hM⟩ := settled_settle st hN
  exact ⟨settle_idle st, ha, hm, hid, m, he, fun j => (hM j).stated hx⟩

open SettleFrame in
/-- `settle_moves_frame` of one pass of the settle (`settlePass`), which `settle_moves` reads. -/
theorem pass_moves_frame (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    let out := settlePass st
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      ∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
                      ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                        f.owe.task = (st.s.tasks.getD j default).id))) ∨
           (holdable (st.s.tasks.getD j default) = true ∧
            aTaskVerifies out.s.tasks = true ∧ (st.s.tasks.getD j default).wait ≠ WaitVerifying ∧
            out.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying }) := by
  intro out
  obtain ⟨ha, hm, hid, m, he, hM⟩ := settled_pass st hN
  exact ⟨pass_idle st, ha, hm, hid, m, he, fun j => (hM j).stated⟩

/--
Without distinct ids `settle_moves_frame`'s statement fails: in `dupCase` the second task's pass of the settle finds
the first task by their shared id and moves it on. The first task implements and waited for nothing, and ends passed.
-/
theorem settle_moves_false_dup :
    ¬ ∀ st : Stepping,
      let out := settleAttestations st
      ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
      out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∃ m, out.effects = st.effects ++ m ∧
        ∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
             out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
             (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
              ((out.s.tasks.getD j default).wait = WaitAttestation ∨
               ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                        (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
                        ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                          f.owe.task = (st.s.tasks.getD j default).id))) ∨
             SettleFrame.RepeatedHold st out.s.tasks j := by
  intro h
  obtain ⟨-, -, -, -, m, -, hj⟩ := h SettleFrame.dupCase
  have h0 : ((settleAttestations SettleFrame.dupCase).s.tasks.getD 0 default).state = TaskPassed := by decide
  rcases hj 0 with h1 | h1 | ⟨hp, -⟩ | hh
  · have h2 := congrArg Task.state h1
    rw [h0] at h2
    exact absurd h2 (by decide)
  · have h2 := congrArg Task.state h1
    rw [h0] at h2
    exact absurd h2 (by decide)
  · rcases hp with hp | hp
    · exact absurd hp (by decide)
    · exact absurd hp (by decide)
  · exact absurd hh.wait_eq (by decide)

/-- With distinct ids the third case is reached: alone, the task that waits for its attestation is moved on, ends
passed, and an `end_step` names it. -/
theorem settle_moves_coverage :
    (SettleFrame.soloCase.s.tasks.map (·.id)).Nodup ∧
    ((settleAttestations SettleFrame.soloCase).s.tasks.getD 0 default).state = TaskPassed ∧
    (settleAttestations SettleFrame.soloCase).effects.any
      (fun f => f.kind == EffectEndStep && f.step.task == "x") = true := by
  decide

/-- info: 'Workflow.settle_moves_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_moves_frame

/--
info: 'Workflow.settle_moves_false_dup' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_false_dup

/--
info: 'Workflow.settle_moves_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_coverage

end Workflow
