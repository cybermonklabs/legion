import Cores.Workflow.DoneOnlyStep
import Cores.Workflow.Proofs

/-!
# Over every step: a task never leaves its merge while a rerun is owed (INFRA-6532 S3)

LEGION ruled at 2026-12-18 16:27Z, and again at 16:54Z, that a task never leaves its merge while a rerun is owed, to be
proved over every step of the core with no contract on the event. `step_keeps_merge` states it over every event of the
copy's `step`, from every state whose task ids are distinct (the loader's contract, `C5Frames.DistinctTasks`): the task
at an index whose place is its merge step, unfinished, and that owes a rerun, stands after the step at its merge step,
unfinished, or owes no rerun.

The rule is written on the task's place, not with `standing`: `standing` reads a task held for its children at its
merge (`holdsStart`) as held, so a rule on `standing` would say nothing of it. "Unfinished" is none of done, passed and
verifying (the W4 reading, `scratch/s3-copy-changes.md`): passed is a finished state like done, every step of the line
passed, and the copy writes it only through `doneState`, for a task with no merge step, which owes no rerun.

The copy keeps each task at its index (it writes tasks only by `putTask`), so the rule is stated per index.

The proof walks a per-id invariant (`Stays`): every task of the tracked id stands at its merge, unfinished, or owes no
rerun (`Holds`). Every function of the copy keeps it, with three call-site facts:

- a move (`moveOn`) and a return (`returnWork`) of the task at an index need that task free of reruns where it has the
  tracked id (`MergeKept.FreeOf`): a report moves only a task that does not stand at its merge (`notAt_*`), the
  pull-request event only one that implements, the attestations' settle skips a task at its merge that owes a rerun
  (Step.lean, the skip that applies LEGION's 16:27Z rule), and a settled round moves only off a review step (`free_rejected`,
  `free_approved`);
- an entry's take of a merge already made (`takeMerge`) only happens owing no rerun (`takesMergeNow`, LEGION 16:27Z);
- a reset of the approval (`resetApproval`) writes the reruns only of the task the event names, which still stands
  where the step's input stood it (`AllAt`).

Every return out of the merge clears the reruns (`returnInput`, `rejoinAttester`, `clearReruns`), and a stale step's
pass keeps the task's place (`rerunPassed`), at every phase since S3Sheet's copy change of 2026-12-18 (LEGION
2026-12-17 23:31Z, point 2).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

namespace MergeStep

/-- The task's place is its merge step, and it is unfinished: not done, not passed, not verifying. -/
def AtMerge (T : Task) : Prop :=
  (stepAt T T.«at»).1.phase = Merging ∧ T.state ≠ TaskDone ∧ T.state ≠ TaskPassed ∧ T.state ≠ TaskVerifying

/-- The task stands at its merge, unfinished, or owes no rerun. -/
def Holds (T : Task) : Prop := AtMerge T ∨ T.reruns = []

/-- `Holds` of the task where it has the id `id`. -/
def HoldsOf (id : String) (T : Task) : Prop := T.id = id → Holds T

/-- Every task of `l` with the id `id` holds. -/
def StaysIn (id : String) (l : List Task) : Prop := ∀ T ∈ l, HoldsOf id T

/-- Every task of the stepping with the id `id` holds. -/
def Stays (id : String) (x : Stepping) : Prop := StaysIn id x.s.tasks

/-- The task stands at its merge, unfinished, where it has the id `id`. -/
def AtOf (id : String) (T : Task) : Prop := T.id = id → AtMerge T

/-- Every task of `l` with the id `id` stands at its merge, unfinished. -/
def AllAt (id : String) (l : List Task) : Prop := ∀ T ∈ l, AtOf id T

variable {id : String}

theorem holdsOf_default : HoldsOf id (default : Task) := fun _ => Or.inr rfl

theorem StaysIn.getD {l : List Task} (h : StaysIn id l) (i : Nat) : HoldsOf id (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD]
  cases hi : l[i]? with
  | none => exact holdsOf_default
  | some T => exact h T (List.mem_of_getElem? hi)

theorem Stays.getD {x : Stepping} (h : Stays id x) (i : Nat) : HoldsOf id (x.s.tasks.getD i default) :=
  StaysIn.getD h i

theorem StaysIn.set {l : List Task} {i : Nat} {u : Task} (h : StaysIn id l) (hu : HoldsOf id u) :
    StaysIn id (l.set i u) := by
  intro T hT
  rcases List.mem_or_eq_of_mem_set hT with hT | rfl
  · exact h T hT
  · exact hu

theorem AllAt.stays {l : List Task} (h : AllAt id l) : StaysIn id l := fun T hT hid => Or.inl (h T hT hid)

theorem AllAt.getD {l : List Task} (h : AllAt id l) {i : Nat} (hi : i < l.length) : AtOf id (l.getD i default) := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  exact h _ (List.getElem_mem hi)

theorem stepAt_congr {t u : Task} (h2 : u.«at» = t.«at») (h3 : u.line = t.line) :
    stepAt u u.«at» = stepAt t t.«at» := by
  unfold stepAt
  rw [h2, h3]

theorem AtMerge.congr {t u : Task} (h : AtMerge t) (h2 : u.«at» = t.«at») (h3 : u.line = t.line)
    (h4 : u.state = t.state) : AtMerge u := by
  obtain ⟨hp, hs⟩ := h
  exact ⟨by rw [stepAt_congr h2 h3]; exact hp, by rw [h4]; exact hs⟩

theorem HoldsOf.fields {t u : Task} (h : HoldsOf id t) (h1 : u.id = t.id) (h2 : u.«at» = t.«at»)
    (h3 : u.line = t.line) (h4 : u.state = t.state) (h5 : u.reruns = t.reruns) : HoldsOf id u := fun hu => by
  rcases h (h1.symm.trans hu) with hm | hr
  · exact Or.inl (hm.congr h2 h3 h4)
  · exact Or.inr (h5.trans hr)

theorem HoldsOf.live {t u : Task} (h : HoldsOf id t) (h1 : u.id = t.id) (h2 : u.«at» = t.«at»)
    (h3 : u.line = t.line) (h5 : u.reruns = t.reruns)
    (h4 : u.state ≠ TaskDone ∧ u.state ≠ TaskPassed ∧ u.state ≠ TaskVerifying) : HoldsOf id u := fun hu => by
  rcases h (h1.symm.trans hu) with hm | hr
  · exact Or.inl ⟨by rw [stepAt_congr h2 h3]; exact hm.1, h4⟩
  · exact Or.inr (h5.trans hr)

theorem HoldsOf.free {u : Task} (h : u.reruns = []) : HoldsOf id u := fun _ => Or.inr h

theorem live_running : TaskRunning ≠ TaskDone ∧ TaskRunning ≠ TaskPassed ∧ TaskRunning ≠ TaskVerifying := by decide

theorem live_held : TaskHeldForChildren ≠ TaskDone ∧ TaskHeldForChildren ≠ TaskPassed ∧
    TaskHeldForChildren ≠ TaskVerifying := by decide

theorem live_awaiting : TaskAwaitingChildren ≠ TaskDone ∧ TaskAwaitingChildren ≠ TaskPassed ∧
    TaskAwaitingChildren ≠ TaskVerifying := by decide

theorem HoldsOf.ofFree {t u : Task} (hf : MergeKept.FreeOf id t) (h1 : u.id = t.id) (h5 : u.reruns = t.reruns) :
    HoldsOf id u :=
  fun hu => Or.inr (h5.trans (hf (h1.symm.trans hu)))

/-- A task written with only its reruns changed, from one that stands at its merge where it has the id. -/
theorem HoldsOf.atMerge {t u : Task} (h : AtOf id t) (h1 : u.id = t.id) (h2 : u.«at» = t.«at»)
    (h3 : u.line = t.line) (h4 : u.state = t.state) : HoldsOf id u :=
  fun hu => Or.inl ((h (h1.symm.trans hu)).congr h2 h3 h4)

/-- A task that holds and does not stand at its merge owes no rerun. -/
theorem HoldsOf.free_of {T : Task} (h : HoldsOf id T) (hA : ¬ AtMerge T) : MergeKept.FreeOf id T := fun hid => by
  rcases h hid with hm | hr
  · exact absurd hm hA
  · exact hr

/-! ## Through the copy's `do` blocks -/

theorem Stays.mk {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : Stays id x)
    (ht : S.tasks = x.s.tasks) : Stays id { s := S, effects := E, «at» := t } := by
  show StaysIn id S.tasks
  rw [ht]
  exact h

theorem Stays.put {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : Stays id x) (ht : S.tasks = putTask x.s.tasks i T) (hT : HoldsOf id T) :
    Stays id { s := S, effects := E, «at» := t } := by
  show StaysIn id S.tasks
  rw [ht]
  exact StaysIn.set h hT

theorem Stays.tasks {x y : Stepping} (h : Stays id x) (e : y.s.tasks = x.s.tasks) : Stays id y := by
  show StaysIn id y.s.tasks
  rw [e]
  exact h

def StaysP (id : String) (p : Bool × Stepping) : Prop := Stays id p.2

def StaysStep (id : String) : ForInStep Stepping → Prop
  | .yield y => Stays id y
  | .done y => Stays id y

def StaysStepM (id : String) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Stays id z.1
  | .done z => Stays id z.1

def OptStays (id : String) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → StaysP id r

def OptStaysStep (id : String) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptStays id z.1
  | .done z => OptStays id z.1

theorem ms_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : Stays id x) (hy : Stays id y) :
    Stays id (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ms_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Stays id m)
    (hk : ∀ y, Stays id y → Stays id (k y)) : Stays id (m >>= k) := hk _ hm

