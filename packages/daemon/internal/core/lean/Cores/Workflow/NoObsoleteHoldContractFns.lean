import Cores.Workflow.NoObsoleteHoldContractWalk
import Cores.Workflow.StartAgentStep

/-!
# The loader's contract through the copy's functions: the functions that keep it

Each function of the copy keeps `CK` (`NoObsoleteHoldContractWalk.lean`), under what its callers give it: `CK.f` for
each function `f`, through its body by `ck_step`, the walk `kd_step` takes in `DoneOnlyWalk.lean`, for `CK`. The
settle's rejoin also clears the round of the step it enters (`clearRejoinedRound`, LEGION 2026-12-19 11:30:16Z): a map
of the rows that keeps each row's key and completion and changes only rows of the rejoined task, which then waits for
its join, not its attestation, so no standing work reads a cleared row (`CK.mapRows`, `CK.clearRejoinedRound`).
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

def CKP (p : Bool × Stepping) : Prop := CK p.2

def CKStep : ForInStep Stepping → Prop
  | .yield y => CK y
  | .done y => CK y

def CKStepM {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => CK z.1
  | .done z => CK z.1

def OptCK (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → CKP r

def OptCKStep {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptCK z.1
  | .done z => OptCK z.1

theorem ck_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : CK x) (hy : CK y) : CK (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ck_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : CK m) (hk : ∀ y, CK y → CK (k y)) :
    CK (m >>= k) := hk _ hm

theorem ckP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : CK m)
    (hk : ∀ y, CK y → CKP (k y)) : CKP (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ck_pure {x : Stepping} (h : CK x) : CK (Pure.pure x : Id Stepping) := h
theorem ck_run {x : Id Stepping} (h : CK x) : CK (Id.run x) := h
theorem ckP_run {x : Id (Bool × Stepping)} (h : CKP x) : CKP (Id.run x) := h
theorem ckP_pure {x : Stepping} {b : Bool} (h : CK x) : CKP (Pure.pure (b, x) : Id (Bool × Stepping)) := h
theorem ckP_mk {x : Stepping} {b : Bool} (h : CK x) : CKP (b, x) := h

theorem ckP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : CKP x) (hy : CKP y) :
    CKP (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ck_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : CK init) (hf : ∀ x ∈ l, ∀ y, CK y → CKStep (f x y)) : CK (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ck_forIn_range {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : CK init) (hf : ∀ x, ∀ y, CK y → CKStep (f x y)) : CK (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact ck_forIn h0 fun x _ y hy => hf x y hy

theorem ck_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : CK init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, CK y.1 → CKStepM (f x y)) : CK (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ck_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : CK (Id.run m).1) (hk : ∀ y : Stepping × β, CK y.1 → CK (k y)) : CK (m >>= k : Id Stepping) := hk _ hm

theorem ckStepM_yield {β : Type} {x : Stepping} {b : β} (h : CK x) :
    CKStepM (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h
theorem ckStepM_done {β : Type} {x : Stepping} {b : β} (h : CK x) :
    CKStepM (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h
theorem ckStepM_yield_var {β : Type} {y : Stepping × β} (h : CK y.1) :
    CKStepM (Pure.pure (ForInStep.yield y) : Id _) := h
theorem ckStepM_done_var {β : Type} {y : Stepping × β} (h : CK y.1) :
    CKStepM (Pure.pure (ForInStep.done y) : Id _) := h

theorem ckStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : CK m)
    (hk : ∀ y, CK y → CKStep (k y)) : CKStep (m >>= k : Id (ForInStep Stepping)) := hk _ hm
theorem ckStep_yield {y : Stepping} (h : CK y) : CKStep (Pure.pure (ForInStep.yield y) : Id _) := h
theorem ckStep_done {y : Stepping} (h : CK y) : CKStep (Pure.pure (ForInStep.done y) : Id _) := h

theorem ckStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : CKStep x) (hy : CKStep y) :
    CKStep (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optCk_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptCK init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptCK y.1 → OptCKStep (f x y)) :
    OptCK (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ckP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptCK (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptCK y.1 → CKP (k y)) : CKP (m >>= k : Id (Bool × Stepping)) :=
  hk _ hm

theorem optCkStep_done {β : Type} {x : Stepping} {b : Bool} {c : β} (h : CK x) :
    OptCKStep (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optCkStep_yield_none {β : Type} {c : β} : OptCKStep (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optCkStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptCK o) :
    OptCKStep (Pure.pure (ForInStep.yield (o, c)) : Id _) := h
theorem optCk_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptCK o) (hr : o = some r) :
    CKP (Pure.pure r : Id (Bool × Stepping)) := h r hr
theorem optCk_none : OptCK none := by
  intro r hr
  cases hr

/-- info: 'Workflow.NoObsoleteHold.ck_ite' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_ite
/-- info: 'Workflow.NoObsoleteHold.ck_bind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_bind
/-- info: 'Workflow.NoObsoleteHold.ckP_bind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckP_bind
/-- info: 'Workflow.NoObsoleteHold.ck_pure' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_pure
/-- info: 'Workflow.NoObsoleteHold.ck_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_run
/-- info: 'Workflow.NoObsoleteHold.ckP_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckP_run
/-- info: 'Workflow.NoObsoleteHold.ckP_pure' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckP_pure
/-- info: 'Workflow.NoObsoleteHold.ckP_mk' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckP_mk
/-- info: 'Workflow.NoObsoleteHold.ckP_ite' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckP_ite
/-- info: 'Workflow.NoObsoleteHold.ck_forIn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_forIn
/-- info: 'Workflow.NoObsoleteHold.ck_forIn_range' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_forIn_range
/-- info: 'Workflow.NoObsoleteHold.ck_forIn_fst' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_forIn_fst
/-- info: 'Workflow.NoObsoleteHold.ck_bind_fst' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_bind_fst
/-- info: 'Workflow.NoObsoleteHold.ckStepM_yield' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStepM_yield
/-- info: 'Workflow.NoObsoleteHold.ckStepM_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStepM_done
/-- info: 'Workflow.NoObsoleteHold.ckStepM_yield_var' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStepM_yield_var
/-- info: 'Workflow.NoObsoleteHold.ckStepM_done_var' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStepM_done_var
/-- info: 'Workflow.NoObsoleteHold.ckStep_bind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStep_bind
/-- info: 'Workflow.NoObsoleteHold.ckStep_yield' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStep_yield
/-- info: 'Workflow.NoObsoleteHold.ckStep_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStep_done
/-- info: 'Workflow.NoObsoleteHold.ckStep_ite' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckStep_ite
/-- info: 'Workflow.NoObsoleteHold.optCk_forIn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms optCk_forIn
/-- info: 'Workflow.NoObsoleteHold.ckP_bind_early' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ckP_bind_early
/-- info: 'Workflow.NoObsoleteHold.optCkStep_done' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms optCkStep_done
/-- info: 'Workflow.NoObsoleteHold.optCkStep_yield_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms optCkStep_yield_none
/-- info: 'Workflow.NoObsoleteHold.optCkStep_yield_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms optCkStep_yield_same
/-- info: 'Workflow.NoObsoleteHold.optCk_some' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms optCk_some
/-- info: 'Workflow.NoObsoleteHold.optCk_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms optCk_none

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- Advance the contract through a function call, `do` block, loop, or state write. -/
elab "ck_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ck_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  let ck := ``Workflow.NoObsoleteHold.CK
  let ckP := ``Workflow.NoObsoleteHold.CKP
  let ckS := ``Workflow.NoObsoleteHold.CKStep
  let ckSM := ``Workflow.NoObsoleteHold.CKStepM
  let oCk := ``Workflow.NoObsoleteHold.OptCK
  let oCkS := ``Workflow.NoObsoleteHold.OptCKStep
  unless pred == some ck || pred == some ckP || pred == some ckS || pred == some ckSM || pred == some oCk ||
      pred == some oCkS do
    throwError "ck_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some oCk then
    evalTactic (← `(tactic| first | exact optCk_none | apply optCk_forIn))
    return
  if pred == some ckSM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply ckStepM_done_var; assumption) | apply ckStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply ckStepM_yield_var; assumption) | apply ckStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some oCkS then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optCkStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optCkStep_yield_none | apply optCkStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ck then `(tactic| first | split | apply ck_ite)
      else if pred == some ckP then `(tactic| first | split | apply ckP_ite)
      else if pred == some ckS then `(tactic| first | split | apply ckStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ckP then `(tactic| first | apply ckP_bind | apply ckP_bind_early)
        else if pred == some ckS then `(tactic| apply ckStep_bind)
        else `(tactic| first | apply ck_bind | apply ck_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply ck_forIn | apply ck_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ck_forIn_fst)
      else if c == ``Id.run then
        if pred == some ckP then `(tactic| apply ckP_run) else `(tactic| apply ck_run)
      else if c == ``Pure.pure then
        if pred == some ckS then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply ckStep_yield)
          | _ => `(tactic| apply ckStep_done)
        else if pred == some ckP then
          if x.appArg!.isFVar then `(tactic| (apply optCk_some <;> assumption)) else `(tactic| apply ckP_pure)
        else `(tactic| apply ck_pure)
      else if c == ``Prod.mk then `(tactic| apply ckP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine CK.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.NoObsoleteHold.CK c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "ck_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine CK.same ?_ rfl rfl rfl rfl rfl rfl rfl rfl
          | refine CK.put ?_ rfl rfl rfl rfl rfl rfl rfl rfl ?_
          | refine CK.row ?_ rfl rfl rfl rfl rfl rfl rfl rfl ?_
          | refine CK.oweFailedFrom ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.NoObsoleteHold.CK c.componentsRev.head!.toString)
        if pred == some ckP then `(tactic| (show CK (Prod.snd _); apply $lemma))
        else `(tactic| apply $lemma)
    | none => throwError "ck_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

theorem CK.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : CK x) :
    CK (Workflow.mootOwed x m by_) := by
  rw [mootOwed_eq]
  exact CK.frame h rfl rfl rfl rfl rfl rfl rfl rfl fun _ hf => List.mem_append_left _ hf

theorem CK.tellEnded {x : Stepping} {n : Notice} (h : CK x) : CK (Workflow.tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact CK.emit h
  · exact h

theorem CK.owe {x : Stepping} {k : EffectKind} {o : Owe} (h : CK x) : CK (Workflow.owe x k o) := by
  rw [owe_eq]
  exact CK.frame h rfl rfl rfl rfl rfl rfl rfl rfl fun _ hf => List.mem_append_left _ hf

theorem CK.closeOwed {x : Stepping} {m : Owed → Bool} {o : Core.Outcome} (h : CK x) :
    CK (Workflow.closeOwed x m o) := by
  rw [closeOwed_eq]
  exact CK.frame h rfl rfl rfl rfl rfl rfl rfl rfl fun _ hf => List.mem_append_left _ hf

theorem CK.spend {x : Stepping} {r : Report} (h : CK x) : CK (Workflow.spend x r) :=
  CK.same h rfl rfl rfl rfl rfl rfl rfl rfl

theorem CK.tellInputHead {x : Stepping} {input source verdict head : String} (h : CK x) :
    CK (Workflow.tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ck_step

theorem CK.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : CK x) :
    CK (Workflow.queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ck_step

theorem CK.tellPullRequestAtAnotherHead {x : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : CK x) :
    CK (Workflow.tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ck_step

theorem CK.endOverRuns {x : Stepping} {starting : Option StartPlace} (h : CK x) :
    CK (Workflow.endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' ck_step

theorem CK.tellLateReview {x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : CK x) :
    CK (Workflow.tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ck_step

theorem CK.mergerCompleted {x : Stepping} {r : Report} {entry : Run} (h : CK x) :
    CK (Workflow.mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ck_step

theorem CK.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : CK x) :
    CK (Workflow.approveAttestation x t row).2 := by
  show CKP _
  ok_unfold [Workflow.approveAttestation]
  repeat' ck_step

theorem CK.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : CK x) :
    CK (Workflow.rejectedAttestation x t row).2 := by
  show CKP _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' ck_step

/-- info: 'Workflow.NoObsoleteHold.CK.tellEnded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.tellEnded
/-- info: 'Workflow.NoObsoleteHold.CK.owe' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.owe
/-- info: 'Workflow.NoObsoleteHold.CK.closeOwed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.closeOwed
/-- info: 'Workflow.NoObsoleteHold.CK.spend' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.spend
/-- info: 'Workflow.NoObsoleteHold.CK.tellInputHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.tellInputHead
/-- info: 'Workflow.NoObsoleteHold.CK.queueAttestationRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.queueAttestationRead
/-- info: 'Workflow.NoObsoleteHold.CK.tellPullRequestAtAnotherHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.tellPullRequestAtAnotherHead
/-- info: 'Workflow.NoObsoleteHold.CK.endOverRuns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.endOverRuns
/-- info: 'Workflow.NoObsoleteHold.CK.tellLateReview' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.tellLateReview
/-- info: 'Workflow.NoObsoleteHold.CK.mergerCompleted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.mergerCompleted
/-- info: 'Workflow.NoObsoleteHold.CK.approveAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.approveAttestation
/-- info: 'Workflow.NoObsoleteHold.CK.rejectedAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.rejectedAttestation

/-- No task of this id runs while waiting for its agent. -/
def NotWaiting (tasks : List Task) (id : String) : Prop :=
  ∀ u ∈ tasks, u.id = id → ¬ (u.state = TaskRunning ∧ u.wait = WaitAgent)

theorem CK.agents {x : Stepping} {S : State} {at' : Core.Time} (h : CK x)
    (ht : S.tasks = x.s.tasks) (hw : S.agentWaiters = x.s.agentWaiters) (hr : S.rows = x.s.rows)
    (hra : S.runningAgents.Sublist x.s.runningAgents) (hk : S.runningAgentsKnown = x.s.runningAgentsKnown)
    (hg : S.generation = x.s.generation) (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests) :
    CK { s := S, effects := x.effects, «at» := at' } := by
  have base : CK { s := { S with runningAgents := x.s.runningAgents }, effects := x.effects, «at» := at' } :=
    CK.same h ht hw hr rfl hk hg ha hat
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := base
  refine ⟨h1, h2, h3, h4, h5, h6, h7, fun o ho => h8 o (hra.subset ho), h9, ⟨h10.1.sublist hra, fun hk' => ?_⟩, h11, h12⟩
  have h0 : x.s.runningAgents = [] := h10.2 hk'
  have hs := hra
  rw [h0] at hs
  exact List.sublist_nil.mp hs

theorem CK.addAgent {x : Stepping} {S : State} {at' : Core.Time} {v : AgentOccupant} (h : CK x)
    (ht : S.tasks = x.s.tasks) (hw : S.agentWaiters = x.s.agentWaiters) (hr : S.rows = x.s.rows)
    (hra : S.runningAgents = Workflow.put x.s.runningAgents v StartAgent.byTask) (hk : S.runningAgentsKnown = true)
    (hg : S.generation = x.s.generation) (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests)
    (hv : NotWaiting x.s.tasks v.task) : CK { s := S, effects := x.effects, «at» := at' } := by
  have base : CK {
      s := { S with runningAgents := x.s.runningAgents, runningAgentsKnown := x.s.runningAgentsKnown },
      effects := x.effects, «at» := at' } :=
    CK.same h ht hw hr rfl rfl hg ha hat
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := base
  refine ⟨h1, h2, h3, h4, h5, h6, h7, ?_, h9, ?_, h11, h12⟩
  · dsimp only at h8 ⊢
    rw [hra]
    intro o ho u hu hid
    rcases mem_put_cases ho with rfl | ho
    · exact hv u (ht ▸ hu) hid
    · exact h8 o ho u hu hid
  · dsimp only
    rw [hra, hk]
    exact ⟨StartAgent.put_pairwise_task h10.1 v, fun hf => absurd hf (by decide)⟩

theorem CK.forgetRunningAgent {x : Stepping} {task : String} (h : CK x) :
    CK (Workflow.forgetRunningAgent x task) := by
  rw [forgetRunningAgent_spec]
  refine CK.agents h rfl rfl rfl ?_ rfl rfl rfl rfl
  cases hk : x.s.runningAgentsKnown
  · have : Workflow.forgetRunningAgent x task = x := by
      unfold Workflow.forgetRunningAgent; simp [hk]
    rw [this]
    exact List.Sublist.refl _
  · rw [StartAgent.forget_runningAgents x task hk]
    exact StartAgent.forgotten_sublist _ _

theorem forget_none {x : Stepping} (h : CK x) (task : String) :
    ∀ o ∈ (Workflow.forgetRunningAgent x task).s.runningAgents, o.task ≠ task := by
  cases hk : x.s.runningAgentsKnown
  · have : Workflow.forgetRunningAgent x task = x := by
      unfold Workflow.forgetRunningAgent; simp [hk]
    rw [this, h.occupants.2 hk]
    intro o ho
    cases ho
  · rw [StartAgent.forget_runningAgents x task hk]
    exact StartAgentStep.forgotten_none h.occupants.1 task

theorem CK.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : CK x)
    (hn : NotWaiting x.s.tasks t.id) : CK (Workflow.rememberRunningAgent x t step claim) := by
  unfold Workflow.rememberRunningAgent
  split
  · exact h
  · rename_i hc
    have hk : x.s.runningAgentsKnown = true := by
      cases hk' : x.s.runningAgentsKnown
      · simp [hk'] at hc
      · rfl
    exact CK.addAgent h rfl rfl rfl rfl hk rfl rfl rfl hn

/-- info: 'Workflow.NoObsoleteHold.CK.agents' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.agents
/-- info: 'Workflow.NoObsoleteHold.CK.addAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.addAgent
/-- info: 'Workflow.NoObsoleteHold.CK.forgetRunningAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.forgetRunningAgent
/-- info: 'Workflow.NoObsoleteHold.forget_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forget_none
/-- info: 'Workflow.NoObsoleteHold.CK.rememberRunningAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.rememberRunningAgent

/-- Keeping some held starts preserves the contract when every running task waiting for its agent keeps one. -/
theorem CK.waiters {x : Stepping} {S : State} {at' : Core.Time} (h : CK x)
    (ht : S.tasks = x.s.tasks) (hr : S.rows = x.s.rows)
    (hra : S.runningAgents = x.s.runningAgents) (hk : S.runningAgentsKnown = x.s.runningAgentsKnown)
    (hg : S.generation = x.s.generation) (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests)
    (hw : ∀ w ∈ S.agentWaiters, w ∈ x.s.agentWaiters)
    (hb : ∀ u ∈ x.s.tasks, u.state = TaskRunning → u.wait = WaitAgent → ∃ w ∈ S.agentWaiters, Fits x.s u w) :
    CK { s := S, effects := x.effects, «at» := at' } := by
  have base : CK { s := { S with agentWaiters := x.s.agentWaiters }, effects := x.effects, «at» := at' } :=
    CK.same h ht rfl hr hra hk hg ha hat
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := base
  refine ⟨h1, h2, ?_, h4, h5, fun w hw' => h6 w (hw w hw'), fun w hw' => h7 w (hw w hw'), h8, h9, h10, h11, h12⟩
  dsimp only
  intro u hu hr' hw'
  rw [ht] at hu
  obtain ⟨w, hw'', hf⟩ := hb u hu hr' hw'
  exact ⟨w, hw'', Fits.congr hg.symm ha.symm rfl rfl rfl rfl hf⟩

theorem mem_eraseIdx_of {l : List AgentWaiter} {i : Nat} {w : AgentWaiter} (hw : w ∈ l)
    (hne : w ≠ l.getD i default) : w ∈ l.take i ++ l.drop (i + 1) := by
  rw [← List.eraseIdx_eq_take_drop_succ]
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hw
  rw [List.mem_eraseIdx_iff_getElem]
  refine ⟨k, hk, fun hki => hne ?_, rfl⟩
  subst hki
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]

theorem CK.removeAgentWait {x : Stepping} {i : Nat} (h : CK x)
    (hpre : ∀ u ∈ x.s.tasks, u.state = TaskRunning → u.wait = WaitAgent →
      ¬ Fits x.s u (x.s.agentWaiters.getD i default)) :
    CK (Workflow.removeAgentWait x i) := by
  unfold Workflow.removeAgentWait
  refine CK.waiters h rfl rfl rfl rfl rfl rfl rfl (fun w hw => ?_) (fun u hu hr hw => ?_)
  · rw [← List.eraseIdx_eq_take_drop_succ] at hw
    exact List.mem_of_mem_eraseIdx hw
  · obtain ⟨w, hw', hf⟩ := h.backed u hu hr hw
    exact ⟨w, mem_eraseIdx_of hw' fun he => hpre u hu hr hw (he ▸ hf), hf⟩

theorem CK.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : CK x)
    (hpre : ∀ u ∈ x.s.tasks, u.state = TaskRunning → u.wait = WaitAgent →
      ¬ Fits x.s u (x.s.agentWaiters.getD i default)) :
    CK (Workflow.mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact CK.removeAgentWait (CK.emit h) hpre

theorem CK.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : CK x)
    (hn : NotWaiting x.s.tasks task) : CK (Workflow.mootAgentTask x task by_) := by
  rw [mootAgentTask_spec]
  have hE : CK { x with
      effects := x.effects ++ startWithdrawals x.s.issue x.s.generation task by_ x.s.lastEffect x.s.agentWaiters } :=
    CK.frame h rfl rfl rfl rfl rfl rfl rfl rfl fun _ hf => List.mem_append_left _ hf
  refine CK.waiters hE rfl rfl rfl rfl rfl rfl rfl (fun w hw => (List.mem_filter.mp hw).1) (fun u hu hr hw => ?_)
  obtain ⟨w, hw', hf⟩ := h.backed u hu hr hw
  refine ⟨w, List.mem_filter.mpr ⟨hw', ?_⟩, hf⟩
  rw [hf.2.1]
  simp only [bne_iff_ne, ne_eq, decide_eq_true_eq]
  intro he
  exact hn u hu he ⟨hr, hw⟩

theorem mem_set_or {l : List AgentWaiter} {j : Nat} {v w : AgentWaiter} (hv : v ∈ l) :
    v ∈ l.set j w ∨ v = l.getD j default := by
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hv
  by_cases hkj : k = j
  · subst hkj
    right
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  · left
    rw [List.mem_iff_getElem]
    exact ⟨k, by simpa using hk, by rw [List.getElem_set_ne (Ne.symm hkj)]⟩

theorem fits_failed {s : State} {t : Task} {w : AgentWaiter} {f : FailedInput} (h : Fits s t w) :
    Fits s t { w with start.failed := f } := h

theorem CK.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : CK x) :
    CK (Workflow.setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, hj, -, he⟩
  · rw [he]; exact h
  · rw [he]
    have hjl : j < x.s.agentWaiters.length := (List.getElem?_eq_some_iff.mp hj).1
    have hwj : x.s.agentWaiters.getD j default = w := by
      rw [List.getD_eq_getElem?_getD, hj, Option.getD_some]
    have hwm : { w with start.failed := failed } ∈ x.s.agentWaiters.set j { w with start.failed := failed } := by
      rw [List.mem_iff_getElem]
      exact ⟨j, by simpa using hjl, by simp⟩
    obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := h
    refine ⟨h1, h2, ?_, h4, h5, ?_, ?_, h8, h9, h10, h11, h12⟩ <;> dsimp only
    · intro u hu hr hw
      obtain ⟨v, hv, hf⟩ := h3 u hu hr hw
      rcases mem_set_or (j := j) (w := { w with start.failed := failed }) hv with hv' | hv'
      · exact ⟨v, hv', hf⟩
      · rw [hv', hwj] at hf
        exact ⟨_, hwm, hf⟩
    · intro v hv
      rcases mem_set_cases hv with hv | ⟨-, rfl⟩
      · exact h6 v hv
      · exact h6 w (hwj ▸ getD_mem hjl)
    · intro v hv
      rcases mem_set_cases hv with hv | ⟨-, rfl⟩
      · exact h7 v hv
      · exact h7 w (hwj ▸ getD_mem hjl)

theorem CK.markAgentWait {x : Stepping} {from_ : Nat} {id : String} {why : FailedInput} (h : CK x) :
    CK (Workflow.markAgentWait x from_ id why) := by
  unfold Workflow.markAgentWait markStep
  refine forIn_invariant _ _ _ CK h fun e r hr => ?_
  split
  · split
    · exact CK.setAgentWaitFailure hr
    · exact hr
  · exact hr

/-- With distinct ids, a member is found at its id with that index in range. -/
theorem getD_taskIndex_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {t : Task} (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t ∧ (taskIndex l t.id).2 = true ∧ (taskIndex l t.id).1 < l.length := by
  obtain ⟨n, hn, rfl⟩ := List.getElem_of_mem ht
  have hg : l.getD n default = l[n] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
  have hi := SettleFrame.taskIndex_nodup hN hn
  rw [hg] at hi
  rw [hi]
  exact ⟨hg, rfl, hn⟩

theorem attestation_ne_join : WaitAttestation ≠ WaitJoin := by decide
theorem attestation_ne_agent : WaitAttestation ≠ WaitAgent := by decide
theorem agent_ne_join : WaitAgent ≠ WaitJoin := by decide
theorem agent_ne_attestation : WaitAgent ≠ WaitAttestation := by decide

theorem CK.keepEvidence {x : Stepping} {kept : List Attestation} (h : CK x) : CK (Workflow.keepEvidence x kept) := by
  unfold Workflow.keepEvidence
  repeat' ck_step

theorem CK.keepAttestations {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : CK x) :
    CK (Workflow.keepAttestations x ti r kept) := by
  have hE : CK (Workflow.keepEvidence x kept) := CK.keepEvidence h
  rw [keepAttestations_eq]
  split
  · exact hE
  · refine CK.put hE rfl rfl rfl rfl rfl rfl rfl rfl fun hck hi => ?_
    rw [joinedOf_eq]
    exact TaskW.same hck hi rfl rfl rfl rfl rfl rfl rfl rfl

theorem CK.joinCarried {x : Stepping} (h : CK x) : CK (Workflow.joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' ck_step
  all_goals exact TaskW.same (by assumption) (by assumption) rfl rfl rfl rfl rfl rfl rfl rfl

theorem CK.finishPass {x : Stepping} (h : CK x) : CK (Workflow.finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' ck_step
  all_goals exact TaskW.finished rfl (Or.inl rfl)

theorem CK.finishRounds : ∀ {n : Nat} {x : Stepping}, CK x → CK (Workflow.finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := CK.finishPass h
    dsimp only
    split
    · exact h1
    · exact CK.finishRounds h1

theorem CK.finishAttested {x : Stepping} (h : CK x) : CK (Workflow.finishAttested x) := CK.finishRounds h

theorem CK.mergeAttested {x : Stepping} {ti : Nat} (h : CK x) : CK (Workflow.mergeAttested x ti).2 := by
  show CKP _
  ok_unfold [Workflow.mergeAttested]
  repeat' ck_step

/-- What `waitAttestation` asks of the task it holds: running at a line step whose work stands on an attesting plan. -/
def WaitPre (x : Stepping) (ti : Nat) : Prop :=
  (x.s.tasks.getD ti default).state = TaskRunning →
    (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true ∧
      WorkStandsDoc x.s (x.s.tasks.getD ti default) ∧ x.s.attests = true

theorem waitAttestation_fields (x : Stepping) (m : Owed → Bool) (b : Core.Withdrawal) (id : String) :
    (Workflow.forgetRunningAgent (Workflow.mootOwed x m b) id).s.tasks = x.s.tasks ∧
    (Workflow.forgetRunningAgent (Workflow.mootOwed x m b) id).s.attests = x.s.attests ∧
    (Workflow.forgetRunningAgent (Workflow.mootOwed x m b) id).s.rows = x.s.rows := by
  rw [forgetRunningAgent_spec, mootOwed_eq]
  exact ⟨rfl, rfl, rfl⟩

theorem CK.waitAttestation {x : Stepping} {ti : Nat} (h : CK x) (hp : WaitPre x ti) :
    CK (Workflow.waitAttestation x ti) := by
  unfold Workflow.waitAttestation
  dsimp only
  split
  · refine CK.put (CK.forgetRunningAgent (CK.mootOwed h)) rfl rfl rfl rfl rfl rfl rfl rfl fun _ hi => ?_
    obtain ⟨e1, e2, e3⟩ := waitAttestation_fields x
      (fun o => o.task == (x.s.tasks.getD ti default).id && o.place == (x.s.tasks.getD ti default).«at» &&
        o.role == (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.role)
      Core.EntrySuperseded (x.s.tasks.getD ti default).id
    rw [e1] at hi
    have hm := getD_mem_task hi
    obtain ⟨g1, -, -, g4, g5⟩ := h.good _ hm
    refine ⟨by rw [e1]; rfl, ⟨g1, fun _ => Or.inr (Or.inr (Or.inr rfl)), fun _ hj => absurd hj attestation_ne_join,
      fun hq => ?_, fun hh => ?_⟩, fun _ hj => absurd hj attestation_ne_agent, fun hr _ => ?_⟩
    · rw [e2]
      rcases hq with hq | ⟨hq, -⟩
      · exact g4 (Or.inl hq)
      · exact (hp hq).2.2
    · exact g5 hh
    · obtain ⟨a, b, -⟩ := hp hr
      exact ⟨a, workStands_congr e3 b⟩
  · exact h

theorem CK.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : CK x)
    (ht : shape t = shape (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default)) :
    CK (Workflow.takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ck_step
  all_goals exact TaskW.finished ht (Or.inr rfl)

/-- The order held starts are kept in. -/
abbrev waiterCmp : AgentWaiter → AgentWaiter → Ordering := fun a b =>
  (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

theorem waiterCmp_task {a b : AgentWaiter} (h : waiterCmp a b = .eq) : a.task = b.task := by
  simp only [waiterCmp, Ordering.then_eq_eq] at h
  exact Std.compare_eq_iff_eq.mp h.2.1

theorem CK.addWaiter {x : Stepping} {S : State} {at' : Core.Time} {w : AgentWaiter} (h : CK x)
    (ht : S.tasks = x.s.tasks) (hw : S.agentWaiters = Workflow.put x.s.agentWaiters w waiterCmp)
    (hr : S.rows = x.s.rows) (hra : S.runningAgents = x.s.runningAgents)
    (hk : S.runningAgentsKnown = x.s.runningAgentsKnown) (hg : S.generation = x.s.generation)
    (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests)
    (hkeep : ∀ v ∈ x.s.agentWaiters, v.task ≠ w.task) (hep : w.episode ≠ 0 ∨ w.episode ∈ x.effects.map (·.id))
    (hres : Reserves x.s.tasks w) : CK { s := S, effects := x.effects, «at» := at' } := by
  have base : CK { s := { S with agentWaiters := x.s.agentWaiters }, effects := x.effects, «at» := at' } :=
    CK.same h ht rfl hr hra hk hg ha hat
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12⟩ := base
  refine ⟨h1, h2, ?_, h4, h5, ?_, ?_, h8, h9, h10, h11, h12⟩ <;> dsimp only at h3 h6 h7 ⊢ <;> rw [hw]
  · intro u hu hr' hw'
    obtain ⟨v, hv, hf⟩ := h3 u hu hr' hw'
    exact ⟨v, mem_put_of_mem hv fun he => hkeep v hv (waiterCmp_task he), hf⟩
  · intro v hv
    rcases mem_put_cases hv with rfl | hv
    · exact hep
    · exact h6 v hv
  · intro v hv
    rcases mem_put_cases hv with rfl | hv
    · rw [ht]; exact hres
    · exact h7 v hv

theorem CK.waitPut {x : Stepping} {S : State} {at' : Core.Time} {w : AgentWaiter} {i : Nat} {T : Task} (h : CK x)
    (ht : S.tasks = putTask x.s.tasks i T) (hw : S.agentWaiters = Workflow.put x.s.agentWaiters w waiterCmp)
    (hr : S.rows = x.s.rows) (hra : S.runningAgents = x.s.runningAgents)
    (hk : S.runningAgentsKnown = x.s.runningAgentsKnown) (hg : S.generation = x.s.generation)
    (ha : S.ownArchitect = x.s.ownArchitect) (hat : S.attests = x.s.attests)
    (hkeep : ∀ v ∈ x.s.agentWaiters, v.task ≠ w.task) (hep : w.episode ≠ 0 ∨ w.episode ∈ x.effects.map (·.id))
    (hres : Reserves x.s.tasks w)
    (hT : i < x.s.tasks.length → TaskW { x with s.agentWaiters := Workflow.put x.s.agentWaiters w waiterCmp } i T) :
    CK { s := S, effects := x.effects, «at» := at' } := by
  have hY : CK { x with s.agentWaiters := Workflow.put x.s.agentWaiters w waiterCmp } :=
    CK.addWaiter h rfl rfl rfl rfl rfl rfl rfl rfl hkeep hep hres
  exact CK.put (x := { x with s.agentWaiters := Workflow.put x.s.agentWaiters w waiterCmp }) hY ht hw hr hra hk hg ha
    hat fun _ hi => hT hi

/-- What `waitAgent` asks of the task it holds. -/
structure WaitAgentPre (x : Stepping) (t : Task) (step : LineStep) (start : Owe) : Prop where
  mem : t ∈ x.s.tasks
  free : NotWaiting x.s.tasks t.id
  hstep : step = (stepAt t t.«at»).1
  ok : (stepAt t t.«at»).2 = true
  claim : start.claim = claimOf x.s t t.«at»
  named : t.id ≠ ""
  claimed : start.claim ≠ ""
  merge : step.phase ≠ Merging
  owner : step.owner = false
  none : ∀ o ∈ x.s.runningAgents, o.task ≠ t.id

theorem mootAgentTask_fields (x : Stepping) (id : String) (b : Core.Withdrawal) :
    (Workflow.mootAgentTask x id b).s.tasks = x.s.tasks ∧
    (Workflow.mootAgentTask x id b).s.generation = x.s.generation ∧
    (Workflow.mootAgentTask x id b).s.ownArchitect = x.s.ownArchitect ∧
    (Workflow.mootAgentTask x id b).s.runningAgents = x.s.runningAgents ∧
    (Workflow.mootAgentTask x id b).s.attests = x.s.attests ∧
    (∀ v ∈ (Workflow.mootAgentTask x id b).s.agentWaiters, v.task ≠ id) := by
  rw [mootAgentTask_spec]
  refine ⟨rfl, rfl, rfl, rfl, rfl, fun v hv => ?_⟩
  have := (List.mem_filter.mp hv).2
  simpa using this

theorem CK.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : CK x)
    (hp : WaitAgentPre x t step start) : CK (Workflow.waitAgent x t step start since) := by
  obtain ⟨f1, f2, f3, f4, f5, f6⟩ := mootAgentTask_fields x t.id Core.EntrySuperseded
  have e1 : ∀ e, (Workflow.emit (Workflow.mootAgentTask x t.id Core.EntrySuperseded) e).2.s.tasks = x.s.tasks :=
    fun _ => f1
  have e2 : ∀ e, (Workflow.emit (Workflow.mootAgentTask x t.id Core.EntrySuperseded) e).2.s.generation =
    x.s.generation := fun _ => f2
  have e3 : ∀ e, (Workflow.emit (Workflow.mootAgentTask x t.id Core.EntrySuperseded) e).2.s.ownArchitect =
    x.s.ownArchitect := fun _ => f3
  have e4 : ∀ e, (Workflow.emit (Workflow.mootAgentTask x t.id Core.EntrySuperseded) e).2.s.runningAgents =
    x.s.runningAgents := fun _ => f4
  have e5 : ∀ e, (Workflow.emit (Workflow.mootAgentTask x t.id Core.EntrySuperseded) e).2.s.attests =
    x.s.attests := fun _ => f5
  have hM : CK (Workflow.mootAgentTask x t.id Core.EntrySuperseded) := CK.mootAgentTask h hp.free
  obtain ⟨hgt, -, -⟩ := getD_taskIndex_mem h.ids hp.mem
  ok_unfold [Workflow.waitAgent]
  apply CK.emit
  refine CK.waitPut (CK.emit hM) rfl rfl rfl rfl rfl rfl rfl rfl ?_ ?_ ?_ ?_
  · intro v hv
    exact f6 v hv
  · exact Or.inr (List.mem_map.mpr ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl⟩)
  · refine ⟨hp.named, hp.claimed, hp.merge, fun u hu hid => ?_⟩
    have hu' : u ∈ x.s.tasks := by rw [← f1]; exact hu
    rw [eq_of_id h.ids hu' hp.mem hid, ← hp.hstep]
    exact hp.owner
  · intro hi
    unfold TaskW
    dsimp only at hi ⊢
    rw [e1] at hi ⊢
    rw [hgt]
    have hm := hp.mem
    obtain ⟨g1, g2, -, g4, g5⟩ := h.good t hm
    refine ⟨rfl, ⟨g1, fun _ => Or.inr (Or.inl rfl), fun _ hj => absurd hj agent_ne_join, fun hq => ?_,
        fun hh => ?_⟩,
      fun _ _ => ⟨⟨_, mem_put_self _ _ _, ?_⟩, ?_⟩, fun _ hj => absurd hj agent_ne_attestation⟩
    · rw [e5]
      rcases hq with hq | ⟨-, hq⟩
      · exact g4 (Or.inl hq)
      · exact absurd hq agent_ne_attestation
    · exact g5 hh
    · refine ⟨by rw [e2, f2], rfl, rfl, ?_⟩
      unfold WantsWait
      dsimp only
      rw [stepAt_congr (t := { t with wait := WaitAgent }) (t' := t) rfl, ← hp.hstep]
      refine ⟨hp.ok, rfl, ?_, fun _ => ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩⟩
      rw [hp.claim]
      exact claimOf_congr (by rw [e3]) rfl rfl
    · rw [e4]
      exact hp.none

/-- info: 'Workflow.NoObsoleteHold.CK.waiters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.waiters
/-- info: 'Workflow.NoObsoleteHold.mem_eraseIdx_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mem_eraseIdx_of
/-- info: 'Workflow.NoObsoleteHold.CK.removeAgentWait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.removeAgentWait
/-- info: 'Workflow.NoObsoleteHold.CK.mootAgentWait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.mootAgentWait
/-- info: 'Workflow.NoObsoleteHold.CK.mootAgentTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.mootAgentTask
/-- info: 'Workflow.NoObsoleteHold.mem_set_or' depends on axioms: [propext] -/
#guard_msgs in #print axioms mem_set_or
/-- info: 'Workflow.NoObsoleteHold.fits_failed' depends on axioms: [propext] -/
#guard_msgs in #print axioms fits_failed
/-- info: 'Workflow.NoObsoleteHold.CK.setAgentWaitFailure' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.setAgentWaitFailure
/-- info: 'Workflow.NoObsoleteHold.CK.markAgentWait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.markAgentWait
/-- info: 'Workflow.NoObsoleteHold.getD_taskIndex_mem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms getD_taskIndex_mem
/-- info: 'Workflow.NoObsoleteHold.attestation_ne_join' does not depend on any axioms -/
#guard_msgs in #print axioms attestation_ne_join
/-- info: 'Workflow.NoObsoleteHold.attestation_ne_agent' does not depend on any axioms -/
#guard_msgs in #print axioms attestation_ne_agent
/-- info: 'Workflow.NoObsoleteHold.agent_ne_join' does not depend on any axioms -/
#guard_msgs in #print axioms agent_ne_join
/-- info: 'Workflow.NoObsoleteHold.agent_ne_attestation' does not depend on any axioms -/
#guard_msgs in #print axioms agent_ne_attestation
/-- info: 'Workflow.NoObsoleteHold.CK.keepEvidence' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.keepEvidence
/-- info: 'Workflow.NoObsoleteHold.CK.keepAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.keepAttestations
/-- info: 'Workflow.NoObsoleteHold.CK.joinCarried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.joinCarried
/-- info: 'Workflow.NoObsoleteHold.CK.finishPass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.finishPass
/-- info: 'Workflow.NoObsoleteHold.CK.finishRounds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.finishRounds
/-- info: 'Workflow.NoObsoleteHold.CK.finishAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.finishAttested
/-- info: 'Workflow.NoObsoleteHold.CK.mergeAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.mergeAttested
/-- info: 'Workflow.NoObsoleteHold.waitAttestation_fields' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_fields
/-- info: 'Workflow.NoObsoleteHold.CK.waitAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.waitAttestation
/-- info: 'Workflow.NoObsoleteHold.CK.takeMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.takeMerge
/-- info: 'Workflow.NoObsoleteHold.waiterCmp_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiterCmp_task
/-- info: 'Workflow.NoObsoleteHold.CK.addWaiter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.addWaiter
/-- info: 'Workflow.NoObsoleteHold.CK.waitPut' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.waitPut
/-- info: 'Workflow.NoObsoleteHold.mootAgentTask_fields' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootAgentTask_fields
/-- info: 'Workflow.NoObsoleteHold.CK.waitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.waitAgent

/-- A key-preserving map that changes only another task's rows leaves this row lookup unchanged. -/
theorem rowAt_map_other (f : Row → Row)
    (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    {target id : String} (hother : id ≠ target) (hfixed : ∀ r, r.task ≠ target → f r = r)
    (rows : List Row) (place : Int64) (role : String) :
    rowAt (rows.map f) id place role = rowAt rows id place role := by
  unfold rowAt
  rw [rowOf_map_fix f hkey (fun r hr => hfixed r (by rw [hr]; exact hother))]

/-- Mapping rows preserves the contract when keys and completion are kept, and every changed row belongs to a task
that is not waiting for attestation. -/
theorem CK.mapRows {x : Stepping} {f : Row → Row} {target : String} (h : CK x)
    (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    (hcomplete : ∀ r ∈ x.s.rows, RowC (f r))
    (hfixed : ∀ r, r.task ≠ target → f r = r)
    (hnot : ∀ t ∈ x.s.tasks, t.id = target → ¬ (t.state = TaskRunning ∧ t.wait = WaitAttestation)) :
    CK { x with s.rows := x.s.rows.map f } := by
  refine ⟨h.ids, h.good, h.backed, ?_, h.merge, h.episodes, h.reserves, h.apart, h.lines, h.occupants, ?_, ?_⟩
  · intro t ht hr hw
    obtain ⟨hok, hwork⟩ := h.stands t ht hr hw
    refine ⟨hok, ?_⟩
    have hne : t.id ≠ target := fun he => hnot t ht he ⟨hr, hw⟩
    unfold WorkStandsDoc stepRow at hwork ⊢
    dsimp only
    rw [rowAt_map_other f hkey hne hfixed]
    exact hwork
  · intro r hr hc
    obtain ⟨r0, hr0, rfl⟩ := List.mem_map.mp hr
    exact hcomplete r0 hr0 hc
  · rw [List.pairwise_map]
    apply h.sorted.imp
    intro a b hab
    obtain ⟨a1, a2, a3⟩ := hkey a
    obtain ⟨b1, b2, b3⟩ := hkey b
    simpa only [a1, a2, a3, b1, b2, b3] using hab

/-- Clearing a rejoined step keeps the contract once its task no longer waits for attestation. -/
theorem CK.clearRejoinedRound {x : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : CK x)
    (hnot : ∀ u ∈ x.s.tasks, u.id = t.id → ¬ (u.state = TaskRunning ∧ u.wait = WaitAttestation)) :
    CK (Workflow.clearRejoinedRound x t place step) := by
  have hm : CK { x with s.rows := x.s.rows.map (fun row =>
      if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row else row) } := by
    refine CK.mapRows (target := t.id) h ?_ ?_ ?_ hnot
    · intro row
      split <;> exact ⟨rfl, rfl, rfl⟩
    · intro row hr
      unfold RowC
      split
      · intro hc
        exfalso
        rcases hc with hc | hc <;> exact hc rfl
      · exact h.completed row hr
    · intro row hne
      have hb : (row.task == t.id) = false := beq_eq_false_iff_ne.mpr hne
      simp only [hb, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rw [clearRejoinedRound_eq]
  exact CK.same (x := { x with s.rows := x.s.rows.map _ }) hm rfl rfl rfl rfl rfl rfl rfl rfl

/-- After writing a task waiting for its join, no task with that id waits for attestation. -/
theorem join_write_not_attesting {l : List Task} {i : Nat} {T : Task}
    (hN : (l.map (·.id)).Nodup) (hi : i < l.length) (hid : T.id = (l.getD i default).id)
    (hw : T.wait = WaitJoin) :
    ∀ u ∈ putTask l i T, u.id = T.id → ¬ (u.state = TaskRunning ∧ u.wait = WaitAttestation) := by
  have hN' : ((putTask l i T).map (·.id)).Nodup := by
    rw [putTask, ids_set fun _ => hid]
    exact hN
  have hT : T ∈ putTask l i T := by
    rw [putTask, List.mem_iff_getElem]
    exact ⟨i, by simpa using hi, by simp⟩
  intro u hu he ⟨_, ha⟩
  have huT : u = T := eq_of_id hN' hu hT he
  rw [huT, hw] at ha
  exact absurd ha (by decide)

/-- info: 'Workflow.NoObsoleteHold.join_write_not_attesting' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_write_not_attesting

/-- A rejoin of a task that implements changes nothing. -/
theorem rejoin_implements (x : Stepping) (n : Nat) (hi : implements (x.s.tasks.getD n default) = true) :
    Workflow.rejoinAttester x n = x := by
  unfold Workflow.rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize x.s.tasks.getD n default = T at hi ⊢
  generalize stepAt T (firstAttesting T) = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  simp [hi]

/-- The settle's rejoin keeps the contract: the owed starts of its task mooted, the task written running and waiting
for its join at its first attesting step, that step's round cleared (`CK.clearRejoinedRound`: the task no longer
waits for its attestation, so no task's standing work reads a cleared row), and the join emitted. -/
theorem CK.rejoinAttester {x : Stepping} {ti : Nat} (h : CK x) : CK (Workflow.rejoinAttester x ti) := by
  by_cases hi : implements (x.s.tasks.getD ti default) = true
  · rw [rejoin_implements x ti hi]; exact h
  have hi' : implements (x.s.tasks.getD ti default) = false := by simpa using hi
  by_cases hnok : (stepAt (x.s.tasks.getD ti default) (firstAttesting (x.s.tasks.getD ti default))).2 = false
  · rw [SettleAttest.rejoin_noop x ti hnok]; exact h
  have hok : (stepAt (x.s.tasks.getD ti default) (firstAttesting (x.s.tasks.getD ti default))).2 = true := by
    simpa using hnok
  have hlen : ti < x.s.tasks.length := by
    refine Classical.byContradiction fun hn => ?_
    have he : x.s.tasks.getD ti default = (default : Task) := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
    rw [he] at hok
    exact absurd hok (by decide)
  unfold Workflow.rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize hT : x.s.tasks.getD ti default = T at hi' hok ⊢
  generalize hS : stepAt T (firstAttesting T) = p at hok ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at hok ⊢
  subst hok
  simp only [hi', Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
  have hq : CK (Workflow.mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded) := CK.mootOwed h
  have hqt : (Workflow.mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded).s.tasks = x.s.tasks :=
    SettleFrame.mootOwed_tasks _ _ _
  refine CK.emit (CK.clearRejoinedRound (CK.put hq rfl rfl rfl rfl rfl rfl rfl rfl fun _ _ => ?_) ?_)
  · refine TaskW.rejoin (by rw [hqt, hT]; try rfl) rfl rfl ?_
    show (stepAt T (firstAttesting T)).2 = true
    rw [hS]
  · exact join_write_not_attesting hq.ids (by rw [hqt]; exact hlen) (by rw [hqt, hT]; try rfl) rfl

/-- info: 'Workflow.NoObsoleteHold.rejoin_implements' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_implements
/-- info: 'Workflow.NoObsoleteHold.CK.rejoinAttester' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.rejoinAttester

/-- info: 'Workflow.NoObsoleteHold.CK.mootOwed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.mootOwed
/-- info: 'Workflow.NoObsoleteHold.CK.clearRejoinedRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.clearRejoinedRound

/-- info: 'Workflow.NoObsoleteHold.rowAt_map_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_map_other
/-- info: 'Workflow.NoObsoleteHold.CK.mapRows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.mapRows

end Workflow.NoObsoleteHold
