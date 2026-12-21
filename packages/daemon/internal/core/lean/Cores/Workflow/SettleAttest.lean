import Cores.Workflow.ProofsAttest
import Cores.Workflow.Rows.EnterExact

namespace Workflow.SettleAttest

set_option linter.unusedSimpArgs false

theorem rowOf_filter (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = rowOf (rows.filter (·.task == id)) id p r
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : x.task = id
    · simp only [hx, beq_self_eq_true, ↓reduceIte, rowOf_cons, Bool.true_and]
      split
      · rfl
      · exact rowOf_filter id p r rows
    · have : (x.task == id) = false := by simpa using hx
      simp only [this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter id p r rows

theorem filter_set_of_false {α : Type} (p : α → Bool) {v : α} (hv : p v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i v).filter p = l.filter p
  | [], _, _ => rfl
  | a :: l, 0, h => by
    have ha : p a = false := h (by simp)
    simp [List.filter_cons, ha, hv]
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_of_false p hv l i fun hi => h (by simp; omega)]

theorem filter_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) :
    (putRow rows row).filter (·.task == id) = rows.filter (·.task == id) := by
  have hrow : (row.task == id) = false := by simpa using h
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hrow]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (fun x : Row => x.task == id) hrow rows i fun hi' => ?_
    have hk := (rowOrder_eq hc).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    simpa [hk] using hrow

theorem rowOf_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putRow rows row) id p r = rowOf rows id p r := by
  rw [rowOf_filter, filter_putRow_ne h, ← rowOf_filter]

theorem enteredRow_task (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.task = t.id := by
  have hk := @rowOf_key s.rows t.id t.«at» step.role
  unfold enteredRow
  generalize rowOf s.rows t.id t.«at» step.role = p at hk
  obtain ⟨found, kept⟩ := p
  dsimp only at hk ⊢
  have hbind : ∀ (x : Id ReviewRead) (f : ReviewRead → Id (Row × Bool)), (x >>= f) = f x := fun _ _ => rfl
  cases kept
  all_goals
    simp only [Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure, hbind]
    repeat' split
    all_goals first | rfl | exact (hk rfl).1


theorem mem_take_drop_of_ne {l : List AgentWaiter} {w : AgentWaiter} {i : Nat} (hw : w ∈ l)
    (hne : w ≠ l.getD i default) : w ∈ l.take i ++ l.drop (i + 1) := by
  by_cases hi : i < l.length
  · rw [← List.take_append_drop i l, List.drop_eq_getElem_cons hi] at hw
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at hne
    rcases List.mem_append.1 hw with h | h
    · exact List.mem_append_left _ h
    · rcases List.mem_cons.1 h with h | h
      · exact absurd h hne
      · exact List.mem_append_right _ h
  · rw [List.take_of_length_le (by omega), List.drop_of_length_le (by omega), List.append_nil]
    exact hw

/-- A withdrawal of waits (`mootAgentWaits`) keeps every wait it does not name. -/
theorem mootAgentWaits_keeps (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) (w : AgentWaiter)
    (hw : w ∈ st.s.agentWaiters) (hof : of w = false) : w ∈ (mootAgentWaits st of by_).s.agentWaiters := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant (β := Stepping × Nat) _ _ _ (fun p => w ∈ p.1.s.agentWaiters) hw ?_
  intro _ b hb
  split
  · exact hb
  · rename_i hc
    have hof' : of (b.1.s.agentWaiters.getD b.2 default) = true := by simpa using hc
    have hne : w ≠ b.1.s.agentWaiters.getD b.2 default := fun he => by
      rw [← he, hof] at hof'
      exact Bool.false_ne_true hof'
    split
    · exact mem_take_drop_of_ne hb hne
    · exact mem_take_drop_of_ne hb hne

/-- A member's entry of task `id` at place `q` keeps, from `a` to `b`: the effects, which it only appends to; every
other task's rows; every owed start but `id`'s at `q`, adding none of another task; and every held start but `id`'s
at `q`. Each part of a member's entry keeps it, but the put of the member's own held start in the agent queue
(`waitMember`), which `MemberWrites` reads. -/
structure MemberKeeps (id : String) (q : Int64) (a b : Stepping) : Prop where
  effects : ∃ m, b.effects = a.effects ++ m
  rows : ∀ x, x ≠ id → ∀ p r, rowOf b.s.rows x p r = rowOf a.s.rows x p r
  owedOut : ∀ o ∈ a.s.owed, (o.task ≠ id ∨ o.place ≠ q) → o ∈ b.s.owed
  owedIn : ∀ o ∈ b.s.owed, o.task ≠ id → o ∈ a.s.owed
  waiters : ∀ w ∈ a.s.agentWaiters, (w.task ≠ id ∨ w.place ≠ q) → w ∈ b.s.agentWaiters

theorem MemberKeeps.refl (id : String) (q : Int64) (a : Stepping) : MemberKeeps id q a a :=
  ⟨⟨[], (List.append_nil _).symm⟩, fun _ _ _ _ => rfl, fun _ h _ => h, fun _ h _ => h, fun _ h _ => h⟩

theorem MemberKeeps.of_eq {id : String} {q : Int64} {a b c : Stepping} (h : MemberKeeps id q a b)
    (he : ∃ m, c.effects = b.effects ++ m) (hr : c.s.rows = b.s.rows) (ho : c.s.owed = b.s.owed)
    (hw : c.s.agentWaiters = b.s.agentWaiters) : MemberKeeps id q a c := by
  obtain ⟨m0, h0⟩ := h.effects
  obtain ⟨m1, h1⟩ := he
  exact ⟨⟨m0 ++ m1, by rw [h1, h0, List.append_assoc]⟩, fun x hx p r => by rw [hr]; exact h.rows x hx p r,
    fun o ho' hn => by rw [ho]; exact h.owedOut o ho' hn, fun o ho' hn => h.owedIn o (by rw [← ho]; exact ho') hn,
    fun w hw' hn => by rw [hw]; exact h.waiters w hw' hn⟩

