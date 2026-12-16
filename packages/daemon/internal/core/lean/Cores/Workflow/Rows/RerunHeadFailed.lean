import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Rows.EnterExact
import Cores.Workflow.Rows.CapTells

/-!
# Row 4 on a failed head: a `head_failed` that returns a task to its own place counts a run again

Open item (b) of row 4 of INFRA-3570's design, with LEGION's call of 21:28Z: where a check fails at the current
head of a task that implements, the task goes back to the place a failed step that names no step goes back to
(`returnPlace`, row 5), and where that is the task's own place, its step runs again and counts toward the limit
`rerunFreshAfter` (H) as a failed step that runs again does (row 4, `RerunRule` in `Rows/Rerun.lean`): exactly at
H the run again starts a fresh agent and the owner is told (the controller, where the owner works the step);
exactly at 2H the controller is told, where the owner does not work the step (LEGION's call, the sheet's settled
question 6, the copy at eb47b5dc). A return to another place sets the count to 0. A `head_failed` at the head of
the task's last return makes no second return (LEGION, 00:01Z): it counts no run again, owes no start and tells
no rerun notice.

`RerunHeadFailed` states it over any step function; `rerun_head_failed` proves it of the copy's `step`.
`Faults/RerunHeadFailedIgnored.lean` refutes it for the copy before db9a2752, whose failed head never counted.
-/

namespace Workflow.Rows.RerunHeadFailed

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule Workflow.Rows.HeadFailed
  Workflow.Rows.EnterExact

set_option linter.unusedSimpArgs false

/-! ## What the rule counts -/

/-- A notice of kind `k`. -/
def isNoticeOf (k : String) (e : Effect) : Bool := e.kind == EffectNotice && e.notice.kind == k

/-- A notice of either kind row 4 tells. -/
def isRerunNotice (e : Effect) : Bool := isNoticeOf NoticeRerunFresh e || isNoticeOf NoticeRerunController e

/-- A start of any task: an `owe_task`, an `await_agent` or an `await_children`. -/
def isAnyStart (e : Effect) : Bool :=
  e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren

/-- A start of task `id` that begins a new session. -/
def freshStart (id : String) (e : Effect) : Bool := isStart id e && e.owe.fresh

/-- A start of task `id` that does not. -/
def staleStart (id : String) (e : Effect) : Bool := isStart id e && !e.owe.fresh

/-! ## The rule -/

/-- Row 4 for a first return of task `T`, at index `ti` of `s`, whose work goes back to `target`, where the step
leaves the state `os` and adds the effects `oe`; `H` is the limit, and the run is again where `target` is `T`'s own
place:

- the count: `T` stands at `target`, its count one more where the run is again, else 0; no other task's count
  changes;
- the start: the step adds exactly one start of `T`, which begins a new session exactly where the count reaches
  `H` (`0 < H`), and no start of another task that does; where it waits for a busy agent, the agent waits of its
  episode are `T`'s and hold the same mark (where no wait before had that episode), and where it waits for open
  children, `ChildrenWait` is `T`'s and holds the same mark;
- the owner: told once (`rerun-fresh`) exactly where the count reaches `H` and the owner does not work the step;
- the controller: told once (`rerun-controller`) exactly where the count reaches `2H` and the owner does not work
  the step, or reaches `H` and the owner does;
- each such notice whole: the rule's words fix its kind, its recipient (the owner, or no one for the controller),
  the task and the place; the rest follows the copy's `rerunTells`: the role of the step at that place, the text
  (`rerunFreshWords` where the count reaches `H`, `rerunControllerWords` at `2H`, with the count the run again
  reaches), and every other field of the notice and of the effect left at its default;
- the order: such a notice comes after every other effect but the ends of `T`'s open runs. -/
def RerunArm (s : State) (ti : Nat) (T : Task) (target : Int64) (os : State) (oe : List Effect) : Prop :=
  let H := s.rerunFreshAfter
  let T' := os.tasks.getD ti default
  let again := target = T.«at»
  let owner := (stepAt T T.«at»).1.owner = true
  let fresh := 0 < H ∧ again ∧ T.reruns + 1 = H
  T'.«at» = target ∧ (again → T'.reruns = T.reruns + 1) ∧ (¬ again → T'.reruns = 0) ∧
  (∀ j, j ≠ ti → (os.tasks.getD j default).reruns = (s.tasks.getD j default).reruns) ∧
  oe.countP (freshStart T.id) = (if fresh then 1 else 0) ∧
  oe.countP (staleStart T.id) = (if fresh then 0 else 1) ∧
  (∀ e ∈ oe, isAnyStart e = true → e.owe.fresh = true → e.owe.task = T.id) ∧
  (∀ e ∈ oe, isStart T.id e = true → e.kind = EffectAwaitAgent → (∀ w ∈ s.agentWaiters, w.episode ≠ e.id) →
    (∃ w ∈ os.agentWaiters, w.episode = e.id) ∧
    ∀ w ∈ os.agentWaiters, w.episode = e.id → w.task = T.id ∧ (w.start.fresh = true ↔ fresh)) ∧
  (∀ e ∈ oe, isStart T.id e = true → e.kind = EffectAwaitChildren →
    os.childrenWait.owner = T.id ∧ (os.childrenWait.fresh = true ↔ fresh)) ∧
  oe.countP (isNoticeOf NoticeRerunFresh) = (if fresh ∧ ¬ owner then 1 else 0) ∧
  (∀ e ∈ oe, isNoticeOf NoticeRerunFresh e = true →
    e = { (default : Effect) with
      id := e.id
      kind := EffectNotice
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeRerunFresh, task := T.id, place := T.«at»
        role := (stepAt T T.«at»).1.role
        why := rerunFreshWords s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1) } }) ∧
  oe.countP (isNoticeOf NoticeRerunController) =
    (if 0 < H ∧ again ∧ ((T.reruns + 1 = 2 * H ∧ ¬ owner) ∨ (T.reruns + 1 = H ∧ owner)) then 1 else 0) ∧
  (∀ e ∈ oe, isNoticeOf NoticeRerunController e = true →
    e = { (default : Effect) with
      id := e.id
      kind := EffectNotice
      notice := { (default : Notice) with
        to := "", kind := NoticeRerunController, task := T.id, place := T.«at»
        role := (stepAt T T.«at»).1.role
        why := if T.reruns + 1 = H then
            rerunFreshWords s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1)
          else rerunControllerWords s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1) } }) ∧
  (∀ e ∈ oe, isRerunNotice e = true → ∃ pre ends, oe = pre ++ e :: ends ∧ ∀ x ∈ ends, x.kind = EffectEndStep)

/-- Row 4 for a `head_failed` at the current head of task `T` (`CurrentHead`), where the step function `f` leaves
`out`. At the head of `T`'s last return, no task's count of runs again changes, and the step owes no start and
tells no rerun notice. Otherwise, where `T` implements and the place its work goes back to, as a failed step that
names no step (`returnPlace`, row 5), is a working step, the return is as `RerunArm` says. -/
def RerunHeadFailed (f : StepFn) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), CurrentHead s hf →
    let ti := (taskIndex s.tasks hf.task).1
    let T := s.tasks.getD ti default
    let out := f s (NewHeadFailed at_ hf)
    (T.lastReturn.head = hf.head →
      (∀ j, (out.1.tasks.getD j default).reruns = (s.tasks.getD j default).reruns) ∧
      out.2.countP isAnyStart = 0 ∧ out.2.countP isRerunNotice = 0) ∧
    (T.lastReturn.head ≠ hf.head → implements T = true → Working T (returnPlace T 0).1 →
      RerunArm s ti T (returnPlace T 0).1 out.1 out.2)

/-! ## General lemmas, as `Rows/Rerun.lean` proves them -/

theorem countP_set_add {α : Type} [Inhabited α] (p : α → Bool) :
    ∀ (l : List α) (j : Nat) (v : α), j < l.length →
      (l.set j v).countP p + (if p (l.getD j default) = true then 1 else 0) = l.countP p + (if p v = true then 1 else 0)
  | [], _, _, h => by simp at h
  | x :: xs, 0, v, _ => by
    simp only [List.set_cons_zero, List.countP_cons, List.getD_cons_zero]
    omega
  | x :: xs, j + 1, v, h => by
    simp only [List.set_cons_succ, List.countP_cons, List.getD_cons_succ]
    have := countP_set_add p xs j v (by simpa using h)
    omega

/-- The last index from `i` on at which `q` holds, as `oweFreshFrom`'s loop finds it, else `acc`. -/
def lastFrom {α : Type} (q : Nat → α → Bool) : List α → Nat → Option Nat → Option Nat
  | [], _, acc => acc
  | x :: xs, i, acc => lastFrom q xs (i + 1) (if q i x = true then some i else acc)

theorem forIn_last {α : Type} (q : Nat → α → Bool) (f : α → Option Nat × Nat → Id (ForInStep (Option Nat × Nat)))
    (hf : ∀ a s, f a s =
      if q s.2 a = true then ForInStep.yield (some s.2, s.2 + 1) else ForInStep.yield (s.1, s.2 + 1)) :
    ∀ (xs : List α) (acc : Option Nat) (i : Nat),
      forIn (m := Id) xs (acc, i) f = (lastFrom q xs i acc, xs.length + i)
  | [], acc, i => by simp [lastFrom]; rfl
  | x :: xs, acc, i => by
    rw [List.forIn_cons, hf]
    by_cases hq : q i x = true
    · simp only [hq, ↓reduceIte]
      show forIn (m := Id) xs (some i, i + 1) f = _
      rw [forIn_last q f hf xs _ (i + 1)]
      simp only [lastFrom, hq, ↓reduceIte, List.length_cons]
      rw [show xs.length + (i + 1) = xs.length + 1 + i by omega]
    · simp only [hq, Bool.false_eq_true, ↓reduceIte]
      show forIn (m := Id) xs (acc, i + 1) f = _
      rw [forIn_last q f hf xs _ (i + 1)]
      simp only [lastFrom, hq, Bool.false_eq_true, ↓reduceIte, List.length_cons]
      rw [show xs.length + (i + 1) = xs.length + 1 + i by omega]

