import Lean
import Cores.Delivery.Frame
import Cores.Delivery.Faults.C5Common

/-!
# `Delivery.C5Must`: a work outcome closes what its task carries, a withdrawing event moots it

`CloseAtOutcome` and `MootAtWithdrawing` say only where a Close or a Moot may come from, so a step
that ends nothing satisfies them. These theorems say where one must: at a work outcome of a task
(`WorkOutcome`) the step closes, as started, each deliver obligation the task carries; at a
withdrawing event (`Withdrawing`) it moots the obligation, by the event's word.

The step runs the expiry before the event's row. The expiry writes a task only when its deadline
has come: it puts the task back in the queue, removes it only when it is withdrawn, and may open its
deliver obligation again. It ends no obligation and keeps the pending effects, the notices and what
the rows read of each session. So each row meets the task, notice, session and obligation its
hypotheses name; the phases after the row only append (`step_after_apply`).
-/

namespace Delivery

namespace Must

/-! ## Lists -/

theorem mem_modifyFirst_cases {α : Type} (p : α → Bool) (f : α → α) {z : α} :
    ∀ xs : List α, z ∈ modifyFirst p f xs → z ∈ xs ∨ ∃ y ∈ xs, z = f y
  | [], h => by simp [modifyFirst] at h
  | y :: ys, h => by
    unfold modifyFirst at h
    split at h
    · simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inr ⟨y, List.mem_cons_self .., rfl⟩
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · simp only [List.mem_cons] at h
      rcases h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases mem_modifyFirst_cases p f ys h with h | ⟨w, hw, rfl⟩
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr ⟨w, List.mem_cons_of_mem _ hw, rfl⟩

theorem eq_of_mem_of_nodup_map {α β : Type} (f : α → β) :
    ∀ {xs : List α}, (xs.map f).Nodup → ∀ {a b : α}, a ∈ xs → b ∈ xs → f a = f b → a = b
  | [], _, _, _, ha, _, _ => by simp at ha
  | y :: ys, h, a, b, ha, hb, hab => by
    rw [List.map_cons, List.nodup_cons] at h
    simp only [List.mem_cons] at ha hb
    rcases ha with rfl | ha <;> rcases hb with rfl | hb
    · rfl
    · exact absurd (List.mem_map.2 ⟨b, hb, hab.symm⟩) h.1
    · exact absurd (List.mem_map.2 ⟨a, ha, hab⟩) h.1
    · exact eq_of_mem_of_nodup_map f h.2 ha hb hab

theorem removeFirst_sublist {α : Type} (p : α → Bool) : ∀ xs : List α, (removeFirst p xs).Sublist xs
  | [] => List.Sublist.slnil
  | y :: ys => by
    unfold removeFirst
    split
    · exact List.sublist_cons_self y ys
    · exact (removeFirst_sublist p ys).cons_cons y

theorem map_modifyFirst {α β : Type} (p : α → Bool) (f : α → α) (key : α → β) (hk : ∀ x, key (f x) = key x) :
    ∀ xs : List α, (modifyFirst p f xs).map key = xs.map key
  | [] => rfl
  | y :: ys => by
    unfold modifyFirst
    split
    · simp [hk]
    · simp [map_modifyFirst p f key hk ys]

theorem mem_modifyFirst_of_not {α : Type} (p : α → Bool) (f : α → α) {z : α} (hz : p z = false) :
    ∀ xs : List α, z ∈ xs → z ∈ modifyFirst p f xs
  | [], h => h
  | y :: ys, h => by
    unfold modifyFirst
    simp only [List.mem_cons] at h
    split
    · rename_i hy
      rcases h with rfl | h
      · rw [hz] at hy; exact absurd hy (by decide)
      · exact List.mem_cons_of_mem _ h
    · rcases h with rfl | h
      · exact List.mem_cons_self ..
      · exact List.mem_cons_of_mem _ (mem_modifyFirst_of_not p f hz ys h)

theorem mem_modifyFirst_image {α : Type} (p : α → Bool) (f : α → α) {z : α} :
    ∀ xs : List α, z ∈ xs → z ∈ modifyFirst p f xs ∨ f z ∈ modifyFirst p f xs
  | [], h => by simp at h
  | y :: ys, h => by
    unfold modifyFirst
    simp only [List.mem_cons] at h
    split
    · rcases h with rfl | h
      · exact Or.inr (List.mem_cons_self ..)
      · exact Or.inl (List.mem_cons_of_mem _ h)
    · rcases h with rfl | h
      · exact Or.inl (List.mem_cons_self ..)
      · rcases mem_modifyFirst_image p f ys h with h | h
        · exact Or.inl (List.mem_cons_of_mem _ h)
        · exact Or.inr (List.mem_cons_of_mem _ h)

theorem mem_removeFirst_of_not {α : Type} (p : α → Bool) {z : α} (hz : p z = false) (xs : List α)
    (h : z ∈ xs) : z ∈ removeFirst p xs := by
  rcases mem_removeFirst_or_find p xs z h with h | h
  · exact h
  · rw [List.find?_some h] at hz; exact absurd hz (by decide)

/-! ## What the expiry writes to the tasks -/

/-- `t` is `v` after the expiry's writes: the same task by every field the rows below read, but for a
phase the expiry may have put back to the queue. -/
def Same (v t : Task) : Prop :=
  t.seq = v.seq ∧ t.agent = v.agent ∧ t.id = v.id ∧ t.inv = v.inv ∧ t.effect = v.effect ∧
    t.withdrawn = v.withdrawn ∧ (t.phase = v.phase ∨ t.phase = TaskQueued)

theorem Same.refl (v : Task) : Same v v := ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩

theorem Same.trans {a b c : Task} (h1 : Same a b) (h2 : Same b c) : Same a c := by
  obtain ⟨s1, a1, i1, v1, e1, w1, p1⟩ := h1
  obtain ⟨s2, a2, i2, v2, e2, w2, p2⟩ := h2
  refine ⟨s2.trans s1, a2.trans a1, i2.trans i1, v2.trans v1, e2.trans e1, w2.trans w1, ?_⟩
  rcases p2 with p2 | p2
  · rcases p1 with p1 | p1
    · exact Or.inl (p2.trans p1)
    · exact Or.inr (p2.trans p1)
  · exact Or.inr p2

/-- `ys` is `xs` after one expiry of the task numbered `k`: that task written by `g`, and gone when
the task of that number is then withdrawn. -/
def Requeued (k : Int64) (xs ys : List Task) : Prop :=
  ∃ g : Task → Task, (∀ v, Same v (g v)) ∧
    (ys = modifyFirst (·.seq == k) g xs ∨
      ∃ t, (modifyFirst (·.seq == k) g xs).find? (·.seq == k) = some t ∧ t.withdrawn ≠ "" ∧
        ys = removeFirst (·.seq == k) (modifyFirst (·.seq == k) g xs))

theorem Requeued.from_ {k : Int64} {xs ys s0 : List Task} (h : Requeued k xs ys)
    (hx : ∀ t ∈ xs, ∃ v ∈ s0, Same v t) : ∀ t ∈ ys, ∃ v ∈ s0, Same v t := by
  obtain ⟨g, hg, h⟩ := h
  have hm : ∀ t ∈ modifyFirst (·.seq == k) g xs, ∃ v ∈ s0, Same v t := by
    intro t ht
    rcases mem_modifyFirst_cases _ g xs ht with ht | ⟨y, hy, rfl⟩
    · exact hx t ht
    · obtain ⟨v, hv, hs⟩ := hx y hy
      exact ⟨v, hv, hs.trans (hg y)⟩
  rcases h with h | ⟨_, _, _, h⟩ <;> subst h
  · exact hm
  · exact fun t ht => hm t (mem_removeFirst_subset _ _ _ ht)

