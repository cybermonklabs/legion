import Cores.Workflow.C5
import Cores.Workflow.SignOffRest

/-!
# C5 at a run's end, over a whole `Settle`

The ordinary run-end pass (`endOverRuns_pass`) and a grouped entry can both stop a run. Each removes the owe for
the run it stops. If a later pass owes that run again, its own owe must follow the stop
(`AddsOwes`, `SettleRunEndOwes`). `Faults/ReleaseKeepsOwed.lean` refutes the clause with a release that puts the
withdrawn task back without an owe.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## A pass that owes a task only by an owe -/

private def EndsThenOwes (l : List Effect) (b : Stepping) : Prop :=
  ∀ (i : Nat) (g : Effect), l[i]? = some g → g.kind = EffectEndStep → g.step.result = ResultStopped →
    0 < g.step.entry → ∀ o ∈ b.s.owed, OwedForRun o g →
      ∃ j h, i < j ∧ l[j]? = some h ∧ OwedBy [h] o

private theorem noEndsThenOwes {l : List Effect} {b : Stepping} (h : ∀ f ∈ l, ¬ RunEndEffect f) :
    EndsThenOwes l b := by
  intro i g hg hk hr _ _ _ _
  exact (h g (List.mem_of_getElem? hg) (Or.inr ⟨hk, hr⟩)).elim

private theorem EndsThenOwes.append {l m : List Effect} {b c : Stepping}
    (hl : EndsThenOwes l b) (hm : EndsThenOwes m c)
    (ho : ∀ o ∈ c.s.owed, o ∈ b.s.owed ∨ OwedBy m o) : EndsThenOwes (l ++ m) c := by
  intro i g hg hk hr hp o hoc hfor
  by_cases hi : i < l.length
  · rw [List.getElem?_append_left hi] at hg
    rcases ho o hoc with hb | hb
    · obtain ⟨j, h, hj, hg', hn⟩ := hl i g hg hk hr hp o hb hfor
      exact ⟨j, h, hj, by rw [List.getElem?_append_left (List.getElem?_eq_some_iff.mp hg').1]; exact hg', hn⟩
    · obtain ⟨h, hh, rest⟩ := hb
      obtain ⟨j, hj⟩ := List.mem_iff_getElem?.mp hh
      refine ⟨l.length + j, h, by omega, ?_, ⟨h, List.mem_singleton_self _, rest⟩⟩
      rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left]
      exact hj
  · obtain ⟨k, rfl⟩ : ∃ k, i = l.length + k := ⟨i - l.length, by omega⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left] at hg
    obtain ⟨j, h, hj, hh, hn⟩ := hm k g hg hk hr hp o hoc hfor
    refine ⟨l.length + j, h, by omega, ?_, hn⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left]
    exact hh