/-- The condition of `oweFreshFrom`'s loop. -/
def startFrom (n : Nat) (id : String) (i : Nat) (e : Effect) : Bool :=
  decide (i ≥ n) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) &&
    e.owe.task == id

theorem startFrom_eq (n : Nat) (id : String) (i : Nat) (e : Effect) :
    startFrom n id i e = (decide (i ≥ n) && isStart id e) := by
  simp only [startFrom, isStart, Bool.and_assoc]

theorem oweFreshFrom_eq (l : List Effect) (n : Nat) (id : String) :
    oweFreshFrom l n id =
      match lastFrom (startFrom n id) l 0 none with
      | none => (l, none, false)
      | some k => (l.set k { l.getD k default with owe.fresh := true },
          if (l.getD k default).kind == EffectAwaitAgent then some (l.getD k default).id else none,
          (l.getD k default).kind == EffectAwaitChildren) := by
  unfold oweFreshFrom
  simp only [Id.run]
  rw [forIn_last (startFrom n id)]
  · cases lastFrom (startFrom n id) l 0 none <;> rfl
  · intro a s; rfl

theorem lastFrom_low {α : Type} (q : Nat → α → Bool) :
    ∀ (pre A : List α) (i : Nat) (acc : Option Nat), (∀ j x, pre[j]? = some x → q (i + j) x = false) →
      lastFrom q (pre ++ A) i acc = lastFrom q A (i + pre.length) acc
  | [], A, i, acc, _ => by simp
  | x :: pre, A, i, acc, h => by
    have hx : q i x = false := by simpa using h 0 x rfl
    simp only [List.cons_append, lastFrom, hx, Bool.false_eq_true, ↓reduceIte]
    rw [lastFrom_low q pre A (i + 1) acc (fun j y hy => by
      have := h (j + 1) y (by simpa using hy)
      rwa [show i + (j + 1) = i + 1 + j by omega] at this)]
    simp only [List.length_cons]
    rw [show i + 1 + pre.length = i + (pre.length + 1) by omega]

theorem lastFrom_none {α : Type} (q : Nat → α → Bool) :
    ∀ (A : List α) (i : Nat) (acc : Option Nat), (∀ j x, A[j]? = some x → q (i + j) x = false) →
      lastFrom q A i acc = acc
  | [], _, _, _ => rfl
  | x :: A, i, acc, h => by
    have hx : q i x = false := by simpa using h 0 x rfl
    simp only [lastFrom, hx, Bool.false_eq_true, ↓reduceIte]
    exact lastFrom_none q A (i + 1) acc (fun j y hy => by
      have := h (j + 1) y (by simpa using hy)
      rwa [show i + (j + 1) = i + 1 + j by omega] at this)

theorem lastFrom_one {α : Type} (P : α → Bool) (q : Nat → α → Bool) (n : Nat) (hq : ∀ i x, n ≤ i → q i x = P x) :
    ∀ (A : List α) (i : Nat) (acc : Option Nat), n ≤ i → A.countP P = 1 →
      ∃ j x, A[j]? = some x ∧ P x = true ∧ lastFrom q A i acc = some (i + j)
  | [], _, _, _, h => by simp at h
  | x :: A, i, acc, hi, h => by
    by_cases hx : P x = true
    · have h0 : A.countP P = 0 := by
        simp only [List.countP_cons, hx, ↓reduceIte] at h
        omega
      refine ⟨0, x, rfl, hx, ?_⟩
      simp only [lastFrom, hq i x hi, hx, ↓reduceIte]
      rw [lastFrom_none q A (i + 1) (some i) (fun j y hy => by
        rw [hq _ _ (by omega)]
        simpa using List.countP_eq_zero.mp h0 y (List.mem_of_getElem? hy))]
      rfl
    · have h1 : A.countP P = 1 := by
        simp only [List.countP_cons, hx, Bool.false_eq_true, ↓reduceIte, Nat.add_zero] at h
        exact h
      obtain ⟨j, y, hy, hP, hl⟩ := lastFrom_one P q n hq A (i + 1) (if q i x = true then some i else acc)
        (by omega) h1
      refine ⟨j + 1, y, by simpa using hy, hP, ?_⟩
      simp only [lastFrom]
      rw [hl, show i + 1 + j = i + (j + 1) by omega]

/-- `oweFreshFrom` from the end of `pre`, where the effects after it hold one start of `id`: that start is
marked. -/
theorem oweFreshFrom_one (pre A : List Effect) (id : String) (h1 : A.countP (isStart id) = 1) :
    ∃ j x, A[j]? = some x ∧ isStart id x = true ∧
      oweFreshFrom (pre ++ A) pre.length id = (pre ++ A.set j { x with owe.fresh := true },
        if x.kind == EffectAwaitAgent then some x.id else none, x.kind == EffectAwaitChildren) := by
  have hlow := lastFrom_low (startFrom pre.length id) pre A 0 none (fun j x hx => by
    have hj : j < pre.length := (List.getElem?_eq_some_iff.mp hx).1
    simp only [startFrom_eq, Nat.zero_add]
    simp [show ¬ (j ≥ pre.length) by omega])
  obtain ⟨j, x, hx, hP, hl⟩ := lastFrom_one (isStart id) (startFrom pre.length id) pre.length
    (fun i e hi => by simp [startFrom_eq, hi]) A (0 + pre.length) none (by omega) h1
  refine ⟨j, x, hx, hP, ?_⟩
  have hget : (pre ++ A).getD (0 + pre.length + j) default = x := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_append_right (by omega),
      show 0 + pre.length + j - pre.length = j by omega, hx]
    rfl
  rw [oweFreshFrom_eq, hlow, hl]
  dsimp only
  rw [hget, List.set_append_right _ _ (by omega), show 0 + pre.length + j - pre.length = j by omega]

/-- One start of `id` in `A`: every start of `id` in `A` is it. -/
theorem start_eq {A : List Effect} {id : String} {x e : Effect} (h1 : A.countP (isStart id) = 1) (hx : x ∈ A)
    (hP : isStart id x = true) (he : e ∈ A) (hPe : isStart id e = true) : e = x := by
  rw [List.countP_eq_length_filter] at h1
  obtain ⟨y, hy⟩ := List.length_eq_one_iff.mp h1
  have hxm : x ∈ A.filter (isStart id) := List.mem_filter.mpr ⟨hx, hP⟩
  have hem : e ∈ A.filter (isStart id) := List.mem_filter.mpr ⟨he, hPe⟩
  rw [hy, List.mem_singleton] at hxm hem
  rw [hxm, hem]

theorem countP_split {α : Type} (a b : α → Bool) (l : List α) :
    l.countP (fun e => a e && b e) + l.countP (fun e => a e && !b e) = l.countP a := by
  induction l with
  | nil => rfl
  | cons x xs ih =>
    simp only [List.countP_cons]
    cases a x <;> cases b x <;> simp <;> omega

theorem forIn_first {α β : Type} [Inhabited α] (p : α → Bool) (g : α → Nat → β)
    (f : α → Option β × Nat → Id (ForInStep (Option β × Nat)))
    (hf : ∀ a s, f a s = if p a = true then ForInStep.done (some (g a s.2), s.2) else ForInStep.yield (none, s.2 + 1)) :
    ∀ (xs : List α) (i : Nat), (forIn (m := Id) xs ((none : Option β), i) f) =
      match xs.findIdx? p with
      | some j => (some (g (xs.getD j default) (j + i)), j + i)
      | none => (none, xs.length + i)
  | [], i => by simp; rfl
  | x :: xs, i => by
    rw [List.forIn_cons, hf]
    by_cases hp : p x = true
    · simp [hp, List.findIdx?_cons]
      rfl
    · simp only [hp, Bool.false_eq_true, ↓reduceIte]
      show (forIn (m := Id) xs ((none : Option β), i + 1) f) = _
      rw [forIn_first p g f hf xs (i + 1)]
      simp only [List.findIdx?_cons, hp, Bool.false_eq_true, ↓reduceIte]
      cases h : xs.findIdx? p with
      | none =>
        simp only [Option.map_none, List.length_cons]
        rw [show xs.length + (i + 1) = xs.length + 1 + i by omega]
      | some j =>
        simp only [Option.map_some, List.getD_cons_succ]
        rw [show j + (i + 1) = j + 1 + i by omega]

/-- The agent waiter at `j` holds a start that begins a new session. -/
def markWaiter (st : Stepping) (j : Nat) : Stepping :=
  { st with s.agentWaiters := st.s.agentWaiters.set j { st.s.agentWaiters.getD j default with start.fresh := true } }

/-- `setAgentWaitFresh` read as a function: the first waiter of the episode, if any, holds a fresh start. -/
theorem setAgentWaitFresh_find (st : Stepping) (ep : Core.EffectID) :
    setAgentWaitFresh st ep = ((st.s.agentWaiters.findIdx? (·.episode == ep)).map (markWaiter st)).getD st := by
  unfold setAgentWaitFresh
  simp only [Id.run]
  rw [forIn_first (fun w => w.episode == ep)
    (fun w i => ({ st with s.agentWaiters := st.s.agentWaiters.set i { w with start.fresh := true } } : Stepping))]
  · cases h : st.s.agentWaiters.findIdx? (·.episode == ep) <;> rfl
  · intro a s; rfl

theorem tellsLoop_spec : ∀ (tells : List Effect) (x : Stepping),
    ∃ T, (tellsLoop tells x).effects = x.effects ++ T ∧
      (∀ p : Effect → Bool, (∀ (e : Effect) (i : Core.EffectID), p { e with id := i } = p e) →
        T.countP p = tells.countP p) ∧
      (∀ e ∈ T, ∃ f ∈ tells, ∃ i, e = { f with id := i }) ∧ (tellsLoop tells x).s.agentWaiters = x.s.agentWaiters ∧
      (tellsLoop tells x).s.childrenWait = x.s.childrenWait
  | [], x => ⟨[], by simp [tellsLoop, Id.run]; rfl, fun _ _ => rfl, fun _ h => (by cases h), rfl, rfl⟩
  | e :: rest, x => by
    obtain ⟨T, hT, hc, hk, hw, hcw⟩ := tellsLoop_spec rest (emit x e).2
    rw [tellsLoop_cons]
    refine ⟨{ e with id := x.s.lastEffect + 1 } :: T, by rw [hT]; simp [emit], fun p hp => ?_, fun f hf => ?_, hw, hcw⟩
    · simp only [List.countP_cons, hc p hp, hp]
    · rcases List.mem_cons.mp hf with rfl | hf
      · exact ⟨e, List.mem_cons_self, _, rfl⟩
      · obtain ⟨g, hg, i, hgi⟩ := hk f hf
        exact ⟨g, List.mem_cons_of_mem _ hg, i, hgi⟩

