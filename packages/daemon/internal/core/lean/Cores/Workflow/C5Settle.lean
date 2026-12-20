import Cores.Workflow.C5

/-!
# C5 at a run's end, over a whole `Settle`

`C5.lean` proves the run-end pass alone (`endOverRuns_pass`): it withdraws, as run end, every task still owed for a
run it ends. This module proves that no other pass of a `Settle` puts such a task back: the attestation pass before
it emits no run-end effect, and the release and join passes after it add an owed task only together with an owe
effect of this step for it (`AddsOwes`). The clause (`SettleRunEndOwes`, `settle_run_end_owes`): after a `Settle`, a
task owed for a run the run-end pass ended is one an owe effect of this step opened after that run's end, at an entry
the release pass made. `Faults/ReleaseKeepsOwed.lean` refutes it with a release pass that leaves the withdrawn task
owed without an owe.

It also proves C5's join-wait cause exact (`JoinWaitMootExact`, `joinWait_moot_exact`; LEGION 2026-12-20 01:54:16Z):
no pass before the settle's last emits a join of the join-wait reason (`WaitJoinEffect`, carried by `AddsOwes`), and
the last pass emits one only where it returns a task through a join wait (`returnToJoin`), which it leaves running
and waiting for that join at its last implementation step.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## A pass that owes a task only by an owe -/

/-- A join of the return through a join wait (`returnToJoin`, LEGION 2026-12-20 01:54:16Z): a `join` whose reason is
the join-wait reason (`movedHeadJoinReason`). -/
def WaitJoinEffect (f : Effect) : Prop := f.kind = EffectJoin ∧ f.join.reason = movedHeadJoinReason

theorem rejoinReason_ne : rejoinReason ≠ movedHeadJoinReason := by decide

theorem defaultJoinReason_ne : (default : Join).reason ≠ movedHeadJoinReason := by decide

/-- `b` is `a` and then effects `l`, none a run-end effect and none a join of the join-wait reason, and every task `b`
owes is one `a` owes or one an owe in `l` opened. -/
def AddsOwes (a b : Stepping) : Prop :=
  ∃ l, b.effects = a.effects ++ l ∧ (∀ f ∈ l, ¬ RunEndEffect f ∧ ¬ WaitJoinEffect f) ∧
    ∀ o ∈ b.s.owed, o ∈ a.s.owed ∨ OwedBy l o

theorem OwedBy.sub {l l' : List Effect} {o : Owed} (h : OwedBy l o) (hs : ∀ g ∈ l, g ∈ l') : OwedBy l' o := by
  obtain ⟨g, hg, rest⟩ := h
  exact ⟨g, hs g hg, rest⟩

theorem AddsOwes.refl (a : Stepping) : AddsOwes a a :=
  ⟨[], by rw [List.append_nil], by simp, fun _ h => Or.inl h⟩

theorem AddsOwes.trans {a b c : Stepping} (h1 : AddsOwes a b) (h2 : AddsOwes b c) : AddsOwes a c := by
  obtain ⟨l1, e1, n1, o1⟩ := h1
  obtain ⟨l2, e2, n2, o2⟩ := h2
  refine ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => (List.mem_append.mp hf).elim (n1 f) (n2 f),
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