theorem MemberKeeps.emit {id : String} {q : Int64} {a b : Stepping} (e : Effect) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.emit b e).2 :=
  h.of_eq ⟨[_], rfl⟩ rfl rfl rfl

theorem MemberKeeps.tellEnded {id : String} {q : Int64} {a b : Stepping} (n : Notice) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · exact h.emit _
  · exact h

theorem MemberKeeps.owe {id : String} {q : Int64} {a b : Stepping} (kind : EffectKind) (o : Owe) (ho : o.task = id)
    (h : MemberKeeps id q a b) : MemberKeeps id q a (Workflow.owe b kind o) := by
  obtain ⟨m0, h0⟩ := h.effects
  rw [owe_eq]
  refine ⟨⟨m0 ++ owedEffects b.s kind (b.s.lastEffect + 1) o, ?_⟩, h.rows,
    fun o' ho' hn => List.mem_append_left _ (h.owedOut o' ho' hn), fun o' ho' hn => ?_, h.waiters⟩
  · show b.effects ++ owedEffects b.s kind (b.s.lastEffect + 1) o = _
    rw [h0, List.append_assoc]
  · rcases List.mem_append.1 ho' with ho' | ho'
    · exact h.owedIn o' ho' hn
    · rw [List.mem_singleton] at ho'
      subst ho'
      exact absurd ho hn

theorem MemberKeeps.mootOwed {id : String} {q : Int64} {a b : Stepping} (m : Owed → Bool) (by_ : Core.Withdrawal)
    (hm : ∀ o, m o = true → o.task = id ∧ o.place = q) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.mootOwed b m by_) := by
  obtain ⟨m0, h0⟩ := h.effects
  rw [mootOwed_eq]
  refine ⟨⟨m0 ++ emitted (mootOf b.s.issue by_) b.s.lastEffect (b.s.owed.filter m), ?_⟩, h.rows,
    fun o ho hn => List.mem_filter.2 ⟨h.owedOut o ho hn, ?_⟩,
    fun o ho hn => h.owedIn o (List.mem_filter.1 ho).1 hn, h.waiters⟩
  · show b.effects ++ emitted (mootOf b.s.issue by_) b.s.lastEffect (b.s.owed.filter m) = _
    rw [h0, List.append_assoc]
  · show (!m o) = true
    cases hmo : m o
    · rfl
    · obtain ⟨h1, h2⟩ := hm o hmo
      rcases hn with hn | hn
      · exact absurd h1 hn
      · exact absurd h2 hn

theorem MemberKeeps.rememberRunningAgent {id : String} {q : Int64} {a b : Stepping} (u : Task) (step : LineStep)
    (claim : String) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.rememberRunningAgent b u step claim) := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq b u step claim
  rw [hr]
  exact h.of_eq ⟨[], (List.append_nil _).symm⟩ rfl rfl rfl