theorem tellsLoop_append : ∀ (a b : List Effect) (x : Stepping), tellsLoop (a ++ b) x = tellsLoop b (tellsLoop a x)
  | [], _, _ => rfl
  | e :: a, b, x => by rw [List.cons_append, tellsLoop_cons, tellsLoop_cons, tellsLoop_append a b]

/-- Where the tells end with `r`, the effects the loop adds end with `r`. -/
theorem last_of_loop {M : Stepping} {pre A T tells : List Effect} {r : Effect}
    (hM : M.effects = pre ++ A) (hT : (tellsLoop (tells ++ [r]) M).effects = M.effects ++ T) :
    ∃ m0 i, A ++ T = m0 ++ [{ r with id := i }] := by
  obtain ⟨T0, hT0, -⟩ := tellsLoop_spec tells M
  rw [tellsLoop_append, tellsLoop_cons] at hT
  have hl : (tellsLoop [] (emit (tellsLoop tells M) r).2).effects =
      (tellsLoop tells M).effects ++ [{ r with id := (tellsLoop tells M).s.lastEffect + 1 }] := rfl
  rw [hl, hT0, hM] at hT
  refine ⟨A ++ T0, (tellsLoop tells M).s.lastEffect + 1, ?_⟩
  have h := List.append_cancel_left (as := pre ++ A) (bs := T)
    (cs := T0 ++ [{ r with id := (tellsLoop tells M).s.lastEffect + 1 }])
    (by rw [← hT]; simp only [List.append_assoc])
  rw [h, List.append_assoc]

/-- Setting at `j` a value `q` refuses, in a list that holds at most one value of `p` (which each value of `q`
is) and a value of `q` at `j`, leaves no value of `q`. -/
theorem set_clears {α : Type} [Inhabited α] (p q : α → Bool) (l : List α) (j : Nat) (v : α) (hj : j < l.length)
    (h1 : l.countP p ≤ 1) (hqp : ∀ x, q x = true → p x = true) (hqj : q (l.getD j default) = true)
    (hqv : q v = false) : ∀ y ∈ l.set j v, q y = false := by
  have h := countP_set_add q l j v hj
  rw [hqj, hqv] at h
  have hle : l.countP q ≤ l.countP p := List.countP_mono_left (fun x _ hx => hqp x hx)
  have h0 : (l.set j v).countP q = 0 := by simp only [↓reduceIte, Bool.false_eq_true] at h; omega
  intro y hy
  simpa using List.countP_eq_zero.mp h0 y hy

/-- The agent waiters an entry leaves for an `await_agent` it adds, of an episode no waiter before had: one, of
`id`, holding no new session; and once the first of them is marked, every waiter of the episode holds one. -/
theorem waiter_marked (L L0 : List AgentWaiter) (id : String) (ep : Core.EffectID)
    (h1 : L.countP (·.episode == ep) = 1) (hno : ∀ w ∈ L0, w.episode ≠ ep)
    (hL : ∀ w ∈ L, w ∈ L0 ∨ (w.task = id ∧ w.start.fresh = false)) :
    (∃ w ∈ L, w.episode = ep) ∧ (∀ w ∈ L, w.episode = ep → w.task = id ∧ w.start.fresh = false) ∧
    ∃ j, L.findIdx? (·.episode == ep) = some j ∧
      (∃ w ∈ L.set j { L.getD j default with start.fresh := true }, w.episode = ep) ∧
      ∀ w ∈ L.set j { L.getD j default with start.fresh := true }, w.episode = ep → w.task = id ∧ w.start.fresh = true := by
  have hown : ∀ w ∈ L, w.episode = ep → w.task = id ∧ w.start.fresh = false := fun w hw he =>
    (hL w hw).resolve_left (fun h => hno w h he)
  obtain ⟨w0, hw0, he0⟩ := List.countP_pos_iff.mp (show 0 < L.countP (·.episode == ep) by omega)
  have he0' : w0.episode = ep := by simpa using he0
  cases hf : L.findIdx? (·.episode == ep) with
  | none =>
    have := List.findIdx?_eq_none_iff.mp hf w0 hw0
    simp [he0'] at this
  | some j =>
    obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    have hget : L.getD j default = L[j] := by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]; rfl
    have hje : L[j].episode = ep := by simpa using hp
    have hjo := hown L[j] (List.getElem_mem hj) hje
    refine ⟨⟨w0, hw0, he0'⟩, hown, j, rfl, ⟨{ L.getD j default with start.fresh := true },
      List.mem_iff_getElem.mpr ⟨j, by rw [List.length_set]; exact hj, List.getElem_set_self _⟩,
      by rw [hget]; exact hje⟩, fun w hw hwe => ⟨?_, ?_⟩⟩
    · rcases List.mem_or_eq_of_mem_set hw with hw | rfl
      · exact (hown w hw hwe).1
      · rw [hget]; exact hjo.1
    · have hc := set_clears (fun x : AgentWaiter => x.episode == ep) (fun x => x.episode == ep && !x.start.fresh)
        L j { L.getD j default with start.fresh := true } hj (by omega) (fun x hx => by simp_all)
        (by rw [hget]; simp [hje, hjo.2]) (by simp) w hw
      simpa [hwe] using hc

theorem two_ne (h : Int64) (hp : 0 < h) : h ≠ 2 * h := by
  intro he
  have h2 : (2 : Int64) * h = h + h := by
    rw [show (2 : Int64) = 1 + 1 from rfl, Int64.add_mul, Int64.one_mul]
  rw [h2] at he
  have : h = 0 := by
    have := congrArg (· - h) he
    simp at this
    exact this.symm
  subst this
  exact absurd hp (by decide)

theorem mootOf_kind {st : Stepping} {t : Task} {step : LineStep} {x : Effect} (h : MootOf st t step x) :
    x.kind = EffectMoot := by
  rcases h with ⟨o, -, -, -, -, hx⟩ | ⟨w, -, -, -, hx⟩ <;> rw [hx]

/-! ## What an entry keeps of the state: the issue, the owner and the limit -/

/-- The fields of the state the rerun notices read: the issue, the owner and the limit. -/
def kept (st : Stepping) := (st.s.issue, st.s.owner, st.s.rerunFreshAfter)

theorem tellEnded_kept (st : Stepping) (n : Notice) : kept (tellEnded st n) = kept st := by
  unfold tellEnded
  split <;> rfl

theorem mootOwed_kept (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    kept (mootOwed st m by_) = kept st := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => kept p.1 = kept st) rfl
      (fun o p hp => by split <;> exact hp)

