import Cores.Workflow.C5Starts
import Cores.Workflow.Rows.EnterExact

/-!
# No move tells the owner that a step finished (INFRA-8378 R1)

INFRA-8378 R1 (the owner's answer dispatch://INFRA-6726/ask/e95db2bf-fe4e-451c-9135-7de7116a1c90): no move of the
core tells the owner that a step finished. The phase-finished notice is gone, and no notice replaces it. The move into
the acceptance tells the owner one owner-step notice, the one start of the acceptance. The next role still gets the
step's handoff (its owed task's `report`), and the run's `end_step` keeps the step's record.

- `step_tells_no_phase_finished`: no effect of any step of the copy carries a notice of kind "phase-finished", whatever
  the state and the event. The proof is a walk, as `C5Starts.lean`'s `keeps_step` walks `KeepsStarts`: `Silent st`
  says no effect of `st` carries that notice, and `silent_step` carries it through every function of the copy by the
  head of each term of its body, with the lemma `Silent.f` for each function `f`. An emit keeps it where its effect's
  notice kind is not "phase-finished" (`notice_kind`, read from the literal the copy writes). The writes in place
  (`oweFailedFrom`, `setAgentWaitFailure`, `markAgentWait`) keep every notice.
- `accepting_tells_one_owner_step`: entering a task at its acceptance, where no start is held, adds exactly one effect,
  the owner-step notice to the owner (`Rows.ownerStepOf`: the task, its place, the step's role and its phase, the
  acceptance), and keeps the acceptance's run, owing no task; the move into an acceptance adds exactly that notice and
  the `end_step` of the run of the step it left (`AcceptingMoveTellsOwnerStep`).