/-- Closes `¬ WaitJoinEffect f` for an effect the copy builds: its kind is a literal other than `join`, or its reason is
a literal other than the join-wait reason (the rejoin's, or none). -/
macro "not_wait_join" : tactic => `(tactic| first
  | exact fun hw => absurd hw.1 (by (try dsimp only); decide)
  | exact fun hw => rejoinReason_ne hw.2
  | exact fun hw => defaultJoinReason_ne hw.2
  | exact fun hw => absurd hw.2 (by (try dsimp only); decide))

/-- A record update that keeps the owed tasks and the effects. -/
theorem AddsOwes.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : AddsOwes a x)
    (he : E = x.effects) (ho : S.owed = x.s.owed) : AddsOwes a { s := S, effects := E, «at» := t } :=
  h.trans ⟨[], by rw [he, List.append_nil], by simp, fun o hoo => Or.inl (ho ▸ hoo)⟩

theorem AddsOwes.emit {a x : Stepping} {f : Effect} (hf : ¬ RunEndEffect f) (hw : ¬ WaitJoinEffect f)
    (h : AddsOwes a x) : AddsOwes a (emit x f).2 :=
  h.trans ⟨[{ f with id := x.s.lastEffect + 1 }], by rw [emit_eq], by
    intro g hg
    rw [List.mem_singleton] at hg
    subst hg
    exact ⟨hf, hw⟩, fun o ho => Or.inl ho⟩

theorem AddsOwes.keeps {a x y : Stepping} (hk : Keeps x y) (h : AddsOwes a x) : AddsOwes a y :=
  h.trans ⟨[], by rw [hk.effects, List.append_nil], by simp, fun o ho => Or.inl (hk.owed ▸ ho)⟩

theorem AddsOwes.forgetRunningAgent {a x : Stepping} {task : String} (h : AddsOwes a x) :
    AddsOwes a (forgetRunningAgent x task) :=
  AddsOwes.keeps (keeps_forgetRunningAgent x task) h

theorem AddsOwes.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : AddsOwes a x) : AddsOwes a (rememberRunningAgent x t step claim) :=
  AddsOwes.keeps (keeps_rememberRunningAgent x t step claim) h

theorem AddsOwes.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : AddsOwes a x) :
    AddsOwes a (rememberHeldRetroAgent x task) :=
  AddsOwes.keeps (keeps_rememberHeldRetroAgent x task) h

theorem AddsOwes.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (hby : by_ ≠ Core.RunEnd)
    (h : AddsOwes a x) : AddsOwes a (mootOwed x m by_) := by
  refine h.trans ⟨_, by rw [mootOwed_eq], fun f hf => ?_, fun o ho => ?_⟩
  · obtain ⟨hk, hb⟩ := mem_emitted_moot hf
    exact ⟨not_runEnd (Or.inr (Or.inr (by rw [hb]; exact hby))) (Or.inl (by rw [hk]; decide)),
      fun hw => absurd (hk.symm.trans hw.1) (by decide)⟩
  · rw [mootOwed_eq] at ho
    exact Or.inl (List.mem_filter.mp ho).1

theorem AddsOwes.owe {a x : Stepping} {kind : EffectKind} {o : Owe} (hk : kind = EffectOweTask)
    (hr : o.resent = false) (h : AddsOwes a x) : AddsOwes a (owe x kind o) := by
  subst hk
  refine h.trans ⟨_, by rw [owe_eq], fun f hf => ?_, fun o' ho => ?_⟩
  · simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with rfl | rfl
    · exact ⟨by not_run_end, by not_wait_join⟩
    · exact ⟨by not_run_end, by not_wait_join⟩
  · rw [owe_eq] at ho
    rcases List.mem_append.mp ho with ho | ho
    · exact Or.inl ho
    · rw [List.mem_singleton] at ho
      subst ho
      exact Or.inr ⟨_, List.mem_cons_self, Or.inl rfl, hr, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem AddsOwes.tellEnded {a x : Stepping} {n : Notice} (h : AddsOwes a x) : AddsOwes a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact AddsOwes.emit (by not_run_end) (by not_wait_join) h
  · exact h

theorem AddsOwes.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : AddsOwes a x) :
    AddsOwes a (mootAgentTask x task by_) := by
  have hs := startMoots_mootAgentTask x task by_
  obtain ⟨l, hl, hlk⟩ := hs.effects
  refine h.trans ⟨l, hl, fun f hf => ?_, fun o ho => Or.inl (hs.owed ▸ ho)⟩
  obtain ⟨hk, w, -, -, -, hm⟩ := hlk f hf
  exact ⟨not_runEnd (Or.inr (Or.inl (by rw [hm]; dsimp only; decide))) (Or.inl (by rw [hk]; decide)),
    fun hw => absurd (hk.symm.trans hw.1) (by decide)⟩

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
        | some ``Workflow.emit => `(tactic| refine AddsOwes.emit (by not_run_end) (by not_wait_join) ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.AddsOwes c'.componentsRev.head!.toString)
          `(tactic| (show AddsP _ _; apply $lemma))
        | none => throwError "adds_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| refine AddsOwes.mk ?_ rfl rfl)
      else if c == ``Workflow.owe then `(tactic| refine AddsOwes.owe rfl rfl ?_)
      else if c == ``Workflow.mootOwed then `(tactic| refine AddsOwes.mootOwed (by decide) ?_)
      else if c == ``Workflow.moveOn then
        `(tactic| refine AddsOwes.moveOn
          (by first | decide | (dsimp only; decide) | apply endingOf_not_stopped | assumption) ?_)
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

theorem AddsOwes.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' adds_step

theorem AddsOwes.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : AddsOwes a x) : AddsP a (holdsStart x t mb c n) := by
  show AddsP a _
  ok_unfold [Workflow.holdsStart]
  repeat' adds_step

theorem AddsOwes.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : AddsOwes a x) : AddsOwes a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' adds_step

theorem AddsOwes.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : AddsOwes a x) : AddsOwes a (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' adds_step

theorem AddsOwes.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : AddsOwes a x) :
    AddsOwes a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : AddsOwes a pre := by
    subst hpre
    repeat' adds_step
  clear hpre
  repeat' adds_step

theorem AddsOwes.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : AddsOwes a x) : AddsOwes a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' adds_step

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

theorem AddsOwes.rejoinAttester {a x : Stepping} {ti : Nat} (h : AddsOwes a x) :
    AddsOwes a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' adds_step

theorem AddsOwes.reenterReview {a x : Stepping} {ti : Nat} (h : AddsOwes a x) :
    AddsOwes a (reenterReview x ti) := by
  ok_unfold [Workflow.reenterReview]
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