theorem mootOwed_issue (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.issue = st.s.issue := congrArg (·.1) (mootOwed_kept st m by_)

theorem mootOwed_owner (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.owner = st.s.owner := congrArg (·.2.1) (mootOwed_kept st m by_)

theorem mootOwed_limit (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.rerunFreshAfter = st.s.rerunFreshAfter := congrArg (·.2.2) (mootOwed_kept st m by_)

theorem mootAgentTask_kept (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    kept (mootAgentTask st task by_) = kept st := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => kept p.1 = kept st) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split
    · exact hp
    · exact hp

theorem mootAgentTask_issue (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.issue = st.s.issue := congrArg (·.1) (mootAgentTask_kept st task by_)

theorem mootAgentTask_owner (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.owner = st.s.owner := congrArg (·.2.1) (mootAgentTask_kept st task by_)

theorem mootAgentTask_limit (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.rerunFreshAfter = st.s.rerunFreshAfter :=
  congrArg (·.2.2) (mootAgentTask_kept st task by_)

theorem forgetRunningAgent_kept (st : Stepping) (task : String) : kept (forgetRunningAgent st task) = kept st := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

theorem rememberRunningAgent_kept (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    kept (rememberRunningAgent st t step claim) = kept st := by
  unfold rememberRunningAgent
  split <;> rfl

theorem rememberHeldRetroAgent_kept (st : Stepping) (task : String) :
    kept (rememberHeldRetroAgent st task) = kept st := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | rfl | exact rememberRunningAgent_kept _ _ _ _

theorem emit_kept (st : Stepping) (e : Effect) : kept (emit st e).2 = kept st := rfl

theorem owe_kept (st : Stepping) (kind : EffectKind) (o : Owe) : kept (owe st kind o) = kept st := rfl

theorem ite_kept {c : Prop} [Decidable c] (a b : Stepping) :
    kept (if c then a else b) = if c then kept a else kept b := by
  split <;> rfl

theorem ite_id_kept {c : Prop} [Decidable c] (a b : Id Stepping) :
    kept (@ite (Id Stepping) c _ a b) = if c then kept a else kept b := by
  split <;> rfl

/-- Rewrites a goal's `kept` through every function above and `extra`, splitting each `if` it meets on the way;
a goal left on a record the code built closes by computation. -/
syntax "kept_tac" ("[" Lean.Parser.Tactic.simpLemma,* "]")? : tactic
macro_rules
  | `(tactic| kept_tac $[[$extra,*]]?) => do
    let extra := (extra.map (·.getElems)).getD #[]
    `(tactic| (repeat' (first
      | simp only [emit_kept, owe_kept, tellEnded_kept, mootOwed_kept, mootAgentTask_kept,
          forgetRunningAgent_kept, rememberRunningAgent_kept, rememberHeldRetroAgent_kept, ite_kept,
          ite_id_kept, ite_self, id_pure, id_run, id_bind, $extra,*]
      | split
      | (simp only [kept, emit, owe, mootAgentTask_issue, mootAgentTask_owner, mootAgentTask_limit, mootOwed_issue,
          mootOwed_owner, mootOwed_limit]; done))))

theorem takeMerge_kept (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    kept (takeMerge st t step claim ended) = kept st := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  kept_tac

theorem waitAgent_kept (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    kept (waitAgent st t step start since) = kept st := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  exact mootAgentTask_kept st t.id Core.EntrySuperseded

theorem holdsStart_kept (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    kept (holdsStart st t mb c n).2 = kept st := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  kept_tac

theorem enterReady_kept (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    kept (enterReady st t step claim mb c reason ended fromAgent failed) = kept st := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  kept_tac [takeMerge_kept]

theorem enter_kept (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    kept (enter st t mb c reason n) = kept st := by
  have h1 := holdsStart_kept (forgetRunningAgent st t.id) t mb c n
  rw [forgetRunningAgent_kept] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  rw [← h1]
  kept_tac [waitAgent_kept, enterReady_kept]

/-! ## What the copy's pieces write -/

theorem emit_effects (x : Stepping) (e : Effect) :
    (emit x e).2.effects = x.effects ++ [{ e with id := x.s.lastEffect + 1 }] := by
  simp [emit]

theorem put_getD (l : List Task) (k j : Nat) (u : Task) :
    (putTask l k u).getD j default = if j = k ∧ k < l.length then u else l.getD j default := by
  unfold putTask
  by_cases hj : j = k
  · subst hj
    by_cases hk : j < l.length
    · simp [List.getD_eq_getElem?_getD, hk]
    · simp [hk, List.set_eq_of_length_le (Nat.le_of_not_lt hk)]
  · simp [hj, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]

/-- Writing at `k` a task with the count of the task there keeps every task's count. -/
theorem reruns_put_same (l : List Task) (k : Nat) (u : Task) (hu : u.reruns = (l.getD k default).reruns) (j : Nat) :
    ((putTask l k u).getD j default).reruns = (l.getD j default).reruns := by
  rw [put_getD]
  split
  · rename_i h; rw [h.1]; exact hu
  · rfl

theorem countRound_reruns (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    (countRound s t pr p).1.reruns = t.reruns := by
  unfold countRound
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals rfl

theorem countRound_isCap (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    ∀ e ∈ (countRound s t pr p).2, isCap e = true := by
  by_cases h : openMergeForHead pr = false ∧ (s.roundCap > 0 && t.rounds + 1 - t.conflictRounds >= s.roundCap) = true
  · rw [countRound_tells_exact s t pr p h.1 h.2]
    exact capTells_cap s t p
  · rw [countRound_tells_none s t pr p (by
      cases h1 : openMergeForHead pr <;>
        cases h2 : (s.roundCap > 0 && t.rounds + 1 - t.conflictRounds >= s.roundCap) <;> simp_all)]
    intro e he
    cases he

theorem cap_not_rerun {e : Effect} (h : isCap e = true) : isRerunNotice e = false := by
  simp only [isCap, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
  rcases h with (h | h) | ⟨h1, h2⟩
  · simp [isRerunNotice, isNoticeOf, h, EffectPost, EffectNotice]
  · simp [isRerunNotice, isNoticeOf, h, EffectTell, EffectNotice]
  · simp [isRerunNotice, isNoticeOf, h2, NoticePullRequestBlocked, NoticeRerunFresh, NoticeRerunController]

theorem ite_iff {p q : Prop} [Decidable p] [Decidable q] (h : p ↔ q) (a b : Nat) :
    (if p then a else b) = (if q then a else b) := by
  by_cases hp : p
  · simp [hp, h.mp hp]
  · have hq : ¬ q := fun hq => hp (h.mpr hq)
    simp [hp, hq]

/-- `rerunTells` read as row 4's words: the run again starts fresh where the count reaches a positive limit; the
owner is told there unless the owner works the step; the controller is told at twice the limit where the owner
does not work the step, or at the limit where the owner does; each tell is the whole notice the copy writes, and
there is at most one. -/
theorem rerunTells_spec (s : State) (t : Task) (again : Bool) :
    ((rerunTells s t again).1 = true ↔ 0 < s.rerunFreshAfter ∧ again = true ∧ t.reruns = s.rerunFreshAfter) ∧
    (rerunTells s t again).2.countP (isNoticeOf NoticeRerunFresh) =
      (if 0 < s.rerunFreshAfter ∧ again = true ∧ t.reruns = s.rerunFreshAfter ∧
          ¬ (stepAt t t.«at»).1.owner = true then 1 else 0) ∧
    (rerunTells s t again).2.countP (isNoticeOf NoticeRerunController) =
      (if 0 < s.rerunFreshAfter ∧ again = true ∧
          ((t.reruns = 2 * s.rerunFreshAfter ∧ ¬ (stepAt t t.«at»).1.owner = true) ∨
            (t.reruns = s.rerunFreshAfter ∧ (stepAt t t.«at»).1.owner = true)) then 1 else 0) ∧
    (∀ e ∈ (rerunTells s t again).2, isRerunNotice e = true ∧ again = true ∧
      (isNoticeOf NoticeRerunFresh e = true →
        e = { (default : Effect) with
          kind := EffectNotice
          notice := { (default : Notice) with
            to := s.owner, kind := NoticeRerunFresh, task := t.id, place := t.«at»
            role := (stepAt t t.«at»).1.role
            why := rerunFreshWords s.issue t.id t.«at» (stepAt t t.«at»).1.role t.reruns } }) ∧
      (isNoticeOf NoticeRerunController e = true →
        e = { (default : Effect) with
          kind := EffectNotice
          notice := { (default : Notice) with
            to := "", kind := NoticeRerunController, task := t.id, place := t.«at»
            role := (stepAt t t.«at»).1.role
            why := if t.reruns = s.rerunFreshAfter then
                rerunFreshWords s.issue t.id t.«at» (stepAt t t.«at»).1.role t.reruns
              else rerunControllerWords s.issue t.id t.«at» (stepAt t t.«at»).1.role t.reruns } })) ∧
    ((rerunTells s t again).2 = [] ∨ ∃ r, (rerunTells s t again).2 = [r]) := by
  unfold rerunTells
  dsimp only
  cases again with
  | false => simp
  | true =>
    by_cases hp : 0 < s.rerunFreshAfter
    · have hle : ¬ s.rerunFreshAfter ≤ 0 := Int64.not_le.mpr hp
      have h3 : ¬ s.rerunFreshAfter = 2 * s.rerunFreshAfter := two_ne _ hp
      have h4 : ¬ 2 * s.rerunFreshAfter = s.rerunFreshAfter := fun h => h3 h.symm
      by_cases h1 : t.reruns = s.rerunFreshAfter
      · cases ho : (stepAt t t.«at»).1.owner <;>
          simp [hle, hp, h1, h3, ho, isNoticeOf, isRerunNotice, NoticeRerunFresh, NoticeRerunController]
      · by_cases h2 : t.reruns = 2 * s.rerunFreshAfter
        · cases ho : (stepAt t t.«at»).1.owner <;>
            simp [hle, hp, h1, h2, h4, ho, isNoticeOf, isRerunNotice, NoticeRerunFresh, NoticeRerunController]
        · simp [hle, hp, h1, h2]
    · have hle : s.rerunFreshAfter ≤ 0 := Int64.not_lt.mp hp
      simp [hle, hp]

/-- Ending a task's open runs adds only ends of runs and keeps the tasks, the agent waits and the wait on open
children. -/
theorem endOpenRuns_shape (st : Stepping) (id : String) (place target : Int64) :
    ∃ ends, (endOpenRuns st id place target).effects = st.effects ++ ends ∧ (∀ x ∈ ends, x.kind = EffectEndStep) ∧
      (endOpenRuns st id place target).s.tasks = st.s.tasks ∧
      (endOpenRuns st id place target).s.agentWaiters = st.s.agentWaiters ∧
      (endOpenRuns st id place target).s.childrenWait = st.s.childrenWait := by
  unfold endOpenRuns
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  refine forIn_inv _ _ _ (fun x : Stepping => ∃ ends, x.effects = st.effects ++ ends ∧
      (∀ y ∈ ends, y.kind = EffectEndStep) ∧ x.s.tasks = st.s.tasks ∧ x.s.agentWaiters = st.s.agentWaiters ∧
      x.s.childrenWait = st.s.childrenWait) ⟨[], by simp, by simp, rfl, rfl, rfl⟩ (fun r x hx => ?_)
  obtain ⟨ends, he, hk, ht, hw, hc⟩ := hx
  split
  · simp only [ForInStep.val]
    refine ⟨ends ++ [_], by rw [emit_effects, he, List.append_assoc], fun y hy => ?_, ht, hw, hc⟩
    rcases List.mem_append.mp hy with hy | hy
    · exact hk y hy
    · rw [List.mem_singleton.mp hy]
  · exact ⟨ends, he, hk, ht, hw, hc⟩

theorem forgetRunningAgent_keeps (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.agentWaiters = st.s.agentWaiters ∧
      (forgetRunningAgent st task).effects = st.effects ∧ (forgetRunningAgent st task).s.tasks = st.s.tasks := by
  unfold forgetRunningAgent
  split
  · exact ⟨rfl, rfl, rfl⟩
  · dsimp only
    split <;> exact ⟨rfl, rfl, rfl⟩

/-- What a current `head_failed` does first, before it looks at the task (`prefixOf`): withdraw the task's owed
starts and forget its running agent. It keeps the tasks, the agent waits, the issue, the owner and the limit, and
adds only withdrawals. -/
theorem prefix_shape (s : State) (at_ : Core.Time) (T : Task) :
    (prefixOf s at_ T).s.tasks = s.tasks ∧ (prefixOf s at_ T).s.agentWaiters = s.agentWaiters ∧
      kept (prefixOf s at_ T) = (s.issue, s.owner, s.rerunFreshAfter) ∧
      ∀ e ∈ (prefixOf s at_ T).effects, e.kind = EffectMoot := by
  obtain ⟨ow, L, ms, hm, hms⟩ := EnterExact.mootOwed_eq { s := s, effects := [], «at» := at_ }
    (fun o => o.task == T.id) Core.EntrySuperseded
  obtain ⟨hw, he, ht⟩ := forgetRunningAgent_keeps (mootOwed { s := s, effects := [], «at» := at_ }
    (fun o => o.task == T.id) Core.EntrySuperseded) T.id
  have hk := forgetRunningAgent_kept (mootOwed { s := s, effects := [], «at» := at_ }
    (fun o => o.task == T.id) Core.EntrySuperseded) T.id
  simp only [prefixOf]
  rw [hw, he, ht, hk, hm]
  refine ⟨rfl, rfl, rfl, fun e he => ?_⟩
  obtain ⟨o, -, -, he'⟩ := hms e (by simpa using he)
  rw [he']

/-! ## A failed head at the head of the last return -/

theorem repeat_spec (s : State) (at_ : Core.Time) (ti : Nat) (t : Task) (hf : HeadFailed)
    (ht : t.reruns = (s.tasks.getD ti default).reruns) :
    (∀ j, ((repeatHeadFailed s at_ ti t hf).1.tasks.getD j default).reruns = (s.tasks.getD j default).reruns) ∧
    ∀ e ∈ (repeatHeadFailed s at_ ti t hf).2, e.kind = EffectTell := by
  unfold repeatHeadFailed
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  split
  · exact ⟨fun _ => rfl, fun e he => by cases he⟩
  · dsimp only
    refine forIn_inv _ _ _ (fun x : Stepping => (∀ j, (x.s.tasks.getD j default).reruns =
        (s.tasks.getD j default).reruns) ∧ ∀ e ∈ x.effects, e.kind = EffectTell)
      ⟨fun j => reruns_put_same _ _ _ (by exact ht) j, fun e he => by cases he⟩ (fun _ x hx => ?_)
    split
    · refine ⟨hx.1, fun e he => ?_⟩
      simp only [ForInStep.val] at he
      rw [emit_effects] at he
      rcases List.mem_append.mp he with he | he
      · exact hx.2 e he
      · rw [List.mem_singleton.mp he]
    · exact hx

theorem headFailed_repeat (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head = hf.head) :
    headFailed s at_ hf = repeatHeadFailed s at_ (taskIndex s.tasks hf.task).1 (named s hf) hf := by
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  have e1 := (taskIndex_found_iff _ _).mpr hm
  have e3 : (hf.head == "") = false := by simpa using hne
  have e4 : (hf.head != (named s hf).pullHead) = false := by simpa using hph
  have e5 : ((named s hf).state == TaskRunning || (named s hf).state == TaskPassed) = true := by
    rcases hrun with h | h <;> rw [h] <;> decide
  have e6 : ((named s hf).lastReturn.head == hf.head) = true := by simpa using hr
  simp only [named] at e4 e5 e6 hok
  unfold headFailed
  simp only [Id.run_bind, id_pure, id_run, id_bind, e1, hl, e3, e4, e5, e6, hok, Bool.not_true, Bool.or_false,
    Bool.false_or, Bool.false_eq_true, ↓reduceIte]

/-! ## A first return of a task that implements -/

/-- The arm of `headFailed` for a task that implements, from its count of the round on, as the copy writes it. -/
def armCode (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool) (id why : String)
    (place target : Int64) : State × List Effect := Id.run do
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
  st := endOpenRuns st id place target
  return (st.s, st.effects)

theorem armCode_eq (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool)
    (id why : String) (place target : Int64) :
    armCode st ti counted tells again id why place target =
      let r := endOpenRuns (rerunTail (enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default
        why default) st.effects.length id counted again tells) id place target
      (r.s, r.effects) := by
  unfold armCode rerunTail markFresh tellsLoop
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  generalize enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default why default = E
  generalize rerunTells E.s counted again = R
  obtain ⟨fresh, told⟩ := R
  cases fresh
  · rfl
  · generalize oweFreshFrom E.effects st.effects.length id = r
    obtain ⟨effects, waited, held⟩ := r
    cases waited <;> cases held <;> rfl

set_option maxHeartbeats 2000000 in
theorem headFailed_arm (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head ≠ hf.head) (himp : implements (named s hf) = true) :
    headFailed s at_ hf =
      let T := named s hf
      let target := (returnPlace T 0).1
      let again := target == T.«at»
      let T2 : Task := { T with
        «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
        reruns := if again = true then T.reruns + 1 else 0, lastReturn := { head := hf.head, failing := hf.failing } }
      let ct := countRound (prefixOf s at_ T).s T2 (ownPull T) T.«at»
      armCode (prefixOf s at_ T) (taskIndex s.tasks hf.task).1 ct.1 ct.2 again T.id
        (headFailedWords s.issue T.id hf) T.«at» target := by
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  have e1 := (taskIndex_found_iff _ _).mpr hm
  have e3 : (hf.head == "") = false := by simpa using hne
  have e4 : (hf.head != (named s hf).pullHead) = false := by simpa using hph
  have e5 : ((named s hf).state == TaskRunning || (named s hf).state == TaskPassed) = true := by
    rcases hrun with h | h <;> rw [h] <;> decide
  have e6 : ((named s hf).lastReturn.head == hf.head) = false := by simpa using hr
  simp only [named] at e4 e5 e6 hok himp
  unfold headFailed armCode
  simp only [Id.run_bind, id_pure, id_run, id_bind, e1, hl, e3, e4, e5, e6, hok, himp, Bool.not_true, Bool.or_false,
    Bool.false_or, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- An entry at a working step, moved back with the default handoff and no phase-finished notice: it adds
withdrawals, exactly one start of `t`, unmarked, an `owe_task` or an `await_agent`, and its open; it writes only
`t`'s index, keeping its place and its count; it keeps the wait on open children; and where it waits for the agent,
every agent wait it leaves was there before or is `t`'s and unmarked, and its episode's wait is one. -/
theorem enter_arm (st : Stepping) (t : Task) (why : String) (k : Nat)
    (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = t)
    (hw : Working t t.«at») :
    let E := enter st t true default why default
    ∃ x A, E.effects = st.effects ++ A ∧ x ∈ A ∧ A.countP (isStart t.id) = 1 ∧ isStart t.id x = true ∧
      x.owe.fresh = false ∧ (x.kind = EffectOweTask ∨ x.kind = EffectAwaitAgent) ∧
      (∀ e ∈ A, isAnyStart e = true → e = x) ∧ (∀ e ∈ A, e.kind ≠ EffectNotice ∧ e.kind ≠ EffectEndStep) ∧
      (∀ j, j ≠ k → E.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      (E.s.tasks.getD k default).«at» = t.«at» ∧ (E.s.tasks.getD k default).reruns = t.reruns ∧
      E.s.childrenWait = st.s.childrenWait ∧
      (x.kind = EffectAwaitAgent →
        (∀ w ∈ E.s.agentWaiters, w ∈ st.s.agentWaiters ∨ (w.task = t.id ∧ w.start.fresh = false)) ∧
        ((∀ w ∈ st.s.agentWaiters, w.episode ≠ x.id) → E.s.agentWaiters.countP (·.episode == x.id) = 1)) := by
  intro E
  obtain ⟨-, -, -, hoth, -, h2, h3⟩ := enter_exact st t default why default k hkk hkl hget hw.1 hw.2.1 hw.2.2
  have hc := not_childrenHold_default st.s t
  have htail : ∀ tail, EndedTail (default : Notice) tail → tail = [] := fun tail h => by
    rcases h with ⟨-, h⟩ | ⟨h, -⟩
    · exact h
    · exact absurd rfl h
  have hks : ∀ e : Effect, (e.kind = EffectMoot ∨ e.kind = EffectOpen) →
      isAnyStart e = false ∧ isStart t.id e = false ∧ e.kind ≠ EffectNotice ∧ e.kind ≠ EffectEndStep := by
    intro e h
    rcases h with h | h <;> refine ⟨?_, ?_, ?_, ?_⟩ <;>
      simp [isAnyStart, isStart, h, EffectMoot, EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren,
        EffectNotice, EffectEndStep]
  by_cases hb : Busy st.s t
  · obtain ⟨htk, ms, aa, op, tail, w, he, hm, hak, haw, hop, ht, hwin, hws, hwe, hwt, -, -, -, -, -, -, -, -,
      hwall, -, hcw⟩ := h2 hc hb
    rw [htail tail ht, List.append_nil] at he
    have hms : ∀ e ∈ ms, e.kind = EffectMoot := fun e he => mootOf_kind (hm e he)
    have hopk : op.kind = EffectOpen := hop.1
    have haf : aa.owe.fresh = false := by rw [haw]; rfl
    have hat : aa.owe.task = t.id := by rw [haw]
    have hPa : isStart t.id aa = true := by simp [isStart, hak, hat]
    have hmem : ∀ e ∈ ms ++ [aa, op], e ∈ ms ∨ e = aa ∨ e = op := fun e he' => by
      simp only [List.mem_append, List.mem_cons, List.not_mem_nil, or_false] at he'
      exact he'
    refine ⟨aa, ms ++ [aa, op], by rw [he, List.append_assoc], by simp, ?_, hPa, haf, Or.inr hak, ?_, ?_, hoth,
      by rw [htk], by rw [htk], hcw, fun _ => ⟨?_, fun hno => ?_⟩⟩
    · rw [List.countP_append, List.countP_eq_zero.mpr (fun e he' => by simp [(hks e (Or.inl (hms e he'))).2.1])]
      simp [hPa, (hks op (Or.inr hopk)).2.1]
    · intro e he' hs
      rcases hmem e he' with he' | rfl | rfl
      · rw [(hks e (Or.inl (hms e he'))).1] at hs; cases hs
      · rfl
      · rw [(hks e (Or.inr hopk)).1] at hs; cases hs
    · intro e he'
      rcases hmem e he' with he' | rfl | rfl
      · exact ⟨(hks e (Or.inl (hms e he'))).2.2.1, (hks e (Or.inl (hms e he'))).2.2.2⟩
      · rw [hak]; exact ⟨by decide, by decide⟩
      · exact ⟨(hks e (Or.inr hopk)).2.2.1, (hks e (Or.inr hopk)).2.2.2⟩
    · intro y hy
      rcases hwall y hy with rfl | ⟨hy', -⟩
      · exact Or.inr ⟨hwt, by rw [hws, haf]⟩
      · exact Or.inl hy'
    · obtain ⟨hcT, -⟩ := enter_busy_counts st t default why default k hkk hkl hget hw.1 hw.2.1 hw.2.2 hc hb
      have hle : E.s.agentWaiters.countP (·.episode == aa.id) ≤ E.s.agentWaiters.countP (·.task == t.id) := by
        apply List.countP_mono_left
        intro y hy hye
        rcases hwall y hy with rfl | ⟨hy', -⟩
        · simp [hwt]
        · exact absurd (by simpa using hye) (hno y hy')
      have hpos : 0 < E.s.agentWaiters.countP (·.episode == aa.id) :=
        List.countP_pos_iff.mpr ⟨w, hwin, by simp [hwe]⟩
      have hcT' : E.s.agentWaiters.countP (·.task == t.id) = 1 := hcT
      omega
  · obtain ⟨htk, ms, ot, op, tail, he, hm, hok, how, hop, ht, -, hcw⟩ := h3 hc hb
    rw [htail tail ht, List.append_nil] at he
    have hms : ∀ e ∈ ms, e.kind = EffectMoot := fun e he => mootOf_kind (hm e he)
    have hopk : op.kind = EffectOpen := hop.1
    have hof : ot.owe.fresh = false := by rw [how]; rfl
    have hot : ot.owe.task = t.id := by rw [how]
    have hPo : isStart t.id ot = true := by simp [isStart, hok, hot]
    have hmem : ∀ e ∈ ms ++ [ot, op], e ∈ ms ∨ e = ot ∨ e = op := fun e he' => by
      simp only [List.mem_append, List.mem_cons, List.not_mem_nil, or_false] at he'
      exact he'
    refine ⟨ot, ms ++ [ot, op], by rw [he, List.append_assoc], by simp, ?_, hPo, hof, Or.inl hok, ?_, ?_, hoth,
      by rw [htk], by rw [htk], hcw, fun hxa => absurd (hok.symm.trans hxa) (by decide)⟩
    · rw [List.countP_append, List.countP_eq_zero.mpr (fun e he' => by simp [(hks e (Or.inl (hms e he'))).2.1])]
      simp [hPo, (hks op (Or.inr hopk)).2.1]
    · intro e he' hs
      rcases hmem e he' with he' | rfl | rfl
      · rw [(hks e (Or.inl (hms e he'))).1] at hs; cases hs
      · rfl
      · rw [(hks e (Or.inr hopk)).1] at hs; cases hs
    · intro e he'
      rcases hmem e he' with he' | rfl | rfl
      · exact ⟨(hks e (Or.inl (hms e he'))).2.2.1, (hks e (Or.inl (hms e he'))).2.2.2⟩
      · rw [hok]; exact ⟨by decide, by decide⟩
      · exact ⟨(hks e (Or.inr hopk)).2.2.1, (hks e (Or.inr hopk)).2.2.2⟩

/-- Marking from the end of `pre` the one start `x` an entry added, where `fr`, with the agent wait that holds it:
what the effects and the waits become. -/
theorem mark_spec (E : Stepping) (pre A : List Effect) (x : Effect) (id : String) (fr : Bool)
    (L0 : List AgentWaiter) (hE : E.effects = pre ++ A) (hxA : x ∈ A) (hA1 : A.countP (isStart id) = 1)
    (hP : isStart id x = true) (hxf : x.owe.fresh = false) (hk : x.kind = EffectOweTask ∨ x.kind = EffectAwaitAgent)
    (hW : x.kind = EffectAwaitAgent → (∀ w ∈ E.s.agentWaiters, w ∈ L0 ∨ (w.task = id ∧ w.start.fresh = false)) ∧
      ((∀ w ∈ L0, w.episode ≠ x.id) → E.s.agentWaiters.countP (·.episode == x.id) = 1)) :
    let M := if fr = true then markFresh E pre.length id else E
    ∃ A', M.effects = pre ++ A' ∧
      A'.countP (freshStart id) = (if fr = true then 1 else 0) ∧
      A'.countP (staleStart id) = (if fr = true then 0 else 1) ∧
      (∀ e ∈ A', e ∈ A ∨ (e.kind = x.kind ∧ e.id = x.id ∧ e.owe.task = x.owe.task)) ∧
      M.s.tasks = E.s.tasks ∧ M.s.childrenWait = E.s.childrenWait ∧
      (x.kind = EffectAwaitAgent → (∀ w ∈ L0, w.episode ≠ x.id) →
        (∃ w ∈ M.s.agentWaiters, w.episode = x.id) ∧
        ∀ w ∈ M.s.agentWaiters, w.episode = x.id → w.task = id ∧ w.start.fresh = fr) := by
  intro M
  have hAf : ∀ e ∈ A, isStart id e = true → e.owe.fresh = false := fun e he hs => by
    rw [start_eq hA1 hxA hP he hs]; exact hxf
  have hAfr : A.countP (freshStart id) = 0 := List.countP_eq_zero.mpr fun e he => by
    simp only [freshStart, Bool.and_eq_true, not_and]
    intro hs
    simp [hAf e he hs]
  have hAst : A.countP (staleStart id) = 1 := by
    have h := countP_split (isStart id) (fun e => e.owe.fresh) A
    change A.countP (freshStart id) + A.countP (staleStart id) = A.countP (isStart id) at h
    omega
  cases fr with
  | false =>
    have hM : M = E := rfl
    refine ⟨A, by rw [hM, hE], hAfr, hAst, fun e he => Or.inl he, by rw [hM], by rw [hM], fun hxa hno => ?_⟩
    obtain ⟨hL, h1⟩ := hW hxa
    obtain ⟨hex, hall, -⟩ := waiter_marked E.s.agentWaiters L0 id x.id (h1 hno) hno hL
    exact ⟨hex, hall⟩
  | true =>
    obtain ⟨j, x0, hx0, hP0, hof⟩ := oweFreshFrom_one pre A id hA1
    have hx0x : x0 = x := start_eq hA1 hxA hP (List.mem_of_getElem? hx0) hP0
    rw [hx0x] at hx0 hof
    have hjA : j < A.length := (List.getElem?_eq_some_iff.mp hx0).1
    have hgx : A.getD j default = x := by rw [List.getD_eq_getElem?_getD, hx0]; rfl
    let v : Effect := { x with owe.fresh := true }
    let E1 : Stepping := { E with effects := pre ++ A.set j v }
    have hc : (x.kind == EffectAwaitChildren) = false := by rcases hk with h | h <;> rw [h] <;> decide
    have hmark : M = if x.kind == EffectAwaitAgent then setAgentWaitFresh E1 x.id else E1 := by
      show markFresh E pre.length id = _
      unfold markFresh
      rw [hE, hof]
      dsimp only
      cases h1 : (x.kind == EffectAwaitAgent) <;> simp only [h1, hc, ↓reduceIte, Bool.false_eq_true, E1, v]
    have hM1 : M.effects = pre ++ A.set j v ∧ M.s.tasks = E.s.tasks ∧ M.s.childrenWait = E.s.childrenWait := by
      rw [hmark]
      split
      · obtain ⟨ws, hws⟩ := setAgentWaitFresh_eq E1 x.id
        rw [hws]; exact ⟨rfl, rfl, rfl⟩
      · exact ⟨rfl, rfl, rfl⟩
    refine ⟨A.set j v, hM1.1, ?_, ?_, fun e he => ?_, hM1.2.1, hM1.2.2, fun hxa hno => ?_⟩
    · have h := countP_set_add (freshStart id) A j v hjA
      have h1 : freshStart id x = false := by simp [freshStart, hxf]
      have h2 : freshStart id v = true := by
        show (isStart id x && true) = true
        rw [hP]; rfl
      rw [hgx, h1, h2] at h
      simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero] at h
      simp only [↓reduceIte]
      omega
    · have h := countP_set_add (staleStart id) A j v hjA
      have h1 : staleStart id x = true := by simp [staleStart, hxf, hP]
      have h2 : staleStart id v = false := by
        show (isStart id x && !true) = false
        simp
      rw [hgx, h1, h2] at h
      simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero] at h
      simp only [↓reduceIte]
      omega
    · rcases List.mem_or_eq_of_mem_set he with he | rfl
      · exact Or.inl he
      · exact Or.inr ⟨rfl, rfl, rfl⟩
    · obtain ⟨hL, h1⟩ := hW hxa
      obtain ⟨-, -, j', hjf, hex, hall⟩ := waiter_marked E.s.agentWaiters L0 id x.id (h1 hno) hno hL
      have hMw : M.s.agentWaiters =
          E.s.agentWaiters.set j' { E.s.agentWaiters.getD j' default with start.fresh := true } := by
        rw [hmark]
        simp only [hxa, beq_self_eq_true, ↓reduceIte]
        rw [setAgentWaitFresh_find]
        show (((E.s.agentWaiters.findIdx? (·.episode == x.id)).map (markWaiter E1)).getD E1).s.agentWaiters = _
        rw [hjf]
        rfl
      rw [hMw]
      exact ⟨hex, hall⟩

/-- The arm, read as the rule: what a first return of a task that implements leaves, from what it found. -/
theorem arm_spec (s : State) (P : Stepping) (ti : Nat) (T ct1 : Task) (tells : List Effect) (target : Int64)
    (why : String) (hPt : P.s.tasks = s.tasks) (hPw : P.s.agentWaiters = s.agentWaiters)
    (hPk : kept P = (s.issue, s.owner, s.rerunFreshAfter)) (hPe : ∀ e ∈ P.effects, e.kind = EffectMoot)
    (hti : (taskIndex s.tasks T.id).1 = ti) (hlt : ti < s.tasks.length) (hT : s.tasks.getD ti default = T)
    (hcid : ct1.id = T.id) (hcat : ct1.«at» = target) (hcline : ct1.line = T.line)
    (hcr : ct1.reruns = if (target == T.«at») = true then T.reruns + 1 else 0)
    (hq : Quiet tells) (hcap : ∀ e ∈ tells, isRerunNotice e = false) (hwt : Working T target) :
    let out := endOpenRuns (rerunTail (enter { P with s.tasks := putTask P.s.tasks ti ct1 } ct1 true default why
      default) P.effects.length T.id ct1 (target == T.«at») tells) T.id T.«at» target
    RerunArm s ti T target out.s out.effects := by
  intro out
  let st3 : Stepping := { P with s.tasks := putTask P.s.tasks ti ct1 }
  let E := enter st3 ct1 true default why default
  let ag := target == T.«at»
  let R := rerunTells E.s ct1 ag
  let M := if R.1 = true then markFresh E P.effects.length T.id else E
  let L := tellsLoop (tells ++ R.2) M
  have hout : out = endOpenRuns L T.id T.«at» target := rfl
  have h3t : st3.s.tasks = putTask s.tasks ti ct1 := by show putTask P.s.tasks ti ct1 = _; rw [hPt]
  have hids : st3.s.tasks.map (·.id) = s.tasks.map (·.id) := by rw [h3t]; exact ids_put (by rw [hT, hcid])
  have hkk : (taskIndex st3.s.tasks ct1.id).1 = ti := by rw [taskIndex_of_ids _ hids, hcid, hti]
  have hkl : ti < st3.s.tasks.length := by
    have := congrArg List.length hids
    simp only [List.length_map] at this
    omega
  have hget : st3.s.tasks.getD ti default = ct1 := by rw [h3t]; exact putTask_getD_same hlt
  have hwc : Working ct1 ct1.«at» := by
    unfold Working at hwt ⊢
    rw [hcat, stepAt_congr hcline]
    exact hwt
  obtain ⟨x, A, hEA, hxA, hA1, hPx, hxf, hxk, hAst, hAnn, hoth, hEat, hErr, hEcw, hEw⟩ :=
    enter_arm st3 ct1 why ti hkk hkl hget hwc
  rw [hcid] at hA1 hPx
  have hEk : kept E = (s.issue, s.owner, s.rerunFreshAfter) := (enter_kept st3 ct1 true default why default).trans hPk
  have hEi : E.s.issue = s.issue := congrArg (·.1) hEk
  have hEo : E.s.owner = s.owner := congrArg (·.2.1) hEk
  have hEH : E.s.rerunFreshAfter = s.rerunFreshAfter := congrArg (·.2.2) hEk
  obtain ⟨hR1, hRf, hRc, hRe, hR0⟩ := rerunTells_spec E.s ct1 ag
  rw [hEH] at hR1 hRf hRc
  have hEA' : E.effects = P.effects ++ A := hEA
  obtain ⟨A', hMe, hA'f, hA's, hA'm, hMt, hMcw, hMw⟩ :=
    mark_spec E P.effects A x T.id R.1 st3.s.agentWaiters hEA' hxA hA1 hPx hxf hxk (by rw [← hcid]; exact hEw)
  have hRq : Quiet (tells ++ R.2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact hq e he
    · exact rerunTells_quiet E.s ct1 ag e he
  obtain ⟨Tl, hLe, hTc, hTk, hLw, hLcw⟩ := tellsLoop_spec (tells ++ R.2) M
  have hLt : L.s.tasks = M.s.tasks := tellsLoop_tasks _ _
  obtain ⟨ends, hOe, hOk, hOt, hOw, hOcw⟩ := endOpenRuns_shape L T.id T.«at» target
  have heff : out.effects = P.effects ++ A' ++ Tl ++ ends := by rw [hout, hOe, hLe, hMe]
  have hTq : ∀ e ∈ Tl, e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell := fun e he => by
    obtain ⟨f, hf, i, rfl⟩ := hTk e he
    exact hRq f hf
  have hos : out.s.tasks = E.s.tasks := by rw [hout, hOt, hLt, hMt]
  have hagain : (target == T.«at») = true ↔ target = T.«at» := beq_iff_eq
  have hstep : target = T.«at» → stepAt ct1 ct1.«at» = stepAt T T.«at» := fun h => by
    rw [hcat, stepAt_congr hcline, h]
  have hrr : target = T.«at» → ct1.reruns = T.reruns + 1 := fun h => by rw [hcr]; simp [h]
  have hfresh : R.1 = true ↔ (0 < s.rerunFreshAfter ∧ target = T.«at» ∧ T.reruns + 1 = s.rerunFreshAfter) := by
    rw [hR1]
    constructor
    · rintro ⟨h0, h1, h2⟩
      have h1' := hagain.mp h1
      exact ⟨h0, h1', by rw [← hrr h1']; exact h2⟩
    · rintro ⟨h0, h1, h2⟩
      exact ⟨h0, hagain.mpr h1, by rw [hrr h1]; exact h2⟩
  have hxT : x.owe.task = T.id := by
    simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hPx
    exact hPx.2
  have hsa : ∀ (id : String) (e : Effect), isStart id e = true → isAnyStart e = true := by
    intro id e h
    simp only [isStart, Bool.and_eq_true] at h
    exact h.1
  have hA'task : ∀ e ∈ A', isAnyStart e = true → e.owe.task = T.id ∧ e.kind = x.kind ∧ e.id = x.id := by
    intro e he hs
    rcases hA'm e he with he' | ⟨hk, hi, ht⟩
    · rw [hAst e he' hs]; exact ⟨hxT, rfl, rfl⟩
    · exact ⟨ht.trans hxT, hk, hi⟩
  have hA'n : ∀ e ∈ A', e.kind ≠ EffectNotice ∧ e.kind ≠ EffectEndStep := by
    intro e he
    rcases hA'm e he with he' | ⟨hk, -, -⟩
    · exact hAnn e he'
    · rw [hk]; rcases hxk with h | h <;> rw [h] <;> exact ⟨by decide, by decide⟩
  have hloc : ∀ e ∈ out.effects, isAnyStart e = true → e ∈ A' := by
    intro e he hs
    rw [heff] at he
    simp only [List.mem_append] at he
    rcases he with ((he | he) | he) | he
    · exfalso
      have hk := hPe e he
      simp [isAnyStart, hk, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren] at hs
    · exact he
    · exfalso
      rcases hTq e he with hk | hk | hk <;>
        simp [isAnyStart, hk, EffectPost, EffectNotice, EffectTell, EffectOweTask, EffectAwaitAgent,
          EffectAwaitChildren] at hs
    · exfalso
      have hk := hOk e he
      simp [isAnyStart, hk, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren] at hs
  have hlocN : ∀ e ∈ out.effects, isRerunNotice e = true → e ∈ Tl := by
    intro e he hr
    rw [heff] at he
    simp only [List.mem_append] at he
    rcases he with ((he | he) | he) | he
    · exfalso
      have hk := hPe e he
      simp [isRerunNotice, isNoticeOf, hk, EffectMoot, EffectNotice] at hr
    · exfalso
      simp [isRerunNotice, isNoticeOf, (hA'n e he).1] at hr
    · exact he
    · exfalso
      have hk := hOk e he
      simp [isRerunNotice, isNoticeOf, hk, EffectEndStep, EffectNotice] at hr
  have hcount : ∀ p : Effect → Bool, (∀ e, e.kind = EffectMoot → p e = false) →
      (∀ e, e.kind = EffectEndStep → p e = false) → out.effects.countP p = A'.countP p + Tl.countP p := by
    intro p h1 h2
    have z1 : P.effects.countP p = 0 := List.countP_eq_zero.mpr (fun e he => by simp [h1 e (hPe e he)])
    have z2 : ends.countP p = 0 := List.countP_eq_zero.mpr (fun e he => by simp [h2 e (hOk e he)])
    rw [heff, List.countP_append, List.countP_append, List.countP_append, z1, z2]
    omega
  have hcntN : ∀ k, (k = NoticeRerunFresh ∨ k = NoticeRerunController) →
      out.effects.countP (isNoticeOf k) = R.2.countP (isNoticeOf k) := by
    intro k hk
    have hk' : ∀ e, isNoticeOf k e = true → isRerunNotice e = true := by
      rcases hk with rfl | rfl <;> intro e h <;> simp [isRerunNotice, h]
    rw [hcount (isNoticeOf k) (fun e h => by simp [isNoticeOf, h, EffectMoot, EffectNotice])
        (fun e h => by simp [isNoticeOf, h, EffectEndStep, EffectNotice]),
      List.countP_eq_zero.mpr (fun e he => by simp [isNoticeOf, (hA'n e he).1]),
      hTc (isNoticeOf k) (fun _ _ => rfl), List.countP_append,
      List.countP_eq_zero.mpr (fun e he h => by have := hk' e h; rw [hcap e he] at this; cases this)]
    simp
  have hwhole : ∀ e ∈ out.effects, isRerunNotice e = true → ∃ f ∈ R.2, ∃ i, e = { f with id := i } := by
    intro e he hr
    obtain ⟨f, hf, i, rfl⟩ := hTk e (hlocN e he hr)
    refine ⟨f, ?_, i, rfl⟩
    rcases List.mem_append.mp hf with hf | hf
    · exfalso
      have := hcap f hf
      change isRerunNotice f = true at hr
      rw [this] at hr
      cases hr
    · exact hf
  unfold RerunArm
  simp only []
  refine ⟨?_, fun ha => ?_, fun ha => ?_, fun j hj => ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · rw [hos, hEat, hcat]
  · rw [hos, hErr, hrr ha]
  · rw [hos, hErr, hcr]
    simp [ha]
  · rw [hos, hoth j hj, h3t, putTask_getD_ne hj]
  · rw [hcount (freshStart T.id)
        (fun e h => by simp [freshStart, isStart, h, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren])
        (fun e h => by simp [freshStart, isStart, h, EffectEndStep, EffectOweTask, EffectAwaitAgent,
          EffectAwaitChildren]),
      hA'f, List.countP_eq_zero.mpr (fun e he => by
        rcases hTq e he with hk | hk | hk <;>
          simp [freshStart, isStart, hk, EffectPost, EffectNotice, EffectTell, EffectOweTask, EffectAwaitAgent,
            EffectAwaitChildren])]
    simp only [Nat.add_zero]
    exact ite_iff hfresh 1 0
  · rw [hcount (staleStart T.id)
        (fun e h => by simp [staleStart, isStart, h, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren])
        (fun e h => by simp [staleStart, isStart, h, EffectEndStep, EffectOweTask, EffectAwaitAgent,
          EffectAwaitChildren]),
      hA's, List.countP_eq_zero.mpr (fun e he => by
        rcases hTq e he with hk | hk | hk <;>
          simp [staleStart, isStart, hk, EffectPost, EffectNotice, EffectTell, EffectOweTask, EffectAwaitAgent,
            EffectAwaitChildren])]
    simp only [Nat.add_zero]
    exact ite_iff hfresh 0 1
  · intro e he hs _
    exact (hA'task e (hloc e he hs) hs).1
  · intro e he hs hk hno
    have hs' := hsa _ _ hs
    obtain ⟨-, hkx, hidx⟩ := hA'task e (hloc e he hs') hs'
    have hxa : x.kind = EffectAwaitAgent := by rw [← hkx]; exact hk
    rw [hidx] at hno ⊢
    have hno' : ∀ w ∈ st3.s.agentWaiters, w.episode ≠ x.id := by
      show ∀ w ∈ P.s.agentWaiters, w.episode ≠ x.id
      rw [hPw]
      exact hno
    obtain ⟨hex, hall⟩ := hMw hxa hno'
    have hosw : out.s.agentWaiters = M.s.agentWaiters := by rw [hout, hOw, hLw]
    rw [hosw]
    refine ⟨hex, fun w hw hwe => ?_⟩
    obtain ⟨h1, h2⟩ := hall w hw hwe
    exact ⟨h1, by rw [h2]; exact hfresh⟩
  · intro e he hs hk
    exfalso
    have hs' := hsa _ _ hs
    obtain ⟨-, hkx, -⟩ := hA'task e (hloc e he hs') hs'
    rw [hkx] at hk
    rcases hxk with h | h <;> rw [h] at hk <;> exact absurd hk (by decide)
  · rw [hcntN _ (Or.inl rfl), hRf]
    refine ite_iff ⟨fun ⟨h0, h1, h2, h3⟩ => ?_, fun ⟨⟨h0, h1, h2⟩, h3⟩ => ?_⟩ 1 0
    · have h1' := hagain.mp h1
      exact ⟨⟨h0, h1', by rw [← hrr h1']; exact h2⟩, by rw [← hstep h1']; exact h3⟩
    · exact ⟨h0, hagain.mpr h1, by rw [hrr h1]; exact h2, by rw [hstep h1]; exact h3⟩
  · intro e he hn
    obtain ⟨f, hfR, i, rfl⟩ := hwhole e he (by simp [isRerunNotice, hn])
    obtain ⟨-, hA, hff, -⟩ := hRe f hfR
    have h1 := hagain.mp hA
    rw [hff hn, hstep h1, hEo, hEi, hcid, hcat, h1, hrr h1]
    all_goals rfl
  · rw [hcntN _ (Or.inr rfl), hRc]
    refine ite_iff ⟨fun ⟨h0, h1, h2⟩ => ?_, fun ⟨h0, h1, h2⟩ => ?_⟩ 1 0
    · have h1' := hagain.mp h1
      refine ⟨h0, h1', ?_⟩
      rw [← hrr h1', ← hstep h1']
      exact h2
    · refine ⟨h0, hagain.mpr h1, ?_⟩
      rw [hrr h1, hstep h1]
      exact h2
  · intro e he hn
    obtain ⟨f, hfR, i, rfl⟩ := hwhole e he (by simp [isRerunNotice, hn])
    obtain ⟨-, hA, -, hfc⟩ := hRe f hfR
    have h1 := hagain.mp hA
    rw [hfc hn, hstep h1, hEi, hEH, hcid, hcat, h1, hrr h1]
    all_goals rfl
  · intro e he hr
    have heT := hlocN e he hr
    obtain ⟨f, hfR, i, hfe⟩ := hwhole e he hr
    obtain ⟨r, hr1⟩ : ∃ r, R.2 = [r] := by
      rcases hR0 with h | h
      · rw [h] at hfR; cases hfR
      · exact h
    obtain ⟨m0, j, hm0⟩ := last_of_loop hMe (by rw [← hr1]; exact hLe)
    have hrR : isRerunNotice r = true := (hRe r (by rw [hr1]; exact List.mem_singleton_self r)).1
    have hcR : (A' ++ Tl).countP isRerunNotice = 1 := by
      rw [List.countP_append, List.countP_eq_zero.mpr (fun e he => by simp [isRerunNotice, isNoticeOf, (hA'n e he).1]),
        hTc isRerunNotice (fun _ _ => rfl), List.countP_append,
        List.countP_eq_zero.mpr (fun e he h => by rw [hcap e he] at h; cases h), hr1]
      simp [hrR]
    rw [hm0, List.countP_append] at hcR
    have hr' : isRerunNotice { r with id := j } = true := hrR
    simp only [List.countP_singleton, hr', ↓reduceIte] at hcR
    have h0 : m0.countP isRerunNotice = 0 := by omega
    have he' : e ∈ A' ++ Tl := List.mem_append_right _ heT
    rw [hm0] at he'
    rcases List.mem_append.mp he' with he' | he'
    · exact absurd (List.countP_pos_iff.mpr ⟨e, he', hr⟩) (by omega)
    · refine ⟨P.effects ++ m0, ends, ?_, hOk⟩
      rw [heff, List.mem_singleton.mp he',
        show P.effects ++ A' ++ Tl ++ ends = P.effects ++ (A' ++ Tl) ++ ends by simp only [List.append_assoc], hm0]
      simp only [List.append_assoc, List.singleton_append]

theorem taskIndex_found' {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq] at h ⊢
  cases hi : firstIndex id (l.map (·.id)) with
  | none => simp [hi] at h
  | some k =>
    have hg := firstIndex_some_get hi
    simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
    obtain ⟨u, hu, hid⟩ := hg
    simp only [Option.map_some, Option.getD_some]
    exact ⟨(List.getElem?_eq_some_iff.mp hu).1, by simp [List.getD_eq_getElem?_getD, hu, hid]⟩

/-- The arm with its counted task and the round's tells abstracted: what `arm_spec` reads off them. -/
theorem headFailed_split (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head ≠ hf.head) (himp : implements (named s hf) = true) :
    ∃ ct1 tells, ct1.id = (named s hf).id ∧ ct1.«at» = (returnPlace (named s hf) 0).1 ∧
      ct1.line = (named s hf).line ∧
      ct1.reruns = (if ((returnPlace (named s hf) 0).1 == (named s hf).«at») = true then (named s hf).reruns + 1
        else 0) ∧
      Quiet tells ∧ (∀ e ∈ tells, isRerunNotice e = false) ∧
      headFailed s at_ hf =
        let P := prefixOf s at_ (named s hf)
        let out := endOpenRuns (rerunTail (enter { P with s.tasks := putTask P.s.tasks (taskIndex s.tasks hf.task).1 ct1 }
            ct1 true default (headFailedWords s.issue (named s hf).id hf) default) P.effects.length (named s hf).id ct1
            ((returnPlace (named s hf) 0).1 == (named s hf).«at») tells)
          (named s hf).id (named s hf).«at» (returnPlace (named s hf) 0).1
        (out.s, out.effects) := by
  let T2 : Task := { named s hf with
    «at» := (returnPlace (named s hf) 0).1, state := TaskRunning, wait := "", pass := (named s hf).pass + 1,
    passedHead := "",
    reruns := if ((returnPlace (named s hf) 0).1 == (named s hf).«at») = true then (named s hf).reruns + 1 else 0,
    lastReturn := { head := hf.head, failing := hf.failing } }
  let ct := countRound (prefixOf s at_ (named s hf)).s T2 (ownPull (named s hf)) (named s hf).«at»
  have hck := countRound_key (prefixOf s at_ (named s hf)).s T2 (ownPull (named s hf)) (named s hf).«at»
  refine ⟨ct.1, ct.2, hck.1, hck.2.1, hck.2.2.2.2, by rw [countRound_reruns],
    countRound_tells _ _ _ _, fun e he => cap_not_rerun (countRound_isCap _ _ _ _ e he), ?_⟩
  rw [headFailed_arm s at_ hf h hr himp, armCode_eq]

/-- Row 4 on a failed head, of the copy. -/
theorem rerun_head_failed : RerunHeadFailed step := by
  intro s at_ hf h
  simp only []
  rw [step_headFailed]
  have hcur := h
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  obtain ⟨hlt, hTid⟩ := taskIndex_found' ((taskIndex_found_iff _ _).mpr hm)
  refine ⟨fun hr => ?_, fun hr himp hwt => ?_⟩
  · rw [headFailed_repeat s at_ hf hcur hr]
    obtain ⟨hrr, htell⟩ := repeat_spec s at_ (taskIndex s.tasks hf.task).1 (named s hf) hf rfl
    refine ⟨hrr, List.countP_eq_zero.mpr fun e he => ?_, List.countP_eq_zero.mpr fun e he => ?_⟩
    · simp [isAnyStart, htell e he, EffectTell, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    · simp [isRerunNotice, isNoticeOf, htell e he, EffectTell, EffectNotice]
  · obtain ⟨hPt, hPw, hPk, hPe⟩ := prefix_shape s at_ (named s hf)
    obtain ⟨ct1, tells, hcid, hcat, hcline, hcr, hq, hcap, heq⟩ := headFailed_split s at_ hf hcur hr himp
    rw [heq]
    exact arm_spec s (prefixOf s at_ (named s hf)) (taskIndex s.tasks hf.task).1 (named s hf) ct1 tells
      (returnPlace (named s hf) 0).1 (headFailedWords s.issue (named s hf).id hf) hPt hPw hPk hPe (by rw [hTid]) hlt
      rfl hcid hcat hcline hcr hq hcap hwt

/-- info: 'Workflow.Rows.RerunHeadFailed.rerun_head_failed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_head_failed

end Workflow.Rows.RerunHeadFailed