- `MoveTellsNoPhaseFinished` and `AcceptingMoveTellsOwnerStep` state the rule over a move (`moveOn`'s signature), so a
  planted move can be refuted: `Faults/PhaseFinishedTold.lean` plants the move of 383d1656, which told the notice.
-/

namespace Workflow.NoPhaseFinished

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The frame -/

/-- No effect of `st` carries a notice of kind "phase-finished", whatever the effect's kind. -/
def Silent (st : Stepping) : Prop := ∀ f ∈ st.effects, f.notice.kind ≠ "phase-finished"

/-- `Silent` of the stepping a `Bool × Stepping` helper returns. -/
def SilentP (p : Bool × Stepping) : Prop := Silent p.2

/-- `Silent` of what a loop's pass hands on. -/
def SilentStep : ForInStep Stepping → Prop
  | .yield y => Silent y
  | .done y => Silent y

/-- `Silent` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def SilentStepM {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Silent z.1
  | .done z => Silent z.1

/-- `Silent` of an early return a loop may hold. -/
def OptSilent (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → SilentP r

/-- `OptSilent` of what a pass of an early-returning loop hands on. -/
def OptSilentStep {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptSilent z.1
  | .done z => OptSilent z.1

theorem default_notice_kind : (default : Effect).notice.kind ≠ "phase-finished" := by decide

theorem Silent.nil {S : State} {t : Core.Time} : Silent { s := S, effects := [], «at» := t } :=
  fun _ h => absurd h List.not_mem_nil

theorem Silent.mk {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : Silent x) (he : E = x.effects) :
    Silent { s := S, effects := E, «at» := t } := by
  subst he
  exact h

theorem Silent.append {x : Stepping} {S : State} {l : List Effect} {t : Core.Time} (h : Silent x)
    (hl : ∀ f ∈ l, f.notice.kind ≠ "phase-finished") : Silent { s := S, effects := x.effects ++ l, «at» := t } := by
  intro f hf
  rcases List.mem_append.mp hf with hf | hf
  · exact h f hf
  · exact hl f hf

theorem Silent.emit {x : Stepping} {f : Effect} (h : Silent x) (hf : f.notice.kind ≠ "phase-finished") :
    Silent (emit x f).2 := by
  rw [emit_eq]
  refine Silent.append h fun g hg => ?_
  rw [List.mem_singleton] at hg
  subst hg
  exact hf

theorem Silent.spend {x : Stepping} {r : Report} (h : Silent x) : Silent (spend x r) := Silent.mk h rfl

theorem Silent.owe {x : Stepping} {k : EffectKind} {o : Owe} (h : Silent x) : Silent (owe x k o) := by
  rw [owe_eq]
  refine Silent.append h fun g hg => ?_
  simp only [owedEffects, List.mem_cons, List.not_mem_nil, or_false] at hg
  rcases hg with rfl | rfl <;> exact default_notice_kind

theorem Silent.closeOwed {x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : Silent x) :
    Silent (closeOwed x m outcome) := by
  rw [closeOwed_eq]
  refine Silent.append h fun g hg => ?_
  obtain ⟨o, -, hg'⟩ := mem_emitted hg
  rw [hg']
  exact default_notice_kind

theorem Silent.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Silent x) :
    Silent (mootOwed x m by_) := by
  rw [mootOwed_eq]
  refine Silent.append h fun g hg => ?_
  obtain ⟨o, -, hg'⟩ := mem_emitted hg
  rw [hg']
  exact default_notice_kind

theorem Silent.tellOwnerStep {x : Stepping} {t : Task} {step : LineStep} (h : Silent x) :
    Silent (tellOwnerStep x t step) := by
  unfold Workflow.tellOwnerStep
  exact Silent.emit h (show NoticeOwnerStep ≠ "phase-finished" by decide)

theorem Silent.forgetRunningAgent {x : Stepping} {task : String} (h : Silent x) :
    Silent (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact Silent.mk h rfl

theorem Silent.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Silent x) :
    Silent (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact Silent.mk h rfl

theorem Silent.rememberHeldRetroAgent {x : Stepping} {task : String} (h : Silent x) :
    Silent (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact Silent.mk h rfl

/-- The return's rewrite of an emitted owe's failed input keeps every notice. -/
theorem Silent.oweFailedFrom {x : Stepping} {«from» : Nat} {id : String} {why : FailedInput} (h : Silent x) :
    Silent { x with effects := oweFailedFrom x.effects «from» id why } := by
  intro g hg
  obtain ⟨f, hf, hs⟩ := mem_strip (oweFailedFrom_strip x.effects «from» id why) hg
  have hn : (strip f).notice = (strip g).notice := congrArg Effect.notice hs
  change f.notice = g.notice at hn
  rw [← hn]
  exact h f hf

theorem Silent.removeAgentWait {x : Stepping} {i : Nat} (h : Silent x) : Silent (removeAgentWait x i) := by
  unfold Workflow.removeAgentWait
  exact Silent.mk h rfl

theorem Silent.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Silent x) :
    Silent (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact Silent.removeAgentWait (Silent.emit h default_notice_kind)

/-- The withdrawals of a task's held starts carry no notice. -/
theorem startWithdrawals_silent {issue : String} {gen : Int64} {task : String} {by_ : Core.Withdrawal} :
    ∀ {last : Core.EffectID} {l : List AgentWaiter}, ∀ f ∈ startWithdrawals issue gen task by_ last l,
      f.notice.kind ≠ "phase-finished"
  | _, [], _, h => absurd h List.not_mem_nil
  | last, w :: ws, f, h => by
    unfold startWithdrawals at h
    split at h
    · rcases List.mem_cons.mp h with rfl | h
      · exact default_notice_kind
      · exact startWithdrawals_silent f h
    · exact startWithdrawals_silent f h

theorem Silent.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Silent x) :
    Silent (mootAgentTask x task by_) := by
  have hspec := mootAgentTask_spec x task by_
  rw [hspec]
  exact Silent.append h fun f hf => startWithdrawals_silent f hf

theorem Silent.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Silent x) :
    Silent (setAgentWaitFailure x episode failed) := by
  intro f hf
  rw [setAgentWaitFailure_effects] at hf
  exact h f hf

theorem Silent.markAgentWait {q : Stepping} {from_ : Nat} {id : String} {why : FailedInput} (h : Silent q) :
    Silent (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact Silent.mk h rfl

/-! ### Through the copy's `do` blocks: the steps `keeps_step` takes for `KeepsStarts` (`C5Starts.lean`) -/

theorem silent_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : Silent x) (hy : Silent y) :
    Silent (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem silent_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Silent m)
    (hk : ∀ y, Silent y → Silent (k y)) : Silent (m >>= k) := hk _ hm

theorem silentP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Silent m)
    (hk : ∀ y, Silent y → SilentP (k y)) : SilentP (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem silent_pure {x : Stepping} (h : Silent x) : Silent (Pure.pure x : Id Stepping) := h

theorem silent_run {x : Id Stepping} (h : Silent x) : Silent (Id.run x) := h

theorem silentP_run {x : Id (Bool × Stepping)} (h : SilentP x) : SilentP (Id.run x) := h

theorem silentP_pure {x : Stepping} {b : Bool} (h : Silent x) : SilentP (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem silentP_mk {x : Stepping} {b : Bool} (h : Silent x) : SilentP (b, x) := h

theorem silentP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : SilentP x) (hy : SilentP y) :
    SilentP (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem silent_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Silent init) (hf : ∀ x ∈ l, ∀ y, Silent y → SilentStep (f x y)) : Silent (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem silent_forIn_range {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Silent init) (hf : ∀ x, ∀ y, Silent y → SilentStep (f x y)) : Silent (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact silent_forIn h0 fun x _ y hy => hf x y hy

theorem silent_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Silent init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Silent y.1 → SilentStepM (f x y)) : Silent (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem silent_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : Silent (Id.run m).1) (hk : ∀ y : Stepping × β, Silent y.1 → Silent (k y)) : Silent (m >>= k : Id Stepping) :=
  hk _ hm

theorem silentStepM_yield {β : Type} {x : Stepping} {b : β} (h : Silent x) :
    SilentStepM (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem silentStepM_done {β : Type} {x : Stepping} {b : β} (h : Silent x) :
    SilentStepM (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem silentStepM_yield_var {β : Type} {y : Stepping × β} (h : Silent y.1) :
    SilentStepM (Pure.pure (ForInStep.yield y) : Id _) := h

theorem silentStepM_done_var {β : Type} {y : Stepping × β} (h : Silent y.1) :
    SilentStepM (Pure.pure (ForInStep.done y) : Id _) := h

theorem silentStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Silent m)
    (hk : ∀ y, Silent y → SilentStep (k y)) : SilentStep (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem silentStep_yield {y : Stepping} (h : Silent y) : SilentStep (Pure.pure (ForInStep.yield y) : Id _) := h

theorem silentStep_done {y : Stepping} (h : Silent y) : SilentStep (Pure.pure (ForInStep.done y) : Id _) := h

theorem silentStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : SilentStep x)
    (hy : SilentStep y) : SilentStep (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optSilent_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptSilent init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptSilent y.1 → OptSilentStep (f x y)) :
    OptSilent (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem silentP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptSilent (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptSilent y.1 → SilentP (k y)) :
    SilentP (m >>= k : Id (Bool × Stepping)) :=
  hk _ hm

theorem optSilentStep_done {β : Type} {x : Stepping} {b : Bool} {c : β} (h : Silent x) :
    OptSilentStep (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optSilentStep_yield_none {β : Type} {c : β} : OptSilentStep (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optSilentStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptSilent o) :
    OptSilentStep (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optSilent_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptSilent o) (hr : o = some r) :
    SilentP (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optSilent_none : OptSilent none := by
  intro r hr
  cases hr

set_option hygiene false in
/-- The notice kind of an effect the copy writes as a literal (or as `roundEffect`): not "phase-finished". -/
macro "notice_kind" : tactic => `(tactic| first
  | exact default_notice_kind
  | ((try dsimp only [roundEffect]); decide)
  | simp (config := { decide := true }) [roundEffect])

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `Silent`, `SilentP`, `SilentStep`, `SilentStepM`, `OptSilent` or `OptSilentStep` by the head of the
term the goal names: `keeps_step`'s dispatch (`C5Starts.lean`), with the lemma `Silent.f` for each function `f` of the
copy, `Silent.emit` with the notice kind of the literal it emits (`notice_kind`), the return's rewrite of an emitted owe
(`Silent.oweFailedFrom`), and the stepping a step begins with (`Silent.nil`). -/
elab "silent_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "silent_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.NoPhaseFinished.Silent || pred == some ``Workflow.NoPhaseFinished.SilentP ||
      pred == some ``Workflow.NoPhaseFinished.SilentStep || pred == some ``Workflow.NoPhaseFinished.SilentStepM ||
      pred == some ``Workflow.NoPhaseFinished.OptSilent || pred == some ``Workflow.NoPhaseFinished.OptSilentStep do
    throwError "silent_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.NoPhaseFinished.OptSilent then
    evalTactic (← `(tactic| first | exact optSilent_none | apply optSilent_forIn))
    return
  if pred == some ``Workflow.NoPhaseFinished.SilentStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply silentStepM_done_var; assumption) | apply silentStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply silentStepM_yield_var; assumption) | apply silentStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.NoPhaseFinished.OptSilentStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optSilentStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optSilentStep_yield_none | apply optSilentStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.NoPhaseFinished.Silent then `(tactic| first | apply silent_ite | split)
      else if pred == some ``Workflow.NoPhaseFinished.SilentP then `(tactic| first | apply silentP_ite | split)
      else if pred == some ``Workflow.NoPhaseFinished.SilentStep then `(tactic| first | apply silentStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.NoPhaseFinished.SilentP then
          `(tactic| first | apply silentP_bind | apply silentP_bind_early)
        else if pred == some ``Workflow.NoPhaseFinished.SilentStep then `(tactic| apply silentStep_bind)
        else `(tactic| first | apply silent_bind | apply silent_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply silent_forIn | apply silent_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply silent_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.NoPhaseFinished.SilentP then `(tactic| apply silentP_run)
        else `(tactic| apply silent_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.NoPhaseFinished.SilentStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply silentStep_yield)
          | _ => `(tactic| apply silentStep_done)
        else if pred == some ``Workflow.NoPhaseFinished.SilentP then
          if x.appArg!.isFVar then `(tactic| (apply optSilent_some <;> assumption)) else `(tactic| apply silentP_pure)
        else `(tactic| apply silent_pure)
      else if c == ``Prod.mk then `(tactic| apply silentP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine Silent.emit ?_ (by notice_kind))
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.NoPhaseFinished.Silent c'.componentsRev.head!.toString)
          `(tactic| (show SilentP _; apply $lemma))
        | none => throwError "silent_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        if (x.getArg! 1).isAppOf ``Workflow.oweFailedFrom then `(tactic| apply Silent.oweFailedFrom)
        else if (x.getArg! 1).isAppOf ``List.nil then `(tactic| first | exact Silent.nil | refine Silent.mk ?_ rfl)
        else `(tactic| refine Silent.mk ?_ rfl)
      else do
        let lemma := mkIdent (Name.str `Workflow.NoPhaseFinished.Silent c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "silent_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem Silent.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Silent x) : Silent (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' silent_step

theorem Silent.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Silent x) :
    Silent (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' silent_step

theorem Silent.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Silent x) : Silent (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' silent_step

theorem Silent.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Silent x) :
    SilentP (holdsStart x t mb c n) := by
  show SilentP _
  ok_unfold [Workflow.holdsStart]
  repeat' silent_step

theorem Silent.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : Silent x) :
    Silent (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' silent_step

theorem Silent.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Silent x) :
    Silent (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : Silent pre := by
    subst hpre
    repeat' silent_step
  clear hpre
  repeat' silent_step

theorem Silent.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : Silent x) : Silent (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' silent_step

theorem Silent.waitAttestation {x : Stepping} {ti : Nat} (h : Silent x) : Silent (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' silent_step

theorem Silent.tellInputHead {x : Stepping} {input source verdict head : String} (h : Silent x) :
    Silent (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' silent_step

theorem Silent.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : Silent x) :
    Silent (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' silent_step

theorem Silent.finishPass {x : Stepping} (h : Silent x) : Silent (finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' silent_step

theorem Silent.finishRounds : ∀ {n : Nat} {x : Stepping}, Silent x → Silent (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := Silent.finishPass h
    dsimp only
    split
    · exact h1
    · exact Silent.finishRounds h1

theorem Silent.finishAttested {x : Stepping} (h : Silent x) : Silent (finishAttested x) := Silent.finishRounds h

theorem Silent.mergeAttested {x : Stepping} {ti : Nat} (h : Silent x) : SilentP (mergeAttested x ti) := by
  show SilentP _
  ok_unfold [Workflow.mergeAttested]
  repeat' silent_step

theorem Silent.passAttested {x : Stepping} {ti : Nat} (h : Silent x) : SilentP (passAttested x ti) := by
  show SilentP _
  ok_unfold [Workflow.passAttested]
  repeat' silent_step

theorem Silent.rejoinAttester {x : Stepping} {ti : Nat} (h : Silent x) : Silent (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' silent_step

theorem Silent.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Silent x) :
    Silent (moveOn x ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' silent_step

theorem Silent.reenterReview {x : Stepping} {ti : Nat} (h : Silent x) : Silent (reenterReview x ti) := by
  ok_unfold [Workflow.reenterReview]
  repeat' silent_step

theorem Silent.settlePass {x : Stepping} (h : Silent x) : Silent (settlePass x) := by
  ok_unfold [Workflow.settlePass]
  repeat' silent_step

theorem Silent.settleAttestations {x : Stepping} (h : Silent x) : Silent (settleAttestations x) :=
  SettleRepeat.settle_inv2 Silent (fun _ _ hx => Silent.rejoinAttester hx) (fun _ hx => Silent.settlePass hx) x h

theorem Silent.releaseHeldRetro {x : Stepping} (h : Silent x) : Silent (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' silent_step

theorem Silent.joinCarried {x : Stepping} (h : Silent x) : Silent (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' silent_step

theorem Silent.endOverRuns {x : Stepping} {starting : Option StartPlace} (h : Silent x) :
    Silent (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' silent_step

theorem Silent.keepAttestations {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Silent x) :
    Silent (keepAttestations x ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' silent_step

theorem Silent.mergerCompleted {x : Stepping} {r : Report} {entry : Run} (h : Silent x) :
    Silent (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' silent_step

theorem Silent.tellLateReview {x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Silent x) :
    Silent (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' silent_step

theorem Silent.tellPullRequestAtAnotherHead {x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : Silent x) : Silent (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' silent_step

theorem Silent.tellStuckMergeState {x : Stepping} {t : Task} {row : Row} {r : Round} (h : Silent x) :
    Silent (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' silent_step

theorem Silent.tellReviewerOnce {x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Silent x) : Silent (tellReviewerOnce x t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' silent_step

theorem Silent.openRound {x : Stepping} {ti : Nat} {w : StepRecord} (h : Silent x) : Silent (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' silent_step

theorem Silent.stuckRound {x : Stepping} {t : Task} {row : Row} {before r : Round} (h : Silent x) :
    Silent (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' silent_step

theorem Silent.tellRejection {x : Stepping} {t : Task} {row : Row} {other : Nat} (h : Silent x) :
    Silent (tellRejection x t row other) := by
  unfold Workflow.tellRejection
  split
  · exact Silent.tellReviewerOnce h
  · exact h

theorem Silent.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : Silent x) :
    SilentP (approveAttestation x t row) := by
  show SilentP _
  ok_unfold [Workflow.approveAttestation]
  repeat' silent_step

theorem Silent.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : Silent x) :
    SilentP (rejectedAttestation x t row) := by
  show SilentP _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' silent_step

/-- One failed input's return: its entry, the rewrite of its owe's failed input, then the search for its start. -/
theorem Silent.returnInputStep {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : Silent p) : Silent (returnInputStep p t row carried id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · exact Silent.markAgentWait (Silent.oweFailedFrom (Silent.enter (Silent.mk h rfl)))

/-- The settle's return of a task: its entry, the rewrite of its owe's failed input, then the search for its start. -/
theorem Silent.returnMoved {p : Stepping} {id : String} {why : FailedInput} (h : Silent p) :
    Silent (returnMoved p id why) := by
  unfold Workflow.returnMoved
  dsimp only
  exact Silent.markAgentWait (Silent.oweFailedFrom (Silent.enter (Silent.mk h rfl)))

/-- The settle's last pass. -/
theorem Silent.returnLacking {x : Stepping} (h : Silent x) : Silent (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine forIn_inv Silent h fun t _ p hp => ?_
    show Silent (lackingStep x.s t p)
    unfold lackingStep
    split
    · exact Silent.returnMoved hp
    · split
      · exact Silent.rejoinAttester hp
      · exact hp

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem Silent.returnAttested {x : Stepping} {ti : Nat} {c : Handoff} (h : Silent x) :
    SilentP (returnAttested x ti c) := by
  show Silent (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv Silent ?_ fun _ _ p hp => Silent.returnInputStep hp
  unfold failedTells
  exact forIn_inv Silent (Silent.waitAttestation h) fun _ _ p hp => Silent.tellInputHead hp

theorem Silent.returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : Silent x) : Silent (returnWork x ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' silent_step

theorem Silent.settleRound {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Silent x) : Silent (settleRound x ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' silent_step

/-! ## The events -/

/-- No effect of the output carries a notice of kind "phase-finished". -/
def SilentOut (out : State × List Effect) : Prop := ∀ f ∈ out.2, f.notice.kind ≠ "phase-finished"

theorem silentOut_nil {S : State} : SilentOut (S, []) := fun _ h => absurd h List.not_mem_nil

theorem silentOut_of {X : Stepping} (h : Silent X) : SilentOut (X.s, X.effects) := h

theorem silentOut_refuse {X : Stepping} {status : Int64} {code w : String} (h : Silent X) :
    SilentOut (refuse X status code w) :=
  silentOut_of (Silent.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h
    default_notice_kind)

theorem silentOut_refuseSpent {X : Stepping} {r : Report} {code w : String} (h : Silent X) :
    SilentOut (refuseSpent X r code w) :=
  silentOut_refuse (Silent.spend h)

theorem silentOut_ite {p : Prop} [Decidable p] {a b : Id (State × List Effect)} (ha : SilentOut a.run)
    (hb : SilentOut b.run) : SilentOut (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem silentOut_settle {st : Stepping} (h : Silent st) :
    SilentOut (pure (report.settleStep st) : Id (State × List Effect)).run :=
  silentOut_of (Silent.settleAttestations h)

theorem silentOut_settle' {st : Stepping} (h : Silent st) : SilentOut (report.settleStep st) :=
  silentOut_of (Silent.settleAttestations h)

-- The unfolding of `report` carries the case's facts into a long term; it needs the room, as `C5Reach.lean`'s does.
set_option maxHeartbeats 1000000 in
/-- A taken report of the task's current run (`C5Reach.report_takenAt_current`'s walk). -/
theorem report_silent_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    SilentOut (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  obtain ⟨f0, f1, f2, f3⟩ := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, f1, f2, f3, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (with_reducible apply silentOut_ite)
  all_goals first | with_reducible apply silentOut_settle | with_reducible apply silentOut_settle'
  all_goals repeat' silent_step

set_option maxHeartbeats 1000000 in
/-- A taken report not of the task's current run (`C5Reach.report_takenAt_left`'s walk). -/
theorem report_silent_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    SilentOut (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  obtain ⟨f0, f1, f2, f3⟩ := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, f1, f2, f3, g1, g2, g3, fc, l1,
    l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (with_reducible apply silentOut_ite)
  all_goals first | with_reducible apply silentOut_settle | with_reducible apply silentOut_settle'
  all_goals repeat' silent_step

theorem silentOut_report (s : State) (t : Core.Time) (r : Report) : SilentOut (report s t r) := by
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact silentOut_refuse Silent.nil
  · rw [report_appliedSame h]
    exact silentOut_nil
  · rw [report_changedRetry h]
    exact silentOut_refuse Silent.nil
  · rw [report_writeFailed h]
    exact silentOut_refuse Silent.nil
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]
      exact silentOut_nil
    · rw [h1]
      exact silentOut_refuse Silent.nil
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact silentOut_refuseSpent Silent.nil
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact silentOut_refuseSpent Silent.nil
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact silentOut_refuse Silent.nil
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact silentOut_refuse Silent.nil
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    refine silentOut_refuse ?_
    repeat' silent_step
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact silentOut_refuseSpent Silent.nil
    · rw [hw]
      exact silentOut_refuse Silent.nil
  · by_cases hC : Current s r
    · exact report_silent_current h hC
    · exact report_silent_left h hC

theorem silentOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) :
    SilentOut (pullRequestEvent s t p) := by
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact silentOut_nil
    | (refine silentOut_of ?_
       repeat' silent_step)

theorem silentOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    SilentOut (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact silentOut_nil
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact silentOut_nil
      | (refine silentOut_of ?_
         repeat' silent_step)

theorem silentOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) : SilentOut (awaitAgent s t start) := by
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), t) f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters t (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact silentOut_nil
    | (rename_i r hr
       have hrs := key _ r (fun w b => by
         dsimp only [Id.run, pure, bind]
         repeat' split
         all_goals dsimp only [ForInStep.value]
         all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
       subst hrs
       exact silentOut_nil)
    | (refine silentOut_of ?_
       repeat' silent_step)

/-- Every step of the copy, at every state and event: no effect carries a notice of kind "phase-finished". -/
theorem step_silent (s : State) (e : Event) : SilentOut (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact silentOut_report _ _ _
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact silentOut_of (Silent.closeOwed Silent.nil)
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact silentOut_pullRequestEvent _ _ _
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact silentOut_agentAvailable _ _ _ _
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact silentOut_awaitAgent _ _ _
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact silentOut_of (Silent.returnLacking (Silent.joinCarried (Silent.releaseHeldRetro
      (Silent.endOverRuns (Silent.settleAttestations Silent.nil)))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact silentOut_of (Silent.endOverRuns Silent.nil)
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact silentOut_agentAvailable _ _ _ _
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact silentOut_nil

/-! ## The move into the acceptance -/

/-- `enter` at the task's acceptance, where the open children hold no start: the acceptance's run kept, and the
owner-step notice told (`tellOwnerStep`), on the stepping that only forgets the task's running agent. -/
theorem enter_accepting_eq (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (k : Nat) (hkk : (taskIndex st.s.tasks t.id).1 = k) (hget : st.s.tasks.getD k default = t)
    (ha : (stepAt t t.«at»).1.phase = Accepting) (hc : childrenHold st t ended.phase = false) :
    enter st t mb c reason ended =
      tellOwnerStep { forgetRunningAgent st t.id with s.runs := putRun st.s.runs { (default : Run) with
        task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := (stepAt t t.«at»).1.claim } }
        t (stepAt t t.«at»).1 := by
  have hr : (stepAt t t.«at»).1.phase ≠ Retro := by rw [ha]; decide
  have hm : (stepAt t t.«at»).1.phase ≠ Merging := by rw [ha]; decide
  have hidx : (taskIndex (forgetRunningAgent st t.id).s.tasks t.id).1 = k := by
    rw [Workflow.forgetRunningAgent_tasks, hkk]
  have hre : (forgetRunningAgent st t.id).s.tasks.getD (taskIndex (forgetRunningAgent st t.id).s.tasks t.id).1
      default = t := by rw [hidx, Workflow.forgetRunningAgent_tasks, hget]
  have ha' : ((stepAt t t.«at»).1.phase == Accepting) = true := by rw [ha]; decide
  have hcl := Rows.claimOf_working (forgetRunningAgent st t.id).s t t.«at» hr
  have hruns : (forgetRunningAgent st t.id).s.runs = st.s.runs := by
    obtain ⟨ra, hra, -, -⟩ := Rows.EnterExact.forget_eq st t.id
    rw [hra]
  unfold Workflow.enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  rw [Rows.EnterExact.holdsStart_working _ t mb c ended hr hm, Rows.EnterExact.childrenHold_forget, hc]
  simp only [Bool.false_eq_true, ↓reduceIte, hre, hcl, ha', hruns]

/-- The run's end a move writes: `worked`, passed unless it names another result (`moveOn`). -/
def endOf (worked : StepRecord) : StepRecord :=
  if worked.result == "" then { worked with result := ResultPassed } else worked

/-- A move of the task at `ti` into its acceptance where no start is held: the task at `ti` is the one its id finds, its
next place is a place of its line and the acceptance, and the open children do not hold that start. Its attestation
then holds nothing (`passAttested_into`). -/
structure AcceptingMove (st : Stepping) (ti : Nat) (ended : Notice) : Prop where
  bound : ti < st.s.tasks.length
  found : (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti
  inLine : ¬ ((st.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (st.s.tasks.getD ti default).line.length)
  accepting : (stepAt (st.s.tasks.getD ti default) ((st.s.tasks.getD ti default).«at» + 1)).1.phase = Accepting
  free : childrenHold st { st.s.tasks.getD ti default with «at» := (st.s.tasks.getD ti default).«at» + 1 }
    ended.phase = false

/-- The task at `ti` moved to its next place. -/
def moved (st : Stepping) (ti : Nat) : Task :=
  { st.s.tasks.getD ti default with «at» := (st.s.tasks.getD ti default).«at» + 1 }

/-- INFRA-8378 R1 for the move into an acceptance, over a move with `moveOn`'s signature: where no start is held
(`AcceptingMove`), the effects it adds are exactly the owner-step notice of the acceptance (`Rows.ownerStepOf`: to the
owner, the task, its new place, the step's role and its phase, the acceptance) and the `end_step` of the run of the step
it left, which carries that step's record (`endOf worked`). No notice that the step finished. -/
def AcceptingMoveTellsOwnerStep (mv : Stepping → Nat → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti c ended worked, AcceptingMove st ti ended →
    (mv st ti c ended worked).effects = st.effects ++
      [{ noticeOf (Rows.ownerStepOf st (moved st ti) (stepAt (moved st ti) (moved st ti).«at»).1) with
          id := st.s.lastEffect + 1 },
       { (default : Effect) with id := st.s.lastEffect + 1 + 1, kind := EffectEndStep, step := endOf worked }]

/-- INFRA-8378 R1 over a move with `moveOn`'s signature: given effects that carry no notice of kind
"phase-finished", the move adds none, whatever the notice `ended` it is handed for the step it left. -/
def MoveTellsNoPhaseFinished (mv : Stepping → Nat → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti c ended worked, Silent st → Silent (mv st ti c ended worked)

/-- A place whose step is the acceptance is a step place. -/
theorem isStepPlace_of_accepting {t : Task} {p : Int64} (h : (stepAt t p).1.phase = Accepting) :
    isStepPlace t p = true := by
  unfold isStepPlace
  unfold stepAt at h ⊢
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    simp only [hc, Bool.false_eq_true, ↓reduceIte] at h ⊢
    simp only [h]
    decide

/-- Where the task's next place is a step place, the move's attestation holds nothing and emits nothing: it keeps the
stepping, or writes the task at `ti` with its wait cleared and its passed and joined heads read (`passAttested`). -/
theorem passAttested_into (st : Stepping) (ti : Nat)
    (hn : isStepPlace (st.s.tasks.getD ti default) ((st.s.tasks.getD ti default).«at» + 1) = true) :
    ∃ a b : String, passAttested st ti = (false, st) ∨
      passAttested st ti = (false, { st with s.tasks := (putTask st.s.tasks ti
        { st.s.tasks.getD ti default with passedHead := a, joinedHead := b, wait := "" }) }) := by
  unfold Workflow.passAttested
  simp only [Id.run_bind, Id.run_pure, hn, Bool.not_true, Bool.and_false, Bool.or_false, Bool.false_and,
    Bool.false_eq_true, ↓reduceIte]
  repeat' split
  all_goals first
    | exact ⟨"", "", Or.inl rfl⟩
    | exact ⟨_, _, Or.inr rfl⟩

/-- The tail of a move into the acceptance: the entry, then the end of the run. -/
theorem enter_end_accepting (X : Stepping) (u : Task) (ti : Nat) (c : Handoff) (ended : Notice) (w : StepRecord)
    (hkk : (taskIndex X.s.tasks u.id).1 = ti) (hget : X.s.tasks.getD ti default = u)
    (ha : (stepAt u u.«at»).1.phase = Accepting) (hc : childrenHold X u ended.phase = false) :
    (emit (enter X u false c "" ended) { (default : Effect) with kind := EffectEndStep, step := w }).2.effects =
      X.effects ++ [{ noticeOf (Rows.ownerStepOf X u (stepAt u u.«at»).1) with id := X.s.lastEffect + 1 },
        { (default : Effect) with id := X.s.lastEffect + 1 + 1, kind := EffectEndStep, step := w }] := by
  rw [enter_accepting_eq X u false c "" ended ti hkk hget ha hc]
  obtain ⟨ra, hra, -, -⟩ := Rows.EnterExact.forget_eq X u.id
  rw [hra]
  unfold Workflow.tellOwnerStep
  rw [emit_eq, emit_eq]
  simp only [List.append_assoc, List.singleton_append]
  rfl

theorem taskIndex_putTask {l : List Task} {i : Nat} {x : Task} {id : String} (h : (l.getD i default).id = id)
    (hx : x.id = id) : taskIndex (putTask l i x) id = taskIndex l id := by
  subst hx
  exact taskIndex_set h

theorem childrenHold_tasks (st : Stepping) (L : List Task) (u : Task) (p : Phase)
    (h : L.length = st.s.tasks.length) : childrenHold { st with s.tasks := L } u p = childrenHold st u p := by
  unfold Workflow.childrenHold
  simp only [h]

/-- The tail of a move into the acceptance, on the tasks `L` with the moved task `u` written at its index `ti`. -/
theorem enter_end_moved (st : Stepping) (L : List Task) (ti : Nat) (u : Task) (c : Handoff) (ended : Notice)
    (w : StepRecord) (hlen : L.length = st.s.tasks.length) (hgetL : (L.getD ti default).id = u.id)
    (hkkL : (taskIndex L u.id).1 = ti) (hti : ti < L.length) (ha : (stepAt u u.«at»).1.phase = Accepting)
    (hc : childrenHold st u ended.phase = false) :
    (emit (enter { st with s.tasks := putTask L ti u } u false c "" ended)
        { (default : Effect) with kind := EffectEndStep, step := w }).2.effects =
      st.effects ++ [{ noticeOf (Rows.ownerStepOf st u (stepAt u u.«at»).1) with id := st.s.lastEffect + 1 },
        { (default : Effect) with id := st.s.lastEffect + 1 + 1, kind := EffectEndStep, step := w }] := by
  have hlenX : (putTask L ti u).length = st.s.tasks.length := by rw [putTask, List.length_set, hlen]
  have hk : (taskIndex (putTask L ti u) u.id).1 = ti := by
    rw [taskIndex_putTask hgetL rfl]
    exact hkkL
  exact enter_end_accepting { st with s.tasks := putTask L ti u } u ti c ended w hk (Rows.putTask_getD_same hti) ha
    (by rw [childrenHold_tasks st _ u ended.phase hlenX]; exact hc)

theorem moveOn_accepting : AcceptingMoveTellsOwnerStep moveOn := by
  intro st ti c ended worked h
  obtain ⟨hti, hkk, hin, hac, hfree⟩ := h
  obtain ⟨a, b, hp⟩ := passAttested_into st ti (isStepPlace_of_accepting hac)
  unfold Workflow.moveOn
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  rcases hp with hp | hp
  · rw [hp]
    simp only [Bool.false_eq_true, ↓reduceIte, hin]
    exact Eq.trans (enter_end_moved st _ ti _ c ended _ rfl rfl hkk hti hac hfree) rfl
  · rw [hp]
    simp only [Bool.false_eq_true, ↓reduceIte, Rows.putTask_getD_same hti, hin]
    refine Eq.trans (enter_end_moved st _ ti _ c ended _ ?_ ?_ ?_ ?_ hac hfree) rfl
    · simp only [putTask, List.length_set]
    · rw [Rows.putTask_getD_same hti]
    · rw [taskIndex_putTask]
      · exact hkk
      · rfl
      · rfl
    · simp only [putTask, List.length_set]
      exact hti

/-! ## A witness: a planner's move, then an implementer's move into the acceptance -/

namespace Witness

/-- A line of three steps: the planner's, the implementer's, and the owner's acceptance. -/
def line : List LineStep :=
  [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
   { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i" },
   { (default : LineStep) with phase := Accepting, role := Architect, claim := "o" }]

/-- Issue L-7, owned by L-1's architect, whose one task `a` runs at place `p` of `line`; the plan does not attest. -/
def placed (p : Int64) : Stepping :=
  { s := { (default : State) with
      issue := "L-7", owner := "L-1/architect",
      tasks := [{ (default : Task) with id := "a", «at» := p, state := TaskRunning, line }] },
    effects := [], «at» := 100 }

/-- The handoff the step at the task's place hands on. -/
def handoff : Handoff := { (default : Handoff) with word := "plan", body := "the step's handoff" }

/-- The completed row of the step at place `p`, its role `role` and claim `claim`: its record `rec`. -/
def row (p : Int64) (role claim : String) : Row :=
  { (default : Row) with task := "a", place := p, role, claim, record := "rec", summary := "done", completed := 90 }

/-- The run of that step: entry 1. -/
def entry (p : Int64) (role claim : String) : Run :=
  { (default : Run) with task := "a", place := p, role, claim, entry := 1, given := true }

/-- The step the planner's move leaves, at place 1, and the end of its run (`endingOf`). -/
def planned : Notice × StepRecord :=
  endingOf (placed 1).s ((placed 1).s.tasks.getD 0 default) Planning (row 1 Planner "p") (entry 1 Planner "p")

/-- The step the implementer's move leaves, at place 2, and the end of its run. -/
def implemented : Notice × StepRecord :=
  endingOf (placed 2).s ((placed 2).s.tasks.getD 0 default) Implementing (row 2 Implementer "i")
    (entry 2 Implementer "i")

end Witness

open Witness in
/-- The rule's cases occur: the implementer's move of `a` from place 2 into its acceptance meets `AcceptingMove` (so
`accepting_tells_one_owner_step` reads it), and adds exactly the owner-step notice to `L-1/architect` for `a` at place
3, the architect's acceptance, and the `end_step` of the implementer's run with its record `rec`; the planner's move
from place 1 owes the implementer its task, carrying the step's handoff, and ends the planner's run with its record,
telling no notice. -/
theorem accepting_coverage :
    AcceptingMove (placed 2) 0 implemented.1 ∧
    (moveOn (placed 2) 0 handoff implemented.1 implemented.2).effects.map
        (fun f => (f.kind, f.notice.kind, f.step.record)) =
      [(EffectNotice, NoticeOwnerStep, ""), (EffectEndStep, "", "rec")] ∧
    ((moveOn (placed 2) 0 handoff implemented.1 implemented.2).effects.map (·.notice)).head? =
      some (Rows.ownerStepOf (placed 2) (moved (placed 2) 0) (Witness.line.getD 2 default)) ∧
    (Rows.ownerStepOf (placed 2) (moved (placed 2) 0) (Witness.line.getD 2 default)).to = "L-1/architect" ∧
    (Rows.ownerStepOf (placed 2) (moved (placed 2) 0) (Witness.line.getD 2 default)).place = 3 ∧
    (Rows.ownerStepOf (placed 2) (moved (placed 2) 0) (Witness.line.getD 2 default)).phase = Accepting ∧
    (moveOn (placed 1) 0 handoff planned.1 planned.2).effects.map (fun f => (f.kind, f.notice.kind, f.step.record)) =
      [(EffectOweTask, "", ""), (EffectOpen, "", ""), (EffectEndStep, "", "rec")] ∧
    ((moveOn (placed 1) 0 handoff planned.1 planned.2).effects.map (fun f => (f.owe.role, f.owe.report))).head? =
      some (Implementer, handoff) := by
  refine ⟨⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  all_goals decide +kernel

end Workflow.NoPhaseFinished

namespace Workflow

open NoPhaseFinished

/-- INFRA-8378 R1: no step of the copy tells the owner that a step finished. At every state and every event, no effect
of the step carries a notice of kind "phase-finished". -/
theorem step_tells_no_phase_finished :
    ∀ (s : State) (e : Event), ∀ f ∈ (step s e).2, f.notice.kind ≠ "phase-finished" :=
  fun s e => step_silent s e

/-- The rule over a move: the copy's `moveOn` tells no phase-finished notice, whatever notice it is handed for the
step it left. -/
theorem move_tells_no_phase_finished : MoveTellsNoPhaseFinished moveOn :=
  fun _ _ _ _ _ h => Silent.moveOn h

/-- INFRA-8378 R1 at the acceptance. Entering a task at its acceptance (`k` its index, the open children holding no
start there) adds exactly one effect, the owner-step notice to the owner (`Rows.ownerStepOf`: the task, its place, the
step's role and its phase, the acceptance), keeps the acceptance's run (its entry raised by nothing) and owes no task,
and leaves the tasks and the held starts as they were; the move into an acceptance adds exactly that notice and the
`end_step` of the run of the step it left, with that step's record (`AcceptingMoveTellsOwnerStep moveOn`). -/
theorem accepting_tells_one_owner_step :
    (∀ (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (k : Nat),
      (taskIndex st.s.tasks t.id).1 = k → st.s.tasks.getD k default = t →
      (stepAt t t.«at»).1.phase = Accepting → childrenHold st t ended.phase = false →
      let out := enter st t mb c reason ended
      out.effects = st.effects ++
        [{ noticeOf (Rows.ownerStepOf st t (stepAt t t.«at»).1) with id := st.s.lastEffect + 1 }] ∧
      out.s.runs = putRun st.s.runs { (default : Run) with
        task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := (stepAt t t.«at»).1.claim } ∧
      out.s.owed = st.s.owed ∧ out.s.tasks = st.s.tasks ∧ out.s.agentWaiters = st.s.agentWaiters) ∧
    AcceptingMoveTellsOwnerStep moveOn := by
  refine ⟨fun st t mb c reason ended k hkk hget ha hc => ?_, moveOn_accepting⟩
  intro out
  have he := enter_accepting_eq st t mb c reason ended k hkk hget ha hc
  obtain ⟨ra, hra, -, -⟩ := Rows.EnterExact.forget_eq st t.id
  simp only [out, he, hra]
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- info: 'Workflow.step_tells_no_phase_finished' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_tells_no_phase_finished
/-- info: 'Workflow.move_tells_no_phase_finished' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms move_tells_no_phase_finished
/-- info: 'Workflow.accepting_tells_one_owner_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms accepting_tells_one_owner_step
/--
info: 'Workflow.NoPhaseFinished.accepting_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms NoPhaseFinished.accepting_coverage

end Workflow