/-- One attestation pass of a `Settle` emits no run-end effect and owes a task only by an owe. -/
theorem AddsOwes.settlePass {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (settlePass x) := by
  ok_unfold [Workflow.settlePass]
  repeat' adds_step

/-- The attestation settle of a `Settle`, its pass repeated, emits no run-end effect and owes a task only by an owe. -/
theorem AddsOwes.settleAttestations {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (settleAttestations x) :=
  SettleRepeat.settle_inv (AddsOwes a) (fun _ hx => AddsOwes.settlePass hx) x h

/-- The release pass of a `Settle` emits no run-end effect and owes a task only by an owe. -/
theorem AddsOwes.releaseHeldRetro {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' adds_step

/-- The join pass of a `Settle` emits no run-end effect and owes no task. -/
theorem AddsOwes.joinCarried {a x : Stepping} (h : AddsOwes a x) : AddsOwes a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' adds_step

/-- The return's rewrite of the failed input of an owe it emitted, at or after `n`: the owed tasks stay, and the
rewritten effect is of the same kind and owes the same run. -/
theorem AddsOwes.oweFailedFrom {a x : Stepping} {n : Nat} {id : String} {why : FailedInput} (h : AddsOwes a x)
    (hn : a.effects.length ≤ n) : AddsOwes a { x with effects := Workflow.oweFailedFrom x.effects n id why } := by
  obtain ⟨l, el, nl, ol⟩ := h
  rcases oweFailedFrom_shape x.effects n id why with he | ⟨i, hi, he⟩
  · exact ⟨l, by show Workflow.oweFailedFrom x.effects n id why = _; rw [he, el], nl, ol⟩
  have hai : a.effects.length ≤ i := Nat.le_trans hn hi
  have hset : Workflow.oweFailedFrom x.effects n id why =
      a.effects ++ l.set (i - a.effects.length) { x.effects.getD i default with owe.failed := why } := by
    rw [he, el, List.set_append_right _ _ hai]
  have hget : ∀ hk : i - a.effects.length < l.length, x.effects.getD i default = l[i - a.effects.length] := by
    intro hk
    rw [el, List.getD_eq_getElem?_getD, List.getElem?_append_right hai, List.getElem?_eq_getElem hk,
      Option.getD_some]
  refine ⟨l.set (i - a.effects.length) { x.effects.getD i default with owe.failed := why }, hset, fun f hf => ?_,
    fun o ho => ?_⟩
  · rcases List.mem_or_eq_of_mem_set hf with hf | rfl
    · exact nl f hf
    · by_cases hk : i - a.effects.length < l.length
      · have hm := nl _ (List.getElem_mem hk)
        rw [← hget hk] at hm
        exact ⟨fun hr => hm.1 hr, fun hw => hm.2 hw⟩
      · have hg : x.effects.getD i default = default := by
          rw [el, List.getD_eq_getElem?_getD, List.getElem?_append_right hai,
            List.getElem?_eq_none (Nat.le_of_not_gt hk), Option.getD_none]
        rw [hg]
        exact ⟨by not_run_end, by not_wait_join⟩
  · rcases ol o ho with h1 | ⟨g0, hg0, hk0, hr0, hid0, hc0, ht0, hp0, hro0, he0⟩
    · exact Or.inl h1
    · right
      obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hg0
      by_cases hji : j = i - a.effects.length
      · subst hji
        refine ⟨{ x.effects.getD i default with owe.failed := why },
          List.mem_iff_getElem.mpr ⟨i - a.effects.length, by simpa using hj, by simp⟩, ?_⟩
        rw [hget hj]
        exact ⟨hk0, hr0, hid0, hc0, ht0, hp0, hro0, he0⟩
      · refine ⟨l[j], List.mem_iff_getElem.mpr ⟨j, by simpa using hj, ?_⟩, hk0, hr0, hid0, hc0, ht0, hp0, hro0, he0⟩
        rw [List.getElem_set_ne (Ne.symm hji)]

/-- The return's search for the start it owed changes only the held starts. -/
theorem AddsOwes.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : AddsOwes a q) : AddsOwes a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hw⟩ := markAgentWait_eq q from_ id why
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

/-- `AddsOwes` with the joins of the join-wait reason allowed: what the settle's last pass (`returnLacking`) adds, whose
return through a join wait (`returnToJoin`, LEGION 2026-12-20 01:54:16Z) emits them. -/
def AddsOwesLast (a b : Stepping) : Prop :=
  ∃ l, b.effects = a.effects ++ l ∧ (∀ f ∈ l, ¬ RunEndEffect f) ∧ ∀ o ∈ b.s.owed, o ∈ a.s.owed ∨ OwedBy l o

theorem AddsOwes.last {a b : Stepping} (h : AddsOwes a b) : AddsOwesLast a b := by
  obtain ⟨l, el, nl, ol⟩ := h
  exact ⟨l, el, fun f hf => (nl f hf).1, ol⟩

theorem AddsOwesLast.trans {a b c : Stepping} (h1 : AddsOwesLast a b) (h2 : AddsOwesLast b c) :
    AddsOwesLast a c := by
  obtain ⟨l1, e1, n1, o1⟩ := h1
  obtain ⟨l2, e2, n2, o2⟩ := h2
  refine ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => (List.mem_append.mp hf).elim (n1 f) (n2 f),
    fun o ho => ?_⟩
  rcases o2 o ho with h | h
  · rcases o1 o h with h' | h'
    · exact Or.inl h'
    · exact Or.inr (h'.sub fun g hg => List.mem_append_left _ hg)
  · exact Or.inr (h.sub fun g hg => List.mem_append_right _ hg)

theorem AddsOwesLast.emit {a x : Stepping} {f : Effect} (hf : ¬ RunEndEffect f) (h : AddsOwesLast a x) :
    AddsOwesLast a (emit x f).2 :=
  h.trans ⟨[{ f with id := x.s.lastEffect + 1 }], by rw [emit_eq], by
    intro g hg
    rw [List.mem_singleton] at hg
    subst hg
    exact hf, fun o ho => Or.inl ho⟩

/-- The return through a join wait (`returnToJoin`): the moots of its task's owed work, entry superseded, and its join
of the join-wait reason; it owes nothing. It is the rejoin's walk without the clear of the rejoined round. -/
theorem AddsOwesLast.returnToJoin {a x : Stepping} {ti : Nat} {place : Int64} (h : AddsOwesLast a x) :
    AddsOwesLast a (returnToJoin x ti place) := by
  unfold Workflow.returnToJoin
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact h
  · exact AddsOwesLast.emit (by not_run_end)
      (h.trans (AddsOwes.mk (AddsOwes.mootOwed (by decide) (AddsOwes.refl x)) rfl rfl).last)

/-- The return pass of a `Settle` emits no run-end effect and owes a task only by an owe; its rejoin and its return
through a join wait owe none. -/
theorem AddsOwesLast.returnLacking {a x : Stepping} (h : AddsOwesLast a x) : AddsOwesLast a (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine forIn_inv (AddsOwesLast a) h fun t _ p hp => ?_
    show AddsOwesLast a (lackingStep x.s t p)
    unfold lackingStep
    split
    · split
      · exact hp.trans (AddsOwes.returnMoved (AddsOwes.refl p)).last
      · exact AddsOwesLast.returnToJoin hp
    · split
      · exact hp.trans (AddsOwes.rejoinAttester (AddsOwes.refl p)).last
      · exact hp

/-! ## The clause -/

/-- C5 at a run's end, over a whole `Settle` (`doc.go`, "A Settle at time t"): after a `Settle`, a task owed for a run
the step ended (a `stopped` `end_step` of the task's task, role and an entry above 0, at index `i`) is one an owe effect
of this step opened after that end, at an entry the release pass or the return pass made. -/
def SettleRunEndOwes (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle →
    ∀ (i : Nat) (g : Effect), (stepFn s e).2[i]? = some g → g.kind = EffectEndStep → g.step.result = ResultStopped →
      0 < g.step.entry → ∀ o ∈ (stepFn s e).1.owed, OwedForRun o g →
        ∃ j h, i < j ∧ (stepFn s e).2[j]? = some h ∧ OwedBy [h] o

theorem step_settle_eq {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by
  simp [step, he, EventSettle, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

/-- C5 at a run's end over a whole `Settle`: the attestation pass and the join pass emit no run-end effect, so a
`stopped` `end_step` is the run-end pass's (`endOverRuns_pass`), which leaves no task owed for its run; and the
release, join and return passes after it owe a task only by an owe effect of theirs (`AddsOwes`, `AddsOwesLast`). -/
theorem settle_run_end_owes : SettleRunEndOwes step := by
  intro s e he i g hg hk hr hpos o ho hfor
  rw [step_settle_eq he] at hg ho ⊢
  simp only [settle] at hg ho ⊢
  have hA := AddsOwes.settleAttestations (AddsOwes.refl { s := s, effects := [], «at» := e.«at» })
  generalize settleAttestations { s := s, effects := [], «at» := e.«at» } = sa at hA hg ho ⊢
  have hR := endOverRuns_pass sa none
  generalize endOverRuns sa none = mid at hR hg ho ⊢
  have hF := AddsOwesLast.returnLacking (AddsOwes.joinCarried (AddsOwes.releaseHeldRetro (AddsOwes.refl mid))).last
  generalize returnLacking (joinCarried (releaseHeldRetro mid)) = fin at hF hg ho ⊢
  obtain ⟨l0, e0, n0, -⟩ := hA
  obtain ⟨m, em, -, -, mc⟩ := hR
  obtain ⟨l2, e2, n2, o2⟩ := hF
  have heff : fin.effects = l0 ++ m ++ l2 := by rw [e2, em, e0, List.nil_append]
  rw [heff] at hg
  have hre : RunEndEffect g := Or.inr ⟨hk, hr⟩
  by_cases hi0 : i < l0.length
  · exfalso
    rw [List.append_assoc, List.getElem?_append_left hi0] at hg
    exact (n0 g (List.mem_of_getElem? hg)).1 hre
  by_cases hi1 : i < l0.length + m.length
  · rw [List.getElem?_append_left (by rw [List.length_append]; exact hi1),
      List.getElem?_append_right (Nat.le_of_not_gt hi0)] at hg
    have hgm : g ∈ m := List.mem_of_getElem? hg
    rcases o2 o ho with hmid | hby
    · exact absurd hfor (mc g hgm hk hpos (by rintro ⟨_, hq, _⟩; cases hq) o hmid)
    · obtain ⟨h, hh, rest⟩ := hby
      obtain ⟨k, hkk⟩ := List.mem_iff_getElem?.mp hh
      refine ⟨l0.length + m.length + k, h, by omega, ?_, ⟨h, List.mem_singleton_self _, rest⟩⟩
      rw [heff, List.getElem?_append_right (by rw [List.length_append]; omega), List.length_append]
      simpa using hkk
  · exfalso
    rw [List.getElem?_append_right (by rw [List.length_append]; omega)] at hg
    exact n2 g (List.mem_of_getElem? hg) hre

/-- A `Settle` ends a run of another generation, withdrawing as run end the task still owed for it, and leaves nothing
owed for it: the clause's hypotheses hold of the copy, which owes no task for the run again. -/
theorem settle_run_end_coverage :
    (step C5Witness.overRun (NewSettle 300)).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step C5Witness.overRun (NewSettle 300)).2.any (fun f => f.kind == EffectEndStep &&
      f.step.result == ResultStopped && f.step.entry == 1) ∧
    (step C5Witness.overRun (NewSettle 300)).1.owed = [] := by
  decide +kernel

/-! ## The join-wait cause is exact

C5's `StepMootOK` lets a join of the join-wait reason at a `Settle` answer for a moot of its task's owed work
(`JoinWaitByEvent`, LEGION 2026-12-20 01:54:16Z). `joinWait_moot_exact` states what that join stands for: the step
leaves its task running and waiting for its join (`WaitJoin`) at the join's place, its last implementation step, so its
next move is that join (`Progress.NextMove.join`). No pass before the last emits such a join (`AddsOwes`); the last
emits one only by `returnToJoin`, which writes its task so, and no later read of the pass writes that task again, its
ids distinct (`lacking_loop`). -/

/-- The release of the held retros keeps every task's id (as `Progress.Close.releaseHeldRetro_ids`). -/
theorem releaseHeldRetro_keeps_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (releaseHeldRetro st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let P : Stepping → Prop := fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id)
  unfold Workflow.releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  refine forIn_range_inv P rfl fun ti b hb => ?_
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
  · exact ((SettleFrame.frame_holdRetro b ti _ hold default rfl).1.2.2.1).trans hb
  · have hstep : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hguard
      simpa using hguard.1
    have hlt : ti < b.s.tasks.length := by
      by_cases hn : ti < b.s.tasks.length
      · exact hn
      · have hd0 : b.s.tasks.getD ti default = default := by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none]
        rw [hd0, stepAt_nil rfl] at hstep
        exact absurd hstep (by decide)
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id) =
        b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    have hlt' : ti < (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).getD ti default =
        { b.s.tasks.getD ti default with state := TaskRunning } := C5Frames.getD_set_self hlt
    have hN2 : ((putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id)).Nodup := by
      rw [hids2, hb]; exact hN
    have hidx : taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
        (b.s.tasks.getD ti default).id = (ti, true) := by
      have h1 := C5Frames.taskIndex_nodup hN2 hlt'
      rw [hget] at h1
      exact h1
    have hf : (taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
        (b.s.tasks.getD ti default).id).2 = true := by rw [hidx]
    exact ((SettleFrame.frame_enter _ _ _ _ _ _ hf hN2).1.2.2.1).trans (hids2.trans hb)

/-- The carried joins keep every task's id (as `Progress.Close.joinCarried_ids`). -/
theorem joinCarried_keeps_ids (st : Stepping) : (joinCarried st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let P : Stepping → Prop := fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id)
  unfold Workflow.joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  refine forIn_range_inv P rfl fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  generalize stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at» = q
  obtain ⟨step, ok⟩ := q
  dsimp only
  split
  · exact hb
  · show (putTask b.s.tasks ti { b.s.tasks.getD ti default with joinUnqueued := false }).map (·.id) = _
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with joinUnqueued := false }).map (·.id) =
        b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    exact hids2.trans hb

/-- `T` stands returned through a join wait to the place of the join `g`: running, waiting for its join at `g`'s place,
its last implementation step. -/
def JoinWaitsAt (T : Task) (g : Effect) : Prop :=
  T.state = TaskRunning ∧ T.wait = WaitJoin ∧ T.«at» = g.join.place ∧ g.join.place = lastImplementation T

/-- The settle's return of a task (`returnMoved`) writes at most the task at its id's index. -/
theorem returnMoved_frame (p : Stepping) (id : String) (why : FailedInput)
    (hk : (taskIndex p.s.tasks id).1 < p.s.tasks.length) :
    (returnMoved p id why).s.tasks.map (·.id) = p.s.tasks.map (·.id) ∧
      ∀ j, j ≠ (taskIndex p.s.tasks id).1 →
        (returnMoved p id why).s.tasks.getD j default = p.s.tasks.getD j default := by
  have hmw : ∀ (Y : Stepping) (n : Nat), (markAgentWait Y n id why).s.tasks = Y.s.tasks := fun Y n => by
    obtain ⟨ws, hw⟩ := markAgentWait_eq Y n id why
    rw [hw]
  have hself := Rows.taskIndex_getD_self p.s.tasks id
  unfold Workflow.returnMoved
  dsimp only
  rw [hmw]
  dsimp only
  have hq := C5Reach.leftFrom_tasks p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
    (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
  generalize Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
    (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) = q at hq ⊢
  have hmid : (returnedInput p.s id).id = (p.s.tasks.getD (taskIndex p.s.tasks id).1 default).id := rfl
  generalize returnedInput p.s id = moved at hmid ⊢
  generalize hk' : (taskIndex p.s.tasks id).1 = k at hk hmid hself ⊢
  have hids : (putTask q.s.tasks k moved).map (·.id) = p.s.tasks.map (·.id) := by
    rw [hq]; exact SettleFrame.map_id_set hmid.symm
  have hget : (putTask q.s.tasks k moved).getD k default = moved := by
    rw [hq]; exact SettleFrame.getD_set_self hk
  have hidx : (taskIndex (putTask q.s.tasks k moved) moved.id).1 = k := by
    rw [Rows.taskIndex_of_ids _ hids, hmid]; exact hself
  have hkey : Rows.key moved = Rows.key ((putTask q.s.tasks k moved).getD
      (taskIndex (putTask q.s.tasks k moved) moved.id).1 default) := by
    rw [hidx, hget]
  have hframe := Rows.enter_frame { q with s.tasks := putTask q.s.tasks k moved } moved true default "" default hkey
  dsimp only at hframe
  rw [hidx] at hframe
  refine ⟨hframe.ids.trans hids, fun j hj => ?_⟩
  rw [hframe.2.1 j hj, hq]
  exact SettleFrame.getD_set_ne hj

/-- The return through a join wait (`returnToJoin`) writes at most its task, at `ti`, and each join of the join-wait
reason it emits is of that task at `place`, which it writes running and waiting for its join there, on its line. -/
theorem returnToJoin_frame (x : Stepping) (ti : Nat) (place : Int64) (hti : ti < x.s.tasks.length) :
    (returnToJoin x ti place).s.tasks.map (·.id) = x.s.tasks.map (·.id) ∧
      (∀ j, j ≠ ti → (returnToJoin x ti place).s.tasks.getD j default = x.s.tasks.getD j default) ∧
      ∃ l, (returnToJoin x ti place).effects = x.effects ++ l ∧ ∀ g ∈ l, WaitJoinEffect g →
        g.join.task = (x.s.tasks.getD ti default).id ∧ g.join.place = place ∧
        ((returnToJoin x ti place).s.tasks.getD ti default).state = TaskRunning ∧
        ((returnToJoin x ti place).s.tasks.getD ti default).wait = WaitJoin ∧
        ((returnToJoin x ti place).s.tasks.getD ti default).«at» = place ∧
        ((returnToJoin x ti place).s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line := by
  unfold Workflow.returnToJoin
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact ⟨rfl, fun _ _ => rfl, [], by simp, by simp⟩
  · simp only [emit_eq, mootOwed_eq, putTask]
    refine ⟨SettleFrame.map_id_set rfl, fun j hj => SettleFrame.getD_set_ne hj, _, List.append_assoc _ _ _,
      fun g hg hw => ?_⟩
    rcases List.mem_append.mp hg with hg | hg
    · exact absurd ((mem_emitted_moot hg).1.symm.trans hw.1) (by decide)
    · rw [List.mem_singleton] at hg
      subst hg
      rw [SettleFrame.getD_set_self hti]
      exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- The rejoin (`rejoinAttester`) writes at most the task at `ti`. -/
theorem rejoinAttester_frame' (x : Stepping) (ti : Nat) :
    (rejoinAttester x ti).s.tasks.map (·.id) = x.s.tasks.map (·.id) ∧
      ∀ j, j ≠ ti → (rejoinAttester x ti).s.tasks.getD j default = x.s.tasks.getD j default := by
  unfold Workflow.rejoinAttester
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run, clearRejoinedRound_eq]
  split
  · exact ⟨rfl, fun _ _ => rfl⟩
  · simp only [emit_eq, mootOwed_eq, putTask]
    exact ⟨SettleFrame.map_id_set rfl, fun j hj => SettleFrame.getD_set_ne hj⟩

/-- One read of the settle's last pass (`lackingStep`) of a task `t` the stepping holds: it writes at most `t`'s index,
and each join of the join-wait reason it emits is of `t`, which it leaves waiting for that join (`JoinWaitsAt`). -/
theorem lackingStep_frame (s0 : State) (t : Task) (p : Stepping) (hf : t.id ∈ p.s.tasks.map (·.id)) :
    (lackingStep s0 t p).s.tasks.map (·.id) = p.s.tasks.map (·.id) ∧
      (∀ j, j ≠ (taskIndex p.s.tasks t.id).1 →
        (lackingStep s0 t p).s.tasks.getD j default = p.s.tasks.getD j default) ∧
      ∃ l, (lackingStep s0 t p).effects = p.effects ++ l ∧ ∀ g ∈ l, WaitJoinEffect g → g.join.task = t.id ∧
        JoinWaitsAt ((lackingStep s0 t p).s.tasks.getD (taskIndex p.s.tasks t.id).1 default) g := by
  obtain ⟨hk, hid⟩ := Rows.taskIndex_mem hf
  have hno : ∀ {y : Stepping}, AddsOwes p y → ∃ l, y.effects = p.effects ++ l ∧ ∀ g ∈ l, ¬ WaitJoinEffect g := by
    intro y hy
    obtain ⟨l, el, nl, -⟩ := hy
    exact ⟨l, el, fun g hg => (nl g hg).2⟩
  unfold lackingStep
  split
  · split
    · obtain ⟨h1, h2⟩ := returnMoved_frame p t.id (lackingWhy s0 t (lackingTask p t)) hk
      obtain ⟨l, el, nl⟩ := hno (AddsOwes.returnMoved (AddsOwes.refl p))
      exact ⟨h1, h2, l, el, fun g hg hw => absurd hw (nl g hg)⟩
    · obtain ⟨h1, h2, l, el, hl⟩ := returnToJoin_frame p _ (lastImplementation (lackingTask p t)) hk
      refine ⟨h1, h2, l, el, fun g hg hw => ?_⟩
      obtain ⟨ht, hpl, hst, hwt, hat, hline⟩ := hl g hg hw
      refine ⟨ht.trans hid, hst, hwt, hat.trans hpl.symm, ?_⟩
      rw [hpl, lastImplementation_line hline]
  · split
    · obtain ⟨h1, h2⟩ := rejoinAttester_frame' p (taskIndex p.s.tasks t.id).1
      obtain ⟨l, el, nl⟩ := hno (AddsOwes.rejoinAttester (AddsOwes.refl p))
      exact ⟨h1, h2, l, el, fun g hg hw => absurd hw (nl g hg)⟩
    · exact ⟨rfl, fun _ _ => rfl, [], by simp, by simp⟩

/-- The body of the settle's last pass's loop (`returnLacking_eq`). -/
abbrev lackingBody (s0 : State) (t : Task) (p : Stepping) : Id (ForInStep Stepping) :=
  pure (ForInStep.yield (lackingStep s0 t p))

/-- What the settle's last pass, from `D`, leaves of each join of the join-wait reason before it reads the tasks `l`:
a join `D` held, or one of a task none of `l` names, which stands returned through a join wait to it. -/
def LackInv (D : Stepping) (l : List Task) (p : Stepping) : Prop :=
  ∀ g ∈ p.effects, WaitJoinEffect g → g ∈ D.effects ∨ g.join.task ∉ l.map (·.id) ∧
    ∃ k < p.s.tasks.length, (p.s.tasks.getD k default).id = g.join.task ∧ JoinWaitsAt (p.s.tasks.getD k default) g

/-- The loop of the settle's last pass over tasks of distinct ids, each held by the stepping: it keeps the ids, and
leaves each join of the join-wait reason it emits standing (`LackInv`). -/
theorem lacking_loop (D : Stepping) (l : List Task) : ∀ p : Stepping, (l.map (·.id)).Nodup →
    (∀ t ∈ l, t.id ∈ p.s.tasks.map (·.id)) → LackInv D l p →
    (Id.run (forIn l p (lackingBody D.s))).s.tasks.map (·.id) = p.s.tasks.map (·.id) ∧
      LackInv D [] (Id.run (forIn l p (lackingBody D.s))) := by
  induction l with
  | nil => exact fun p _ _ h => ⟨rfl, h⟩
  | cons t l ih =>
    intro p hN hm h
    have hcons : Id.run (forIn (t :: l) p (lackingBody D.s)) =
        Id.run (forIn l (lackingStep D.s t p) (lackingBody D.s)) := by
      rw [List.forIn_cons]; rfl
    rw [hcons]
    obtain ⟨hnot, hNl⟩ := List.nodup_cons.mp (by simpa only [List.map_cons] using hN)
    have hm0 := hm t List.mem_cons_self
    obtain ⟨hk, hid⟩ := Rows.taskIndex_mem hm0
    obtain ⟨hids, hfr, l', hl', hnew⟩ := lackingStep_frame D.s t p hm0
    have hlen := SettleFrame.length_of_ids hids
    have hinv : LackInv D l (lackingStep D.s t p) := by
      intro g hg hw
      rw [hl'] at hg
      rcases List.mem_append.mp hg with hg | hg
      · rcases h g hg hw with hD | ⟨hX, k, hkl, hkid, hJ⟩
        · exact Or.inl hD
        · have hne : k ≠ (taskIndex p.s.tasks t.id).1 := by
            rintro rfl
            apply hX
            rw [← hkid, hid]
            simp
          refine Or.inr ⟨fun hl => hX (by simp only [List.map_cons]; exact List.mem_cons_of_mem _ hl), k,
            by rw [hlen]; exact hkl, ?_, ?_⟩
          · rw [hfr k hne]; exact hkid
          · rw [hfr k hne]; exact hJ
      · obtain ⟨htask, hJ⟩ := hnew g hg hw
        refine Or.inr ⟨by rw [htask]; exact hnot, (taskIndex p.s.tasks t.id).1, by rw [hlen]; exact hk, ?_, hJ⟩
        rw [getD_id_of_ids hids, hid, htask]
    have hm' : ∀ u ∈ l, u.id ∈ (lackingStep D.s t p).s.tasks.map (·.id) := fun u hu => by
      rw [hids]; exact hm u (List.mem_cons_of_mem _ hu)
    obtain ⟨h1, h2⟩ := ih (lackingStep D.s t p) hNl hm' hinv
    exact ⟨h1.trans hids, h2⟩

/-- The settle's last pass from a stepping of distinct task ids: each join of the join-wait reason among its effects
is one the stepping held, or one of a task it leaves standing returned through a join wait to that join. -/
theorem returnLacking_waitJoin (D : Stepping) (hN : (D.s.tasks.map (·.id)).Nodup) :
    ∀ g ∈ (returnLacking D).effects, WaitJoinEffect g → g ∈ D.effects ∨
      ∃ k < (returnLacking D).s.tasks.length, ((returnLacking D).s.tasks.getD k default).id = g.join.task ∧
        JoinWaitsAt ((returnLacking D).s.tasks.getD k default) g := by
  rw [returnLacking_eq]
  split
  · exact fun g hg _ => Or.inl hg
  · intro g hg hw
    rcases (lacking_loop D D.s.tasks D hN (fun t ht => List.mem_map_of_mem ht)
        (fun g hg _ => Or.inl hg)).2 g hg hw with h | ⟨-, h⟩
    · exact Or.inl h
    · exact Or.inr h

/-- **C5's join-wait cause is exact** (`JoinWaitByEvent`, LEGION 2026-12-20 01:54:16Z), over a step function: at a
state whose task ids are distinct (`C5Frames.DistinctTasks`, the workflow State's input contract), a step moot by
`EntrySuperseded` of an owed task `o` that a `join` of the step answers for by the join-wait cause (of `o`'s task, of
the join-wait reason, at the place `JoinWaitByEvent` names) is answered by that task's return through a join wait: the
step leaves the task of `o`'s id running and waiting for its join (`WaitJoin`), so its next move is that join
(`Progress.NextMove.join`), at the join's place, its last implementation step. -/
def JoinWaitMootExact (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), C5Frames.DistinctTasks s →
    ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot → ∀ (o : Owed) (g : Effect),
      f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                 episode := o.effect, by_ := Core.EntrySuperseded } →
      g ∈ (stepFn s e).2 → g.kind = EffectJoin → g.join.task = o.task → g.join.reason = movedHeadJoinReason →
      JoinWaitByEvent s e o.task g.join.place →
      ∃ t ∈ (stepFn s e).1.tasks, t.id = o.task ∧ t.state = TaskRunning ∧ t.wait = WaitJoin ∧
        t.«at» = g.join.place ∧ g.join.place = lastImplementation t

/-- The copy's `step` meets `JoinWaitMootExact`. -/
theorem joinWait_moot_exact : JoinWaitMootExact step := by
  intro s e hN f _ _ o g _ hg hk ht hr hj
  rw [step_settle_eq hj.1] at hg ⊢
  simp only [settle] at hg ⊢
  have hA := AddsOwes.settleAttestations (AddsOwes.refl { s := s, effects := [], «at» := e.«at» })
  have hAi := (settle_moves_frame { s := s, effects := [], «at» := e.«at» } hN).2.2.2.1
  generalize settleAttestations { s := s, effects := [], «at» := e.«at» } = sa at hA hAi hg ⊢
  have hR := endOverRuns_pass sa none
  have hRt := endOverRuns_tasks sa none
  generalize endOverRuns sa none = mid at hR hRt hg ⊢
  have hNm : (mid.s.tasks.map (·.id)).Nodup := by rw [hRt, hAi]; exact hN
  have hB := AddsOwes.joinCarried (AddsOwes.releaseHeldRetro (AddsOwes.refl mid))
  have hBi := (joinCarried_keeps_ids (releaseHeldRetro mid)).trans (releaseHeldRetro_keeps_ids mid hNm)
  generalize joinCarried (releaseHeldRetro mid) = D at hB hBi hg ⊢
  have hND : (D.s.tasks.map (·.id)).Nodup := by rw [hBi]; exact hNm
  rcases returnLacking_waitJoin D hND g hg ⟨hk, hr⟩ with hgD | ⟨k, hkl, hkid, hs, hw, hat, hpl⟩
  · exfalso
    obtain ⟨l0, e0, n0, -⟩ := hA
    obtain ⟨m, em, hm, -, -⟩ := hR
    obtain ⟨l1, e1, n1, -⟩ := hB
    rw [e1, em, e0, List.nil_append] at hgD
    rcases List.mem_append.mp hgD with hgD | hgD
    · rcases List.mem_append.mp hgD with hgD | hgD
      · exact (n0 g hgD).2 ⟨hk, hr⟩
      · rcases hm g hgD with ⟨hk', -⟩ | ⟨hk', -⟩ <;> exact absurd (hk'.symm.trans hk) (by decide)
    · exact (n1 g hgD).2 ⟨hk, hr⟩
  · exact ⟨_, by simp [List.getD_eq_getElem?_getD, hkl], hkid.trans ht, hs, hw, hat, hpl⟩

/-! ## The axioms check -/

/-- info: 'Workflow.AddsOwes.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AddsOwes.settleAttestations
/-- info: 'Workflow.AddsOwes.releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AddsOwes.releaseHeldRetro
/-- info: 'Workflow.AddsOwes.joinCarried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AddsOwes.joinCarried
/-- info: 'Workflow.settle_run_end_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_run_end_owes
/-- info: 'Workflow.settle_run_end_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_run_end_coverage
/-- info: 'Workflow.joinWait_moot_exact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms joinWait_moot_exact

end Workflow
