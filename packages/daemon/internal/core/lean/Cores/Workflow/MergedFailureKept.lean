import Cores.Workflow.MergedFailureReads

/-!
# MergedFailureKept: the evidence a failure of work on main keeps (INFRA-6532)

Under `MergedFailureReads.Prem`, `report` settles `MergedFailureReads.preSettle` (`MergedFailureReads.report_eq`). This
module proves the evidence part of clause (a) of `MergedNeverBack.MergedFailureStands`: for each named task the step
attests, the settled evidence holds the fail the report keeps, or the newer attestation that `putAttestation` keeps
(`evidence_kept`).

- Only rule 17's `keepAttestations` writes evidence on this path: the defects, the move on, the reads and the settle
  keep it (`settled_evidence`, by the walk `ev_step` over the copy's `do` blocks).
- Rule 14c refuses nothing of a taken report, so the evidence it keeps is `attestationsKept`, one attestation per input
  the step attests (`attestationOf_kept`, `attestationsKept_eq`), a fail of each input the failure names
  (`failed_of_named`).
- `putAttestation` over evidence sorted and unique by key leaves, at the key of that input, the old attestation where
  it is newer by attempt, then entry, and the fail otherwise (`fold_hit`).
-/

namespace Workflow
namespace MergedFailureKept

set_option linter.unusedSimpArgs false

/-! ## The evidence a move on and the settle keep -/

/-- `b` holds the evidence `e`. -/
def Ev (e : List Attestation) (b : Stepping) : Prop := b.s.evidence = e

/-- `Ev` of the stepping a `Bool × Stepping` helper returns. -/
def EvP (e : List Attestation) (p : Bool × Stepping) : Prop := Ev e p.2

/-- `Ev` of what a loop's pass hands on. -/
def EvStep (e : List Attestation) : ForInStep Stepping → Prop
  | .yield y => Ev e y
  | .done y => Ev e y

/-- `Ev` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def EvStepM (e : List Attestation) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ev e z.1
  | .done z => Ev e z.1

/-- `Ev` of an early return a loop may hold. -/
def OptEv (e : List Attestation) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → EvP e r

/-- `OptEv` of what a pass of an early-returning loop hands on. -/
def OptEvStep (e : List Attestation) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptEv e z.1
  | .done z => OptEv e z.1

section Steps

variable {e : List Attestation}

theorem ev_mk {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : Ev e x)
    (hs : S.evidence = x.s.evidence) : Ev e { s := S, effects := E, «at» := t } := hs.trans h

theorem ev_emit {x : Stepping} {f : Effect} (h : Ev e x) : Ev e (emit x f).2 := h

theorem ev_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : Ev e x) (hy : Ev e y) :
    Ev e (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ev_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Ev e m)
    (hk : ∀ y, Ev e y → Ev e (k y)) : Ev e (m >>= k) := hk _ hm