theorem Requeued.survives {k : Int64} {xs ys : List Task} {u : Task} (h : Requeued k xs ys)
    (hw : u.withdrawn = "") (hx : ∃ t ∈ xs, Same u t) : ∃ t ∈ ys, Same u t := by
  obtain ⟨t, ht, hs⟩ := hx
  obtain ⟨g, hg, h⟩ := h
  have hm : ∃ t' ∈ modifyFirst (·.seq == k) g xs, Same u t' := by
    rcases mem_modifyFirst_image _ g xs ht with h' | h'
    · exact ⟨t, h', hs⟩
    · exact ⟨g t, h', hs.trans (hg t)⟩
  rcases h with h | ⟨r, hr, hrw, h⟩ <;> subst h
  · exact hm
  · obtain ⟨t', ht', hs'⟩ := hm
    refine ⟨t', ?_, hs'⟩
    rcases mem_removeFirst_or_find _ _ t' ht' with h' | h'
    · exact h'
    · obtain rfl : r = t' := Option.some.inj (hr.symm.trans h')
      exact absurd (hs'.2.2.2.2.2.1.trans hw) hrw

theorem Requeued.nodup {k : Int64} {xs ys : List Task} (h : Requeued k xs ys) (hn : (xs.map (·.seq)).Nodup) :
    (ys.map (·.seq)).Nodup := by
  obtain ⟨g, hg, h⟩ := h
  have hm : ((modifyFirst (·.seq == k) g xs).map (·.seq)).Nodup := by
    rw [map_modifyFirst _ g _ (fun v => (hg v).1)]; exact hn
  rcases h with h | ⟨_, _, _, h⟩ <;> subst h
  · exact hm
  · exact List.Nodup.sublist ((removeFirst_sublist _ _).map _) hm

theorem Requeued.keeps {k : Int64} {xs ys : List Task} {u : Task} (h : Requeued k xs ys) (hu : u ∈ xs)
    (hk : u.seq ≠ k) : u ∈ ys := by
  have hp : (u.seq == k) = false := beq_false_of_ne hk
  obtain ⟨g, -, h⟩ := h
  rcases h with h | ⟨_, _, _, h⟩ <;> subst h
  · exact mem_modifyFirst_of_not _ g hp xs hu
  · exact mem_removeFirst_of_not (fun x : Task => x.seq == k) hp _ (mem_modifyFirst_of_not _ g hp xs hu)

theorem Requeued.drop (st : St) (k : Int64) (g : Task → Task) (hg : ∀ v, Same v (g v)) :
    Requeued k st.s.tasks ((st.onTask k g).dropWithdrawn k).1.s.tasks := by
  refine ⟨g, hg, ?_⟩
  unfold St.dropWithdrawn St.taskBySeq
  split
  · rename_i t ht
    split
    · rename_i hc
      refine Or.inr ⟨t, ht, ?_, rfl⟩
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
      exact hc.2
    · exact Or.inl rfl
  · exact Or.inl rfl

theorem St.chargePrompt_tasks (st : St) (a : String) : (st.chargePrompt a).s.tasks = st.s.tasks := by
  unfold St.chargePrompt; dsimp only; split
  · rfl
  · split <;> rfl

theorem St.requeueOrDrop_tasks (st : St) (k : Int64) :
    (st.requeueOrDrop k).s.tasks = (st.dropWithdrawn k).1.s.tasks := by
  unfold St.requeueOrDrop; dsimp only; split
  · rfl
  · unfold St.requeued; split
    · rfl
    · split
      · rfl
      · unfold St.openDeliver; dsimp only; split <;> rfl

/-- One expiry leaves the tasks, or requeues the task its due names, which was in its order's case. -/
theorem St.expireOne_tasks (st : St) (d : Due) :
    (st.expireOne d).s.tasks = st.s.tasks ∨
    ∃ w, (d.order == expireStall || d.order == expireControllerTurn) = false ∧
      st.taskOf d.agent d.seq = some w ∧ st.expiring d = true ∧
      Requeued w.seq st.s.tasks (st.expireOne d).s.tasks := by
  unfold St.expireOne
  split
  · exact Or.inl rfl
  · rename_i hx
    split
    · left; dsimp only; split <;> rfl
    · rename_i ho
      split
      · exact Or.inl rfl
      · rename_i w hw
        refine Or.inr ⟨w, by simpa using ho, hw, by simpa using hx, ?_⟩
        dsimp only
        split
        · split
          · refine Requeued.drop st w.seq _ ?_
            intro v; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inr rfl⟩
          · rw [St.chargePrompt_tasks]
            refine Requeued.drop st w.seq _ ?_
            intro v; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inr rfl⟩
        · split
          · rw [St.requeueOrDrop_tasks]
            refine Requeued.drop st w.seq _ ?_
            intro v; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inr rfl⟩
          · rw [St.requeueOrDrop_tasks]
            refine Requeued.drop st w.seq _ ?_
            intro v; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, Or.inr rfl⟩

/-! ## What the expiry keeps of the rest -/

/-- What the rows of a work outcome and of a block read of a session. -/
def sKey (x : Session) : Bool × Facts × Bool × Int64 × Obs := (x.known, x.facts, x.up, x.launch, x.seen)

/-- `st'` holds the time, the pending effects and the notices of `st`, every obligation `st` held,
and reads the same `sKey` of every agent's session. -/
def RowKeeps (st st' : St) : Prop :=
  st'.s.now = st.s.now ∧ (∀ o ∈ st.s.owed, o ∈ st'.s.owed) ∧ st'.s.pending = st.s.pending ∧
    st'.s.notices = st.s.notices ∧
    ∀ b, (st'.s.sessions.find? (·.agent == b)).map sKey = (st.s.sessions.find? (·.agent == b)).map sKey

theorem RowKeeps.refl (st : St) : RowKeeps st st := ⟨rfl, fun _ h => h, rfl, rfl, fun _ => rfl⟩

theorem RowKeeps.trans {a b c : St} (h1 : RowKeeps a b) (h2 : RowKeeps b c) : RowKeeps a c :=
  ⟨h2.1.trans h1.1, fun o h => h2.2.1 o (h1.2.1 o h), h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    fun x => (h2.2.2.2.2 x).trans (h1.2.2.2.2 x)⟩

theorem RowKeeps.onTask (st : St) (k : Int64) (f : Task → Task) : RowKeeps st (st.onTask k f) :=
  ⟨rfl, fun _ h => h, rfl, rfl, fun _ => rfl⟩

theorem RowKeeps.emit (st : St) (x : Effect) : RowKeeps st (st.emit x) :=
  ⟨rfl, fun _ h => h, rfl, rfl, fun _ => rfl⟩

theorem RowKeeps.onSession (st : St) (a : String) (f : Session → Session) (ha : ∀ x, (f x).agent = x.agent)
    (hk : ∀ x, sKey (f x) = sKey x) : RowKeeps st (st.onSession a f) :=
  ⟨rfl, fun _ h => h, rfl, rfl, fun b => find?_modifyFirst _ (·.agent == b) f sKey (fun x => by simp [ha]) hk _⟩

theorem RowKeeps.dropWithdrawn (st : St) (k : Int64) : RowKeeps st (st.dropWithdrawn k).1 := by
  unfold St.dropWithdrawn; split
  · split
    · exact ⟨rfl, fun _ h => h, rfl, rfl, fun _ => rfl⟩
    · exact RowKeeps.refl st
  · exact RowKeeps.refl st

theorem RowKeeps.openDeliver (st : St) (a id : String) : RowKeeps st (st.openDeliver a id) := by
  unfold St.openDeliver; dsimp only; split
  · exact RowKeeps.refl st
  · exact ⟨rfl, fun _ h => mem_insertBy_of_mem _ _ _ h, rfl, rfl, fun _ => rfl⟩

theorem RowKeeps.requeueOrDrop (st : St) (k : Int64) : RowKeeps st (st.requeueOrDrop k) := by
  unfold St.requeueOrDrop; dsimp only; split
  · exact RowKeeps.dropWithdrawn _ _
  · refine RowKeeps.trans (RowKeeps.dropWithdrawn st k) ?_
    unfold St.requeued; split
    · exact RowKeeps.refl _
    · split
      · exact RowKeeps.refl _
      · exact RowKeeps.openDeliver _ _ _

/-- Peels the chain on the right of a `RowKeeps` goal from its outermost call; a session's write
must keep its agent and `sKey`, closed by `rfl` on each session. -/
macro "must_keeps" : tactic => `(tactic| repeat' (first
  | exact RowKeeps.refl _
  | refine RowKeeps.trans ?_ (RowKeeps.emit _ _)
  | refine RowKeeps.trans ?_ (RowKeeps.onTask _ _ _)
  | refine RowKeeps.trans ?_ (RowKeeps.onSession _ _ _ ?_ ?_)
  | (intro _; rfl)))

theorem RowKeeps.chargePrompt (st : St) (a : String) : RowKeeps st (st.chargePrompt a) := by
  unfold St.chargePrompt; dsimp only
  split
  · must_keeps
  · split <;> must_keeps

theorem RowKeeps.expireOne (st : St) (d : Due) : RowKeeps st (st.expireOne d) := by
  unfold St.expireOne
  split
  · exact RowKeeps.refl _
  · split
    · dsimp only
      split <;> must_keeps
    · split
      · exact RowKeeps.refl _
      · dsimp only
        split
        · split
          · exact RowKeeps.trans (RowKeeps.onTask _ _ _) (RowKeeps.dropWithdrawn _ _)
          · exact RowKeeps.trans (RowKeeps.trans (RowKeeps.onTask _ _ _) (RowKeeps.dropWithdrawn _ _))
              (RowKeeps.chargePrompt _ _)
        · split
          · exact (RowKeeps.onTask _ _ _).trans (RowKeeps.requeueOrDrop _ _)
          · exact (RowKeeps.onTask _ _ _).trans (RowKeeps.requeueOrDrop _ _)

/-! ## The expiry -/

theorem St.expire_induct (P : St → Prop) (st : St) (h0 : P st) (h : ∀ st' d, P st' → P (st'.expireOne d)) :
    P st.expire := by
  unfold St.expire
  dsimp only
  suffices hL : ∀ (L : List Due) (st' : St), P st' → P (L.foldl St.expireOne st') from hL _ _ h0
  intro L
  induction L with
  | nil => intro st' h'; exact h'
  | cons d ds ih => intro st' h'; exact ih _ (h _ _ h')

theorem St.expire_keeps (st : St) :
    RowKeeps st st.expire ∧ ∀ t ∈ st.expire.s.tasks, ∃ v ∈ st.s.tasks, Same v t := by
  refine St.expire_induct (fun st' => RowKeeps st st' ∧ ∀ t ∈ st'.s.tasks, ∃ v ∈ st.s.tasks, Same v t) st
    ⟨RowKeeps.refl st, fun t ht => ⟨t, ht, Same.refl t⟩⟩ ?_
  intro st' d ⟨hk, ht⟩
  refine ⟨hk.trans (RowKeeps.expireOne st' d), ?_⟩
  rcases St.expireOne_tasks st' d with h | ⟨w, -, -, -, h⟩
  · rw [h]; exact ht
  · exact h.from_ ht

/-- A task that is not withdrawn stays, by every field `Same` names. -/
theorem St.expire_survives (st : St) (u : Task) (hw : u.withdrawn = "") (hu : ∃ t ∈ st.s.tasks, Same u t) :
    ∃ t ∈ st.expire.s.tasks, Same u t := by
  refine St.expire_induct (fun st' => ∃ t ∈ st'.s.tasks, Same u t) st hu ?_
  intro st' d h
  rcases St.expireOne_tasks st' d with h' | ⟨w, -, -, -, h'⟩
  · rw [h']; exact h
  · exact h'.survives hw h

theorem St.expire_nodup (st : St) (hN : (st.s.tasks.map (·.seq)).Nodup) :
    (st.expire.s.tasks.map (·.seq)).Nodup := by
  refine St.expire_induct (fun st' => (st'.s.tasks.map (·.seq)).Nodup) st hN ?_
  intro st' d h
  rcases St.expireOne_tasks st' d with h' | ⟨w, -, -, -, h'⟩
  · rw [h']; exact h
  · exact h'.nodup h

/-- The expiry has no order for `u` at `now`: its deadline has not come, or it is neither accepted,
running nor in doubt. -/
def Calm (now : Core.Time) (u : Task) : Prop :=
  isDue u.deadline now = false ∨ (u.phase ≠ TaskAccepted ∧ u.phase ≠ TaskRunning ∧ u.doubt = false)

theorem St.expiring_calm (st : St) (d : Due) (u : Task)
    (ho : (d.order == expireStall || d.order == expireControllerTurn) = false)
    (hw : st.taskOf d.agent d.seq = some u) (hc : Calm st.s.now u) : st.expiring d = false := by
  unfold St.expiring
  simp only [ho, Bool.false_eq_true, ↓reduceIte, hw]
  rcases hc with hc | ⟨h1, h2, h3⟩
  · simp [hc]
  · simp [beq_false_of_ne h1, beq_false_of_ne h2, h3]

/-- A calm task stays as it is, when no two tasks share a number. -/
theorem St.expire_fixed (st : St) (u : Task) (hN : (st.s.tasks.map (·.seq)).Nodup) (hu : u ∈ st.s.tasks)
    (hc : Calm st.s.now u) : u ∈ st.expire.s.tasks := by
  suffices h : (st.expire.s.tasks.map (·.seq)).Nodup ∧ u ∈ st.expire.s.tasks ∧ st.expire.s.now = st.s.now from
    h.2.1
  refine St.expire_induct (fun st' => (st'.s.tasks.map (·.seq)).Nodup ∧ u ∈ st'.s.tasks ∧ st'.s.now = st.s.now)
    st ⟨hN, hu, rfl⟩ ?_
  intro st' d ⟨hn, hu', hnow⟩
  have hnow' : (st'.expireOne d).s.now = st.s.now := (RowKeeps.expireOne st' d).1.trans hnow
  rcases St.expireOne_tasks st' d with h | ⟨w, ho, hw, hx, h⟩
  · rw [h]; exact ⟨hn, hu', hnow'⟩
  · refine ⟨h.nodup hn, ?_, hnow'⟩
    by_cases hk : u.seq = w.seq
    · have hwm : w ∈ st'.s.tasks := List.mem_of_find?_eq_some hw
      have hwu : w = u := eq_of_mem_of_nodup_map (·.seq) hn hwm hu' hk.symm
      subst hwu
      rw [St.expiring_calm st' d w ho hw (by rw [hnow]; exact hc)] at hx
      exact absurd hx (by decide)
    · exact h.keeps hu' hk

/-! ## Effects that only grow -/

/-- `b` holds the effects `a` emitted, followed by those emitted since. -/
def Grows (a b : St) : Prop := ∃ new, b.effects = a.effects ++ new

theorem Grows.refl (st : St) : Grows st st := ⟨[], (List.append_nil _).symm⟩

theorem Grows.trans {a b c : St} (h1 : Grows a b) (h2 : Grows b c) : Grows a c := by
  obtain ⟨n1, e1⟩ := h1
  obtain ⟨n2, e2⟩ := h2
  exact ⟨n1 ++ n2, by rw [e2, e1, List.append_assoc]⟩

theorem Grows.of_eq {a b : St} (h : b.effects = a.effects) : Grows a b := ⟨[], by rw [h, List.append_nil]⟩

theorem Grows.exists {a b : St} (h : Grows a b) {Q : Effect → Prop} (hq : ∃ x ∈ a.effects, Q x) :
    ∃ x ∈ b.effects, Q x := by
  obtain ⟨new, he⟩ := h
  obtain ⟨x, hx, hqx⟩ := hq
  exact ⟨x, by rw [he]; exact List.mem_append_left _ hx, hqx⟩

theorem Grows.foldl_st {α : Type} (g : St → α → St) (hg : ∀ st a, Grows st (g st a)) :
    ∀ (L : List α) (st : St), Grows st (L.foldl g st)
  | [], _ => Grows.refl _
  | a :: as, st => (hg st a).trans (Grows.foldl_st g hg as _)

theorem Grows.foldl_pair {α : Type} (g : St × Bool → α → St × Bool) (hg : ∀ acc a, Grows acc.1 (g acc a).1) :
    ∀ (L : List α) (acc : St × Bool), Grows acc.1 (L.foldl g acc).1
  | [], _ => Grows.refl _
  | a :: as, acc => (hg acc a).trans (Grows.foldl_pair g hg as _)

section
variable (st : St)

theorem Grows.emit (x : Effect) : Grows st (st.emit x) := ⟨[_], rfl⟩
theorem Grows.emitAwaited (x : Effect) : Grows st (st.emitAwaited x).1 := ⟨[_], rfl⟩
theorem Grows.setState (s : State) : Grows st (st.setState s) := Grows.of_eq rfl
theorem Grows.setTasks (us : List Task) : Grows st (st.setTasks us) := Grows.of_eq rfl
theorem Grows.setPending (ps : List Pending) : Grows st (st.setPending ps) := Grows.of_eq rfl
theorem Grows.onSession (a : String) (f : Session → Session) : Grows st (st.onSession a f) := Grows.of_eq rfl
theorem Grows.onTask (k : Int64) (f : Task → Task) : Grows st (st.onTask k f) := Grows.of_eq rfl
theorem Grows.onNoticeIdx (i : Nat) (f : Notice → Notice) : Grows st (st.onNoticeIdx i f) := Grows.of_eq rfl
theorem Grows.addTask (u : Task) : Grows st (st.addTask u) := Grows.of_eq rfl
theorem Grows.removeTask (k : Int64) : Grows st (st.removeTask k) := Grows.of_eq rfl
theorem Grows.removeNotice (id : String) : Grows st (st.removeNotice id) := Grows.of_eq rfl
theorem Grows.owe (o : Owed) : Grows st (st.owe o) := Grows.of_eq rfl

end

/-- The functions `must_grows_peel` peels, each by its lemma `Grows.<function>`. -/
def growsPeelable : List Lean.Name :=
  [``St.emit, ``St.emitAwaited, ``St.setState, ``St.setTasks, ``St.setPending, ``St.onSession, ``St.onTask,
   ``St.onNoticeIdx, ``St.addTask, ``St.removeTask, ``St.removeNotice, ``St.owe, ``St.cancel, ``St.unneed,
   ``St.openDeliver, ``St.dropWithdrawn, ``St.requeued, ``St.requeueOrDrop, ``St.chargePrompt, ``St.entry,
   ``St.resultError, ``St.ask, ``St.relaunchRecord, ``St.send, ``St.voidPublishing, ``St.noticeRoute,
   ``St.noticeVoid, ``St.noticeSend, ``St.dispatchNotice, ``St.roundSessions, ``St.roundNotices, ``St.round]

open Lean Elab Tactic Meta in
/-- Peels the outermost call of the chain on the right of a `Grows` goal by the call's lemma
`Grows.<function>`, as `trig_peel` does for `TrigKeeps`; a fold leaves its step as a goal. -/
elab "must_grows_peel" : tactic => withMainContext do
  let g ← getMainGoal
  let ty := (← instantiateMVars (← g.getType)).consumeMData
  unless ty.isAppOf ``Grows do throwError "must_grows_peel: not a Grows goal"
  let args := ty.getAppArgs
  let st := args[0]!
  let t := args[1]!.consumeMData.headBeta
  if t == st then
    evalTactic (← `(tactic| exact Grows.refl _))
    return
  if t.isAppOfArity ``Prod.fst 3 && t.appArg!.consumeMData.isAppOfArity ``Prod.mk 4 then
    evalTactic (← `(tactic| dsimp only))
    return
  let call := if t.isAppOfArity ``Prod.fst 3 then t.appArg!.consumeMData.headBeta else t
  if call.isAppOfArity ``List.foldl 5 then
    if t.isAppOfArity ``Prod.fst 3 then
      evalTactic (← `(tactic| refine Grows.trans ?_ (Grows.foldl_pair _ ?_ _ _)))
    else
      evalTactic (← `(tactic| refine Grows.trans ?_ (Grows.foldl_st _ ?_ _ _)))
    return
  let some h := call.getAppFn.constName? | throwError "must_grows_peel: no call"
  unless growsPeelable.contains h do throwError "must_grows_peel: {h} is not peeled"
  let some x := call.getAppArgs[0]? | throwError "must_grows_peel: no argument"
  let xs ← Term.exprToSyntax x
  let lem := mkIdent (Name.mkStr `Delivery.Must.Grows h.getString!)
  evalTactic (← `(tactic| refine Grows.trans (b := $xs) ?_ ?_))
  evalTactic (← `(tactic| rotate_left))
  evalTactic (← `(tactic| apply $lem:ident))

/-- A body: peel where it is a call, enter a fold's step; else inline the `let`s, or split the
outermost `if` or `match`. -/
macro "must_grows_body" : tactic =>
  `(tactic| repeat' (first | must_grows_peel | (intro _ _) | dsimp only | split))

section
variable (st : St)

theorem Grows.cancel (id : Core.EffectID) : Grows st (st.cancel id).1 := by unfold St.cancel; must_grows_body
theorem Grows.unneed (n : Notice) : Grows st (st.unneed n) := by unfold St.unneed; must_grows_body
theorem Grows.openDeliver (a id : String) : Grows st (st.openDeliver a id) := by
  unfold St.openDeliver; must_grows_body
theorem Grows.dropWithdrawn (k : Int64) : Grows st (st.dropWithdrawn k).1 := by
  unfold St.dropWithdrawn; must_grows_body
theorem Grows.requeued (k : Int64) : Grows st (st.requeued k) := by unfold St.requeued; must_grows_body
theorem Grows.requeueOrDrop (k : Int64) : Grows st (st.requeueOrDrop k) := by
  unfold St.requeueOrDrop; must_grows_body
theorem Grows.chargePrompt (a : String) : Grows st (st.chargePrompt a) := by
  unfold St.chargePrompt; must_grows_body
theorem Grows.entry (a role : String) (f : RoleEntry → RoleEntry) : Grows st (st.entry a role f) := by
  unfold St.entry; must_grows_body
theorem Grows.resultError (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time) :
    Grows st (st.resultError u ev cls now) := by
  unfold St.resultError; must_grows_body
theorem Grows.ask (a : String) : Grows st (st.ask a).1 := by unfold St.ask; must_grows_body
theorem Grows.relaunchRecord (a : String) : Grows st (st.relaunchRecord a).1 := by
  unfold St.relaunchRecord; must_grows_body
theorem Grows.send (a : String) : Grows st (st.send a).1 := by unfold St.send; must_grows_body
theorem Grows.voidPublishing (i : Nat) (n : Notice) : Grows st (st.voidPublishing i n).1 := by
  unfold St.voidPublishing; must_grows_body
theorem Grows.noticeRoute (i : Nat) (n : Notice) : Grows st (st.noticeRoute i n).1 := by
  unfold St.noticeRoute; must_grows_body
theorem Grows.noticeVoid (i : Nat) : Grows st (st.noticeVoid i).1 := by unfold St.noticeVoid; must_grows_body
theorem Grows.noticeSend (i : Nat) : Grows st (st.noticeSend i).1 := by unfold St.noticeSend; must_grows_body
theorem Grows.dispatchNotice (i : Nat) : Grows st (st.dispatchNotice i).1 := by
  unfold St.dispatchNotice; must_grows_body
theorem Grows.roundSessions (ch : Bool) : Grows st (st.roundSessions ch).1 := by
  unfold St.roundSessions; must_grows_body
theorem Grows.roundNotices (ch : Bool) : Grows st (st.roundNotices ch).1 := by
  unfold St.roundNotices; must_grows_body
theorem Grows.round : Grows st st.round.1 := by unfold St.round; must_grows_body

end

theorem Grows.dispatchN : ∀ (n : Nat) (st : St), Grows st (dispatchN n st)
  | 0, _ => Grows.refl _
  | n + 1, st => by
    unfold Delivery.dispatchN; dsimp only; split
    · exact (Grows.round st).trans (Grows.dispatchN n _)
    · exact Grows.round st

theorem Grows.tellWork (st : St) : Grows st st.tellWork := by unfold St.tellWork; must_grows_body
theorem Grows.updateAlarm (st : St) : Grows st st.updateAlarm := by unfold St.updateAlarm; must_grows_body

/-- The step's effects are its row's, on the expired state, followed by those the dispatch, the work
told and the alarm append. -/
theorem step_after_apply (l : Limits) (s : State) (e : Event) :
    ∃ new, (step l s e).2 = ((St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e).effects ++ new := by
  obtain ⟨st', hst, new, hnew⟩ : ∃ st' : St, step l s e = (st'.s, st'.effects) ∧
      Grows ((St.expire ⟨l, { s with now := max s.now e.at }, []⟩).apply e) st' :=
    ⟨_, rfl, (Grows.dispatchN _ _).trans ((Grows.tellWork _).trans (Grows.updateAlarm _))⟩
  exact ⟨new, by rw [hst]; exact hnew⟩

section
variable {Q : Effect → Prop} (st : St)

theorem St.exists_removeTask (k : Int64) (h : ∃ x ∈ st.effects, Q x) : ∃ x ∈ (st.removeTask k).effects, Q x :=
  (Grows.removeTask st k).exists h
theorem St.exists_removeNotice (id : String) (h : ∃ x ∈ st.effects, Q x) :
    ∃ x ∈ (st.removeNotice id).effects, Q x := (Grows.removeNotice st id).exists h
theorem St.exists_onTask (k : Int64) (f : Task → Task) (h : ∃ x ∈ st.effects, Q x) :
    ∃ x ∈ (st.onTask k f).effects, Q x := (Grows.onTask st k f).exists h
theorem St.exists_onSession (a : String) (f : Session → Session) (h : ∃ x ∈ st.effects, Q x) :
    ∃ x ∈ (st.onSession a f).effects, Q x := (Grows.onSession st a f).exists h
theorem St.exists_emit (y : Effect) (h : ∃ x ∈ st.effects, Q x) : ∃ x ∈ (st.emit y).effects, Q x :=
  (Grows.emit st y).exists h
theorem St.exists_cancel (id : Core.EffectID) (h : ∃ x ∈ st.effects, Q x) : ∃ x ∈ (st.cancel id).1.effects, Q x :=
  (Grows.cancel st id).exists h
theorem St.exists_entry (a role : String) (f : RoleEntry → RoleEntry) (h : ∃ x ∈ st.effects, Q x) :
    ∃ x ∈ (st.entry a role f).effects, Q x := (Grows.entry st a role f).exists h
theorem St.exists_resultError (u : Task) (ev : PromptResult) (cls : ResultClass) (now : Core.Time)
    (h : ∃ x ∈ st.effects, Q x) : ∃ x ∈ (st.resultError u ev cls now).effects, Q x :=
  (Grows.resultError st u ev cls now).exists h

end

theorem exists_mem_append_left {Q : Effect → Prop} {a : List Effect} (b : List Effect) (h : ∃ x ∈ a, Q x) :
    ∃ x ∈ a ++ b, Q x := by
  obtain ⟨x, hx, hq⟩ := h; exact ⟨x, List.mem_append_left _ hx, hq⟩

/-- Reduces a goal `∃ x ∈ (f a …).effects, Q x`, for a call `f` that only appends effects, to the same
goal on `a`, splitting each `if` and `match` on the way. -/
macro "must_grow" : tactic => `(tactic| repeat' (first
  | refine St.exists_removeTask _ _ ?_
  | refine St.exists_removeNotice _ _ ?_
  | refine St.exists_onTask _ _ _ ?_
  | refine St.exists_onSession _ _ _ ?_
  | refine St.exists_emit _ _ ?_
  | refine St.exists_cancel _ _ ?_
  | refine St.exists_entry _ _ _ _ ?_
  | refine St.exists_resultError _ _ _ _ _ ?_
  | split))

theorem St.observe_owed (st : St) (a : String) (obs : Obs) : (st.observe a obs).1.s.owed = st.s.owed := by
  unfold St.observe; split <;> rfl

theorem St.takePending_owed (st : St) (id : Core.EffectID) : (st.takePending id).1.s.owed = st.s.owed := by
  unfold St.takePending; split <;> rfl

theorem St.unneed_owed (st : St) (n : Notice) : (st.unneed n).s.owed = st.s.owed := by
  unfold St.unneed; split <;> rfl

theorem St.onTask_owed (st : St) (k : Int64) (f : Task → Task) : (st.onTask k f).s.owed = st.s.owed := rfl

theorem St.onSession_owed (st : St) (a : String) (f : Session → Session) :
    (st.onSession a f).s.owed = st.s.owed := rfl

/-! ## The Close and the Moot of an obligation -/

theorem St.endOwed_emits {st : St} {p : Owed → Bool} {mk : Owed → Effect} {o : Owed} {P : Effect → Prop}
    (ho : o ∈ st.s.owed) (hp : p o = true) (hP : ∀ n, P { mk o with id := n }) :
    ∃ x ∈ (st.endOwed p mk).effects, P x := by
  unfold St.endOwed
  dsimp only
  let F := fun (st : St) (o : Owed) => if p o then st.emit (mk o) else st
  suffices h : ∀ (L : List Owed) (st0 : St), (∀ x ∈ st0.effects, x ∈ (L.foldl F st0).effects) ∧
      (o ∈ L → ∃ n, { mk o with id := n } ∈ (L.foldl F st0).effects) by
    obtain ⟨n, hn⟩ := (h st.s.owed st).2 ho
    exact ⟨_, hn, hP n⟩
  intro L
  induction L with
  | nil => intro st0; exact ⟨fun x hx => hx, fun h => by simp at h⟩
  | cons a as ih =>
    intro st0
    have hstep : ∀ x ∈ st0.effects, x ∈ (F st0 a).effects := by
      intro x hx
      simp only [F]
      split
      · exact List.mem_append_left _ hx
      · exact hx
    refine ⟨fun x hx => (ih _).1 x (hstep x hx), fun hm => ?_⟩
    rcases List.mem_cons.1 hm with rfl | hm
    · refine ⟨st0.s.lastEffect + 1, (ih _).1 _ ?_⟩
      simp only [F, hp, ↓reduceIte]
      exact List.mem_append_right _ (List.mem_singleton_self _)
    · exact (ih _).2 hm

theorem St.closeCarried_closes (st : St) (u : Task) (o : Owed) (ho : o ∈ st.s.owed) (hp : carriedBy u o = true) :
    ∃ x ∈ (st.closeCarried u "started").effects,
      x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  unfold St.closeCarried
  exact St.endOwed_emits ho hp fun _ => ⟨rfl, rfl⟩

theorem St.mootCarried_moots (st : St) (u : Task) (by_ : String) (o : Owed) (ho : o ∈ st.s.owed)
    (hp : carriedBy u o = true) :
    ∃ x ∈ (st.mootCarried u by_).effects, x.kind = EffectMoot ∧ x.moot = ⟨o.kind, o.subject, o.episode, by_⟩ := by
  unfold St.mootCarried
  exact St.endOwed_emits ho hp fun _ => ⟨rfl, rfl⟩

theorem St.mootAgent_moots (st : St) (a by_ : String) (o : Owed) (ho : o ∈ st.s.owed) (hok : o.kind = KindDeliver)
    (r : Task) (hr : st.carrierTask o.carrier = some r) (hra : r.agent = a) :
    ∃ x ∈ (st.mootAgent a by_).effects, x.kind = EffectMoot ∧ x.moot = ⟨o.kind, o.subject, o.episode, by_⟩ := by
  unfold St.mootAgent
  dsimp only
  refine St.endOwed_emits ho ?_ fun _ => ⟨rfl, rfl⟩
  simp [hok, hr, hra]

/-! ## The rows of the work outcomes -/

/-- The tasks hold one numbered `k`, and each task numbered `k` carries `o`. -/
def Carry (o : Owed) (k : Int64) (xs : List Task) : Prop :=
  (∃ t ∈ xs, t.seq = k) ∧ ∀ t ∈ xs, t.seq = k → carriedBy t o = true

theorem Carry.modifyFirst {o : Owed} {k : Int64} {xs : List Task} (h : Carry o k xs) (p : Task → Bool)
    (f : Task → Task) (hf : ∀ v, (f v).seq = v.seq ∧ (f v).agent = v.agent ∧ (f v).id = v.id) :
    Carry o k (modifyFirst p f xs) := by
  obtain ⟨⟨t, ht, hk⟩, hc⟩ := h
  refine ⟨?_, fun t' ht' hk' => ?_⟩
  · rcases mem_modifyFirst_image p f xs ht with h | h
    · exact ⟨t, h, hk⟩
    · exact ⟨f t, h, (hf t).1.trans hk⟩
  · rcases mem_modifyFirst_cases p f xs ht' with h | ⟨y, hy, rfl⟩
    · exact hc t' h hk'
    · have := hc y hy ((hf y).1.symm.trans hk')
      unfold carriedBy at this ⊢
      rw [(hf y).2.1, (hf y).2.2]
      exact this

theorem St.observe_tasks (st : St) (a : String) (obs : Obs) : (st.observe a obs).1.s.tasks = st.s.tasks := by
  unfold St.observe; split <;> rfl

theorem St.takePending_tasks (st : St) (id : Core.EffectID) : (st.takePending id).1.s.tasks = st.s.tasks := by
  unfold St.takePending; split <;> rfl

theorem St.onSession_tasks (st : St) (a : String) (f : Session → Session) :
    (st.onSession a f).s.tasks = st.s.tasks := rfl

theorem St.onTask_tasks (st : St) (k : Int64) (f : Task → Task) :
    (st.onTask k f).s.tasks = modifyFirst (·.seq == k) f st.s.tasks := rfl

theorem St.takePending_of (st : St) (id : Core.EffectID) (h : st.s.pending.any (·.id == id) = true) :
    st.takePending id = (st.setPending (removeFirst (·.id == id) st.s.pending), true) := by
  unfold St.takePending; simp only [h, ↓reduceIte]

theorem St.observe_of_newer (st : St) (a : String) (obs : Obs) (h : obsAfter obs (st.sess a).seen = true) :
    st.observe a obs = (st.onSession a fun x => { x with seen := obs }, true) := by
  unfold St.observe; simp only [h, ↓reduceIte]

theorem St.confirm_closes (st : St) (k : Int64) (o : Owed) (ho : o ∈ st.s.owed) (hc : Carry o k st.s.tasks) :
    ∃ x ∈ (st.confirm k).effects, x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  obtain ⟨⟨t0, ht0, hk0⟩, hcar⟩ := hc
  unfold St.confirm
  split
  · rename_i hn
    unfold St.taskBySeq at hn
    rw [List.find?_eq_none] at hn
    exact absurd (by simp [hk0]) (hn t0 ht0)
  · rename_i t ht
    have htk : t.seq = k := by simpa using List.find?_some ht
    dsimp only
    must_grow
    all_goals exact St.closeCarried_closes st t o ho (hcar t (List.mem_of_find?_eq_some ht) htk)

theorem St.resultOutcome_closes (st : St) (w : Task) (ev : PromptResult) (newer : Bool) (o : Owed)
    (hi : ev.agentInvoked = true) (ho : o ∈ st.s.owed) (hc : Carry o w.seq st.s.tasks) :
    ∃ x ∈ (st.resultOutcome w ev newer).effects,
      x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  have hcls : resultClass ev ≠ ResultClass.busy ∧ resultClass ev ≠ ResultClass.noTurn := by
    unfold resultClass
    simp only [hi, Bool.not_true, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    split
    · exact ⟨by decide, by decide⟩
    · split <;> exact ⟨by decide, by decide⟩
  unfold St.resultOutcome
  dsimp only
  split
  · must_grow
    all_goals exact St.confirm_closes st w.seq o ho hc
  · rename_i h; exact absurd h hcls.1
  · rename_i h; exact absurd h hcls.2
  · must_grow
    all_goals exact St.confirm_closes st w.seq o ho hc

theorem St.promptResult_closes (st : St) (ev : PromptResult) (o : Owed) (w : Task)
    (hw : st.taskOfID ev.agent ev.task = some w) (hf : staleResult w ev.launch ev.send = false)
    (hi : ev.agentInvoked = true) (ho : o ∈ st.s.owed) (hc : Carry o w.seq st.s.tasks) :
    ∃ x ∈ (st.promptResult ev).effects,
      x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  unfold St.promptResult
  rw [hw]
  dsimp only
  simp only [hf, Bool.false_eq_true, ↓reduceIte]
  refine St.resultOutcome_closes _ w ev _ o hi ?_ ?_
  · (repeat' split) <;>
      simp only [St.observe_owed, St.onSession_owed, St.onTask_owed, St.takePending_owed] <;> exact ho
  · (repeat' split) <;> simp only [St.observe_tasks, St.onSession_tasks, St.onTask_tasks, St.takePending_tasks] <;>
      refine Carry.modifyFirst hc _ _ ?_ <;> intro v <;> exact ⟨rfl, rfl, rfl⟩

theorem St.turnStarted_closes (st : St) (ev : Turn) (o : Owed) (x0 : Session)
    (hs : st.session ev.agent = some x0) (hl : x0.launch = ev.launch) (hr : ev.replay = false)
    (hup : x0.up = true) (hseen : obsAfter ev.obs x0.seen = true) (ho : o ∈ st.s.owed)
    (hex : ∃ t ∈ st.s.tasks, (t.agent == ev.agent && (t.phase == TaskPrompting || t.phase == TaskAccepted) &&
      t.inv.id != 0 && t.inv.launch == ev.launch) = true)
    (hall : ∀ t ∈ st.s.tasks, (t.agent == ev.agent && (t.phase == TaskPrompting || t.phase == TaskAccepted) &&
      t.inv.id != 0 && t.inv.launch == ev.launch) = true → t.inv.accepted = true ∧ Carry o t.seq st.s.tasks) :
    ∃ x ∈ (st.turnStarted ev).effects,
      x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  have hsess : st.sess ev.agent = x0 := by unfold St.sess; rw [hs]; rfl
  unfold St.turnStarted
  rw [hs]
  dsimp only
  rw [St.observe_of_newer st ev.agent ev.obs (by rw [hsess]; exact hseen)]
  simp only [hl, hr, hup, bne_self_eq_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · rename_i hn
    obtain ⟨t, ht, hq⟩ := hex
    rw [List.find?_eq_none] at hn
    exact absurd hq (hn t ht)
  · rename_i t ht
    have ht' : st.s.tasks.find? (fun t => t.agent == ev.agent &&
        (t.phase == TaskPrompting || t.phase == TaskAccepted) && t.inv.id != 0 && t.inv.launch == ev.launch) =
        some t := ht
    have hq := List.find?_some ht'
    obtain ⟨hacc, hc⟩ := hall t (List.mem_of_find?_eq_some ht') hq
    simp only [hacc, ↓reduceIte]
    refine St.confirm_closes _ t.seq o ho ?_
    refine Carry.modifyFirst hc _ _ ?_
    intro v; exact ⟨rfl, rfl, rfl⟩

theorem St.answerOutcome_closes (st : St) (u : Task) (ev : PromptAnswer) (newer : Bool) (o : Owed)
    (hacc : ev.outcome = AnswerAccepted) (hph : u.phase = TaskPrompting) (hsaw : u.inv.sawStart = true)
    (ho : o ∈ st.s.owed) (hc : Carry o u.seq st.s.tasks) :
    ∃ x ∈ (st.answerOutcome u ev newer).effects,
      x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  unfold St.answerOutcome
  simp only [hacc, hph, hsaw, beq_self_eq_true, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
  refine St.confirm_closes _ u.seq o ho ?_
  refine Carry.modifyFirst ?_ _ _ ?_
  · refine Carry.modifyFirst hc _ _ ?_
    intro v; exact ⟨rfl, rfl, rfl⟩
  · intro v; exact ⟨rfl, rfl, rfl⟩

theorem St.promptAnswer_closes (st : St) (ev : PromptAnswer) (o : Owed) (u : Task)
    (hp : st.s.pending.any (·.id == ev.effect) = true) (hu : st.taskByEffect ev.effect = some u)
    (hacc : ev.outcome = AnswerAccepted) (hph : u.phase = TaskPrompting) (hsaw : u.inv.sawStart = true)
    (ho : o ∈ st.s.owed) (hc : Carry o u.seq st.s.tasks) :
    ∃ x ∈ (st.promptAnswer ev).effects,
      x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  unfold St.promptAnswer
  rw [St.takePending_of st ev.effect hp]
  dsimp only
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · rename_i hn
    have h : st.taskByEffect ev.effect = none := hn
    rw [hu] at h; exact absurd h (by simp)
  · rename_i w hw
    have h : st.taskByEffect ev.effect = some w := hw
    rw [hu] at h
    obtain rfl := Option.some.inj h
    refine St.answerOutcome_closes _ _ ev _ o hacc hph hsaw ?_ ?_
    · rw [St.observe_owed]; exact ho
    · rw [St.observe_tasks]
      refine Carry.modifyFirst hc _ _ ?_
      intro v; exact ⟨rfl, rfl, rfl⟩

/-! ## The rows of the withdrawing events -/

theorem St.taskWithdrawn_moots (st : St) (w : Withdrawn) (o : Owed) (t : Task)
    (ht : st.taskOfID w.agent w.id = some t) (ho : o ∈ st.s.owed) (hp : carriedBy t o = true) :
    ∃ x ∈ (st.taskWithdrawn w).effects,
      x.kind = EffectMoot ∧ x.moot = ⟨o.kind, o.subject, o.episode, Core.TaskWithdrawn⟩ := by
  unfold St.taskWithdrawn
  rw [ht]
  dsimp only
  must_grow
  all_goals exact St.mootCarried_moots _ t _ o ho hp

theorem St.noticeWithdrawn_moots (st : St) (w : Withdrawn) (o : Owed) (n : Notice)
    (hn : st.noticeOf w.id = some n) (ho : o ∈ st.s.owed) (hp : noticeWait n o = true) :
    ∃ x ∈ (st.noticeWithdrawn w).effects,
      x.kind = EffectMoot ∧ x.moot = ⟨o.kind, o.subject, o.episode, Core.TaskWithdrawn⟩ := by
  unfold St.noticeWithdrawn
  rw [hn]
  dsimp only
  must_grow
  all_goals exact St.endOwed_emits (o := o) (by rw [St.unneed_owed]; exact ho) hp fun _ => ⟨rfl, rfl⟩

theorem St.facts_moots (st : St) (ev : AgentFacts) (o : Owed) (x0 : Session)
    (hs : st.session ev.agent = some x0) (hkn : x0.known = true) (hwas : x0.facts.blocked = "")
    (hbl : ev.facts.blocked ≠ "") (ho : o ∈ st.s.owed) (hok : o.kind = KindDeliver)
    (hex : ∃ t ∈ st.s.tasks, deliverSubject t.agent t.id = o.carrier)
    (hall : ∀ t ∈ st.s.tasks, deliverSubject t.agent t.id = o.carrier → t.agent = ev.agent) :
    ∃ x ∈ (st.facts ev).effects, x.kind = EffectMoot ∧
      x.moot = ⟨o.kind, o.subject, o.episode, blockWithdrawal ev.facts.blocked⟩ := by
  have hens : st.ensureSession ev.agent = st := by
    unfold St.ensureSession; simp [hs]
  have hsess : st.sess ev.agent = x0 := by unfold St.sess; rw [hs]; rfl
  obtain ⟨r, hr⟩ : ∃ r, st.carrierTask o.carrier = some r := by
    apply Option.isSome_iff_exists.1
    unfold St.carrierTask
    rw [List.find?_isSome]
    obtain ⟨t, ht, htc⟩ := hex
    exact ⟨t, ht, by simp [htc]⟩
  have hra : r.agent = ev.agent :=
    hall r (List.mem_of_find?_eq_some hr) (by simpa using List.find?_some hr)
  unfold St.facts
  dsimp only
  rw [hens, hsess, hkn, hwas]
  have hb : (ev.facts.blocked != "") = true := by simpa using hbl
  simp only [hb, beq_self_eq_true, Bool.and_self, ↓reduceIte]
  exact St.mootAgent_moots _ _ _ o ho hok r hr hra

theorem St.rendered_moots (st : St) (ev : Rendered) (o : Owed) (u : Task)
    (hp : st.s.pending.any (·.id == ev.effect) = true) (hu : st.taskByEffect ev.effect = some u)
    (hn : ev.nothing = true) (ho : o ∈ st.s.owed) (hc : carriedBy u o = true) :
    ∃ x ∈ (st.rendered ev).effects,
      x.kind = EffectMoot ∧ x.moot = ⟨o.kind, o.subject, o.episode, Core.NothingToTell⟩ := by
  unfold St.rendered
  rw [St.takePending_of st ev.effect hp]
  dsimp only
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · rename_i hnone
    have h : st.taskByEffect ev.effect = none := hnone
    rw [hu] at h; exact absurd h (by simp)
  · rename_i w hw
    have h : st.taskByEffect ev.effect = some w := hw
    rw [hu] at h
    obtain rfl := Option.some.inj h
    simp only [hn, ↓reduceIte]
    must_grow
    all_goals exact St.mootCarried_moots _ _ _ o ho hc

/-! ## The row of each event -/

theorem apply_promptResult (st : St) (e : Event) (hk : e.kind = EventPromptResult) :
    st.apply e = st.promptResult e.promptResult := by
  unfold St.apply; simp +decide [hk]

theorem apply_turnStarted (st : St) (e : Event) (hk : e.kind = EventTurnStarted) :
    st.apply e = st.turnStarted e.turn := by
  unfold St.apply; simp +decide [hk]

theorem apply_promptAnswer (st : St) (e : Event) (hk : e.kind = EventPromptAnswer) :
    st.apply e = st.promptAnswer e.promptAnswer := by
  unfold St.apply; simp +decide [hk]

theorem apply_taskWithdrawn (st : St) (e : Event) (hk : e.kind = EventTaskWithdrawn) :
    st.apply e = st.taskWithdrawn e.withdrawn := by
  unfold St.apply; simp +decide [hk]

theorem apply_noticeWithdrawn (st : St) (e : Event) (hk : e.kind = EventNoticeWithdrawn) :
    st.apply e = st.noticeWithdrawn e.withdrawn := by
  unfold St.apply; simp +decide [hk]

theorem apply_facts (st : St) (e : Event) (hk : e.kind = EventFacts) : st.apply e = st.facts e.facts := by
  unfold St.apply; simp +decide [hk]

theorem apply_rendered (st : St) (e : Event) (hk : e.kind = EventRendered) :
    st.apply e = st.rendered e.rendered := by
  unfold St.apply; simp +decide [hk]

theorem State.find_sessOf (s : State) (a : String) (h : (s.sessOf a).up = true ∨ (s.sessOf a).known = true) :
    s.sessions.find? (·.agent == a) = some (s.sessOf a) := by
  unfold State.sessOf at h ⊢
  cases hx : s.sessions.find? (·.agent == a) with
  | none => rw [hx] at h; exact absurd h (by decide)
  | some y => rfl

theorem find_of_keys {xs ys : List Session} {a : String}
    (hk : (ys.find? (·.agent == a)).map sKey = (xs.find? (·.agent == a)).map sKey) {y : Session}
    (hy : xs.find? (·.agent == a) = some y) : ∃ x, ys.find? (·.agent == a) = some x ∧ sKey x = sKey y := by
  rw [hy] at hk
  cases hx : ys.find? (·.agent == a) with
  | none => rw [hx] at hk; simp at hk
  | some x => rw [hx] at hk; exact ⟨x, rfl, by simpa using hk⟩

end Must

open Must

/-- `delivery_close_at_outcome`'s must-clause: a work outcome of a task closes, as started, every
deliver obligation the task carries. `confirm` finds its task by number, so the tasks' numbers must
be distinct for that lookup to find the task the outcome names. -/
theorem closes_at_work_outcome (l : Limits) (s : State) (e : Event) (hN : (s.tasks.map (·.seq)).Nodup) :
    ∀ u ∈ s.tasks, WorkOutcome s e u → ∀ o ∈ s.owed, o.kind = KindDeliver →
      o.carrier = deliverSubject u.agent u.id →
        ∃ x ∈ (step l s e).2, x.kind = EffectClose ∧ x.close = ⟨o.kind, o.subject, o.episode, "started"⟩ := by
  intro u hu hwo o ho hok hoc
  obtain ⟨new, hstep⟩ := step_after_apply l s e
  rw [hstep]
  refine exists_mem_append_left new ?_
  obtain ⟨hK, hfrom⟩ := St.expire_keeps (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  have hN1 := St.expire_nodup (⟨l, { s with now := max s.now e.at }, []⟩ : St) hN
  have hsurv := St.expire_survives (⟨l, { s with now := max s.now e.at }, []⟩ : St) u
  have hfix := St.expire_fixed (⟨l, { s with now := max s.now e.at }, []⟩ : St) u hN hu
  generalize St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St) = st1 at hK hfrom hN1 hsurv hfix ⊢
  have ho1 : o ∈ st1.s.owed := hK.2.1 o ho
  have hcar : ∀ t ∈ st1.s.tasks, t.seq = u.seq → carriedBy t o = true := by
    intro t ht hts
    obtain ⟨v, hv, hvt⟩ := hfrom t ht
    have hvu : v = u := eq_of_mem_of_nodup_map (·.seq) hN hv hu (hvt.1.symm.trans hts)
    subst hvu
    simp [carriedBy, hok, hoc, hvt.2.1, hvt.2.2.1]
  rcases hwo with ⟨hk, hai, hag, hid, hwd, huniq, hinv, hla, hs1, hs2⟩ |
      ⟨hk, hrep, hag, hup, hla, hseen, hph, hacc, hinv, hil, hdb, hdue, honly⟩ |
      ⟨hk, hacc, hef, ⟨p, hp, hpid⟩, hph, hsaw, hdb, honly⟩
  · rw [apply_promptResult _ _ hk]
    obtain ⟨t, ht, hts⟩ := hsurv hwd ⟨u, hu, Same.refl u⟩
    obtain ⟨w, hwf⟩ : ∃ w, st1.taskOfID e.promptResult.agent e.promptResult.task = some w := by
      apply Option.isSome_iff_exists.1
      unfold St.taskOfID
      rw [List.find?_isSome]
      exact ⟨t, ht, by simp [hts.2.1, hts.2.2.1, hag, hid]⟩
    have hwm : w ∈ st1.s.tasks := List.mem_of_find?_eq_some hwf
    have hwp : w.agent = e.promptResult.agent ∧ w.id = e.promptResult.task := by
      simpa using List.find?_some hwf
    obtain ⟨v, hv, hvw⟩ := hfrom w hwm
    have hvu : v = u := huniq v hv (hvw.2.1.symm.trans (hwp.1.trans hag.symm))
      (hvw.2.2.1.symm.trans (hwp.2.trans hid.symm))
    subst v
    refine St.promptResult_closes st1 _ o w hwf ?_ hai ho1 ⟨⟨w, hwm, rfl⟩, fun t ht h => hcar t ht (h.trans hvw.1)⟩
    have h1 : ¬ e.promptResult.send < u.inv.id := Int64.not_lt.2 hs1
    have h2 : ¬ u.inv.lastSend < e.promptResult.send := Int64.not_lt.2 hs2
    unfold staleResult
    rw [hvw.2.2.2.1]
    simp [hla, hinv, h1, h2]
  · rw [apply_turnStarted _ _ hk]
    have hu1 : u ∈ st1.s.tasks := hfix (Or.inl hdue)
    obtain ⟨x0, hx0, hkey⟩ := find_of_keys (hK.2.2.2.2 u.agent) (State.find_sessOf s u.agent (Or.inl hup))
    simp only [sKey, Prod.mk.injEq] at hkey
    obtain ⟨-, -, hxup, hxla, hxseen⟩ := hkey
    rw [hag] at hx0
    refine St.turnStarted_closes st1 e.turn o x0 hx0 (hxla.trans hla) hrep (hxup.trans hup)
      (by rw [hxseen]; exact hseen) ho1 ⟨u, hu1, by simp [hag, hph, hinv, hil]⟩ ?_
    intro t ht hq
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true, bne_iff_ne, ne_eq] at hq
    obtain ⟨⟨⟨hta, htp⟩, -⟩, -⟩ := hq
    obtain ⟨v, hv, hvt⟩ := hfrom t ht
    have htq : t.phase ≠ TaskQueued := by rcases htp with h | h <;> rw [h] <;> decide
    have hvp : v.phase ≠ TaskQueued := by
      rcases hvt.2.2.2.2.2.2 with h | h
      · rw [← h]; exact htq
      · exact absurd h htq
    have hvu : v = u := honly v hv (hvt.2.1.symm.trans (hta.trans hag.symm)) hvp
    subst v
    exact ⟨by rw [hvt.2.2.2.1]; exact hacc, ⟨t, ht, rfl⟩, fun t' ht' h => hcar t' ht' (h.trans hvt.1)⟩
  · rw [apply_promptAnswer _ _ hk]
    have hu1 : u ∈ st1.s.tasks := hfix (Or.inr ⟨by rw [hph]; decide, by rw [hph]; decide, hdb⟩)
    have hpend : st1.s.pending.any (·.id == e.promptAnswer.effect) = true := by
      rw [hK.2.2.1, List.any_eq_true]
      exact ⟨p, hp, by simp [hpid]⟩
    have hfind : st1.taskByEffect e.promptAnswer.effect = some u := by
      obtain ⟨w, hw⟩ : ∃ w, st1.taskByEffect e.promptAnswer.effect = some w := by
        apply Option.isSome_iff_exists.1
        unfold St.taskByEffect
        rw [List.find?_isSome]
        exact ⟨u, hu1, by simp [hef]⟩
      have hwm : w ∈ st1.s.tasks := List.mem_of_find?_eq_some hw
      have hwe : w.effect = e.promptAnswer.effect := by simpa using List.find?_some hw
      obtain ⟨v, hv, hvw⟩ := hfrom w hwm
      have hvu : v = u := honly v hv (hvw.2.2.2.2.1.symm.trans (hwe.trans hef.symm))
      subst v
      rw [hw, eq_of_mem_of_nodup_map (·.seq) hN1 hwm hu1 hvw.1]
    exact St.promptAnswer_closes st1 _ o u hpend hfind hacc hph hsaw ho1 ⟨⟨u, hu1, rfl⟩, hcar⟩

/-- `delivery_moot_at_withdrawing`'s must-clause: a withdrawing event moots each obligation it
withdraws, by its word. -/
theorem moots_at_withdrawal (l : Limits) (s : State) (e : Event) :
    ∀ o ∈ s.owed, ∀ by_, Withdrawing s e o by_ →
      ∃ x ∈ (step l s e).2, x.kind = EffectMoot ∧ x.moot = ⟨o.kind, o.subject, o.episode, by_⟩ := by
  intro o ho by_ hwd
  obtain ⟨new, hstep⟩ := step_after_apply l s e
  rw [hstep]
  refine exists_mem_append_left new ?_
  obtain ⟨hK, hfrom⟩ := St.expire_keeps (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  have hsurv := St.expire_survives (⟨l, { s with now := max s.now e.at }, []⟩ : St)
  generalize St.expire (⟨l, { s with now := max s.now e.at }, []⟩ : St) = st1 at hK hfrom hsurv ⊢
  have ho1 : o ∈ st1.s.owed := hK.2.1 o ho
  rcases hwd with ⟨hk, hok, rfl, hcar, t0, ht0, hta, hti, htw⟩ |
      ⟨hk, hok, rfl, n, hn, hnid, hsub, huniq⟩ |
      ⟨hk, hbl, hkn, hwas, hok, rfl, ⟨t0, ht0, hta, htw, hcar⟩, honly⟩ |
      ⟨hk, hnot, hok, rfl, ⟨p, hp, hpid⟩, t0, ht0, hte, htw, hcar, huniq⟩
  · rw [apply_taskWithdrawn _ _ hk]
    obtain ⟨t, ht, hts⟩ := hsurv t0 htw ⟨t0, ht0, Same.refl t0⟩
    obtain ⟨w, hwf⟩ : ∃ w, st1.taskOfID e.withdrawn.agent e.withdrawn.id = some w := by
      apply Option.isSome_iff_exists.1
      unfold St.taskOfID
      rw [List.find?_isSome]
      exact ⟨t, ht, by simp [hts.2.1, hts.2.2.1, hta, hti]⟩
    have hwp : w.agent = e.withdrawn.agent ∧ w.id = e.withdrawn.id := by
      simpa using List.find?_some hwf
    refine St.taskWithdrawn_moots st1 _ o w hwf ho1 ?_
    simp [carriedBy, hok, hcar, hwp.1, hwp.2]
  · rw [apply_noticeWithdrawn _ _ hk]
    have hfind : st1.noticeOf e.withdrawn.id = some n := by
      obtain ⟨m, hm⟩ : ∃ m, st1.noticeOf e.withdrawn.id = some m := by
        apply Option.isSome_iff_exists.1
        unfold St.noticeOf
        rw [hK.2.2.2.1, List.find?_isSome]
        exact ⟨n, hn, by simp [hnid]⟩
      have hmm : m ∈ st1.s.notices := List.mem_of_find?_eq_some hm
      rw [hK.2.2.2.1] at hmm
      have hmid : m.id = e.withdrawn.id := by simpa using List.find?_some hm
      rw [hm, huniq m hmm (hmid.trans hnid.symm)]
    refine St.noticeWithdrawn_moots st1 _ o n hfind ho1 ?_
    simp [noticeWait, hok, hsub]
  · rw [apply_facts _ _ hk]
    obtain ⟨x0, hx0, hkey⟩ :=
      find_of_keys (hK.2.2.2.2 e.facts.agent) (State.find_sessOf s e.facts.agent (Or.inr hkn))
    simp only [sKey, Prod.mk.injEq] at hkey
    obtain ⟨hxk, hxf, -, -, -⟩ := hkey
    obtain ⟨t, ht, hts⟩ := hsurv t0 htw ⟨t0, ht0, Same.refl t0⟩
    refine St.facts_moots st1 e.facts o x0 hx0 (hxk.trans hkn) (by rw [hxf]; exact hwas) hbl ho1 hok
      ⟨t, ht, by rw [hts.2.1, hts.2.2.1, hcar]⟩ ?_
    intro r hr hrc
    obtain ⟨v, hv, hvr⟩ := hfrom r hr
    rw [hvr.2.1]
    exact honly v hv (by rw [← hvr.2.1, ← hvr.2.2.1]; exact hrc)
  · rw [apply_rendered _ _ hk]
    have hpend : st1.s.pending.any (·.id == e.rendered.effect) = true := by
      rw [hK.2.2.1, List.any_eq_true]
      exact ⟨p, hp, by simp [hpid]⟩
    obtain ⟨t, ht, hts⟩ := hsurv t0 htw ⟨t0, ht0, Same.refl t0⟩
    obtain ⟨w, hwf⟩ : ∃ w, st1.taskByEffect e.rendered.effect = some w := by
      apply Option.isSome_iff_exists.1
      unfold St.taskByEffect
      rw [List.find?_isSome]
      exact ⟨t, ht, by simp [hts.2.2.2.2.1, hte]⟩
    have hwm : w ∈ st1.s.tasks := List.mem_of_find?_eq_some hwf
    have hwe : w.effect = e.rendered.effect := by simpa using List.find?_some hwf
    obtain ⟨v, hv, hvw⟩ := hfrom w hwm
    have hvt : v = t0 := huniq v hv (hvw.2.2.2.2.1.symm.trans (hwe.trans hte.symm))
    subst v
    refine St.rendered_moots st1 _ o w hpend hwf hnot ho1 ?_
    simp [carriedBy, hok, hcar, hvw.2.1, hvw.2.2.1]

/-- info: 'Delivery.closes_at_work_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closes_at_work_outcome
/-- info: 'Delivery.moots_at_withdrawal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moots_at_withdrawal

/-! ## The control: a step that ends nothing breaks both clauses on reachable sequences

The acceptance's `NoEnd` step and events (`Cores/Acceptance/Delivery/NoEnd.lean` on
`infra-6532/accept-join`): the copy's step with every Close and Moot removed satisfies every
statement that only permits a Close or a Moot. -/

namespace NoEnd

open Delivery.Witness Delivery.Faults.C5

def keep (x : Effect) : Bool := x.kind != EffectClose && x.kind != EffectMoot

def noEndOf : State × List Effect → State × List Effect
  | (s, fx) => (s, fx.filter keep)

def stepNoEnd : StepFn := fun l s e => noEndOf (step l s e)

def renderedT1 : Event :=
  { (default : Event) with kind := EventRendered, «at» := 2100, rendered := ⟨4, false, "d"⟩ }

def answerT1 : Event :=
  { (default : Event) with kind := EventPromptAnswer, «at» := 2200, promptAnswer := ⟨6, default, AnswerAccepted⟩ }

def startT1 : Event := turnStartedOf 2300 worker 1

/-- `T1` rendered and its prompt accepted: the next event is its turn's start. -/
def promptedT1 : List Event := oneTask ++ [renderedT1, answerT1]

instance (s : State) (e : Event) (u : Task) : Decidable (WorkOutcome s e u) := by
  unfold WorkOutcome; infer_instance

instance (s : State) (e : Event) (o : Owed) (by_ : Core.Withdrawal) : Decidable (Withdrawing s e o by_) := by
  unfold Withdrawing; infer_instance

end NoEnd

open Delivery.Witness Delivery.Faults.C5 NoEnd in
set_option maxRecDepth 100000 in
/-- At `T1`'s turn start after `promptedT1`, the start is a work outcome of `T1`, which carries its
deliver record, and `stepNoEnd` emits no Close: `closes_at_work_outcome`'s clause fails for it. -/
theorem noEnd_fails_must :
    let s := runOf stepNoEnd defaults default promptedT1
    (s.tasks.map (·.seq)).Nodup ∧
      ∃ u ∈ s.tasks, WorkOutcome s startT1 u ∧
        ∃ o ∈ s.owed, o.kind = KindDeliver ∧ o.carrier = deliverSubject u.agent u.id ∧
          ∀ x ∈ (stepNoEnd defaults s startT1).2, x.kind ≠ EffectClose := by
  decide +kernel

open Delivery.Witness Delivery.Faults.C5 NoEnd in
set_option maxRecDepth 100000 in
/-- At `T1`'s withdrawal after `oneTask`, the event withdraws `T1`'s deliver record, and `stepNoEnd`
emits no Moot: `moots_at_withdrawal`'s clause fails for it. -/
theorem noEnd_fails_must_at_withdrawal :
    let s := runOf stepNoEnd defaults default oneTask
    ∃ o ∈ s.owed, Withdrawing s withdrawT1 o Core.TaskWithdrawn ∧
      ∀ x ∈ (stepNoEnd defaults s withdrawT1).2, x.kind ≠ EffectMoot := by
  decide +kernel

/-- info: 'Delivery.noEnd_fails_must' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noEnd_fails_must
/-- info: 'Delivery.noEnd_fails_must_at_withdrawal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noEnd_fails_must_at_withdrawal

end Delivery
