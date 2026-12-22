import Cores.Workflow.GateRules
import Cores.Workflow.ProofsBase
import Cores.Workflow.ProofsAttest
import Cores.Workflow.ProofsReturn
import Cores.Workflow.SettleRepeat

/-!
# What the settle of the attestations may move: `settle_moves_frame`

`Proofs.lean` reads `settleAttestations`, the last act of every taken report, through `settle_moves_frame`
(INFRA-6532 R4): the settle keeps the keys, `movedAt` and every task's id, only adds effects, and
leaves each task unchanged or made done, or, where it waited for its attestation or implements nothing, leaves it
waiting for attestation or emits its `end_step` or `join`. The separate verifying hold identifies the actual pass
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
    let head := passHead st.s.rows t step row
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
    let head := passHead st.s.rows t step row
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
  · split <;> rfl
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
  · split <;> rfl
  · rfl

theorem passRecorded_state (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.state = (st.s.tasks.getD ti default).state := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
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


theorem passRecorded_at (st : Stepping) (j : Nat) :
    (SettleFrame.passRecorded st j).1.«at» = (st.s.tasks.getD j default).«at» := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- `passAttested` keeps the place of the task it passes. -/
theorem passAttested_at (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    ((passAttested st j).2.s.tasks.getD j default).«at» = (st.s.tasks.getD j default).«at» := by
  have hr := passRecorded_at st j
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  generalize SettleFrame.passRecorded st j = p at hr ⊢
  obtain ⟨t, ch⟩ := p
  dsimp only at hr ⊢
  rw [SettleFrame.passGate_eq]
  have hA : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks.getD j default = t :=
    SettleFrame.getD_set_self hj
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  generalize (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j) = M at hW hl ⊢
  have hMj : SettleFrame.DoneOrSame t (M.2.s.tasks.getD j default) := by rw [← hA]; exact hW.2 j
  have hMat : (M.2.s.tasks.getD j default).«at» = t.«at» := by
    rcases hMj with h | ⟨_, h⟩ <;> rw [h]
  split
  · split
    · unfold waitAttestation
      dsimp only
      split
      · simp only [putTask, (SettleFrame.same_forgetRunningAgent _ _).1, SettleFrame.mootOwed_tasks,
          SettleFrame.getD_set_self hl, hMat, hr]
      · rw [hMat, hr]
    · split
      · simp only [putTask, SettleFrame.getD_set_self hl, hMat, hr]
      · rw [hMat, hr]
  · split
    · simp only [putTask, SettleFrame.getD_set_self hj, hr]
    · rfl

theorem eq_of_not_bne' {a b : String} (h : ¬ (a != b) = true) : a = b := by simpa using h

theorem wait_set_self {l : List Task} {i : Nat} {R : Task} (hR : R.wait = "") :
    ((l.set i R).getD i default).wait = "" := by
  by_cases hi : i < l.length
  · rw [SettleFrame.getD_set_self hi]
    exact hR
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    simp [List.getD_eq_getElem?_getD, Nat.le_of_not_gt hi]
    rfl

set_option backward.split false in
/-- A move that does not hold the task for its attestation leaves the task waiting for nothing. -/
theorem passAttested_clears (st : Stepping) (ti : Nat) :
    (passAttested st ti).1 = false → ((passAttested st ti).2.s.tasks.getD ti default).wait = "" := by
  unfold passAttested
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals dsimp only
  all_goals intro hb
  all_goals first
    | exact absurd hb (by decide)
    | (dsimp only [putTask]; with_reducible exact wait_set_self rfl)
    | with_reducible exact eq_of_not_bne' (by assumption)
    | contradiction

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
    {reason : String} (hid : (st.s.tasks.getD ti default).id = t.id) :
    Frame ti st (awaitChildren st ti t mb c n reason) := by
  unfold awaitChildren
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine Frame.same ?_ (same_emit _ _)
    refine Frame.same ?_ (same_emit _ _)
    exact frame_of_set { t with state := TaskAwaitingChildren } rfl hid rfl rfl ⟨[], by simp⟩

theorem frame_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) {reason : String}
    (hf : (taskIndex st.s.tasks t.id).2 = true) :
    Frame (taskIndex st.s.tasks t.id).1 st (holdsStart st t mb c n reason).2 := by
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
    Frame j st (enterReady st t step claim mb c reason n fromAgent failed fresh) := by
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
    (hf : (taskIndex st.s.tasks t.id).2 = true) (hN : (st.s.tasks.map (·.id)).Nodup) (fresh : Bool := false) :
    Frame (taskIndex st.s.tasks t.id).1 st (enter st t mb c reason n fresh) := by
  have hid := taskIndex_found hf
  have hH : Frame (taskIndex st.s.tasks t.id).1 st (holdsStart (forgetRunningAgent st t.id) t mb c n reason).2 := by
    have h := frame_holdsStart (forgetRunningAgent st t.id) t mb c n (reason := reason)
      (by rw [forgetRunningAgent_tasks]; exact hf)
    rw [forgetRunningAgent_tasks] at h
    exact ((same_forgetRunningAgent st t.id).whole.frame _).trans h
  unfold enter
  dsimp only [Id.run, pure, bind]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n reason = p at hH ⊢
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

theorem moveOnPrimary_frame (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Frame j st (moveOnPrimary st j c n w) := by
  have hF := (passAttested_frame st j).1
  unfold moveOnPrimary
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hF ⊢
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
      split
      · exact hX.same (same_emit _ _)
      · exact hX
    · have hY := hF2.trans (frame_set st2 j { T with «at» := T.«at» + 1 } (by rw [hT2]))
      have hN2 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        rw [putTask, map_id_set (by rw [hT2])]; exact hN1
      have hti : taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }) T.id = (j, true) := by
        have hl2 : j < (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).length := by
          simpa [putTask] using hl1
        have h := taskIndex_nodup hN2 hl2
        simpa only [putTask, getD_set_self hl1] using h
      have hE := frame_enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n (by rw [hti]) hN2
      rw [hti] at hE
      have hX := hY.trans hE
      split
      · exact hX.same (same_emit _ _)
      · exact hX
  · simp only [↓reduceIte]
    split
    · exact hF.same (same_emit _ _)
    · exact hF

private theorem settlePure {α : Type} (x : α) : (pure x : Id α) = x := rfl
private theorem settleRun {α : Type} (x : Id α) : Id.run x = x := rfl
private theorem settleBind {α β : Type} (x : Id α) (f : α → Id β) : (x >>= f) = f x := rfl

theorem same_ciTell (x : Stepping) (place : Int64) (t : Task) (why : String) : Same x (ciTell x place t why) := by
  unfold ciTell
  cases h : stepAt t place with
  | mk step held =>
    cases held <;> simp only [Bool.not_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    · exact Same.refl _
    · exact same_emit _ _

private theorem same_ciOwner (x : Stepping) (t : Task) (head check detail : String) :
    Same x (ciOwner x t head check detail) := by
  unfold ciOwner
  by_cases h : x.s.told.contains (ciMark x.s t ToldCIFailure head check) = true
  · simp only [h, ↓reduceIte]
    exact Same.refl _
  · simp only [h, ↓reduceIte]
    exact ⟨rfl, rfl, rfl, [_], rfl⟩

private theorem resumeCIPass_frame (x : Stepping) (i : Nat) (c : Handoff)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) :
    Frame i x (resumeCIPass x i c) := by
  unfold resumeCIPass
  let T := { x.s.tasks.getD i default with wait := "" }
  have hF := frame_set x i T rfl
  exact hF.trans (moveOnPrimary_frame _ _ _ _ _ (by rw [hF.1.length]; exact hi)
    (by rw [hF.1.2.2.1]; exact hn))