theorem MemberKeeps.mootAgentMember {id : String} {q : Int64} {a b : Stepping} (by_ : Core.Withdrawal)
    (h : MemberKeeps id q a b) : MemberKeeps id q a (Workflow.mootAgentMember b id q by_) := by
  obtain ⟨ws, L, m, he⟩ := mootAgentMember_eq b id q by_
  have hk : ∀ w ∈ b.s.agentWaiters, (w.task ≠ id ∨ w.place ≠ q) →
      w ∈ (Workflow.mootAgentMember b id q by_).s.agentWaiters := fun w hw hn =>
    mootAgentWaits_keeps b _ by_ w hw (by rcases hn with hn | hn <;> simp [hn])
  rw [he] at hk ⊢
  obtain ⟨m0, h0⟩ := h.effects
  exact ⟨⟨m0 ++ m, by show b.effects ++ m = _; rw [h0, List.append_assoc]⟩, h.rows, h.owedOut, h.owedIn,
    fun w hw hn => hk w (h.waiters w hw hn) hn⟩

theorem MemberKeeps.updOn {id : String} {q : Int64} {a b : Stepping} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} (at' : Core.Time) (hr : s'.rows = b.s.rows) (ho : s'.owed = b.s.owed)
    (hw : s'.agentWaiters = b.s.agentWaiters) (h : MemberKeeps id q a b) :
    MemberKeeps id q a { s := s', effects := b.effects, «at» := at', group := g, carry := cy } :=
  h.of_eq ⟨[], (List.append_nil _).symm⟩ hr ho hw

theorem MemberKeeps.rowPut {id : String} {q : Int64} {a b : Stepping} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} {row : Row} (at' : Core.Time) (hr : s'.rows = putRow b.s.rows row)
    (ho : s'.owed = b.s.owed) (hw : s'.agentWaiters = b.s.agentWaiters) (ht : row.task = id)
    (h : MemberKeeps id q a b) :
    MemberKeeps id q a { s := s', effects := b.effects, «at» := at', group := g, carry := cy } :=
  ⟨h.effects,
    fun x hx p r => by
      show rowOf s'.rows x p r = _
      rw [hr, rowOf_putRow_ne (by rw [ht]; exact Ne.symm hx)]
      exact h.rows x hx p r,
    fun o ho' hn => by show o ∈ s'.owed; rw [ho]; exact h.owedOut o ho' hn,
    fun o ho' hn => h.owedIn o (by rw [← ho]; exact ho') hn,
    fun w hw' hn => by show w ∈ s'.agentWaiters; rw [hw]; exact h.waiters w hw' hn⟩

/-- The row an entry writes at its place (`rowsIf`), of the task `id`. -/
theorem MemberKeeps.rowsIf {id : String} {q : Int64} {a b : Stepping} (t : Task) (step : LineStep) (ht : t.id = id)
    (h : MemberKeeps id q a b) : MemberKeeps id q a (Rows.EnterExact.rowsIf b t step) := by
  unfold Rows.EnterExact.rowsIf
  split
  · exact ⟨h.effects,
      fun x hx p r => by
        show rowOf (putRow b.s.rows (enteredRow b.s t step).1) x p r = _
        rw [rowOf_putRow_ne (by rw [enteredRow_task, ht]; exact Ne.symm hx)]
        exact h.rows x hx p r,
      h.owedOut, h.owedIn, h.waiters⟩
  · exact h

open Lean Elab Tactic in
/-- Fails unless the goal is `MemberKeeps` of a `Stepping.mk` literal, so `MemberKeeps.updOn` is tried on a record
update alone (as `guard_literal_state` guards `WriteShape.updOn`). -/
elab "guard_member_literal" : tactic => do
  let goal := (← instantiateMVars (← getMainTarget)).consumeMData
  unless goal.isAppOfArity ``Workflow.SettleAttest.MemberKeeps 4 &&
      (goal.getArg! 3).isAppOfArity ``Workflow.Stepping.mk 5 do
    throwError "guard_member_literal: the state is not a `Stepping.mk` literal"

