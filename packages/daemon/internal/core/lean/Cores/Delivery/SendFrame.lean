import Lean
import Cores.Delivery.Frame

/-!
# `Delivery.SendFrame`: what a step writes of the queue, the send times and the told facts

The second, third and fourth clauses of `send_not_held_by_other_claim` over the copy. A step runs
the expiry, the event's row, the dispatch, the work told and the alarm, from a state with no
effects. Three things hold of each of these functions:

- The expiry and the row write a task's phase back to the queue, or to running or accepted where a
  task of its number was past the queue already: no number leaves the queue (`NoLeave`). The
  dispatch, the work told and the alarm only append effects, add only queued tasks, and change a
  task only in `send`, which writes it past the queue with the render, prepare or prompt it emits
  (`LeaveBySend`).
- A task's send time is 0 when the task is added, the ladder of its provider errors after a
  provider error, the probe interval after a refused start, 0 after a good compaction, and kept by
  every other write (`WaitsKept`).
- Only the `facts` row writes an agent's facts, and only of its event's agent; a session added for
  an agent that had none holds the facts of no session (`FactsKept`).

`RowKeeps` holds the three of the expiry and the row, `DispKeeps` of the phases after them. Each
function of the copy has its lemma, proved from the lemmas of the functions it calls. The proofs
hold for every state and every `Limits`.
-/

namespace Delivery

/-! ## Lists -/

theorem mem_modifyFirst_hit {α : Type} (p : α → Bool) (f : α → α) {z : α} :
    ∀ xs : List α, z ∈ modifyFirst p f xs → z ∈ xs ∨ ∃ y ∈ xs, p y = true ∧ z = f y
  | [], h => by simp [modifyFirst] at h
  | y :: ys, h => by
    unfold modifyFirst at h
    split at h
    · rename_i hy
      simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inr ⟨y, List.mem_cons_self .., hy, rfl⟩
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases mem_modifyFirst_hit p f ys h with h | ⟨w, hw, hp, rfl⟩
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr ⟨w, List.mem_cons_of_mem _ hw, hp, rfl⟩

/-- Each element stays, or the element `f` makes of it is there instead. -/
theorem mem_modifyFirst_kept {α : Type} (p : α → Bool) (f : α → α) :
    ∀ (xs : List α) (y : α), y ∈ xs → y ∈ modifyFirst p f xs ∨ f y ∈ modifyFirst p f xs
  | [], _, h => by simp at h
  | z :: zs, y, h => by
    unfold modifyFirst
    simp only [List.mem_cons] at h
    split
    · rcases h with rfl | h
      · exact Or.inr (List.mem_cons_self ..)
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · rcases h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases mem_modifyFirst_kept p f zs y h with h | h
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr (List.mem_cons_of_mem _ h)

theorem mem_modifyIdx_at {α : Type} (f : α → α) {z : α} :
    ∀ (i : Nat) (xs : List α), z ∈ modifyIdx i f xs → z ∈ xs ∨ ∃ y, xs[i]? = some y ∧ z = f y
  | _, [], h => by simp [modifyIdx] at h
  | 0, y :: ys, h => by
    simp only [modifyIdx, List.mem_cons] at h
    rcases h with rfl | h
    · exact Or.inr ⟨y, rfl, rfl⟩
    · exact Or.inl (List.mem_cons_of_mem _ h)
  | n + 1, y :: ys, h => by
    simp only [modifyIdx, List.mem_cons] at h
    rcases h with rfl | h
    · exact Or.inl (List.mem_cons_self ..)
    · rcases mem_modifyIdx_at f n ys h with h | ⟨w, hw, rfl⟩
      · exact Or.inl (List.mem_cons_of_mem _ h)
      · exact Or.inr ⟨w, by simpa using hw, rfl⟩

theorem firstIdx_get {α : Type} {p : α → Bool} {xs : List α} {i : Nat} {y : α}
    (h : firstIdx p xs 0 = some (i, y)) : xs[i]? = some y := by
  simpa using (firstIdx_some p xs 0 i y h).2.1

theorem find?_insertBy_other {α : Type} (lt : α → α → Bool) (x : α) (q : α → Bool) (hx : q x = false) :
    ∀ xs : List α, (insertBy lt x xs).find? q = xs.find? q
  | [] => by simp [insertBy, hx]
  | y :: ys => by
    unfold insertBy
    split
    · simp only [List.find?_cons]
      rw [find?_insertBy_other lt x q hx ys]
    · simp [List.find?_cons, hx]

theorem find?_insertBy_self {α : Type} (lt : α → α → Bool) (x : α) (q : α → Bool) (hx : q x = true) :
    ∀ xs : List α, xs.find? q = none → (insertBy lt x xs).find? q = some x
  | [], _ => by simp [insertBy, hx]
  | y :: ys, h => by
    have hy : q y = false := by
      cases hq : q y
      · rfl
      · simp [hq] at h
    have hys : ys.find? q = none := by simpa [List.find?_cons, hy] using h
    unfold insertBy
    split
    · simp only [List.find?_cons, hy]
      exact find?_insertBy_self lt x q hx ys hys
    · simp [hx]

theorem find?_modifyFirst_other (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent) {a b : String}
    (hab : a ≠ b) : ∀ xs : List Session, (modifyFirst (·.agent == a) f xs).find? (·.agent == b) = xs.find? (·.agent == b)
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · rename_i hy
      have hya : y.agent = a := by simpa using hy
      have hyb : (y.agent == b) = false := by simp [hya, hab]
      have hfb : ((f y).agent == b) = false := by rw [ha]; exact hyb
      simp [hyb, hfb]
    · simp only [List.find?_cons]
      split
      · rfl
      · exact find?_modifyFirst_other f ha hab ys

theorem State.sessOf_facts (s : State) (b : String) :
    (s.sessOf b).facts = ((s.sessions.find? (·.agent == b)).map (·.facts)).getD (default : Session).facts := by
  unfold State.sessOf
  cases s.sessions.find? (·.agent == b) <;> rfl

/-! ## The relations -/

/-- A task of number `q` is past the queue in `st`. -/
def PastQueue (st : St) (q : Int64) : Prop := ∃ v ∈ st.s.tasks, v.seq = q ∧ v.phase ≠ TaskQueued