private theorem EndsThenOwes.strip {l m : List Effect} {b : Stepping}
    (h : EndsThenOwes l b) (heq : l.map Workflow.strip = m.map Workflow.strip) : EndsThenOwes m b := by
  have read (i : Nat) : Option.map Workflow.strip l[i]? = Option.map Workflow.strip m[i]? := by
    simpa only [List.getElem?_map] using congrArg (fun xs : List Effect => xs[i]?) heq
  intro i g hg hk hr hp o ho hfor
  have hi := read i
  rw [hg] at hi
  cases hlg : l[i]? with
  | none => simp only [hlg, Option.map_none, Option.map_some, reduceCtorEq] at hi
  | some g' =>
    have he : Workflow.strip g' = Workflow.strip g := by
      simpa only [hlg, Option.map_some, Option.some.injEq] using hi
    have hk' : g'.kind = g.kind := by
      change (Workflow.strip g').kind = (Workflow.strip g).kind
      exact congrArg Effect.kind he
    have hstep : g'.step = g.step := by
      change (Workflow.strip g').step = (Workflow.strip g).step
      exact congrArg Effect.step he
    obtain ⟨j, f, hij, hf, hby⟩ := h i g' hlg (hk'.trans hk) (by rw [hstep]; exact hr)
      (by rw [hstep]; exact hp) o ho (by simpa only [OwedForRun, hstep] using hfor)
    have hj := read j
    rw [hf] at hj
    cases hmf : m[j]? with
    | none => simp only [hmf, Option.map_none, Option.map_some, reduceCtorEq] at hj
    | some f' =>
      have he : Workflow.strip f = Workflow.strip f' := by
        simpa only [hmf, Option.map_some, Option.some.injEq] using hj
      have hstrip : [f].map Workflow.strip = [f'].map Workflow.strip := congrArg (· :: []) he
      exact ⟨j, f', hij, hmf, OwedBy.strip hstrip hby⟩

/-- `b` appends `l` to `a`; each new owe is in `l`, and a positive-entry run stopped in `l` may be owed in `b` only
by an owe later in `l`. Group entry retires its old runs before starting the members
(`core/workflow/group.go:173–185,191–202`); the ready member owes after that retirement (`core/workflow/step.go:518–519`). -/
def AddsOwes (a b : Stepping) : Prop :=
  ∃ l, b.effects = a.effects ++ l ∧ EndsThenOwes l b ∧ ∀ o ∈ b.s.owed, o ∈ a.s.owed ∨ OwedBy l o

theorem OwedBy.sub {l l' : List Effect} {o : Owed} (h : OwedBy l o) (hs : ∀ g ∈ l, g ∈ l') : OwedBy l' o := by
  obtain ⟨g, hg, rest⟩ := h
  exact ⟨g, hs g hg, rest⟩

theorem AddsOwes.refl (a : Stepping) : AddsOwes a a :=
  ⟨[], by rw [List.append_nil], noEndsThenOwes (by simp), fun _ h => Or.inl h⟩

theorem AddsOwes.trans {a b c : Stepping} (h1 : AddsOwes a b) (h2 : AddsOwes b c) : AddsOwes a c := by
  obtain ⟨l1, e1, n1, o1⟩ := h1
  obtain ⟨l2, e2, n2, o2⟩ := h2
  refine ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], n1.append n2 o2,
    fun o ho => ?_⟩
  rcases o2 o ho with h | h
  · rcases o1 o h with h' | h'
    · exact Or.inl h'
    · exact Or.inr (h'.sub fun g hg => List.mem_append_left _ hg)
  · exact Or.inr (h.sub fun g hg => List.mem_append_right _ hg)

/-- An effect is no run-end effect where it is no step moot by run end and no `stopped` `end_step`. -/
theorem not_runEnd {f : Effect} (h1 : f.kind ≠ EffectMoot ∨ f.moot.kind ≠ ObligationStep ∨ f.moot.by_ ≠ Core.RunEnd)
    (h2 : f.kind ≠ EffectEndStep ∨ f.step.result ≠ ResultStopped) : ¬ RunEndEffect f := by
  rintro (⟨hk, hm, hb⟩ | ⟨hk, hr⟩)
  · rcases h1 with h | h | h
    · exact h hk
    · exact h hm
    · exact h hb
  · rcases h2 with h | h
    · exact h hk
    · exact h hr

/-- Closes `¬ RunEndEffect f` for an effect the copy builds, whose kind is a literal: no step moot by run end, and
no `end_step` or one whose result is a literal other than `stopped`. -/
macro "not_run_end_moot" : tactic => `(tactic| first
  | exact Or.inl (by (try dsimp only); decide)
  | exact Or.inr (Or.inl (by (try dsimp only); decide)))

macro "not_run_end_step" : tactic => `(tactic| first
  | exact Or.inl (by (try dsimp only); decide)
  | exact Or.inr (by (try dsimp only); decide)
  | exact Or.inr (by (try dsimp only); split <;> first | decide | assumption)
  | exact Or.inr (by (try dsimp only); show ResultPassed ≠ ResultStopped; decide)
  | exact Or.inr (by (try dsimp only); apply endingOf_not_stopped)
  | exact Or.inr (by (try dsimp only); assumption))

/-- Closes `¬ RunEndEffect f` for an effect the copy builds, whose kind is a literal: no step moot by run end, and
no `end_step` or one whose result is a literal other than `stopped` or is known not `stopped`. -/
macro "not_run_end" : tactic => `(tactic| exact not_runEnd (by not_run_end_moot) (by not_run_end_step))

/-- A record update that keeps the owed tasks and the effects. -/
theorem AddsOwes.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {g : Option GroupTake}
    {cy : List GroupReport} (h : AddsOwes a x) (he : E = x.effects) (ho : S.owed = x.s.owed) :
    AddsOwes a { s := S, effects := E, «at» := t, group := g, carry := cy } :=
  h.trans ⟨[], by rw [he, List.append_nil], noEndsThenOwes (by simp), fun o hoo => Or.inl (ho ▸ hoo)⟩

theorem AddsOwes.emit {a x : Stepping} {f : Effect} (hf : ¬ RunEndEffect f) (h : AddsOwes a x) :
    AddsOwes a (emit x f).2 :=
  h.trans ⟨[{ f with id := x.s.lastEffect + 1 }], by rw [emit_eq], noEndsThenOwes (by
    intro g hg
    rw [List.mem_singleton] at hg
    subst hg
    exact hf), fun o ho => Or.inl ho⟩

theorem AddsOwes.keeps {a x y : Stepping} (hk : Keeps x y) (h : AddsOwes a x) : AddsOwes a y :=
  h.trans ⟨[], by rw [hk.effects, List.append_nil], noEndsThenOwes (by simp), fun o ho => Or.inl (hk.owed ▸ ho)⟩

theorem AddsOwes.forgetRunningAgent {a x : Stepping} {task : String} (h : AddsOwes a x) :
    AddsOwes a (forgetRunningAgent x task) :=
  AddsOwes.keeps (keeps_forgetRunningAgent x task) h

theorem AddsOwes.clearSignOff {a x : Stepping} {t : Task} (h : AddsOwes a x) : AddsOwes a (clearSignOff x t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq x t
  rw [hr]; exact h

theorem AddsOwes.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : AddsOwes a x) : AddsOwes a (rememberRunningAgent x t step claim) :=
  AddsOwes.keeps (keeps_rememberRunningAgent x t step claim) h

theorem AddsOwes.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : AddsOwes a x) :
    AddsOwes a (rememberHeldRetroAgent x task) :=
  AddsOwes.keeps (keeps_rememberHeldRetroAgent x task) h

theorem AddsOwes.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (hby : by_ ≠ Core.RunEnd)
    (h : AddsOwes a x) : AddsOwes a (mootOwed x m by_) := by
  refine h.trans ⟨_, by rw [mootOwed_eq], noEndsThenOwes (fun f hf => ?_), fun o ho => ?_⟩
  · obtain ⟨hk, hb⟩ := mem_emitted_moot hf
    exact not_runEnd (Or.inr (Or.inr (by rw [hb]; exact hby))) (Or.inl (by rw [hk]; decide))
  · rw [mootOwed_eq] at ho
    exact Or.inl (List.mem_filter.mp ho).1

theorem AddsOwes.owe {a x : Stepping} {kind : EffectKind} {o : Owe} (hk : kind = EffectOweTask)
    (hr : o.resent = false) (h : AddsOwes a x) : AddsOwes a (owe x kind o) := by
  subst hk
  refine h.trans ⟨_, by rw [owe_eq], noEndsThenOwes (fun f hf => ?_), fun o' ho => ?_⟩
  · simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with rfl | rfl
    · not_run_end
    · not_run_end
  · rw [owe_eq] at ho
    rcases List.mem_append.mp ho with ho | ho
    · exact Or.inl ho
    · rw [List.mem_singleton] at ho
      subst ho
      exact Or.inr ⟨_, List.mem_cons_self, Or.inl rfl, hr, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem AddsOwes.tellEnded {a x : Stepping} {n : Notice} (h : AddsOwes a x) : AddsOwes a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact AddsOwes.emit (by not_run_end) h
  · exact h

theorem AddsOwes.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : AddsOwes a x) :
    AddsOwes a (mootAgentTask x task by_) := by
  have hs := startMoots_mootAgentTask x task by_
  obtain ⟨l, hl, hlk⟩ := hs.effects
  refine h.trans ⟨l, hl, noEndsThenOwes (fun f hf => ?_), fun o ho => Or.inl (hs.owed ▸ ho)⟩
  obtain ⟨hk, w, -, -, -, hm⟩ := hlk f hf
  exact not_runEnd (Or.inr (Or.inl (by rw [hm]; dsimp only; decide))) (Or.inl (by rw [hk]; decide))

theorem AddsOwes.mootAgentMember {a x : Stepping} {task : String} {place : Int64} {by_ : Core.Withdrawal}
    (h : AddsOwes a x) : AddsOwes a (mootAgentMember x task place by_) := by
  have hs := startMoots_mootAgentMember x task place by_
  obtain ⟨l, hl, hlk⟩ := hs.effects
  refine h.trans ⟨l, hl, noEndsThenOwes (fun f hf => ?_), fun o ho => Or.inl (hs.owed ▸ ho)⟩
  obtain ⟨hk, w, -, -, -, hm⟩ := hlk f hf
  exact not_runEnd (Or.inr (Or.inl (by rw [hm]; dsimp only; decide))) (Or.inl (by rw [hk]; decide))

/-! ### Through the copy's `do` blocks: the steps `ok_step` takes for `Ok` (`C5.lean`), for `AddsOwes` -/

/-- `AddsOwes` of the stepping a `Bool × Stepping` helper returns. -/
def AddsP (a : Stepping) (p : Bool × Stepping) : Prop := AddsOwes a p.2

/-- `AddsOwes` of what a loop's pass hands on. -/
def AddsStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => AddsOwes a y
  | .done y => AddsOwes a y

/-- `AddsOwes` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def AddsStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => AddsOwes a z.1
  | .done z => AddsOwes a z.1

/-- `AddsOwes` of an early return a loop may hold. -/
def OptAdds (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → AddsP a r

/-- `OptAdds` of what a pass of an early-returning loop hands on. -/
def OptAddsStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptAdds a z.1
  | .done z => OptAdds a z.1

theorem adds_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : AddsOwes a x) (hy : AddsOwes a y) :
    AddsOwes a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem adds_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : AddsOwes a m)
    (hk : ∀ y, AddsOwes a y → AddsOwes a (k y)) : AddsOwes a (m >>= k) := hk _ hm

theorem addsP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : AddsOwes a m)
    (hk : ∀ y, AddsOwes a y → AddsP a (k y)) : AddsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem adds_pure {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (Pure.pure x : Id Stepping) := h

theorem adds_run {a : Stepping} {x : Id Stepping} (h : AddsOwes a x) : AddsOwes a (Id.run x) := h

theorem addsP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : AddsP a x) : AddsP a (Id.run x) := h

theorem addsP_pure {a x : Stepping} {b : Bool} (h : AddsOwes a x) :
    AddsP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem addsP_mk {a x : Stepping} {b : Bool} (h : AddsOwes a x) : AddsP a (b, x) := h

theorem addsP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : AddsP a x)
    (hy : AddsP a y) : AddsP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem adds_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : AddsOwes a init) (hf : ∀ x ∈ l, ∀ y, AddsOwes a y → AddsStep a (f x y)) :
    AddsOwes a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem adds_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : AddsOwes a init) (hf : ∀ x, ∀ y, AddsOwes a y → AddsStep a (f x y)) :
    AddsOwes a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact adds_forIn h0 fun x _ y hy => hf x y hy

theorem adds_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : AddsOwes a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, AddsOwes a y.1 → AddsStepM a (f x y)) :
    AddsOwes a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem adds_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : AddsOwes a (Id.run m).1) (hk : ∀ y : Stepping × β, AddsOwes a y.1 → AddsOwes a (k y)) :
    AddsOwes a (m >>= k : Id Stepping) := hk _ hm

theorem addsStepM_yield {β : Type} {a x : Stepping} {b : β} (h : AddsOwes a x) :
    AddsStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem addsStepM_done {β : Type} {a x : Stepping} {b : β} (h : AddsOwes a x) :
    AddsStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem addsStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : AddsOwes a y.1) :
    AddsStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem addsStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : AddsOwes a y.1) :
    AddsStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem addsStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : AddsOwes a m) (hk : ∀ y, AddsOwes a y → AddsStep a (k y)) :
    AddsStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem addsStep_yield {a y : Stepping} (h : AddsOwes a y) : AddsStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem addsStep_done {a y : Stepping} (h : AddsOwes a y) : AddsStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem addsStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : AddsStep a x)
    (hy : AddsStep a y) : AddsStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optAdds_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptAdds a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAdds a y.1 → OptAddsStep a (f x y)) :
    OptAdds a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem addsP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptAdds a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptAdds a y.1 → AddsP a (k y)) :
    AddsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optAddsStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : AddsOwes a x) :
    OptAddsStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optAddsStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptAddsStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optAddsStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β} (h : OptAdds a o) :
    OptAddsStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optAdds_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAdds a o)
    (hr : o = some r) : AddsP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optAdds_none {a : Stepping} : OptAdds a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `AddsOwes`, `AddsP`, `AddsStep`, `AddsStepM`, `OptAdds` or `OptAddsStep` by the head of the term the
goal names: `ok_step`'s dispatch, with the lemma `AddsOwes.f` for each function `f` of the copy. -/
elab "adds_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "adds_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.AddsOwes || pred == some ``Workflow.AddsP || pred == some ``Workflow.AddsStep ||
      pred == some ``Workflow.AddsStepM || pred == some ``Workflow.OptAdds || pred == some ``Workflow.OptAddsStep do
    throwError "adds_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptAdds then
    evalTactic (← `(tactic| first | exact optAdds_none | apply optAdds_forIn))
    return
  if pred == some ``Workflow.AddsStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply addsStepM_done_var; assumption) | apply addsStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply addsStepM_yield_var; assumption) | apply addsStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptAddsStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optAddsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optAddsStep_yield_none | apply optAddsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.AddsOwes then `(tactic| first | apply adds_ite | split)
      else if pred == some ``Workflow.AddsP then `(tactic| first | apply addsP_ite | split)
      else if pred == some ``Workflow.AddsStep then `(tactic| first | apply addsStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.AddsP then `(tactic| first | apply addsP_bind | apply addsP_bind_early)
        else if pred == some ``Workflow.AddsStep then `(tactic| apply addsStep_bind)
        else `(tactic| first | apply adds_bind | apply adds_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply adds_forIn | apply adds_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply adds_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.AddsP then `(tactic| apply addsP_run) else `(tactic| apply adds_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.AddsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply addsStep_yield)
          | _ => `(tactic| apply addsStep_done)
        else if pred == some ``Workflow.AddsP then
          if x.appArg!.isFVar then `(tactic| (apply optAdds_some <;> assumption)) else `(tactic| apply addsP_pure)
        else `(tactic| apply adds_pure)
      else if c == ``Prod.mk then `(tactic| apply addsP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine AddsOwes.emit (by not_run_end) ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.AddsOwes c'.componentsRev.head!.toString)
          `(tactic| (show AddsP _ _; apply $lemma))
        | none => throwError "adds_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| refine AddsOwes.mk ?_ rfl rfl)
      else if c == ``Workflow.owe then `(tactic| refine AddsOwes.owe rfl rfl ?_)
      else if c == ``Workflow.mootOwed then `(tactic| refine AddsOwes.mootOwed (by decide) ?_)
      else if c == ``Workflow.moveOn then
        `(tactic| refine AddsOwes.moveOn
          (by first
            | decide
            | (dsimp only; decide)
            | apply endingOf_not_stopped
            | (dsimp only [Workflow.moveEnding]; apply endingOf_not_stopped)
            | assumption) ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.AddsOwes c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "adds_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions a `Settle` calls -/

theorem AddsOwes.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' adds_step

theorem AddsOwes.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {r : String}
    {n : Notice} (h : AddsOwes a x) : AddsOwes a (awaitChildren x ti t mb c r n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' adds_step

theorem AddsOwes.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {r : String} {n : Notice}
    (h : AddsOwes a x) : AddsP a (holdsStart x t mb c r n) := by
  show AddsP a _
  ok_unfold [Workflow.holdsStart]
  repeat' adds_step

theorem AddsOwes.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : AddsOwes a x) : AddsOwes a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' adds_step

theorem AddsOwes.waitMember {a x : Stepping} {t : Task} {place : Int64} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : AddsOwes a x) : AddsOwes a (waitMember x t place step start since) := by
  ok_unfold [Workflow.waitMember]
  repeat' adds_step

theorem AddsOwes.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' adds_step

theorem AddsOwes.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} {fresh : Bool}
    (h : AddsOwes a x) :
    AddsOwes a (enterReady x t step claim movedBack carried reason ended fromAgent failed fresh) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : AddsOwes a pre := by
    subst hpre
    repeat' adds_step
  clear hpre
  repeat' adds_step

private theorem addsOwes_enterMember {a x : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff}
    {reason : String} {told : Notice} {fa : Bool} {fd : FailedInput} {fresh : Bool} (h : AddsOwes a x) :
    AddsOwes a (enterMember x t p mb c reason told fa fd fresh) := by
  ok_unfold [Workflow.enterMember]
  repeat' adds_step

theorem AddsOwes.enterMember {a x : Stepping} {t : Task} {p : Int64} {mb : Bool} {c : Handoff} {reason : String}
    {told : Notice} {fa : Bool} {fd : FailedInput} (h : AddsOwes a x) :
    AddsOwes a (enterMember x t p mb c reason told fa fd) :=
  addsOwes_enterMember h

private theorem addsOwes_enterMembers {a : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {fresh : Bool} :
    ∀ {ps : List Int64} {x : Stepping} {told : Notice}, AddsOwes a x →
      AddsOwes a (enterMembers x t mb c reason ps told fresh)
  | [], _, _, h => h
  | _ :: _, _, _, h => by
    simp only [Workflow.enterMembers]
    exact addsOwes_enterMembers (addsOwes_enterMember h)

theorem AddsOwes.enterMembers {a : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} :
    ∀ {ps : List Int64} {x : Stepping} {told : Notice}, AddsOwes a x →
      AddsOwes a (enterMembers x t mb c reason ps told) :=
  addsOwes_enterMembers

private theorem AddsOwes.ofRunEnds {a b : Stepping} (h : RunEndSoFar none a b) : AddsOwes a b := by
  obtain ⟨l, hl, _, ho, hend⟩ := h
  refine ⟨l, hl, ?_, fun o hm => Or.inl (ho o hm)⟩
  intro i g hg hk _ hp o hm hfor
  exact (hend g (List.mem_of_getElem? hg) hk hp (by rintro ⟨_, h, _⟩; cases h) o hm hfor).elim

private theorem entryRuns_pass (st : Stepping) (t : Task) (last : Int64) :
    RunEndSoFar none st (Workflow.endGroupEntryRuns st t last) := by
  have go : ∀ (rs : List OpenRun) (x : Stepping), RunEndSoFar none st x →
      RunEndSoFar none st (rs.foldl (Workflow.endUnnamedGroupRun st.effects.length) x) := by
    intro rs
    induction rs with
    | nil => exact fun _ h => h
    | cons r rs ih =>
      intro x hx
      apply ih
      unfold Workflow.endUnnamedGroupRun
      split
      · exact hx
      · unfold Workflow.endRunStopped
        dsimp only
        split
        · exact hx.endRun
        · rename_i hp
          exact hx.endRunNoEntry hp
  unfold Workflow.endGroupEntryRuns
  dsimp only
  -- The final write filters openRuns and keeps effects and owed rows unchanged.
  simpa only [RunEndSoFar] using go _ st (RunEndSoFar.refl none st)

private theorem addsOwes_enterGroup {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} {fresh : Bool} (h : AddsOwes a x) : AddsOwes a (enterGroup x t mb c reason n fresh) := by
  unfold Workflow.enterGroup
  let R := Workflow.endGroupEntryRuns x t ((groupOf t).getLastD t.«at»)
  have hR : AddsOwes a R := h.trans (AddsOwes.ofRunEnds (entryRuns_pass x t _))
  exact addsOwes_enterMembers (AddsOwes.mootAgentTask (AddsOwes.mk hR rfl rfl))

theorem AddsOwes.enterGroup {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (enterGroup x t mb c reason n) :=
  addsOwes_enterGroup h

theorem AddsOwes.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} {fresh : Bool} (h : AddsOwes a x) : AddsOwes a (enter x t movedBack carried reason ended fresh) := by
  ok_unfold [Workflow.enter]
  repeat' first | adds_step | apply addsOwes_enterGroup

theorem AddsOwes.waitAttestation {a x : Stepping} {ti : Nat} (h : AddsOwes a x) :
    AddsOwes a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' adds_step

theorem AddsOwes.tellInputHead {a x : Stepping} {input source verdict head : String} (h : AddsOwes a x) :
    AddsOwes a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' adds_step

theorem AddsOwes.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : AddsOwes a x) :
    AddsOwes a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' adds_step

theorem AddsOwes.readForward {a x : Stepping} {t : Task} {head : String} (h : AddsOwes a x) :
    AddsOwes a (readForward x t head) := by
  ok_unfold [Workflow.readForward]
  repeat' adds_step

theorem AddsOwes.finishPass {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' adds_step

theorem AddsOwes.finishRounds {a : Stepping} : ∀ {n : Nat} {x : Stepping}, AddsOwes a x → AddsOwes a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := AddsOwes.finishPass h
    dsimp only
    split
    · exact h1
    · exact AddsOwes.finishRounds h1

theorem AddsOwes.finishAttested {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (finishAttested x) :=
  AddsOwes.finishRounds h

theorem AddsOwes.mergeAttested {a x : Stepping} {ti : Nat} (h : AddsOwes a x) : AddsP a (mergeAttested x ti) := by
  show AddsP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' adds_step

theorem AddsOwes.passAttested {a x : Stepping} {ti : Nat} (h : AddsOwes a x) : AddsP a (passAttested x ti) := by
  show AddsP a _
  ok_unfold [Workflow.passAttested]
  repeat' adds_step

theorem AddsOwes.clearRejoinedRound {a x : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : AddsOwes a x) :
    AddsOwes a (clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]; exact h

theorem AddsOwes.waitVerifying {a x : Stepping} {ti : Nat} (h : AddsOwes a x) : AddsOwes a (waitVerifying x ti) := by
  ok_unfold [Workflow.waitVerifying]
  repeat' adds_step

theorem AddsOwes.rejoinAttester {a x : Stepping} {ti : Nat} {c : Bool} (h : AddsOwes a x) :
    AddsOwes a (rejoinAttester x ti c) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' adds_step

/-- No step record a step ends with is `stopped` (`NoStop`): `endingOf` ends a step passed, failed or unset. -/
theorem endingOf_not_stopped (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) :
    (endingOf s t stands row entry).2.result ≠ ResultStopped := by
  unfold endingOf
  dsimp only [Id.run, Id.run_pure, Id.run_bind, pure, bind]
  repeat' split
  all_goals (intro hc; exact absurd hc (by simp only [ResultStopped, ResultPassed, ResultFailed]; decide))

theorem AddsOwes.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hw : w.result ≠ ResultStopped) (h : AddsOwes a x) : AddsOwes a (moveOn x ti c n w) := by
  have hw' : ({ w with result := ResultPassed } : StepRecord).result ≠ ResultStopped := by
    show ResultPassed ≠ ResultStopped
    decide
  ok_unfold [Workflow.moveOn]
  repeat' adds_step

/-- The sign-off mark only changes the accepted place on start effects. It leaves their order and the owed tasks
unchanged. -/
theorem AddsOwes.acceptedMove {a x y : Stepping} {p : Phase} {t : Task} (hx : AddsOwes a x) (h : AddsOwes a y) :
    AddsOwes a (Workflow.acceptedMove p t x.effects.length y) := by
  obtain ⟨l0, e0, -, -⟩ := hx
  have hn : a.effects.length ≤ x.effects.length := by rw [e0, List.length_append]; exact Nat.le_add_right _ _
  obtain ⟨l, el, nl, ol⟩ := h
  obtain ⟨m', em, hm⟩ := acceptedMove_append (p := p) (t := t) el hn
  have hs : l.map strip = m'.map strip := (strip_of_unaccepted hm).symm
  refine ⟨m', em, ?_, fun o ho => ?_⟩
  · simpa only [EndsThenOwes, acceptedMove_s] using (EndsThenOwes.strip nl hs)
  · rw [acceptedMove_s] at ho
    exact (ol o ho).imp (fun h => h) (OwedBy.strip hs)

/-- An attestation pass justifies each owed task and each retired run's later owe. -/
theorem AddsOwes.settlePass {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (settlePass x) := by
  ok_unfold [Workflow.settlePass]
  repeat' adds_step

/-- A sign-off can move a task into a group, whose old runs retire before its member starts. -/
theorem AddsOwes.settleSignOffs {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (settleSignOffs x) :=
  SignOffRest.settleSignOffs_concrete (AddsOwes a)
    (fun _ _ _ hK _ => AddsOwes.acceptedMove hK (AddsOwes.moveOn (endingOf_not_stopped _ _ _ _ _) hK)) x h

/-- The sign-off pass precedes the attestation pass in each round; both preserve the order from a stopped end to
any later owe for its run. -/
theorem AddsOwes.settleAttestations {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (settleAttestations x) :=
  SettleRepeat.settle_inv_of (AddsOwes a) (fun _ hx => AddsOwes.settlePass hx)
    (fun _ hx => AddsOwes.settleSignOffs hx) x h

/-- A release may re-enter a group: its retirement precedes the new entry's owes. -/
theorem AddsOwes.releaseHeldRetro {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' adds_step

/-- The join pass of a `Settle` emits no run-end effect and owes no task. -/
theorem AddsOwes.joinCarried {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' adds_step

/-- The end of the waits for a verifying emits nothing. -/
theorem AddsOwes.releaseVerifying {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (releaseVerifying x) := by
  ok_unfold [Workflow.releaseVerifying]
  repeat' adds_step

/-- The return's rewrite of the failed input of an owe it emitted, at or after `n`: the owed tasks stay, and the
rewritten effect is of the same kind and owes the same run. -/
theorem AddsOwes.oweFailedFrom {a x : Stepping} {n : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : AddsOwes a x) (hn : a.effects.length ≤ n) :
    AddsOwes a { x with effects := Workflow.oweFailedFrom x.effects n id place why } := by
  obtain ⟨l, el, nl, ol⟩ := h
  rcases oweFailedFrom_shape x.effects n id (place := place) why with he | ⟨i, hi, he⟩
  · exact ⟨l, by show Workflow.oweFailedFrom x.effects n id place why = _; rw [he, el], nl, ol⟩
  have hai : a.effects.length ≤ i := Nat.le_trans hn hi
  let m := l.set (i - a.effects.length) { x.effects.getD i default with owe.failed := why }
  have hset : Workflow.oweFailedFrom x.effects n id place why = a.effects ++ m := by
    unfold m
    rw [he, el, List.set_append_right _ _ hai]
  have hmap : (a.effects ++ m).map strip = (a.effects ++ l).map strip := calc
    _ = (Workflow.oweFailedFrom x.effects n id place why).map strip := congrArg (List.map strip) hset.symm
    _ = x.effects.map strip := oweFailedFrom_strip x.effects n id (place := place) why
    _ = _ := congrArg (List.map strip) el
  simp only [List.map_append] at hmap
  have hs := (List.append_cancel_left hmap).symm
  exact ⟨m, hset, EndsThenOwes.strip nl hs, fun o ho => (ol o ho).imp (fun h => h) (OwedBy.strip hs)⟩

/-- The return's search for the start it owed changes only the held starts. -/
theorem AddsOwes.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {place : Int64} {why : FailedInput}
    (h : AddsOwes a q) : AddsOwes a (markAgentWait q from_ id place why) := by
  obtain ⟨ws, hw⟩ := markAgentWait_eq q from_ id (place := place) why
  rw [hw]
  exact AddsOwes.mk h rfl rfl

/-- A task's leaving of its place (`leftFrom`) moots by `no_longer_wanted`, no run end, and owes nothing. -/
theorem AddsOwes.leftFrom {a x : Stepping} {t : Task} {d : Int64} (h : AddsOwes a x) :
    AddsOwes a (leftFrom x t d) := by
  unfold Workflow.leftFrom
  split
  · exact AddsOwes.mootOwed (by decide) h
  · exact h

/-- The settle's return of a task: the withdrawal of the place it leaves, its entry, the failure written into its owe,
the search for its start. -/
theorem AddsOwes.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : AddsOwes a p) :
    AddsOwes a (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  have hq := AddsOwes.leftFrom (t := p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
    (d := lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) h
  generalize Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
    (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) = q at hq ⊢
  have hlen : a.effects.length ≤ q.effects.length := by
    obtain ⟨l, el, -, -⟩ := hq
    rw [el, List.length_append]
    exact Nat.le_add_right _ _
  have h1 : AddsOwes a
      { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
    AddsOwes.mk hq rfl rfl
  exact AddsOwes.markAgentWait (AddsOwes.oweFailedFrom (AddsOwes.enter h1) hlen)

/-- Returning a task can end runs before re-entering a group. Its new owes are in the appended effects. -/
theorem AddsOwes.returnLacking {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine forIn_inv (AddsOwes a) h fun t _ p hp => ?_
    show AddsOwes a (lackingStep x.s t p)
    unfold lackingStep
    split
    · split
      · exact AddsOwes.waitVerifying hp
      · exact AddsOwes.returnMoved hp
    · split
      · exact AddsOwes.rejoinAttester hp
      · split
        · exact AddsOwes.readForward hp
        · exact hp

/-! ## The clause -/

/-- C5 at a run's end, over a whole `Settle` (`doc.go`, "A Settle at time t"): after a `Settle`, a task owed for a run
the step ended (a `stopped` `end_step` of the task's task, role and an entry above 0, at index `i`) is one an owe effect
of this step opened after that end. -/
def SettleRunEndOwes (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle →
    ∀ (i : Nat) (g : Effect), (stepFn s e).2[i]? = some g → g.kind = EffectEndStep → g.step.result = ResultStopped →
      0 < g.step.entry → ∀ o ∈ (stepFn s e).1.owed, OwedForRun o g →
        ∃ j h, i < j ∧ (stepFn s e).2[j]? = some h ∧ OwedBy [h] o

theorem step_settle_eq {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by
  simp [step, he, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

/-- Each pass of `Settle` preserves the order from a stop to a later owe for its run. -/
theorem settle_run_end_owes : SettleRunEndOwes step := by
  intro s e he i g hg hk hr hpos o ho hfor
  rw [step_settle_eq he] at hg ho ⊢
  simp only [settle] at hg ho ⊢
  let a : Stepping := { s, effects := [], «at» := e.«at» }
  let before := settleAttestations (releaseVerifying a)
  let closed := endOverRuns before none
  let after := returnLacking (joinCarried (releaseHeldRetro closed))
  have hA : AddsOwes a before := AddsOwes.settleAttestations (AddsOwes.releaseVerifying (AddsOwes.refl a))
  have hR : AddsOwes before closed := AddsOwes.ofRunEnds (endOverRuns_pass before none)
  have hF : AddsOwes a after := AddsOwes.returnLacking
    (AddsOwes.joinCarried (AddsOwes.releaseHeldRetro (hA.trans hR)))
  obtain ⟨l, heff, hend, _⟩ := hF
  have heff' : after.effects = l := heff
  change after.effects[i]? = some g at hg
  change ∃ j h, i < j ∧ after.effects[j]? = some h ∧ OwedBy [h] o
  rw [heff'] at hg ⊢
  exact hend i g hg hk hr hpos o ho hfor

/-- A `Settle` ends a run of another generation, withdrawing as run end the task still owed for it, and leaves nothing
owed for it: the clause's hypotheses hold of the copy, which owes no task for the run again. -/
theorem settle_run_end_coverage :
    (step C5Witness.overRun (NewSettle 300)).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step C5Witness.overRun (NewSettle 300)).2.any (fun f => f.kind == EffectEndStep &&
      f.step.result == ResultStopped && f.step.entry == 1) ∧
    (step C5Witness.overRun (NewSettle 300)).1.owed = [] := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'Workflow.AddsOwes.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AddsOwes.settleAttestations
/-- info: 'Workflow.AddsOwes.settleSignOffs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AddsOwes.settleSignOffs
/-- info: 'Workflow.AddsOwes.releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AddsOwes.releaseHeldRetro
/-- info: 'Workflow.AddsOwes.joinCarried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AddsOwes.joinCarried
/-- info: 'Workflow.settle_run_end_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_run_end_owes
/-- info: 'Workflow.settle_run_end_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_run_end_coverage

end Workflow