theorem msP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Stays id m)
    (hk : ∀ y, Stays id y → StaysP id (k y)) : StaysP id (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ms_pure {x : Stepping} (h : Stays id x) : Stays id (Pure.pure x : Id Stepping) := h

theorem ms_run {x : Id Stepping} (h : Stays id x) : Stays id (Id.run x) := h

theorem msP_run {x : Id (Bool × Stepping)} (h : StaysP id x) : StaysP id (Id.run x) := h

theorem msP_pure {x : Stepping} {b : Bool} (h : Stays id x) : StaysP id (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem msP_mk {x : Stepping} {b : Bool} (h : Stays id x) : StaysP id (b, x) := h

theorem msP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : StaysP id x) (hy : StaysP id y) :
    StaysP id (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem ms_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Stays id init) (hf : ∀ x ∈ l, ∀ y, Stays id y → StaysStep id (f x y)) : Stays id (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ms_forIn_range {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Stays id init) (hf : ∀ x, ∀ y, Stays id y → StaysStep id (f x y)) : Stays id (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact ms_forIn h0 fun x _ y hy => hf x y hy

theorem ms_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Stays id init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Stays id y.1 → StaysStepM id (f x y)) :
    Stays id (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ms_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : Stays id (Id.run m).1) (hk : ∀ y : Stepping × β, Stays id y.1 → Stays id (k y)) :
    Stays id (m >>= k : Id Stepping) := hk _ hm

theorem msStepM_yield {β : Type} {x : Stepping} {b : β} (h : Stays id x) :
    StaysStepM id (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem msStepM_done {β : Type} {x : Stepping} {b : β} (h : Stays id x) :
    StaysStepM id (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem msStepM_yield_var {β : Type} {y : Stepping × β} (h : Stays id y.1) :
    StaysStepM id (Pure.pure (ForInStep.yield y) : Id _) := h

theorem msStepM_done_var {β : Type} {y : Stepping × β} (h : Stays id y.1) :
    StaysStepM id (Pure.pure (ForInStep.done y) : Id _) := h

theorem msStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Stays id m)
    (hk : ∀ y, Stays id y → StaysStep id (k y)) : StaysStep id (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem msStep_yield {y : Stepping} (h : Stays id y) : StaysStep id (Pure.pure (ForInStep.yield y) : Id _) := h

theorem msStep_done {y : Stepping} (h : Stays id y) : StaysStep id (Pure.pure (ForInStep.done y) : Id _) := h

theorem msStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : StaysStep id x)
    (hy : StaysStep id y) : StaysStep id (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optMs_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptStays id init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptStays id y.1 → OptStaysStep id (f x y)) :
    OptStays id (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem msP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptStays id (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptStays id y.1 → StaysP id (k y)) :
    StaysP id (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optMsStep_done {β : Type} {x : Stepping} {b : Bool} {c : β} (h : Stays id x) :
    OptStaysStep id (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optMsStep_yield_none {β : Type} {c : β} :
    OptStaysStep id (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optMsStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptStays id o) :
    OptStaysStep id (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optMs_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptStays id o) (hr : o = some r) :
    StaysP id (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optMs_none : OptStays id none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `Stays`, `StaysP`, `StaysStep`, `StaysStepM`, `OptStays` or `OptStaysStep` by the head of the term the
goal names: `DoneOnlyWalk`'s `kd_step` for this walk, with the lemma `Stays.f` for each function `f` of the copy, a
record update by `Stays.mk` or, where it writes a task, `Stays.put`, and a task written `HoldsOf` reads. -/
elab "ms_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ms_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``Workflow.MergeStep.HoldsOf then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
    let hd := T.getAppFn.constName?
    if T.isFVar then
      evalTactic (← `(tactic| assumption))
      return
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine Stays.getD ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      -- The written task's state (field 3) and reruns (field 21): a live state constant (running, held for its
      -- children, awaiting them) is read by its lemma, and the reruns `[]` free; anything else is read from the task it
      -- was written from, by rfl at reducible.
      let args := T.getAppArgs
      let stateLit := args.size > 21 && (args[3]!).isConst
      let rerunsNil := args.size > 21 && (args[21]!).isAppOf ``List.nil
      let lives : Array (TSyntax `term) := #[← `(live_running), ← `(live_held), ← `(live_awaiting)]
      let mut tacs : Array (TSyntax `tactic) := #[]
      if rerunsNil then
        tacs := tacs.push (← `(tactic| (refine HoldsOf.free ?_; rfl)))
      tacs := tacs.push (← `(tactic| (with_reducible refine HoldsOf.fields (Stays.getD ?_ _) rfl rfl rfl rfl rfl)))
      if stateLit then
        for L in lives do
          tacs := tacs.push (← `(tactic| (with_reducible refine HoldsOf.live (Stays.getD ?_ _) rfl rfl rfl rfl $L)))
      for ldecl in (← getLCtx) do
        if ldecl.isImplementationDetail then continue
        let ty := (← instantiateMVars ldecl.type).consumeMData
        if ty.getAppFn.constName? == some ``Workflow.MergeStep.HoldsOf then
          let h ← Term.exprToSyntax (mkFVar ldecl.fvarId)
          tacs := tacs.push (← `(tactic| (with_reducible exact HoldsOf.fields $h rfl rfl rfl rfl rfl)))
          if stateLit then
            for L in lives do
              tacs := tacs.push (← `(tactic| (with_reducible exact HoldsOf.live $h rfl rfl rfl rfl $L)))
      for tac in tacs do
        let saved ← saveState
        try
          withoutRecover (evalTactic tac)
          return
        catch _ =>
          saved.restore
      throwError "ms_step: no closer for {T}"
    throwError "ms_step: no closer for {T}"
  unless pred == some ``Workflow.MergeStep.Stays || pred == some ``Workflow.MergeStep.StaysP ||
      pred == some ``Workflow.MergeStep.StaysStep || pred == some ``Workflow.MergeStep.StaysStepM ||
      pred == some ``Workflow.MergeStep.OptStays || pred == some ``Workflow.MergeStep.OptStaysStep do
    throwError "ms_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.MergeStep.OptStays then
    evalTactic (← `(tactic| first | exact optMs_none | apply optMs_forIn))
    return
  if pred == some ``Workflow.MergeStep.StaysStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply msStepM_done_var; assumption) | apply msStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply msStepM_yield_var; assumption) | apply msStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.MergeStep.OptStaysStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optMsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optMsStep_yield_none | apply optMsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.MergeStep.Stays then `(tactic| first | split | apply ms_ite)
      else if pred == some ``Workflow.MergeStep.StaysP then `(tactic| first | split | apply msP_ite)
      else if pred == some ``Workflow.MergeStep.StaysStep then `(tactic| first | split | apply msStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.MergeStep.StaysP then `(tactic| first | apply msP_bind | apply msP_bind_early)
        else if pred == some ``Workflow.MergeStep.StaysStep then `(tactic| apply msStep_bind)
        else `(tactic| first | apply ms_bind | apply ms_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply ms_forIn | apply ms_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ms_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.MergeStep.StaysP then `(tactic| apply msP_run) else `(tactic| apply ms_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.MergeStep.StaysStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply msStep_yield)
          | _ => `(tactic| apply msStep_done)
        else if pred == some ``Workflow.MergeStep.StaysP then
          if x.appArg!.isFVar then `(tactic| (apply optMs_some <;> assumption)) else `(tactic| apply msP_pure)
        else `(tactic| apply ms_pure)
      else if c == ``Prod.mk then `(tactic| apply msP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine Stays.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.MergeStep.Stays c'.componentsRev.head!.toString)
          `(tactic| (show StaysP _ _; apply $lemma))
        | none => throwError "ms_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine Stays.mk ?_ rfl
          | refine Stays.put ?_ rfl ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.MergeStep.Stays c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ms_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

theorem Stays.ofList {y : Stepping} {l : List Task} (h : StaysIn id l) (e : y.s.tasks = l) : Stays id y := by
  show StaysIn id y.s.tasks
  rw [e]
  exact h

/-- A record update that writes one task, which holds where it stands in the list. -/
theorem Stays.putAt {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : Stays id x) (ht : S.tasks = putTask x.s.tasks i T) (hT : i < x.s.tasks.length → HoldsOf id T) :
    Stays id { s := S, effects := E, «at» := t } := by
  show StaysIn id S.tasks
  rw [ht, putTask]
  by_cases hi : i < x.s.tasks.length
  · exact StaysIn.set h (hT hi)
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact h

/-- Each task of `b` is `a`'s, or `a`'s made done from passed (`finishAttested`): passed is no place at the merge. -/
theorem Stays.whole {a b : Stepping} (h : Stays id a) (hW : SettleFrame.Whole a b) : Stays id b := by
  intro T hT
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hT
  have hl : j < a.s.tasks.length := by rw [← hW.1.length]; exact hj
  have hd := hW.2 j
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hl,
    Option.getD_some] at hd
  have ha : HoldsOf id a.s.tasks[j] := h _ (List.getElem_mem hl)
  rcases hd with e | ⟨hp, e⟩
  · rw [e]; exact ha
  · rw [e]
    intro hid
    rcases ha hid with hm | hr
    · exact absurd hp hm.2.2.1
    · exact Or.inr hr

/-! ## The functions that keep the tasks -/

theorem Stays.emit {x : Stepping} {f : Effect} (h : Stays id x) : Stays id (emit x f).2 := Stays.tasks h rfl

theorem Stays.spend {x : Stepping} {r : Report} (h : Stays id x) : Stays id (spend x r) := Stays.tasks h rfl

theorem Stays.owe {x : Stepping} {k : EffectKind} {o : Owe} (h : Stays id x) : Stays id (owe x k o) :=
  Stays.tasks h (C5Reach.owe_tasks x k o)

theorem Stays.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Stays id x) :
    Stays id (mootOwed x m by_) := Stays.tasks h (C5Reach.mootOwed_tasks x m by_)

theorem Stays.leftFrom {x : Stepping} {t : Task} {place : Int64} (h : Stays id x) : Stays id (leftFrom x t place) :=
  Stays.tasks h (C5Reach.leftFrom_tasks x t place)

theorem Stays.clearRejoinedRound {x : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Stays id x) :
    Stays id (clearRejoinedRound x t place step) :=
  Stays.tasks h (by rw [clearRejoinedRound_eq])

theorem Stays.closeOwed {x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : Stays id x) :
    Stays id (closeOwed x m outcome) := by
  rw [closeOwed_eq]
  exact Stays.mk h rfl

theorem Stays.tellEnded {x : Stepping} {n : Notice} (h : Stays id x) : Stays id (tellEnded x n) :=
  Stays.tasks h (C5Reach.tellEnded_tasks x n)

theorem Stays.forgetRunningAgent {x : Stepping} {task : String} (h : Stays id x) :
    Stays id (forgetRunningAgent x task) := Stays.tasks h (C5Reach.forget_tasks x task)

theorem Stays.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Stays id x) :
    Stays id (rememberRunningAgent x t step claim) := Stays.tasks h (C5Reach.remember_tasks x t step claim)

theorem Stays.rememberHeldRetroAgent {x : Stepping} {task : String} (h : Stays id x) :
    Stays id (rememberHeldRetroAgent x task) := Stays.tasks h (C5Reach.rememberHeld_tasks x task)

theorem Stays.removeAgentWait {x : Stepping} {i : Nat} (h : Stays id x) : Stays id (removeAgentWait x i) :=
  Stays.tasks h rfl

theorem Stays.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Stays id x) :
    Stays id (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact Stays.removeAgentWait (Stays.emit h)

theorem Stays.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Stays id x) :
    Stays id (mootAgentTask x task by_) := Stays.tasks h (C5Reach.mootAgentTask_tasks' x task by_)

theorem Stays.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : Stays id x) : Stays id (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact Stays.mk h rfl

theorem Stays.markAgentWait {q : Stepping} {from_ : Nat} {id' : String} {why : FailedInput} (h : Stays id q) :
    Stays id (markAgentWait q from_ id' why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id' why
  rw [hws]
  exact Stays.mk h rfl

theorem Stays.tellInputHead {x : Stepping} {input source verdict head : String} (h : Stays id x) :
    Stays id (tellInputHead x input source verdict head) :=
  Stays.tasks h (SettleFrame.same_tellInputHead x input source verdict head).1

theorem Stays.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : Stays id x) :
    Stays id (queueAttestationRead x s' t) := Stays.tasks h (SettleFrame.same_queue x s' t).1

private theorem atMerge_of_standing {T : Task} (hs : standing T = Merging)
    (hNP : merges T = true → T.state ≠ TaskPassed) : AtMerge T := by
  have hp : (stepAt T T.«at»).1.phase = Merging := by
    unfold standing at hs
    rcases he : stepAt T T.«at» with ⟨step, ok⟩
    rw [he] at hs
    dsimp only at hs ⊢
    split at hs
    · cases ok
      · exact absurd hs (by decide)
      · exact hs
    · repeat' split at hs
      all_goals exact absurd hs (by decide)
  have hm : merges T = true := by
    unfold stepAt at hp
    split at hp
    · exact absurd hp (by decide)
    · dsimp only at hp
      rw [List.getD_eq_getElem?_getD] at hp
      cases he : T.line[(T.«at» - 1).toNatClampNeg]? with
      | none => rw [he, Option.getD_none] at hp; exact absurd hp (by decide)
      | some step =>
        rw [he, Option.getD_some] at hp
        exact List.any_eq_true.mpr ⟨step, List.mem_of_getElem? he, by simp [hp]⟩
  have hrun : T.state = TaskRunning := by
    unfold standing at hs
    split at hs
    · rename_i h
      simp only [Bool.or_eq_true, beq_iff_eq] at h
      exact h.resolve_right (hNP hm)
    · repeat' split at hs
      all_goals exact absurd hs (by decide)
  exact ⟨hp, by rw [hrun]; exact live_running⟩

private theorem stays_putReruns {x y : Stepping} {ti : Nat} {reruns : List Int64}
    (h : Stays id x) (hA : ti < x.s.tasks.length → AtOf id (x.s.tasks.getD ti default))
    (e : y.s.tasks = putTask x.s.tasks ti { x.s.tasks.getD ti default with reruns }) :
    Stays id y := by
  by_cases hi : ti < x.s.tasks.length
  · exact Stays.ofList (StaysIn.set h (HoldsOf.atMerge (hA hi) rfl rfl rfl rfl)) e
  · exact Stays.tasks h (e.trans (List.set_eq_of_length_le (Nat.le_of_not_gt hi)))

/-- At the merge the checked notification may join a reviewer rerun. The loader excludes passed merging tasks. -/
theorem Stays.tellMerger {x : Stepping} {ti : Nat} (h : Stays id x)
    (hNP : ∀ T ∈ x.s.tasks, T.id = id → merges T = true → T.state ≠ TaskPassed) :
    Stays id (tellMerger x ti) := by
  by_cases hs : standing (x.s.tasks.getD ti default) = Merging
  · rcases Rows.tellMerger_tasks x ti with e | e
    · exact Stays.tasks h e
    · exact stays_putReruns h (fun hi hid => atMerge_of_standing hs (hNP _ (Rows.getD_mem hi) hid)) e
  · exact Stays.tasks h (Rows.tellMerger_tasks_off_merge x ti hs)

private theorem stays_checkMergerApproval {x : Stepping} {ti : Nat} (h : Stays id x)
    (hNP : ∀ T ∈ x.s.tasks, T.id = id → merges T = true → T.state ≠ TaskPassed) :
    Stays id (checkMergerApproval x ti).2 :=
  Stays.tasks (Stays.tellMerger (ti := ti) h hNP) (Rows.tellMergerApproval_tasks _ _).symm

/-- INFRA-6532 spec R7 (revised 2026-12-19): the completion's clear of the task's round obligation writes only the
task's `round`. -/
theorem Stays.clearRound {x : Stepping} {ti : Nat} (h : Stays id x) : Stays id (clearRound x ti) :=
  Stays.put (i := ti) h rfl (HoldsOf.fields (h.getD ti) rfl rfl rfl rfl rfl)

/-- The end of the round obligation emits its moot and writes only the task's `round`. -/
theorem Stays.endRound {x : Stepping} {ti : Nat} (h : Stays id x) : Stays id (endRound x ti) := by
  ok_unfold [Workflow.endRound]
  repeat' ms_step

/-- The round's effect writes only the task's `round` (its episode). -/
theorem Stays.openRound {x : Stepping} {ti : Nat} {w : StepRecord} (h : Stays id x) :
    Stays id (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' ms_step

theorem Stays.roundOpens {x : Stepping} {ti : Nat} {by_ : String} {w : StepRecord} (h : Stays id x) :
    Stays id (roundOpens x ti by_ w) := by
  unfold Workflow.roundOpens
  split
  · exact Stays.openRound h
  · exact h

theorem Stays.tellStuckMergeState {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : Stays id x) : Stays id (tellStuckMergeState x t row r by_) :=
  Stays.tasks h (C5Reach.tellStuckMergeState_tasks x t row r by_)

theorem Stays.stuckRound {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Stays id x) :
    Stays id (stuckRound x t row r by_) := Stays.tasks h (C5Reach.stuckRound_tasks x t row r by_)

theorem Stays.tellRejection {x : Stepping} {t : Task} {row : Row} {o : Nat} {b : String} (h : Stays id x) :
    Stays id (tellRejection x t row o b) := Stays.tasks h (tellRejection_tasks x t row o b)

theorem Stays.tellPullRequestAtAnotherHead {x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : Stays id x) : Stays id (tellPullRequestAtAnotherHead x t c pr) := Stays.tasks h rfl

theorem Stays.startApproval {x : Stepping} {d : ReviewDecision} {rv : Review} (h : Stays id x) :
    Stays id (startApproval x d rv) := Stays.tasks h (startApproval_frame x d rv)

theorem Stays.decideEach {x : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : Stays id x) : Stays id (decideEach x t rv d own li linked entry) :=
  Stays.tasks h (decideEach_frame x t rv d own li linked entry).1

theorem Stays.tellLateReview {x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : Stays id x) : Stays id (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ms_step

theorem Stays.mergerCompleted {x : Stepping} {r : Report} {entry : Run} (h : Stays id x) :
    Stays id (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ms_step

theorem Stays.endOverRuns {x : Stepping} {starting : Option StartPlace} (h : Stays id x) :
    Stays id (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' ms_step

/-! ## The functions that write a task -/

theorem Stays.joinCarried {x : Stepping} (h : Stays id x) : Stays id (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' ms_step

theorem Stays.waitAttestation {x : Stepping} {ti : Nat} (h : Stays id x) : Stays id (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' ms_step

/-- A rejoin is a return out of wherever the task stood: it clears the reruns (LEGION 2026-12-18 16:54Z). -/
theorem Stays.rejoinAttester {x : Stepping} {ti : Nat} (h : Stays id x) : Stays id (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' ms_step

theorem Stays.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Stays id x)
    (ht : HoldsOf id t) : Stays id (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ms_step
  all_goals first
    | exact HoldsOf.live ht rfl rfl rfl rfl (by dsimp only; decide)
    | (split <;> exact HoldsOf.live ht rfl rfl rfl rfl (by dsimp only; decide))

theorem Stays.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : Stays id x) (ht : HoldsOf id t) : Stays id (awaitChildren x ti t mb c reason n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ms_step
  all_goals exact HoldsOf.live ht rfl rfl rfl rfl (by dsimp only; decide)

theorem Stays.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Stays id x) (ht : HoldsOf id t) : StaysP id (holdsStart x t mb c reason n) := by
  show StaysP id _
  ok_unfold [Workflow.holdsStart]
  repeat' ms_step
  all_goals first
    | exact ht
    | exact HoldsOf.fields ht rfl rfl rfl rfl rfl

/-- The take of a merge already made, by a task that owes no rerun. -/
theorem Stays.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : Stays id x)
    (hr : t.reruns = []) : Stays id (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ms_step
  all_goals exact HoldsOf.free hr

theorem Stays.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Stays id x) (ht : HoldsOf id t) : Stays id (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' ms_step

/-- LEGION 2026-12-18 16:27Z: an entry takes a merge already made only owing no rerun (`takesMergeNow`); owing one, it
writes no task (`MergeKept.enterReady_tasks_rerun`). -/
theorem Stays.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Stays id x) :
    Stays id (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  cases hr : t.reruns.isEmpty
  · exact Stays.tasks h
      (MergeKept.enterReady_tasks_rerun x t step claim movedBack carried reason ended fromAgent failed hr)
  · have ht : t.reruns = [] := List.isEmpty_iff.mp hr
    ok_unfold [Workflow.enterReady]
    dsimp only
    repeat' ms_step
    all_goals first
      | exact ht
      | exact HoldsOf.free ht

/-- S3 (points 1-3): the start of the first stale step keeps every task as it stood. -/
theorem Stays.oweRerun {x : Stepping} {ti : Nat} {why : String} (h : Stays id x) : Stays id (oweRerun x ti why) := by
  unfold Workflow.oweRerun
  dsimp only
  split
  · exact h
  · split
    · exact Stays.tasks h rfl
    · exact h

theorem Stays.afterEntry {x : Stepping} {t : Task} {step : LineStep} (h : Stays id x)
    (hNP : ∀ T ∈ x.s.tasks, T.id = id → merges T = true → T.state ≠ TaskPassed) :
    Stays id (afterEntry x t step) := by
  unfold Workflow.afterEntry
  split
  · exact h
  · split
    · exact Stays.tellMerger (Stays.oweRerun h) (by rwa [Rows.oweRerun_tasks])
    · have hc := stays_checkMergerApproval (ti := (taskIndex x.s.tasks t.id).1) h hNP
      generalize checkMergerApproval x (taskIndex x.s.tasks t.id).1 = result at hc ⊢
      rcases result with ⟨changed, y⟩
      try dsimp only
      split
      · exact Stays.tasks hc (Rows.tellMergerApproval_tasks _ _)
      · exact hc

theorem Stays.clearReruns {x : Stepping} {ti : Nat} (h : Stays id x) : Stays id (clearReruns x ti) :=
  Stays.put (i := ti) h rfl (HoldsOf.free rfl)

/-- The task a return out of the merge reads owes no rerun (`clearReruns`). -/
theorem free_clear (x : Stepping) (ti : Nat) : MergeKept.FreeOf id ((clearReruns x ti).s.tasks.getD ti default) := by
  intro _
  rw [C5Reach.clearReruns_tasks, putTask]
  rcases Nat.lt_or_ge ti x.s.tasks.length with hi | hi
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
  · rw [List.set_eq_of_length_le hi, List.getD_eq_getElem?_getD, List.getElem?_eq_none hi, Option.getD_none]
    rfl

/-- `free_clear` where the index the move reads is written apart from the cleared one. -/
theorem free_clear' (x : Stepping) (ti j : Nat) (hj : j = ti) :
    MergeKept.FreeOf id ((clearReruns x ti).s.tasks.getD j default) := by
  subst hj
  exact free_clear x j

theorem HoldsOf.drop {t : Task} (h : HoldsOf id t) : HoldsOf id { t with reruns := t.reruns.drop 1 } := fun hu => by
  rcases h hu with hm | hr
  · exact Or.inl (hm.congr rfl rfl rfl)
  · right
    show t.reruns.drop 1 = []
    rw [hr]
    rfl

/-- S3 (point 2): a stale step's pass keeps the task's place and drops its own place from the reruns; where it passes
the last rerun of a task whose own pull request merged to main it takes that merge, the task owing no rerun
(CoreDeletions-2's bc1627a4). -/
theorem Stays.rerunPassed {x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : Stays id x) :
    Stays id (rerunPassed x ti place w) := by
  rcases Rows.rerunPassed_tasks x ti place w with e | e | ⟨ht, -, e⟩ | ⟨hfirst, e⟩
  · exact Stays.tasks h e
  · exact Stays.ofList (StaysIn.set h (HoldsOf.drop (h.getD ti))) e
  · have h1 : StaysIn id (putTask x.s.tasks ti (Rows.passedRerun x ti)) := StaysIn.set h (HoldsOf.drop (h.getD ti))
    show StaysIn id _
    rw [e]
    exact StaysIn.set h1 (HoldsOf.free (Rows.rerunTakes_reruns ht))
  · refine stays_putReruns h (fun _ hid => ?_) e
    rcases h.getD ti hid with hm | hr
    · exact hm
    · simp [hr] at hfirst

/-- The loader's `notPassed` clause, restricted to the task id the walk tracks. -/
private def LoadedMerge (id : String) (tasks : List Task) : Prop :=
  ∀ T ∈ tasks, T.id = id → merges T = true → T.state ≠ TaskPassed

private theorem loadedMerge_put {tasks : List Task} {ti : Nat} {T : Task} (h : LoadedMerge id tasks)
    (hT : T.id = id → merges T = true → T.state ≠ TaskPassed) :
    LoadedMerge id (putTask tasks ti T) := by
  intro U hu hid hm
  rcases List.mem_or_eq_of_mem_set hu with hu | rfl
  · exact h U hu hid hm
  · exact hT hid hm

private theorem loadedMerge_getD {tasks : List Task} (h : LoadedMerge id tasks) (ti : Nat) :
    let T := tasks.getD ti default
    T.id = id → merges T = true → T.state ≠ TaskPassed := by
  intro T hid hm
  by_cases hi : ti < tasks.length
  · exact h T (Rows.getD_mem hi) hid hm
  · have e : T = default := by
      show tasks.getD ti default = default
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    exact absurd (e ▸ hm) (by decide : merges (default : Task) ≠ true)

private theorem loadedMerge_unheld {x : Stepping} {T : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : LoadedMerge id x.s.tasks) (hT : T.id = id → merges T = true → T.state ≠ TaskPassed) :
    (holdsStart x T mb c reason n).1 = false →
    LoadedMerge id (holdsStart x T mb c reason n).2.s.tasks := by
  unfold holdsStart
  dsimp only [Id.run, pure, bind]
  split
  · intro e
    cases e
  · split
    · intro e
      cases e
    · split
      · intro _
        exact loadedMerge_put h hT
      · intro _
        exact h

private theorem loadedMerge_enterReady {x : Stepping} {T : Task} {step : LineStep} {claim reason : String}
    {mb fromAgent : Bool} {c : Handoff} {n : Notice} {failed : FailedInput} (h : LoadedMerge id x.s.tasks) :
    LoadedMerge id (enterReady x T step claim mb c reason n fromAgent failed).s.tasks := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, Rows.ite_s_tasks, Rows.ite_id_s_tasks, ite_self,
    Rows.emit_tasks, Rows.tellEnded_tasks, Rows.owe_tasks, Rows.rememberRunningAgent_tasks, Rows.mootOwed_tasks,
    Rows.mootAgentTask_tasks, Rows.takeMerge_tasks]
  repeat' (first | exact h | (apply loadedMerge_put h; intro _ _; decide) | split)

set_option maxHeartbeats 2000000 in
/-- The entry preserves `Stays` once the loader's no-passed-merges fact has been transferred to its input. -/
private theorem stays_enter_loaded {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : Stays id x) (ht : HoldsOf id t) (hNP : LoadedMerge id x.s.tasks)
    (htNP : t.id = id → merges t = true → t.state ≠ TaskPassed) :
    Stays id (enter x t movedBack carried reason ended) := by
  have hx := Stays.forgetRunningAgent (task := t.id) h
  have hxNP : LoadedMerge id (forgetRunningAgent x t.id).s.tasks := by rwa [Rows.forgetRunningAgent_tasks]
  have hp := Stays.holdsStart (mb := movedBack) (c := carried) (reason := reason) (n := ended) hx ht
  have hpNP := loadedMerge_unheld (mb := movedBack) (c := carried) (reason := reason) (n := ended) hxNP htNP
  unfold enter
  dsimp only [Id.run, pure, bind]
  generalize holdsStart (forgetRunningAgent x t.id) t movedBack carried reason ended = result at hp hpNP ⊢
  rcases result with ⟨holds, y⟩
  change Stays id y at hp
  cases holds
  · have hyNP := hpNP rfl
    simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · exact Stays.tellEnded (Stays.mk hp rfl)
    · split
      · repeat' ms_step
      · exact Stays.afterEntry (Stays.enterReady hp) (loadedMerge_enterReady hyNP)
  · exact Stays.rememberHeldRetroAgent hp

set_option maxHeartbeats 2000000 in
theorem Stays.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : Stays id x) (ht : HoldsOf id t) : Stays id (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' ms_step

theorem Stays.finishAttested {x : Stepping} (h : Stays id x) : Stays id (finishAttested x) :=
  Stays.whole h (SettleFrame.whole_finishAttested x)

theorem Stays.mergeAttested {x : Stepping} {ti : Nat} (h : Stays id x) : StaysP id (mergeAttested x ti) :=
  Stays.whole h (SettleFrame.whole_mergeAttested x ti)

theorem passRecorded_reruns (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.reruns = (st.s.tasks.getD ti default).reruns := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem holdsOf_passRecorded {x : Stepping} {ti : Nat} (h : Stays id x) :
    HoldsOf id (SettleFrame.passRecorded x ti).1 :=
  HoldsOf.fields (h.getD ti) (SettleFrame.passRecorded_id x ti) (C5Reach.passRecorded_at x ti)
    (SettleAttest.passRecorded_line x ti) (SettleFrame.passRecorded_state x ti) (passRecorded_reruns x ti)

theorem Stays.passGate {x : Stepping} {j : Nat} {ls : Bool} {t : Task} {ch : Bool} (h : Stays id x)
    (ht : HoldsOf id t) : Stays id (SettleFrame.passGate x j ls t ch).2 := by
  have hP : Stays id { x with s.tasks := putTask x.s.tasks j t } := Stays.put h rfl ht
  have hM : Stays id (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j).2 := Stays.mergeAttested hP
  rw [SettleFrame.passGate_eq]
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks j t } j = R at hM ⊢
  split
  · split
    · exact Stays.waitAttestation hM
    · split
      · exact Stays.put hM rfl (HoldsOf.fields (hM.getD j) rfl rfl rfl rfl rfl)
      · exact hM
  · split
    · exact Stays.put h rfl (HoldsOf.fields ht rfl rfl rfl rfl rfl)
    · exact h

theorem Stays.passAttested {x : Stepping} {ti : Nat} (h : Stays id x) : StaysP id (passAttested x ti) := by
  show Stays id (Workflow.passAttested x ti).2
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact Stays.passGate h (holdsOf_passRecorded h)

/-- `passAttested` keeps the id and the reruns of the task it passes. -/
theorem passAttested_free {x : Stepping} {ti : Nat} (hf : MergeKept.FreeOf id (x.s.tasks.getD ti default)) :
    MergeKept.FreeOf id ((Workflow.passAttested x ti).2.s.tasks.getD ti default) := by
  rcases Nat.lt_or_ge ti x.s.tasks.length with hj | hj
  · have hr : MergeKept.FreeOf id (SettleFrame.passRecorded x ti).1 :=
      MergeKept.FreeOf.fields hf (SettleFrame.passRecorded_id x ti) (passRecorded_reruns x ti)
    rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
    generalize SettleFrame.passRecorded x ti = p at hr ⊢
    obtain ⟨t, ch⟩ := p
    dsimp only at hr ⊢
    rw [SettleFrame.passGate_eq]
    have hA : ({ x with s.tasks := putTask x.s.tasks ti t } : Stepping).s.tasks.getD ti default = t :=
      SettleFrame.getD_set_self hj
    have hW := SettleFrame.whole_mergeAttested { x with s.tasks := putTask x.s.tasks ti t } ti
    have hl : ti < (mergeAttested { x with s.tasks := putTask x.s.tasks ti t } ti).2.s.tasks.length := by
      rw [hW.1.length]; simpa [putTask] using hj
    generalize (mergeAttested { x with s.tasks := putTask x.s.tasks ti t } ti) = M at hW hl ⊢
    have hMj : SettleFrame.DoneOrSame t (M.2.s.tasks.getD ti default) := by rw [← hA]; exact hW.2 ti
    have hMf : MergeKept.FreeOf id (M.2.s.tasks.getD ti default) := by
      rcases hMj with e | ⟨_, e⟩ <;> rw [e] <;> exact MergeKept.FreeOf.fields hr rfl rfl
    split
    · split
      · unfold waitAttestation
        dsimp only
        split
        · simp only [putTask, (SettleFrame.same_forgetRunningAgent _ _).1, SettleFrame.mootOwed_tasks,
            SettleFrame.getD_set_self hl]
          exact MergeKept.FreeOf.fields hMf rfl rfl
        · exact hMf
      · split
        · simp only [putTask, SettleFrame.getD_set_self hl]
          exact MergeKept.FreeOf.fields hMf rfl rfl
        · exact hMf
    · split
      · simp only [putTask, SettleFrame.getD_set_self hj]
        exact MergeKept.FreeOf.fields hr rfl rfl
      · exact hf
  · have hlen : (Workflow.passAttested x ti).2.s.tasks.length = x.s.tasks.length :=
      (SettleFrame.passAttested_frame x ti).1.1.length
    intro _
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
    rfl

private theorem loadedMerge_whole {x y : Stepping} (h : LoadedMerge id x.s.tasks) (hf : SettleFrame.Whole x y) :
    LoadedMerge id y.s.tasks := by
  intro T hT hid hm
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
  have hg : y.s.tasks.getD i default = y.s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  rw [← hg] at hid hm ⊢
  rcases hf.2 i with e | ⟨_, e⟩
  · rw [e] at hid hm ⊢
    exact loadedMerge_getD h i hid hm
  · rw [e]
    decide

private theorem loadedMerge_passAttested {x : Stepping} {ti : Nat} (h : LoadedMerge id x.s.tasks) :
    LoadedMerge id (passAttested x ti).2.s.tasks := by
  have hp : (SettleFrame.passRecorded x ti).1.id = id → merges (SettleFrame.passRecorded x ti).1 = true →
      (SettleFrame.passRecorded x ti).1.state ≠ TaskPassed := by
    unfold merges
    rw [SettleFrame.passRecorded_id, SettleAttest.passRecorded_line, SettleFrame.passRecorded_state]
    exact loadedMerge_getD h ti
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  split
  · have hP : LoadedMerge id
        ({ x with s.tasks := putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1 } : Stepping).s.tasks :=
      loadedMerge_put h hp
    have hM := loadedMerge_whole hP (SettleFrame.whole_mergeAttested _ ti)
    split
    · unfold Workflow.waitAttestation
      dsimp only
      split
      · simp only [SettleFrame.forgetRunningAgent_tasks, SettleFrame.mootOwed_tasks]
        exact loadedMerge_put hM (loadedMerge_getD hM ti)
      · exact hM
    · split
      · exact loadedMerge_put hM (loadedMerge_getD hM ti)
      · exact hM
  · split
    · exact loadedMerge_put h hp
    · exact h

private theorem stays_moveOn_loaded {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : Stays id x) (hf : MergeKept.FreeOf id (x.s.tasks.getD ti default)) (hNP : LoadedMerge id x.s.tasks) :
    Stays id (moveOn x ti c n w) := by
  have hp := Stays.passAttested (ti := ti) h
  have hPNP := loadedMerge_passAttested (ti := ti) hNP
  have hq := passAttested_free (ti := ti) hf
  unfold Workflow.moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested x ti = result at hp hPNP hq ⊢
  rcases result with ⟨held, y⟩
  change Stays id y at hp
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · repeat' ms_step
      all_goals exact HoldsOf.ofFree hq rfl rfl
    · have hTNP := loadedMerge_getD hPNP ti
      apply Stays.emit
      refine stays_enter_loaded (Stays.put (Stays.mootOwed hp) rfl (HoldsOf.ofFree hq rfl rfl))
        (HoldsOf.ofFree hq rfl rfl) ?_ hTNP
      apply loadedMerge_put _ hTNP
      rwa [Rows.mootOwed_tasks]
  · simp only [↓reduceIte]
    split
    · exact Stays.emit hp
    · exact hp

/-- A move of the task at `ti`, which owes no rerun where it has the tracked id. -/
theorem Stays.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Stays id x)
    (hf : MergeKept.FreeOf id (x.s.tasks.getD ti default)) : Stays id (moveOn x ti c n w) := by
  have hq := passAttested_free (ti := ti) hf
  ok_unfold [Workflow.moveOn]
  repeat' ms_step
  all_goals exact HoldsOf.ofFree hq rfl rfl

theorem Stays.returnInputStep {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id' : String}
    (h : Stays id p) : Stays id (returnInputStep p t row carried id') := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · have hw : HoldsOf id (returnedInput p.s id') := HoldsOf.free rfl
    have hL : Stays id (Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id').1 default)
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id').1 default))) := Stays.leftFrom h
    generalize Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id').1 default)
        (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id').1 default)) = q at hL ⊢
    exact Stays.markAgentWait (Stays.mk (Stays.enter (Stays.put hL rfl hw) hw) rfl)

theorem Stays.returnMoved {p : Stepping} {id' : String} {why : FailedInput} (h : Stays id p) :
    Stays id (returnMoved p id' why) := by
  unfold Workflow.returnMoved
  dsimp only
  have hw : HoldsOf id (returnedInput p.s id') := HoldsOf.free rfl
  have hL : Stays id (Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id').1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id').1 default))) := Stays.leftFrom h
  generalize Workflow.leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id').1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id').1 default)) = q at hL ⊢
  exact Stays.markAgentWait (Stays.mk (Stays.enter (Stays.put hL rfl hw) hw) rfl)

/-- The settle's last pass returns or rejoins tasks: each return out of the merge clears the reruns. -/
theorem Stays.returnLacking {x : Stepping} (h : Stays id x) : Stays id (returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact ms_forIn h fun t _ p hp => by
      show Stays id (lackingStep x.s t p)
      unfold lackingStep
      split
      · exact Stays.returnMoved hp
      · split
        · exact Stays.rejoinAttester hp
        · exact hp

theorem Stays.returnAttested {x : Stepping} {ti : Nat} {c : Handoff} (h : Stays id x) :
    StaysP id (returnAttested x ti c) := by
  show Stays id (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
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
  refine forIn_inv (Stays id) ?_ fun _ _ p hp => Stays.returnInputStep hp
  unfold failedTells
  exact forIn_inv (Stays id) (Stays.waitAttestation h) fun _ _ p hp => Stays.tellInputHead hp

set_option backward.split false in
/-- A return of the task at `ti`, which owes no rerun where it has the tracked id: the return of its attested inputs
clears theirs (`returnInput`), and a return to `returnPlace` writes the task with its reruns. -/
theorem Stays.returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : Stays id x) (hf : MergeKept.FreeOf id (x.s.tasks.getD ti default)) :
    Stays id (returnWork x ti rt c reason n w) := by
  have hr : Stays id (Workflow.returnAttested x ti c).2 := Stays.returnAttested h
  unfold Workflow.returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : Workflow.returnAttested x ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = x := by
      have := returnAttested_false (c := c) (st := x) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals first
      | exact h
      | exact Stays.emit (Stays.enter (Stays.put h rfl (HoldsOf.ofFree hf rfl rfl)) (HoldsOf.ofFree hf rfl rfl))
      | exact Stays.emit (Stays.enter (Stays.put (Stays.leftFrom h) rfl (HoldsOf.ofFree hf rfl rfl))
          (HoldsOf.ofFree hf rfl rfl))
  · simp only [↓reduceIte]
    split
    · exact Stays.emit hr
    · exact hr

/-- The end of a hold as a refusal (`endHold`): the task, its wait cleared and its pass count raised, at its place, in
its state and with its reruns, entered again there. -/
theorem Stays.endHold {x : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Stays id x)
    (hNP : LoadedMerge id x.s.tasks) : Stays id (endHold x ti reason w) := by
  have hT : HoldsOf id
      { x.s.tasks.getD ti default with wait := "", pass := (x.s.tasks.getD ti default).pass + 1 } :=
    HoldsOf.fields (h.getD ti) rfl rfl rfl rfl rfl
  have htNP := loadedMerge_getD hNP ti
  unfold Workflow.endHold
  exact Stays.emit (stays_enter_loaded (Stays.put h rfl hT) hT (loadedMerge_put hNP htNP) htNP)

/-- The end of a hold as work on main (`applyOnMain`): a move on of the task at `ti`, which owes no rerun where it has
the tracked id (`Stays.moveOn`), then its passed head written, its place, state and reruns kept. -/
theorem Stays.applyOnMain {x : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Stays id x) (hf : MergeKept.FreeOf id (x.s.tasks.getD ti default))
    (hNP : LoadedMerge id x.s.tasks) : Stays id (applyOnMain x at' ti c n w head) := by
  have hm : Stays id (Workflow.moveOn { x with s.movedAt := at' } ti c n w) :=
    stays_moveOn_loaded (Stays.mk h rfl) hf hNP
  unfold Workflow.applyOnMain
  exact Stays.put hm rfl (HoldsOf.fields (hm.getD ti) rfl rfl rfl rfl rfl)

theorem Stays.releaseHeldRetro {x : Stepping} (h : Stays id x) : Stays id (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' ms_step

theorem joinedOf_fix (u : Task) (r : Report) : (joinedOf u r).id = u.id ∧ (joinedOf u r).«at» = u.«at» ∧
    (joinedOf u r).line = u.line ∧ (joinedOf u r).state = u.state ∧ (joinedOf u r).reruns = u.reruns := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => t.id = u.id ∧ t.«at» = u.«at» ∧ t.line = u.line ∧ t.state = u.state ∧
    t.reruns = u.reruns) ⟨rfl, rfl, rfl, rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem Stays.keepAttestations {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Stays id x) :
    Stays id (keepAttestations x ti r kept) := by
  have hE : Stays id (keepEvidence x kept) := Stays.tasks h (keepEvidence_only x kept).1
  rw [keepAttestations_eq]
  split
  · exact hE
  · obtain ⟨h1, h2, h3, h4, h5⟩ := joinedOf_fix ((keepEvidence x kept).s.tasks.getD ti default) r
    exact Stays.put hE rfl (HoldsOf.fields (hE.getD ti) h1 h2 h3 h4 h5)

/-! ## The settle of the attestations -/

theorem forIn_yield_foldl {α : Type} {l : List α} {init : Stepping} {f : α → Stepping → Id (ForInStep Stepping)}
    {g : α → Stepping → Stepping} (hf : ∀ a b, f a b = ForInStep.yield (g a b)) :
    Id.run (forIn l init f) = l.foldl (fun b a => g a b) init := by
  induction l generalizing init with
  | nil => rfl
  | cons a l ih =>
    rw [List.forIn_cons, hf a init]
    exact ih

/-- The settle's loop after `j` tasks of `L`, the list `finishAttested` left: the walk holds, the ids are `L`'s, and
each task of the tracked id still to come is `L`'s, or made done from passed. -/
def LoopInv (id : String) (L : List Task) (j : Nat) (y : Stepping) : Prop :=
  Stays id y ∧ y.s.tasks.map (·.id) = L.map (·.id) ∧
    ∀ k, j ≤ k → (L.getD k default).id = id →
      SettleFrame.DoneOrSame (L.getD k default) (y.s.tasks.getD k default)

/-- A rejoin writes the task at `j` alone, with its id (since INFRA-6532 spec R7 revised 2026-12-19 it first moots the
task's open round, an effect). -/
theorem rejoin_frame (y : Stepping) (j : Nat) :
    (rejoinAttester y j).s.tasks.map (·.id) = y.s.tasks.map (·.id) ∧
      ∀ k, k ≠ j → (rejoinAttester y j).s.tasks.getD k default = y.s.tasks.getD k default := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨rfl, fun _ _ => rfl⟩
  · split <;> simp only [C5Reach.emit_tasks, clearRejoinedRound_eq, C5Reach.mootOwed_tasks, putTask] <;>
      exact ⟨SettleFrame.map_id_set rfl, fun k hk => SettleFrame.getD_set_ne hk⟩

theorem loop_same {L : List Task} {j : Nat} {y : Stepping} (h : LoopInv id L j y) : LoopInv id L (j + 1) y :=
  ⟨h.1, h.2.1, fun k hk => h.2.2 k (by omega)⟩

theorem loop_rejoin {L : List Task} {j : Nat} {y : Stepping} (h : LoopInv id L j y) :
    LoopInv id L (j + 1) (rejoinAttester y j) := by
  obtain ⟨hS, hI, hD⟩ := h
  obtain ⟨hi, ho⟩ := rejoin_frame y j
  refine ⟨Stays.rejoinAttester hS, hi.trans hI, fun k hk hk' => ?_⟩
  rw [ho k (by omega)]
  exact hD k (by omega) hk'

/-- The move in the settle's loop of the task at `j`: the guard read the task as `L` holds it, running and not at its
merge owing a rerun (Step.lean's skip, LEGION's 16:27Z rule), so where it has the tracked id it owes no rerun. -/
theorem loop_move {L : List Task} {j : Nat} {y : Stepping} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : LoopInv id L j y) (hyl : j < y.s.tasks.length) (hNy : (y.s.tasks.map (·.id)).Nodup)
    (hid : (y.s.tasks.getD j default).id = (L.getD j default).id)
    (hrun : (L.getD j default).state = TaskRunning)
    (hg : ¬ ((stepAt (L.getD j default) (L.getD j default).«at»).1.phase = Merging ∧
      (L.getD j default).reruns ≠ [])) :
    LoopInv id L (j + 1) (moveOn y j c n w) := by
  obtain ⟨hS, hI, hD⟩ := h
  have hF := (SettleFrame.moveOn_frame y j c n w hyl hNy).1
  refine ⟨Stays.moveOn hS ?_, ?_, fun k hk hk' => ?_⟩
  · intro hyid
    have ht : (L.getD j default).id = id := hid ▸ hyid
    have he : y.s.tasks.getD j default = L.getD j default :=
      (hD j (Nat.le_refl j) ht).of_ne (by rw [hrun]; decide)
    rcases hS.getD j hyid with hm | hr
    · rw [he] at hm
      by_cases hne : (y.s.tasks.getD j default).reruns = []
      · exact hne
      · exact absurd ⟨hm.1, fun e => hne (by rw [he]; exact e)⟩ hg
    · exact hr
  · rw [hF.1.2.2.1]; exact hI
  · exact (hD k (by omega) hk').trans (hF.2 k (by omega))

set_option maxHeartbeats 1000000 in
theorem loop_step {x : Stepping} {L : List Task} (hL : L = (finishAttested x).s.tasks)
    (hNL : (L.map (·.id)).Nodup) {j : Nat} (hj : j < L.length) {y : Stepping} (h : LoopInv id L j y) :
    LoopInv id L (j + 1) (SettleAttest.settleStep (finishAttested x).s (L.getD j default) y) := by
  have hyl : j < y.s.tasks.length := by
    have := congrArg List.length h.2.1
    simp only [List.length_map] at this
    omega
  have hNy : (y.s.tasks.map (·.id)).Nodup := by rw [h.2.1]; exact hNL
  have hid : (y.s.tasks.getD j default).id = (L.getD j default).id := by
    have := congrArg (fun l => l.getD j "") h.2.1
    simpa only [List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hyl,
      List.getElem?_eq_getElem hj, Option.map_some, Option.getD_some] using this
  have hti : (taskIndex y.s.tasks (L.getD j default).id).1 = j := by
    rw [SettleAttest.taskIndex_ids h.2.1, SettleFrame.taskIndex_nodup hNL hj]
  subst hL
  have hy := SettleAttest.settleBody_yield (finishAttested x).s ((finishAttested x).s.tasks.getD j default) y
  generalize SettleAttest.settleStep (finishAttested x).s ((finishAttested x).s.tasks.getD j default) y = y' at hy ⊢
  unfold SettleAttest.settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  try rw [hti] at hy
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | with_reducible exact loop_same h
    | with_reducible exact loop_rejoin h
    | (refine loop_move h hyl hNy hid ?_ ?_ <;> simp_all)

/-- One pass of the attestations' settle keeps the walk: its loop moves a task only where the task does not stand at
its merge owing a rerun (Step.lean's skip, LEGION's 16:27Z rule). The task ids are distinct. -/
theorem Stays.settlePass {x : Stepping} (h : Stays id x) (hN : (x.s.tasks.map (·.id)).Nodup) :
    Stays id (settlePass x) := by
  rw [SettleAttest.settlePass_eq]
  split
  · exact h
  · have hW := SettleFrame.whole_finishAttested x
    have hNL : ((Workflow.finishAttested x).s.tasks.map (·.id)).Nodup := by rw [hW.1.2.2.1]; exact hN
    rw [forIn_yield_foldl (fun a b => SettleAttest.settleBody_yield _ a b)]
    have key : ∀ j, j ≤ (Workflow.finishAttested x).s.tasks.length →
        LoopInv id (Workflow.finishAttested x).s.tasks j (SettleAttest.settleAt x j) := by
      intro j
      induction j with
      | zero => intro _; exact ⟨Stays.finishAttested h, rfl, fun k _ _ => SettleFrame.DoneOrSame.refl _⟩
      | succ j ih =>
        intro hj
        rw [SettleAttest.settleAt_succ x (by omega)]
        exact loop_step rfl hNL (by omega) (ih (by omega))
    have := (key _ (Nat.le_refl _)).1
    unfold SettleAttest.settleAt at this
    rwa [List.take_length] at this

/-- The attestations' settle keeps the walk: its pass, again until a pass is quiet. Each pass keeps the task ids
(`SettleFrame.settled_pass`), so they stay distinct for the next. -/
theorem Stays.settleAttestations {x : Stepping} (h : Stays id x) (hN : (x.s.tasks.map (·.id)).Nodup) :
    Stays id (settleAttestations x) :=
  (SettleRepeat.settle_inv (fun y => Stays id y ∧ (y.s.tasks.map (·.id)).Nodup)
    (fun y hy => ⟨Stays.settlePass hy.1 hy.2, by rw [(SettleFrame.settled_pass y hy.2).2.2.1]; exact hy.2⟩)
    x ⟨h, hN⟩).1

/-! ## The settled round -/

theorem AtMerge.standing {T : Task} (h : AtMerge T) :
    standing T = Merging ∨ standing T = Admitted ∨ standing T = Held ∨ standing T = AwaitingChildren ∨
      standing T = Done := by
  obtain ⟨hp, -, -, hv⟩ := h
  unfold Workflow.standing
  by_cases h1 : (T.state == TaskRunning || T.state == TaskPassed) = true
  · rw [ite_eq_left h1]
    rcases hs : stepAt T T.«at» with ⟨step, ok⟩
    rw [hs] at hp
    simp only [] at hp ⊢
    cases ok
    · exact Or.inr (Or.inl rfl)
    · exact Or.inl hp
  · rw [ite_eq_right h1]
    by_cases h2 : (T.state == TaskHeldForChildren || T.state == TaskHeld) = true
    · rw [ite_eq_left h2]; exact Or.inr (Or.inr (Or.inl rfl))
    · rw [ite_eq_right h2]
      by_cases h3 : (T.state == TaskAwaitingChildren) = true
      · rw [ite_eq_left h3]; exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
      · rw [ite_eq_right h3]
        have h4 : ¬ (T.state == TaskVerifying) = true := by simpa using hv
        rw [ite_eq_right h4]
        exact Or.inr (Or.inr (Or.inr (Or.inr rfl)))

theorem AtMerge.not_reviewing {T : Task} (h : AtMerge T) : Workflow.standing T ≠ Reviewing := by
  rcases h.standing with e | e | e | e | e <;> rw [e] <;> decide

theorem reviewRound_default {s : State} {t : Task} {row : Row} {at' : Core.Time} (h : roundStands t = false) :
    reviewRound s t row at' = default := by
  unfold reviewRound
  simp [h]

/-- A round that settles to an answer stands (`roundStands`): where its task stands at its merge owing a rerun, the
round is that of its review step's rerun (`reviewRerun`), so a round that is no rerun's moves only a task free of
reruns. -/
theorem free_round {x : Stepping} {ti : Nat} {row : Row} {at' : Core.Time} (h : Stays id x)
    (hnr : ¬ reviewRerun (x.s.tasks.getD ti default) = true)
    (ho : reviewRound x.s (x.s.tasks.getD ti default) row at' ≠ default) :
    MergeKept.FreeOf id (x.s.tasks.getD ti default) := by
  intro hid
  rcases h.getD ti hid with hA | hr
  · exfalso
    apply ho
    apply reviewRound_default
    unfold roundStands
    simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne]
    exact ⟨hA.not_reviewing, Bool.eq_false_iff.mpr hnr⟩
  · exact hr

theorem free_rejected {x : Stepping} {ti : Nat} {row : Row} {at' : Core.Time} (h : Stays id x)
    (hnr : ¬ reviewRerun (x.s.tasks.getD ti default) = true)
    (ho : ((reviewRound x.s (x.s.tasks.getD ti default) row at').outcome == .roundRejected) = true) :
    MergeKept.FreeOf id (x.s.tasks.getD ti default) :=
  free_round h hnr fun e => by rw [e] at ho; exact absurd ho (by decide)

theorem free_approved {x : Stepping} {ti : Nat} {row : Row} {at' : Core.Time} (h : Stays id x)
    (hnr : ¬ reviewRerun (x.s.tasks.getD ti default) = true)
    (ho : ((reviewRound x.s (x.s.tasks.getD ti default) row at').outcome == .roundApproved) = true) :
    MergeKept.FreeOf id (x.s.tasks.getD ti default) :=
  free_round h hnr fun e => by rw [e] at ho; exact absurd ho (by decide)

set_option maxHeartbeats 4000000 in
set_option backward.split false in
/-- The settled round keeps the walk: at its review step's rerun it passes the run (`rerunPassed`) or returns the task
owing no rerun (`clearReruns`); a move or a return of a task that is no rerun's reads a task free of reruns
(`free_rejected`, `free_approved`). -/
theorem Stays.settleRound {x : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Stays id x) : Stays id (settleRound x ti row by_ at' c n w) := by
  have hrej := (rejectedAttestation_shape x (x.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape x (x.s.tasks.getD ti default) row).1
  have hrt : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [hrej.2]
  have hat : (approveAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [happ.2]
  have hR : Stays id (rejectedAttestation x (x.s.tasks.getD ti default) row).2 := Stays.tasks h hrt
  have hA : Stays id (approveAttestation x (x.s.tasks.getD ti default) row).2 := Stays.tasks h hat
  have fR : ∀ y : Stepping, y.s.tasks = x.s.tasks → MergeKept.FreeOf id (x.s.tasks.getD ti default) →
      MergeKept.FreeOf id (y.s.tasks.getD ti default) := fun y e hf => by rw [e]; exact hf
  have mT : ∀ (o : Nat) (c' : Handoff) (n' : Notice) (w' : StepRecord),
      ¬ reviewRerun (x.s.tasks.getD ti default) = true →
      ((reviewRound x.s (x.s.tasks.getD ti default) row at').outcome == .roundRejected) = true →
      Stays id (Workflow.moveOn (Workflow.tellRejection x (x.s.tasks.getD ti default) row o by_) ti c' n' w') :=
    fun o c' n' w' h1 h2 =>
      Stays.moveOn (Stays.tellRejection h) (fR _ (tellRejection_tasks _ _ _ _ _) (free_rejected h h1 h2))
  have rR : ∀ (rt : Int64) (c' : Handoff) (reason : String) (n' : Notice) (w' : StepRecord),
      ¬ reviewRerun (x.s.tasks.getD ti default) = true →
      ((reviewRound x.s (x.s.tasks.getD ti default) row at').outcome == .roundRejected) = true →
      Stays id (Workflow.returnWork (rejectedAttestation x (x.s.tasks.getD ti default) row).2 ti rt c' reason n' w') :=
    fun rt c' reason n' w' h1 h2 => Stays.returnWork hR (fR _ hrt (free_rejected h h1 h2))
  have mA : ∀ (c' : Handoff) (n' : Notice) (w' : StepRecord),
      ¬ reviewRerun (x.s.tasks.getD ti default) = true →
      ((reviewRound x.s (x.s.tasks.getD ti default) row at').outcome == .roundApproved) = true →
      Stays id (Workflow.moveOn (approveAttestation x (x.s.tasks.getD ti default) row).2 ti c' n' w') :=
    fun c' n' w' h1 h2 => Stays.moveOn hA (fR _ hat (free_approved h h1 h2))
  unfold Workflow.settleRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | with_reducible exact Stays.tellRejection h
    | with_reducible exact Stays.rerunPassed (Stays.tellRejection h)
    | with_reducible exact Stays.rerunPassed h
    | (with_reducible refine mT _ _ _ _ ?_ ?_ <;> assumption)
    | with_reducible exact Stays.roundOpens (Stays.tellRejection hR)
    | with_reducible exact Stays.returnWork (Stays.clearReruns hR) (free_clear _ _)
    | (with_reducible refine rR _ _ _ _ _ ?_ ?_ <;> assumption)
    | with_reducible exact Stays.roundOpens hA
    | (with_reducible refine mA _ _ _ ?_ ?_ <;> assumption)
    | with_reducible exact Stays.roundOpens (Stays.tellStuckMergeState h)
    | with_reducible exact Stays.roundOpens (Stays.stuckRound h)
    | with_reducible exact Stays.roundOpens h

theorem Stays.roundAfter {y : Stepping} {ti : Nat} {by_ : String} (h : Stays id y) :
    Stays id (roundAfter y ti by_) := by
  ok_unfold [Workflow.roundAfter]
  repeat' ms_step

/-! ## The approval's functions: a reset writes the reruns of the event's task, as the input stood it -/

private theorem allAt_putReruns {l : List Task} (hA : AllAt id l) (ti : Nat) (reruns : List Int64) :
    AllAt id (putTask l ti { l.getD ti default with reruns }) := by
  unfold putTask
  by_cases hi : ti < l.length
  · intro T hT hid
    rcases List.mem_or_eq_of_mem_set hT with hT | rfl
    · exact hA T hT hid
    · exact (AllAt.getD hA hi hid).congr rfl rfl rfl
  · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    exact hA

private theorem allAt_rerunAgain {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hA : AllAt id x.s.tasks) : AllAt id (rerunAgain x ti why stale newCommit).s.tasks := by
  unfold Workflow.rerunAgain
  obtain ⟨ow, last, waits, effects, -, hs⟩ := supersedeReruns_eq x (x.s.tasks.getD ti default)
  simp only [hs]
  split
  · rw [Rows.oweRerun_tasks]
    exact allAt_putReruns hA _ _
  · exact allAt_putReruns hA _ _

/-- A reset joins stale places to the reruns of the task at `ti`, without changing where any task stands. -/
theorem Stays.rerunAgain {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hA : AllAt id x.s.tasks) : Stays id (rerunAgain x ti why stale newCommit) :=
  (allAt_rerunAgain hA).stays

private theorem allAt_resetApproval {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hA : AllAt id x.s.tasks) : AllAt id (resetApproval x ti why stale newCommit).s.tasks := by
  unfold Workflow.resetApproval
  split
  · exact hA
  · dsimp only
    split
    · exact allAt_rerunAgain hA
    · exact hA

/-- Resetting the approval can join reruns at the merge without changing where any task stands. -/
theorem Stays.resetApproval {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (hA : AllAt id x.s.tasks) : Stays id (resetApproval x ti why stale newCommit) :=
  (allAt_resetApproval hA).stays

private theorem allAt_resetOn {x : Stepping} {ti : Nat} {o : OwnEvent} (hA : AllAt id x.s.tasks) :
    AllAt id (resetOn x ti o).s.tasks := by
  unfold Workflow.resetOn
  split
  · dsimp only
    split
    · exact allAt_resetApproval hA
    · split
      · exact allAt_rerunAgain hA
      · exact hA
  · exact hA

theorem Stays.resetOn {x : Stepping} {ti : Nat} {o : OwnEvent} (hA : AllAt id x.s.tasks) :
    Stays id (resetOn x ti o) :=
  (allAt_resetOn hA).stays

private theorem allAt_carryLegacyApproval {x : Stepping} {ti : Nat} {head : String} {discarded : Bool}
    (hA : AllAt id x.s.tasks) : AllAt id (carryLegacyApproval x ti head discarded).s.tasks := by
  unfold Workflow.carryLegacyApproval
  dsimp only [Id.run, pure, bind]
  split
  · exact hA
  split
  · exact hA
  split
  · exact hA
  split
  · exact allAt_rerunAgain hA
  · exact allAt_putReruns hA _ _

private theorem allAt_discardUnbackedApproval {x : Stepping} {t : Task} (hA : AllAt id x.s.tasks) :
    AllAt id (discardUnbackedApproval x t).2.s.tasks := by
  unfold Workflow.discardUnbackedApproval
  split <;> exact hA

private theorem stays_tellMergerApproval {x : Stepping} {ti : Nat} (h : Stays id x) :
    Stays id (tellMergerApproval x ti) := by
  ok_unfold [Workflow.tellMergerApproval]
  repeat' ms_step

/-- A snapshot can discard or reset approval, recover it, or add reruns. Neither it nor the final notification moves
the tracked task or finishes it. The linked snapshot branch writes no task. -/
theorem Stays.changeOn {x : Stepping} {ti : Nat} {p : PullRequestEvent} (hA : AllAt id x.s.tasks) :
    Stays id (changeOn x ti p) := by
  unfold Workflow.changeOn
  dsimp only [Id.run, pure, bind]
  split
  · have hd : AllAt id
        (if x.s.pullRequest.head != p.pullRequest.head || standing (x.s.tasks.getD ti default) == Merging then
          discardUnbackedApproval x (x.s.tasks.getD ti default) else (false, x)).2.s.tasks := by
      split
      · exact allAt_discardUnbackedApproval hA
      · exact hA
    generalize
      (if x.s.pullRequest.head != p.pullRequest.head || standing (x.s.tasks.getD ti default) == Merging then
        discardUnbackedApproval x (x.s.tasks.getD ti default) else (false, x)) = result at hd ⊢
    rcases result with ⟨unbacked, y⟩
    apply stays_tellMergerApproval
    apply AllAt.stays
    split
    · apply allAt_carryLegacyApproval
      split
      · exact allAt_resetOn hd
      · exact hd
    · split
      · exact allAt_resetOn hd
      · exact hd
  · have h := AllAt.stays hA
    repeat' ms_step

/-! ## A taken report: rule 17 moves only a task that does not stand at its merge -/

theorem Stays.takenSt {s : State} {t : Core.Time} {r : Report} (hS : StaysIn id s.tasks) :
    Stays id (takenSt s t r) := by
  ok_unfold [Workflow.takenSt]
  repeat' ms_step
  all_goals exact hS

theorem getD_put_fix {l : List Task} {j i : Nat} {u : Task} (h1 : u.id = (l.getD j default).id)
    (h2 : u.reruns = (l.getD j default).reruns) :
    ((putTask l j u).getD i default).id = (l.getD i default).id ∧
      ((putTask l j u).getD i default).reruns = (l.getD i default).reruns := by
  unfold putTask
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < l.length
    · rw [SettleFrame.getD_set_self hi]
      exact ⟨h1, h2⟩
    · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
      exact ⟨rfl, rfl⟩
  · rw [SettleFrame.getD_set_ne hij]
    exact ⟨rfl, rfl⟩

theorem keepAttestations_fix (x : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) (i : Nat) :
    ((keepAttestations x ti r kept).s.tasks.getD i default).id = (x.s.tasks.getD i default).id ∧
      ((keepAttestations x ti r kept).s.tasks.getD i default).reruns = (x.s.tasks.getD i default).reruns := by
  have hE := (keepEvidence_only x kept).1
  rw [keepAttestations_eq]
  split
  · rw [hE]
    exact ⟨rfl, rfl⟩
  · obtain ⟨h1, -, -, -, h5⟩ := joinedOf_fix ((keepEvidence x kept).s.tasks.getD ti default) r
    have := getD_put_fix (i := i) h1 h5
    exact ⟨this.1.trans (by rw [hE]), this.2.trans (by rw [hE])⟩

theorem closeOwed_tasks' (x : Stepping) (m : Owed → Bool) (o : Core.Outcome) :
    (closeOwed x m o).s.tasks = x.s.tasks := by
  rw [closeOwed_eq]

/-- Rule 17's taken step keeps each task's id and reruns (`keepAttestations` writes the joined head alone). -/
theorem takenSt_fix (s : State) (t : Core.Time) (r : Report) (i : Nat) :
    ((takenSt s t r).s.tasks.getD i default).id = (s.tasks.getD i default).id ∧
      ((takenSt s t r).s.tasks.getD i default).reruns = (s.tasks.getD i default).reruns := by
  unfold takenSt
  dsimp only [Id.run, pure, bind]
  split
  · refine (keepAttestations_fix _ _ _ _ i).imp (fun h => h.trans ?_) (fun h => h.trans ?_) <;>
      (rw [closeOwed_tasks']; try rfl)
  · rw [closeOwed_tasks']
    exact ⟨rfl, rfl⟩

/-- A move or a return of the report's own task where it owes no rerun: it reads the task free of reruns. -/
theorem free_taken {s : State} {t : Core.Time} {r : Report} {X : Stepping}
    (hf : MergeKept.FreeOf id (Case.task s r)) (hX : X.s.tasks = (takenSt s t r).s.tasks) :
    MergeKept.FreeOf id (X.s.tasks.getD (Case.index s r) default) := by
  rw [hX]
  obtain ⟨h1, h5⟩ := takenSt_fix s t r (Case.index s r)
  exact MergeKept.FreeOf.fields hf h1 h5

set_option maxHeartbeats 4000000 in
/-- Rule 17 from the taken step. Where the report's task owes no rerun, every move or return of it reads it free of
reruns. Where it stands at its merge owing one, a rerun's report passes its run (`rerunPassed`) or returns the task
owing no rerun (`clearReruns`), at every phase, and any other report ends no step: the task stands at none of the
phases whose report moves it (`AtMerge.standing`). -/
theorem Stays.afterTaken {s : State} {t : Core.Time} {r : Report} (hS : StaysIn id s.tasks) :
    Stays id (afterTaken s t r) := by
  have h0 : ∀ E (at' : Core.Time), Stays id ({ s := s, effects := E, «at» := at' } : Stepping) := fun _ _ => hS
  by_cases hf : MergeKept.FreeOf id (Case.task s r)
  · ok_unfold [Workflow.afterTaken]
    try simp only [C5Reach.returnWork_ite]
    repeat' ms_step
    all_goals first
      | with_reducible exact h0 _ _
      | with_reducible exact hS
      | ((with_reducible refine free_clear' _ _ _ ?_); rfl)
      | (refine free_taken (t := t) hf ?_; first | rfl | (split <;> rfl))
  · have hA : AtMerge (Case.task s r) := by
      by_cases hid : (Case.task s r).id = id
      · rcases (hS.getD (Case.index s r)) hid with hm | hr
        · exact hm
        · exact absurd (fun _ => hr) hf
      · exact absurd (fun h => absurd h hid) hf
    by_cases hrr : Case.rerun s r = true
    · ok_unfold [Workflow.afterTaken]
      simp only [hrr, ↓reduceIte]
      repeat' ms_step
      all_goals first
        | with_reducible exact h0 _ _
        | with_reducible exact hS
        | ((with_reducible refine free_clear' _ _ _ ?_); rfl)
    · have hph : phaseOf s r = Workflow.standing (Case.task s r) := by
        unfold phaseOf
        rw [ite_eq_right hrr]
      have hc : ∀ q : Phase, (q = Planning ∨ q = Retro ∨ q = Implementing ∨ q = Testing ∨ q = StepPhase ∨
          q = Reviewing) → (phaseOf s r == q) = false := by
        intro q hq
        rw [hph]
        rcases hA.standing with e | e | e | e | e <;> rw [e] <;>
          rcases hq with rfl | rfl | rfl | rfl | rfl | rfl <;> decide
      ok_unfold [Workflow.afterTaken]
      simp only [hc Planning (Or.inl rfl), hc Retro (Or.inr (Or.inl rfl)),
        hc Implementing (Or.inr (Or.inr (Or.inl rfl))), hc Testing (Or.inr (Or.inr (Or.inr (Or.inl rfl)))),
        hc StepPhase (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl rfl))))),
        hc Reviewing (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr rfl))))), Bool.false_or, Bool.or_false,
        Bool.false_eq_true, ↓reduceIte]
      repeat' ms_step
      all_goals first
        | with_reducible exact h0 _ _
        | with_reducible exact hS

/-- Rule 17's taken step as `C5Reach` reads a taken report's stepping: `Pre`. -/
theorem pre_takenSt (s : State) (t : Core.Time) (r : Report) : C5Reach.Pre s t r (takenSt s t r) := by
  unfold takenSt
  dsimp only [Id.run, pure, bind]
  split
  · exact C5Reach.Pre.keep _ _ (C5Reach.Pre.base' (completedRow s t r) rfl)
  · exact C5Reach.Pre.base' (completedRow s t r) rfl

set_option maxHeartbeats 4000000 in
/-- Rule 17 from the taken step is a `C5Reach.ReachAt` stepping: at most one move, of the report's own task. -/
theorem reachAt_afterTaken (s : State) (t : Core.Time) (r : Report) : C5Reach.ReachAt s t r (afterTaken s t r) := by
  ok_unfold [Workflow.afterTaken]
  dsimp only [Id.run, pure, bind]
  try simp only [C5Reach.returnWork_ite]
  repeat' reach_at_step
  all_goals first | exact pre_takenSt s t r | assumption | exact C5Reach.rerun_of_and ‹_›

/-! ## The events -/

/-- What the statement reads of a step's output: every task of the tracked id holds. -/
abbrev StaysOut (id : String) (out : State × List Effect) : Prop := StaysIn id out.1.tasks

theorem stays_refuse {X : Stepping} {status : Int64} {code w : String} (h : Stays id X) :
    StaysOut id (refuse X status code w) := by
  unfold refuse
  exact h

theorem stays_report (s : State) (t : Core.Time) (r : Report) (hS : StaysIn id s.tasks)
    (hN : (s.tasks.map (·.id)).Nodup) : StaysOut id (report s t r) := by
  have ha : Stays id { s, effects := [], «at» := t } := hS
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact stays_refuse ha
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact stays_refuse ha
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact stays_refuse (Stays.spend ha)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact stays_refuse (Stays.spend ha)
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact stays_refuse ha
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact stays_refuse ha
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact stays_refuse ha
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact stays_refuse (ms_ite (ms_ite (Stays.emit ha) (Stays.owe ha)) ha)
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact stays_refuse (Stays.spend ha)
    · rw [hw]
      exact stays_refuse ha
  · have hti : Case.index s r < s.tasks.length := (taskIndex_found_proof (OfTask.bools h.1.1.1).2.1).1
    obtain ⟨a, -, hk⟩ := reachAt_reached hN hti (reachAt_afterTaken s t r)
    have hNA : ((afterTaken s t r).s.tasks.map (·.id)).Nodup := hk.nodup
    rw [report_afterTaken h]
    exact Stays.settleAttestations (Stays.afterTaken hS) hNA

theorem free_of_standing {l : List Task} {i : Nat} {p : Phase} (hS : StaysIn id l)
    (hst : standing (l.getD i default) = p)
    (hm : p ≠ Merging ∧ p ≠ Admitted ∧ p ≠ Held ∧ p ≠ AwaitingChildren ∧ p ≠ Done) :
    MergeKept.FreeOf id (l.getD i default) := by
  refine (hS.getD i).free_of fun hA => ?_
  rcases hA.standing with e | e | e | e | e
  · exact hm.1 (hst.symm.trans e)
  · exact hm.2.1 (hst.symm.trans e)
  · exact hm.2.2.1 (hst.symm.trans e)
  · exact hm.2.2.2.1 (hst.symm.trans e)
  · exact hm.2.2.2.2 (hst.symm.trans e)

set_option maxHeartbeats 1000000 in
/-- The implementing gate moves only an implementing task. Off implementing it may notify the merger and join a
reviewer rerun; the loader excludes passed merging tasks. -/
theorem stays_pullRequestEvent {s : State} {t : Core.Time} {p : PullRequestEvent} (hS : StaysIn id s.tasks)
    (hNP : ∀ T ∈ s.tasks, T.id = id → merges T = true → T.state ≠ TaskPassed) :
    StaysOut id (pullRequestEvent s t p) := by
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  -- `split` on the expanded event exceeds `simp`'s steps with the stepping written out; name it first.
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals (try dsimp only)
  all_goals (try (show Stays id _))
  all_goals (repeat' ms_step)
  all_goals first
    | exact hS
    | exact hNP
    | (refine free_of_standing (l := s.tasks) (p := Implementing) hS ?_ (by decide)
       simp_all)

/-- A raw review returns the input state and produces no effects, before any task lookup. -/
theorem roundEvent_rawReview (s : State) (t : Core.Time) (p : PullRequestEvent) (h : p.cause = CauseReview) :
    roundEvent s t p = (s, []) := by
  simp only [roundEvent, h, beq_self_eq_true, ↓reduceIte, Id.run_pure]

set_option maxHeartbeats 1000000 in
/-- The widened pull-request event ignores raw reviews. A snapshot change starts from the input's tasks (`AllAt`);
the round that follows skips a passed task on main. -/
theorem stays_roundEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hA : AllAt id s.tasks) :
    StaysOut id (roundEvent s t p) := by
  have hS : StaysIn id s.tasks := AllAt.stays hA
  have hNP : ∀ T ∈ s.tasks, T.id = id → merges T = true → T.state ≠ TaskPassed :=
    fun T hm hid _ => (hA T hm hid).2.2.1
  by_cases hr : p.cause = CauseReview
  · rw [roundEvent_rawReview s t p hr]
    exact hS
  have hr' : (p.cause == CauseReview) = false := by simpa using hr
  unfold roundEvent
  simp (config := { zeta := false, zetaHave := false }) only [hr', Bool.false_eq_true, ↓reduceIte, ↓zetaData,
    ↓pairMatch, Id.run_pure, Id.run_bind]
  split
  · exact hS
  · split
    · exact hS
    split
    · exact stays_pullRequestEvent hS hNP
    · have hE : ∀ (Y : Stepping) (c : Prop) [Decidable c] (by_ : String), Stays id Y →
          Stays id (if c then Y else roundAfter Y (taskIndex s.tasks p.task).1 by_) := by
        intro Y c _ by_ hY
        split
        · exact hY
        · exact Stays.roundAfter hY
      show Stays id (ite _ _ (roundAfter _ _ _))
      exact hE _ _ _ (Stays.changeOn (x := { s, effects := [], «at» := t }) hA)

theorem stays_pullRequestStep (s : State) (t : Core.Time) (p : PullRequestEvent) (hA : AllAt id s.tasks) :
    StaysOut id (pullRequestStep s t p) := by
  unfold pullRequestStep
  split
  · exact stays_pullRequestEvent (AllAt.stays hA) (fun T hm hid _ => (hA T hm hid).2.2.1)
  · exact stays_roundEvent _ _ _ hA

set_option maxHeartbeats 1000000 in
/-- One start pass keeps the walk: the old start loop of `agentAvailable`, pass by pass. -/
theorem Stays.startPass {x : Stepping} {g : Int64} {p : Option WorkPoint} (h : Stays id x) :
    Stays id (startPass x g p) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  repeat' ms_step
  all_goals first
    | exact h
    | assumption

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep the walk; `ms_step` takes them by this lemma. -/
theorem Stays.startPasses {x : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat} (h : Stays id x) :
    Stays id (startPasses g p n x) :=
  StartPasses.startPasses_induct (P := Stays id) g p (fun _ hy => Stays.startPass hy) n x h

set_option maxHeartbeats 1000000 in
theorem stays_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hS : StaysIn id s.tasks) : StaysOut id (agentAvailable s at_ g point) := by
  have h0 : Stays id { s, effects := [], «at» := at_ } := hS
  unfold agentAvailable
  split
  · exact hS
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals (try (show Stays id _))
    all_goals (repeat' ms_step)
    all_goals first
      | exact hS
      | exact h0

/-- An `AwaitAgent` changes nothing, owes its start (`enterReady`, which takes no merge owing a rerun), or holds it in a
wait (`waitAgent`, which writes the task's wait alone). -/
theorem stays_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hS : StaysIn id s.tasks) :
    StaysOut id (awaitAgent s t start) := by
  have h0 : Stays id { s, effects := [], «at» := t } := hS
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;>
    rw [h]
  · exact hS
  · exact Stays.enterReady h0
  · exact Stays.waitAgent (Stays.forgetRunningAgent (Stays.mootOwed h0)) (StaysIn.getD hS ti)

/-- Every step of the copy keeps the walk, from a state with distinct task ids whose tasks of the tracked id all stand
at their merge. -/
theorem stays_step (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (hA : AllAt id s.tasks) :
    StaysOut id (step s e) := by
  have hS : StaysIn id s.tasks := AllAt.stays hA
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact stays_report _ _ _ hS hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact Stays.closeOwed (x := { s, effects := [], «at» := 0 }) hS
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact stays_pullRequestStep _ _ _ hA
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact stays_agentAvailable _ _ _ _ hS
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact stays_awaitAgent _ _ _ hS
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact Stays.returnLacking (Rows.oweCarriedReruns_induct _ (Stays.joinCarried (Stays.releaseHeldRetro
      (Stays.endOverRuns (Stays.settleAttestations (x := { s, effects := [], «at» := e.«at» }) hS hN))))
      (fun _ _ _ hx => Stays.oweRerun hx))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact Stays.endOverRuns (x := { s, effects := [], «at» := e.«at» }) hS
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact stays_agentAvailable _ _ _ _ hS
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact hS

end MergeStep

open MergeStep

/-! ## The statement -/

/-- LEGION 2026-12-18 16:27Z, and again 16:54Z: a task never leaves its merge while a rerun is owed, over every step of
the core, with no contract on the event. From every state whose task ids are distinct, over every event, for every index
`i`: where the task `u` at `i` has its place at its merge step, is none of done, passed and verifying, and owes a rerun,
the task `u'` the step leaves at `i` has its place at its merge step and is none of those three, or owes no rerun.

The rule reads the task's place, not `standing`: `standing` reads a task held for its children at its merge as held.
Passed is a finished state like done (the W4 reading, `scratch/s3-copy-changes.md`): every step of the line passed, and
the copy writes it only through `doneState`, for a task with no merge step. The copy keeps each task at its index, so
the rule is stated per index. -/
def StepKeepsMerge (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event) (i : Nat), (s.tasks.map (·.id)).Nodup →
    let u := s.tasks.getD i default
    let u' := (stepFn s e).1.tasks.getD i default
    (stepAt u u.«at»).1.phase = Merging → u.state ≠ TaskDone → u.state ≠ TaskPassed → u.state ≠ TaskVerifying →
    u.reruns ≠ [] →
    ((stepAt u' u'.«at»).1.phase = Merging ∧ u'.state ≠ TaskDone ∧ u'.state ≠ TaskPassed ∧
      u'.state ≠ TaskVerifying) ∨ u'.reruns = []

/-- The copy's `step` keeps a task at its merge while a rerun is owed. -/
theorem step_keeps_merge : StepKeepsMerge step := by
  intro s e i hN u u' hp hd hpa hv _
  have hi : i < s.tasks.length := by
    rcases Nat.lt_or_ge i s.tasks.length with hlt | hge
    · exact hlt
    · have hu : u = default := by
        show s.tasks.getD i default = default
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge, Option.getD_none]
      rw [hu] at hp
      exact absurd hp (by decide)
  have hui : s.tasks.getD i default = s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hA : AllAt u.id s.tasks := by
    intro T hT hid
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hT
    have heq : s.tasks[j].id = s.tasks[i].id := hid.trans (congrArg Task.id hui)
    have hP := List.pairwise_iff_getElem.mp hN
    have hji : j = i := by
      rcases Nat.lt_trichotomy j i with hlt | h' | hlt
      · exact ((hP j i (by simpa using hj) (by simpa using hi) hlt) (by simpa using heq)).elim
      · exact h'
      · exact ((hP i j (by simpa using hi) (by simpa using hj) hlt) (by simpa using heq.symm)).elim
    have hT' : s.tasks[j] = s.tasks.getD i default := by
      rw [hui]
      simp only [hji]
    rw [hT']
    exact ⟨hp, hd, hpa, hv⟩
  have hS := stays_step s e hN hA
  obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
  have hsh := DoneOnly.getD_shape hD.2.1 i
  have hl : i < (step s e).1.tasks.length := by
    rw [hx, DoneOnly.length_of_shape hD.2.1]
    exact hi
  have hmem : u' ∈ (step s e).1.tasks := by
    show (step s e).1.tasks.getD i default ∈ _
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hl, Option.getD_some]
    exact List.getElem_mem hl
  have hid : u'.id = u.id := by
    show ((step s e).1.tasks.getD i default).id = (s.tasks.getD i default).id
    rw [hx]
    exact (DoneOnly.shape_eq hsh).1
  exact hS u' hmem hid

/-- info: 'Workflow.step_keeps_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_merge
/-- info: 'Workflow.MergeStep.AtMerge.standing' depends on axioms: [propext] -/
#guard_msgs in #print axioms MergeStep.AtMerge.standing
/-- info: 'Workflow.MergeStep.Stays.whole' depends on axioms: [propext] -/
#guard_msgs in #print axioms MergeStep.Stays.whole
/-- info: 'Workflow.MergeStep.Stays.enterReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.enterReady
/-- info: 'Workflow.MergeStep.Stays.takeMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.takeMerge
/-- info: 'Workflow.MergeStep.Stays.rerunPassed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.rerunPassed
/-- info: 'Workflow.MergeStep.passAttested_free' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.passAttested_free
/-- info: 'Workflow.MergeStep.Stays.moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.moveOn
/-- info: 'Workflow.MergeStep.Stays.returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.returnWork
/-- info: 'Workflow.MergeStep.Stays.returnLacking' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.returnLacking
/-- info: 'Workflow.MergeStep.loop_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.loop_move
/-- info: 'Workflow.MergeStep.Stays.settlePass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.settlePass
/-- info: 'Workflow.MergeStep.Stays.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.settleAttestations
/-- info: 'Workflow.MergeStep.free_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.free_round
/-- info: 'Workflow.MergeStep.Stays.settleRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.settleRound
/-- info: 'Workflow.MergeStep.Stays.resetApproval' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.resetApproval
/-- info: 'Workflow.MergeStep.roundEvent_rawReview' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.roundEvent_rawReview
/-- info: 'Workflow.MergeStep.free_taken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.free_taken
/-- info: 'Workflow.MergeStep.Stays.afterTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.Stays.afterTaken
/-- info: 'Workflow.MergeStep.reachAt_afterTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.reachAt_afterTaken
/-- info: 'Workflow.MergeStep.stays_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.stays_report
/-- info: 'Workflow.MergeStep.stays_roundEvent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.stays_roundEvent
/-- info: 'Workflow.MergeStep.stays_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MergeStep.stays_step

end Workflow