/-- No number leaves the queue from `st` to `st'`: every task past the queue in `st'` has a task of
its number past the queue in `st`. -/
def NoLeave (st st' : St) : Prop := ∀ w ∈ st'.s.tasks, w.phase ≠ TaskQueued → PastQueue st w.seq

/-- `st'` appends effects to those of `st`, and each task of `st'` is a task of `st`, is queued, or
has its send begun by an effect of `st'`. -/
def LeaveBySend (st st' : St) : Prop :=
  (∃ new, st'.effects = st.effects ++ new) ∧
    ∀ w ∈ st'.s.tasks, w ∈ st.s.tasks ∨ w.phase = TaskQueued ∨ SendBegun st'.effects w

/-- `st'` keeps the time and the limits of `st`, and each task of `st'` waits to be sent by a rule,
from `st`'s time: not at all, as a task of its number waited in `st` (with as many provider
errors), by the ladder of its provider errors, or by the probe interval. -/
def WaitsKept (st st' : St) : Prop :=
  st'.s.now = st.s.now ∧ st'.l = st.l ∧
    ∀ w ∈ st'.s.tasks, w.sendAt = 0 ∨
      (∃ v ∈ st.s.tasks, v.seq = w.seq ∧ v.sendAt = w.sendAt ∧ v.providerErrors = w.providerErrors) ∨
      w.sendAt = st.s.now + ladder st.l w.providerErrors ∨ w.sendAt = st.s.now + st.l.probeInterval

/-- Every agent's told facts are the same in `st'` as in `st`, but those of the agent the `facts`
event `e` names. -/
def FactsKept (e : Event) (st st' : St) : Prop :=
  ∀ b, (e.kind = EventFacts → e.facts.agent ≠ b) → (st'.s.sessOf b).facts = (st.s.sessOf b).facts

/-- What the expiry and the row keep, at the event `e`. -/
def RowKeeps (e : Event) (st st' : St) : Prop := NoLeave st st' ∧ WaitsKept st st' ∧ FactsKept e st st'

/-- What the dispatch, the work told and the alarm keep, at the event `e`. -/
def DispKeeps (e : Event) (st st' : St) : Prop := LeaveBySend st st' ∧ WaitsKept st st' ∧ FactsKept e st st'

theorem SendBegun.mono {fx fx' : List Effect} {u : Task} (h : SendBegun fx u) (hx : ∀ x ∈ fx, x ∈ fx') :
    SendBegun fx' u := by
  obtain ⟨x, hx', h⟩ := h
  exact ⟨x, hx x hx', h⟩

theorem PastQueue.of_tasks {st st' : St} {q : Int64} (h : PastQueue st q) (ht : st'.s.tasks = st.s.tasks) :
    PastQueue st' q := by
  obtain ⟨v, hv, h⟩ := h
  exact ⟨v, ht ▸ hv, h⟩

theorem PastQueue.of_find {st : St} {p : Task → Bool} {u : Task} (h : st.s.tasks.find? p = some u)
    (hq : p u = true → u.phase ≠ TaskQueued) : PastQueue st u.seq :=
  ⟨u, List.mem_of_find?_eq_some h, rfl, hq (List.find?_some h)⟩

/-- A write by number that keeps each task's number and phase keeps a task of `q` past the queue. -/
theorem PastQueue.onTask {st : St} {q : Int64} (h : PastQueue st q) (seq : Int64) (f : Task → Task)
    (hs : ∀ v, (f v).seq = v.seq) (hp : ∀ v, (f v).phase = v.phase) : PastQueue (st.onTask seq f) q := by
  obtain ⟨v, hv, hvs, hvq⟩ := h
  rcases mem_modifyFirst_kept (·.seq == seq) f st.s.tasks v hv with h | h
  · exact ⟨v, h, hvs, hvq⟩
  · exact ⟨f v, h, by rw [hs, hvs], by rw [hp]; exact hvq⟩

theorem St.observe_tasks (st : St) (a : String) (obs : Obs) : (st.observe a obs).1.s.tasks = st.s.tasks := by
  unfold St.observe; split <;> rfl

theorem PastQueue.observe {st : St} {q : Int64} (h : PastQueue st q) (a : String) (obs : Obs) :
    PastQueue (st.observe a obs).1 q :=
  h.of_tasks (St.observe_tasks st a obs)

theorem NoLeave.refl (st : St) : NoLeave st st := fun w hw hq => ⟨w, hw, rfl, hq⟩

theorem NoLeave.trans {a b c : St} (h1 : NoLeave a b) (h2 : NoLeave b c) : NoLeave a c := by
  intro w hw hq
  obtain ⟨v, hv, hvs, hvq⟩ := h2 w hw hq
  obtain ⟨v', hv', hs', hq'⟩ := h1 v hv hvq
  exact ⟨v', hv', hs'.trans hvs, hq'⟩

theorem NoLeave.of_tasks {st st' : St} (h : st'.s.tasks = st.s.tasks) : NoLeave st st' :=
  fun w hw hq => ⟨w, h ▸ hw, rfl, hq⟩

theorem LeaveBySend.refl (st : St) : LeaveBySend st st :=
  ⟨⟨[], by simp⟩, fun _ hw => Or.inl hw⟩

theorem LeaveBySend.trans {a b c : St} (h1 : LeaveBySend a b) (h2 : LeaveBySend b c) : LeaveBySend a c := by
  obtain ⟨⟨n1, e1⟩, t1⟩ := h1
  obtain ⟨⟨n2, e2⟩, t2⟩ := h2
  refine ⟨⟨n1 ++ n2, by rw [e2, e1, List.append_assoc]⟩, fun w hw => ?_⟩
  rcases t2 w hw with h | h | h
  · rcases t1 w h with h' | h' | h'
    · exact Or.inl h'
    · exact Or.inr (Or.inl h')
    · exact Or.inr (Or.inr (h'.mono fun x hx => by rw [e2]; exact List.mem_append_left _ hx))
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)

theorem WaitsKept.refl (st : St) : WaitsKept st st :=
  ⟨rfl, rfl, fun w hw => Or.inr (Or.inl ⟨w, hw, rfl, rfl, rfl⟩)⟩

theorem WaitsKept.trans {a b c : St} (h1 : WaitsKept a b) (h2 : WaitsKept b c) : WaitsKept a c := by
  obtain ⟨n1, l1, t1⟩ := h1
  obtain ⟨n2, l2, t2⟩ := h2
  refine ⟨n2.trans n1, l2.trans l1, fun w hw => ?_⟩
  rcases t2 w hw with h | ⟨v, hv, hs, ha, he⟩ | h | h
  · exact Or.inl h
  · rcases t1 v hv with h' | ⟨v', hv', hs', ha', he'⟩ | h' | h'
    · exact Or.inl (ha ▸ h')
    · exact Or.inr (Or.inl ⟨v', hv', hs'.trans hs, ha'.trans ha, he'.trans he⟩)
    · exact Or.inr (Or.inr (Or.inl (by rw [← ha, h', he])))
    · exact Or.inr (Or.inr (Or.inr (by rw [← ha, h'])))
  · exact Or.inr (Or.inr (Or.inl (by rw [h, n1, l1])))
  · exact Or.inr (Or.inr (Or.inr (by rw [h, n1, l1])))

theorem WaitsKept.of_tasks {st st' : St} (ht : st'.s.tasks = st.s.tasks) (hn : st'.s.now = st.s.now)
    (hl : st'.l = st.l) : WaitsKept st st' :=
  ⟨hn, hl, fun w hw => Or.inr (Or.inl ⟨w, ht ▸ hw, rfl, rfl, rfl⟩)⟩

theorem FactsKept.refl {e : Event} (st : St) : FactsKept e st st := fun _ _ => rfl

theorem FactsKept.trans {e : Event} {a b c : St} (h1 : FactsKept e a b) (h2 : FactsKept e b c) :
    FactsKept e a c :=
  fun x hx => (h2 x hx).trans (h1 x hx)

theorem FactsKept.of_sessions {e : Event} {st st' : St} (hs : st'.s.sessions = st.s.sessions) :
    FactsKept e st st' := by
  intro b _
  unfold State.sessOf
  rw [hs]

theorem RowKeeps.refl {e : Event} (st : St) : RowKeeps e st st :=
  ⟨NoLeave.refl st, WaitsKept.refl st, FactsKept.refl st⟩

theorem RowKeeps.trans {e : Event} {a b c : St} (h1 : RowKeeps e a b) (h2 : RowKeeps e b c) : RowKeeps e a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.trans h2.2.2⟩

theorem DispKeeps.refl {e : Event} (st : St) : DispKeeps e st st :=
  ⟨LeaveBySend.refl st, WaitsKept.refl st, FactsKept.refl st⟩

theorem DispKeeps.trans {e : Event} {a b c : St} (h1 : DispKeeps e a b) (h2 : DispKeeps e b c) :
    DispKeeps e a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.trans h2.2.2⟩

/-- A write that keeps every task, the time, the limits and every session. -/
theorem RowKeeps.of_frame {e : Event} {st st' : St} (ht : st'.s.tasks = st.s.tasks) (hn : st'.s.now = st.s.now)
    (hl : st'.l = st.l) (hs : st'.s.sessions = st.s.sessions) : RowKeeps e st st' :=
  ⟨NoLeave.of_tasks ht, WaitsKept.of_tasks ht hn hl, FactsKept.of_sessions hs⟩

/-- A write that appends effects and keeps every task, the time, the limits and every session. -/
theorem DispKeeps.of_frame {e : Event} {st st' : St} (he : ∃ new, st'.effects = st.effects ++ new)
    (ht : st'.s.tasks = st.s.tasks) (hn : st'.s.now = st.s.now) (hl : st'.l = st.l)
    (hs : st'.s.sessions = st.s.sessions) : DispKeeps e st st' :=
  ⟨⟨he, fun _ hw => Or.inl (ht ▸ hw)⟩, WaitsKept.of_tasks ht hn hl, FactsKept.of_sessions hs⟩

theorem RowKeeps.ite {e : Event} {st a b : St} {c : Prop} [Decidable c] (ha : c → RowKeeps e st a)
    (hb : ¬ c → RowKeeps e st b) : RowKeeps e st (if c then a else b) := by
  split
  · rename_i h; exact ha h
  · rename_i h; exact hb h

theorem RowKeeps.foldl {e : Event} {α : Type} (g : St → α → St) (hg : ∀ st a, RowKeeps e st (g st a)) :
    ∀ (L : List α) (st : St), RowKeeps e st (L.foldl g st)
  | [], _ => RowKeeps.refl _
  | a :: as, st => (hg st a).trans (RowKeeps.foldl g hg as _)

theorem RowKeeps.foldl_pair {e : Event} {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, RowKeeps e acc.1 (g acc a).1) : ∀ (L : List α) (acc : St × Bool), RowKeeps e acc.1 (L.foldl g acc).1
  | [], _ => RowKeeps.refl _
  | a :: as, acc => (hg acc a).trans (RowKeeps.foldl_pair g hg as _)

theorem DispKeeps.foldl {e : Event} {α : Type} (g : St → α → St) (hg : ∀ st a, DispKeeps e st (g st a)) :
    ∀ (L : List α) (st : St), DispKeeps e st (L.foldl g st)
  | [], _ => DispKeeps.refl _
  | a :: as, st => (hg st a).trans (DispKeeps.foldl g hg as _)

theorem DispKeeps.foldl_pair {e : Event} {α : Type} (g : St × Bool → α → St × Bool)
    (hg : ∀ acc a, DispKeeps e acc.1 (g acc a).1) : ∀ (L : List α) (acc : St × Bool), DispKeeps e acc.1 (L.foldl g acc).1
  | [], _ => DispKeeps.refl _
  | a :: as, acc => (hg acc a).trans (DispKeeps.foldl_pair g hg as _)

/-! ## Peeling a chain of calls -/

open Lean Elab Tactic Meta in
/-- Fails unless the main goal is `RowKeeps` or `DispKeeps`. -/
elab "send_rel_goal" : tactic => do
  let ty := (← instantiateMVars (← getMainTarget)).consumeMData
  unless ty.isAppOf ``RowKeeps || ty.isAppOf ``DispKeeps do throwError "send_rel_goal: not a relation goal"

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `RowKeeps` or `DispKeeps` goal: the goal
`R e st (f X …)` becomes `R e st X`, and `R e X (f X …)` is closed by the lemma `R.f`, a fold by
`R.foldl` or `R.foldl_pair`. A side condition of the lemma is closed by `rfl` on each element; a
write by number or of every task, by the phase it writes (the queue's, or the one it had) and the
send time it writes (the one it had, 0, the ladder's or the probe's); a session write, by the facts
it keeps. A write that sets a phase past the queue leaves its side condition, that a task of its
number was past the queue, as a goal. -/
elab "send_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  let some rel := ty.getAppFn.constName? | throwError "send_peel: no relation"
  unless rel == ``RowKeeps || rel == ``DispKeeps do throwError "send_peel: not a relation of the send"
  let args := ty.getAppArgs
  let st := args[args.size - 2]!
  let t := args[args.size - 1]!.consumeMData.headBeta
  let refl := mkIdent (rel ++ `refl)
  let trans := mkIdent (rel ++ `trans)
  if t == st then
    evalTactic (← `(tactic| exact $refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    let lem := mkIdent (rel ++ (if t.isAppOfArity ``Prod.fst 3 then `foldl_pair else `foldl))
    evalTactic (← `(tactic| refine $trans ?_ ($lem _ ?_ _ _)))
    return
  let some h := call.getAppFn.constName? | throwError "send_peel: no call"
  let lemName := rel ++ Name.mkSimple h.getString!
  unless (← getEnv).contains lemName do throwError "send_peel: no lemma {lemName}"
  let some x := call.getAppArgs[0]? | throwError "send_peel: no argument"
  let xs ← Term.exprToSyntax x
  evalTactic (← `(tactic| refine $trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $(mkIdent lemName):ident <;> try (first
    | rfl
    | (intro _; rfl)
    | (intro _; (try dsimp only); split <;> rfl)
    | exact Or.inl (fun _ => Or.inl rfl)
    | exact Or.inl (fun _ => Or.inr rfl)
    | (intro _; exact Or.inl ⟨rfl, rfl⟩)
    | (intro _; exact Or.inr (Or.inl rfl))
    | (intro _; exact Or.inr (Or.inr (Or.inl rfl)))
    | (intro _; exact Or.inr (Or.inr (Or.inr rfl)))
    | (intro _; (try dsimp only); split <;> first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr rfl)
    | exact Or.inl (fun _ => rfl))))

/-- A body: on each goal of a relation, peel where it is a call; else inline the `let`s, or split the
outermost `if` or `match`. -/
macro "send_body" : tactic => `(tactic| repeat' (send_rel_goal; first | send_peel | dsimp only | split))

/-- A fold's step: its body for every accumulator and element. -/
macro "send_fold" : tactic => `(tactic| (intro _ _; send_body))

/-! ## The writes of tasks and sessions -/

section
variable {e : Event} (st : St)

theorem NoLeave.removeTask (seq : Int64) : NoLeave st (st.removeTask seq) :=
  fun w hw hq => ⟨w, mem_removeFirst_subset _ st.s.tasks w hw, rfl, hq⟩

theorem WaitsKept.removeTask (seq : Int64) : WaitsKept st (st.removeTask seq) :=
  ⟨rfl, rfl, fun w hw => Or.inr (Or.inl ⟨w, mem_removeFirst_subset _ st.s.tasks w hw, rfl, rfl, rfl⟩)⟩

theorem NoLeave.addTask (u : Task) (hu : u.phase = TaskQueued) : NoLeave st (st.addTask u) := by
  intro w hw hq
  rcases mem_insertBy_cases _ _ _ hw with rfl | h
  · exact absurd hu hq
  · exact ⟨w, h, rfl, hq⟩

theorem WaitsKept.addTask (u : Task) (hz : u.sendAt = 0) : WaitsKept st (st.addTask u) := by
  refine ⟨rfl, rfl, fun w hw => ?_⟩
  rcases mem_insertBy_cases _ _ _ hw with rfl | h
  · exact Or.inl hz
  · exact Or.inr (Or.inl ⟨w, h, rfl, rfl, rfl⟩)

theorem LeaveBySend.addTask (u : Task) (hu : u.phase = TaskQueued) : LeaveBySend st (st.addTask u) := by
  refine ⟨⟨[], (List.append_nil _).symm⟩, fun w hw => ?_⟩
  rcases mem_insertBy_cases _ _ _ hw with rfl | h
  · exact Or.inr (Or.inl hu)
  · exact Or.inl h

/-- A write by number that keeps each task's number, and writes the queue's phase or the one the task
had, or writes the number of a task past the queue. -/
theorem NoLeave.onTask (seq : Int64) (f : Task → Task) (hs : ∀ v, (f v).seq = v.seq)
    (hp : (∀ v, (f v).phase = TaskQueued ∨ (f v).phase = v.phase) ∨ PastQueue st seq) :
    NoLeave st (st.onTask seq f) := by
  intro w hw hq
  change w ∈ modifyFirst (·.seq == seq) f st.s.tasks at hw
  rcases mem_modifyFirst_hit _ f st.s.tasks hw with h | ⟨y, hy, hys, rfl⟩
  · exact ⟨_, h, rfl, hq⟩
  · have hys : y.seq = seq := by simpa using hys
    rcases hp with hp | ⟨v, hv, hvs, hvq⟩
    · rcases hp y with h | h
      · exact absurd h hq
      · exact ⟨y, hy, (hs y).symm, by rw [← h]; exact hq⟩
    · exact ⟨v, hv, by rw [hvs, hs, hys], hvq⟩

/-- What a write by number may write of a send time: the one the task had, with its provider
errors; none; the ladder of its provider errors; or the probe interval. -/
abbrev WaitWrite (st : St) (f : Task → Task) : Prop :=
  ∀ v, ((f v).sendAt = v.sendAt ∧ (f v).providerErrors = v.providerErrors) ∨ (f v).sendAt = 0 ∨
    (f v).sendAt = st.s.now + ladder st.l (f v).providerErrors ∨ (f v).sendAt = st.s.now + st.l.probeInterval

theorem WaitsKept.onTask (seq : Int64) (f : Task → Task) (hs : ∀ v, (f v).seq = v.seq) (hw : WaitWrite st f) :
    WaitsKept st (st.onTask seq f) := by
  refine ⟨rfl, rfl, fun w hm => ?_⟩
  change w ∈ modifyFirst (·.seq == seq) f st.s.tasks at hm
  rcases mem_modifyFirst_hit _ f st.s.tasks hm with h | ⟨y, hy, -, rfl⟩
  · exact Or.inr (Or.inl ⟨w, h, rfl, rfl, rfl⟩)
  · rcases hw y with ⟨h1, h2⟩ | h | h | h
    · exact Or.inr (Or.inl ⟨y, hy, (hs y).symm, h1.symm, h2.symm⟩)
    · exact Or.inl h
    · exact Or.inr (Or.inr (Or.inl h))
    · exact Or.inr (Or.inr (Or.inr h))

/-- A write of every task that keeps each task's number and phase, and keeps each send time with
its provider errors or writes none. -/
theorem NoLeave.setTasks (g : Task → Task) (hs : ∀ v, (g v).seq = v.seq) (hp : ∀ v, (g v).phase = v.phase) :
    NoLeave st (st.setTasks (st.s.tasks.map g)) := by
  intro w hw hq
  change w ∈ st.s.tasks.map g at hw
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hw
  exact ⟨y, hy, (hs y).symm, by rw [← hp y]; exact hq⟩

theorem WaitsKept.setTasks (g : Task → Task) (hs : ∀ v, (g v).seq = v.seq)
    (hw : ∀ v, ((g v).sendAt = v.sendAt ∧ (g v).providerErrors = v.providerErrors) ∨ (g v).sendAt = 0) :
    WaitsKept st (st.setTasks (st.s.tasks.map g)) := by
  refine ⟨rfl, rfl, fun w hm => ?_⟩
  change w ∈ st.s.tasks.map g at hm
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hm
  rcases hw y with ⟨h1, h2⟩ | h
  · exact Or.inr (Or.inl ⟨y, hy, (hs y).symm, h1.symm, h2.symm⟩)
  · exact Or.inl h

/-- A session write that keeps the agent, and keeps the facts or writes those of the `facts` event's
agent. -/
theorem FactsKept.onSession (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hf : (∀ x, (f x).facts = x.facts) ∨ (e.kind = EventFacts ∧ a = e.facts.agent)) :
    FactsKept e st (st.onSession a f) := by
  intro b hb
  change (State.sessOf { st.s with sessions := modifyFirst (·.agent == a) f st.s.sessions } b).facts = _
  rw [State.sessOf_facts, State.sessOf_facts]
  rcases hf with hf | ⟨hk, rfl⟩
  · congr 1
    exact find?_modifyFirst _ _ f (·.facts) (fun x => by simp [ha]) hf st.s.sessions
  · simp only
    rw [find?_modifyFirst_other f ha (hb hk)]

theorem FactsKept.setSessions (g : Session → Session) (ha : ∀ x, (g x).agent = x.agent)
    (hf : ∀ x, (g x).facts = x.facts) : FactsKept e st (st.setSessions (st.s.sessions.map g)) := by
  intro b _
  change (State.sessOf { st.s with sessions := st.s.sessions.map g } b).facts = _
  rw [State.sessOf_facts, State.sessOf_facts]
  simp only [List.find?_map]
  have : ((fun x : Session => x.agent == b) ∘ g) = fun x => x.agent == b := by
    funext x; simp [ha]
  rw [this]
  cases st.s.sessions.find? (·.agent == b) <;> simp [hf]

/-- A session added for an agent that had none holds the facts `sessOf` reads for no session. -/
theorem FactsKept.ensureSession (a : String) : FactsKept e st (st.ensureSession a) := by
  unfold St.ensureSession
  split
  · exact FactsKept.refl _
  · rename_i hnone
    have hn : st.s.sessions.find? (·.agent == a) = none := by
      simpa [St.session] using hnone
    intro b _
    change (State.sessOf { st.s with sessions := insertBy sessionLt _ st.s.sessions } b).facts = _
    rw [State.sessOf_facts, State.sessOf_facts]
    by_cases hab : a = b
    · subst hab
      simp only
      rw [find?_insertBy_self _ _ _ (by simp) _ hn, hn]
      rfl
    · simp only
      rw [find?_insertBy_other _ _ _ (by simp [hab]) _]

/-! ## The primitives of the expiry and the rows -/

theorem RowKeeps.setState (s : State) (ht : s.tasks = st.s.tasks) (hn : s.now = st.s.now)
    (hs : s.sessions = st.s.sessions) : RowKeeps e st (st.setState s) := RowKeeps.of_frame ht hn rfl hs
theorem RowKeeps.setNotices (ns : List Notice) : RowKeeps e st (st.setNotices ns) := RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.setOwed (os : List Owed) : RowKeeps e st (st.setOwed os) := RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.setPending (ps : List Pending) : RowKeeps e st (st.setPending ps) :=
  RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.emit (x : Effect) : RowKeeps e st (st.emit x) := RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.emitAwaited (x : Effect) : RowKeeps e st (st.emitAwaited x).1 := RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.begin (id : Core.EffectID) : RowKeeps e st (st.begin id) := RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.onNotice (id : String) (f : Notice → Notice) : RowKeeps e st (st.onNotice id f) :=
  RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.onNoticeIdx (i : Nat) (f : Notice → Notice) : RowKeeps e st (st.onNoticeIdx i f) :=
  RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.removeNotice (id : String) : RowKeeps e st (st.removeNotice id) := RowKeeps.of_frame rfl rfl rfl rfl
theorem RowKeeps.owe (o : Owed) : RowKeeps e st (st.owe o) := RowKeeps.of_frame rfl rfl rfl rfl

theorem RowKeeps.onSession (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hf : (∀ x, (f x).facts = x.facts) ∨ (e.kind = EventFacts ∧ a = e.facts.agent)) :
    RowKeeps e st (st.onSession a f) :=
  ⟨NoLeave.of_tasks rfl, WaitsKept.of_tasks rfl rfl rfl, FactsKept.onSession st a f ha hf⟩

theorem RowKeeps.setSessions (g : Session → Session) (ha : ∀ x, (g x).agent = x.agent)
    (hf : ∀ x, (g x).facts = x.facts) : RowKeeps e st (st.setSessions (st.s.sessions.map g)) :=
  ⟨NoLeave.of_tasks rfl, WaitsKept.of_tasks rfl rfl rfl, FactsKept.setSessions st g ha hf⟩

theorem RowKeeps.ensureSession (a : String) : RowKeeps e st (st.ensureSession a) := by
  refine ⟨NoLeave.of_tasks ?_, WaitsKept.of_tasks ?_ ?_ ?_, FactsKept.ensureSession st a⟩ <;>
    (unfold St.ensureSession; split <;> rfl)

theorem RowKeeps.removeTask (seq : Int64) : RowKeeps e st (st.removeTask seq) :=
  ⟨NoLeave.removeTask st seq, WaitsKept.removeTask st seq, FactsKept.of_sessions rfl⟩

theorem RowKeeps.addTask (u : Task) (hu : u.phase = TaskQueued) (hz : u.sendAt = 0) :
    RowKeeps e st (st.addTask u) :=
  ⟨NoLeave.addTask st u hu, WaitsKept.addTask st u hz, FactsKept.of_sessions rfl⟩

theorem RowKeeps.onTask (seq : Int64) (f : Task → Task) (hs : ∀ v, (f v).seq = v.seq)
    (hp : (∀ v, (f v).phase = TaskQueued ∨ (f v).phase = v.phase) ∨ PastQueue st seq) (hw : WaitWrite st f) :
    RowKeeps e st (st.onTask seq f) :=
  ⟨NoLeave.onTask st seq f hs hp, WaitsKept.onTask st seq f hs hw, FactsKept.of_sessions rfl⟩

theorem RowKeeps.setTasks (g : Task → Task) (hs : ∀ v, (g v).seq = v.seq) (hp : ∀ v, (g v).phase = v.phase)
    (hw : ∀ v, ((g v).sendAt = v.sendAt ∧ (g v).providerErrors = v.providerErrors) ∨ (g v).sendAt = 0) :
    RowKeeps e st (st.setTasks (st.s.tasks.map g)) :=
  ⟨NoLeave.setTasks st g hs hp, WaitsKept.setTasks st g hs hw, FactsKept.of_sessions rfl⟩

/-! ## The functions of the expiry and the rows -/

theorem RowKeeps.observe (a : String) (obs : Obs) : RowKeeps e st (st.observe a obs).1 := by
  unfold St.observe; send_body

theorem RowKeeps.takePending (id : Core.EffectID) : RowKeeps e st (st.takePending id).1 := by
  unfold St.takePending; send_body

theorem RowKeeps.cancel (id : Core.EffectID) : RowKeeps e st (st.cancel id).1 := by
  unfold St.cancel; send_body

theorem RowKeeps.entry (a role : String) (f : RoleEntry → RoleEntry) : RowKeeps e st (st.entry a role f) := by
  unfold St.entry; send_body

theorem RowKeeps.dropWithdrawn (seq : Int64) : RowKeeps e st (st.dropWithdrawn seq).1 := by
  unfold St.dropWithdrawn; send_body

theorem RowKeeps.unneed (n : Notice) : RowKeeps e st (st.unneed n) := by
  unfold St.unneed; send_body

theorem RowKeeps.endOwed (p : Owed → Bool) (mk : Owed → Effect) : RowKeeps e st (st.endOwed p mk) := by
  unfold St.endOwed; send_body
  all_goals send_fold

theorem RowKeeps.closeCarried (u : Task) (outcome : String) : RowKeeps e st (st.closeCarried u outcome) := by
  unfold St.closeCarried; send_body

theorem RowKeeps.mootCarried (u : Task) (by_ : String) : RowKeeps e st (st.mootCarried u by_) := by
  unfold St.mootCarried; send_body

theorem RowKeeps.mootAgent (a by_ : String) : RowKeeps e st (st.mootAgent a by_) := by
  unfold St.mootAgent; send_body

theorem RowKeeps.openDeliver (a id : String) : RowKeeps e st (st.openDeliver a id) := by
  unfold St.openDeliver; send_body

theorem RowKeeps.addNotice (id to issue cause : String) (telling : Bool) :
    RowKeeps e st (st.addNotice id to issue cause telling) := by
  unfold St.addNotice; send_body

theorem RowKeeps.chargePrompt (a : String) : RowKeeps e st (st.chargePrompt a) := by
  unfold St.chargePrompt; send_body

theorem RowKeeps.busy (a task : String) (newer : Bool) : RowKeeps e st (st.busy a task newer) := by
  unfold St.busy; send_body

theorem RowKeeps.confirm (seq : Int64) : RowKeeps e st (st.confirm seq) := by
  unfold St.confirm; send_body

theorem RowKeeps.requeued (seq : Int64) : RowKeeps e st (st.requeued seq) := by
  unfold St.requeued; send_body

theorem RowKeeps.requeueOrDrop (seq : Int64) : RowKeeps e st (st.requeueOrDrop seq) := by
  unfold St.requeueOrDrop; send_body

theorem RowKeeps.answerRejected (u : Task) (ev : PromptAnswer) (newer : Bool) :
    RowKeeps e st (st.answerRejected u ev newer).1 := by
  unfold St.answerRejected; send_body

theorem eq_of_not_bne {a b : String} (h : ¬ (a != b) = true) : a = b := by simpa using h

/-- An accepted answer moves `u` to running or accepted only while `u` is prompting; then a task of
its number is past the queue in the state the answer reads. -/
theorem RowKeeps.answerOutcome (u : Task) (ev : PromptAnswer) (newer : Bool)
    (hu : u.phase = TaskPrompting → PastQueue st u.seq) : RowKeeps e st (st.answerOutcome u ev newer) := by
  unfold St.answerOutcome; send_body
  all_goals exact Or.inr (PastQueue.onTask (hu (eq_of_not_bne (by assumption))) _ _ (by intro _; rfl)
    (by intro _; rfl))

theorem RowKeeps.promptAnswer (ev : PromptAnswer) : RowKeeps e st (st.promptAnswer ev) := by
  unfold St.promptAnswer; send_body
  all_goals
    intro hp
    exact PastQueue.observe (PastQueue.onTask (PastQueue.of_find (by assumption) fun _ => by rw [hp]; decide)
      _ _ (by intro _; rfl) (by intro _; rfl)) _ _

/-- A provider error sets the ladder of the task's provider errors from the time `now`, the step's. -/
theorem RowKeeps.resultError (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time)
    (hnow : now = st.s.now) : RowKeeps e st (st.resultError u ev cls now) := by
  subst hnow
  unfold St.resultError; send_body

theorem RowKeeps.resultOutcome (u : Task) (ev : PromptResult) (newer : Bool) :
    RowKeeps e st (st.resultOutcome u ev newer) := by
  unfold St.resultOutcome; send_body
  all_goals exact (RowKeeps.confirm (e := e) _ _).2.1.1.symm

theorem RowKeeps.promptResult (ev : PromptResult) : RowKeeps e st (st.promptResult ev) := by
  unfold St.promptResult; send_body

theorem RowKeeps.lateRefusal (ev : LateRefusal) : RowKeeps e st (st.lateRefusal ev) := by
  unfold St.lateRefusal; send_body

/-- A replayed start moves a task to running only from prompting, accepted or running. -/
theorem phase_of_replay {u : Task} {a b : Bool}
    (h : ¬ (a || b || (u.phase != TaskPrompting && u.phase != TaskAccepted && u.phase != TaskRunning)) = true) :
    u.phase ≠ TaskQueued := by
  intro hq
  apply h
  rw [hq]
  cases a <;> cases b <;> decide

/-- A started turn moves a task to running only from prompting or accepted. -/
theorem phase_of_prompted {u : Task} {a c d : Bool}
    (h : (a && (u.phase == TaskPrompting || u.phase == TaskAccepted) && c && d) = true) :
    u.phase ≠ TaskQueued := by
  intro hq
  rw [hq] at h
  revert h
  cases a <;> cases c <;> cases d <;> decide

theorem RowKeeps.replayedStart (ev : Turn) : RowKeeps e st (st.replayedStart ev) := by
  unfold St.replayedStart; send_body
  all_goals exact Or.inr (PastQueue.of_find (by assumption) fun _ => phase_of_replay (by assumption))

theorem RowKeeps.turnStarted (ev : Turn) : RowKeeps e st (st.turnStarted ev) := by
  unfold St.turnStarted; send_body
  all_goals exact Or.inr (PastQueue.of_find (by assumption) phase_of_prompted)

theorem RowKeeps.taskReady (ev : TaskReady) : RowKeeps e st (st.taskReady ev) := by
  unfold St.taskReady; send_body
  all_goals send_fold

theorem RowKeeps.taskWithdrawn (w : Withdrawn) : RowKeeps e st (st.taskWithdrawn w) := by
  unfold St.taskWithdrawn; send_body

theorem RowKeeps.rendered (ev : Rendered) : RowKeeps e st (st.rendered ev) := by
  unfold St.rendered; send_body

theorem RowKeeps.prepared (ev : Prepared) : RowKeeps e st (st.prepared ev) := by
  unfold St.prepared; send_body

theorem RowKeeps.turnOutcome (ev : TurnOutcome) : RowKeeps e st (st.turnOutcome ev) := by
  unfold St.turnOutcome; send_body

theorem RowKeeps.up (ev : Up) : RowKeeps e st (st.up ev) := by
  unfold St.up; send_body

theorem RowKeeps.downNotices (agent : String) (launch : Int64) : RowKeeps e st (st.downNotices agent launch) := by
  unfold St.downNotices; send_body
  all_goals send_fold

theorem RowKeeps.down (ev : Down) : RowKeeps e st (st.down ev) := by
  unfold St.down; send_body
  all_goals send_fold

/-- The `facts` row of the event `e` writes the facts of `e`'s agent only. -/
theorem RowKeeps.facts (ev : AgentFacts) (he : e.kind = EventFacts ∧ ev = e.facts) : RowKeeps e st (st.facts ev) := by
  unfold St.facts; send_body
  all_goals first
    | exact Or.inr ⟨he.1, by rw [he.2]⟩
    | send_fold

theorem RowKeeps.turnEnded (ev : Turn) : RowKeeps e st (st.turnEnded ev) := by
  unfold St.turnEnded; send_body

theorem RowKeeps.stepSeen (ev : Turn) : RowKeeps e st (st.stepSeen ev) := by
  unfold St.stepSeen; send_body

theorem RowKeeps.connected (ev : Connected) : RowKeeps e st (st.connected ev) := by
  unfold St.connected; send_body

theorem RowKeeps.agentState (ev : AgentState) : RowKeeps e st (st.agentState ev) := by
  unfold St.agentState; send_body

theorem RowKeeps.restart : RowKeeps e st st.restart := by
  unfold St.restart; send_body

theorem RowKeeps.activityReported (ev : Background) : RowKeeps e st (st.activityReported ev) := by
  unfold St.activityReported; send_body

theorem RowKeeps.compactAsked (ev : CompactAsked) : RowKeeps e st (st.compactAsked ev) := by
  unfold St.compactAsked; send_body

theorem RowKeeps.compactEnded (id : Core.EffectID) (ok : Bool) : RowKeeps e st (st.compactEnded id ok) := by
  unfold St.compactEnded; send_body

theorem RowKeeps.noticeWithdrawn (w : Withdrawn) : RowKeeps e st (st.noticeWithdrawn w) := by
  unfold St.noticeWithdrawn; send_body

theorem RowKeeps.published (ev : Published) : RowKeeps e st (st.published ev) := by
  unfold St.published; send_body

theorem RowKeeps.noticeShown (ev : NoticeShown) : RowKeeps e st (st.noticeShown ev) := by
  unfold St.noticeShown; send_body

theorem RowKeeps.workPoint (ev : WorkPoint) : RowKeeps e st (st.workPoint ev) := by
  unfold St.workPoint; send_body

theorem RowKeeps.expireOne (d : Due) : RowKeeps e st (st.expireOne d) := by
  unfold St.expireOne; send_body

theorem RowKeeps.expire : RowKeeps e st st.expire := by
  unfold St.expire; send_body
  all_goals send_fold

end

theorem RowKeeps.apply (st : St) (e : Event) : RowKeeps e st (st.apply e) := by
  unfold St.apply
  repeat' with_reducible refine RowKeeps.ite (fun hc => ?_) (fun _ => ?_)
  all_goals send_body
  all_goals exact ⟨beq_iff_eq.mp hc, rfl⟩

/-! ## The dispatch, the work told and the alarm -/

section
variable {e : Event} (st : St)

theorem DispKeeps.setState (s : State) (ht : s.tasks = st.s.tasks) (hn : s.now = st.s.now)
    (hs : s.sessions = st.s.sessions) : DispKeeps e st (st.setState s) :=
  DispKeeps.of_frame ⟨[], by simp [St.setState_eq]⟩ ht hn rfl hs
theorem DispKeeps.setOwed (os : List Owed) : DispKeeps e st (st.setOwed os) :=
  DispKeeps.of_frame ⟨[], by simp [St.setOwed_eq]⟩ rfl rfl rfl rfl
theorem DispKeeps.setPending (ps : List Pending) : DispKeeps e st (st.setPending ps) :=
  DispKeeps.of_frame ⟨[], by simp [St.setPending_eq]⟩ rfl rfl rfl rfl
theorem DispKeeps.onNoticeIdx (i : Nat) (f : Notice → Notice) : DispKeeps e st (st.onNoticeIdx i f) :=
  DispKeeps.of_frame ⟨[], by simp [St.onNoticeIdx_eq]⟩ rfl rfl rfl rfl
theorem DispKeeps.owe (o : Owed) : DispKeeps e st (st.owe o) :=
  DispKeeps.of_frame ⟨[], by simp [St.owe_eq]⟩ rfl rfl rfl rfl
theorem DispKeeps.emit (x : Effect) : DispKeeps e st (st.emit x) := DispKeeps.of_frame ⟨_, rfl⟩ rfl rfl rfl rfl
theorem DispKeeps.emitAwaited (x : Effect) : DispKeeps e st (st.emitAwaited x).1 :=
  DispKeeps.of_frame ⟨_, rfl⟩ rfl rfl rfl rfl

theorem DispKeeps.onSession (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hf : (∀ x, (f x).facts = x.facts) ∨ (e.kind = EventFacts ∧ a = e.facts.agent)) :
    DispKeeps e st (st.onSession a f) :=
  ⟨⟨⟨[], by simp [St.onSession_eq]⟩, fun _ hw => Or.inl hw⟩, WaitsKept.of_tasks rfl rfl rfl,
    FactsKept.onSession st a f ha hf⟩

theorem DispKeeps.addTask (u : Task) (hu : u.phase = TaskQueued) (hz : u.sendAt = 0) :
    DispKeeps e st (st.addTask u) :=
  ⟨LeaveBySend.addTask st u hu, WaitsKept.addTask st u hz, FactsKept.of_sessions rfl⟩

/-- `send`'s write: the task at `i`, `u0`, becomes `v`, of `u0`'s number, send time and provider
errors, whose send the effect `send` emitted begins. -/
theorem DispKeeps.write (E : Effect) (i : Nat) (u0 v : Task) (hi : st.s.tasks[i]? = some u0)
    (hv : SendBegun [{ E with id := st.s.lastEffect + 1 }] v) (hs : v.seq = u0.seq) (hw : v.sendAt = u0.sendAt)
    (hpe : v.providerErrors = u0.providerErrors) :
    DispKeeps e st ((st.emitAwaited E).1.setTasks (modifyIdx i (fun _ => v) (st.emitAwaited E).1.s.tasks)) := by
  refine ⟨⟨⟨[{ E with id := st.s.lastEffect + 1 }], rfl⟩, fun w hm => ?_⟩, ⟨rfl, rfl, fun w hm => ?_⟩,
    FactsKept.of_sessions rfl⟩
  · rcases mem_modifyIdx_at _ i _ hm with h | ⟨y, -, rfl⟩
    · exact Or.inl h
    · exact Or.inr (Or.inr (hv.mono fun x hx => List.mem_append_right _ hx))
  · rcases mem_modifyIdx_at _ i _ hm with h | ⟨y, -, rfl⟩
    · exact Or.inr (Or.inl ⟨w, h, rfl, rfl, rfl⟩)
    · exact Or.inr (Or.inl ⟨u0, List.mem_of_getElem? hi, hs.symm, hw.symm, hpe.symm⟩)

theorem DispKeeps.send (b : String) : DispKeeps e st (st.send b).1 := by
  unfold St.send
  dsimp only
  repeat' split
  all_goals first
    | exact DispKeeps.refl _
    | (refine DispKeeps.write _ _ _ _ _ (firstIdx_get (by assumption)) ?_ ?_ ?_ ?_ <;> first
        | exact ⟨_, List.mem_singleton_self _, rfl, Or.inl ⟨rfl, rfl, rfl⟩⟩
        | exact ⟨_, List.mem_singleton_self _, rfl, Or.inr (Or.inl ⟨rfl, rfl, rfl, rfl, rfl⟩)⟩
        | exact ⟨_, List.mem_singleton_self _, rfl, Or.inr (Or.inr ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩)⟩
        | rfl)

theorem DispKeeps.cancel (id : Core.EffectID) : DispKeeps e st (st.cancel id).1 := by
  unfold St.cancel; send_body

theorem DispKeeps.unneed (n : Notice) : DispKeeps e st (st.unneed n) := by
  unfold St.unneed; send_body

theorem DispKeeps.openDeliver (a id : String) : DispKeeps e st (st.openDeliver a id) := by
  unfold St.openDeliver; send_body

theorem DispKeeps.ask (b : String) : DispKeeps e st (st.ask b).1 := by
  unfold St.ask; send_body

theorem DispKeeps.relaunchRecord (b : String) : DispKeeps e st (st.relaunchRecord b).1 := by
  unfold St.relaunchRecord; send_body

theorem DispKeeps.voidPublishing (i : Nat) (n : Notice) : DispKeeps e st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; send_body

theorem DispKeeps.noticeRoute (i : Nat) (n : Notice) : DispKeeps e st (st.noticeRoute i n).1 := by
  unfold St.noticeRoute; send_body

theorem DispKeeps.noticeVoid (i : Nat) : DispKeeps e st (st.noticeVoid i).1 := by
  unfold St.noticeVoid; send_body

theorem DispKeeps.noticeSend (i : Nat) : DispKeeps e st (st.noticeSend i).1 := by
  unfold St.noticeSend; send_body

theorem DispKeeps.dispatchNotice (i : Nat) : DispKeeps e st (st.dispatchNotice i).1 := by
  unfold St.dispatchNotice; send_body

theorem DispKeeps.roundSessions (ch : Bool) : DispKeeps e st (st.roundSessions ch).1 := by
  unfold St.roundSessions; send_body
  all_goals send_fold

theorem DispKeeps.roundNotices (ch : Bool) : DispKeeps e st (st.roundNotices ch).1 := by
  unfold St.roundNotices; send_body
  all_goals send_fold

theorem DispKeeps.round : DispKeeps e st st.round.1 := by
  unfold St.round; send_body

theorem DispKeeps.tellWork : DispKeeps e st st.tellWork := by
  unfold St.tellWork; send_body
  all_goals send_fold

theorem DispKeeps.updateAlarm : DispKeeps e st st.updateAlarm := by
  unfold St.updateAlarm; send_body

end

theorem DispKeeps.rounds {e : Event} : ∀ (n : Nat) (st : St), DispKeeps e st (dispatchN n st)
  | 0, _ => DispKeeps.refl _
  | n + 1, st => by
    unfold dispatchN; dsimp only; split
    · exact (DispKeeps.round st).trans (DispKeeps.rounds n _)
    · exact DispKeeps.round st

theorem DispKeeps.dispatch {e : Event} (st : St) : DispKeeps e st st.dispatch := DispKeeps.rounds _ _

/-! ## The step -/

/-- After every step, from every state, under every `Limits`: a task past the queue whose number was
queued before the step has its send begun by an effect of the step; each task waits to be sent by
no time, the time a task of its number waited for, or the ladder or the probe interval from the
step's time; and every agent's told facts are as before, but those the step's `facts` event tells. -/
theorem send_frame_by_any_state (l : Limits) (s : State) (e : Event) :
    (∀ u ∈ (step l s e).1.tasks, LeftQueue s u → SendBegun (step l s e).2 u) ∧
      SendWaitsByRule l s (step l s e).1 ∧ FactsAsTold s e (step l s e).1 := by
  obtain ⟨st1, st', hst, hrow, hdisp⟩ : ∃ st1 st' : St, step l s e = (st'.s, st'.effects) ∧
      RowKeeps e ⟨l, { s with now := max s.now e.at }, []⟩ st1 ∧ DispKeeps e st1 st' :=
    ⟨_, _, rfl, (RowKeeps.expire _).trans (RowKeeps.apply _ e),
      ((DispKeeps.dispatch _).trans (DispKeeps.tellWork _)).trans (DispKeeps.updateAlarm _)⟩
  rw [hst]
  dsimp only
  obtain ⟨hn, -, hw⟩ := hrow.2.1.trans hdisp.2.1
  refine ⟨fun u hu hq => ?_, fun u hu => ?_, fun b hb => (hrow.2.2.trans hdisp.2.2) b hb⟩
  · rcases hdisp.1.2 u hu with h | h | h
    · obtain ⟨v, hv, hvs, hvq⟩ := hrow.1 u h hq.1
      exact absurd (hq.2 v hv hvs) hvq
    · exact absurd h hq.1
    · exact h
  · rcases hw u hu with h | ⟨v, hv, hs, ha, -⟩ | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl ⟨v, hv, hs, ha⟩)
    · exact Or.inr (Or.inr (Or.inl (by rw [h, hn])))
    · exact Or.inr (Or.inr (Or.inr (by rw [h, hn])))

/-- info: 'Delivery.send_frame_by_any_state' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms send_frame_by_any_state

end Delivery