private theorem enterCI_written_frame (x : Stepping) (i : Nat) (task : Task) (back : Bool) (why : String)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) (ht : (x.s.tasks.getD i default).id = task.id) :
    Frame i x (enterCI { x with s.tasks := putTask x.s.tasks i task } task back why) := by
  let moved := { x with s.tasks := putTask x.s.tasks i task }
  have hm : moved.s.tasks.map (·.id) = x.s.tasks.map (·.id) := map_id_set ht
  have hlen : i < moved.s.tasks.length := by simpa [moved, putTask] using hi
  have hN : (moved.s.tasks.map (·.id)).Nodup := by rwa [hm]
  have hti : taskIndex moved.s.tasks task.id = (i, true) := by
    have h := taskIndex_nodup hN hlen
    simpa only [moved, putTask, getD_set_self hi] using h
  change Frame i x (enterCI moved task back why)
  have hF := frame_enter moved task back default why default (by rw [hti]) hN
  rw [hti] at hF
  unfold enterCI
  refine (frame_set x i task ht).trans ⟨⟨hF.1.1, hF.1.2.1, hF.1.2.2.1, _, rfl⟩, hF.2⟩

theorem wakeCIAttester_frame (x : Stepping) (i : Nat) (t : Task) (place : Int64) (why : String)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) (ht : (x.s.tasks.getD i default).id = t.id) :
    Frame i x (wakeCIAttester x i t place why) := by
  let t' := { t with «at» := place, state := TaskRunning, wait := "" }
  let q := { x with s.tasks := putTask x.s.tasks i t' }
  let reason := "Follow the separate failure notice for this task."
  have hE : Frame i x (enterCI q t' false reason) :=
    enterCI_written_frame x i t' false reason hi hn ht
  change Frame i x (ciTell (enterCI q t' false reason) place t' why)
  exact hE.same (same_ciTell (enterCI q t' false reason) place t' why)

private theorem returnAfterCI_frame (x : Stepping) (i : Nat) (t : Task) (place : Int64) (why : String)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) (ht : (x.s.tasks.getD i default).id = t.id) :
    Frame i x (returnAfterCI x i t place why) :=
  enterCI_written_frame _ _ _ _ _ hi hn ht

theorem afterCIFix_frame (x : Stepping) (i : Nat)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) (w : StepRecord := default) :
    Frame i x (afterCIFix x i w) := by
  simp only [afterCIFix, settleRun, settleBind, settlePure]
  set t := x.s.tasks.getD i default
  set f := t.ciFix.getD default
  set ready := f.endHead != "" && (f.deferred || t.wait == WaitCI || t.state == TaskPassed || waitsAtMergeGate t)
  set target := if !ready then 0 else
    if (f.head != f.endHead || f.received) && isStepPlace t (f.place + 1)
    then earlierCIPlace f.returnTo (f.place + 1) else f.returnTo
  set q := if w.entry > 0 then (emit x { (default : Effect) with kind := EffectEndStep,
      step := if w.result == ResultFailed then { w with returnedTo := target } else w }).2 else x
  have hq : Same x q := by
    unfold q
    split
    · exact same_emit _ _
    · exact Same.refl _
  have hi' : i < q.s.tasks.length := by rwa [hq.1]
  have hn' : (q.s.tasks.map (·.id)).Nodup := by rwa [hq.1]
  apply (hq.whole.frame i).trans
  split
  · exact Frame.refl _ _
  · split
    · split <;> exact returnAfterCI_frame _ _ _ _ _ hi' hn' (by rw [hq.1])
    · let put (u : Task) := { q with s.tasks := putTask q.s.tasks i u }
      have land (u : Task) (hu : u.id = t.id) : Frame i q (put u) :=
        frame_set _ _ _ (by rw [hq.1]; exact hu.symm)
      have resume (u : Task) (hu : u.id = t.id) : Frame i q (resumeCIPass (put u) i f.stepReport) := by
        have hF := land u hu
        exact hF.trans (resumeCIPass_frame _ _ _ (by rw [hF.1.length]; exact hi')
          (by rw [hF.1.2.2.1]; exact hn'))
      split <;> split <;> first | exact resume _ rfl | exact land _ rfl


private theorem addFixChecks_frame (x : Stepping) (i : Nat) (f : CIFix) (t : Task) (failed : List String)
    (hi : i < x.s.tasks.length) (ht : (x.s.tasks.getD i default).id = t.id) :
    Frame i x (addFixChecks x i f t failed) := by
  unfold addFixChecks
  simp only [settleRun, settleBind, settlePure]
  generalize hloop : (forIn failed (x, f) _ : Id (Stepping × CIFix)) = y
  have hY : Same x y.1 := by
    rw [← hloop]
    refine forIn_inv' (fun p : Stepping × CIFix => Same x p.1) _ ?_ _ _ (Same.refl x)
    rintro check ⟨a, fix⟩ ha
    simp only [settleRun, settleBind, settlePure]
    repeat' split
    all_goals
      refine ⟨_, Or.inl rfl, ?_⟩
      first | exact ha | exact ha.trans (same_ciTell _ _ _ _)
  obtain ⟨a, fix⟩ := y
  dsimp only at hY ⊢
  let u := { t with ciFix := some fix }
  let b := { a with s.tasks := putTask a.s.tasks i u }
  have hu : (a.s.tasks.getD i default).id = u.id := by rw [hY.1]; exact ht
  have hb : Frame i x b := (hY.whole.frame i).trans (frame_set a i u hu)
  have hbi : i < a.s.tasks.length := by rwa [hY.1]
  have hbId : (b.s.tasks.getD i default).id = t.id := by
    change ((putTask a.s.tasks i u).getD i default).id = t.id
    rw [putTask, getD_set_self hbi]
  split
  · exact hb
  · split
    · exact hb
    · have cont : ∀ (q : Stepping) (step : LineStep) (claim : String) (o : Owe),
          Frame i x q → Frame i x (owe (rememberRunningAgent q { (default : Task) with id := t.id, «at» := f.place }
            step claim) EffectOweTask o) :=
        fun q step claim o hq => (hq.same (same_rememberRunningAgent _ _ _ _)).same (same_owe _ _ _)
      apply cont
      refine hb.trans ?_
      apply frame_of_set
      · rfl
      · exact hbId
      · rfl
      · rfl
      · exact ⟨[], by simp [b]⟩

private theorem ciAttester_frame (x : Stepping) (i : Nat) (t : Task) (head : String)
    (failed : List String) (finished : Bool) (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup)
    (ht : (x.s.tasks.getD i default).id = t.id) :
    Frame i x (ciAttester x i t head failed finished) := by
  unfold ciAttester
  simp only [settleRun, settleBind, settlePure]
  generalize hloop : (forIn failed (x, ([] : List String)) _ : Id (Stepping × List String)) = y
  have hY : Same x y.1 := by
    rw [← hloop]
    refine forIn_inv' (fun p : Stepping × List String => Same x p.1) _ ?_ _ _ (Same.refl x)
    rintro check ⟨a, fresh⟩ ha
    simp only [settleRun, settleBind, settlePure]
    repeat' split
    all_goals
      refine ⟨_, Or.inl rfl, ?_⟩
      first | exact ha | exact ha.trans (same_ciOwner _ _ _ _ _)
  obtain ⟨a, fresh⟩ := y
  simp only [settleRun, settleBind, settlePure, Prod.fst, Prod.snd] at hY ⊢
  split
  · exact hY.whole.frame _
  · split
    · exact hY.whole.frame _
    · generalize hmarks : (forIn fresh a _ : Id Stepping) = b
      have hB : Same x b := by
        rw [← hmarks]
        refine forIn_inv' (Same x) _ ?_ _ _ hY
        intro check q hq
        exact ⟨_, Or.inl rfl, hq⟩
      split
      · exact (hB.whole.frame i).trans (wakeCIAttester_frame _ _ _ _ _
          (by rwa [hB.1]) (by rwa [hB.1]) (by rwa [hB.1]))
      · exact (hB.whole.frame i).same (same_ciTell _ _ _ _)

private theorem foldl_same {α : Type} (f : Stepping → α → Stepping)
    (hf : ∀ x a, Same x (f x a)) (l : List α) (x : Stepping) :
    Same x (l.foldl f x) := by
  induction l generalizing x with
  | nil => exact Same.refl _
  | cons a l ih => exact (hf x a).trans (ih (f x a))

private theorem same_tellCIStepFailures (x : Stepping) (t : Task) (head : String) (place entry : Int64)
    (failed : List String) : Same x (tellCIStepFailures x t head place entry failed) := by
  unfold tellCIStepFailures
  apply foldl_same
  intro q check
  let mark := ciMark q.s t ToldCIStep head (appendInt entry 0 ++ ":" ++ check)
  change Same q (if q.s.told.contains mark then q else
    ciTell { q with s.told := putTold q.s.told mark } place t (ciBrief t head [check]))
  split
  · exact Same.refl _
  · exact same_ciTell _ _ _ _

private theorem settleTaskCIWithoutFix_frame (x : Stepping) (i : Nat) (t : Task) (head : String)
    (failed : List String) (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup)
    (ht : (x.s.tasks.getD i default).id = t.id) :
    Frame i x (settleTaskCIWithoutFix resumeCIPass x i t head failed) := by
  unfold settleTaskCIWithoutFix
  dsimp only [Id.run, pure, bind]
  by_cases hEmpty : failed.isEmpty = true
  · rw [if_pos hEmpty]
    split
    · exact resumeCIPass_frame _ _ _ hi hn
    · exact Frame.refl _ _
  · rw [if_neg hEmpty]
    let step := (stepAt t t.«at»).1
    let finished := t.state == TaskPassed || t.wait == WaitCI || waitsAtMergeGate t
    let first := (t.line.findIdx? (·.implements)).elim 0 (fun n => Int64.ofNat (n + 1))
    by_cases hOwner : (step.phase == Retro || step.phase == Merging) = true
    · rw [if_pos hOwner]
      exact (foldl_same _ (fun _ _ => same_ciOwner _ _ _ _ _) _ _).whole.frame _
    · rw [if_neg hOwner]
      by_cases hImplement : (step.implements && !finished) = true
      · rw [if_pos hImplement]
        exact (same_tellCIStepFailures _ _ _ _ _ _).whole.frame _
      · rw [if_neg hImplement]
        by_cases hFirst : (first == 0) = true
        · rw [if_pos hFirst]
          exact ciAttester_frame _ _ _ _ _ _ hi hn ht
        · rw [if_neg hFirst]
          by_cases hStart : (finished || (t.«at» > first && isStepPlace t t.«at»)) = true
          · rw [if_pos hStart]
            generalize hloop : (forIn failed (x, ([] : List String)) _ : Id (Stepping × List String)) = y
            have hY : Same x y.1 := by
              rw [← hloop]
              refine forIn_inv' (fun p : Stepping × List String => Same x p.1) _ ?_ _ _ (Same.refl x)
              rintro check ⟨a, fresh⟩ ha
              simp only [settleRun, settleBind, settlePure]
              repeat' split
              all_goals
                refine ⟨_, Or.inl rfl, ?_⟩
                first | exact ha | exact ha.trans (same_ciOwner _ _ _ _ _)
            obtain ⟨a, fresh⟩ := y
            simp only [settleRun, settleBind, settlePure, Prod.fst, Prod.snd] at hY ⊢
            split
            · exact hY.whole.frame _
            · let fix : CIFix := { (default : CIFix) with place := first, head, claim := claimOf a.s t first }
              have h := (hY.whole.frame i).trans (addFixChecks_frame a i fix t fresh (by rwa [hY.1]) (by rwa [hY.1]))
              repeat' split
              all_goals first
                | exact h.same (same_ciTell _ _ _ _)
                | exact (h.same (same_ciTell _ _ _ _)).same (same_ciTell _ _ _ _)
                | exact h
          · rw [if_neg hStart]
            exact Frame.refl _ _

private theorem settleTaskCI_frame (x : Stepping) (i : Nat) (hi : i < x.s.tasks.length)
    (hn : (x.s.tasks.map (·.id)).Nodup) :
    Frame i x (settleTaskCI resumeCIPass x i (x.s.tasks.getD i default)) := by
  let t := x.s.tasks.getD i default
  change Frame i x (settleTaskCI resumeCIPass x i t)
  cases hf : t.ciFix with
  | none =>
    simp only [settleTaskCI, hf]
    exact settleTaskCIWithoutFix_frame _ _ _ _ _ hi hn rfl
  | some f =>
    simp only [settleTaskCI, hf]
    split
    · exact Frame.refl _ _
    · split
      · let target := if f.received then earlierCIPlace f.returnTo f.place else f.returnTo
        let t' := { t with ciFix := none }
        let q := { x with s.tasks := putTask x.s.tasks i t' }
        change Frame i x (if target != 0 then returnAfterCI x i t' target _
          else settleTaskCIWithoutFix resumeCIPass q i t' _ _)
        split
        · exact returnAfterCI_frame _ _ _ _ _ hi hn rfl
        · have hF : Frame i x q := frame_set _ _ _ rfl
          have hti : (q.s.tasks.getD i default).id = t'.id := by
            change ((putTask x.s.tasks i t').getD i default).id = t'.id
            rw [putTask, getD_set_self hi]
          exact hF.trans (settleTaskCIWithoutFix_frame _ _ _ _ _
            (by rw [hF.1.length]; exact hi) (by rw [hF.1.2.2.1]; exact hn) hti)
      · split
        · exact addFixChecks_frame _ _ _ _ _ hi rfl
        · exact (same_tellCIStepFailures _ _ _ _ _ _).whole.frame _

theorem settleTaskCI_ids (x : Stepping) (i : Nat) (hi : i < x.s.tasks.length)
    (hn : (x.s.tasks.map (·.id)).Nodup) :
    (settleTaskCI resumeCIPass x i (x.s.tasks.getD i default)).s.tasks.map (·.id) = x.s.tasks.map (·.id) :=
  (settleTaskCI_frame x i hi hn).1.2.2.1

private theorem parkCIPass_frame (x : Stepping) (i : Nat) (n : Notice) (w : StepRecord) :
    Frame i x (parkCIPass x i (x.s.tasks.getD i default) n w) := by
  unfold parkCIPass
  let t := x.s.tasks.getD i default
  let u := { t with wait := WaitCI }
  let q := { x with s.tasks := putTask x.s.tasks i u }
  have hu : Frame i x q := frame_set x i u rfl
  have h := hu.same (same_forgetRunningAgent q t.id)
  split
  · exact (h.same (same_emit _ _)).same (same_tellEnded _ _)
  · exact h

private theorem finishDeferred_frame (x : Stepping) (i : Nat) (u : Task) (w : StepRecord)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) (hu : (x.s.tasks.getD i default).id = u.id) :
    let q := forgetRunningAgent { x with s.tasks := putTask x.s.tasks i u } u.id
    Frame i x (afterCIFix q i w) := by
  dsimp only
  let q := forgetRunningAgent { x with s.tasks := putTask x.s.tasks i u } u.id
  have hq : Frame i x q := (frame_set _ _ _ hu).same (same_forgetRunningAgent _ _)
  exact hq.trans (afterCIFix_frame q i (by rw [hq.1.length]; exact hi) (by rw [hq.1.2.2.1]; exact hn) w)

theorem deferCIPass_eq (x : Stepping) (i : Nat) (c : Handoff) (w : StepRecord) (f : CIFix)
    (hf : (x.s.tasks.getD i default).ciFix = some f) :
    let t := x.s.tasks.getD i default
    let u := { t with wait := WaitCI, ciFix := some { f with deferred := true, stepReport := c } }
    let q := forgetRunningAgent { x with s.tasks := putTask x.s.tasks i u } t.id
    deferCITransition x i 0 c w =
      if f.endHead == "" && isStepPlace t (t.«at» + 1) && !(stepAt t (t.«at» + 1)).1.implements
      then none else some (afterCIFix q i w) := by
  simp only [deferCITransition, hf, settleRun, settleBind, settlePure, beq_self_eq_true, bne_self_eq_false,
    Bool.false_eq_true, Bool.true_and, ↓reduceIte]
theorem deferCIPass_none (x : Stepping) (i : Nat) (c : Handoff) (w : StepRecord)
    (hf : (x.s.tasks.getD i default).ciFix = none) :
    deferCITransition x i 0 c w = none := by
  simp only [deferCITransition, hf, settleRun, settleBind, settlePure]


private theorem deferCIPass_frame (x : Stepping) (i : Nat) (c : Handoff) (w : StepRecord) (y : Stepping)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup)
    (he : deferCITransition x i 0 c w = some y) : Frame i x y := by
  cases hf : (x.s.tasks.getD i default).ciFix with
  | none => rw [deferCIPass_none _ _ _ _ hf] at he; contradiction
  | some f =>
    rw [deferCIPass_eq x i c w f hf] at he
    dsimp only at he
    split at he
    · contradiction
    · have hy := Option.some.inj he
      rw [← hy]
      exact finishDeferred_frame _ _ _ _ hi hn rfl

/-- The deferred return (`ci_fix.go:480–510`) writes the report and failed ending before continuing the repair. -/
theorem deferCIReturn_eq (x : Stepping) (i : Nat) (target : Int64) (c : Handoff) (w : StepRecord) (f : CIFix)
    (hz : target ≠ 0) (hf : (x.s.tasks.getD i default).ciFix = some f) :
    let task := x.s.tasks.getD i default
    let toFix := target == f.place && f.endHead == ""
    let g := if toFix then { f with deferred := true, stepReport := c, received := true }
      else { f with deferred := true, stepReport := c, returnTo := earlierCIPlace f.returnTo target }
    let q := if toFix && f.entry > 0 then ciTell x f.place task (ciReportText c) else x
    let z := forgetRunningAgent { q with s.tasks := putTask q.s.tasks i { task with ciFix := some g, wait := WaitCI } } task.id
    deferCITransition x i target c w = some (afterCIFix z i { w with result := ResultFailed }) := by
  have hz' : (target == 0) = false := Bool.eq_false_iff.mpr (fun h => hz (beq_iff_eq.mp h))
  have hb : (target != 0) = true := bne_iff_ne.mpr hz
  dsimp only
  cases hd : (target == f.place && f.endHead == "") <;>
    by_cases hl : f.entry > 0 <;>
    simp only [deferCITransition, settleRun, settleBind, settlePure, hf, hz', hb, hd, hl,
      Bool.false_and, Bool.false_eq_true, Bool.true_and, decide_true, decide_false, ↓reduceIte]

/-- A deferred return changes only the task chosen by the original return, including any repair continuation. -/
theorem deferCI_frame (x : Stepping) (i : Nat) (target : Int64) (c : Handoff) (w : StepRecord) (y : Stepping)
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup)
    (he : deferCITransition x i target c w = some y) : Frame i x y := by
  by_cases hz : target = 0
  · subst target
    exact deferCIPass_frame x i c w y hi hn he
  cases hf : (x.s.tasks.getD i default).ciFix with
  | none =>
    simp only [deferCITransition, settleRun, settleBind, settlePure, hf] at he
    contradiction
  | some f =>
    rw [deferCIReturn_eq x i target c w f hz hf] at he
    dsimp only at he
    rw [← Option.some.inj he]
    let t := x.s.tasks.getD i default
    let q := if (target == f.place && f.endHead == "") && f.entry > 0
      then ciTell x f.place t (ciReportText c) else x
    have hq : Same x q := by unfold q; split
      · exact same_ciTell _ _ _ _
      · exact Same.refl _
    exact (hq.whole.frame i).trans
      (finishDeferred_frame q i _ { w with result := ResultFailed } (by rwa [hq.1]) (by rwa [hq.1]) (by rwa [hq.1]))

/-- A pinned merger return writes only its own task. -/
theorem ciMergeReturn_frame (x : Stepping) (i : Nat) (w : TestingWait)
    (hidx : taskIndex x.s.tasks w.task = (i, true))
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) :
    Frame i x (ciMergeReturn x w) := by
  simp only [ciMergeReturn, hidx, settleRun, settleBind, settlePure, Bool.not_true, Bool.false_or]
  split
  · exact Frame.refl _ _
  split
  · exact Frame.refl _ _
  let t := x.s.tasks.getD i default
  generalize he : entryRun x.s.runs t.id t.«at» Merger = p
  rcases p with ⟨entry, found⟩
  dsimp only
  split
  · exact Frame.refl _ _
  let q := { x with s.told := (ciFailures x.s t ++ [""]).foldl
    (fun marks check => putTold marks (ciMark x.s t ToldCIAttester w.tested check)) x.s.told }
  have hq : Same x q := ⟨rfl, rfl, rfl, [], by simp [q]⟩
  have hm := hq.trans (same_mootOwed q (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted)
  have finish (z : Stepping) (hz : Same x z) :
      Frame i x (wakeCIAttester z i t (ciAttestingPlace t)
        (s!"Task {t.id} cannot merge at {w.tested}: {w.reason}. Investigate and name only the affected inputs in a failed attestation.")) :=
    (hz.whole.frame i).trans (wakeCIAttester_frame z i t _ _ (by rwa [hz.1]) (by rwa [hz.1]) (by rw [hz.1]))
  exact finish _ (hm.trans (same_emit _ _))

/-- A pinned step return applies the defer frame, or is silent if its guards do not match. -/
theorem ciStepReturn_frame (x : Stepping) (i : Nat) (w : TestingWait)
    (hidx : taskIndex x.s.tasks w.task = (i, true))
    (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup) :
    Frame i x (ciStepReturn x w) := by
  simp only [ciStepReturn, hidx, settleRun, settleBind, settlePure, Bool.not_true, Bool.false_or]
  split
  · exact Frame.refl _ _
  let t := x.s.tasks.getD i default
  generalize hs : stepAt t t.«at» = p
  rcases p with ⟨step, ok⟩
  dsimp only
  split
  · exact Frame.refl _ _
  generalize he : entryRun x.s.runs t.id t.«at» step.role = p
  rcases p with ⟨entry, found⟩
  dsimp only
  split
  · exact Frame.refl _ _
  let carried : Handoff := { (default : Handoff) with role := step.role, summary := w.reason }
  let worked := (endingOf x.s t step.phase (rowAt x.s.rows t.id t.«at» step.role) entry).2
  change Frame i x ((deferCITransition x i w.number carried { worked with claim := entry.claim }).getD x)
  cases hp : deferCITransition x i w.number carried { worked with claim := entry.claim } with
  | none => exact Frame.refl _ _
  | some y => exact deferCI_frame x i w.number carried _ y hi hn hp

private theorem moveOnCI_frame (x : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (y : Stepping) (hi : i < x.s.tasks.length) (hn : (x.s.tasks.map (·.id)).Nodup)
    (hy : moveOnCI x i c n w = some y) : Frame i x y := by
  cases hq : deferCITransition x i 0 c w with
  | some q =>
    simp only [moveOnCI, hq, Option.some.injEq] at hy
    exact hy ▸ deferCIPass_frame _ _ _ _ _ hi hn hq
  | none =>
    simp only [moveOnCI, hq] at hy
    by_cases hp : parksCIPass x.s (x.s.tasks.getD i default) = true
    · simp only [hp, ↓reduceIte, Option.some.injEq] at hy
      rw [← hy]
      have h := parkCIPass_frame x i n w
      exact h.trans (settleTaskCI_frame _ _ (by rw [h.1.length]; exact hi)
        (by rw [h.1.2.2.1]; exact hn))
    · simp only [hp, Bool.false_eq_true, ↓reduceIte] at hy
      contradiction

theorem end_frame_worked {j : Nat} {st X : Stepping} (h : Frame j st X) (w : StepRecord) :
    let W := if (w.result == "") = true then { w with result := ResultPassed } else w
    Frame j st (emit X { (default : Effect) with kind := EffectEndStep, step := W }).2 ∧
    ∃ l, (emit X { (default : Effect) with kind := EffectEndStep, step := W }).2.effects =
      st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task := by
  intro W
  obtain ⟨hF, l, hl, f, hf, hk, ht⟩ := end_frame h W
  exact ⟨hF, l, hl, f, hf, hk, ht.trans (worked_task w)⟩

theorem moveOn_cases (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    let W := if w.result == "" then { w with result := ResultPassed } else w
    moveOn st j c n w = match moveOnCI st j c n W with
      | some next => next
      | none => moveOnPrimary st j c n W := rfl

theorem moveOn_full_frame (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Frame j st (moveOn st j c n w) := by
  rw [moveOn_cases]
  let W := if w.result == "" then { w with result := ResultPassed } else w
  change Frame j st (match moveOnCI st j c n W with | some q => q | none => moveOnPrimary st j c n W)
  cases h : moveOnCI st j c n W with
  | none => exact moveOnPrimary_frame _ _ _ _ _ hj hN
  | some q => exact moveOnCI_frame _ _ _ _ _ _ hj hN h

private theorem primaryMoveEnded {j : Nat} {st q : Stepping} (h : Frame j st q) (w : StepRecord) :
    ∃ l, (emit q { (default : Effect) with kind := EffectEndStep, step := w }).2.effects =
      st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task :=
  (end_frame h w).2

private theorem moveOnPrimary_effects (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hrole : w.role ≠ "") :
    (((moveOnPrimary st j c n w).s.tasks.getD j default).wait = WaitAttestation ∧
      ((st.s.tasks.getD j default).state ≠ TaskPassed →
        ((moveOnPrimary st j c n w).s.tasks.getD j default).state ≠ TaskPassed)) ∨
      ∃ l, (moveOnPrimary st j c n w).effects = st.effects ++ l ∧
        ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task := by
  obtain ⟨hF, hH⟩ := passAttested_frame st j
  have hw : (w.role != "") = true := bne_iff_ne.mpr hrole
  unfold moveOnPrimary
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
      try simp only [hw, ↓reduceIte]
      exact Or.inr (primaryMoveEnded hX w)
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
      try simp only [hw, ↓reduceIte]
      exact Or.inr (primaryMoveEnded hX w)
  · simp only [↓reduceIte]
    split
    · exact Or.inr (primaryMoveEnded hF w)
    · exact Or.inl (hH rfl hj)

/-- The move's frame is unconditional; the ordinary ending witness holds for a named run.
The CI branch is separately identified by the result of its exact transition. -/
theorem moveOn_frame (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    let out := moveOn st j c n w
    let worked := if w.result == "" then { w with result := ResultPassed } else w
    Frame j st out ∧
      match moveOnCI st j c n worked with
      | some next => out = next
      | none => w.role ≠ "" →
          (((out.s.tasks.getD j default).wait = WaitAttestation ∧
            ((st.s.tasks.getD j default).state ≠ TaskPassed → (out.s.tasks.getD j default).state ≠ TaskPassed)) ∨
          ∃ l, out.effects = st.effects ++ l ∧ ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = w.task) := by
  dsimp only
  refine ⟨moveOn_full_frame st j c n w hj hN, ?_⟩
  let W := if w.result == "" then { w with result := ResultPassed } else w
  have hrole : W.role = w.role := by dsimp only [W]; split <;> rfl
  have htask : W.task = w.task := by dsimp only [W]; split <;> rfl
  rw [moveOn_cases]
  cases h : moveOnCI st j c n W with
  | some q => simp only [W] at h; simp only [h]
  | none =>
    have h' := h
    simp only [W] at h'
    simp only [h']
    intro hr
    simpa only [htask, W] using moveOnPrimary_effects st j c n W hj hN (by rwa [hrole])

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

/-! ## The settle's loop -/

/-- `ci_fix.go`'s `deferCITransition` at target zero: an unfinished repair keeps the primary at its place, stores
the primary report in `stepReport`, and leaves its wait at `WaitCI` instead of starting the next implementation. -/
def DeferredSettleMove (before after : Task) : Prop :=
  before.state = TaskRunning ∧
    ∃ f c, before.ciFix = some f ∧ f.endHead = "" ∧
      (isStepPlace before (before.«at» + 1) = false ∨ (stepAt before (before.«at» + 1)).1.implements = true) ∧
      after = { before with wait := WaitCI, ciFix := some { f with deferred := true, stepReport := c } }

theorem deferredSettleMove_of_waitingFix (x y : Stepping) (i : Nat) (c : Handoff) (w : StepRecord) (f : CIFix)
    (hi : i < x.s.tasks.length) (hr : (x.s.tasks.getD i default).state = TaskRunning)
    (hf : (x.s.tasks.getD i default).ciFix = some f) (he : f.endHead = "")
    (hy : deferCITransition x i 0 c w = some y) :
    DeferredSettleMove (x.s.tasks.getD i default) (y.s.tasks.getD i default) := by
  let t := x.s.tasks.getD i default
  let u := { t with wait := WaitCI, ciFix := some { f with deferred := true, stepReport := c } }
  let q := forgetRunningAgent { x with s.tasks := putTask x.s.tasks i u } t.id
  let q' := if w.entry > 0 then (emit q { (default : Effect) with kind := EffectEndStep, step := w }).2 else q
  have hq : q.s.tasks.getD i default = u := by
    change (forgetRunningAgent { x with s.tasks := putTask x.s.tasks i u } t.id).s.tasks.getD i default = u
    rw [forgetRunningAgent_tasks]
    exact getD_set_self hi
  have hq' : q'.s.tasks.getD i default = u := by
    dsimp only [q']
    split
    · exact hq
    · exact hq
  have hafter : afterCIFix q' i = q' := by
    unfold afterCIFix
    simp only [hq', u, he, beq_self_eq_true, Bool.true_or, ↓reduceIte, settleRun, settleBind, settlePure]
  rw [deferCIPass_eq x i c w f hf] at hy
  dsimp only at hy
  split at hy
  · contradiction
  · rename_i hg
    change some (afterCIFix q' i) = some y at hy
    rw [hafter, Option.some.injEq] at hy
    refine ⟨hr, f, c, hf, he, ?_, ?_⟩
    · by_cases hs : isStepPlace t (t.«at» + 1) = false
      · exact Or.inl hs
      · right
        cases hl : (stepAt t (t.«at» + 1)).1.implements
        · have hs' : isStepPlace t (t.«at» + 1) = true := by
            cases heq : isStepPlace t (t.«at» + 1)
            · exact False.elim (hs heq)
            · rfl
          have hGuard : (f.endHead == "" && isStepPlace (x.s.tasks.getD i default) ((x.s.tasks.getD i default).«at» + 1) &&
              !(stepAt (x.s.tasks.getD i default) ((x.s.tasks.getD i default).«at» + 1)).1.implements) = true := by
            change (f.endHead == "" && isStepPlace t (t.«at» + 1) && !(stepAt t (t.«at» + 1)).1.implements) = true
            simp only [he, hs', hl, beq_self_eq_true, Bool.not_false, Bool.true_and]
          exact False.elim (hg hGuard)
        · rfl
    · rw [← hy, hq']


/-- `ci_fix.go`'s `deferCITransition` and `afterCIFix`: the completed repair receives the primary's report and
applies the recorded return or resumed pass. The exact continuation accounts for its entry effects. -/
def CompletedSettleMove (st0 x : Stepping) (m : List Effect) (i : Nat) : Prop :=
  ∃ (pre mid out : Stepping) (f : CIFix) (c : Handoff) (w : StepRecord),
    let task := pre.s.tasks.getD i default
    task = st0.s.tasks.getD i default ∧ task.ciFix = some f ∧ f.endHead ≠ "" ∧
    let saved := { task with wait := WaitCI, ciFix := some { f with deferred := true, stepReport := c } }
    let released := forgetRunningAgent { pre with s.tasks := putTask pre.s.tasks i saved } task.id
    mid = (if w.entry > 0 then (emit released { (default : Effect) with kind := EffectEndStep, step := w }).2 else released) ∧
    deferCITransition pre i 0 c w = some out ∧ out = afterCIFix mid i ∧
    DoneOrSame (out.s.tasks.getD i default) (x.s.tasks.getD i default) ∧ out.effects <+: st0.effects ++ m

/-- `step.go:339–356`: an ordinary raw-state move with an unnamed worked role emits no ending of that run. -/
def UnnamedSettleMove (st0 x : Stepping) (m : List Effect) (i : Nat) : Prop :=
  ∃ (pre : Stepping) (c : Handoff) (n : Notice) (w : StepRecord),
    let t := st0.s.tasks.getD i default
    pre.s.tasks.getD i default = t ∧ w.role = "" ∧ (stepAt t t.«at»).1.role = "" ∧
    moveOnCI pre i c n w = none ∧ (passAttested pre i).1 = false ∧
    let out := moveOnPrimary pre i c n w
    DoneOrSame (out.s.tasks.getD i default) (x.s.tasks.getD i default) ∧ out.effects <+: st0.effects ++ m

/-- The special alternatives have their own state and effect witnesses, not an unrestricted lack of an ending. -/
def SpecialSettleMove (st0 x : Stepping) (m : List Effect) (i : Nat) : Prop :=
  DeferredSettleMove (st0.s.tasks.getD i default) (x.s.tasks.getD i default) ∨
    CompletedSettleMove st0 x m i ∨ UnnamedSettleMove st0 x m i

theorem SpecialSettleMove.done {st0 x y : Stepping} {m : List Effect} {i : Nat}
    (h : SpecialSettleMove st0 x m i) (d : DoneOrSame (x.s.tasks.getD i default) (y.s.tasks.getD i default))
    (l : List Effect) : SpecialSettleMove st0 y (m ++ l) i := by
  rcases h with h | ⟨pre, mid, out, f, c, w, ht, hf, he, hm, hd, ha, hq, hp⟩ | ⟨pre, c, n, w, ht, hr, hRole, hc, hh, hq, hp⟩
  · rcases d with d | ⟨hd, -⟩
    · exact Or.inl (d ▸ h)
    · obtain ⟨hs, f, c, _, _, _, he⟩ := h
      rw [he] at hd
      exact (running_ne_passed (hs.symm.trans hd)).elim
  · exact Or.inr (Or.inl ⟨pre, mid, out, f, c, w, ht, hf, he, hm, hd, ha, hq.trans d,
      by rw [← List.append_assoc]; exact hp.trans ⟨l, rfl⟩⟩)
  · exact Or.inr (Or.inr ⟨pre, c, n, w, ht, hr, hRole, hc, hh, hq.trans d,
      by rw [← List.append_assoc]; exact hp.trans ⟨l, rfl⟩⟩)

/-- What one pass of the settle may have done by `x` to task `j` of `st0`, with `m` the effects it emitted: nothing,
made it done from passed, or, where the task waited for its attestation or implements nothing, held it waiting for
attestation (not passed, so no later pass makes it done), or ended its step or asked it to rejoin; or, passed or waiting
for its attestation (`holdable`), set it waiting for a verifying (`waitVerifying`: nothing re-attests while a task
verifies). -/
def Moved (st0 x : Stepping) (m : List Effect) (j : Nat) : Prop :=
  x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
  (st0.s.tasks.getD j default).state = TaskPassed ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
  (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
   (((x.s.tasks.getD j default).wait = WaitAttestation ∧ (x.s.tasks.getD j default).state ≠ TaskPassed) ∨
    SpecialSettleMove st0 x m j ∨
    ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
             (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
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
      rcases h with h | h | ⟨f, hf, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl (h.done (Or.inl hd) l))
      · exact Or.inr (Or.inr ⟨f, List.mem_append_left _ hf, h⟩)
    · exact Or.inr (Or.inr (Or.inr ⟨h.1, hv h.2.1, h.2.2⟩))
  · rcases h with h | h | ⟨hpre, h⟩ | ⟨-, -, -, h⟩
    · rw [h] at hp hd
      exact Or.inr (Or.inl ⟨hp, hd⟩)
    · rw [h.2] at hp
      exact absurd hp done_ne_passed
    · refine Or.inr (Or.inr (Or.inl ⟨hpre, ?_⟩))
      rcases h with h | h | ⟨f, hf, h⟩
      · exact absurd hp h.2
      · exact Or.inr (Or.inl (h.done (Or.inr ⟨hp, hd⟩) l))
      · exact Or.inr (Or.inr ⟨f, List.mem_append_left _ hf, h⟩)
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
    (hn : ∀ m l, x.effects = st0.effects ++ m → y.effects = x.effects ++ l →
      Moved st0 x m n → Moved st0 y (m ++ l) n) :
    Inv st0 S (n + 1) y := by
  obtain ⟨⟨ha, hmv, hid, m, hm, hM⟩, hpos⟩ := h
  obtain ⟨⟨ya, ym, yid, l, hl⟩, hrest⟩ := hF
  refine ⟨⟨ya.trans ha, ym.trans hmv, yid.trans hid, m ++ l, by rw [hl, hm, List.append_assoc], fun j => ?_⟩,
    fun k hk => (hpos k (by omega)).trans (hrest k (by omega))⟩
  by_cases hj : j = n
  · subst hj
    exact hn m l hm hl (hM j)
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
  refine h.step hF hv fun m l _ hl hM => ?_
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
    refine Or.inr (Or.inr (Or.inl ⟨?_, Or.inr (Or.inr ⟨f, List.mem_append_right _ hf, Or.inr ⟨hk, ht.trans hid⟩⟩)⟩))
    rcases hM with hM | hM | ⟨hp, -⟩ | ⟨-, -, -, hM⟩
    · rw [hM] at hi
      exact Or.inr hi
    · rw [hM.2] at hi
      exact Or.inr hi
    · exact hp
    · rw [hM] at hi
      exact Or.inr hi

private theorem queue_plan_attests (x : Stepping) (s : State) (t : Task) :
    (queueAttestationRead x s t).s.attests = x.s.attests := by
  unfold queueAttestationRead
  dsimp only
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

private theorem tell_plan_attests (x : Stepping) (id head result read : String) :
    (tellInputHead x id head result read).s.attests = x.s.attests := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ x _ (fun q => q.s.attests = x.s.attests) rfl ?_
  intro _ q hq
  repeat' split
  all_goals first | exact hq | (simp only [ForInStep.run, emit]; exact hq)

private theorem finishPass_plan_attests (x : Stepping) : (finishPass x).s.attests = x.s.attests := by
  unfold finishPass
  refine (forIn_pos (P := fun _ (p : Stepping × Nat) => p.1.s.attests = x.s.attests) _ _ _ ?_ ?_)
  · refine forIn_invariant _ x _ (fun y => y.s.attests = x.s.attests) rfl ?_
    intro _ y hy
    dsimp only
    split
    · exact hy
    · refine forIn_invariant _ y _ (fun z => z.s.attests = x.s.attests) hy ?_
      intro _ z hz
      split
      · exact (tell_plan_attests _ _ _ _ _).trans hz
      · exact hz
  · rintro _ _ ⟨y, i⟩ hy
    dsimp only at hy ⊢
    split
    · exact ⟨_, rfl, hy⟩
    · split <;> exact ⟨_, rfl, (queue_plan_attests _ _ _).trans hy⟩

private theorem finishRounds_plan_attests (k : Nat) (x : Stepping) :
    (finishRounds k x).s.attests = x.s.attests := by
  induction k generalizing x with
  | zero => rfl
  | succ k ih =>
    unfold finishRounds
    dsimp only
    split
    · exact finishPass_plan_attests _
    · exact (ih _).trans (finishPass_plan_attests _)

theorem finishAttested_plan_attests (x : Stepping) : (finishAttested x).s.attests = x.s.attests :=
  finishRounds_plan_attests _ _

private theorem mergeAttested_plan_attests (x : Stepping) (i : Nat) :
    (mergeAttested x i).2.s.attests = x.s.attests := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact finishAttested_plan_attests _
  · exact (queue_plan_attests _ _ _).trans (finishAttested_plan_attests _)

private theorem waitAttestation_plan_attests (x : Stepping) (i : Nat) :
    (waitAttestation x i).s.attests = x.s.attests := by
  unfold waitAttestation
  dsimp only
  split
  · simp only [forgetRunningAgent_attests, mootOwed_attests]
  · rfl

private theorem passAttested_plan_attests (x : Stepping) (i : Nat) :
    (passAttested x i).2.s.attests = x.s.attests := by
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  have hm := mergeAttested_plan_attests { x with s.tasks := putTask x.s.tasks i (passRecorded x i).1 } i
  generalize mergeAttested { x with s.tasks := putTask x.s.tasks i (passRecorded x i).1 } i = q at hm ⊢
  split
  · split
    · exact (waitAttestation_plan_attests _ _).trans hm
    · split <;> exact hm
  · split <;> rfl

private theorem primaryMove_plan_attests (x : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    (moveOnPrimary x i c n w).s.attests = x.s.attests := by
  have h := passAttested_plan_attests x i
  unfold moveOnPrimary
  dsimp only [Id.run, pure, bind]
  generalize passAttested x i = p at h ⊢
  obtain ⟨held, q⟩ := p
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · split <;> simpa only [emit, tellEnded_attests, forgetRunningAgent_attests, mootOwed_attests] using h
    · split <;> simpa only [emit, enter_attests, mootOwed_attests] using h
  · simp only [↓reduceIte]
    split <;> exact h

private theorem afterFix_plan_attests (x : Stepping) (i : Nat) :
    (afterCIFix x i).s.attests = x.s.attests := by
  unfold afterCIFix
  simp only [settleRun, settleBind, settlePure]
  repeat' split
  all_goals first
    | rfl
    | simp only [returnAfterCI, enterCI, enter_attests]
    | simp only [resumeCIPass, primaryMove_plan_attests]

theorem attestingMove_keeps (x : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hx : x.s.attests = true) : (moveOn x i c n w).s.attests = true := by
  rw [moveOn_cases]
  let W := if w.result == "" then { w with result := ResultPassed } else w
  change (match moveOnCI x i c n W with | some y => y | none => moveOnPrimary x i c n W).s.attests = true
  have hCI : moveOnCI x i c n W = deferCITransition x i 0 c W := by
    unfold moveOnCI
    cases deferCITransition x i 0 c W <;> simp [parksCIPass, hx]
  rw [hCI]
  cases hy : deferCITransition x i 0 c W with
  | none => exact (primaryMove_plan_attests _ _ _ _ _).trans hx
  | some y =>
    cases hf : (x.s.tasks.getD i default).ciFix with
    | none => rw [deferCIPass_none _ _ _ _ hf] at hy; contradiction
    | some f =>
      rw [deferCIPass_eq _ _ _ _ _ hf] at hy
      dsimp only at hy
      split at hy
      · contradiction
      · have he := Option.some.inj hy
        change y.s.attests = true
        rw [← he, afterFix_plan_attests]
        split <;> exact hx

theorem rejoin_keeps_plan (x : Stepping) (i : Nat) (c : Bool) :
    (rejoinAttester x i c).s.attests = x.s.attests := by
  unfold rejoinAttester waitVerifying
  simp only [settleRun, settleBind, settlePure]
  repeat' split
  all_goals first | rfl | simp only [emit, mootOwed_eq, clearRejoinedRound_eq]

theorem move_step {st0 x : Stepping} {S : List Task} {n : Nat} (h : Inv st0 S n x)
    (hS : ∀ k, DoneOrSame (st0.s.tasks.getD k default) (S.getD k default))
    (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (ha : x.s.attests = true)
    (hr : (S.getD n default).state = TaskRunning) (hw : (S.getD n default).wait = WaitAttestation)
    (c : Handoff) (e : Notice) (w : StepRecord) (hwt : w.task = (S.getD n default).id)
    (hwr : w.role = (stepAt (S.getD n default) (S.getD n default).«at»).1.role) :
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
  refine h.step hF hv fun m l hm0 hl _ => Or.inr (Or.inr (Or.inl ⟨Or.inl hpre, ?_⟩))
  let W := if w.result == "" then { w with result := ResultPassed } else w
  change (match moveOnCI x n c e W with | some y => _ | none => _) at hm
  cases hCI : moveOnCI x n c e W
  case some y =>
    simp only [hCI] at hm
    have hd : deferCITransition x n 0 c W = some y := by
      cases hdefer : deferCITransition x n 0 c W <;>
        simpa only [moveOnCI, hdefer, parksCIPass, ha, Bool.not_true, Bool.false_and, Bool.false_eq_true,
          ↓reduceIte] using hCI
    cases hf : (x.s.tasks.getD n default).ciFix with
    | none => rw [deferCIPass_none _ _ _ _ hf] at hd; contradiction
    | some f =>
      refine Or.inr (Or.inl ?_)
      by_cases he : f.endHead = ""
      · apply Or.inl
        rw [hm, ← hT, ← hx]
        exact deferredSettleMove_of_waitingFix x y n c W f hn (by rwa [hx]) hf he hd
      · let t := x.s.tasks.getD n default
        let saved := { t with wait := WaitCI, ciFix := some { f with deferred := true, stepReport := c } }
        let released := forgetRunningAgent { x with s.tasks := putTask x.s.tasks n saved } t.id
        let mid := if W.entry > 0 then (emit released { (default : Effect) with kind := EffectEndStep, step := W }).2 else released
        have hmid : y = afterCIFix mid n := by
          have hh := hd
          rw [deferCIPass_eq x n c W f hf] at hh
          dsimp only at hh
          split at hh
          · contradiction
          · exact (Option.some.inj hh).symm
        exact Or.inr (Or.inl ⟨x, mid, y, f, c, W, hx.trans hT, hf, he, rfl, hd, hmid,
          Or.inl (congrArg (fun z : Stepping => z.s.tasks.getD n default) hm),
          by rw [← hm, hl, hm0, List.append_assoc]; exact ⟨[], by simp⟩⟩)
  case none =>
    simp only [hCI] at hm
    have ho : moveOn x n c e w = moveOnPrimary x n c e W := by
      rw [moveOn_cases]
      change (match moveOnCI x n c e W with | some y => y | none => moveOnPrimary x n c e W) = _
      rw [hCI]
    by_cases hrole : w.role = ""
    · have hW : W.role = "" := by dsimp only [W]; split <;> exact hrole
      cases hP : (passAttested x n).1
      · have hRole : (stepAt (st0.s.tasks.getD n default) (st0.s.tasks.getD n default).«at»).1.role = "" := by
          rw [← hT, ← hwr]
          exact hrole
        exact Or.inr (Or.inl (Or.inr (Or.inr ⟨x, c, e, W, hx.trans hT, hW, hRole, hCI, hP,
          Or.inl (congrArg (fun z : Stepping => z.s.tasks.getD n default) ho),
          by rw [← ho, hl, hm0, List.append_assoc]; exact ⟨[], by simp⟩⟩)))
      · have he : moveOnPrimary x n c e W = (passAttested x n).2 := by
          unfold moveOnPrimary
          simp only [settleRun, settleBind, settlePure]
          cases hPair : passAttested x n with
          | mk held q =>
            simp only [hPair, Prod.fst] at hP
            subst held
            simp [hW]
        rw [ho, he]
        exact Or.inl ⟨(passAttested_frame x n).2 hP hn |>.1,
          (passAttested_frame x n).2 hP hn |>.2 (by rw [hx, hr]; exact running_ne_passed)⟩
    · rcases hm hrole with ⟨hw', hs⟩ | ⟨l', hl', f, hf, hk, ht⟩
      · exact Or.inl ⟨hw', hs (by rw [hx, hr]; exact running_ne_passed)⟩
      · rw [hl'] at hl
        have hll := List.append_cancel_left hl
        subst hll
        exact Or.inr (Or.inr ⟨f, List.mem_append_right _ hf, Or.inl ⟨hk, by rw [ht, hwt, hT]⟩⟩)

theorem guard_bools {s w : String} {c d : Bool}
    (h : ¬ (s != TaskRunning || w != WaitAttestation || c || d) = true) : s = TaskRunning ∧ w = WaitAttestation := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h
  exact ⟨h.1.1.1, h.1.1.2⟩

theorem endingOf_role (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.role = (stepAt t t.«at»).1.role := by
  unfold endingOf
  dsimp only [Id.run, pure, bind]
  split <;> rfl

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
  · rename_i hAtt
    have ha : st.s.attests = true := by
      cases hs : st.s.attests
      · exact False.elim (hAtt (by simp [hs]))
      · rfl
    have hW := whole_finishAttested st
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩
      rcases hd j with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x ∧ x.s.attests = true)
      _ _ _ ⟨h0, (finishAttested_plan_attests st).trans ha⟩ ?_).1.1
    rintro n hn x ⟨hx, hPlan⟩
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
    · exact ⟨_, rfl, rejoin_step hx (fun _ _ _ _ => hW.2 n), (rejoin_keeps_plan _ _ _).trans hPlan⟩
    split
    · exact ⟨_, rfl, hx.skip, hPlan⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := guard_bools hB
    have hS := hW.2
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hx.skip, hPlan⟩
      | with_reducible exact ⟨rejoin_step hx (fun _ _ _ _ => hS n), (rejoin_keeps_plan _ _ _).trans hPlan⟩
      | with_reducible exact ⟨move_step hx hS hxl hxN hPlan hr hw _ _ _ (endingOf_task _ _ _ _ _)
          (endingOf_role _ _ _ _ _),
          attestingMove_keeps _ _ _ _ _ hPlan⟩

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

/-- A special move occurred in one actual pass of the settle. Later passes may move the same task again. -/
def SpecialBy (a : Stepping) (j n : Nat) : Prop :=
  ∃ k < n, ∃ l,
    let x := SettleRepeat.passes k a
    (settlePass x).effects = x.effects ++ l ∧ SpecialSettleMove x (settlePass x) l j

def RepeatedSpecial (a : Stepping) (out : List Task) (j : Nat) : Prop :=
  ∃ n, (SettleRepeat.passes n a).s.tasks = out ∧ SpecialBy a j n

/-- The original movement alternatives, or a verifying hold from one of the first `n` passes. -/
def MovedR (st0 x : Stepping) (m : List Effect) (j n : Nat) : Prop :=
  x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
  (st0.s.tasks.getD j default).state = TaskPassed ∧
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
  (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
   (((x.s.tasks.getD j default).wait = WaitAttestation ∧ (x.s.tasks.getD j default).state ≠ TaskPassed) ∨
    ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
             (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
  (HoldBy st0 j n (x.s.tasks.getD j default) ∨ SpecialBy st0 j n)

private theorem HoldBy.next {a : Stepping} {j n : Nat} {u v : Task}
    (h : HoldBy a j n u) (he : v = u) : HoldBy a j (n + 1) v := by
  obtain ⟨k, hk, h⟩ := h
  rw [he]
  exact ⟨k, by omega, h⟩

/-- Extend the frame by one real pass. A new hold uses the current pass input; an unchanged hold keeps the earlier
witness. -/
private theorem MovedR.step {a b : Stepping} {m l : List Effect} {j n : Nat}
    (h1 : MovedR a b m j n) (h2 : Moved b (settlePass b) l j)
    (hb : SettleRepeat.passes n a = b) (hl : (settlePass b).effects = b.effects ++ l)
    (hid : (b.s.tasks.getD j default).id = (a.s.tasks.getD j default).id) :
    MovedR a (settlePass b) (m ++ l) j (n + 1) := by
  have old : (b.s.tasks.getD j default = a.s.tasks.getD j default ∨
      ((a.s.tasks.getD j default).state = TaskPassed ∧
        b.s.tasks.getD j default = { a.s.tasks.getD j default with state := TaskDone, wait := "" }) ∨
      (((a.s.tasks.getD j default).wait = WaitAttestation ∨ implements (a.s.tasks.getD j default) = false) ∧
        (((b.s.tasks.getD j default).wait = WaitAttestation ∧ (b.s.tasks.getD j default).state ≠ TaskPassed) ∨
          ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (a.s.tasks.getD j default).id) ∨
            (f.kind = EffectJoin ∧ f.join.task = (a.s.tasks.getD j default).id))) ∨
      HoldBy a j n (b.s.tasks.getD j default)) ∨ SpecialBy a j n := by
    rcases h1 with h | h | h | h | h
    · exact Or.inl (Or.inl h)
    · exact Or.inl (Or.inr (Or.inl h))
    · exact Or.inl (Or.inr (Or.inr (Or.inl h)))
    · exact Or.inl (Or.inr (Or.inr (Or.inr h)))
    · exact Or.inr h
  clear h1
  rcases old with h1 | ⟨k, hk, h⟩
  case inr => exact Or.inr (Or.inr (Or.inr (Or.inr ⟨k, by omega, h⟩)))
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
  rcases h2 with he | ⟨hp, he⟩ | ⟨hpre, hw | hs | ⟨f, hf, hkind⟩⟩ | ⟨hh, hv, hnw, he⟩
  · rcases h1 with h | ⟨hp, h⟩ | ⟨hpre, hw | ⟨f, hf, hkind⟩⟩ | h
    · exact Or.inl (he.trans h)
    · exact Or.inr (Or.inl ⟨hp, he.trans h⟩)
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inl (by rwa [he])⟩))
    · exact Or.inr (Or.inr (Or.inl ⟨hpre, Or.inr ⟨f, List.mem_append_left _ hf, hkind⟩⟩))
    · exact Or.inr (Or.inr (Or.inr (Or.inl (h.next he))))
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
  · exact Or.inr (Or.inr (Or.inr (Or.inr ⟨n, Nat.lt_succ_self n, l, by simpa only [hb] using And.intro hl hs⟩)))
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
    · exact Or.inr (Or.inr (Or.inr (Or.inl (newHold (Or.inl h)))))
    · rw [h, holdable_done] at hh
      exact absurd hh Bool.false_ne_true
    · exact Or.inr (Or.inr (Or.inr (Or.inl (newHold (Or.inr ⟨hpre, hw⟩)))))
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
      fun j => (hM j).step (hM' j) rfl hl (getD_id hid j)⟩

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
     ((x.s.tasks.getD j default).wait = WaitAttestation ∨ SpecialSettleMove st0 x m j ∨
      ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
               (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
    (holdable (st0.s.tasks.getD j default) = true ∧ aTaskVerifies x.s.tasks = true ∧
      (st0.s.tasks.getD j default).wait ≠ WaitVerifying ∧
      x.s.tasks.getD j default = { st0.s.tasks.getD j default with wait := WaitVerifying }) := by
  rcases h with h | h | ⟨hp, ⟨hw, -⟩ | hs | hf⟩ | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h.2)
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inl hw⟩))
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inr (Or.inl hs)⟩))
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inr (Or.inr hf)⟩))
  · exact Or.inr (Or.inr (Or.inr h))

theorem MovedR.stated {st0 x : Stepping} {m : List Effect} {j n : Nat}
    (h : MovedR st0 x m j n) (hx : SettleRepeat.passes n st0 = x) :
    x.s.tasks.getD j default = st0.s.tasks.getD j default ∨
    x.s.tasks.getD j default = { st0.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
    (((st0.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st0.s.tasks.getD j default) = false) ∧
     ((x.s.tasks.getD j default).wait = WaitAttestation ∨
      ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st0.s.tasks.getD j default).id) ∨
               (f.kind = EffectJoin ∧ f.join.task = (st0.s.tasks.getD j default).id))) ∨
    (RepeatedHold st0 x.s.tasks j ∨ RepeatedSpecial st0 x.s.tasks j) := by
  rcases h with h | h | ⟨hp, ⟨hw, -⟩ | hf⟩ | h | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h.2)
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inl hw⟩))
  · exact Or.inr (Or.inr (Or.inl ⟨hp, Or.inr hf⟩))
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨n, congrArg (fun st => st.s.tasks) hx, h⟩)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr ⟨n, congrArg (fun st => st.s.tasks) hx, h⟩)))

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

end SettleFrame

open SettleFrame in
/--
INFRA-6532 R4, what the settle of the attestations may move. On a plan that does not attest, or a tree that lingers,
it is nothing. Else it keeps the keys, `movedAt` and every task's id, only adds effects `m`, and leaves each task
as it was, or made done with its wait cleared (Go's `finishAttested`, which reads no wait), or, only where the task
waited for its attestation or implements nothing, waiting for its attestation or ended (`end_step`)
or asked to rejoin (`join`) by an effect of `m` that names it. The separate `RepeatedHold` case identifies the pass
and the holdable task at its input, possibly after an ordinary attestation wait. That pass has a verifier and sets
only the task's wait to `WaitVerifying`. `settle_moves` in `SettleAttest.lean` adds what the rule makes each pass do.
`hN` is the input State's distinct-task-ids contract. The runner loads `State.tasks` from the
`plan_tasks` rows of `State.generation` only (`TestLoadOnlyIncludesTasksOfTheCurrentGeneration`,
`infra-3570/co-composed` at `c693bf2499b7`); the State type alone does not enforce that.
`register_plan` reads plans through
`plan.FromBlocks` (`packages/daemon/internal/api/plan.go:417`), which refuses a repeated id across
task or role blocks (`packages/daemon/internal/plan/blocks.go:46-53,66-69`; tested in
`packages/daemon/internal/plan/plan_test.go:404-413`). The store also keys `plan_tasks` by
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
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
           (RepeatedHold st out.s.tasks j ∨ RepeatedSpecial st out.s.tasks j) := by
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
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨ SpecialSettleMove st out m j ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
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
                        (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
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