/-- Closes `MemberKeeps id q a p` where `p` is `base`'s stepping after the parts of a member's entry: emits,
notices, owes of `id`, withdrawals of `id`'s owed starts at `q` and of its held starts at `q`, the record of its
running agent, and record updates that keep the rows, or put a row of `id`, and keep the owed and held starts. -/
macro "member_keeps" base:term : tactic => `(tactic| repeat (first
  | with_reducible exact $base
  | with_reducible apply MemberKeeps.emit
  | with_reducible apply MemberKeeps.tellEnded
  | (with_reducible apply MemberKeeps.owe; rfl)
  | (with_reducible refine MemberKeeps.mootOwed _ _ (fun o ho => by
      simp only [Bool.and_eq_true, beq_iff_eq] at ho
      exact ⟨ho.1.1, ho.1.2⟩) ?_)
  | with_reducible apply MemberKeeps.rememberRunningAgent
  | with_reducible apply MemberKeeps.mootAgentMember
  | (guard_member_literal; with_reducible refine MemberKeeps.updOn _ rfl rfl rfl ?_)
  | (refine MemberKeeps.rowPut _ rfl rfl rfl (enteredRow_task _ _ _) ?_)
  | (refine MemberKeeps.rowsIf _ _ rfl ?_)))

/-- A member's entry of task `id` at place `q`, from `a` to `b`: as `MemberKeeps`, but a held start of `id` at
another place may give way to the member's own, held at `q`, where the agent queue's order (`put`: by since, task
and episode) equates the two; the member's own then has the episode of the start it replaced, the id of one of the
effects the entry appends. -/
structure MemberWrites (id : String) (q : Int64) (a b : Stepping) : Prop where
  effects : ∃ m, b.effects = a.effects ++ m
  rows : ∀ x, x ≠ id → ∀ p r, rowOf b.s.rows x p r = rowOf a.s.rows x p r
  owedOut : ∀ o ∈ a.s.owed, (o.task ≠ id ∨ o.place ≠ q) → o ∈ b.s.owed
  owedIn : ∀ o ∈ b.s.owed, o.task ≠ id → o ∈ a.s.owed
  others : ∀ w ∈ a.s.agentWaiters, w.task ≠ id → w ∈ b.s.agentWaiters
  own : ∀ w ∈ a.s.agentWaiters, w.task = id → w.place ≠ q → w ∈ b.s.agentWaiters ∨
    ∃ w' ∈ b.s.agentWaiters, w'.task = id ∧ w'.place = q ∧ w'.episode = w.episode ∧
      ∃ m, b.effects = a.effects ++ m ∧ ∃ f ∈ m, f.id = w'.episode

theorem MemberKeeps.writes {id : String} {q : Int64} {a b : Stepping} (h : MemberKeeps id q a b) :
    MemberWrites id q a b :=
  ⟨h.effects, h.rows, h.owedOut, h.owedIn, fun w hw hn => h.waiters w hw (Or.inl hn),
    fun w hw _ hp => Or.inl (h.waiters w hw (Or.inr hp))⟩

theorem MemberWrites.grow {id : String} {q : Int64} {a b c : Stepping} (h : MemberWrites id q a b)
    (he : ∃ m, c.effects = b.effects ++ m) (hr : c.s.rows = b.s.rows) (ho : c.s.owed = b.s.owed)
    (hw : c.s.agentWaiters = b.s.agentWaiters) : MemberWrites id q a c := by
  obtain ⟨m1, h1⟩ := he
  obtain ⟨m0, h0⟩ := h.effects
  refine ⟨⟨m0 ++ m1, by rw [h1, h0, List.append_assoc]⟩, fun x hx p r => by rw [hr]; exact h.rows x hx p r,
    fun o ho' hn => by rw [ho]; exact h.owedOut o ho' hn, fun o ho' hn => h.owedIn o (by rw [← ho]; exact ho') hn,
    fun w hw' hn => by rw [hw]; exact h.others w hw' hn, fun w hw' ht hp => ?_⟩
  rcases h.own w hw' ht hp with hk | ⟨w', hw'', e1, e2, e3, m, hm, f, hf, hfi⟩
  · exact Or.inl (by rw [hw]; exact hk)
  · exact Or.inr ⟨w', by rw [hw]; exact hw'', e1, e2, e3, m ++ m1, by rw [h1, hm, List.append_assoc], f,
      List.mem_append_left _ hf, hfi⟩

theorem MemberWrites.tellEnded {id : String} {q : Int64} {a b : Stepping} (n : Notice) (h : MemberWrites id q a b) :
    MemberWrites id q a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · exact h.grow ⟨[_], rfl⟩ rfl rfl rfl
  · exact h

/-- A member's wait (`waitMember`): its withdrawal of the member's own waits, then its `await_agent` and its open,
and its held start put in the agent queue, ordered by since, task and episode; the held start's episode is the
`await_agent`'s id. -/
theorem waitMember_lists (b : Stepping) (t : Task) (q : Int64) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ (w : AgentWaiter) (cmp : AgentWaiter → AgentWaiter → Ordering) (x y : Effect),
      (Workflow.waitMember b t q step start since).s.rows =
        (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).s.rows ∧
      (Workflow.waitMember b t q step start since).s.owed =
        (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).s.owed ∧
      (Workflow.waitMember b t q step start since).s.agentWaiters =
        put (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).s.agentWaiters w cmp ∧
      (Workflow.waitMember b t q step start since).effects =
        (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).effects ++ [x] ++ [y] ∧
      w.task = t.id ∧ w.place = q ∧ x.id = w.episode ∧ x.kind = EffectAwaitAgent ∧ x.owe.task = t.id ∧
      x.owe.place = q ∧ x.owe.reason = start.reason ∧
      ∀ z, cmp z w = .eq → z.since = w.since ∧ z.task = w.task ∧ z.episode = w.episode := by
  unfold Workflow.waitMember
  simp only [Id.run_pure]
  dsimp only [emit]
  refine ⟨_, _, _, _, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, ?_⟩
  intro z h
  simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at h
  exact h

theorem MemberWrites.waitMember {q : Int64} {a b : Stepping} (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (h : MemberKeeps t.id q a b) :
    MemberWrites t.id q a (Workflow.waitMember b t q step start since) := by
  have hm := MemberKeeps.mootAgentMember Core.EntrySuperseded h
  obtain ⟨w, cmp, x, y, hr, ho, hw, he, hwt, hwp, hxi, -, -, -, -, hc⟩ := waitMember_lists b t q step start since
  obtain ⟨m0, h0⟩ := hm.effects
  have hE : (Workflow.waitMember b t q step start since).effects = a.effects ++ (m0 ++ [x] ++ [y]) := by
    rw [he, h0]
    simp only [List.append_assoc]
  refine ⟨⟨_, hE⟩, fun x' hx p r => ?_, fun o ho' hn => ?_, fun o ho' hn => ?_, fun z hz hn => ?_,
    fun z hz hzt hzp => ?_⟩
  · rw [hr]; exact hm.rows x' hx p r
  · rw [ho]; exact hm.owedOut o ho' hn
  · rw [ho] at ho'; exact hm.owedIn o ho' hn
  · rw [hw]
    refine mem_put_of_mem (hm.waiters z hz (Or.inl hn)) fun hce => hn ?_
    rw [(hc z hce).2.1, hwt]
  · rw [hw]
    by_cases hce : cmp z w = .eq
    · obtain ⟨-, -, h3⟩ := hc z hce
      exact Or.inr ⟨w, mem_put_self _ _ _, hwt, hwp, h3.symm, _, hE, x, by simp, hxi⟩
    · exact Or.inl (mem_put_of_mem (hm.waiters z hz (Or.inr hzp)) hce)

set_option maxHeartbeats 1000000 in
/-- A member's entry, at a step place, of a member that stands in a group (`grouped_member`), as `enterMembers`
calls it: `MemberWrites` of its task at its place (`Rows.EnterExact.enterMember_cases`: its acceptance, its busy
block, or its ready entry, `enterReady_eq`). -/
theorem memberWrites_enterMember (b : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hp : isStepPlace t p = true) (hg : grouped { t with «at» := p } = true) :
    MemberWrites t.id p b (Workflow.enterMember b t p mb c reason told false default) := by
  have h := MemberKeeps.refl t.id p b
  have hm : (stepAt t p).1.phase ≠ Merging := (isStepPlace_eq_true hp).2.2
  rw [Rows.EnterExact.enterMember_cases]
  split
  · simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    exact MemberKeeps.writes (by member_keeps h)
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      simp only [memberView]
      exact MemberWrites.tellEnded _ (MemberWrites.waitMember _ _ _ _ (by member_keeps h))
    · rw [Rows.EnterExact.enterReady_eq _ _ _ _ _ _ _ _ hm]
      unfold Rows.EnterExact.readyTail
      simp only [memberView, hg, ↓reduceIte]
      split
      all_goals exact MemberKeeps.writes (by member_keeps h)


/-- info: 'Workflow.SettleAttest.memberWrites_enterMember' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms memberWrites_enterMember

end Workflow.SettleAttest