theorem evP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Ev e m)
    (hk : ∀ y, Ev e y → EvP e (k y)) : EvP e (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ev_pure {x : Stepping} (h : Ev e x) : Ev e (Pure.pure x : Id Stepping) := h

theorem ev_run {x : Id Stepping} (h : Ev e x) : Ev e (Id.run x) := h

theorem evP_run {x : Id (Bool × Stepping)} (h : EvP e x) : EvP e (Id.run x) := h

theorem evP_pure {x : Stepping} {b : Bool} (h : Ev e x) : EvP e (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem evP_mk {x : Stepping} {b : Bool} (h : Ev e x) : EvP e (b, x) := h

theorem evP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : EvP e x) (hy : EvP e y) :
    EvP e (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ev_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Ev e init) (hf : ∀ x ∈ l, ∀ y, Ev e y → EvStep e (f x y)) : Ev e (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ev_forIn_range {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Ev e init) (hf : ∀ x, ∀ y, Ev e y → EvStep e (f x y)) : Ev e (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact ev_forIn h0 fun x _ y hy => hf x y hy

theorem ev_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ev e init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Ev e y.1 → EvStepM e (f x y)) : Ev e (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ev_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : Ev e (Id.run m).1) (hk : ∀ y : Stepping × β, Ev e y.1 → Ev e (k y)) : Ev e (m >>= k : Id Stepping) :=
  hk _ hm

theorem evStepM_yield {β : Type} {x : Stepping} {b : β} (h : Ev e x) :
    EvStepM e (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem evStepM_done {β : Type} {x : Stepping} {b : β} (h : Ev e x) :
    EvStepM e (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem evStepM_yield_var {β : Type} {y : Stepping × β} (h : Ev e y.1) :
    EvStepM e (Pure.pure (ForInStep.yield y) : Id _) := h

theorem evStepM_done_var {β : Type} {y : Stepping × β} (h : Ev e y.1) :
    EvStepM e (Pure.pure (ForInStep.done y) : Id _) := h

theorem evStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Ev e m)
    (hk : ∀ y, Ev e y → EvStep e (k y)) : EvStep e (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem evStep_yield {y : Stepping} (h : Ev e y) : EvStep e (Pure.pure (ForInStep.yield y) : Id _) := h

theorem evStep_done {y : Stepping} (h : Ev e y) : EvStep e (Pure.pure (ForInStep.done y) : Id _) := h

theorem evStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : EvStep e x)
    (hy : EvStep e y) : EvStep e (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem evOpt_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptEv e init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptEv e y.1 → OptEvStep e (f x y)) :
    OptEv e (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem evP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptEv e (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptEv e y.1 → EvP e (k y)) :
    EvP e (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem evOptStep_done {β : Type} {x : Stepping} {b : Bool} {c : β} (h : Ev e x) :
    OptEvStep e (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem evOptStep_yield_none {β : Type} {c : β} :
    OptEvStep e (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem evOptStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β}
    (h : OptEv e o) : OptEvStep e (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem evOpt_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptEv e o)
    (hr : o = some r) : EvP e (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem evOpt_none : OptEv e none := by
  intro r hr
  cases hr

end Steps

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `Ev`, `EvP`, `EvStep`, `EvStepM`, `OptEv` or `OptEvStep` by the head of the term the goal names:
`MergedFailureFrames.mf_step`'s dispatch, with the lemma `Ev.f` for each function `f` of the copy. A record is closed
by `ev_mk` where its evidence is the one of the stepping it was built from. -/
elab "ev_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ev_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.MergedFailureKept.Ev || pred == some ``Workflow.MergedFailureKept.EvP ||
      pred == some ``Workflow.MergedFailureKept.EvStep || pred == some ``Workflow.MergedFailureKept.EvStepM ||
      pred == some ``Workflow.MergedFailureKept.OptEv ||
      pred == some ``Workflow.MergedFailureKept.OptEvStep do
    throwError "ev_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.MergedFailureKept.OptEv then
    evalTactic (← `(tactic| first | exact evOpt_none | apply evOpt_forIn))
    return
  if pred == some ``Workflow.MergedFailureKept.EvStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply evStepM_done_var; assumption) | apply evStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply evStepM_yield_var; assumption) | apply evStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.MergedFailureKept.OptEvStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply evOptStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact evOptStep_yield_none | apply evOptStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.MergedFailureKept.Ev then `(tactic| first | apply ev_ite | split)
      else if pred == some ``Workflow.MergedFailureKept.EvP then `(tactic| first | apply evP_ite | split)
      else if pred == some ``Workflow.MergedFailureKept.EvStep then `(tactic| first | apply evStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.MergedFailureKept.EvP then `(tactic| first | apply evP_bind | apply evP_bind_early)
        else if pred == some ``Workflow.MergedFailureKept.EvStep then `(tactic| apply evStep_bind)
        else `(tactic| first | apply ev_bind | apply ev_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply ev_forIn | apply ev_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ev_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.MergedFailureKept.EvP then `(tactic| apply evP_run) else `(tactic| apply ev_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.MergedFailureKept.EvStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply evStep_yield)
          | _ => `(tactic| apply evStep_done)
        else if pred == some ``Workflow.MergedFailureKept.EvP then
          if x.appArg!.isFVar then `(tactic| (apply evOpt_some <;> assumption)) else `(tactic| apply evP_pure)
        else `(tactic| apply ev_pure)
      else if c == ``Prod.mk then `(tactic| apply evP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply ev_emit)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.MergedFailureKept.Ev c'.componentsRev.head!.toString)
          `(tactic| (show EvP _ _; apply $lemma))
        | none => throwError "ev_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| first | refine ev_mk ?_ rfl | assumption)
      else do
        let lemma := mkIdent (Name.str `Workflow.MergedFailureKept.Ev c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ev_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

section Functions

variable {e : List Attestation}

theorem Ev.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Ev e x) :
    Ev e (Workflow.mootOwed x m by_) := by
  rw [mootOwed_eq]
  exact h

theorem Ev.owe {x : Stepping} {kind : EffectKind} {o : Owe} (h : Ev e x) : Ev e (Workflow.owe x kind o) := by
  rw [owe_eq]
  exact h

theorem Ev.tellEnded {x : Stepping} {n : Notice} (h : Ev e x) : Ev e (Workflow.tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact h
  · exact h

theorem Ev.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ev e x) :
    Ev e (Workflow.mootAgentTask x task by_) := by
  obtain ⟨ws, L, m, hr⟩ := mootAgentTask_eq x task by_
  rw [hr]
  exact h

theorem Ev.forgetRunningAgent {x : Stepping} {task : String} (h : Ev e x) :
    Ev e (Workflow.forgetRunningAgent x task) := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq x task
  rw [hr]
  exact h

theorem Ev.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ev e x) :
    Ev e (Workflow.rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq x t step claim
  rw [hr]
  exact h

theorem Ev.rememberHeldRetroAgent {x : Stepping} {task : String} (h : Ev e x) :
    Ev e (Workflow.rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq x task
  rw [hr]
  exact h

theorem Ev.clearRejoinedRound {x : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Ev e x) :
    Ev e (Workflow.clearRejoinedRound x t place step) := by
  obtain ⟨rows, linked, hr⟩ := clearRejoinedRound_frame x t place step
  rw [hr]
  exact h

theorem Ev.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ev e x) :
    Ev e (Workflow.holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ev_step

theorem Ev.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ev e x) :
    Ev e (Workflow.awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ev_step

theorem Ev.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ev e x) :
    EvP e (Workflow.holdsStart x t mb c n) := by
  ok_unfold [Workflow.holdsStart]
  repeat' ev_step

theorem Ev.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Ev e x) :
    Ev e (Workflow.waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' ev_step

theorem Ev.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : Ev e x) :
    Ev e (Workflow.takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ev_step

theorem Ev.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Ev e x) :
    Ev e (Workflow.enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : Ev e pre := by
    subst hpre
    repeat' ev_step
  clear hpre
  repeat' ev_step

theorem Ev.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : Ev e x) : Ev e (Workflow.enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' ev_step

theorem Ev.waitAttestation {x : Stepping} {ti : Nat} (h : Ev e x) : Ev e (Workflow.waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' ev_step

theorem Ev.tellInputHead {x : Stepping} {input source verdict head : String} (h : Ev e x) :
    Ev e (Workflow.tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ev_step

theorem Ev.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : Ev e x) :
    Ev e (Workflow.queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ev_step

theorem Ev.finishPass {x : Stepping} (h : Ev e x) : Ev e (Workflow.finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' ev_step

theorem Ev.finishRounds : ∀ {n : Nat} {x : Stepping}, Ev e x → Ev e (Workflow.finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := Ev.finishPass h
    dsimp only
    split
    · exact h1
    · exact Ev.finishRounds h1

theorem Ev.finishAttested {x : Stepping} (h : Ev e x) : Ev e (Workflow.finishAttested x) :=
  Ev.finishRounds h

theorem Ev.mergeAttested {x : Stepping} {ti : Nat} (h : Ev e x) : EvP e (Workflow.mergeAttested x ti) := by
  ok_unfold [Workflow.mergeAttested]
  repeat' ev_step

set_option maxHeartbeats 1000000 in
theorem Ev.passAttested {x : Stepping} {ti : Nat} (h : Ev e x) : EvP e (Workflow.passAttested x ti) := by
  ok_unfold [Workflow.passAttested]
  repeat' ev_step

theorem Ev.rejoinAttester {x : Stepping} {ti : Nat} (h : Ev e x) : Ev e (Workflow.rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' ev_step

theorem Ev.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ev e x) :
    Ev e (Workflow.moveOn x ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' ev_step

theorem Ev.settleAttestations {x : Stepping} (h : Ev e x) : Ev e (Workflow.settleAttestations x) := by
  ok_unfold [Workflow.settleAttestations]
  repeat' ev_step

end Functions

/-! ## The report's steppings keep rule 17's evidence -/

theorem recordDefect_evidence (st : Stepping) (t failed : Task) (role head summary record key : String) (b : Bool) :
    (recordDefect st t failed role head summary record key b).s.evidence = st.s.evidence := by
  unfold recordDefect
  first | rfl | (split; rfl)

theorem tellFailStands_evidence (x : Stepping) (T : Task) (role head claim : String) (failed : List String) :
    (tellFailStands x T role head claim failed).s.evidence = x.s.evidence := by
  unfold Workflow.tellFailStands Workflow.tellOnce
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals rfl

theorem recordMergedDefects_evidence (st : Stepping) (T : Task) (row : Row) (r : Report) :
    (recordMergedDefects st T row r).2.s.evidence = st.s.evidence := by
  have hf : ∀ (tasks : List Task) (ids : List String) (x : Stepping) (k : String) (b : Bool),
      (ids.foldl (fun x id => recordDefect x T (taskOf tasks id).1 r.role r.commit row.summary row.record k b)
        x).s.evidence = x.s.evidence := by
    intro tasks ids
    induction ids with
    | nil => intro x k b; rfl
    | cons id ids ih => intro x k b; exact (ih _ _ _).trans (recordDefect_evidence _ _ _ _ _ _ _ _ _)
  unfold recordMergedDefects
  dsimp only
  generalize onMainFailure st.s (namedFailed st.s T row) = b
  generalize (namedFailed st.s T row).filter (fun id => onMain (taskOf st.s.tasks id).1) = ids
  have hx := hf st.s.tasks ids st (if b = true then r.key else "") b
  cases b
  · first | exact hx | (split <;> exact hx)
  · simp only [↓reduceIte]
    rw [tellFailStands_evidence]
    first | exact hx | (split <;> exact hx)

theorem stepTaken_evidence (s : State) (t : Core.Time) (r : Report) :
    (stepTaken s t r).s.evidence = (takenSt s t r).s.evidence := by
  unfold stepTaken
  dsimp only
  split <;> rfl

theorem failSt_evidence (s : State) (t : Core.Time) (r : Report) :
    (MergedFailureReads.failSt s t r).s.evidence = (takenSt s t r).s.evidence := by
  unfold MergedFailureReads.failSt failureSt reviewSt testFailSt
  split
  · exact recordMergedDefects_evidence _ _ _ _
  · exact (recordMergedDefects_evidence _ _ _ _).trans (stepTaken_evidence s t r)

theorem rateStep_evidence (s : State) (t : Core.Time) (r : Report) (x : Stepping) :
    (rateStep s t r x).s.evidence = x.s.evidence := by
  unfold rateStep
  split <;> rfl

theorem readStep_evidence (s : State) (t : Core.Time) (r : Report) (x : Stepping) :
    (readStep s t r x).s.evidence = x.s.evidence := by
  unfold readStep
  split <;> rfl

/-- The settled evidence is the evidence rule 17 kept. -/
theorem settled_evidence (s : State) (t : Core.Time) (r : Report) :
    (settleAttestations (MergedFailureReads.preSettle s t r)).s.evidence = (takenSt s t r).s.evidence := by
  have h0 : Ev (takenSt s t r).s.evidence (MergedFailureReads.failSt s t r) := failSt_evidence s t r
  have h1 : Ev (takenSt s t r).s.evidence (MergedFailureReads.failMove s t r) := by
    unfold MergedFailureReads.failMove
    exact Ev.moveOn h0
  have h2 : Ev (takenSt s t r).s.evidence (MergedFailureReads.preSettle s t r) := by
    unfold MergedFailureReads.preSettle Ev
    rw [readStep_evidence, rateStep_evidence]
    exact h1
  exact Ev.settleAttestations h2

theorem foldl_evidence (kept : List Attestation) (st : Stepping) :
    (kept.foldl (fun x a => { x with s.evidence := putAttestation x.s.evidence (stampFail x.s.tasks a) }) st).s.evidence =
      (kept.map (stampFail st.s.tasks)).foldl putAttestation st.s.evidence := by
  induction kept generalizing st with
  | nil => rfl
  | cons a l ih =>
    simp only [List.foldl_cons, List.map_cons]
    exact ih _

/-- Rule 17 of a current report on a plan that attests puts each attestation rule 14c keeps into the input's
evidence, each fail with no receipt of its own stamped as the writer of it (`stampFail`). -/
theorem takenSt_evidence {s : State} {t : Core.Time} {r : Report} (hc : Case.current s r = true)
    (ha : s.attests = true) :
    (takenSt s t r).s.evidence = ((keptOf s r).map (stampFail (taken1 s t r).s.tasks)).foldl putAttestation s.evidence := by
  have hk : (keepEvidence (taken1 s t r) (keptOf s r)).s.evidence =
      ((keptOf s r).map (stampFail (taken1 s t r).s.tasks)).foldl putAttestation s.evidence := by
    rw [keepEvidence_foldl]
    exact foldl_evidence (keptOf s r) (taken1 s t r)
  rw [takenSt_attests (t := t) hc ha, keepAttestations_eq]
  split
  · exact hk
  · exact hk

/-! ## `putAttestation` at one key -/

/-- What `putAttestation` of `a` leaves at `a`'s key where `old` stood there: `old` where it was found and is newer
by attempt, then entry, and `a` otherwise. -/
def keptAt (a : Attestation) (old : Attestation × Bool) : Attestation × Bool :=
  if (old.2 && (compare a.attempt old.1.attempt).then (compare a.entry old.1.entry) == .lt) = true then old
  else (a, true)

theorem keptAt_keptAt (a : Attestation) (old : Attestation × Bool) : keptAt a (keptAt a old) = keptAt a old := by
  unfold keptAt
  by_cases h : (old.2 && (compare a.attempt old.1.attempt).then (compare a.entry old.1.entry) == .lt) = true
  · rw [RoundRules.ite_t h, RoundRules.ite_t h]
  · rw [RoundRules.ite_f h]
    exact ite_self _

theorem keptAt_old {a : Attestation} {old : Attestation × Bool} (h1 : old.2 = true)
    (h2 : (compare a.attempt old.1.attempt).then (compare a.entry old.1.entry) = .lt) : keptAt a old = old := by
  unfold keptAt
  rw [RoundRules.ite_t]
  rw [h1, h2]
  decide

theorem keptAt_new {a : Attestation} {old : Attestation × Bool}
    (h : ¬ (old.2 = true ∧ (compare a.attempt old.1.attempt).then (compare a.entry old.1.entry) = .lt)) :
    keptAt a old = (a, true) := by
  unfold keptAt
  rw [RoundRules.ite_f]
  intro hc
  apply h
  simp only [Bool.and_eq_true, beq_iff_eq] at hc
  exact hc

theorem evidenceOf_putAttestation_self {ev : List Attestation} (h : MergedFailureReads.EvSorted ev)
    (a : Attestation) :
    evidenceOf (putAttestation ev a) a.task a.attester a.position =
      keptAt a (evidenceOf ev a.task a.attester a.position) := by
  unfold putAttestation keptAt
  rcases hE : evidenceOf ev a.task a.attester a.position with ⟨old, ok⟩
  dsimp only
  by_cases hc : (ok && (compare a.attempt old.attempt).then (compare a.entry old.entry) == .lt) = true
  · first | rw [RoundRules.ite_t hc, RoundRules.ite_t hc] | simp only [RoundRules.ite_t hc]
    exact hE
  · first | rw [RoundRules.ite_f hc, RoundRules.ite_f hc] | simp only [RoundRules.ite_f hc]
    exact MergedFailureReads.evidenceOf_of_mem (MergedFailureReads.sorted_putEv h a) (mem_put_self _ _ _)

theorem evidenceOf_putAttestation_ne (ev : List Attestation) (a : Attestation) {task attester : String}
    {position : Int64} (hne : ¬ (a.task = task ∧ a.attester = attester ∧ a.position = position)) :
    evidenceOf (putAttestation ev a) task attester position = evidenceOf ev task attester position := by
  unfold putAttestation
  rcases evidenceOf ev a.task a.attester a.position with ⟨old, ok⟩
  dsimp only
  split
  · rfl
  · exact MergedFailureReads.evidenceOf_put_ne ev a hne

/-- Putting attestations of which each at `a0`'s key is `a0` leaves a key whose attestation `a0`'s put would keep. -/
theorem fold_fixed (a0 : Attestation) : ∀ (l ev : List Attestation), MergedFailureReads.EvSorted ev →
    (∀ b ∈ l, b.task = a0.task → b.attester = a0.attester → b.position = a0.position → b = a0) →
    keptAt a0 (evidenceOf ev a0.task a0.attester a0.position) = evidenceOf ev a0.task a0.attester a0.position →
    evidenceOf (l.foldl putAttestation ev) a0.task a0.attester a0.position =
      evidenceOf ev a0.task a0.attester a0.position
  | [], _, _, _, _ => rfl
  | b :: l, ev, hs, hb, hf => by
    rw [List.foldl_cons]
    have hb' : ∀ c ∈ l, c.task = a0.task → c.attester = a0.attester → c.position = a0.position → c = a0 :=
      fun c hc => hb c (List.mem_cons_of_mem _ hc)
    by_cases hk : b.task = a0.task ∧ b.attester = a0.attester ∧ b.position = a0.position
    · have e : b = a0 := hb b List.mem_cons_self hk.1 hk.2.1 hk.2.2
      rw [e]
      have hs' := MergedFailureReads.sorted_putAttestation hs a0
      have h1 := evidenceOf_putAttestation_self hs a0
      rw [hf] at h1
      rw [fold_fixed a0 l _ hs' hb' (by rw [h1, hf]), h1]
    · have hs' := MergedFailureReads.sorted_putAttestation hs b
      have h1 := evidenceOf_putAttestation_ne ev b hk
      rw [fold_fixed a0 l _ hs' hb' (by rw [h1, hf]), h1]

/-- Putting attestations that hold `a0`, and of which each at `a0`'s key is `a0`, leaves at that key what `a0`'s put
keeps. -/
theorem fold_hit (a0 : Attestation) : ∀ (l ev : List Attestation), MergedFailureReads.EvSorted ev →
    (∀ b ∈ l, b.task = a0.task → b.attester = a0.attester → b.position = a0.position → b = a0) → a0 ∈ l →
    evidenceOf (l.foldl putAttestation ev) a0.task a0.attester a0.position =
      keptAt a0 (evidenceOf ev a0.task a0.attester a0.position)
  | [], _, _, _, hm => absurd hm List.not_mem_nil
  | b :: l, ev, hs, hb, hm => by
    rw [List.foldl_cons]
    have hb' : ∀ c ∈ l, c.task = a0.task → c.attester = a0.attester → c.position = a0.position → c = a0 :=
      fun c hc => hb c (List.mem_cons_of_mem _ hc)
    by_cases hk : b.task = a0.task ∧ b.attester = a0.attester ∧ b.position = a0.position
    · have e : b = a0 := hb b List.mem_cons_self hk.1 hk.2.1 hk.2.2
      rw [e]
      have hs' := MergedFailureReads.sorted_putAttestation hs a0
      have h1 := evidenceOf_putAttestation_self hs a0
      rw [fold_fixed a0 l _ hs' hb' (by rw [h1, keptAt_keptAt]), h1]
    · have hs' := MergedFailureReads.sorted_putAttestation hs b
      have hm' : a0 ∈ l := by
        rcases List.mem_cons.1 hm with h | h
        · exact absurd ⟨by rw [h], by rw [h], by rw [h]⟩ hk
        · exact h
      have h1 := evidenceOf_putAttestation_ne ev b hk
      rw [fold_hit a0 l _ hs' hb' hm', h1]

/-! ## The evidence rule 14c keeps of a taken report -/

/-- Closes a loop body's steps on a running accumulator, branch by branch (`AttestRules`' `head_steps`). -/
local macro "kept_head_steps" : tactic =>
  `(tactic| ((intro _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all [AttestRules.OldAt])))

/-- Where rule 14c refuses nothing (`attestCode`), a current report at a step place of a plan that attests, whose step
attests inputs and which is no late review, keeps `attestationsKept`. -/
theorem attestationOf_kept {s : State} {t : Task} {row : Row} {entry : Run} {r : Report} {current late : Bool}
    (hcode : AttestRules.attestCode s t row entry r current late = "") (hc : current = true)
    (ha : s.attests = true) (hsp : isStepPlace t t.«at» = true) (hin : attestedInputs s t t.«at» ≠ [])
    (hl : late = false) :
    (attestationOf s t row entry r current late).1 = attestationsKept s t row entry r := by
  unfold AttestRules.attestCode at hcode
  unfold attestationOf
  simp only [Id.run, pure, RoundRules.bind_id]
  by_cases hP : current = true ∧ standing t = Implementing ∧ AttestRules.Settled s.pullRequest r
  · rw [RoundRules.ite_t hP] at hcode
    exact absurd hcode (by decide)
  have hb2 : ¬ ((current && implementsOnSettledPullRequest s t r) = true) := by
    intro h
    simp only [Bool.and_eq_true] at h
    exact hP ⟨h.1, (AttestRules.implementsOnSettledPullRequest_iff s t r).mp h.2⟩
  rw [RoundRules.ite_f hb2]
  rw [RoundRules.ite_f hP] at hcode
  have h0 : current = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true := ⟨hc, ha, hsp⟩
  have hcc : ¬ ((!current || !s.attests || !isStepPlace t t.«at») = true) := by simp [hc, ha, hsp]
  rw [RoundRules.ite_f hcc]
  rw [RoundRules.ite_f (show ¬¬ (current = true ∧ s.attests = true ∧ isStepPlace t t.«at» = true) from
    fun h => h h0)] at hcode
  have hpn : (r.verdict == VerdictPass && decide (r.failedTasks.length > 0) &&
        decide ((attestedInputs s t t.«at»).length > 0)) = true ↔
      (r.verdict = VerdictPass ∧ r.failedTasks ≠ [] ∧ attestedInputs s t t.«at» ≠ []) := by
    simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq, gt_iff_lt, List.length_pos_iff, and_assoc]
  by_cases hPN : r.verdict = VerdictPass ∧ r.failedTasks ≠ [] ∧ attestedInputs s t t.«at» ≠ []
  · rw [RoundRules.ite_t hPN] at hcode
    exact absurd hcode (by decide)
  rw [RoundRules.ite_f (fun h => hPN (hpn.mp h))]
  rw [RoundRules.ite_f hPN] at hcode
  rcases heq : attestationReport t.id (attestedInputs s t t.«at») r.failedTasks
    (reportFails s t (attestedInputs s t t.«at») r.role r.verdict r.failedTasks row.decision)
    with ⟨failed, code, words⟩
  try dsimp only
  obtain ⟨hcode', hfailed⟩ := AttestRules.report_rule heq (AttestRules.fails_iff s t (attestedInputs s t t.«at») row r)
  by_cases hn : AttestRules.namedCode s t (attestedInputs s t t.«at») row r ≠ ""
  · rw [RoundRules.ite_t hn] at hcode
    exact absurd hcode hn
  have hc0 : code = "" := by rw [hcode']; exact Classical.not_not.mp hn
  rw [RoundRules.ite_f (show ¬ ((code != "") = true) by rw [hc0]; decide)]
  rw [RoundRules.ite_f hn] at hcode
  have hnames : failed = AttestRules.Names s t (attestedInputs s t t.«at») row r :=
    AttestRules.report_names heq (AttestRules.fails_iff s t (attestedInputs s t t.«at») row r) hc0
  have hrej : (r.role == Reviewer && decide (failed.length > 0) && row.decision.state == DecisionApproved &&
        githubDecides s t failed) = true ↔
      (r.role = Reviewer ∧ AttestRules.FailedHolds s t (attestedInputs s t t.«at») row r ∧
        row.decision.state = DecisionApproved ∧
        AttestRules.GitHubDecides s t (AttestRules.Names s t (attestedInputs s t t.«at») row r)) := by
    rw [← hfailed hc0, ← hnames, ← AttestRules.githubDecides_iff]
    simp only [Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq, gt_iff_lt, List.length_pos_iff, and_assoc]
  by_cases hR : r.role = Reviewer ∧ AttestRules.FailedHolds s t (attestedInputs s t t.«at») row r ∧
      row.decision.state = DecisionApproved ∧
      AttestRules.GitHubDecides s t (AttestRules.Names s t (attestedInputs s t t.«at») row r)
  · rw [RoundRules.ite_t hR] at hcode
    exact absurd hcode (by decide)
  rw [RoundRules.ite_f (fun h => hR (hrej.mp h))]
  rw [RoundRules.ite_f hR] at hcode
  have hT1 : ¬ (attestedInputs s t t.«at» = [] ∧ (stepAt t t.«at»).1.implements = false ∨ late = true) := by
    rintro (⟨h, -⟩ | h)
    · exact hin h
    · rw [hl] at h
      exact Bool.false_ne_true h
  have hT : ((attestedInputs s t t.«at»).length == 0 && !(stepAt t t.«at»).1.implements || late) = true ↔
      (attestedInputs s t t.«at» = [] ∧ (stepAt t t.«at»).1.implements = false ∨ late = true) := by
    simp [List.length_eq_zero_iff]
  rw [RoundRules.ite_f (fun h => hT1 (hT.mp h))]
  rw [RoundRules.ite_f hT1] at hcode
  by_cases hW : t.wait ≠ ""
  · rw [RoundRules.ite_t hW] at hcode
    exact absurd hcode (by decide)
  rw [RoundRules.ite_f (show ¬ ((t.wait != "") = true) by simpa using hW)]
  rw [RoundRules.ite_f hW] at hcode
  rcases hci : completionInputs s t t.«at» with ⟨expected, ready⟩
  try dsimp only
  rw [hci] at hcode
  dsimp only at hcode
  by_cases hRd : ready = false
  · rw [RoundRules.ite_t hRd] at hcode
    exact absurd hcode (by decide)
  rw [RoundRules.ite_f (show ¬ ((!ready) = true) by simpa using hRd)]
  rw [RoundRules.ite_f hRd] at hcode
  have hS : (r.read.head != "" && (r.read.task != t.id || r.read.position != t.«at» || r.read.entry != entry.entry ||
      r.read.attempt != t.joinAttempt || r.read.head != r.commit ||
      r.read.inputs != expected)) = true ↔ AttestRules.StaleRead t entry r expected := by
    unfold AttestRules.StaleRead
    simp only [Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne, ne_eq, or_assoc]
  by_cases hSt : AttestRules.StaleRead t entry r expected
  · rw [RoundRules.ite_t hSt] at hcode
    exact absurd hcode (by decide)
  rw [RoundRules.ite_f (fun h => hSt (hS.mp h))]
  rw [RoundRules.ite_f hSt] at hcode
  split
  · rename_i o heq2
    obtain ⟨-, h2⟩ := AttestRules.head_some (t := t) (r := r) (by kept_head_steps) heq2
    rw [RoundRules.ite_t h2] at hcode
    exact absurd hcode (by decide)
  · rfl

/-- The attestation `attestationsKept` keeps of the input `id`: of `t`'s place, run `entry` and join attempt, read at
the report's commit, `fail` where the report fails `id`, `read` for a reviewer's approval where GitHub decides the step
(`githubDecides`). -/
def keptFor (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (id : String) : Attestation :=
  let fails := reportFails s t (attestedInputs s t t.«at») r.role r.verdict r.failedTasks row.decision
  let failed := (attestationReport t.id (attestedInputs s t t.«at») r.failedTasks fails).1
  { task := id, attester := t.id, position := t.«at», entry := entry.entry, attempt := t.joinAttempt,
    sourceHead := headOf (completionInputs s t t.«at»).1 id, readHead := r.commit,
    verdict := if failed.contains id then VerdictFail
      else if r.role == Reviewer && !fails && githubDecides s t (attestedInputs s t t.«at») then VerdictRead
      else VerdictPass,
    report := r.record }

theorem run_forIn_snoc {f : String → Attestation} :
    ∀ (l : List String) (acc : List Attestation)
      (body : String → List Attestation → Id (ForInStep (List Attestation))),
      (∀ id kept, body id kept = pure (ForInStep.yield (kept ++ [f id]))) →
      Id.run (forIn l acc body) = acc ++ l.map f
  | [], acc, _, _ => by simp
  | id :: l, acc, body, hb => by
    rw [List.forIn_cons, hb]
    first
      | show Id.run (forIn l (acc ++ [f id]) body) = _
      | simp only [pure_bind]
    rw [run_forIn_snoc l _ body hb]
    simp

/-- `attestationsKept` keeps one attestation of each input the step attests, in order. -/
theorem attestationsKept_eq (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    attestationsKept s t row entry r = (attestedInputs s t t.«at»).map (keptFor s t row entry r) := by
  ok_unfold [attestationsKept]
  refine (run_forIn_snoc (f := keptFor s t row entry r) (attestedInputs s t t.«at») [] _ ?_).trans
    (List.nil_append _)
  intro id kept
  unfold keptFor
  dsimp only

/-! ## The failure the report names, and the step it attests at -/

theorem attests_of_mem {s : State} {T : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s T p) :
    s.attests = true := by
  cases ha : s.attests
  · simp [attestedInputs, ha] at h
  · rfl

/-- A task that stands testing, at a step or reviewing stands at a step place. -/
theorem isStepPlace_of {T : Task}
    (h : standing T = Testing ∨ standing T = StepPhase ∨ standing T = Reviewing) : isStepPlace T T.«at» = true := by
  unfold isStepPlace
  unfold standing at h
  by_cases hs : (T.state == TaskRunning || T.state == TaskPassed) = true
  · rw [RoundRules.ite_t hs] at h
    rcases hst : stepAt T T.«at» with ⟨step, ok⟩
    rw [hst] at h
    cases ok
    · simp only [Bool.false_eq_true, ↓reduceIte] at h
      rcases h with h | h | h <;> exact absurd h (by decide)
    · have h' : step.phase = Testing ∨ step.phase = StepPhase ∨ step.phase = Reviewing := h
      show (true && step.phase != Retro && step.phase != Merging) = true
      rcases h' with h' | h' | h' <;> rw [h'] <;> decide
  · rw [RoundRules.ite_f hs] at h
    split at h
    · rcases h with h | h | h <;> exact absurd h (by decide)
    · split at h
      · rcases h with h | h | h <;> exact absurd h (by decide)
      · split at h <;> rcases h with h | h | h <;> exact absurd h (by decide)

theorem row_role (s : State) (r : Report) : (Case.row s r).role = r.role := by
  unfold Case.row
  split
  · exact (rowAt_key _ _ _ _).2.2
  · exact (rowAt_key _ _ _ _).2.2

/-- Each attested input the report's failure names is one it fails: its attestation is a fail. -/
theorem failed_of_named {s : State} {r : Report} {id : String} (hR : ReadsFailure s r)
    (hsp : isStepPlace (Case.task s r) (Case.task s r).«at» = true)
    (hin : id ∈ attestedInputs s (Case.task s r) (Case.task s r).«at»)
    (hid : id ∈ MergedNeverBack.reportedFailureNames s r) :
    (keptFor s (Case.task s r) (Case.row s r) (Case.entry s r) r id).verdict = VerdictFail := by
  rw [MergedFailureReads.reportedFailureNames_eq hR] at hid
  have hlen : ((attestedInputs s (Case.task s r) (Case.task s r).«at»).length == 0) = false := by
    have := List.length_pos_of_mem hin
    simp only [beq_eq_false_iff_ne, ne_eq]
    omega
  have hrole : (Case.row s r).role = r.role := row_role s r
  unfold namedFailed MergedNeverBack.reportedFailureRow at hid
  simp only [hsp, hlen, hrole, Bool.not_true, Bool.false_or, Bool.false_eq_true, ↓reduceIte] at hid
  split at hid
  · exact absurd hid List.not_mem_nil
  · unfold keptFor
    dsimp only
    rw [RoundRules.ite_t]
    first | exact List.elem_eq_true_of_mem hid | simpa using hid

/-! ## The evidence of each named task -/

/-- **The evidence of clause (a) of `MergedNeverBack.MergedFailureStands`.** Under its premises, the settled evidence
holds, for each named task the step attests, the old attestation where `putAttestation` keeps it, and the fail the
report keeps otherwise. -/
theorem evidence_kept {s : State} {t : Core.Time} {r : Report} (h : MergedFailureReads.Prem s r) :
    ∀ id ∈ MergedNeverBack.reportedFailureNames s r,
      MergedNeverBack.FailEvidenceKept s r (settleAttestations (MergedFailureReads.preSettle s t r)).s id := by
  intro id hid
  have hR := MergedFailureReads.readsFailure_of (List.ne_nil_of_mem hid)
  unfold MergedNeverBack.FailEvidenceKept
  dsimp only
  intro hin
  have ha := attests_of_mem hin
  have hst : standing (Case.task s r) = Testing ∨ standing (Case.task s r) = StepPhase ∨
      standing (Case.task s r) = Reviewing := by
    rcases hR with ⟨hT | hT, -⟩ | hV
    · exact Or.inl hT
    · exact Or.inr (Or.inl hT)
    · exact Or.inr (Or.inr hV)
  have hsp := isStepPlace_of hst
  have hcode : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "" :=
    Classical.byContradiction fun hne => h.taken.2 (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hne)))))
  have hkept : keptOf s r = attestationsKept s (Case.task s r) (Case.row s r) (Case.entry s r) r :=
    attestationOf_kept hcode h.current ha hsp (List.ne_nil_of_mem hin) h.late
  have hver := failed_of_named hR hsp hin hid
  rw [settled_evidence, takenSt_evidence h.current ha, hkept, attestationsKept_eq, List.map_map]
  -- The kept fail of `id`, as the loop writes it: the stamp writes its receipt alone (`stampFail_*`).
  let A := keptFor s (Case.task s r) (Case.row s r) (Case.entry s r) r
  let a0 := stampFail (taken1 s t r).s.tasks (A id)
  have hfold : evidenceOf (List.foldl putAttestation s.evidence ((attestedInputs s (Case.task s r)
        (Case.task s r).«at»).map (stampFail (taken1 s t r).s.tasks ∘ A)))
        id (Case.task s r).id (Case.task s r).«at» =
      keptAt a0 (evidenceOf s.evidence id (Case.task s r).id (Case.task s r).«at») := by
    have hh := fold_hit a0 ((attestedInputs s (Case.task s r) (Case.task s r).«at»).map
        (stampFail (taken1 s t r).s.tasks ∘ A)) s.evidence h.evidence ?_ (List.mem_map.mpr ⟨id, hin, rfl⟩)
    · rwa [show a0.task = id from stampFail_task _ _, show a0.attester = (Case.task s r).id from stampFail_attester _ _,
        show a0.position = (Case.task s r).«at» from stampFail_position _ _] at hh
    · intro b hb h1 _ _
      obtain ⟨id', -, rfl⟩ := List.mem_map.mp hb
      have e : id' = id := by
        have h2 : (A id').task = a0.task := (stampFail_task _ _).symm.trans h1
        rw [show a0.task = id from stampFail_task _ _] at h2
        exact h2
      exact congrArg (stampFail (taken1 s t r).s.tasks ∘ A) e
  have hat : a0.attempt = (A id).attempt := stampFail_attempt _ _
  have hen : a0.entry = (A id).entry := stampFail_entry _ _
  refine ⟨fun hc => ?_, fun hc => ?_⟩
  · rw [hfold]
    exact keptAt_old (a := a0) hc.1 (by rw [hat, hen]; exact hc.2)
  · rw [hfold, keptAt_new (a := a0) (by rw [hat, hen]; exact hc)]
    exact ⟨rfl, (stampFail_verdict _ _).trans hver, (stampFail_readHead _ _).trans rfl,
      (stampFail_report _ _).trans rfl⟩

/-- info: 'Workflow.MergedFailureKept.evidence_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms evidence_kept

end MergedFailureKept
end Workflow
