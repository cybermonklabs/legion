import Lean.Meta.Tactic.Simp.Simproc
import Lean.Elab.Tactic.ElabTerm
import Cores.Workflow.Step
import Cores.Workflow.Rows.Frame
import Cores.Workflow.SettleRepeat

/-!
# The review round's obligation is open only while the round runs unanswered

INFRA-6532 spec R7, revised 2026-12-19 (row "A reviewer's completion leaves a review round that answers nothing"): the
round's obligation closes when "the round is answered by a decision at the head, or it comes to wait on GitHub's merge
state, which closes the obligation (a moot close)"; "A round that waits on GitHub's merge-state answer holds no
obligation: it is on the controller's hourly list (INFRA-3570 ask d5dc55fd)".

The copy keeps the episode of a task's open round obligation as its `round` (0: none open). `openRound` opens the round
obligation, the `EffectOpen` of kind `round` (`IsRound`; Go's `openRound` at c2101c3a, the copy's `EffectRound` before),
and records its id only where the round runs unanswered (`Unanswered`: the task runs free, stands at its round, and the
round does not wait on GitHub); the reviewer's completion clears the task's `round` before its round settles
(`clearRound`, whose episode `report` closes `answered` as its last effect since c2101c3a); `endRound`, after every
round that settles, moots the episode where the round no longer runs unanswered; and a rejoin moots the episode of the
task it moves (`rejoinAttester`).

- (a) `openRound_no_round_while_waiting`: where the round waits on GitHub, `openRound` changes nothing.
- (b) `endRound_round`: after `endRound`, a task whose round no longer runs unanswered holds no episode, and
  one it held is mooted; a round that runs unanswered keeps its episode, and nothing is emitted
  (`endRound_round_main`: Main's wording, the round waits on GitHub or the task no longer stands at its round).
  Restated from `waitOnGitHub_round`: CoreDeletions-2's 4acf7572 deleted `waitOnGitHub`, the end of the obligation and
  a read of GitHub's merge state where the round waits on GitHub, and left the end of the obligation alone.
- (c) `step_round_open_only_while_unanswered`: the same at the step's events that settle a round: the pull request
  event; the reviewer's completion, at the end of its lines and at the end of the step, after the settle of the
  attestations (a round effect asked there is held by the task or mooted in the same step); and the settle event,
  where every task keeps its episode or holds none, the one it held mooted (see its docstring for what it leaves out).
-/

namespace Workflow.RoundObligation

open Workflow

set_option linter.unusedSimpArgs false

/-! ## What the round's obligation reads of a task -/

/-- The moot that ends task `t`'s open round obligation (`endRound`): kind `round`, the route's subject of the task
(`roundSubject`), the task's episode, by `NoLongerWanted`. -/
def roundMoot (issue : String) (t : Task) : Core.Moot :=
  { kind := "round", subject := roundSubject issue t.id, episode := t.round, by_ := Core.NoLongerWanted }

/-- The moot `m` is among `effects`. -/
def Moots (effects : List Effect) (m : Core.Moot) : Prop :=
  ∃ f ∈ effects, f.kind = EffectMoot ∧ f.moot = m

instance (effects : List Effect) (m : Core.Moot) : Decidable (Moots effects m) := by
  unfold Moots; infer_instance

/-- The open of a round obligation (Go `openRound`, `core/workflow/review.go:540-550` at c2101c3a): an `EffectOpen` of
kind `round` (`ObligationRound`), the effect `openRound` emits (`roundEffect`). Before c2101c3a the copy emitted its own
`EffectRound`, which c2101c3a deleted (`Faults/RoundOpenRouted.lean`). -/
abbrev IsRound (f : Effect) : Prop := f.kind = EffectOpen ∧ f.open.kind = ObligationRound

/-- A task's `round` takes no part in whether its round stands. -/
theorem roundStands_round (t : Task) (k : Int64) : roundStands { t with round := k } = roundStands t := rfl

/-- A task's `round` takes no part in whether its round waits on GitHub. -/
theorem roundWaits_round (s : State) (t : Task) (k : Int64) :
    roundWaits s { t with round := k } = roundWaits s t := rfl

/-- Whether a round waits on GitHub reads the state's rows and pull requests only. -/
theorem roundWaits_congr {s s' : State} (hr : s'.rows = s.rows) (hp : s'.pullRequest = s.pullRequest)
    (hl : s'.linked = s.linked) (t : Task) : roundWaits s' t = roundWaits s t := by
  unfold roundWaits
  rw [hr, hp, hl]

theorem getD_set_self {l : List Task} {i : Nat} {u : Task} (h : i < l.length) : (l.set i u).getD i default = u := by
  simp [List.getD_eq_getElem?_getD, h]

/-- A task that holds an episode stands at an index of the list. -/
theorem lt_of_round_ne {l : List Task} {i : Nat} (h : (l.getD i default).round ≠ 0) : i < l.length := by
  apply Classical.byContradiction
  intro hc
  apply h
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
  rfl

/-! ## (a) `openRound` asks no round where the round waits on GitHub -/

/-- INFRA-6532 spec R7 (revised 2026-12-19): "A round that waits on GitHub's merge-state answer holds no obligation".
Where the round of the task at `ti` waits on GitHub, `openRound` opens no round obligation and writes no episode: it
leaves the stepping as it is. Since c2101c3a `openRound` takes no run (its old `worked` argument is gone). -/
theorem openRound_no_round_while_waiting (st : Stepping) (ti : Nat)
    (h : roundWaits st.s (st.s.tasks.getD ti default) = true) : openRound st ti = st := by
  unfold openRound
  simp only [h, Bool.not_true, Bool.and_false, Bool.false_eq_true, ↓reduceIte]

/-! ## (b) `endRound` ends the obligation of a round that no longer runs unanswered -/

/-- The round of the task at `ti` of `s` runs unanswered: the task runs, waits for nothing and is owed to no one
(`roundDue`), stands at its round (`roundStands`), and its round does not wait on GitHub (`roundWaits`): `openRound`'s
guard, whose negation is `endRound`'s (Step.lean, 2026-12-19). -/
def Unanswered (s : State) (ti : Nat) : Bool :=
  ((s.tasks.getD ti default).state == TaskRunning && (s.tasks.getD ti default).wait == "" &&
    s.owed.all (fun o => o.task != (s.tasks.getD ti default).id)) &&
    roundStands (s.tasks.getD ti default) && !roundWaits s (s.tasks.getD ti default)

theorem unanswered_eq (st : Stepping) (ti : Nat) :
    Unanswered st.s ti =
      (roundDue st ti && roundStands (st.s.tasks.getD ti default) && !roundWaits st.s (st.s.tasks.getD ti default)) :=
  rfl

/-- Main's wording of a round that no longer runs unanswered, a special case: it waits on GitHub, or the task no
longer stands at its round. -/
theorem not_unanswered {s : State} {ti : Nat}
    (h : roundWaits s (s.tasks.getD ti default) = true ∨ roundStands (s.tasks.getD ti default) = false) :
    Unanswered s ti = false := by
  unfold Unanswered
  rcases h with h | h <;> rw [h] <;> simp

/-- Whether a round runs unanswered reads the task's fields but its `round`, the owed starts, the rows and the pull
requests. -/
theorem unanswered_congr {s s' : State} {ti : Nat} {k : Int64}
    (ht : s'.tasks.getD ti default = { s.tasks.getD ti default with round := k }) (ho : s'.owed = s.owed)
    (hr : s'.rows = s.rows) (hp : s'.pullRequest = s.pullRequest) (hl : s'.linked = s.linked) :
    Unanswered s' ti = Unanswered s ti := by
  unfold Unanswered
  rw [ht, ho, roundWaits_congr hr hp hl]
  rfl

/-- The condition on which `endRound` moots the task's episode. -/
def Ends (st : Stepping) (ti : Nat) : Bool := (st.s.tasks.getD ti default).round != 0 && !Unanswered st.s ti

theorem ends_of {st : Stepping} {ti : Nat} (hr : (st.s.tasks.getD ti default).round ≠ 0)
    (hc : Unanswered st.s ti = false) : Ends st ti = true := by
  unfold Ends
  rw [bne_iff_ne.mpr hr, hc]
  rfl

theorem ends_false {st : Stepping} {ti : Nat} (hc : Unanswered st.s ti = true) : Ends st ti = false := by
  unfold Ends
  rw [hc]
  cases ((st.s.tasks.getD ti default).round != 0) <;> rfl

theorem endRound_eq (st : Stepping) (ti : Nat) :
    endRound st ti =
      if Ends st ti = true then
        { (emit st { (default : Effect) with kind := EffectMoot,
                                             moot := roundMoot st.s.issue (st.s.tasks.getD ti default) }).2 with
          s.tasks := putTask st.s.tasks ti { st.s.tasks.getD ti default with round := 0 } }
      else st := rfl

/-- `endRound` writes the task's `round` and the effects, nothing a round's wait reads. -/
theorem endRound_waits (st : Stepping) (ti : Nat) (u : Task) : roundWaits (endRound st ti).s u = roundWaits st.s u := by
  rw [endRound_eq]
  split <;> rfl

theorem endRound_issue (st : Stepping) (ti : Nat) : (endRound st ti).s.issue = st.s.issue := by
  rw [endRound_eq]
  split <;> rfl

theorem endRound_task (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length) :
    (endRound st ti).s.tasks.getD ti default =
      if Ends st ti = true then { st.s.tasks.getD ti default with round := 0 }
      else st.s.tasks.getD ti default := by
  rw [endRound_eq]
  split
  · exact getD_set_self hti
  · rfl

theorem endRound_effects (st : Stepping) (ti : Nat) :
    (endRound st ti).effects.drop st.effects.length =
      if Ends st ti = true then
        [{ (default : Effect) with kind := EffectMoot, moot := roundMoot st.s.issue (st.s.tasks.getD ti default),
                                   id := st.s.lastEffect + 1 }]
      else [] := by
  rw [endRound_eq]
  split
  · simp [emit]
  · simp

theorem endRound_unanswered (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length) :
    Unanswered (endRound st ti).s ti = Unanswered st.s ti := by
  rw [endRound_eq]
  split
  · exact unanswered_congr (getD_set_self hti) rfl rfl rfl rfl
  · rfl

theorem endRound_length (st : Stepping) (ti : Nat) : (endRound st ti).s.tasks.length = st.s.tasks.length := by
  rw [endRound_eq]
  split <;> simp [emit, putTask]

/-- INFRA-6532 spec R7 (revised 2026-12-19), `endRound` of the task at `ti` (`t` before, `t'` after):

- whether its round runs unanswered (`Unanswered`), waits on GitHub and stands are as before;
- where the round no longer runs unanswered (it waits on GitHub, the task no longer stands at its round, or it no
  longer runs free there: waiting, or owed a start), it holds no episode after, and where it held one, the new effects
  moot that episode (kind `round`, `roundSubject`, the task's `round`, `NoLongerWanted`: the shared leaf has no closer
  word);
- where the round runs unanswered, `endRound` changes nothing: the task keeps its episode and nothing is emitted.

Main's wording of (b) ("where `roundWaits ∨ ¬ roundStands`") is the special case `not_unanswered`; its last clause
("where `roundStands ∧ ¬ roundWaits`, the episode is kept") holds only where the task also runs free and is owed to no
one (`roundDue`), since `endRound`'s condition is the negation of `openRound`'s guard. -/
theorem endRound_round (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length) :
    let t := st.s.tasks.getD ti default
    let out := endRound st ti
    let t' := out.s.tasks.getD ti default
    Unanswered out.s ti = Unanswered st.s ti ∧ roundWaits out.s t' = roundWaits st.s t ∧
    roundStands t' = roundStands t ∧
    (Unanswered st.s ti = false → t'.round = 0) ∧
    (Unanswered st.s ti = false → t.round ≠ 0 → Moots (out.effects.drop st.effects.length) (roundMoot st.s.issue t)) ∧
    (Unanswered st.s ti = true → out = st ∧ t'.round = t.round) := by
  intro t out t'
  have hE := endRound_task st ti hti
  have hW : ∀ u, roundWaits (endRound st ti).s u = roundWaits st.s u := endRound_waits st ti
  have hwo : roundWaits out.s t' = roundWaits st.s t := by
    show roundWaits (endRound st ti).s ((endRound st ti).s.tasks.getD ti default) = _
    rw [hW, hE]
    split
    · exact roundWaits_round _ _ _
    · rfl
  have hEs : roundStands t' = roundStands t := by
    show roundStands ((endRound st ti).s.tasks.getD ti default) = _
    rw [hE]
    split
    · exact roundStands_round _ _
    · rfl
  refine ⟨endRound_unanswered st ti hti, hwo, hEs, fun hc => ?_, fun hc hr => ?_, fun hu => ?_⟩
  · show ((endRound st ti).s.tasks.getD ti default).round = 0
    rw [hE]
    split
    · rfl
    · rename_i hn
      apply Classical.byContradiction
      intro hr
      exact hn (ends_of hr hc)
  · have hend : Ends st ti = true := ends_of hr hc
    have hd := endRound_effects st ti
    rw [ite_eq_left hend] at hd
    refine ⟨{ (default : Effect) with kind := EffectMoot, moot := roundMoot st.s.issue t, id := st.s.lastEffect + 1 },
      ?_, rfl, rfl⟩
    show _ ∈ (endRound st ti).effects.drop st.effects.length
    rw [hd]
    exact List.mem_singleton_self _
  · have hn : Ends st ti = false := ends_false hu
    have ho : out = st := by
      show endRound st ti = st
      rw [endRound_eq, ite_eq_right (by rw [hn]; decide)]
    refine ⟨ho, ?_⟩
    show (out.s.tasks.getD ti default).round = t.round
    rw [ho]

/-- Main's (b), as he worded it: where the round waits on GitHub or the task no longer stands at its round, it holds no
episode after `endRound`, and the episode it held is mooted. -/
theorem endRound_round_main (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length)
    (hc : roundWaits st.s (st.s.tasks.getD ti default) = true ∨ roundStands (st.s.tasks.getD ti default) = false) :
    ((endRound st ti).s.tasks.getD ti default).round = 0 ∧
      ((st.s.tasks.getD ti default).round ≠ 0 →
        Moots ((endRound st ti).effects.drop st.effects.length) (roundMoot st.s.issue (st.s.tasks.getD ti default))) :=
  let h := endRound_round st ti hti
  ⟨h.2.2.2.1 (not_unanswered hc), h.2.2.2.2.1 (not_unanswered hc)⟩

/-! ## The frame the step's other functions keep

Three families walk the copy's functions, each by the head of the term the goal names (`ro_step`, the pattern of
`Round.lean`'s `frame_step`, which this module does not import):

- `KK A x`: each task of `x` keeps, at its index, the id and episode (`key`) of `A`'s task there. A task written from a
  task the function was handed (a view) needs that view to carry `A`'s key of its id (`VA`).
- `NR K I x`: `x`'s issue is `I`, and its effects are of the kinds `K` and more, none the round effect's.
- `TK T x`: `x`'s tasks are `T`.

Every function the step calls before `endRound` keeps `KK` and `NR` (`settleRound` but its exits through
`roundOpens` at the completion, `settleRound_cases`): none writes a task's id or `round`, none asks a round effect. -/

/-- The predicate `Q` of the stepping a `Bool × Stepping` helper returns. -/
def OnP (Q : Stepping → Prop) (p : Bool × Stepping) : Prop := Q p.2

def OnStep (Q : Stepping → Prop) : ForInStep Stepping → Prop
  | .yield y => Q y
  | .done y => Q y

def OnStepM (Q : Stepping → Prop) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Q z.1
  | .done z => Q z.1

def OptOn (Q : Stepping → Prop) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → OnP Q r

def OptOnStep (Q : Stepping → Prop) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptOn Q z.1
  | .done z => OptOn Q z.1

theorem on_ite {Q : Stepping → Prop} {x y : Stepping} {c : Prop} [Decidable c] (hx : Q x) (hy : Q y) :
    Q (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem on_bind {Q : Stepping → Prop} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Q m)
    (hk : ∀ y, Q y → Q (k y)) : Q (m >>= k) := hk _ hm

theorem onP_bind {Q : Stepping → Prop} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Q m)
    (hk : ∀ y, Q y → OnP Q (k y)) : OnP Q (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem on_pure {Q : Stepping → Prop} {x : Stepping} (h : Q x) : Q (Pure.pure x : Id Stepping) := h

theorem on_run {Q : Stepping → Prop} {x : Id Stepping} (h : Q x) : Q (Id.run x) := h

theorem onP_run {Q : Stepping → Prop} {x : Id (Bool × Stepping)} (h : OnP Q x) : OnP Q (Id.run x) := h

theorem onP_pure {Q : Stepping → Prop} {x : Stepping} {b : Bool} (h : Q x) :
    OnP Q (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem onP_mk {Q : Stepping → Prop} {x : Stepping} {b : Bool} (h : Q x) : OnP Q (b, x) := h

theorem onP_ite {Q : Stepping → Prop} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : OnP Q x)
    (hy : OnP Q y) : OnP Q (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem on_forIn {α : Type} {Q : Stepping → Prop} {init : Stepping} {l : List α}
    {f : α → Stepping → Id (ForInStep Stepping)} (h0 : Q init) (hf : ∀ x ∈ l, ∀ y, Q y → OnStep Q (f x y)) :
    Q (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem on_forIn_range {Q : Stepping → Prop} {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Q init) (hf : ∀ x, x < n → ∀ y, Q y → OnStep Q (f x y)) : Q (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  refine on_forIn h0 fun x hx y hy => hf x ?_ y hy
  simp only [List.mem_range'_1, Std.Legacy.Range.size] at hx
  omega

theorem on_forIn_fst {α β : Type} {Q : Stepping → Prop} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Q init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Q y.1 → OnStepM Q (f x y)) : Q (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem on_bind_fst {β : Type} {Q : Stepping → Prop} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : Q (Id.run m).1) (hk : ∀ y : Stepping × β, Q y.1 → Q (k y)) : Q (m >>= k : Id Stepping) := hk _ hm

/-- A bind of data no stepping reads: the predicate of the continuation at every value. -/
theorem on_bind_data {α : Type} {Q : Stepping → Prop} {m : Id α} {k : α → Id Stepping} (hk : ∀ y, Q (k y)) :
    Q (m >>= k) := hk _

theorem onP_bind_data {α : Type} {Q : Stepping → Prop} {m : Id α} {k : α → Id (Bool × Stepping)}
    (hk : ∀ y, OnP Q (k y)) : OnP Q (m >>= k : Id (Bool × Stepping)) := hk _

theorem onStep_bind_data {α : Type} {Q : Stepping → Prop} {m : Id α} {k : α → Id (ForInStep Stepping)}
    (hk : ∀ y, OnStep Q (k y)) : OnStep Q (m >>= k : Id (ForInStep Stepping)) := hk _

theorem onStepM_yield {β : Type} {Q : Stepping → Prop} {x : Stepping} {b : β} (h : Q x) :
    OnStepM Q (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem onStepM_done {β : Type} {Q : Stepping → Prop} {x : Stepping} {b : β} (h : Q x) :
    OnStepM Q (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem onStepM_yield_var {β : Type} {Q : Stepping → Prop} {y : Stepping × β} (h : Q y.1) :
    OnStepM Q (Pure.pure (ForInStep.yield y) : Id _) := h

theorem onStepM_done_var {β : Type} {Q : Stepping → Prop} {y : Stepping × β} (h : Q y.1) :
    OnStepM Q (Pure.pure (ForInStep.done y) : Id _) := h

theorem onStep_bind {Q : Stepping → Prop} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Q m)
    (hk : ∀ y, Q y → OnStep Q (k y)) : OnStep Q (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem onStep_yield {Q : Stepping → Prop} {y : Stepping} (h : Q y) :
    OnStep Q (Pure.pure (ForInStep.yield y) : Id _) := h

theorem onStep_done {Q : Stepping → Prop} {y : Stepping} (h : Q y) : OnStep Q (Pure.pure (ForInStep.done y) : Id _) := h

theorem onStep_ite {Q : Stepping → Prop} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : OnStep Q x)
    (hy : OnStep Q y) : OnStep Q (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem on_ite' {Q : Stepping → Prop} {x y : Stepping} {c : Prop} [Decidable c] (hx : c → Q x) (hy : ¬ c → Q y) :
    Q (if c then x else y) := by
  split
  · rename_i h; exact hx h
  · rename_i h; exact hy h

theorem onP_ite' {Q : Stepping → Prop} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : c → OnP Q x)
    (hy : ¬ c → OnP Q y) : OnP Q (if c then x else y) := by
  split
  · rename_i h; exact hx h
  · rename_i h; exact hy h

theorem onStep_ite' {Q : Stepping → Prop} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (hx : c → OnStep Q x) (hy : ¬ c → OnStep Q y) : OnStep Q (if c then x else y) := by
  split
  · rename_i h; exact hx h
  · rename_i h; exact hy h

theorem optOn_forIn {α β : Type} {Q : Stepping → Prop} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptOn Q init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptOn Q y.1 → OptOnStep Q (f x y)) :
    OptOn Q (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem onP_bind_early {β : Type} {Q : Stepping → Prop} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptOn Q (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptOn Q y.1 → OnP Q (k y)) : OnP Q (m >>= k : Id (Bool × Stepping)) :=
  hk _ hm

theorem optOnStep_done {β : Type} {Q : Stepping → Prop} {x : Stepping} {b : Bool} {c : β} (h : Q x) :
    OptOnStep Q (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optOnStep_yield_none {β : Type} {Q : Stepping → Prop} {c : β} :
    OptOnStep Q (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optOnStep_yield_same {β : Type} {Q : Stepping → Prop} {o : Option (Bool × Stepping)} {c : β} (h : OptOn Q o) :
    OptOnStep Q (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optOn_some {Q : Stepping → Prop} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptOn Q o)
    (hr : o = some r) : OnP Q (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optOn_none {Q : Stepping → Prop} : OptOn Q none := by
  intro r hr
  cases hr

theorem ite_app {α β : Type} {p : Prop} [Decidable p] (f : α → β) (a b : α) :
    (if p then f a else f b) = f (if p then a else b) := by
  split <;> rfl

theorem ite_app2 {α γ β : Type} {p : Prop} [Decidable p] (f : α → γ → β) (a a' : α) (b b' : γ) :
    (if p then f a b else f a' b') = f (if p then a else a') (if p then b else b') := by
  split <;> rfl

open Lean Meta in
/-- Substitutes a `have` whose value is no function: the copy's data, not its join points. -/
simproc_decl zetaData (_) := fun e => do
  let .letE _ _ v b _ := e | return .continue
  if v.isLambda then return .continue
  return .visit { expr := b.instantiate1 v }

open Lean Meta in
/-- A `match` with one alternative on a pair, as the alternative of the pair's projections. -/
simproc_decl pairMatch (_) := fun e => do
  let some app ← matchMatcherApp? e | return .continue
  unless app.alts.size == 1 && app.discrs.size == 1 do return .continue
  let d := app.discrs[0]!
  let ty ← whnf (← inferType d)
  unless ty.isAppOfArity ``Prod 2 do return .continue
  let n := app.altNumParams[0]!
  let nested := (← whnf ty.appArg!).isAppOfArity ``Prod 2
  let args : Array Expr :=
    if n == 2 then #[.proj ``Prod 0 d, .proj ``Prod 1 d]
    else if n == 3 && nested then #[.proj ``Prod 0 d, .proj ``Prod 0 (.proj ``Prod 1 d), .proj ``Prod 1 (.proj ``Prod 1 d)]
    else #[]
  if args.isEmpty then return .continue
  let body := app.alts[0]!.beta args
  return .visit { expr := mkAppN body app.remaining }

/-- Unfold one function and normalize its body for `ro_step`. -/
macro "ro_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, $ls,*]))

/-! ### The families -/

/-- What the walk keeps of a task: its id and the episode of its open round obligation. -/
def key (t : Task) : String × Int64 := (t.id, t.round)

/-- `b` has `a`'s length, and at each index the key of `a`'s task there. -/
def KeysKept (a b : List Task) : Prop := b.length = a.length ∧ ∀ j, key (b.getD j default) = key (a.getD j default)

/-- Each task of `x` keeps the key of `A`'s task at its index. -/
def KK (A : List Task) (x : Stepping) : Prop := KeysKept A x.s.tasks

/-- A task a function is handed carries the key of `A`'s task of its id (the one `taskIndex` finds). -/
def VA (A : List Task) (v : Task) : Prop := key v = key (A.getD (taskIndex A v.id).1 default)

/-- What the walk keeps of an effect: its kind, the kind of the obligation it opens (`round` for the round's open since
c2101c3a, `IsRound`), its moot and its id. -/
abbrev KM := EffectKind × String × Core.Moot × Core.EffectID

/-- An effect's kind, open kind, moot and id. -/
def km (e : Effect) : KM := (e.kind, e.open.kind, e.moot, e.id)

/-- `x`'s issue is `I`, and its effects are, by kind, open kind, moot and id, those `K` reads, then effects none of
which is the round's open (`IsRound`). -/
def NR (K : List KM) (I : String) (x : Stepping) : Prop :=
  x.s.issue = I ∧ ∃ ks, x.effects.map km = K ++ ks ∧ ∀ k ∈ ks, ¬ (k.1 = EffectOpen ∧ k.2.1 = ObligationRound)

/-- `x`'s issue is `I`, and its effects are, by kind, open kind, moot and id, those `K` reads, then effects none of
which is a read of GitHub's merge state (`read_merge_state`, which since CoreDeletions-2's 4acf7572 only the report
asks, for a deferred technical read, after its round). -/
def NoRead (K : List KM) (I : String) (x : Stepping) : Prop :=
  x.s.issue = I ∧ ∃ ks, x.effects.map km = K ++ ks ∧ ∀ k ∈ ks, k.1 ≠ EffectReadMergeState

/-- `x`'s tasks are `T`. -/
def TK (T : List Task) (x : Stepping) : Prop := x.s.tasks = T

/-! ### `taskIndex`, read through the tasks' ids -/

theorem taskIndex_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

theorem taskIndex_eq (l : List Task) (id : String) :
    taskIndex l id = match l.findIdx? (fun t => t.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop id l 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases l.findIdx? (fun t => t.id == id) <;> simp

theorem taskIndex_found {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, hp, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simp only [hf]
    simpa [List.getD_eq_getElem?_getD, hj] using hp

theorem taskIndex_bound {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf] at h
  · obtain ⟨hj, _, _⟩ := List.findIdx?_eq_some_iff_getElem.mp hf
    simpa [hf] using hj

theorem taskIndex_absent {l : List Task} {id : String} (h : (taskIndex l id).2 = false) :
    (taskIndex l id).1 = 0 := by
  rw [taskIndex_eq] at h ⊢
  rcases hf : l.findIdx? (fun t => t.id == id) with _ | j
  · simp [hf]
  · simp [hf] at h

/-- With distinct ids, the task of an id is the one at its own place. -/
theorem taskIndex_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {n : Nat} (hn : n < l.length) :
    taskIndex l (l.getD n default).id = (n, true) := by
  rw [taskIndex_eq]
  have hf : l.findIdx? (fun t => t.id == (l.getD n default).id) = some n := by
    rw [List.findIdx?_eq_some_iff_getElem]
    refine ⟨hn, by simp [List.getD_eq_getElem?_getD, hn], fun j hj hc => ?_⟩
    have hj' : j < l.length := by omega
    have he : (l.map (·.id))[j]'(by simpa using hj') = (l.map (·.id))[n]'(by simpa using hn) := by
      simp only [List.getElem_map]
      simpa [List.getD_eq_getElem?_getD, hn] using hc
    have := (List.Nodup.getElem_inj hN).mp he
    omega
  rw [hf]

theorem taskIndex_ids {l l' : List Task} (h : l.map (·.id) = l'.map (·.id)) (id : String) :
    taskIndex l id = taskIndex l' id := by
  have e : ∀ m : List Task, m.findIdx? (fun t => t.id == id) = (m.map (·.id)).findIdx? (· == id) := by
    intro m
    rw [List.findIdx?_map]
    rfl
  rw [taskIndex_eq, taskIndex_eq, e l, e l', h]

/-- The task an id finds, found again by its own id, is at the same index. -/
theorem taskIndex_getD_self (l : List Task) (id : String) :
    (taskIndex l (l.getD (taskIndex l id).1 default).id).1 = (taskIndex l id).1 := by
  cases hf : (taskIndex l id).2
  · rw [taskIndex_absent hf]
    cases l with
    | nil => rfl
    | cons a as => simp [taskIndex_eq, List.findIdx?_cons]
  · rw [taskIndex_found hf]

/-! ### `KK` -/

theorem KeysKept.refl (a : List Task) : KeysKept a a := ⟨rfl, fun _ => rfl⟩

theorem KeysKept.trans {a b c : List Task} (h1 : KeysKept a b) (h2 : KeysKept b c) : KeysKept a c :=
  ⟨h2.1.trans h1.1, fun j => (h2.2 j).trans (h1.2 j)⟩

theorem KeysKept.put {a : List Task} {k : Nat} {u : Task} (h : key u = key (a.getD k default)) :
    KeysKept a (putTask a k u) := by
  unfold putTask
  refine ⟨List.length_set, fun j => ?_⟩
  by_cases hj : k = j
  · subst hj
    by_cases hk : k < a.length
    · rw [getD_set_self hk]; exact h
    · rw [List.set_eq_of_length_le (by omega)]
  · simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne hj]

theorem KeysKept.ids {a b : List Task} (h : KeysKept a b) : b.map (·.id) = a.map (·.id) := by
  apply List.ext_getElem (by simp [h.1])
  intro n h1 h2
  simp only [List.getElem_map]
  have hb : n < b.length := by simpa using h1
  have ha : n < a.length := by simpa using h2
  have := congrArg Prod.fst (h.2 n)
  simpa [key, List.getD_eq_getElem?_getD, hb, ha] using this

theorem KeysKept.getD {a b : List Task} (h : KeysKept a b) (j : Nat) :
    (b.getD j default).id = (a.getD j default).id ∧ (b.getD j default).round = (a.getD j default).round :=
  Prod.mk.inj (h.2 j)

theorem KK.emit {A : List Task} {x : Stepping} {f : Effect} (h : KK A x) (_ : True) : KK A (emit x f).2 := h

theorem KK.mk {A : List Task} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KK A x)
    (_ : E = x.effects) (hs : KeysKept x.s.tasks S.tasks) : KK A { s := S, effects := E, «at» := t } :=
  KeysKept.trans h hs

theorem KK.mkF {A : List Task} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {n : Nat} {id : String}
    {why : FailedInput} (h : KK A x) (_ : E = oweFailedFrom x.effects n id why) (hs : KeysKept x.s.tasks S.tasks) :
    KK A { s := S, effects := E, «at» := t } :=
  KeysKept.trans h hs

/-- A fresh read of the task an id finds carries `A`'s key of its id. -/
theorem VA.fresh {A : List Task} {x : Stepping} {y : String} (h : KK A x) :
    VA A (x.s.tasks.getD (taskIndex x.s.tasks y).1 default) := by
  unfold VA
  have hi := taskIndex_ids h.ids
  rw [← hi, taskIndex_getD_self, hi y]
  rw [← hi y]
  exact h.2 _

/-- With distinct ids, the task at an index of `A` carries `A`'s key of its id. -/
theorem VA.index {A : List Task} {x : Stepping} {j : Nat} (h : KK A x) (hN : (A.map (·.id)).Nodup)
    (hj : j < A.length) : VA A (x.s.tasks.getD j default) := by
  unfold VA
  have e := h.2 j
  have hid : (x.s.tasks.getD j default).id = (A.getD j default).id := congrArg Prod.fst e
  rw [hid, taskIndex_nodup hN hj]
  exact e

theorem VA.congr {A : List Task} {v w : Task} (hw : VA A w) (h1 : v.id = w.id) (h2 : v.round = w.round) : VA A v := by
  unfold VA key at *
  rw [h1, h2]
  exact hw

/-- A view written back where its id finds it keeps the key of the task there. -/
theorem key_at {A : List Task} {x : Stepping} {t : Task} (h : KK A x) (hv : VA A t) :
    key t = key (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default) := by
  rw [taskIndex_ids h.ids, h.2]
  exact hv

/-! ### `NR` and `TK` -/

theorem NR.emit {K : List KM} {I : String} {x : Stepping} {f : Effect} (h : NR K I x)
    (hf : ¬ (f.kind = EffectOpen ∧ f.open.kind = ObligationRound)) : NR K I (emit x f).2 := by
  obtain ⟨hi, ks, he, hk⟩ := h
  refine ⟨hi, ks ++ [km { f with id := x.s.lastEffect + 1 }], ?_, ?_⟩
  · show (x.effects ++ [({ f with id := x.s.lastEffect + 1 } : Effect)]).map km = _
    rw [List.map_append, he, List.append_assoc]
    rfl
  · intro k hk'
    rcases List.mem_append.mp hk' with hk' | hk'
    · exact hk k hk'
    · rw [List.mem_singleton.mp hk']; exact hf

theorem NR.mk {K : List KM} {I : String} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time}
    (h : NR K I x) (he : E = x.effects) (hs : S.issue = x.s.issue) : NR K I { s := S, effects := E, «at» := t } := by
  obtain ⟨hi, ks, hk, hn⟩ := h
  exact ⟨hs.trans hi, ks, by rw [he]; exact hk, hn⟩

theorem map_set_km (l : List Effect) (i : Nat) (w : FailedInput) :
    (l.map km).set i (km { l.getD i default with owe.failed := w }) = l.map km := by
  show (l.map km).set i (km (l.getD i default)) = l.map km
  apply List.ext_getElem (by simp)
  intro n h1 h2
  rw [List.getElem_set]
  split
  · rename_i hn
    subst hn
    have hl : i < l.length := by simpa using h2
    simp [List.getD_eq_getElem?_getD, hl]
  · rfl

/-- The return's rewrite of an owed start's failed input keeps each effect's kind, moot and id. -/
theorem oweFailedFrom_km (effs : List Effect) (n : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effs n id why).map km = effs.map km := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · rfl
  · rename_i i _
    show (effs.set i ({ effs.getD i default with owe.failed := why } : Effect)).map km = _
    rw [List.map_set]
    exact map_set_km effs i why

theorem NR.mkF {K : List KM} {I : String} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time}
    {n : Nat} {id : String} {why : FailedInput} (h : NR K I x) (he : E = oweFailedFrom x.effects n id why)
    (hs : S.issue = x.s.issue) : NR K I { s := S, effects := E, «at» := t } := by
  obtain ⟨hi, ks, hk, hn⟩ := h
  exact ⟨hs.trans hi, ks, by rw [he, oweFailedFrom_km]; exact hk, hn⟩

theorem NoRead.emit {K : List KM} {I : String} {x : Stepping} {f : Effect} (h : NoRead K I x)
    (hf : f.kind ≠ EffectReadMergeState) : NoRead K I (emit x f).2 := by
  obtain ⟨hi, ks, he, hk⟩ := h
  refine ⟨hi, ks ++ [km { f with id := x.s.lastEffect + 1 }], ?_, ?_⟩
  · show (x.effects ++ [({ f with id := x.s.lastEffect + 1 } : Effect)]).map km = _
    rw [List.map_append, he, List.append_assoc]
    rfl
  · intro k hk'
    rcases List.mem_append.mp hk' with hk' | hk'
    · exact hk k hk'
    · rw [List.mem_singleton.mp hk']; exact hf

theorem NoRead.mk {K : List KM} {I : String} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time}
    (h : NoRead K I x) (he : E = x.effects) (hs : S.issue = x.s.issue) :
    NoRead K I { s := S, effects := E, «at» := t } := by
  obtain ⟨hi, ks, hk, hn⟩ := h
  exact ⟨hs.trans hi, ks, by rw [he]; exact hk, hn⟩

theorem NoRead.mkF {K : List KM} {I : String} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time}
    {n : Nat} {id : String} {why : FailedInput} (h : NoRead K I x) (he : E = oweFailedFrom x.effects n id why)
    (hs : S.issue = x.s.issue) : NoRead K I { s := S, effects := E, «at» := t } := by
  obtain ⟨hi, ks, hk, hn⟩ := h
  exact ⟨hs.trans hi, ks, by rw [he, oweFailedFrom_km]; exact hk, hn⟩

theorem TK.emit {T : List Task} {x : Stepping} {f : Effect} (h : TK T x) (_ : True) : TK T (emit x f).2 := h

theorem TK.mk {T : List Task} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : TK T x)
    (_ : E = x.effects) (hs : S.tasks = x.s.tasks) : TK T { s := S, effects := E, «at» := t } := hs.trans h

/-! ### The event task's frame (`UW`) and the fields a pass keeps (`FK`) -/

/-- `x` keeps `A`'s keys (`KK`), holds `T` at `j`, owes no start of `T`'s, and `T`'s round does not wait on GitHub in
it. -/
def UW (A : List Task) (j : Nat) (T : Task) (x : Stepping) : Prop :=
  KK A x ∧ x.s.tasks.getD j default = T ∧ (∀ o ∈ x.s.owed, o.task ≠ T.id) ∧ roundWaits x.s T = false

/-- `x` keeps `x0`'s tasks, owed starts, rows, pull requests and issue. -/
def FK (x0 x : Stepping) : Prop :=
  x.s.tasks = x0.s.tasks ∧ x.s.owed = x0.s.owed ∧ x.s.rows = x0.s.rows ∧ x.s.pullRequest = x0.s.pullRequest ∧
    x.s.linked = x0.s.linked ∧ x.s.issue = x0.s.issue

/-- `b` holds at `j` the task `a` holds there. -/
def TJ (j : Nat) (a b : List Task) : Prop := b.getD j default = a.getD j default

/-- Each start `b` owes is not `I`'s, or `a` owed it. -/
def OS (I : String) (a b : List Owed) : Prop := ∀ o ∈ b, o.task ≠ I ∨ o ∈ a

/-- `T`'s round waits on GitHub in `s` where it does in `s'`. -/
def RWI (T : Task) (s s' : State) : Prop := roundWaits s' T = true → roundWaits s T = true

theorem TJ.refl (j : Nat) (a : List Task) : TJ j a a := rfl

theorem TJ.put {j k : Nat} {a : List Task} {u : Task} (h : k ≠ j) : TJ j a (putTask a k u) := by
  unfold TJ putTask
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne h]

theorem OS.refl (I : String) (a : List Owed) : OS I a a := fun _ h => Or.inr h

theorem OS.append {I : String} {a : List Owed} {o : Owed} (h : o.task ≠ I) : OS I a (a ++ [o]) := by
  intro o' h'
  rcases List.mem_append.mp h' with h' | h'
  · exact Or.inr h'
  · rw [List.mem_singleton.mp h']; exact Or.inl h

/-! ### The rows of another task (the reading of `SettleAttest.lean`, which this module does not import) -/

theorem binarySearchFunc_found {α β : Type} [Inhabited α] {x : List α} {v : β} {cmp : α → β → Ordering}
    (h : (binarySearchFunc x v cmp).2 = true) :
    (binarySearchFunc x v cmp).1 < x.length ∧ cmp (x.getD (binarySearchFunc x v cmp).1 default) v = .eq := by
  revert h
  unfold binarySearchFunc
  simp only [Id.run_bind, Id.run_pure, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq, imp_self]

theorem rowOrder_eq {x y : Row}
    (h : ((compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = .eq) :
    x.task = y.task ∧ x.place = y.place ∧ x.role = y.role := by
  simp only [Ordering.then_eq_eq] at h
  exact ⟨Std.LawfulEqOrd.eq_of_compare h.1, Std.LawfulEqOrd.eq_of_compare h.2.1,
    Std.LawfulEqOrd.eq_of_compare h.2.2⟩

theorem rowOf_cons (x : Row) (rows : List Row) (task : String) (place : Int64) (role : String) :
    rowOf (x :: rows) task place role =
      if (x.task == task && x.place == place && x.role == role) = true then (x, true)
      else rowOf rows task place role := by
  unfold rowOf
  simp only [List.forIn_cons]
  split <;> rfl

/-- A rejoin's clear of the rows of task `tid`'s entered step (`clearRejoinedRound`) finds every other task's row as
before: `rejoinedRow` keeps each row's key, and it changes no row of another task. -/
theorem rowAt_map_other (rows : List Row) (tid : String) (pl : Int64) (rl : String) (id : String) (hid : id ≠ tid)
    (p : Int64) (role : String) :
    rowAt (rows.map fun row => if row.task == tid && row.place == pl && row.role == rl then rejoinedRow row else row)
      id p role = rowAt rows id p role := by
  have h : ∀ rows : List Row, rowOf (rows.map fun row =>
      if row.task == tid && row.place == pl && row.role == rl then rejoinedRow row else row) id p role =
      rowOf rows id p role := by
    intro rows
    induction rows with
    | nil => rfl
    | cons x rows ih =>
      rw [List.map_cons, rowOf_cons, rowOf_cons, ih]
      by_cases hx : (x.task == tid && x.place == pl && x.role == rl) = true
      · have hxt : x.task = tid := by simp only [Bool.and_eq_true, beq_iff_eq] at hx; exact hx.1.1
        have hne : (x.task == id) = false := by rw [hxt]; exact beq_eq_false_iff_ne.mpr (Ne.symm hid)
        simp only [hx, ↓reduceIte, rejoinedRow, hne, Bool.false_and, Bool.false_eq_true]
      · simp only [hx, Bool.false_eq_true, ↓reduceIte]
  unfold rowAt
  rw [h]

/-- `clearRejoinedRound` as a record update of the rows and the linked pull requests alone (as
`ProofsBase.clearRejoinedRound_eq`, which this module does not import). -/
theorem clearRejoinedRound_eq_ro (st : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    clearRejoinedRound st t place step =
      { st with s.rows := st.s.rows.map (fun row =>
                  if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row else row),
                s.linked := if step.role == Reviewer then withoutLinkedDecisions st.s.linked else st.s.linked } := by
  unfold clearRejoinedRound
  dsimp only [Id.run, pure, bind]
  split <;> rfl

theorem rowOf_key {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = true) :
    (rowOf rows task place role).1.task = task ∧ (rowOf rows task place role).1.place = place ∧
      (rowOf rows task place role).1.role = role := by
  induction rows with
  | nil => simp [rowOf] at h
  | cons x rows ih =>
    rw [rowOf_cons] at h ⊢
    split
    · rename_i hx
      simpa [and_assoc] using hx
    · rename_i hx
      simp only [hx, Bool.false_eq_true, ↓reduceIte] at h
      exact ih h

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

theorem rowAt_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowAt (putRow rows row) id p r = rowAt rows id p r := by
  unfold rowAt
  rw [rowOf_putRow_ne h]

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

/-! ### What a round's wait on GitHub reads -/

/-- Whether `T`'s round waits on GitHub reads the row of `T`'s review, its own pull request and the linked ones. -/
theorem roundWaits_of {s s' : State} {T : Task}
    (hr : rowAt s'.rows T.id (rolePlace T Reviewer) Reviewer = rowAt s.rows T.id (rolePlace T Reviewer) Reviewer)
    (hp : s'.pullRequest = s.pullRequest) (hl : s'.linked = s.linked) : roundWaits s' T = roundWaits s T := by
  unfold roundWaits
  dsimp only
  rw [hr, hp, hl]

/-- A round that does not wait on GitHub still does not where the linked pull requests lose their decisions
(`withoutLinkedDecisions`, a rejoin at a reviewer's step): a linked pull request with no decision holds no approval. -/
theorem roundWaits_without {s s' : State} {T : Task}
    (hr : rowAt s'.rows T.id (rolePlace T Reviewer) Reviewer = rowAt s.rows T.id (rolePlace T Reviewer) Reviewer)
    (hp : s'.pullRequest = s.pullRequest)
    (hl : s'.linked = s.linked ∨ s'.linked = withoutLinkedDecisions s.linked) (h : roundWaits s T = false) :
    roundWaits s' T = false := by
  rcases hl with hl | hl
  · rw [roundWaits_of hr hp hl]; exact h
  · have hany : withoutLinkedDecisions s.linked = s.linked ∨
        ((withoutLinkedDecisions s.linked).any fun pr =>
          pr.state == PullRequestOpen && mergesInRound pr false && roundWaitsOnMergeState pr.decision pr false) =
          false := by
      unfold withoutLinkedDecisions
      split
      · exact Or.inl rfl
      · right
        rw [List.any_eq_false]
        intro pr hpr
        obtain ⟨q, -, rfl⟩ := List.mem_map.mp hpr
        have hd : ((default : ReviewDecision).state == DecisionApproved) = false := by decide
        simp [roundWaitsOnMergeState, hd]
    rcases hany with he | hany
    · rw [roundWaits_of hr hp (hl.trans he)]; exact h
    · unfold roundWaits at h ⊢
      dsimp only at h ⊢
      rw [hr, hp, hl, hany]
      cases hrs : roundStands T <;> simp_all

theorem RWI.same {T : Task} {s s' : State} (hr : s'.rows = s.rows) (hp : s'.pullRequest = s.pullRequest)
    (hl : s'.linked = s.linked) : RWI T s s' := fun h => by rwa [roundWaits_of (by rw [hr]) hp hl] at h

theorem RWI.putRow' {T : Task} {s s' : State} {r : Row} (hr : s'.rows = putRow s.rows r)
    (hp : s'.pullRequest = s.pullRequest) (hl : s'.linked = s.linked) (h : r.task ≠ T.id) : RWI T s s' := fun hw => by
  rwa [roundWaits_of (by rw [hr, rowAt_putRow_ne h]) hp hl] at hw

/-- A linked pull request of the round (`mergesInRound`, as `roundWaits` reads them) whose decision
`withoutLinkedDecisions` cleared waits on no merge state. -/
theorem withoutLinked_any (linked : List PullRequest) :
    ((withoutLinkedDecisions linked).any fun pr =>
        pr.state == PullRequestOpen && mergesInRound pr false && roundWaitsOnMergeState pr.decision pr false) = true →
      (linked.any fun pr =>
        pr.state == PullRequestOpen && mergesInRound pr false && roundWaitsOnMergeState pr.decision pr false) = true := by
  unfold withoutLinkedDecisions
  split
  · exact id
  · intro h
    exfalso
    have hd : ((default : ReviewDecision).state == DecisionApproved) = false := by decide
    simp only [List.any_map, List.any_eq_true, Function.comp_apply, Bool.and_eq_true] at h
    obtain ⟨pr, -, -, h2⟩ := h
    simp only [roundWaitsOnMergeState, hd, Bool.and_false, Bool.false_and, Bool.false_eq_true] at h2

theorem RWI.linked' {T : Task} {s s' : State} (hr : s'.rows = s.rows) (hp : s'.pullRequest = s.pullRequest)
    (hl : s'.linked = withoutLinkedDecisions s.linked) : RWI T s s' := by
  intro hw
  unfold roundWaits at hw ⊢
  dsimp only at hw ⊢
  rw [hr, hp, hl] at hw
  simp only [Bool.and_eq_true, Bool.or_eq_true] at hw ⊢
  obtain ⟨h1, h2⟩ := hw
  refine ⟨h1, ?_⟩
  rcases h2 with (h2 | h2) | h2
  · exact Or.inl (Or.inl h2)
  · exact Or.inl (Or.inr h2)
  · exact Or.inr ⟨h2.1, withoutLinked_any _ h2.2⟩

/-- The merger's told status is not read by a round's wait on GitHub. -/
theorem roundWaits_told (s : State) (T : Task) (v : String) :
    roundWaits { s with pullRequest := { s.pullRequest with mergerTold := v } } T = roundWaits s T := rfl

theorem RWI.told {T : Task} {s s' : State} {v : String} (hr : s'.rows = s.rows)
    (hp : s'.pullRequest = { s.pullRequest with mergerTold := v }) (hl : s'.linked = s.linked) : RWI T s s' := by
  intro hw
  rw [roundWaits_of (s := { s with pullRequest := { s.pullRequest with mergerTold := v } }) (by rw [hr]) hp hl,
    roundWaits_told] at hw
  exact hw

/-! ### The frames' steps -/

theorem UW.kk {A : List Task} {j : Nat} {T : Task} {x : Stepping} (h : UW A j T x) : KK A x := h.1

theorem UW.emit {A : List Task} {j : Nat} {T : Task} {x : Stepping} {f : Effect} (h : UW A j T x) (_ : True) :
    UW A j T (emit x f).2 := h

theorem UW.of_rwi {T : Task} {s s' : State} (h : roundWaits s T = false) (hr : RWI T s s') :
    roundWaits s' T = false := by
  cases e : roundWaits s' T
  · rfl
  · have := hr e
    rw [h] at this
    exact absurd this (by decide)

theorem UW.mk {A : List Task} {j : Nat} {T : Task} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time}
    (h : UW A j T x) (_ : E = x.effects) (hs : KeysKept x.s.tasks S.tasks) (hj : TJ j x.s.tasks S.tasks)
    (ho : OS T.id x.s.owed S.owed) (hr : RWI T x.s S) : UW A j T { s := S, effects := E, «at» := t } :=
  ⟨KeysKept.trans h.1 hs, Eq.trans hj h.2.1, fun o hoS => (ho o hoS).elim (fun e => e) (h.2.2.1 o),
    UW.of_rwi h.2.2.2 hr⟩

theorem UW.mkF {A : List Task} {j : Nat} {T : Task} {x : Stepping} {S : State} {E : List Effect} {t : Core.Time}
    {n : Nat} {id : String} {why : FailedInput} (h : UW A j T x) (_ : E = oweFailedFrom x.effects n id why)
    (hs : KeysKept x.s.tasks S.tasks) (hj : TJ j x.s.tasks S.tasks) (ho : OS T.id x.s.owed S.owed)
    (hr : RWI T x.s S) : UW A j T { s := S, effects := E, «at» := t } :=
  ⟨KeysKept.trans h.1 hs, Eq.trans hj h.2.1, fun o hoS => (ho o hoS).elim (fun e => e) (h.2.2.1 o),
    UW.of_rwi h.2.2.2 hr⟩

theorem FK.refl (x : Stepping) : FK x x := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem FK.emit {x0 x : Stepping} {f : Effect} (h : FK x0 x) (_ : True) : FK x0 (emit x f).2 := h

theorem FK.mk {x0 x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : FK x0 x) (_ : E = x.effects)
    (h1 : S.tasks = x.s.tasks) (h2 : S.owed = x.s.owed) (h3 : S.rows = x.s.rows)
    (h4 : S.pullRequest = x.s.pullRequest) (h5 : S.linked = x.s.linked) (h6 : S.issue = x.s.issue) :
    FK x0 { s := S, effects := E, «at» := t } :=
  ⟨h1.trans h.1, h2.trans h.2.1, h3.trans h.2.2.1, h4.trans h.2.2.2.1, h5.trans h.2.2.2.2.1, h6.trans h.2.2.2.2.2⟩

theorem KK.lt {A : List Task} {x : Stepping} {i : Nat} (hi : i < x.s.tasks.length) (h : KK A x) : i < A.length := by
  rw [← h.1]
  exact hi

/-- The task at an index of `A` that is not `I`'s, read in a stepping that keeps `A`'s keys. -/
theorem ne_index {A : List Task} {x : Stepping} {ti : Nat} {I : String} (hK : KK A x)
    (hid : (A.getD ti default).id ≠ I) : (x.s.tasks.getD ti default).id ≠ I := by
  rw [(KeysKept.getD hK ti).1]
  exact hid

/-- A fresh read of a view's id is that view's id. -/
theorem ne_fresh {A : List Task} {x : Stepping} {t : Task} {I : String} (hK : KK A x) (hv : VA A t) (hb : t.id ≠ I) :
    (x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default).id ≠ I := by
  rw [taskIndex_ids hK.ids, (KeysKept.getD hK _).1]
  have := congrArg Prod.fst hv
  simp only [key] at this
  rw [← this]
  exact hb

/-- A view that is not `I`'s is written where its id finds it, not at `I`'s task's index. -/
theorem idx_ne {A : List Task} {x : Stepping} {t : Task} {j : Nat} {I : String} (hK : KK A x)
    (hAj : (A.getD j default).id = I) (hv : VA A t) (hb : t.id ≠ I) : (taskIndex x.s.tasks t.id).1 ≠ j := by
  rw [taskIndex_ids hK.ids]
  intro he
  have := congrArg Prod.fst hv
  simp only [key] at this
  rw [he, hAj] at this
  exact hb this

theorem ne_of_id {A : List Task} {ti j : Nat} {I : String} (hAj : (A.getD j default).id = I)
    (hid : (A.getD ti default).id ≠ I) : ti ≠ j := by
  rintro rfl
  exact hid hAj

theorem ne_entered {s : State} {t : Task} {step : LineStep} {I : String} (hb : t.id ≠ I) :
    (enteredRow s t step).1.task ≠ I := by
  rw [enteredRow_task]
  exact hb

theorem ne_rowOf {rows : List Row} {id : String} {p : Int64} {r : String} {b1 b2 : Bool} {I : String}
    (h : ((rowOf rows id p r).2 && b1 && b2) = true) (hb : id ≠ I) : (rowOf rows id p r).1.task ≠ I := by
  simp only [Bool.and_eq_true] at h
  rw [(rowOf_key h.1.1).1]
  exact hb

/-! ### The walk -/

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of a family (`KK`, `NR`, `NoRead`, `TK`, `UW`, `FK`), or of `OnP`, `OnStep`, `OnStepM`, `OptOn` or
`OptOnStep` of one, by the head of the term the goal names, with the lemma `KK.f`, `NR.f`, `NoRead.f` or `TK.f` for
each function `f` of the copy; or one side goal the walk leaves: a view (`VA`), the key of a task written back, a bound
or the distinct ids. -/
elab "ro_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  let env ← getEnv
  let tryAll (tacs : Array (TSyntax `tactic)) (what : MessageData) : TacticM Unit := do
    for tac in tacs do
      let saved ← saveState
      try
        withoutRecover (evalTactic tac)
        return
      catch _ =>
        saved.restore
    throwError "ro_step: no closer for {what}"
  -- Side goals: a bound or the distinct ids, by assumption; a kind that is not the round effect's, by `decide`.
  if tgt.isAppOf ``LT.lt || tgt.isAppOf ``List.Nodup then
    evalTactic (← `(tactic| first | assumption | (apply KK.lt <;> assumption)))
    return
  if tgt.isAppOf ``Ne then
    let ty ← whnfR (tgt.getArg! 0)
    if ty.isConstOf ``Nat then
      tryAll #[← `(tactic| assumption), ← `(tactic| apply idx_ne (A := A)),
        ← `(tactic| apply ne_of_id (A := A))] m!"{tgt}"
    else
      tryAll #[← `(tactic| assumption), ← `(tactic| dsimp only), ← `(tactic| apply ne_entered),
        ← `(tactic| apply ne_rowOf), ← `(tactic| apply ne_fresh (A := A)),
        ← `(tactic| apply ne_index (A := A)), ← `(tactic| decide)] m!"{tgt}"
    return
  -- A view: read through the task written (`VA.congr`), fresh (`VA.fresh`), at an index (`VA.index`), or handed.
  if tgt.isAppOf ``Workflow.RoundObligation.VA then
    let v := tgt.appArg!.consumeMData
    if v.isFVar then
      evalTactic (← `(tactic| assumption))
      return
    if v.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    let hd := v.getAppFn.constName?
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    let mut tacs : Array (TSyntax `tactic) := #[
      ← `(tactic| assumption),
      ← `(tactic| refine VA.fresh ?_),
      ← `(tactic| refine VA.index ?_ (by assumption) (by first | assumption | (apply KK.lt <;> assumption))),
      ← `(tactic| (with_reducible refine VA.congr (VA.fresh ?_) rfl rfl)),
      ← `(tactic| (with_reducible refine VA.congr (VA.index ?_ (by assumption)
        (by first | assumption | (apply KK.lt <;> assumption))) rfl rfl))]
    for ldecl in (← getLCtx) do
      if ldecl.isImplementationDetail then continue
      let ty := (← instantiateMVars ldecl.type).consumeMData
      if ty.isAppOf ``Workflow.RoundObligation.VA then
        let h ← Term.exprToSyntax (mkFVar ldecl.fvarId)
        tacs := tacs.push (← `(tactic| (with_reducible exact VA.congr $h rfl rfl)))
    tryAll tacs m!"{v}"
    return
  -- The tasks a record update writes: the same, or one task written back with its key.
  if tgt.isAppOf ``Workflow.RoundObligation.KeysKept then
    let b ← whnfR tgt.appArg!.consumeMData
    if b.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine KeysKept.put ?_))
    else
      evalTactic (← `(tactic| exact KeysKept.refl _))
    return
  -- The event task's frame: its task kept where another is written, a start owed that is not its own, the rows,
  -- pull requests and linked pull requests its round's wait reads.
  if tgt.isAppOf ``Workflow.RoundObligation.TJ then
    let b ← whnfR tgt.appArg!.consumeMData
    if b.isAppOf ``Workflow.putTask then
      evalTactic (← `(tactic| refine TJ.put ?_))
    else
      evalTactic (← `(tactic| exact TJ.refl _ _))
    return
  if tgt.isAppOf ``Workflow.RoundObligation.OS then
    let b ← whnfR tgt.appArg!.consumeMData
    if b.isAppOf ``HAppend.hAppend || b.isAppOf ``Append.append || b.isAppOf ``List.append then
      evalTactic (← `(tactic| refine OS.append ?_))
    else
      evalTactic (← `(tactic| exact OS.refl _ _))
    return
  if tgt.isAppOf ``Workflow.RoundObligation.RWI then
    tryAll #[← `(tactic| exact RWI.same rfl rfl rfl), ← `(tactic| refine RWI.putRow' rfl rfl rfl ?_),
      ← `(tactic| exact RWI.linked' rfl rfl rfl), ← `(tactic| exact RWI.told rfl rfl rfl)] m!"{tgt}"
    return
  -- The key of a task written back: the same task, read through the functions that write no task, a hypothesis, or a
  -- view written where its id finds it (`key_at`).
  if tgt.isAppOf ``Eq then
    let lhs := (tgt.getArg! 1).consumeMData
    if lhs.isAppOf ``Workflow.RoundObligation.key then
      tryAll #[← `(tactic| rfl), ← `(tactic| (split <;> rfl)),
        ← `(tactic| (simp only [forgetRunningAgent_tasks, mootOwed_tasks]; done)),
        ← `(tactic| (simp only [forgetRunningAgent_tasks, mootOwed_tasks] <;> first | rfl | (split <;> rfl))),
        ← `(tactic| assumption), ← `(tactic| (split <;> assumption)), ← `(tactic| apply key_at (A := A)),
        ← `(tactic| apply key_at), ← `(tactic| (split <;> apply key_at (A := A))),
        ← `(tactic| (split <;> apply key_at))] m!"{tgt}"
      return
    evalTactic (← `(tactic| assumption))
    return
  unless tgt.isApp do throwError "ro_step: no step for the goal {tgt}"
  let head := tgt.getAppFn.constName?
  let kind : Nat :=
    if head == some ``Workflow.RoundObligation.OnP then 1
    else if head == some ``Workflow.RoundObligation.OnStep then 2
    else if head == some ``Workflow.RoundObligation.OnStepM then 3
    else if head == some ``Workflow.RoundObligation.OptOn then 4
    else if head == some ``Workflow.RoundObligation.OptOnStep then 5
    else 0
  let Q := if kind == 0 then tgt.appFn! else tgt.getArg! 0
  let some fam := Q.getAppFn.constName? | throwError "ro_step: no family for {Q}"
  unless fam == ``Workflow.RoundObligation.KK || fam == ``Workflow.RoundObligation.NR ||
      fam == ``Workflow.RoundObligation.TK || fam == ``Workflow.RoundObligation.UW ||
      fam == ``Workflow.RoundObligation.FK || fam == ``Workflow.RoundObligation.NoRead do
    throwError "ro_step: no family {fam}"
  let qs ← Term.exprToSyntax Q
  let lemmaOf (c : Name) : Ident := mkIdent (Name.str fam c.componentsRev.head!.toString)
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| first | assumption | exact FK.refl _ | (apply UW.kk; assumption)))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if kind == 4 then
    evalTactic (← `(tactic| first | exact optOn_none | apply optOn_forIn))
    return
  if kind == 3 then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply onStepM_done_var; assumption) | apply onStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply onStepM_yield_var; assumption) | apply onStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if kind == 5 then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optOnStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optOnStep_yield_none | apply optOnStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let t ← (match n with
    | some ``ite =>
      if fam == ``Workflow.RoundObligation.UW then
        if kind == 0 then `(tactic| first | refine on_ite' (Q := $qs) ?_ ?_ | split)
        else if kind == 1 then `(tactic| first | refine onP_ite' (Q := $qs) ?_ ?_ | split)
        else if kind == 2 then `(tactic| first | refine onStep_ite' (Q := $qs) ?_ ?_ | split)
        else `(tactic| split)
      else if kind == 0 then `(tactic| first | refine on_ite (Q := $qs) ?_ ?_ | split)
      else if kind == 1 then `(tactic| first | refine onP_ite (Q := $qs) ?_ ?_ | split)
      else if kind == 2 then `(tactic| first | refine onStep_ite (Q := $qs) ?_ ?_ | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        let bound := (x.getArg! 2).consumeMData
        let plain := bound.isConstOf ``Workflow.Stepping
        let pairSt := bound.isAppOfArity ``Prod 2 && (bound.getArg! 0).isConstOf ``Workflow.Stepping
        let early := bound.isAppOfArity ``Prod 2 && (bound.getArg! 0).isAppOf ``Option
        if kind == 1 then
          if plain then `(tactic| refine onP_bind (Q := $qs) ?_ ?_)
          else if early then `(tactic| refine onP_bind_early (Q := $qs) ?_ ?_)
          else `(tactic| refine onP_bind_data (Q := $qs) ?_)
        else if kind == 2 then
          if plain then `(tactic| refine onStep_bind (Q := $qs) ?_ ?_)
          else `(tactic| refine onStep_bind_data (Q := $qs) ?_)
        else if plain then `(tactic| refine on_bind (Q := $qs) ?_ ?_)
        else if pairSt then `(tactic| refine on_bind_fst (Q := $qs) ?_ ?_)
        else `(tactic| refine on_bind_data (Q := $qs) ?_)
      else if c == ``ForIn.forIn then
        `(tactic| first | refine on_forIn (Q := $qs) ?_ ?_ | refine on_forIn_range (Q := $qs) ?_ ?_)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| refine on_forIn_fst (Q := $qs) ?_ ?_)
      else if c == ``Id.run then
        if kind == 1 then `(tactic| refine onP_run (Q := $qs) ?_) else `(tactic| refine on_run (Q := $qs) ?_)
      else if c == ``Pure.pure then
        if kind == 2 then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| refine onStep_yield (Q := $qs) ?_)
          | _ => `(tactic| refine onStep_done (Q := $qs) ?_)
        else if kind == 1 then
          if x.appArg!.isFVar then `(tactic| (apply optOn_some <;> assumption))
          else `(tactic| refine onP_pure (Q := $qs) ?_)
        else `(tactic| refine on_pure (Q := $qs) ?_)
      else if c == ``Prod.mk then `(tactic| refine onP_mk (Q := $qs) ?_)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit =>
          let l := lemmaOf ``Workflow.emit
          if fam == ``Workflow.RoundObligation.NR then
            `(tactic| (refine $l ?_ ?_; rotate_left; ((try dsimp only); decide)))
          else if fam == ``Workflow.RoundObligation.NoRead then
            `(tactic| (refine $l ?_ ?_; rotate_left; ((try dsimp only [Workflow.roundEffect]); decide)))
          else `(tactic| (refine $l ?_ True.intro))
        | some c' =>
          let l := lemmaOf c'
          `(tactic| (show OnP $qs _; apply $l))
        | none => throwError "ro_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        let E := (x.getArg! 1).consumeMData
        let failed := E.isAppOf ``Workflow.oweFailedFrom
        let l := if failed then mkIdent (Name.str fam "mkF") else lemmaOf ``Workflow.Stepping.mk
        if fam == ``Workflow.RoundObligation.KK then `(tactic| refine $l ?_ rfl ?_)
        else if fam == ``Workflow.RoundObligation.UW then `(tactic| refine $l ?_ rfl ?_ ?_ ?_ ?_)
        else if fam == ``Workflow.RoundObligation.FK then `(tactic| refine $l ?_ rfl rfl rfl rfl rfl rfl rfl)
        else `(tactic| refine $l ?_ rfl rfl)
      else if c == ``Workflow.owe then
        let l := lemmaOf ``Workflow.owe
        if fam == ``Workflow.RoundObligation.NR || fam == ``Workflow.RoundObligation.NoRead then
          `(tactic| refine $l (by decide) ?_)
        else `(tactic| apply $l)
      else do
        let l := lemmaOf c
        `(tactic| apply $l)
    | none => throwError "ro_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions that write no task -/

theorem TK.mootOwed {T : List Task} {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : TK T x) :
    TK T (mootOwed x m by_) := by
  ro_unfold [Workflow.mootOwed]
  repeat' ro_step

theorem TK.forgetRunningAgent {T : List Task} {x : Stepping} {task : String} (h : TK T x) :
    TK T (forgetRunningAgent x task) := by
  ro_unfold [Workflow.forgetRunningAgent]
  repeat' ro_step

theorem mootOwed_tasks (x : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed x m by_).s.tasks = x.s.tasks := TK.mootOwed (T := x.s.tasks) rfl

theorem forgetRunningAgent_tasks (x : Stepping) (task : String) :
    (forgetRunningAgent x task).s.tasks = x.s.tasks := TK.forgetRunningAgent (T := x.s.tasks) rfl

/-- A predicate every pass of a loop keeps holds of what the loop hands back. -/
theorem forIn_invariant {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : β → Prop)
    (h0 : P init) (hs : ∀ a b, P b → P (Id.run (f a b)).value) : P (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hs a init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih y h1
    | done y => exact h1

/-- `setAgentWaitFailure` changes only the agent waits. -/
theorem setAgentWaitFailure_eq (q : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    ∃ ws, setAgentWaitFailure q ep f = { q with s.agentWaiters := ws } := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have key : r.1 = none ∨ ∃ ws, r.1 = some { q with s.agentWaiters := ws } := by
    rw [← hr]
    refine forIn_invariant _ _ _ (fun r : Option Stepping × Nat => r.1 = none ∨
      ∃ ws, r.1 = some { q with s.agentWaiters := ws }) (Or.inl rfl) ?_
    intro w b _
    split
    · exact Or.inr ⟨_, rfl⟩
    · exact Or.inl rfl
  rcases key with h | ⟨ws, h⟩
  · refine ⟨q.s.agentWaiters, ?_⟩
    simp only [Id.run] at h ⊢
    rw [h]
    rfl
  · refine ⟨ws, ?_⟩
    simp only [Id.run] at h ⊢
    rw [h]
    rfl


/-! ### `NR`: no function of the step but `openRound` asks a round effect, and none writes the issue -/

section NRWalk

variable {K : List KM} {I : String}

theorem NR.tellEnded {x : Stepping} {n : Notice} (h : NR K I x) : NR K I (tellEnded x n) := by
  ro_unfold [Workflow.tellEnded]
  repeat' ro_step

theorem NR.owe {x : Stepping} {kind : EffectKind} {o : Owe} (hk : kind ≠ EffectOpen) (h : NR K I x) :
    NR K I (owe x kind o) := by
  ro_unfold [Workflow.owe]
  refine NR.mk (NR.emit (NR.emit h ?_) (by dsimp only; decide)) rfl rfl
  exact fun hc => hk hc.1

theorem NR.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : NR K I x) :
    NR K I (mootOwed x m by_) := by
  ro_unfold [Workflow.mootOwed]
  repeat' ro_step

theorem NR.leftFrom {x : Stepping} {t : Task} {place : Int64} (h : NR K I x) : NR K I (leftFrom x t place) := by
  ro_unfold [Workflow.leftFrom]
  repeat' ro_step

theorem NR.forgetRunningAgent {x : Stepping} {task : String} (h : NR K I x) : NR K I (forgetRunningAgent x task) := by
  ro_unfold [Workflow.forgetRunningAgent]
  repeat' ro_step

theorem NR.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : NR K I x) :
    NR K I (rememberRunningAgent x t step claim) := by
  ro_unfold [Workflow.rememberRunningAgent]
  repeat' ro_step

theorem NR.rememberHeldRetroAgent {x : Stepping} {task : String} (h : NR K I x) :
    NR K I (rememberHeldRetroAgent x task) := by
  ro_unfold [Workflow.rememberHeldRetroAgent]
  repeat' ro_step

theorem NR.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : NR K I x) :
    NR K I (setAgentWaitFailure x episode failed) := by
  obtain ⟨ws, e⟩ := setAgentWaitFailure_eq x episode failed
  rw [e]
  exact NR.mk h rfl rfl

theorem NR.removeAgentWait {x : Stepping} {i : Nat} (h : NR K I x) : NR K I (removeAgentWait x i) := by
  ro_unfold [Workflow.removeAgentWait]
  repeat' ro_step

theorem NR.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : NR K I x) :
    NR K I (mootAgentWait x i by_) := by
  ro_unfold [Workflow.mootAgentWait]
  repeat' ro_step

theorem NR.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : NR K I x) :
    NR K I (mootAgentTask x task by_) := by
  ro_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' ro_step

theorem NR.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : NR K I x) :
    NR K I (waitAgent x t step start since) := by
  ro_unfold [Workflow.waitAgent]
  repeat' ro_step

theorem NR.tellInputHead {x : Stepping} {input source verdict head : String} (h : NR K I x) :
    NR K I (tellInputHead x input source verdict head) := by
  ro_unfold [Workflow.tellInputHead]
  repeat' ro_step

theorem NR.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : NR K I x) :
    NR K I (queueAttestationRead x s' t) := by
  ro_unfold [Workflow.queueAttestationRead]
  repeat' ro_step

theorem NR.waitAttestation {x : Stepping} {ti : Nat} (h : NR K I x) : NR K I (waitAttestation x ti) := by
  ro_unfold [Workflow.waitAttestation]
  repeat' ro_step

theorem NR.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : NR K I x) :
    NR K I (holdRetro x ti t hold n) := by
  ro_unfold [Workflow.holdRetro]
  repeat' ro_step

theorem NR.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : NR K I x) : NR K I (awaitChildren x ti t mb c reason n) := by
  ro_unfold [Workflow.awaitChildren]
  repeat' ro_step

theorem NR.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : NR K I x) : OnP (NR K I) (holdsStart x t mb c reason n) := by
  ro_unfold [Workflow.holdsStart]
  repeat' ro_step

theorem NR.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : NR K I x) :
    NR K I (takeMerge x t step claim n) := by
  ro_unfold [Workflow.takeMerge]
  repeat' ro_step

theorem NR.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : NR K I x) :
    NR K I (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ro_unfold [Workflow.enterReady]
  repeat' ro_step

theorem NR.holdRerun {x : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : NR K I x) :
    NR K I (holdRerun x view step claim reason) := by
  ro_unfold [Workflow.holdRerun]
  repeat' ro_step

theorem NR.rerunStart {x : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : NR K I x) :
    NR K I (rerunStart x view step claim reason) := by
  ro_unfold [Workflow.rerunStart]
  repeat' ro_step

theorem NR.oweRerun {x : Stepping} {ti : Nat} {why : String} (h : NR K I x) : NR K I (oweRerun x ti why) := by
  ro_unfold [Workflow.oweRerun]
  repeat' ro_step

theorem NR.tellMerger {x : Stepping} {ti : Nat} (h : NR K I x) : NR K I (tellMerger x ti) := by
  ro_unfold [Workflow.tellMerger]
  repeat' ro_step

theorem NR.afterEntry {x : Stepping} {t : Task} {step : LineStep} (h : NR K I x) : NR K I (afterEntry x t step) := by
  ro_unfold [Workflow.afterEntry]
  repeat' ro_step

theorem NR.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : NR K I x) : NR K I (enter x t movedBack carried reason ended) := by
  ro_unfold [Workflow.enter]
  repeat' ro_step

theorem NR.finishPass {x : Stepping} (h : NR K I x) : NR K I (finishPass x) := by
  ro_unfold [Workflow.finishPass]
  repeat' ro_step

theorem NR.finishRounds : ∀ {n : Nat} {x : Stepping}, NR K I x → NR K I (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact NR.finishPass h
    · exact NR.finishRounds (NR.finishPass h)

theorem NR.finishAttested {x : Stepping} (h : NR K I x) : NR K I (finishAttested x) := NR.finishRounds h

theorem NR.mergeAttested {x : Stepping} {ti : Nat} (h : NR K I x) : OnP (NR K I) (mergeAttested x ti) := by
  ro_unfold [Workflow.mergeAttested]
  repeat' ro_step

theorem NR.passAttested {x : Stepping} {ti : Nat} (h : NR K I x) : OnP (NR K I) (passAttested x ti) := by
  ro_unfold [Workflow.passAttested]
  repeat' ro_step

/-- A move on, whatever approval it binds (`EffectBindApproval`, since c2101c3a), asks no round's open. -/
theorem NR.moveOnWithApproval {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} {hd : String}
    {pl : Int64} (h : NR K I x) : NR K I (moveOnWithApproval x ti c n w hd pl) := by
  ro_unfold [Workflow.moveOnWithApproval]
  repeat' ro_step

theorem NR.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : NR K I x) :
    NR K I (moveOn x ti c n w) :=
  NR.moveOnWithApproval (hd := "") (pl := 0) h

theorem NR.returnInput {x : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : NR K I x) : NR K I (returnInput x id place why c) := by
  ro_unfold [Workflow.returnInput]
  repeat' ro_step

theorem NR.returnInputs {x : Stepping} {ids : List String} {base : FailedInput} {c : Handoff} (h : NR K I x) :
    NR K I (returnInputs x ids base c) := by
  ro_unfold [Workflow.returnInputs]
  repeat' ro_step

theorem NR.returnAttested {x : Stepping} {ti : Nat} {c : Handoff} {reason : String} (h : NR K I x) :
    OnP (NR K I) (returnAttested x ti c reason) := by
  ro_unfold [Workflow.returnAttested]
  repeat' ro_step

theorem NR.returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : NR K I x) : NR K I (returnWork x ti rt c reason n w) := by
  ro_unfold [Workflow.returnWork]
  repeat' ro_step

theorem NR.clearReruns {x : Stepping} {ti : Nat} (h : NR K I x) : NR K I (clearReruns x ti) := by
  ro_unfold [Workflow.clearReruns]
  repeat' ro_step

theorem NR.rerunPassed {x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : NR K I x) :
    NR K I (rerunPassed x ti place w) := by
  ro_unfold [Workflow.rerunPassed]
  repeat' ro_step

theorem NR.tellReviewerOnce {x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : NR K I x) : NR K I (tellReviewerOnce x t row other kind prompt words) := by
  cases prompt
  all_goals ro_unfold [Workflow.tellReviewerOnce, Bool.false_eq_true, eq_self_iff_true, ite_true, ite_false]
  all_goals repeat' ro_step

theorem NR.tellClarification {x : Stepping} {t : Task} {row : Row} {inputs : List String} (h : NR K I x) :
    NR K I (tellClarification x t row inputs) := by
  ro_unfold [Workflow.tellClarification]
  repeat' ro_step

theorem NR.tellRejection {x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : NR K I x) :
    NR K I (tellRejection x t row other by_) := by
  ro_unfold [Workflow.tellRejection]
  repeat' ro_step

theorem NR.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : NR K I x) :
    OnP (NR K I) (rejectedAttestation x t row) := by
  ro_unfold [Workflow.rejectedAttestation]
  repeat' ro_step

theorem NR.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : NR K I x) :
    OnP (NR K I) (approveAttestation x t row) := by
  ro_unfold [Workflow.approveAttestation]
  repeat' ro_step

theorem NR.tellStuckMergeState {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : NR K I x) :
    NR K I (tellStuckMergeState x t row r by_) := by
  ro_unfold [Workflow.tellStuckMergeState]
  repeat' ro_step

theorem NR.stuckRound {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : NR K I x) :
    NR K I (stuckRound x t row r by_) := by
  ro_unfold [Workflow.stuckRound]
  repeat' ro_step

theorem NR.tellStuck {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : NR K I x) :
    NR K I (tellStuck x t row r by_) := by
  ro_unfold [Workflow.tellStuck]
  repeat' ro_step

theorem NR.withdrawAgentWaits {x : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal} (h : NR K I x) :
    NR K I (withdrawAgentWaits x which by_) := by
  ro_unfold [Workflow.withdrawAgentWaits]
  repeat' ro_step

theorem NR.supersedeReruns {x : Stepping} {t : Task} (h : NR K I x) : NR K I (supersedeReruns x t) := by
  ro_unfold [Workflow.supersedeReruns]
  repeat' ro_step

theorem NR.rerunAgain {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : NR K I x) : NR K I (rerunAgain x ti why stale newCommit) := by
  ro_unfold [Workflow.rerunAgain]
  repeat' ro_step

theorem NR.resetApproval {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : NR K I x) : NR K I (resetApproval x ti why stale newCommit) := by
  ro_unfold [Workflow.resetApproval]
  repeat' ro_step

theorem NR.resetOn {x : Stepping} {ti : Nat} {e : OwnEvent} (h : NR K I x) : NR K I (resetOn x ti e) := by
  ro_unfold [Workflow.resetOn]
  repeat' ro_step

theorem NR.startApproval {x : Stepping} {d : ReviewDecision} {rv : Review} (h : NR K I x) :
    NR K I (startApproval x d rv) := by
  ro_unfold [Workflow.startApproval]
  repeat' ro_step

theorem NR.decideEach {x : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : NR K I x) : NR K I (decideEach x t rv d own li linked entry) := by
  ro_unfold [Workflow.decideEach]
  repeat' ro_step

theorem NR.reviewOn {x : Stepping} {ti : Nat} {rv : Review} (h : NR K I x) : NR K I (reviewOn x ti rv) := by
  ro_unfold [Workflow.reviewOn]
  repeat' ro_step

theorem NR.carryLegacyApproval {x : Stepping} {ti : Nat} {from_ : String} (h : NR K I x) :
    NR K I (carryLegacyApproval x ti from_) := by
  ro_unfold [Workflow.carryLegacyApproval]
  repeat' ro_step

theorem NR.changeOn {x : Stepping} {ti : Nat} {p : PullRequestEvent} (h : NR K I x) : NR K I (changeOn x ti p) := by
  ro_unfold [Workflow.changeOn]
  repeat' ro_step

theorem NR.endRound {x : Stepping} {ti : Nat} (h : NR K I x) : NR K I (endRound x ti) := by
  ro_unfold [Workflow.endRound]
  repeat' ro_step

/-- `clearRound` writes the task's `round` alone (`clearRound_snd`); since c2101c3a it hands back the episode it
answered beside the stepping, which this reads. -/
theorem NR.clearRound {x : Stepping} {ti : Nat} (h : NR K I x) : NR K I (clearRound x ti).2 := by
  rw [clearRound_snd]
  split
  · exact h
  · exact NR.mk h rfl rfl

end NRWalk

/-! ### `NoRead`: no function a round's settle calls asks a read of GitHub's merge state

No function of the round asks `read_merge_state` since CoreDeletions-2's 4acf7572. These are the functions `settleRound`
calls, and `endRound`: none of them asks one (`roundAfter_asks_no_read`). -/

section NoReadWalk

variable {K : List KM} {I : String}

theorem NoRead.tellEnded {x : Stepping} {n : Notice} (h : NoRead K I x) : NoRead K I (tellEnded x n) := by
  ro_unfold [Workflow.tellEnded]
  repeat' ro_step

theorem NoRead.owe {x : Stepping} {kind : EffectKind} {o : Owe} (hk : kind ≠ EffectReadMergeState)
    (h : NoRead K I x) : NoRead K I (owe x kind o) := by
  ro_unfold [Workflow.owe]
  refine NoRead.mk (NoRead.emit (NoRead.emit h hk) (by dsimp only; decide)) rfl rfl

theorem NoRead.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : NoRead K I x) :
    NoRead K I (mootOwed x m by_) := by
  ro_unfold [Workflow.mootOwed]
  repeat' ro_step

theorem NoRead.leftFrom {x : Stepping} {t : Task} {place : Int64} (h : NoRead K I x) :
    NoRead K I (leftFrom x t place) := by
  ro_unfold [Workflow.leftFrom]
  repeat' ro_step

theorem NoRead.forgetRunningAgent {x : Stepping} {task : String} (h : NoRead K I x) :
    NoRead K I (forgetRunningAgent x task) := by
  ro_unfold [Workflow.forgetRunningAgent]
  repeat' ro_step

theorem NoRead.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : NoRead K I x) : NoRead K I (rememberRunningAgent x t step claim) := by
  ro_unfold [Workflow.rememberRunningAgent]
  repeat' ro_step

theorem NoRead.rememberHeldRetroAgent {x : Stepping} {task : String} (h : NoRead K I x) :
    NoRead K I (rememberHeldRetroAgent x task) := by
  ro_unfold [Workflow.rememberHeldRetroAgent]
  repeat' ro_step

theorem NoRead.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : NoRead K I x) : NoRead K I (setAgentWaitFailure x episode failed) := by
  obtain ⟨ws, e⟩ := setAgentWaitFailure_eq x episode failed
  rw [e]
  exact NoRead.mk h rfl rfl

theorem NoRead.removeAgentWait {x : Stepping} {i : Nat} (h : NoRead K I x) : NoRead K I (removeAgentWait x i) := by
  ro_unfold [Workflow.removeAgentWait]
  repeat' ro_step

theorem NoRead.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : NoRead K I x) :
    NoRead K I (mootAgentWait x i by_) := by
  ro_unfold [Workflow.mootAgentWait]
  repeat' ro_step

theorem NoRead.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : NoRead K I x) :
    NoRead K I (mootAgentTask x task by_) := by
  ro_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' ro_step

theorem NoRead.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : NoRead K I x) : NoRead K I (waitAgent x t step start since) := by
  ro_unfold [Workflow.waitAgent]
  repeat' ro_step

theorem NoRead.tellInputHead {x : Stepping} {input source verdict head : String} (h : NoRead K I x) :
    NoRead K I (tellInputHead x input source verdict head) := by
  ro_unfold [Workflow.tellInputHead]
  repeat' ro_step

theorem NoRead.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : NoRead K I x) :
    NoRead K I (queueAttestationRead x s' t) := by
  ro_unfold [Workflow.queueAttestationRead]
  repeat' ro_step

theorem NoRead.waitAttestation {x : Stepping} {ti : Nat} (h : NoRead K I x) : NoRead K I (waitAttestation x ti) := by
  ro_unfold [Workflow.waitAttestation]
  repeat' ro_step

theorem NoRead.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : NoRead K I x) :
    NoRead K I (holdRetro x ti t hold n) := by
  ro_unfold [Workflow.holdRetro]
  repeat' ro_step

theorem NoRead.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : NoRead K I x) : NoRead K I (awaitChildren x ti t mb c reason n) := by
  ro_unfold [Workflow.awaitChildren]
  repeat' ro_step

theorem NoRead.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : NoRead K I x) : OnP (NoRead K I) (holdsStart x t mb c reason n) := by
  ro_unfold [Workflow.holdsStart]
  repeat' ro_step

theorem NoRead.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : NoRead K I x) : NoRead K I (takeMerge x t step claim n) := by
  ro_unfold [Workflow.takeMerge]
  repeat' ro_step

theorem NoRead.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : NoRead K I x) :
    NoRead K I (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ro_unfold [Workflow.enterReady]
  repeat' ro_step

theorem NoRead.holdRerun {x : Stepping} {view : Task} {step : LineStep} {claim reason : String}
    (h : NoRead K I x) : NoRead K I (holdRerun x view step claim reason) := by
  ro_unfold [Workflow.holdRerun]
  repeat' ro_step

theorem NoRead.rerunStart {x : Stepping} {view : Task} {step : LineStep} {claim reason : String}
    (h : NoRead K I x) : NoRead K I (rerunStart x view step claim reason) := by
  ro_unfold [Workflow.rerunStart]
  repeat' ro_step

theorem NoRead.oweRerun {x : Stepping} {ti : Nat} {why : String} (h : NoRead K I x) :
    NoRead K I (oweRerun x ti why) := by
  ro_unfold [Workflow.oweRerun]
  repeat' ro_step

theorem NoRead.tellMerger {x : Stepping} {ti : Nat} (h : NoRead K I x) : NoRead K I (tellMerger x ti) := by
  ro_unfold [Workflow.tellMerger]
  repeat' ro_step

theorem NoRead.afterEntry {x : Stepping} {t : Task} {step : LineStep} (h : NoRead K I x) :
    NoRead K I (afterEntry x t step) := by
  ro_unfold [Workflow.afterEntry]
  repeat' ro_step

theorem NoRead.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : NoRead K I x) : NoRead K I (enter x t movedBack carried reason ended) := by
  ro_unfold [Workflow.enter]
  repeat' ro_step

theorem NoRead.finishPass {x : Stepping} (h : NoRead K I x) : NoRead K I (finishPass x) := by
  ro_unfold [Workflow.finishPass]
  repeat' ro_step

theorem NoRead.finishRounds : ∀ {n : Nat} {x : Stepping}, NoRead K I x → NoRead K I (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact NoRead.finishPass h
    · exact NoRead.finishRounds (NoRead.finishPass h)

theorem NoRead.finishAttested {x : Stepping} (h : NoRead K I x) : NoRead K I (finishAttested x) :=
  NoRead.finishRounds h

theorem NoRead.mergeAttested {x : Stepping} {ti : Nat} (h : NoRead K I x) :
    OnP (NoRead K I) (mergeAttested x ti) := by
  ro_unfold [Workflow.mergeAttested]
  repeat' ro_step

theorem NoRead.passAttested {x : Stepping} {ti : Nat} (h : NoRead K I x) :
    OnP (NoRead K I) (passAttested x ti) := by
  ro_unfold [Workflow.passAttested]
  repeat' ro_step

theorem NoRead.moveOnWithApproval {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} {hd : String}
    {pl : Int64} (h : NoRead K I x) : NoRead K I (moveOnWithApproval x ti c n w hd pl) := by
  ro_unfold [Workflow.moveOnWithApproval]
  repeat' ro_step

theorem NoRead.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : NoRead K I x) :
    NoRead K I (moveOn x ti c n w) :=
  NoRead.moveOnWithApproval (hd := "") (pl := 0) h

theorem NoRead.returnInput {x : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : NoRead K I x) : NoRead K I (returnInput x id place why c) := by
  ro_unfold [Workflow.returnInput]
  repeat' ro_step

theorem NoRead.returnInputs {x : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : NoRead K I x) : NoRead K I (returnInputs x ids base c) := by
  ro_unfold [Workflow.returnInputs]
  repeat' ro_step

theorem NoRead.returnAttested {x : Stepping} {ti : Nat} {c : Handoff} {reason : String} (h : NoRead K I x) :
    OnP (NoRead K I) (returnAttested x ti c reason) := by
  ro_unfold [Workflow.returnAttested]
  repeat' ro_step

theorem NoRead.returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : NoRead K I x) : NoRead K I (returnWork x ti rt c reason n w) := by
  ro_unfold [Workflow.returnWork]
  repeat' ro_step

theorem NoRead.clearReruns {x : Stepping} {ti : Nat} (h : NoRead K I x) : NoRead K I (clearReruns x ti) := by
  ro_unfold [Workflow.clearReruns]
  repeat' ro_step

theorem NoRead.rerunPassed {x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : NoRead K I x) :
    NoRead K I (rerunPassed x ti place w) := by
  ro_unfold [Workflow.rerunPassed]
  repeat' ro_step

theorem NoRead.tellReviewerOnce {x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : NoRead K I x) :
    NoRead K I (tellReviewerOnce x t row other kind prompt words) := by
  cases prompt
  all_goals ro_unfold [Workflow.tellReviewerOnce, Bool.false_eq_true, eq_self_iff_true, ite_true, ite_false]
  all_goals repeat' ro_step

theorem NoRead.tellClarification {x : Stepping} {t : Task} {row : Row} {inputs : List String} (h : NoRead K I x) :
    NoRead K I (tellClarification x t row inputs) := by
  ro_unfold [Workflow.tellClarification]
  repeat' ro_step

theorem NoRead.tellRejection {x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : NoRead K I x) :
    NoRead K I (tellRejection x t row other by_) := by
  ro_unfold [Workflow.tellRejection]
  repeat' ro_step

theorem NoRead.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : NoRead K I x) :
    OnP (NoRead K I) (rejectedAttestation x t row) := by
  ro_unfold [Workflow.rejectedAttestation]
  repeat' ro_step

theorem NoRead.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : NoRead K I x) :
    OnP (NoRead K I) (approveAttestation x t row) := by
  ro_unfold [Workflow.approveAttestation]
  repeat' ro_step

theorem NoRead.tellStuckMergeState {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : NoRead K I x) : NoRead K I (tellStuckMergeState x t row r by_) := by
  ro_unfold [Workflow.tellStuckMergeState]
  repeat' ro_step

theorem NoRead.stuckRound {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : NoRead K I x) :
    NoRead K I (stuckRound x t row r by_) := by
  ro_unfold [Workflow.stuckRound]
  repeat' ro_step

theorem NoRead.tellStuck {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : NoRead K I x) :
    NoRead K I (tellStuck x t row r by_) := by
  ro_unfold [Workflow.tellStuck]
  repeat' ro_step

/-- The round's open `openRound` emits is no read. -/
theorem NoRead.openRound {x : Stepping} {ti : Nat} (h : NoRead K I x) : NoRead K I (openRound x ti) := by
  ro_unfold [Workflow.openRound]
  repeat' ro_step

theorem NoRead.roundOpens {x : Stepping} {ti : Nat} {by_ : String} (h : NoRead K I x) :
    NoRead K I (roundOpens x ti by_) := by
  ro_unfold [Workflow.roundOpens]
  repeat' ro_step

theorem NoRead.settleRound {x : Stepping} {ti : Nat} {row : Row} {by_ : String} {«at» : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : NoRead K I x) : NoRead K I (settleRound x ti row by_ «at» c n w) := by
  ro_unfold [Workflow.settleRound]
  repeat' ro_step

theorem NoRead.endRound {x : Stepping} {ti : Nat} (h : NoRead K I x) : NoRead K I (endRound x ti) := by
  ro_unfold [Workflow.endRound]
  repeat' ro_step

end NoReadWalk

theorem NoRead.not_read {K : List KM} {I : String} {x : Stepping} (h : NoRead K I x) {n : Nat} (hn : K.length = n)
    {f : Effect} (hf : f ∈ x.effects.drop n) : f.kind ≠ EffectReadMergeState := by
  obtain ⟨-, ks, he, hk⟩ := h
  have h1 : km f ∈ (x.effects.drop n).map km := List.mem_map_of_mem hf
  rw [List.map_drop, he, ← hn, List.drop_left] at h1
  exact hk _ h1

/-! ### `KK`: no function of the step but `openRound`, `endRound` and `clearRound` writes a task's id or episode -/

section KKWalk

variable {A : List Task}

theorem KK.tellEnded {x : Stepping} {n : Notice} (h : KK A x) : KK A (tellEnded x n) := by
  ro_unfold [Workflow.tellEnded]
  repeat' ro_step

theorem KK.owe {x : Stepping} {kind : EffectKind} {o : Owe} (h : KK A x) : KK A (owe x kind o) := by
  ro_unfold [Workflow.owe]
  repeat' ro_step

theorem KK.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KK A x) :
    KK A (mootOwed x m by_) := by
  ro_unfold [Workflow.mootOwed]
  repeat' ro_step

theorem KK.leftFrom {x : Stepping} {t : Task} {place : Int64} (h : KK A x) : KK A (leftFrom x t place) := by
  ro_unfold [Workflow.leftFrom]
  repeat' ro_step

theorem KK.forgetRunningAgent {x : Stepping} {task : String} (h : KK A x) : KK A (forgetRunningAgent x task) := by
  ro_unfold [Workflow.forgetRunningAgent]
  repeat' ro_step

theorem KK.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : KK A x) :
    KK A (rememberRunningAgent x t step claim) := by
  ro_unfold [Workflow.rememberRunningAgent]
  repeat' ro_step

theorem KK.rememberHeldRetroAgent {x : Stepping} {task : String} (h : KK A x) :
    KK A (rememberHeldRetroAgent x task) := by
  ro_unfold [Workflow.rememberHeldRetroAgent]
  repeat' ro_step

theorem KK.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : KK A x) :
    KK A (setAgentWaitFailure x episode failed) := by
  obtain ⟨ws, e⟩ := setAgentWaitFailure_eq x episode failed
  rw [e]
  exact KK.mk h rfl (KeysKept.refl _)

theorem KK.removeAgentWait {x : Stepping} {i : Nat} (h : KK A x) : KK A (removeAgentWait x i) := by
  ro_unfold [Workflow.removeAgentWait]
  repeat' ro_step

theorem KK.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KK A x) :
    KK A (mootAgentWait x i by_) := by
  ro_unfold [Workflow.mootAgentWait]
  repeat' ro_step

theorem KK.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KK A x) :
    KK A (mootAgentTask x task by_) := by
  ro_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' ro_step

theorem KK.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : KK A x)
    (hv : VA A t) : KK A (waitAgent x t step start since) := by
  ro_unfold [Workflow.waitAgent]
  repeat' ro_step
  all_goals repeat' ro_step

theorem KK.tellInputHead {x : Stepping} {input source verdict head : String} (h : KK A x) :
    KK A (tellInputHead x input source verdict head) := by
  ro_unfold [Workflow.tellInputHead]
  repeat' ro_step

theorem KK.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : KK A x) :
    KK A (queueAttestationRead x s' t) := by
  ro_unfold [Workflow.queueAttestationRead]
  repeat' ro_step

theorem KK.waitAttestation {x : Stepping} {ti : Nat} (h : KK A x) : KK A (waitAttestation x ti) := by
  ro_unfold [Workflow.waitAttestation]
  repeat' ro_step

theorem KK.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : KK A x)
    (hk : key t = key (x.s.tasks.getD ti default)) : KK A (holdRetro x ti t hold n) := by
  ro_unfold [Workflow.holdRetro]
  repeat' ro_step

theorem KK.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : KK A x) (hk : key t = key (x.s.tasks.getD ti default)) :
    KK A (awaitChildren x ti t mb c reason n) := by
  ro_unfold [Workflow.awaitChildren]
  repeat' ro_step

theorem KK.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : KK A x) (hv : VA A t) : OnP (KK A) (holdsStart x t mb c reason n) := by
  ro_unfold [Workflow.holdsStart]
  repeat' ro_step

theorem KK.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : KK A x)
    (hv : VA A t) : KK A (takeMerge x t step claim n) := by
  ro_unfold [Workflow.takeMerge]
  repeat' ro_step

theorem KK.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KK A x)
    (hv : VA A t) : KK A (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ro_unfold [Workflow.enterReady]
  repeat' ro_step

/-- The start of a stale step keeps every task as it stood (`oweRerun` writes the tasks it began with back). -/
theorem KK.oweRerun {x : Stepping} {ti : Nat} {why : String} (h : KK A x) : KK A (oweRerun x ti why) := by
  unfold KK
  have e : (Workflow.oweRerun x ti why).s.tasks = x.s.tasks := by
    unfold Workflow.oweRerun
    dsimp only
    split
    · rfl
    · split <;> rfl
  rw [e]
  exact h

theorem KK.tellMerger {x : Stepping} {ti : Nat} (h : KK A x) : KK A (tellMerger x ti) := by
  ro_unfold [Workflow.tellMerger]
  repeat' ro_step

theorem KK.afterEntry {x : Stepping} {t : Task} {step : LineStep} (h : KK A x) : KK A (afterEntry x t step) := by
  ro_unfold [Workflow.afterEntry]
  repeat' ro_step

set_option maxHeartbeats 2000000 in
theorem KK.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KK A x) (hv : VA A t) : KK A (enter x t movedBack carried reason ended) := by
  ro_unfold [Workflow.enter]
  repeat' ro_step

theorem KK.finishPass {x : Stepping} (h : KK A x) : KK A (finishPass x) := by
  ro_unfold [Workflow.finishPass]
  repeat' ro_step

theorem KK.finishRounds : ∀ {n : Nat} {x : Stepping}, KK A x → KK A (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact KK.finishPass h
    · exact KK.finishRounds (KK.finishPass h)

theorem KK.finishAttested {x : Stepping} (h : KK A x) : KK A (finishAttested x) := KK.finishRounds h

theorem KK.mergeAttested {x : Stepping} {ti : Nat} (h : KK A x) : OnP (KK A) (mergeAttested x ti) := by
  ro_unfold [Workflow.mergeAttested]
  repeat' ro_step

set_option maxHeartbeats 2000000 in
theorem KK.passAttested {x : Stepping} {ti : Nat} (h : KK A x) : OnP (KK A) (passAttested x ti) := by
  ro_unfold [Workflow.passAttested]
  repeat' ro_step

set_option maxHeartbeats 2000000 in
theorem KK.moveOnWithApproval {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} {hd : String}
    {pl : Int64} (h : KK A x) (hN : (A.map (·.id)).Nodup) (hti : ti < A.length) :
    KK A (moveOnWithApproval x ti c n w hd pl) := by
  ro_unfold [Workflow.moveOnWithApproval]
  repeat' ro_step

theorem KK.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : KK A x)
    (hN : (A.map (·.id)).Nodup) (hti : ti < A.length) : KK A (moveOn x ti c n w) :=
  KK.moveOnWithApproval (hd := "") (pl := 0) h hN hti

/-! ### Loops -/

/-- A predicate every pass of a loop keeps, at its element of the list, holds of what the loop hands back. -/
theorem forIn_invariant_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : β → Prop)
    (h0 : P init) (hs : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hs a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih y h1 fun b hb => hs b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-! ### `mootOwed` withdraws starts and writes nothing else a frame reads -/

theorem mootOwed_frame (x : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed x m by_).s.tasks = x.s.tasks ∧ (mootOwed x m by_).s.rows = x.s.rows ∧
      (mootOwed x m by_).s.pullRequest = x.s.pullRequest ∧ (mootOwed x m by_).s.linked = x.s.linked ∧
      (∀ o ∈ (mootOwed x m by_).s.owed, o ∈ x.s.owed) ∧ (mootOwed x m by_).s.issue = x.s.issue := by
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hres : (forIn x.s.owed (x, ([] : List Owed)) _ : Id (Stepping × List Owed)) = res
  have key : res.run.1.s.tasks = x.s.tasks ∧ res.run.1.s.rows = x.s.rows ∧
      res.run.1.s.pullRequest = x.s.pullRequest ∧ res.run.1.s.linked = x.s.linked ∧
      res.run.1.s.owed = x.s.owed ∧ res.run.1.s.issue = x.s.issue ∧ ∀ o ∈ res.run.2, o ∈ x.s.owed := by
    rw [← hres]
    refine forIn_invariant_mem x.s.owed (x, []) _ (fun p : Stepping × List Owed =>
      p.1.s.tasks = x.s.tasks ∧ p.1.s.rows = x.s.rows ∧ p.1.s.pullRequest = x.s.pullRequest ∧
        p.1.s.linked = x.s.linked ∧ p.1.s.owed = x.s.owed ∧ p.1.s.issue = x.s.issue ∧ ∀ o ∈ p.2, o ∈ x.s.owed)
      ⟨rfl, rfl, rfl, rfl, rfl, rfl, by simp⟩ ?_
    rintro a ha ⟨y, kept⟩ ⟨h1, h2, h3, h4, h5, h6, h7⟩
    dsimp only
    split
    · refine ⟨h1, h2, h3, h4, h5, h6, fun o ho => ?_⟩
      rcases List.mem_append.mp ho with ho | ho
      · exact h7 o ho
      · rw [List.mem_singleton.mp ho]; exact ha
    · exact ⟨h1, h2, h3, h4, h5, h6, h7⟩
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := key
  split
  · exact ⟨h1, h2, h3, h4, h7, h6⟩
  · refine ⟨h1, h2, h3, h4, fun o ho => ?_, h6⟩
    have ho' : o ∈ res.run.1.s.owed := ho
    rw [h5] at ho'
    exact ho'

/-- A leave of a place (`leftFrom`, LEGION 2026-12-19 04:37:14Z) keeps the tasks: it moots owed starts alone. -/
theorem leftFrom_tasks_ro (x : Stepping) (t : Task) (d : Int64) : (leftFrom x t d).s.tasks = x.s.tasks := by
  unfold leftFrom
  split
  · exact (mootOwed_frame x _ _).1
  · rfl

set_option maxHeartbeats 2000000 in
theorem KK.returnInput {x : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : KK A x) : KK A (returnInput x id place why c) := by
  ro_unfold [Workflow.returnInput]
  repeat' ro_step
  all_goals (rw [leftFrom_tasks_ro]; try rfl)

theorem KK.returnInputs {x : Stepping} {ids : List String} {base : FailedInput} {c : Handoff} (h : KK A x) :
    KK A (returnInputs x ids base c) := by
  ro_unfold [Workflow.returnInputs]
  repeat' ro_step

theorem KK.returnAttested {x : Stepping} {ti : Nat} {c : Handoff} {reason : String} (h : KK A x) :
    OnP (KK A) (returnAttested x ti c reason) := by
  ro_unfold [Workflow.returnAttested]
  repeat' ro_step

set_option maxHeartbeats 2000000 in
theorem KK.returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : KK A x) (hN : (A.map (·.id)).Nodup) (hti : ti < A.length) :
    KK A (returnWork x ti rt c reason n w) := by
  ro_unfold [Workflow.returnWork]
  repeat' ro_step
  all_goals (rw [leftFrom_tasks_ro]; try rfl)

theorem KK.clearReruns {x : Stepping} {ti : Nat} (h : KK A x) : KK A (clearReruns x ti) := by
  ro_unfold [Workflow.clearReruns]
  repeat' ro_step

/-- A stale step's pass at the merge; past the last rerun of a task whose own pull request merged to main it takes that
merge (bc1627a4), which writes the task, of `A`'s key at its index where the ids are distinct. -/
theorem KK.rerunPassed {x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : KK A x)
    (hN : (A.map (·.id)).Nodup) (hti : ti < A.length) : KK A (rerunPassed x ti place w) := by
  ro_unfold [Workflow.rerunPassed]
  repeat' ro_step

theorem KK.tellReviewerOnce {x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : KK A x) : KK A (tellReviewerOnce x t row other kind prompt words) := by
  ro_unfold [Workflow.tellReviewerOnce]
  repeat' ro_step

theorem KK.tellClarification {x : Stepping} {t : Task} {row : Row} {inputs : List String} (h : KK A x) :
    KK A (tellClarification x t row inputs) := by
  ro_unfold [Workflow.tellClarification]
  repeat' ro_step

theorem KK.tellRejection {x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : KK A x) :
    KK A (tellRejection x t row other by_) := by
  ro_unfold [Workflow.tellRejection]
  repeat' ro_step

theorem KK.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : KK A x) :
    OnP (KK A) (rejectedAttestation x t row) := by
  ro_unfold [Workflow.rejectedAttestation]
  repeat' ro_step

theorem KK.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : KK A x) :
    OnP (KK A) (approveAttestation x t row) := by
  ro_unfold [Workflow.approveAttestation]
  repeat' ro_step

theorem KK.tellStuckMergeState {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : KK A x) :
    KK A (tellStuckMergeState x t row r by_) := by
  ro_unfold [Workflow.tellStuckMergeState]
  repeat' ro_step

theorem KK.stuckRound {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : KK A x) :
    KK A (stuckRound x t row r by_) := by
  ro_unfold [Workflow.stuckRound]
  repeat' ro_step

theorem KK.tellStuck {x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : KK A x) :
    KK A (tellStuck x t row r by_) := by
  ro_unfold [Workflow.tellStuck]
  repeat' ro_step

theorem KK.withdrawAgentWaits {x : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal} (h : KK A x) :
    KK A (withdrawAgentWaits x which by_) := by
  ro_unfold [Workflow.withdrawAgentWaits]
  repeat' ro_step

theorem KK.supersedeReruns {x : Stepping} {t : Task} (h : KK A x) : KK A (supersedeReruns x t) := by
  ro_unfold [Workflow.supersedeReruns]
  repeat' ro_step

theorem KK.rerunAgain {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KK A x) : KK A (rerunAgain x ti why stale newCommit) := by
  ro_unfold [Workflow.rerunAgain]
  repeat' ro_step
  all_goals exact (h.2 ti).trans ((KK.supersedeReruns (t := x.s.tasks.getD ti default) h).2 ti).symm

theorem KK.resetApproval {x : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : KK A x) : KK A (resetApproval x ti why stale newCommit) := by
  ro_unfold [Workflow.resetApproval]
  repeat' ro_step

theorem KK.resetOn {x : Stepping} {ti : Nat} {e : OwnEvent} (h : KK A x) : KK A (resetOn x ti e) := by
  ro_unfold [Workflow.resetOn]
  repeat' ro_step

theorem KK.startApproval {x : Stepping} {d : ReviewDecision} {rv : Review} (h : KK A x) :
    KK A (startApproval x d rv) := by
  ro_unfold [Workflow.startApproval]
  repeat' ro_step

theorem KK.decideEach {x : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : KK A x) : KK A (decideEach x t rv d own li linked entry) := by
  ro_unfold [Workflow.decideEach]
  repeat' ro_step

set_option maxHeartbeats 2000000 in
theorem KK.reviewOn {x : Stepping} {ti : Nat} {rv : Review} (h : KK A x) (hN : (A.map (·.id)).Nodup)
    (hti : ti < A.length) : KK A (reviewOn x ti rv) := by
  ro_unfold [Workflow.reviewOn]
  repeat' ro_step

theorem KK.carryLegacyApproval {x : Stepping} {ti : Nat} {from_ : String} (h : KK A x) :
    KK A (carryLegacyApproval x ti from_) := by
  ro_unfold [Workflow.carryLegacyApproval]
  repeat' ro_step

theorem KK.changeOn {x : Stepping} {ti : Nat} {p : PullRequestEvent} (h : KK A x) : KK A (changeOn x ti p) := by
  ro_unfold [Workflow.changeOn]
  repeat' ro_step

end KKWalk

/-! ## The settle of the attestations: the event task's frame

After the reviewer's completion `report` settles the attestations (`settleAttestations`): the finish, then for each task
of the finish's snapshot a rejoin or a move on. The event task's round runs unanswered or its episode is cleared; here
the frame that shows the finish and another task's rejoin or move on keep the event task, the starts owed to it, and
what its round's wait on GitHub reads (`UW`). -/

/-- A loop that never leaves early keeps an invariant that each pass, at its place in the list, keeps. -/
theorem forIn_pos {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      ∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') :
    P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact hb
  | cons a rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have ha : l.getD pre.length default = a := by rw [← hl]; simp
    obtain ⟨b', hf, hb'⟩ := hs pre.length hn b hb
    rw [ha] at hf
    rw [List.forIn_cons, hf]
    exact ih (pre ++ [a]) b' (by rw [← hl]; simp) (by simpa using hb')

theorem finishRounds_inv (P : Stepping → Prop) (hP : ∀ x, P x → P (finishPass x)) :
    ∀ (fuel : Nat) (x : Stepping), P x → P (finishRounds fuel x)
  | 0, _, h => h
  | fuel + 1, x, h => by
    unfold finishRounds
    dsimp only
    split
    · exact hP x h
    · exact finishRounds_inv P hP fuel _ (hP x h)

theorem mootOwed_prefix (x : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    x.effects <+: (mootOwed x m by_).effects := by
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hres : (forIn x.s.owed (x, ([] : List Owed)) _ : Id (Stepping × List Owed)) = res
  have key : x.effects <+: res.run.1.effects := by
    rw [← hres]
    refine forIn_invariant_mem x.s.owed (x, []) _ (fun p : Stepping × List Owed => x.effects <+: p.1.effects)
      (List.prefix_refl _) ?_
    rintro a - ⟨y, kept⟩ hy
    dsimp only
    split
    · exact hy
    · exact hy.trans (List.prefix_append _ _)
  split
  · exact key
  · exact key

/-! ### The finish of the attestations keeps a task that has not passed -/

theorem FK.tellInputHead {x0 x : Stepping} {input source verdict head : String} (h : FK x0 x) :
    FK x0 (tellInputHead x input source verdict head) := by
  ro_unfold [Workflow.tellInputHead]
  repeat' ro_step

theorem FK.queueAttestationRead {x0 x : Stepping} {s' : State} {t : Task} (h : FK x0 x) :
    FK x0 (queueAttestationRead x s' t) := by
  ro_unfold [Workflow.queueAttestationRead]
  repeat' ro_step

/-- `x` keeps `x0`'s task at `j`, its owed starts, rows, pull requests and issue. -/
def FKJ (j : Nat) (x0 x : Stepping) : Prop :=
  x.s.tasks.getD j default = x0.s.tasks.getD j default ∧ x.s.owed = x0.s.owed ∧ x.s.rows = x0.s.rows ∧
    x.s.pullRequest = x0.s.pullRequest ∧ x.s.linked = x0.s.linked ∧ x.s.issue = x0.s.issue

theorem FKJ.refl (j : Nat) (x : Stepping) : FKJ j x x := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem FKJ.trans {j : Nat} {x y z : Stepping} (h1 : FKJ j x y) (h2 : FKJ j y z) : FKJ j x z :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.1.trans h1.2.2.2.2.1, h2.2.2.2.2.2.trans h1.2.2.2.2.2⟩

theorem FKJ.of_fk {j : Nat} {x y z : Stepping} (h : FKJ j x y) (hz : FK y z) : FKJ j x z :=
  ⟨Eq.trans (congrArg (fun l => List.getD l j default) hz.1) h.1, hz.2.1.trans h.2.1, hz.2.2.1.trans h.2.2.1,
    hz.2.2.2.1.trans h.2.2.2.1, hz.2.2.2.2.1.trans h.2.2.2.2.1, hz.2.2.2.2.2.trans h.2.2.2.2.2⟩

theorem FKJ.put {j n : Nat} {x y z : Stepping} {u : Task} (h : FKJ j x y) (hz : FK y z) (hn : n ≠ j) :
    FKJ j x { z with s.tasks := putTask z.s.tasks n u } :=
  ⟨Eq.trans (TJ.put hn) (Eq.trans (congrArg (fun l => List.getD l j default) hz.1) h.1), hz.2.1.trans h.2.1,
    hz.2.2.1.trans h.2.2.1, hz.2.2.2.1.trans h.2.2.2.1, hz.2.2.2.2.1.trans h.2.2.2.2.1, hz.2.2.2.2.2.trans h.2.2.2.2.2⟩

/-- The invariant of `finishPass`'s second loop at its place `n`. -/
abbrev FPInv (x : Stepping) (j n : Nat) (p : Stepping × Nat) : Prop := p.2 = n ∧ FKJ j x p.1

/-- `finishPass` makes done only a passed task: it keeps a task that has not passed, the owed starts, the rows, the
pull requests and the issue. -/
theorem finishPass_keeps (x : Stepping) (j : Nat) (hj : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    FKJ j x (finishPass x) := by
  have key : ∀ p : Stepping × Nat, FPInv x j x.s.tasks.length p → FKJ j x p.1 := fun p h => h.2
  unfold finishPass
  refine key _ (forIn_pos (P := FPInv x j) _ _ _ ?_ ?_)
  · have hX : ∀ X : Stepping, FK x X → FPInv x j 0 (X, 0) := fun X h =>
      ⟨rfl, congrArg (fun l => List.getD l j default) h.1, h.2.1, h.2.2.1, h.2.2.2.1, h.2.2.2.2.1, h.2.2.2.2.2⟩
    apply hX
    repeat' ro_step
  · rintro n hn ⟨y, i⟩ ⟨hi, hy⟩
    dsimp only at hi hy ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hy⟩
    · rename_i hp
      have hnj : i ≠ j := by
        rintro rfl
        exact hj (by simpa using hp)
      have hq : FK y (queueAttestationRead y x.s (x.s.tasks.getD i default)) := FK.queueAttestationRead (FK.refl y)
      split
      · exact ⟨_, rfl, rfl, FKJ.of_fk hy hq⟩
      · exact ⟨_, rfl, rfl, FKJ.put hy hq hnj⟩

theorem finishAttested_keeps (x : Stepping) (j : Nat) (hj : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    FKJ j x (finishAttested x) :=
  finishRounds_inv (FKJ j x) (fun y hy => hy.trans (finishPass_keeps y j (by rw [hy.1]; exact hj))) _ x
    (FKJ.refl j x)

/-! ### A move on of another task keeps the event task's frame (`UW`) -/

section UWWalk

variable {A : List Task} {j : Nat} {T : Task}

theorem UW.tellEnded {x : Stepping} {n : Notice} (h : UW A j T x) : UW A j T (tellEnded x n) := by
  ro_unfold [Workflow.tellEnded]
  repeat' ro_step

theorem UW.owe {x : Stepping} {kind : EffectKind} {o : Owe} (ho : o.task ≠ T.id) (h : UW A j T x) :
    UW A j T (owe x kind o) := by
  ro_unfold [Workflow.owe]
  repeat' ro_step

theorem UW.mootOwed {x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : UW A j T x) :
    UW A j T (mootOwed x m by_) := by
  obtain ⟨h1, h2, h3, h4, h5, -⟩ := mootOwed_frame x m by_
  refine ⟨?_, ?_, fun o ho => h.2.2.1 o (h5 o ho), ?_⟩
  · unfold KK; rw [h1]; exact h.1
  · rw [h1]; exact h.2.1
  · rw [roundWaits_of (by rw [h2]) h3 h4]; exact h.2.2.2

theorem UW.forgetRunningAgent {x : Stepping} {task : String} (h : UW A j T x) :
    UW A j T (forgetRunningAgent x task) := by
  ro_unfold [Workflow.forgetRunningAgent]
  repeat' ro_step

theorem UW.rememberRunningAgent {x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : UW A j T x) :
    UW A j T (rememberRunningAgent x t step claim) := by
  ro_unfold [Workflow.rememberRunningAgent]
  repeat' ro_step

theorem UW.rememberHeldRetroAgent {x : Stepping} {task : String} (h : UW A j T x) :
    UW A j T (rememberHeldRetroAgent x task) := by
  ro_unfold [Workflow.rememberHeldRetroAgent]
  repeat' ro_step

theorem UW.setAgentWaitFailure {x : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : UW A j T x) :
    UW A j T (setAgentWaitFailure x episode failed) := by
  obtain ⟨ws, e⟩ := setAgentWaitFailure_eq x episode failed
  rw [e]
  exact UW.mk h rfl (KeysKept.refl _) (TJ.refl _ _) (OS.refl _ _) (RWI.same rfl rfl rfl)

theorem UW.removeAgentWait {x : Stepping} {i : Nat} (h : UW A j T x) : UW A j T (removeAgentWait x i) := by
  ro_unfold [Workflow.removeAgentWait]
  repeat' ro_step

theorem UW.mootAgentWait {x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : UW A j T x) :
    UW A j T (mootAgentWait x i by_) := by
  ro_unfold [Workflow.mootAgentWait]
  repeat' ro_step

theorem UW.mootAgentTask {x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : UW A j T x) :
    UW A j T (mootAgentTask x task by_) := by
  ro_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' ro_step

theorem UW.waitAgent {x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : UW A j T x) (hv : VA A t) (hb : t.id ≠ T.id) (hAj : (A.getD j default).id = T.id) :
    UW A j T (waitAgent x t step start since) := by
  ro_unfold [Workflow.waitAgent]
  repeat' ro_step
  all_goals repeat' ro_step

theorem UW.tellInputHead {x : Stepping} {input source verdict head : String} (h : UW A j T x) :
    UW A j T (tellInputHead x input source verdict head) := by
  ro_unfold [Workflow.tellInputHead]
  repeat' ro_step

theorem UW.queueAttestationRead {x : Stepping} {s' : State} {t : Task} (h : UW A j T x) :
    UW A j T (queueAttestationRead x s' t) := by
  ro_unfold [Workflow.queueAttestationRead]
  repeat' ro_step

theorem UW.waitAttestation {x : Stepping} {ti : Nat} (h : UW A j T x) (hne : ti ≠ j) :
    UW A j T (waitAttestation x ti) := by
  ro_unfold [Workflow.waitAttestation]
  repeat' ro_step

theorem UW.holdRetro {x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : UW A j T x)
    (hk : key t = key (x.s.tasks.getD ti default)) (hne : ti ≠ j) : UW A j T (holdRetro x ti t hold n) := by
  ro_unfold [Workflow.holdRetro]
  repeat' ro_step

theorem UW.awaitChildren {x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice}
    (h : UW A j T x) (hk : key t = key (x.s.tasks.getD ti default)) (hne : ti ≠ j) :
    UW A j T (awaitChildren x ti t mb c reason n) := by
  ro_unfold [Workflow.awaitChildren]
  repeat' ro_step

theorem UW.holdsStart {x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : UW A j T x)
    (hv : VA A t) (hb : t.id ≠ T.id) (hAj : (A.getD j default).id = T.id) :
    OnP (UW A j T) (holdsStart x t mb c reason n) := by
  ro_unfold [Workflow.holdsStart]
  repeat' ro_step

theorem UW.takeMerge {x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : UW A j T x)
    (hv : VA A t) (hb : t.id ≠ T.id) (hAj : (A.getD j default).id = T.id) :
    UW A j T (takeMerge x t step claim n) := by
  ro_unfold [Workflow.takeMerge]
  repeat' ro_step

set_option maxHeartbeats 4000000 in
theorem UW.enterReady {x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : UW A j T x)
    (hv : VA A t) (hb : t.id ≠ T.id) (hAj : (A.getD j default).id = T.id) :
    UW A j T (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ro_unfold [Workflow.enterReady]
  repeat' ro_step

theorem UW.holdRerun {x : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : UW A j T x)
    (hv : VA A view) (hb : view.id ≠ T.id) (hAj : (A.getD j default).id = T.id) :
    UW A j T (holdRerun x view step claim reason) := by
  ro_unfold [Workflow.holdRerun]
  repeat' ro_step

theorem UW.rerunStart {x : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : UW A j T x)
    (hv : VA A view) (hb : view.id ≠ T.id) (hAj : (A.getD j default).id = T.id) :
    UW A j T (rerunStart x view step claim reason) := by
  ro_unfold [Workflow.rerunStart]
  repeat' ro_step

/-- The start of a stale step writes the tasks it began with back; its starts are the view's. -/
theorem UW.oweRerun {x : Stepping} {ti : Nat} {why : String} (h : UW A j T x)
    (hv : VA A (x.s.tasks.getD ti default)) (hb : (x.s.tasks.getD ti default).id ≠ T.id)
    (hAj : (A.getD j default).id = T.id) : UW A j T (oweRerun x ti why) := by
  unfold Workflow.oweRerun
  dsimp only
  generalize x.s.tasks.getD ti default = t at hv hb ⊢
  split
  · exact h
  · rename_i place _
    split
    · have h' : UW A j T (Workflow.rerunStart (Workflow.forgetRunningAgent x t.id) { t with «at» := place }
          (stepAt t place).1 (claimOf x.s t place) (rerunWords t why)) :=
        UW.rerunStart (UW.forgetRunningAgent h) (VA.congr hv rfl rfl) hb hAj
      exact ⟨h.1, h.2.1, h'.2.2.1, h'.2.2.2⟩
    · exact h

theorem UW.tellMerger {x : Stepping} {ti : Nat} (h : UW A j T x) : UW A j T (tellMerger x ti) := by
  ro_unfold [Workflow.tellMerger]
  repeat' ro_step

theorem UW.afterEntry {x : Stepping} {t : Task} {step : LineStep} (h : UW A j T x) (hv : VA A t)
    (hb : t.id ≠ T.id) (hAj : (A.getD j default).id = T.id) : UW A j T (afterEntry x t step) := by
  ro_unfold [Workflow.afterEntry]
  repeat' ro_step

set_option maxHeartbeats 4000000 in
theorem UW.enter {x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : UW A j T x) (hv : VA A t) (hb : t.id ≠ T.id) (hAj : (A.getD j default).id = T.id) :
    UW A j T (enter x t movedBack carried reason ended) := by
  ro_unfold [Workflow.enter]
  repeat' ro_step

theorem UW.finishAttested {x : Stepping} (h : UW A j T x) (hT : T.state ≠ TaskPassed) :
    UW A j T (finishAttested x) := by
  obtain ⟨f1, f2, f3, f4, f5, -⟩ := finishAttested_keeps x j (by rw [h.2.1]; exact hT)
  refine ⟨KK.finishAttested h.1, f1.trans h.2.1, fun o ho => h.2.2.1 o (by rw [f2] at ho; exact ho), ?_⟩
  rw [roundWaits_of (by rw [f3]) f4 f5]
  exact h.2.2.2

theorem UW.mergeAttested {x : Stepping} {ti : Nat} (h : UW A j T x) (hT : T.state ≠ TaskPassed) :
    OnP (UW A j T) (mergeAttested x ti) := by
  ro_unfold [Workflow.mergeAttested]
  repeat' ro_step

set_option maxHeartbeats 4000000 in
theorem UW.passAttested {x : Stepping} {ti : Nat} (h : UW A j T x) (hne : ti ≠ j) (hT : T.state ≠ TaskPassed) :
    OnP (UW A j T) (passAttested x ti) := by
  ro_unfold [Workflow.passAttested]
  repeat' ro_step

set_option maxHeartbeats 4000000 in
/-- A move on of a task that is not `T`'s, whatever approval it binds (`EffectBindApproval`, since c2101c3a), keeps `T`
at `j`, owes no start of `T`'s, and leaves `T`'s round not waiting on GitHub. -/
theorem UW.moveOnWithApproval {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} {hd : String}
    {pl : Int64} (h : UW A j T x) (hN : (A.map (·.id)).Nodup) (hti : ti < A.length)
    (hAj : (A.getD j default).id = T.id) (hid : (A.getD ti default).id ≠ T.id) (hT : T.state ≠ TaskPassed) :
    UW A j T (moveOnWithApproval x ti c n w hd pl) := by
  ro_unfold [Workflow.moveOnWithApproval]
  repeat' ro_step

theorem UW.moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : UW A j T x)
    (hN : (A.map (·.id)).Nodup) (hti : ti < A.length) (hAj : (A.getD j default).id = T.id)
    (hid : (A.getD ti default).id ≠ T.id) (hT : T.state ≠ TaskPassed) : UW A j T (moveOn x ti c n w) :=
  UW.moveOnWithApproval (hd := "") (pl := 0) h hN hti hAj hid hT

end UWWalk

/-! ### The settle's passes keep every task's id and episode and ask no round effect -/

section SettleWalk

variable {A : List Task} {K : List KM} {I : String}

theorem KK.endOverRuns {x : Stepping} {starting : Option StartPlace} (h : KK A x) :
    KK A (endOverRuns x starting) := by
  ro_unfold [Workflow.endOverRuns]
  repeat' ro_step

set_option maxHeartbeats 2000000 in
theorem KK.releaseHeldRetro {x : Stepping} (h : KK A x) (hN : (A.map (·.id)).Nodup) :
    KK A (releaseHeldRetro x) := by
  ro_unfold [Workflow.releaseHeldRetro]
  repeat' ro_step

theorem KK.joinCarried {x : Stepping} (h : KK A x) : KK A (joinCarried x) := by
  ro_unfold [Workflow.joinCarried]
  repeat' ro_step

theorem NR.endOverRuns {x : Stepping} {starting : Option StartPlace} (h : NR K I x) :
    NR K I (endOverRuns x starting) := by
  ro_unfold [Workflow.endOverRuns]
  repeat' ro_step

theorem NR.releaseHeldRetro {x : Stepping} (h : NR K I x) : NR K I (releaseHeldRetro x) := by
  ro_unfold [Workflow.releaseHeldRetro]
  repeat' ro_step

theorem NR.joinCarried {x : Stepping} (h : NR K I x) : NR K I (joinCarried x) := by
  ro_unfold [Workflow.joinCarried]
  repeat' ro_step

/-- The round clear of a rejoin (`clearRejoinedRound`) writes rows and linked pull requests: no effect. -/
theorem NR.clearRejoinedRound {x : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : NR K I x) :
    NR K I (clearRejoinedRound x t place step) := by
  rw [clearRejoinedRound_eq_ro]
  exact h

theorem NR.rejoinAttester {x : Stepping} {ti : Nat} (h : NR K I x) : NR K I (rejoinAttester x ti) := by
  ro_unfold [Workflow.rejoinAttester]
  repeat' ro_step

end SettleWalk

/-! ## (c) At the step's two events that settle a round -/

/-- `x` keeps `a`'s task keys (`KK`), its issue, and adds no round effect to `a`'s effects (`NR`). -/
def KN (a x : Stepping) : Prop := KK a.s.tasks x ∧ NR (a.effects.map km) a.s.issue x

theorem KN.refl (a : Stepping) : KN a a := ⟨KeysKept.refl _, rfl, [], by simp, by simp⟩

/-- What a round settled from `a` leaves: a stepping that keeps `a`'s keys and asks no round, or one that does so up to
a last `roundOpens` (which takes no run since c2101c3a). -/
def OpensLast (a : Stepping) (ti : Nat) (S : Stepping) : Prop :=
  KN a S ∨ ∃ Y b, KN a Y ∧ S = roundOpens Y ti b

/-- `settleRound` keeps every task's id and episode and asks no round effect, but at its exits through `roundOpens`,
which come last. -/
theorem settleRound_cases (a X : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord) (hX : KN a X) (hN : (a.s.tasks.map (·.id)).Nodup) (hti : ti < a.s.tasks.length) :
    OpensLast a ti (settleRound X ti row by_ «at» c n w) := by
  obtain ⟨hK, hR⟩ := hX
  ro_unfold [Workflow.settleRound]
  dsimp only
  repeat' split
  all_goals first
    | (refine Or.inr ⟨_, _, ⟨?_, ?_⟩, rfl⟩ <;> (repeat' ro_step) <;> (repeat' ro_step))
    | (refine Or.inl ⟨?_, ?_⟩ <;> (repeat' ro_step) <;> (repeat' ro_step))

/-- `roundAfter` is the end of the round obligation (`endRound`) after its input, or after a round settled from its
input, a deferred technical read ended first in the reviewer's row. Since CoreDeletions-2's 4acf7572 the round asks no
read of GitHub's merge state at any fact; its last line was the round's wait on GitHub (`waitOnGitHub`) before. -/
theorem roundAfter_eq (st : Stepping) (ti : Nat) (by_ : String) :
    ∃ Z, roundAfter st ti by_ = endRound Z ti ∧
      (Z = st ∨ ∃ X row b «at» c n w, (X = st ∨ ∃ r, X = { st with s.rows := putRow st.s.rows r }) ∧
        Z = settleRound X ti row b «at» c n w) := by
  unfold roundAfter
  dsimp only [Id.run]
  split
  · split
    · exact ⟨_, rfl, Or.inr ⟨_, _, _, _, _, _, _, Or.inr ⟨_, rfl⟩, rfl⟩⟩
    · exact ⟨_, rfl, Or.inr ⟨_, _, _, _, _, _, _, Or.inl rfl, rfl⟩⟩
  · exact ⟨_, rfl, Or.inl rfl⟩

/-- `roundAfter` is the end of the round obligation (`endRound`) after a round settled from its input, or after its
input. -/
theorem roundAfter_cases (a X : Stepping) (ti : Nat) (by_ : String) (hX : KN a X)
    (hN : (a.s.tasks.map (·.id)).Nodup) (hti : ti < a.s.tasks.length) :
    ∃ Z, roundAfter X ti by_ = endRound Z ti ∧ OpensLast a ti Z := by
  obtain ⟨Z, e, hZ⟩ := roundAfter_eq X ti by_
  refine ⟨Z, e, ?_⟩
  rcases hZ with rfl | ⟨X', row, b, at', c, n, w, hX', rfl⟩
  · exact Or.inl hX
  · have hX'' : KN a X' := by
      rcases hX' with rfl | ⟨r, rfl⟩
      · exact hX
      · exact ⟨KK.mk hX.1 rfl (KeysKept.refl _), NR.mk hX.2 rfl rfl⟩
    exact settleRound_cases a X' ti row b at' c n w hX'' hN hti

/-- `roundOpens` changes nothing, or opens the round obligation (`roundEffect`, an `IsRound` effect) where the round
runs unanswered (`openRound`'s guard) and records its id as the task's `round`. -/
theorem roundOpens_cases (W : Stepping) (ti : Nat) (b : String) :
    roundOpens W ti b = W ∨
      (Unanswered W.s ti = true ∧
        roundOpens W ti b = { (emit W (roundEffect W.s (W.s.tasks.getD ti default))).2 with
          s.tasks := putTask W.s.tasks ti
            { W.s.tasks.getD ti default with
              round := (emit W (roundEffect W.s (W.s.tasks.getD ti default))).1 } }) := by
  unfold roundOpens
  split
  · unfold openRound
    dsimp only
    split
    · rename_i hg
      exact Or.inr ⟨hg, rfl⟩
    · exact Or.inl rfl
  · exact Or.inl rfl

theorem NR.not_round {K : List KM} {I : String} {x : Stepping} (h : NR K I x) {n : Nat} (hn : K.length = n)
    {f : Effect} (hf : f ∈ x.effects.drop n) : ¬ IsRound f := by
  obtain ⟨-, ks, he, hk⟩ := h
  have h1 : km f ∈ (x.effects.drop n).map km := List.mem_map_of_mem hf
  rw [List.map_drop, he, ← hn, List.drop_left] at h1
  exact hk _ h1

theorem NR.length_le {K : List KM} {I : String} {x : Stepping} (h : NR K I x) :
    K.length ≤ x.effects.length := by
  obtain ⟨-, ks, he, -⟩ := h
  have := congrArg List.length he
  simp only [List.length_map, List.length_append] at this
  omega

theorem mem_drop_of_le {l : List Effect} {m n : Nat} (h : n ≤ m) {f : Effect} (hf : f ∈ l.drop m) : f ∈ l.drop n := by
  have e : l.drop m = (l.drop n).drop (m - n) := by rw [List.drop_drop]; congr 1; omega
  rw [e] at hf
  exact List.mem_of_mem_drop hf

/-- What (c) reads of the stepping `out` the end of the round obligation leaves after a round settled from `a`, the task
at `ti` (`t` in `a`, `t'` in `out`): where its round no longer runs unanswered it holds no episode, and the episode `t`
held is mooted; it holds no episode, `t`'s, or the one of a round's open (`IsRound`) asked after `a`; and every round's
open asked after `a` is for a round that runs unanswered, whose episode the task holds. -/
def AfterWait (a : Stepping) (ti : Nat) (out : Stepping) : Prop :=
  (Unanswered out.s ti = false → (out.s.tasks.getD ti default).round = 0) ∧
    ((a.s.tasks.getD ti default).round ≠ 0 → Unanswered out.s ti = false →
      Moots (out.effects.drop a.effects.length) (roundMoot a.s.issue (a.s.tasks.getD ti default))) ∧
    ((out.s.tasks.getD ti default).round = 0 ∨
      (out.s.tasks.getD ti default).round = (a.s.tasks.getD ti default).round ∨
      ∃ f ∈ out.effects.drop a.effects.length, IsRound f ∧ f.id = (out.s.tasks.getD ti default).round) ∧
    (∀ f ∈ out.effects.drop a.effects.length, IsRound f →
      Unanswered out.s ti = true ∧ (out.s.tasks.getD ti default).round = f.id)

/-- The end of the round obligation after a stepping that keeps `a`'s keys and asks no round. -/
theorem endRound_kept (a Z : Stepping) (ti : Nat) (hti : ti < a.s.tasks.length) (hZ : KN a Z) :
    AfterWait a ti (endRound Z ti) := by
  have hZl : Z.s.tasks.length = a.s.tasks.length := hZ.1.1
  have htZ : ti < Z.s.tasks.length := by omega
  obtain ⟨huo, -, -, h0, hm, hu⟩ := endRound_round Z ti htZ
  obtain ⟨hid, hround⟩ := KeysKept.getD hZ.1 ti
  have hiss : Z.s.issue = a.s.issue := hZ.2.1
  have hO : NR (a.effects.map km) a.s.issue (endRound Z ti) := NR.endRound hZ.2
  have hlen : (a.effects.map km).length = a.effects.length := List.length_map _
  refine ⟨fun hp => h0 (huo.symm.trans hp), fun hr hp => ?_, ?_, fun f hf hk => absurd hk (NR.not_round hO hlen hf)⟩
  · obtain ⟨f, hf, hk, hmo⟩ := hm (huo.symm.trans hp) (by rw [hround]; exact hr)
    have hle : a.effects.length ≤ Z.effects.length := by
      have := NR.length_le hZ.2
      rw [hlen] at this
      exact this
    refine ⟨f, mem_drop_of_le hle hf, hk, ?_⟩
    rw [hmo]
    unfold roundMoot
    rw [hiss, hid, hround]
  · cases hc : Unanswered Z.s ti
    · exact Or.inl (h0 hc)
    · obtain ⟨-, hr'⟩ := hu hc
      exact Or.inr (Or.inl (hr'.trans hround))

/-- The end of the round obligation after a round effect `f` was asked last, from a stepping `Y` that keeps `a`'s keys
and asks no round, where the round runs unanswered: it changes nothing. -/
theorem endRound_fired (a Y Z : Stepping) (ti : Nat) (f : Effect) (hY : KN a Y)
    (hZt : Z.s.tasks.getD ti default = { Y.s.tasks.getD ti default with round := f.id })
    (hZl : ti < Z.s.tasks.length) (hu : Unanswered Y.s ti = true) (ho : Z.s.owed = Y.s.owed)
    (hr : Z.s.rows = Y.s.rows) (hp : Z.s.pullRequest = Y.s.pullRequest) (hl : Z.s.linked = Y.s.linked)
    (hZe : Z.effects = Y.effects ++ [f]) (hf : IsRound f) : AfterWait a ti (endRound Z ti) := by
  have hZu : Unanswered Z.s ti = true := (unanswered_congr hZt ho hr hp hl).trans hu
  have hout : endRound Z ti = Z := ((endRound_round Z ti hZl).2.2.2.2.2 hZu).1
  rw [hout]
  have hle : a.effects.length ≤ Y.effects.length := by
    have := NR.length_le hY.2
    rwa [List.length_map] at this
  have hdrop : Z.effects.drop a.effects.length = Y.effects.drop a.effects.length ++ [f] := by
    rw [hZe, List.drop_append_of_le_length hle]
  refine ⟨fun hp => ?_, fun _ hp => ?_, Or.inr (Or.inr ⟨f, ?_, hf, ?_⟩), fun g hg hk => ?_⟩
  · rw [hZu] at hp; exact absurd hp (by decide)
  · rw [hZu] at hp; exact absurd hp (by decide)
  · rw [hdrop]; exact List.mem_append_right _ (List.mem_singleton_self _)
  · rw [hZt]
  · rw [hdrop] at hg
    rcases List.mem_append.mp hg with hg | hg
    · exact absurd hk (NR.not_round hY.2 (List.length_map _) hg)
    · rw [List.mem_singleton.mp hg, hZt]
      exact ⟨hZu, rfl⟩

/-- The end of the round obligation after a round settled from `a` (`OpensLast`). -/
theorem endRound_opensLast (a Z : Stepping) (ti : Nat) (hti : ti < a.s.tasks.length) (hc : OpensLast a ti Z) :
    AfterWait a ti (endRound Z ti) := by
  rcases hc with hZ | ⟨Y, b, hY, rfl⟩
  · exact endRound_kept a Z ti hti hZ
  rcases roundOpens_cases Y ti b with e | ⟨hu, e⟩
  · rw [e]
    exact endRound_kept a Y ti hti hY
  · rw [e]
    have htY : ti < Y.s.tasks.length := by have := hY.1.1; omega
    exact endRound_fired a Y _ ti { roundEffect Y.s (Y.s.tasks.getD ti default) with id := Y.s.lastEffect + 1 } hY
      (getD_set_self htY) (by simpa [putTask] using htY) hu rfl rfl rfl rfl rfl ⟨rfl, rfl⟩

/-- CoreDeletions-2's 4acf7572 (Go `approval.go:676-701` at ee7c1f79): after a pull-request event `roundAfter` asks no
`read_merge_state`, at any fact, whatever the round's settle does: the engine's `askMergeState` asks each read a fact
owes until S3b moves the read request to the core, and two askers would read GitHub twice. Restated from
`roundAfter_answer_no_read`, which held only at GitHub's own answer (`CauseMergeState`, CoreDeletions gap 9). -/
theorem roundAfter_asks_no_read (st : Stepping) (ti : Nat) (by_ : String) :
    NoRead (st.effects.map km) st.s.issue (roundAfter st ti by_) := by
  have h : NoRead (st.effects.map km) st.s.issue st := ⟨rfl, [], by simp, by simp⟩
  obtain ⟨Z, e, hZ⟩ := roundAfter_eq st ti by_
  rw [e]
  refine NoRead.endRound ?_
  rcases hZ with hZ | ⟨X, row, b, at', c, n, w, hX, hZ⟩
  · rw [hZ]
    exact h
  · rw [hZ]
    refine NoRead.settleRound ?_
    rcases hX with hX | ⟨r, hX⟩
    · rw [hX]
      exact h
    · rw [hX]
      exact NoRead.mk h rfl rfl

/-- The pull request event settles the round of its task (S3's widened event, `roundEvent`'s `roundAfter`): the event
names a task of the state and a cause; the cause is not the expiry of a deferred merge-state read (`roundEvent`'s
first case, which only tells the owner why a standing round is stuck and settles nothing); it is no review and no fact
only the review round reads of a task whose round neither stands nor is held (`roundEvent`'s guard: such an event
changes nothing); the task is not at implementing with a change of its pull request (the implementing gate's own
event, `pullRequestEvent`, which settles no round, as does the event of cause ""); and it is not a passed task whose
work is on main (`roundEvent` writes the round's own record there and settles nothing: no step changes such a task
except to close it, LEGION 2026-12-17 22:52Z).

Restated for c2101c3a (old form `SettlesRoundBefore`: any cause but "", and only a fact the round alone reads stopped
outside a round). Go `roundEvent` (`core/workflow/approval.go:613-623` at c2101c3a) returns at the expiry
(`CauseDeferredReviewExpired`, `settlesRound_before_expiry`; the planted fault `Faults/ExpiryActsAsChange.lean`), and
a review where no round stands or is held returns unchanged (`settlesRound_before_review`; the planted fault
`Faults/ReviewOutsideRoundDecides.lean`): at either the task keeps the episode its round no longer runs for. -/
def SettlesRound (s : State) (p : PullRequestEvent) : Prop :=
  (taskIndex s.tasks p.task).2 = true ∧ p.cause ≠ "" ∧ p.cause ≠ CauseDeferredReviewExpired ∧
    ((p.cause == CauseReview || roundOnly p.cause) &&
      !roundStands (s.tasks.getD (taskIndex s.tasks p.task).1 default) &&
      !roundHeld (s.tasks.getD (taskIndex s.tasks p.task).1 default)) = false ∧
    ¬ (standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) = Implementing ∧ p.cause ≠ CauseReview) ∧
    ¬ (onMain (s.tasks.getD (taskIndex s.tasks p.task).1 default) = true ∧
      stepsPassed (s.tasks.getD (taskIndex s.tasks p.task).1 default) = true)

instance (s : State) (p : PullRequestEvent) : Decidable (SettlesRound s p) := by unfold SettlesRound; infer_instance

theorem pullRequestStep_settles (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : SettlesRound s p)
    (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ Y b, KN { s, effects := [], «at» := at_ } Y ∧
      pullRequestStep s at_ p =
        ((roundAfter Y (taskIndex s.tasks p.task).1 b).s, (roundAfter Y (taskIndex s.tasks p.task).1 b).effects) := by
  obtain ⟨hf, hc, hx, hk, hi, hm⟩ := h
  have hti := taskIndex_bound hf
  have hc' : (p.cause == "") = false := by simpa using hc
  have hx' : (p.cause == CauseDeferredReviewExpired) = false := by simpa using hx
  have hi' : (standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) == Implementing &&
      p.cause != CauseReview) = false := by
    rcases Classical.em (standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) = Implementing) with h1 | h1
    · have h2 : p.cause = CauseReview := Classical.byContradiction fun h2 => hi ⟨h1, h2⟩
      simp [h2]
    · rw [beq_eq_false_iff_ne.mpr h1]
      rfl
  have hm' : (onMain (s.tasks.getD (taskIndex s.tasks p.task).1 default) &&
      stepsPassed (s.tasks.getD (taskIndex s.tasks p.task).1 default)) = false := by
    cases h1 : onMain (s.tasks.getD (taskIndex s.tasks p.task).1 default) <;>
      cases h2 : stepsPassed (s.tasks.getD (taskIndex s.tasks p.task).1 default) <;> simp_all
  have hR : NR (([] : List Effect).map km) s.issue { s, effects := [], «at» := at_ } :=
    ⟨rfl, [], by simp, by simp⟩
  unfold pullRequestStep
  rw [ite_eq_right (by rw [hc']; decide)]
  ro_unfold [Workflow.roundEvent]
  simp only [hf, hx', hk, hi', hm', Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  refine ⟨_, _, ?_, rfl⟩
  split
  · exact ⟨KK.reviewOn (KeysKept.refl _) hN hti, NR.reviewOn hR⟩
  · exact ⟨KK.changeOn (KeysKept.refl _), NR.changeOn hR⟩

theorem step_pull (s : State) (e : Event) (h : e.kind = EventPullRequest) :
    step s e = pullRequestStep s e.«at» e.pullRequest := by
  have h1 : (EventPullRequest == EventReport) = false := by decide
  have h2 : (EventPullRequest == EventDelivered) = false := by decide
  unfold step
  rw [h]
  simp only [h1, h2, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte]

/-- (c) at a pull request event that settles a round, the output `out` of the step from `s`, its task at `ti` (`t`
before, `t'` after): where its round no longer runs unanswered (`Unanswered`), it holds no episode; an episode `t`
held is then mooted among the step's effects, naming that episode; and every round's open (`IsRound`) the step asked
is for a round that runs unanswered, whose episode the task holds. -/
def PullRequestRoundOK (s : State) (ti : Nat) (out : State × List Effect) : Prop :=
  (Unanswered out.1 ti = false → (out.1.tasks.getD ti default).round = 0) ∧
    ((s.tasks.getD ti default).round ≠ 0 → Unanswered out.1 ti = false →
      Moots out.2 (roundMoot s.issue (s.tasks.getD ti default))) ∧
    (∀ f ∈ out.2, IsRound f →
      Unanswered out.1 ti = true ∧ (out.1.tasks.getD ti default).round = f.id)

/-- (c) at the reviewer's completion, `out` the stepping the completion's lines of `report` leave from `st`, its task at
`ti` (`t'`): where its round no longer runs unanswered, it holds no episode; it holds no episode or the one of the
round's open (`IsRound`) this completion asked (the episode it held before is cleared, `clearRound`, and `report`
closes it `answered` last since c2101c3a); and every round's open asked is for a round that runs unanswered, whose
episode the task holds. -/
def CompletionRoundOK (st : Stepping) (ti : Nat) (out : Stepping) : Prop :=
  (Unanswered out.s ti = false → (out.s.tasks.getD ti default).round = 0) ∧
    ((out.s.tasks.getD ti default).round = 0 ∨
      ∃ f ∈ out.effects.drop st.effects.length, IsRound f ∧ f.id = (out.s.tasks.getD ti default).round) ∧
    (∀ f ∈ out.effects.drop st.effects.length, IsRound f →
      Unanswered out.s ti = true ∧ (out.s.tasks.getD ti default).round = f.id)

theorem pullRequestStep_round (s : State) (at_ : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (h : SettlesRound s p) :
    PullRequestRoundOK s (taskIndex s.tasks p.task).1 (pullRequestStep s at_ p) := by
  have hti := taskIndex_bound h.1
  obtain ⟨Y, b, hY, he⟩ := pullRequestStep_settles s at_ p h hN
  obtain ⟨Z, hZ, hc⟩ := roundAfter_cases { s, effects := [], «at» := at_ } Y _ b hY hN hti
  rw [he, hZ]
  obtain ⟨h1, h2, -, h4⟩ := endRound_opensLast { s, effects := [], «at» := at_ } Z (taskIndex s.tasks p.task).1 hti hc
  exact ⟨h1, h2, h4⟩

theorem map_set_getD {α β : Type} [Inhabited α] (l : List α) (f : α → β) (i : Nat) :
    (l.map f).set i (f (l.getD i default)) = l.map f := by
  apply List.ext_getElem (by simp)
  intro n h1 h2
  rw [List.getElem_set]
  split
  · rename_i hn
    subst hn
    have hl : i < l.length := by simpa using h2
    simp [List.getD_eq_getElem?_getD, hl]
  · rfl

/-- What `clearRound` leaves (`clearRound_snd`; since c2101c3a it hands back the episode it answered beside the
stepping): the effects, the issue and the task ids as they were, and no episode held by the task at `ti`. -/
theorem clearRound_parts (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length) :
    (clearRound st ti).2.effects = st.effects ∧ (clearRound st ti).2.s.issue = st.s.issue ∧
      (clearRound st ti).2.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ((clearRound st ti).2.s.tasks.getD ti default).round = 0 := by
  rw [clearRound_snd]
  by_cases h : ((st.s.tasks.getD ti default).round == 0) = true
  · rw [if_pos h]
    exact ⟨rfl, rfl, rfl, by simpa using h⟩
  · rw [if_neg h]
    refine ⟨rfl, rfl, ?_, ?_⟩
    · show (st.s.tasks.set ti { st.s.tasks.getD ti default with round := 0 }).map (·.id) = _
      rw [List.map_set]
      exact map_set_getD st.s.tasks (·.id) ti
    · show ((st.s.tasks.set ti { st.s.tasks.getD ti default with round := 0 }).getD ti default).round = 0
      rw [getD_set_self hti]

theorem completion_round (st : Stepping) (ti : Nat) (row : Row) («at» : Core.Time) (c : Handoff) (n : Notice)
    (w : StepRecord) (hN : (st.s.tasks.map (·.id)).Nodup) (hti : ti < st.s.tasks.length) :
    CompletionRoundOK st ti (endRound (settleRound (clearRound st ti).2 ti row byCompletion «at» c n w) ti) := by
  obtain ⟨hCe, -, hCids, hC0⟩ := clearRound_parts st ti hti
  have hCN : ((clearRound st ti).2.s.tasks.map (·.id)).Nodup := by rw [hCids]; exact hN
  have hCt : ti < (clearRound st ti).2.s.tasks.length := by
    have := congrArg List.length hCids
    simp only [List.length_map] at this
    omega
  have hc := settleRound_cases (clearRound st ti).2 (clearRound st ti).2 ti row byCompletion «at» c n w
    (KN.refl _) hCN hCt
  obtain ⟨h1, -, h3, h4⟩ := endRound_opensLast (clearRound st ti).2 _ ti hCt hc
  rw [hCe] at h3 h4
  refine ⟨h1, ?_, h4⟩
  rcases h3 with h3 | h3 | h3
  · exact Or.inl h3
  · exact Or.inl (h3.trans hC0)
  · exact Or.inr h3

/-! ## Witnesses: each branch of (c) is reached

Issue `LEG-7` with one task `a` on a line of three steps: implement (place 1), review (place 2, role `reviewer`) and
merge (place 3); its own pull request `acme/app#7` open at `h2` (the shape of `Witnesses/Round.lean`, built here so
this module imports only the copy). -/

namespace Witness

def lineStep (phase : Phase) (role : String) (implements : Bool) (type : String) : LineStep :=
  { (default : LineStep) with phase, role, claim := "LEG-7/" ++ role, implements, type }

def implementer : LineStep := lineStep Implementing Implementer true TypeImplementation
def reviewer : LineStep := lineStep Reviewing Reviewer false TypeReview
def merger : LineStep := lineStep Merging Merger false ""

/-- Implement (1), review (2), merge (3). -/
def line : List LineStep := [implementer, reviewer, merger]

def reviewerClaim : String := "LEG-7/" ++ Reviewer

/-- Task `a` at its review, holding the episode `round`. -/
def task (round : Int64) : Task := { (default : Task) with id := "a", line, «at» := 2, state := TaskRunning, round }

/-- The given run of `role`'s step at `place`, entry 1. -/
def run (place : Int64) (role : String) : Run :=
  { (default : Run) with task := "a", place, role, claim := "LEG-7/" ++ role, entry := 1, given := true }

/-- Task `a`'s own pull request, open at `h2`, GitHub's merge state of it `mergeState`. -/
def pull (mergeState : String) : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h2", repo := "acme/app", number := 7, mergeState }

/-- The reviewer's row at place 2, completed at `h2`, no decision. -/
def reviewRow : Row :=
  { (default : Row) with task := "a", place := 2, role := Reviewer, claim := reviewerClaim, commit := "h2",
                         record := "rec", completed := 200 }

/-- Issue `LEG-7`, task `a` holding `round`, its own pull request `pr`, the reviewer's rows `rows`. -/
def state (round : Int64) (pr : PullRequest) (rows : List Row) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 3, owner := "LEG-7/architect",
    tasks := [task round], runs := [run 1 Implementer, run 2 Reviewer], pullRequest := pr, rows }

/-- Its own pull request at the head GitHub reports conflicting. -/
def conflictPull : PullRequest := { pull "clean" with conflictingHead := "h2" }

/-- The reviewer's report of entry 1 at `h2`. -/
def reviewerReport : Report :=
  { (default : Report) with
    key := "reviewer-1", claim := reviewerClaim, role := Reviewer, task := "a", generation := 3,
    serving := 3, entry := 1, commit := "h2", body := "{}", record := "rec", version := 1,
    session := "s" }

/-- A review of `acme/app#7` at `h2` of `state`, by the review App for the reviewer's claim and entry 1. -/
def review (state : String) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 11, state, head := "h2", byApp := true,
                            claim := reviewerClaim, entry := 1, submitted := 100 }

/-- The review event of `rv` on task `a`. -/
def reviewEvent (rv : Review) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := pull "", tells := false, cause := CauseReview, review := rv }

/-- A change of task `a`'s own pull request that decides nothing (its checks). -/
def changeEvent : Event :=
  NewPullRequest 300 { task := "a", pullRequest := pull "", tells := false, cause := "checks" }

/-- The task holding episode 7, its reviewer completed at `h2` with no decision, GitHub's merge state not read. -/
def open7 : State := state 7 (pull "") [reviewRow]

/-- Task `a` at its merge (3), still holding episode 7, its reviewer completed at `h2` with no decision. -/
def merge7 : State := { open7 with tasks := [{ task 7 with «at» := 3 }] }

/-- The expiry of the deferred merge-state read of task `a`'s own pull request. -/
def expiryEvent : Event :=
  NewPullRequest 300 { task := "a", pullRequest := pull "", tells := false, cause := CauseDeferredReviewExpired }

/-- A request for changes on task `a`'s own pull request by the review App for the reviewer's claim. -/
def changesEvent : Event := reviewEvent (review DecisionChangesRequested)

end Witness

open Witness

/-- (c), the completion whose round waits on GitHub: the reviewer's completion at the head GitHub reports conflicting
defers its notice to GitHub's merge state; the task held episode 5 from an earlier completion. After the step it
holds none, its round waits on GitHub, and the step asked the read of the merge state, then closed episode 5
`answered` as its last effect: no round's open.

Restated for c2101c3a (old form: the step's effects were the read alone, `out.2.map (·.kind) =
[EffectReadMergeState]`, refuted by `witness_completion_waits_before`): `report` closes the episode its completion
cleared, kind `round`, `answered`, after every other effect (Go `core/workflow/step.go:293-299` at c2101c3a; the
planted fault `Faults/RoundCloseRouted.lean`). -/
theorem witness_completion_waits :
    let s := state 5 conflictPull []
    let out := step s (NewReport 200 reviewerReport)
    roundWaits out.1 (out.1.tasks.getD 0 default) = true ∧ (out.1.tasks.getD 0 default).round = 0 ∧
      out.2.map (·.kind) = [EffectReadMergeState, EffectClose] ∧
      out.2.getLast?.map (·.close) = some
        { kind := ObligationRound, subject := roundSubject s.issue "a", episode := 5, outcome := Core.Answered } := by
  decide +kernel

/-- `witness_completion_waits` before c2101c3a, refuted: the step's effects are no longer the read of the merge state
alone, since `report` now closes the episode it cleared. -/
theorem witness_completion_waits_before :
    (step (state 5 conflictPull []) (NewReport 200 reviewerReport)).2.map (·.kind) ≠ [EffectReadMergeState] := by
  decide +kernel

/-- Main's moot at the completion, refuted: the episode 5 the task held before the reviewer's completion is not
mooted among the step's effects. It is cleared (`clearRound`), and since c2101c3a `report` closes it `answered` as its
last effect (`witness_completion_waits`), so (c) states the clear at the completion, the moot at the pull request
event. -/
theorem completion_clears_without_moot :
    let s := state 5 conflictPull []
    let out := step s (NewReport 200 reviewerReport)
    (s.tasks.getD 0 default).round = 5 ∧ (out.1.tasks.getD 0 default).round = 0 ∧
      ¬ Moots out.2 (roundMoot s.issue (s.tasks.getD 0 default)) := by
  decide +kernel

/-- (c), the completion whose round runs unanswered: no decision, the head not conflicting: the step opens the round
obligation (`IsRound`), the task holds its id, and the round stands and does not wait on GitHub. -/
theorem witness_completion_opens :
    let out := step (state 0 (pull "clean") []) (NewReport 200 reviewerReport)
    (out.1.tasks.getD 0 default).round ≠ 0 ∧ roundStands (out.1.tasks.getD 0 default) = true ∧
      roundWaits out.1 (out.1.tasks.getD 0 default) = false ∧
      ∃ f ∈ out.2, IsRound f ∧ f.id = (out.1.tasks.getD 0 default).round := by
  decide +kernel

/-- (c), a review event that approves the head so the round waits on GitHub: the episode 7 the task held is mooted,
the task holds none, and the step asks the read of the merge state. -/
theorem witness_review_waits :
    let e := reviewEvent (review DecisionApproved)
    let out := step open7 e
    (open7.tasks.map (·.id)).Nodup ∧ SettlesRound open7 e.pullRequest ∧
      roundWaits out.1 (out.1.tasks.getD 0 default) = true ∧ (out.1.tasks.getD 0 default).round = 0 ∧
      Moots out.2 (roundMoot open7.issue (open7.tasks.getD 0 default)) := by
  decide +kernel

/-- (c), a review event at which a decision at the head returns the task (a request for changes): it no longer stands
at its round, holds no episode, and the episode 7 is mooted. -/
theorem witness_review_returns :
    let e := reviewEvent (review DecisionChangesRequested)
    let out := step open7 e
    SettlesRound open7 e.pullRequest ∧ roundStands (out.1.tasks.getD 0 default) = false ∧
      (out.1.tasks.getD 0 default).round = 0 ∧ Moots out.2 (roundMoot open7.issue (open7.tasks.getD 0 default)) := by
  decide +kernel

/-- (c), a round still running unanswered: a change of the pull request that decides nothing leaves the round standing
and not waiting on GitHub; the task keeps episode 7, and nothing moots it. -/
theorem witness_running_keeps :
    let out := step open7 changeEvent
    SettlesRound open7 changeEvent.pullRequest ∧ roundStands (out.1.tasks.getD 0 default) = true ∧
      roundWaits out.1 (out.1.tasks.getD 0 default) = false ∧ (out.1.tasks.getD 0 default).round = 7 ∧
      ¬ Moots out.2 (roundMoot open7.issue (open7.tasks.getD 0 default)) := by
  decide +kernel

/-- `SettlesRound` before c2101c3a: any cause but "", and only a fact the review round alone reads (`roundOnly`) stops
outside a round that neither stands nor is held. -/
def SettlesRoundBefore (s : State) (p : PullRequestEvent) : Prop :=
  (taskIndex s.tasks p.task).2 = true ∧ p.cause ≠ "" ∧
    (roundOnly p.cause && !roundStands (s.tasks.getD (taskIndex s.tasks p.task).1 default) &&
      !roundHeld (s.tasks.getD (taskIndex s.tasks p.task).1 default)) = false ∧
    ¬ (standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) = Implementing ∧ p.cause ≠ CauseReview) ∧
    ¬ (onMain (s.tasks.getD (taskIndex s.tasks p.task).1 default) = true ∧
      stepsPassed (s.tasks.getD (taskIndex s.tasks p.task).1 default) = true)

instance (s : State) (p : PullRequestEvent) : Decidable (SettlesRoundBefore s p) := by
  unfold SettlesRoundBefore; infer_instance

/-- (c) at the pull request event under `SettlesRoundBefore`, refuted at the expiry of a deferred merge-state read: Go
`roundEvent` returns there (`core/workflow/approval.go:613-620` at c2101c3a), so task `a` at its merge keeps episode 7
though its round no longer runs unanswered. -/
theorem settlesRound_before_expiry :
    ¬ ∀ (s : State) (e : Event), e.kind = EventPullRequest → (s.tasks.map (·.id)).Nodup →
      SettlesRoundBefore s e.pullRequest →
        PullRequestRoundOK s (taskIndex s.tasks e.pullRequest.task).1 (step s e) := by
  intro h
  have hw : (merge7.tasks.map (·.id)).Nodup ∧ SettlesRoundBefore merge7 expiryEvent.pullRequest ∧
      Unanswered (step merge7 expiryEvent).1 (taskIndex merge7.tasks expiryEvent.pullRequest.task).1 = false ∧
      ((step merge7 expiryEvent).1.tasks.getD (taskIndex merge7.tasks expiryEvent.pullRequest.task).1
        default).round ≠ 0 := by
    decide +kernel
  obtain ⟨hp, -, -⟩ := h merge7 expiryEvent rfl hw.1 hw.2.1
  exact hw.2.2.2 (hp hw.2.2.1)

/-- (c) at the pull request event under `SettlesRoundBefore`, refuted at a review where no round stands or is held:
Go `roundEvent` returns the state unchanged there (`core/workflow/approval.go:621-623` at c2101c3a), so task `a` at its
merge keeps episode 7 though its round no longer runs unanswered. -/
theorem settlesRound_before_review :
    ¬ ∀ (s : State) (e : Event), e.kind = EventPullRequest → (s.tasks.map (·.id)).Nodup →
      SettlesRoundBefore s e.pullRequest →
        PullRequestRoundOK s (taskIndex s.tasks e.pullRequest.task).1 (step s e) := by
  intro h
  have hw : (merge7.tasks.map (·.id)).Nodup ∧ SettlesRoundBefore merge7 changesEvent.pullRequest ∧
      Unanswered (step merge7 changesEvent).1 (taskIndex merge7.tasks changesEvent.pullRequest.task).1 = false ∧
      ((step merge7 changesEvent).1.tasks.getD (taskIndex merge7.tasks changesEvent.pullRequest.task).1
        default).round ≠ 0 := by
    decide +kernel
  obtain ⟨hp, -, -⟩ := h merge7 changesEvent rfl hw.1 hw.2.1
  exact hw.2.2.2 (hp hw.2.2.1)

/-! ## The settle of the attestations: a rejoin moots the episode it moves off its round

On a plan whose tasks attest, `report` settles the attestations after the completion's lines (`settleAttestations`),
and so does every settle event. There a task whose join of its inputs is not current rejoins from its first attesting
place (`rejoinAttester`): since 2026-12-19 04:22Z (Attest.lean) it moots the episode it held and clears it. -/

/-- A rejoin leaves the task as it was, or holds no episode after it, the one it held mooted among the new effects. -/
theorem rejoinAttester_round (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length) :
    rejoinAttester st ti = st ∨
      (((rejoinAttester st ti).s.tasks.getD ti default).round = 0 ∧
        ((st.s.tasks.getD ti default).round ≠ 0 →
          Moots ((rejoinAttester st ti).effects.drop st.effects.length)
            (roundMoot st.s.issue (st.s.tasks.getD ti default)))) := by
  obtain ⟨l, hl⟩ := mootOwed_prefix st (fun o => o.task == (st.s.tasks.getD ti default).id) Core.EntrySuperseded
  have htM : ti < (mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id) Core.EntrySuperseded).s.tasks.length := by
    rw [mootOwed_tasks]; exact hti
  ro_unfold [Workflow.rejoinAttester]
  dsimp only
  split
  · exact Or.inl rfl
  · right
    split
    · rename_i _ hr
      rw [clearRejoinedRound_eq_ro]
      refine ⟨getD_set_self htM ▸ rfl, fun _ => ?_⟩
      have hiss : (mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id) Core.EntrySuperseded).s.issue =
          st.s.issue := (NR.mootOwed (K := st.effects.map km) (I := st.s.issue) ⟨rfl, [], by simp, by simp⟩).1
      let mootEff : Effect := { (default : Effect) with
        kind := EffectMoot, moot := roundMoot st.s.issue (st.s.tasks.getD ti default),
        id := (mootOwed st (fun o => o.task == (st.s.tasks.getD ti default).id) Core.EntrySuperseded).s.lastEffect + 1 }
      refine ⟨mootEff, ?_, rfl, rfl⟩
      show _ ∈ ((mootOwed st _ _).effects ++ [_] ++ [_]).drop st.effects.length
      rw [← hl, List.append_assoc, List.append_assoc, List.drop_left]
      refine List.mem_append_right _ (List.mem_append_left _ ?_)
      rw [List.mem_singleton]
      rw [hiss]
      rfl
    · rename_i _ hr
      rw [clearRejoinedRound_eq_ro]
      refine ⟨getD_set_self htM ▸ rfl, fun h => absurd (bne_iff_ne.mpr h) (by simpa using hr)⟩

namespace Witness

def tester : LineStep := { lineStep Testing Tester false TypeTesting with attests := true }

/-- Task `b` implements and passed at head `hb`; task `a`, which needs `b`, tests (place 1, attesting), reviews (place
2) and merges (place 3), and stands at its review holding episode 7, its join of `b` not current. -/
def taskB : Task :=
  { (default : Task) with
    id := "b", line := [implementer], «at» := 1, state := TaskPassed, passedHead := "hb" }

def taskA : Task :=
  { (default : Task) with
    id := "a", line := [tester, reviewer, merger], «at» := 2, state := TaskRunning, needs := ["b"], round := 7 }

def rejoinState : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 3, owner := "LEG-7/architect", attests := true,
    tasks := [taskB, taskA] }

end Witness

/-- The settle of the attestations moves task `a` off its round (it rejoins at its tester's place), moots its episode
7 and clears it. -/
theorem rejoin_moots_episode :
    let X : Stepping := { s := rejoinState, effects := [], «at» := 300 }
    let out := settleAttestations X
    roundStands (X.s.tasks.getD 1 default) = true ∧ (X.s.tasks.getD 1 default).round = 7 ∧
      roundStands (out.s.tasks.getD 1 default) = false ∧ (out.s.tasks.getD 1 default).round = 0 ∧
      Moots out.effects (roundMoot X.s.issue (X.s.tasks.getD 1 default)) := by
  decide +kernel

/-- The same at a settle event (`step`'s `EventSettle`). -/
theorem settle_moots_episode :
    let out := step rejoinState (NewSettle 300)
    roundStands (out.1.tasks.getD 1 default) = false ∧ (out.1.tasks.getD 1 default).round = 0 ∧
      Moots out.2 (roundMoot rejoinState.issue (rejoinState.tasks.getD 1 default)) := by
  decide +kernel

/-! ## The settle of the attestations and the settle event

A rejoin writes its task alone and moots the episode it held (`rejoinAttester_frame`, `rejoinAttester_round`); every
other pass keeps each task's id and episode (`KK`). So through the settle each task keeps its episode or holds none,
the one it held mooted (`RM`); and the event task of the reviewer's completion, whose round runs unanswered, keeps it
running unanswered unless the settle rejoins it (`settle_keeps_unanswered`). -/

theorem rejoinAttester_shape (x : Stepping) (k : Nat) :
    rejoinAttester x k = x ∨ ∃ (t' : Task) (L : Core.EffectID) (rows : List Row) (linked : List PullRequest),
      (rejoinAttester x k).s =
        { (mootOwed x (fun o => o.task == (x.s.tasks.getD k default).id) Core.EntrySuperseded).s with
          tasks := putTask (mootOwed x (fun o => o.task == (x.s.tasks.getD k default).id)
            Core.EntrySuperseded).s.tasks k t', lastEffect := L, rows, linked } ∧
        t'.id = (x.s.tasks.getD k default).id ∧
        (∀ id, id ≠ (x.s.tasks.getD k default).id → ∀ p role, rowAt rows id p role =
          rowAt (mootOwed x (fun o => o.task == (x.s.tasks.getD k default).id) Core.EntrySuperseded).s.rows id p role) ∧
        (linked = (mootOwed x (fun o => o.task == (x.s.tasks.getD k default).id) Core.EntrySuperseded).s.linked ∨
          linked = withoutLinkedDecisions
            (mootOwed x (fun o => o.task == (x.s.tasks.getD k default).id) Core.EntrySuperseded).s.linked) := by
  ro_unfold [Workflow.rejoinAttester]
  dsimp only
  split
  · exact Or.inl rfl
  · right
    have hrows : ∀ (rs : List Row) (tid : String) (pl : Int64) (rl : String), ∀ id, id ≠ tid → ∀ p role,
        rowAt (rs.map fun row => if row.task == tid && row.place == pl && row.role == rl then rejoinedRow row
          else row) id p role = rowAt rs id p role := by
      intro rs tid pl rl id hid p role
      exact rowAt_map_other rs tid pl rl id hid p role
    split
    all_goals
      rw [clearRejoinedRound_eq_ro]
      refine ⟨_, _, _, _, rfl, rfl, hrows _ _ _ _, ?_⟩
      dsimp only
      split
      · exact Or.inr rfl
      · exact Or.inl rfl

/-- A rejoin writes the task at `k` alone, keeping its id; it withdraws starts, clears the rows of its own entered step
and, at a reviewer's step, the linked pull requests' decisions (`clearRejoinedRound`), and writes nothing else a frame
reads. Restated for main's round clear: S3's form read every row and the linked pull requests as kept. -/
theorem rejoinAttester_frame (x : Stepping) (k : Nat) :
    (rejoinAttester x k).s.tasks.length = x.s.tasks.length ∧
      (∀ i, i ≠ k → (rejoinAttester x k).s.tasks.getD i default = x.s.tasks.getD i default) ∧
      ((rejoinAttester x k).s.tasks.getD k default).id = (x.s.tasks.getD k default).id ∧
      (∀ o ∈ (rejoinAttester x k).s.owed, o ∈ x.s.owed) ∧
      (∀ id, id ≠ (x.s.tasks.getD k default).id → ∀ p role,
        rowAt (rejoinAttester x k).s.rows id p role = rowAt x.s.rows id p role) ∧
      (rejoinAttester x k).s.pullRequest = x.s.pullRequest ∧
      ((rejoinAttester x k).s.linked = x.s.linked ∨
        (rejoinAttester x k).s.linked = withoutLinkedDecisions x.s.linked) ∧
      (rejoinAttester x k).s.issue = x.s.issue := by
  obtain ⟨m1, m2, m3, m4, m5, m6⟩ :=
    mootOwed_frame x (fun o => o.task == (x.s.tasks.getD k default).id) Core.EntrySuperseded
  rcases rejoinAttester_shape x k with e | ⟨t', L, rows, linked, e, ht', hrw, hli⟩
  · rw [e]
    exact ⟨rfl, fun _ _ => rfl, rfl, fun _ h => h, fun _ _ _ _ => rfl, rfl, Or.inl rfl, rfl⟩
  · rw [e]
    dsimp only
    refine ⟨by simp only [putTask, List.length_set]; rw [m1], fun i hi => ?_, ?_, m5,
      fun id hid p role => (hrw id hid p role).trans (by rw [m2]), m3, by rw [← m4]; exact hli, m6⟩
    · simp only [putTask]
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hi), ← List.getD_eq_getElem?_getD, m1]
    · simp only [putTask]
      by_cases hk : k < (mootOwed x (fun o => o.task == (x.s.tasks.getD k default).id)
          Core.EntrySuperseded).s.tasks.length
      · rw [getD_set_self hk]
        exact ht'
      · rw [List.set_eq_of_length_le (by omega), m1]

theorem taskIndex_lt_of_mem {l : List Task} {id : String} (h : id ∈ l.map (·.id)) :
    (taskIndex l id).1 < l.length ∧ (taskIndex l id).2 = true := by
  have hs : ∃ k, l.findIdx? (fun t => t.id == id) = some k := by
    rcases hf : l.findIdx? (fun t => t.id == id) with _ | k
    · exfalso
      obtain ⟨u, hu, hid⟩ := List.mem_map.mp h
      rw [List.findIdx?_eq_none_iff] at hf
      have := hf u hu
      simp [hid] at this
    · exact ⟨k, hf⟩
  obtain ⟨k, hk⟩ := hs
  obtain ⟨hkl, -, -⟩ := List.findIdx?_eq_some_iff_getElem.mp hk
  rw [taskIndex_eq, hk]
  exact ⟨hkl, rfl⟩

/-- What one pass of the settle of the attestations does: the finish, then for each task of the finish's snapshot a
rejoin, a move on of a task that runs and waits for its attestation, or nothing.

Restated for c2101c3a (old form: the move on was `moveOn`, `∀ y c n w, Q y → Q (moveOn y … c n w)`): the pass moves
on through `moveOnWithApproval`, which binds the approval of a move from a review step to the pull request its run
names (Go `core/workflow/attest.go:1095-1107` and `step.go:332-359` at c2101c3a; the planted faults
`Faults/ApprovalUnbound.lean` and `Faults/SettleBindsTaskPull.lean`). Each leaf is closed before the data the move
reads (its handoff's word, its pull request, its approved head) is split, so no leaf is walked twice. -/
theorem settlePass_cases (Q : Stepping → Prop) (st : Stepping) (h0 : Q st) (hf : Q (finishAttested st))
    (hr : ∀ t ∈ (finishAttested st).s.tasks, ∀ y, Q y → Q (rejoinAttester y (taskIndex y.s.tasks t.id).1))
    (hm : ∀ t ∈ (finishAttested st).s.tasks, t.state = TaskRunning → t.wait = WaitAttestation →
      ∀ y c n w hd pl, Q y → Q (moveOnWithApproval y (taskIndex y.s.tasks t.id).1 c n w hd pl)) :
    Q (settlePass st) := by
  ro_unfold [Workflow.settlePass]
  split
  · exact h0
  · first
      | refine on_forIn hf ?_
      | refine on_run (on_forIn hf ?_)
      | refine on_bind (on_forIn hf ?_) (fun y hy => hy)
    intro t ht y hy
    try dsimp only
    repeat' (first
      | exact hy
      | exact hr t ht y hy
      | (refine hm t ht ?_ ?_ y _ _ _ _ _ hy <;> simp_all)
      | split)

/-- What the settle of the attestations does: its pass, again until a pass is quiet, each pass the finish, then for
each task of that pass's finish a rejoin, a move on of a task that runs and waits for its attestation, or nothing.
Restated with `settlePass_cases` (old form: the move on was `moveOn`). -/
theorem settleAttestations_cases (Q : Stepping → Prop) (st : Stepping) (h0 : Q st)
    (hf : ∀ x, Q x → Q (finishAttested x))
    (hr : ∀ x, Q x → ∀ t ∈ (finishAttested x).s.tasks, ∀ y, Q y → Q (rejoinAttester y (taskIndex y.s.tasks t.id).1))
    (hm : ∀ x, Q x → ∀ t ∈ (finishAttested x).s.tasks, t.state = TaskRunning → t.wait = WaitAttestation →
      ∀ y c n w hd pl, Q y → Q (moveOnWithApproval y (taskIndex y.s.tasks t.id).1 c n w hd pl)) :
    Q (settleAttestations st) :=
  SettleRepeat.settle_inv Q (fun x hx => settlePass_cases Q x hx (hf x hx) (hr x hx) (hm x hx)) st h0

/-- What the settle's last pass does: for each task of the state it begins with, a return of its last implementation,
a rejoin, or nothing. -/
theorem returnLacking_cases (Q : Stepping → Prop) (st : Stepping) (h0 : Q st)
    (hi : ∀ t ∈ st.s.tasks, ∀ y p why, Q y → Q (returnInput y t.id p why default))
    (hr : ∀ t ∈ st.s.tasks, ∀ y, Q y → Q (rejoinAttester y (taskIndex y.s.tasks t.id).1)) :
    Q (returnLacking st) := by
  ro_unfold [Workflow.returnLacking]
  split
  · exact h0
  · first
      | refine on_forIn h0 ?_
      | refine on_run (on_forIn h0 ?_)
      | refine on_bind (on_forIn h0 ?_) (fun y hy => hy)
    intro t ht y hy
    try dsimp only
    repeat' split
    all_goals first
      | exact hy
      | exact hi t ht y _ _ hy
      | exact hr t ht y hy

/-- From `A`'s tasks, the issue `I` and the effects from `n` on: `x` holds at each index the id of `A`'s task there,
and its episode, or none, the episode `A`'s task held then mooted among `x`'s effects from `n` on. -/
def RM (A : List Task) (I : String) (n : Nat) (x : Stepping) : Prop :=
  n ≤ x.effects.length ∧ x.s.tasks.length = A.length ∧ ∀ k, (x.s.tasks.getD k default).id = (A.getD k default).id ∧
    ((x.s.tasks.getD k default).round = (A.getD k default).round ∨
      ((x.s.tasks.getD k default).round = 0 ∧
        ((A.getD k default).round ≠ 0 → Moots (x.effects.drop n) (roundMoot I (A.getD k default)))))

theorem RM.refl (x : Stepping) (I : String) {n : Nat} (hn : n ≤ x.effects.length) : RM x.s.tasks I n x :=
  ⟨hn, rfl, fun _ => ⟨rfl, Or.inl rfl⟩⟩

theorem RM.ids {A : List Task} {I : String} {n : Nat} {x : Stepping} (h : RM A I n x) :
    x.s.tasks.map (·.id) = A.map (·.id) := by
  apply List.ext_getElem (by simp [h.2.1])
  intro k h1 h2
  simp only [List.getElem_map]
  have hb : k < x.s.tasks.length := by simpa using h1
  have ha : k < A.length := by simpa using h2
  have := (h.2.2 k).1
  simpa [List.getD_eq_getElem?_getD, hb, ha] using this

theorem mem_drop_moots {l : List Effect} {m n : Nat} (h : n ≤ m) {mo : Core.Moot} (hm : Moots (l.drop m) mo) :
    Moots (l.drop n) mo := by
  obtain ⟨f, hf, h1, h2⟩ := hm
  exact ⟨f, mem_drop_of_le h hf, h1, h2⟩

/-- A moot among `x`'s effects from `n` on is among those of a stepping whose effects begin with `x`'s, by kind, moot
and id. -/
theorem NR.moots {I : String} {x y : Stepping} (hR : NR (x.effects.map km) I y) {n : Nat} {m : Core.Moot}
    (h : Moots (x.effects.drop n) m) : Moots (y.effects.drop n) m := by
  obtain ⟨f, hf, hk, hm⟩ := h
  obtain ⟨-, ks, he, -⟩ := hR
  have hn : n ≤ x.effects.length := by
    have := List.length_pos_of_mem hf
    simp only [List.length_drop] at this
    omega
  have h1 : km f ∈ (y.effects.drop n).map km := by
    rw [List.map_drop, he, List.drop_append_of_le_length (by simpa using hn), ← List.map_drop]
    exact List.mem_append_left _ (List.mem_map_of_mem hf)
  obtain ⟨g, hg, hgk⟩ := List.mem_map.mp h1
  refine ⟨g, hg, ?_, ?_⟩
  · have := congrArg (·.1) hgk
    simp only [km] at this
    rw [this, hk]
  · have := congrArg (·.2.2.1) hgk
    simp only [km] at this
    rw [this, hm]

/-- A round's open among `y`'s effects from `n` on was among `x`'s, by kind, open kind and id, where the effects `y`
added are none a round's open. -/
theorem NR.old {I : String} {x y : Stepping} (hR : NR (x.effects.map km) I y) {n : Nat} (hn : n ≤ x.effects.length)
    {f : Effect} (hf : f ∈ y.effects.drop n) (hk : IsRound f) :
    ∃ g ∈ x.effects.drop n, IsRound g ∧ g.id = f.id := by
  obtain ⟨-, ks, he, hks⟩ := hR
  have h1 : km f ∈ (y.effects.drop n).map km := List.mem_map_of_mem hf
  rw [List.map_drop, he, List.drop_append_of_le_length (by simpa using hn), ← List.map_drop] at h1
  rcases List.mem_append.mp h1 with h1 | h1
  · obtain ⟨g, hg, hgk⟩ := List.mem_map.mp h1
    refine ⟨g, hg, ⟨?_, ?_⟩, ?_⟩
    · have := congrArg (·.1) hgk
      simp only [km] at this
      rw [this, hk.1]
    · have := congrArg (·.2.1) hgk
      simp only [km] at this
      rw [this, hk.2]
    · have := congrArg (·.2.2.2) hgk
      simp only [km] at this
      exact this
  · exact absurd hk (hks _ h1)

theorem NR.none {I : String} {y : Stepping} (h : NR [] I y) : ∀ f ∈ y.effects, ¬ IsRound f := by
  intro f hf
  obtain ⟨-, ks, he, hk⟩ := h
  have : km f ∈ y.effects.map km := List.mem_map_of_mem hf
  rw [he, List.nil_append] at this
  exact hk _ this

/-- A pass that keeps each task's id and episode and adds no round effect keeps `RM`. -/
theorem RM.step {A : List Task} {I I' : String} {n : Nat} {x y : Stepping} (h : RM A I n x) (hK : KK x.s.tasks y)
    (hR : NR (x.effects.map km) I' y) : RM A I n y := by
  obtain ⟨hn, hl, hall⟩ := h
  refine ⟨Nat.le_trans hn (by simpa using NR.length_le hR), hK.1.trans hl, fun i => ?_⟩
  obtain ⟨hi1, hi2⟩ := hall i
  obtain ⟨hk1, hk2⟩ := KeysKept.getD hK i
  refine ⟨hk1.trans hi1, ?_⟩
  rw [hk2]
  rcases hi2 with h2 | ⟨h2, h3⟩
  · exact Or.inl h2
  · exact Or.inr ⟨h2, fun hA => NR.moots hR (h3 hA)⟩

/-- A rejoin keeps `RM`: the task it moves holds no episode after, the one it held mooted. -/
theorem RM.rejoin {A : List Task} {I : String} {n : Nat} {x : Stepping} {k : Nat} (h : RM A I n x)
    (hI : x.s.issue = I) (hk : k < x.s.tasks.length) : RM A I n (rejoinAttester x k) := by
  obtain ⟨hn, hl, hall⟩ := h
  have hR : NR (x.effects.map km) x.s.issue (rejoinAttester x k) := NR.rejoinAttester ⟨rfl, [], by simp, by simp⟩
  obtain ⟨f1, f2, f3, -⟩ := rejoinAttester_frame x k
  refine ⟨Nat.le_trans hn (by simpa using NR.length_le hR), f1.trans hl, fun i => ?_⟩
  obtain ⟨hi1, hi2⟩ := hall i
  by_cases hik : i = k
  · subst hik
    rcases rejoinAttester_round x i hk with e | ⟨h0, hm⟩
    · rw [e]
      exact ⟨hi1, hi2⟩
    · refine ⟨f3.trans hi1, Or.inr ⟨h0, fun hA => ?_⟩⟩
      rcases hi2 with hr | ⟨-, hm0⟩
      · have hm' := hm (by rw [hr]; exact hA)
        have e : roundMoot x.s.issue (x.s.tasks.getD i default) = roundMoot I (A.getD i default) := by
          unfold roundMoot
          rw [hI, hi1, hr]
        rw [e] at hm'
        exact mem_drop_moots hn hm'
      · exact NR.moots hR (hm0 hA)
  · rw [f2 i hik]
    refine ⟨hi1, ?_⟩
    rcases hi2 with hr | ⟨hr0, hm0⟩
    · exact Or.inl hr
    · exact Or.inr ⟨hr0, fun hA => NR.moots hR (hm0 hA)⟩

/-- One pass of the settle of the attestations keeps `RM` and adds no round effect. -/
theorem RM.settlePass {A : List Task} {I : String} {n : Nat} {x : Stepping} (h : RM A I n x)
    (hI : x.s.issue = I) (hN : (A.map (·.id)).Nodup) :
    RM A I n (settlePass x) ∧ NR (x.effects.map km) I (settlePass x) := by
  have hids : ∀ y, RM A I n y → (y.s.tasks.map (·.id)).Nodup := fun y hy => by rw [RM.ids hy]; exact hN
  have hS : (finishAttested x).s.tasks.map (·.id) = A.map (·.id) :=
    (KeysKept.ids (KK.finishAttested (A := x.s.tasks) (KeysKept.refl _))).trans (RM.ids h)
  have hlt : ∀ t ∈ (finishAttested x).s.tasks, ∀ y, RM A I n y →
      (taskIndex y.s.tasks t.id).1 < y.s.tasks.length := by
    intro t ht y hy
    refine (taskIndex_lt_of_mem ?_).1
    rw [RM.ids hy, ← hS]
    exact List.mem_map_of_mem ht
  refine settlePass_cases (fun y => RM A I n y ∧ NR (x.effects.map km) I y) x
    ⟨h, hI, [], by simp, by simp⟩ ?_ ?_ ?_
  · exact ⟨RM.step h (KK.finishAttested (KeysKept.refl _)) (NR.finishAttested ⟨rfl, [], by simp, by simp⟩),
      NR.finishAttested ⟨hI, [], by simp, by simp⟩⟩
  · rintro t ht y ⟨hy, hyR⟩
    exact ⟨RM.rejoin hy hyR.1 (hlt t ht y hy), NR.rejoinAttester hyR⟩
  · rintro t ht - - y c n' w hd pl ⟨hy, hyR⟩
    exact ⟨RM.step hy (KK.moveOnWithApproval (KeysKept.refl _) (hids y hy) (hlt t ht y hy))
      (NR.moveOnWithApproval ⟨rfl, [], by simp, by simp⟩), NR.moveOnWithApproval hyR⟩

/-- The settle of the attestations, its pass again until a pass is quiet, keeps `RM` and adds no round effect: each
pass keeps `RM` and adds none to the effects the pass before it left. -/
theorem RM.settleAttestations {A : List Task} {I : String} {n : Nat} {x : Stepping} (h : RM A I n x)
    (hI : x.s.issue = I) (hN : (A.map (·.id)).Nodup) :
    RM A I n (settleAttestations x) ∧ NR (x.effects.map km) I (settleAttestations x) := by
  refine SettleRepeat.settle_inv (fun y => RM A I n y ∧ NR (x.effects.map km) I y) ?_ x
    ⟨h, hI, [], by simp, by simp⟩
  rintro y ⟨hy, hyi, ks, he, hk⟩
  obtain ⟨hy', hi', ks', he', hk'⟩ := RM.settlePass hy hyi hN
  refine ⟨hy', hi', ks ++ ks', ?_, fun k hk'' => (List.mem_append.mp hk'').elim (hk k) (hk' k)⟩
  rw [he', he, List.append_assoc]

theorem RM.returnLacking {A : List Task} {I : String} {n : Nat} {x : Stepping} (h : RM A I n x)
    (hI : x.s.issue = I) : RM A I n (returnLacking x) ∧ NR (x.effects.map km) I (returnLacking x) := by
  have hlt : ∀ t ∈ x.s.tasks, ∀ y, RM A I n y → (taskIndex y.s.tasks t.id).1 < y.s.tasks.length := by
    intro t ht y hy
    refine (taskIndex_lt_of_mem ?_).1
    rw [RM.ids hy, ← RM.ids h]
    exact List.mem_map_of_mem ht
  refine returnLacking_cases (fun y => RM A I n y ∧ NR (x.effects.map km) I y) x ⟨h, hI, [], by simp, by simp⟩ ?_ ?_
  · rintro t - y p why ⟨hy, hyR⟩
    exact ⟨RM.step hy (KK.returnInput (KeysKept.refl _)) (NR.returnInput ⟨rfl, [], by simp, by simp⟩),
      NR.returnInput hyR⟩
  · rintro t ht y ⟨hy, hyR⟩
    exact ⟨RM.rejoin hy hyR.1 (hlt t ht y hy), NR.rejoinAttester hyR⟩

/-! ### The event task of the completion through the settle of the attestations -/

theorem unanswered_parts {s : State} {ti : Nat} (hU : Unanswered s ti = true) :
    (s.tasks.getD ti default).state = TaskRunning ∧ (s.tasks.getD ti default).wait = "" ∧
      roundStands (s.tasks.getD ti default) = true ∧
      (∀ o ∈ s.owed, o.task ≠ (s.tasks.getD ti default).id) ∧ roundWaits s (s.tasks.getD ti default) = false := by
  unfold Unanswered at hU
  simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq, List.all_eq_true, bne_iff_ne, ne_eq] at hU
  obtain ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩ := hU
  exact ⟨h1, h2, h4, h3, h5⟩

theorem unanswered_of {s : State} {ti : Nat} {T : Task} (ht : s.tasks.getD ti default = T)
    (hrun : T.state = TaskRunning) (hwait : T.wait = "") (hstand : roundStands T = true)
    (howed : ∀ o ∈ s.owed, o.task ≠ T.id) (hrw : roundWaits s T = false) : Unanswered s ti = true := by
  unfold Unanswered
  rw [ht]
  have h1 : (s.owed.all fun o => o.task != T.id) = true :=
    List.all_eq_true.mpr fun o ho => bne_iff_ne.mpr (howed o ho)
  rw [h1, hrun, hwait, hstand, hrw]
  decide

/-- The settle's frame of the event task `T` at `ti`: every episode kept or cleared and mooted, the issue kept, and the
task holding no episode or still `T`, owed nothing, its round not waiting on GitHub. -/
abbrev SettleP (B : Stepping) (ti : Nat) (T : Task) (y : Stepping) : Prop :=
  RM B.s.tasks B.s.issue B.effects.length y ∧ y.s.issue = B.s.issue ∧
    ((y.s.tasks.getD ti default).round = 0 ∨
      (y.s.tasks.getD ti default = T ∧ (∀ o ∈ y.s.owed, o.task ≠ T.id) ∧ roundWaits y.s T = false))

set_option maxHeartbeats 1000000 in
/-- Through one pass of the settle of the attestations, the task at `ti` whose round runs unanswered keeps it running
unanswered, or holds no episode: the finish keeps it (it has not passed), another task's rejoin or move on keeps it
(`UW.moveOn`: the settle moves on only a task that waits for its attestation, which `T` does not), and its own rejoin
clears its episode. -/
theorem settlePass_keeps_unanswered (B : Stepping) (ti : Nat) (hN : (B.s.tasks.map (·.id)).Nodup)
    (hti : ti < B.s.tasks.length) (hU : Unanswered B.s ti = true) :
    ((settlePass B).s.tasks.getD ti default).round = 0 ∨ Unanswered (settlePass B).s ti = true := by
  obtain ⟨hrun, hwait, hstand, howed, hrw⟩ := unanswered_parts hU
  generalize hT : B.s.tasks.getD ti default = T at hrun hwait hstand howed hrw
  have hTp : T.state ≠ TaskPassed := by rw [hrun]; decide
  have hAids : ∀ y, SettleP B ti T y → y.s.tasks.map (·.id) = B.s.tasks.map (·.id) := fun y hy => RM.ids hy.1
  have hNy : ∀ y, SettleP B ti T y → (y.s.tasks.map (·.id)).Nodup := fun y hy => by rw [hAids y hy]; exact hN
  have hS := finishAttested_keeps B ti (by rw [hT]; exact hTp)
  have hSids : (finishAttested B).s.tasks.map (·.id) = B.s.tasks.map (·.id) :=
    KeysKept.ids (KK.finishAttested (A := B.s.tasks) (KeysKept.refl _))
  have hlt : ∀ t ∈ (finishAttested B).s.tasks, ∀ y, SettleP B ti T y →
      (taskIndex y.s.tasks t.id).1 < y.s.tasks.length ∧ (taskIndex y.s.tasks t.id).2 = true := by
    intro t ht y hy
    refine taskIndex_lt_of_mem ?_
    rw [hAids y hy, ← hSids]
    exact List.mem_map_of_mem ht
  have hP : SettleP B ti T (settlePass B) := by
    refine settlePass_cases (SettleP B ti T) B ⟨RM.refl B _ (Nat.le_refl _), rfl, Or.inr ⟨hT, howed, hrw⟩⟩
      ?_ ?_ ?_
    · refine ⟨RM.step (RM.refl B _ (Nat.le_refl _)) (KK.finishAttested (KeysKept.refl _))
          (NR.finishAttested ⟨rfl, [], by simp, by simp⟩),
        (NR.finishAttested (K := B.effects.map km) (I := B.s.issue) ⟨rfl, [], by simp, by simp⟩).1,
        Or.inr ⟨hS.1.trans hT, fun o ho => howed o (by rw [hS.2.1] at ho; exact ho), ?_⟩⟩
      rw [roundWaits_of (by rw [hS.2.2.1]) hS.2.2.2.1 hS.2.2.2.2.1]
      exact hrw
    · rintro t ht y ⟨hy, hyi, hyP⟩
      have hk := (hlt t ht y ⟨hy, hyi, hyP⟩).1
      refine ⟨RM.rejoin hy hyi hk, (rejoinAttester_frame y _).2.2.2.2.2.2.2.trans hyi, ?_⟩
      by_cases hki : (taskIndex y.s.tasks t.id).1 = ti
      · rw [hki] at hk ⊢
        rcases rejoinAttester_round y ti hk with e | ⟨h0, -⟩
        · rw [e]
          exact hyP
        · exact Or.inl h0
      · obtain ⟨-, f2, -, f4, f5, f6, f7, -⟩ := rejoinAttester_frame y (taskIndex y.s.tasks t.id).1
        rw [f2 ti (Ne.symm hki)]
        rcases hyP with h0 | ⟨h1, h2, h3⟩
        · exact Or.inl h0
        · have hNy' := hNy y ⟨hy, hyi, Or.inr ⟨h1, h2, h3⟩⟩
          have htiy : ti < y.s.tasks.length := by
            have := congrArg List.length (hAids y ⟨hy, hyi, Or.inr ⟨h1, h2, h3⟩⟩)
            simp only [List.length_map] at this
            omega
          have hTne : T.id ≠ (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).id := by
            intro he
            have e1 := taskIndex_nodup hNy' htiy
            have e2 := taskIndex_nodup hNy' hk
            rw [h1, he] at e1
            rw [e1] at e2
            exact hki (Prod.mk.inj e2).1.symm
          refine Or.inr ⟨h1, fun o ho => h2 o (f4 o ho), ?_⟩
          exact roundWaits_without (f5 T.id hTne _ _) f6 f7 h3
    · rintro t ht - htw y c' n' w' hd pl ⟨hy, hyi, hyP⟩
      obtain ⟨hk, hkf⟩ := hlt t ht y ⟨hy, hyi, hyP⟩
      have hNy' := hNy y ⟨hy, hyi, hyP⟩
      have hK : KK y.s.tasks (moveOnWithApproval y (taskIndex y.s.tasks t.id).1 c' n' w' hd pl) :=
        KK.moveOnWithApproval (KeysKept.refl _) hNy' hk
      refine ⟨RM.step hy hK (NR.moveOnWithApproval ⟨rfl, [], by simp, by simp⟩),
        (NR.moveOnWithApproval (K := y.effects.map km) (I := y.s.issue) ⟨rfl, [], by simp, by simp⟩).1.trans hyi,
        ?_⟩
      rcases hyP with h0 | ⟨h1, h2, h3⟩
      · left
        rw [(KeysKept.getD hK ti).2]
        exact h0
      · right
        have htid : t.id ≠ T.id := by
          intro he
          have hSN : ((finishAttested B).s.tasks.map (·.id)).Nodup := by rw [hSids]; exact hN
          obtain ⟨p, hp, hpt⟩ := List.mem_iff_getElem.mp ht
          have hpg : (finishAttested B).s.tasks.getD p default = t := by
            rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hp]
            exact hpt
          have hSti : (finishAttested B).s.tasks.getD ti default = T := hS.1.trans hT
          have hlS : ti < (finishAttested B).s.tasks.length := by
            have := congrArg List.length hSids
            simp only [List.length_map] at this
            omega
          have e1 := taskIndex_nodup hSN hp
          have e2 := taskIndex_nodup hSN hlS
          rw [hpg, he, ← hSti] at e1
          rw [e1] at e2
          have hpi : p = ti := (Prod.mk.inj e2).1
          rw [hpi] at hpg
          have htT : t = T := hpg.symm.trans hSti
          rw [htT, hwait] at htw
          exact absurd htw (by decide)
        have hid : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).id ≠ T.id := by
          rw [taskIndex_found hkf]
          exact htid
        have hU' : UW y.s.tasks ti T (moveOnWithApproval y (taskIndex y.s.tasks t.id).1 c' n' w' hd pl) :=
          UW.moveOnWithApproval ⟨KeysKept.refl _, h1, h2, h3⟩ hNy' hk (by rw [h1]) hid hTp
        exact ⟨hU'.2.1, hU'.2.2.1, hU'.2.2.2⟩
  obtain ⟨-, -, hfin⟩ := hP
  rcases hfin with h0 | ⟨h1, h2, h3⟩
  · exact Or.inl h0
  · exact Or.inr (unanswered_of h1 hrun hwait hstand h2 h3)

/-- Through the settle of the attestations, its pass again until a pass is quiet, the task at `ti` whose round runs
unanswered keeps it running unanswered, or holds no episode: each pass keeps the task ids and their count, keeps the
round unanswered or clears the episode (`settlePass_keeps_unanswered`), and keeps each task's episode or clears it
(`RM.settlePass`), so a task that holds none after a pass holds none after the next. -/
theorem settle_keeps_unanswered (B : Stepping) (ti : Nat) (hN : (B.s.tasks.map (·.id)).Nodup)
    (hti : ti < B.s.tasks.length) (hU : Unanswered B.s ti = true) :
    ((settleAttestations B).s.tasks.getD ti default).round = 0 ∨ Unanswered (settleAttestations B).s ti = true := by
  refine (SettleRepeat.settle_inv (fun y => (y.s.tasks.map (·.id)).Nodup ∧ ti < y.s.tasks.length ∧
      ((y.s.tasks.getD ti default).round = 0 ∨ Unanswered y.s ti = true)) ?_ B ⟨hN, hti, Or.inr hU⟩).2.2
  rintro y ⟨hyN, hyt, hy⟩
  have hR := (RM.settlePass (RM.refl y y.s.issue (Nat.le_refl _)) rfl hyN).1
  refine ⟨by rw [RM.ids hR]; exact hyN, by rw [hR.2.1]; exact hyt, ?_⟩
  rcases hy with h0 | hu
  · rcases (hR.2.2 ti).2 with e | ⟨e, -⟩
    · exact Or.inl (e.trans h0)
    · exact Or.inl e
  · exact settlePass_keeps_unanswered y ti hyN hyt hu

/-! ### (c) at the end of the completion's step -/

theorem ids_putTask_round (l : List Task) (k : Nat) (r : Int64) :
    (putTask l k { l.getD k default with round := r }).map (·.id) = l.map (·.id) := by
  unfold putTask
  rw [List.map_set]
  exact map_set_getD l (·.id) k

theorem endRound_basics (x : Stepping) (ti : Nat) :
    x.effects.length ≤ (endRound x ti).effects.length ∧ (endRound x ti).s.issue = x.s.issue ∧
      (endRound x ti).s.tasks.map (·.id) = x.s.tasks.map (·.id) := by
  rw [endRound_eq]
  split
  · exact ⟨by simp [emit], rfl, ids_putTask_round _ _ _⟩
  · exact ⟨Nat.le_refl _, rfl, rfl⟩

theorem roundOpens_basics (Y : Stepping) (ti : Nat) (b : String) :
    Y.effects.length ≤ (roundOpens Y ti b).effects.length ∧ (roundOpens Y ti b).s.issue = Y.s.issue ∧
      (roundOpens Y ti b).s.tasks.map (·.id) = Y.s.tasks.map (·.id) := by
  rcases roundOpens_cases Y ti b with e | ⟨-, e⟩
  · rw [e]
    exact ⟨Nat.le_refl _, rfl, rfl⟩
  · rw [e]
    exact ⟨by simp [emit], rfl, ids_putTask_round _ _ _⟩

theorem opensLast_basics {a Z : Stepping} {ti : Nat} (h : OpensLast a ti Z) :
    a.effects.length ≤ Z.effects.length ∧ Z.s.issue = a.s.issue ∧ Z.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
  have kn : ∀ Y, KN a Y → a.effects.length ≤ Y.effects.length ∧ Y.s.issue = a.s.issue ∧
      Y.s.tasks.map (·.id) = a.s.tasks.map (·.id) := fun Y hY =>
    ⟨by simpa using NR.length_le hY.2, hY.2.1, KeysKept.ids hY.1⟩
  rcases h with hZ | ⟨Y, b, hY, rfl⟩
  · exact kn Z hZ
  · obtain ⟨y1, y2, y3⟩ := kn Y hY
    obtain ⟨r1, r2, r3⟩ := roundOpens_basics Y ti b
    exact ⟨Nat.le_trans y1 r1, r2.trans y2, r3.trans y3⟩

/-- (c) at the end of the reviewer's completion, `out` the stepping `report` hands back from `st` (the completion's
lines, then the settle of the attestations), its task at `ti`: where its round no longer runs unanswered, it holds no
episode; and every round's open (`IsRound`) the step asked is held by the task, or mooted in the same step, the moot
naming that episode. -/
def CompletionEndOK (st : Stepping) (ti : Nat) (out : Stepping) : Prop :=
  (Unanswered out.s ti = false → (out.s.tasks.getD ti default).round = 0) ∧
    ∀ f ∈ out.effects.drop st.effects.length, IsRound f →
      (out.s.tasks.getD ti default).round = f.id ∨
        Moots (out.effects.drop st.effects.length)
          { kind := "round", subject := roundSubject st.s.issue (out.s.tasks.getD ti default).id, episode := f.id,
            by_ := Core.NoLongerWanted }

theorem completion_settled (st : Stepping) (ti : Nat) (row : Row) («at» : Core.Time) (c : Handoff) (n : Notice)
    (w : StepRecord) (hN : (st.s.tasks.map (·.id)).Nodup) (hti : ti < st.s.tasks.length) :
    CompletionEndOK st ti
      (settleAttestations (endRound (settleRound (clearRound st ti).2 ti row byCompletion «at» c n w) ti)) := by
  obtain ⟨hCe, hCi, hCids, -⟩ := clearRound_parts st ti hti
  have hCN : ((clearRound st ti).2.s.tasks.map (·.id)).Nodup := by rw [hCids]; exact hN
  have hCt : ti < (clearRound st ti).2.s.tasks.length := by
    have := congrArg List.length hCids
    simp only [List.length_map] at this
    omega
  have hc := settleRound_cases (clearRound st ti).2 (clearRound st ti).2 ti row byCompletion «at» c n w (KN.refl _)
    hCN hCt
  obtain ⟨w1, -, -, w4⟩ := endRound_opensLast (clearRound st ti).2 _ ti hCt hc
  obtain ⟨z1, z2, z3⟩ := opensLast_basics hc
  obtain ⟨b1, b2, b3⟩ := endRound_basics (settleRound (clearRound st ti).2 ti row byCompletion «at» c n w) ti
  rw [hCe] at z1 w4
  generalize endRound (settleRound (clearRound st ti).2 ti row byCompletion «at» c n w) ti = B at w1 w4 b1 b2 b3 ⊢
  have hBe : st.effects.length ≤ B.effects.length := Nat.le_trans z1 b1
  have hBi : B.s.issue = st.s.issue := b2.trans (z2.trans hCi)
  have hBids : B.s.tasks.map (·.id) = st.s.tasks.map (·.id) := b3.trans (z3.trans hCids)
  have hBN : (B.s.tasks.map (·.id)).Nodup := by rw [hBids]; exact hN
  have hBt : ti < B.s.tasks.length := by
    have := congrArg List.length hBids
    simp only [List.length_map] at this
    omega
  obtain ⟨hRM, hNR⟩ := RM.settleAttestations (RM.refl B B.s.issue hBe) rfl hBN
  refine ⟨fun hu => ?_, fun f hf hk => ?_⟩
  · by_cases hB0 : (B.s.tasks.getD ti default).round = 0
    · rcases (hRM.2.2 ti).2 with h | ⟨h, -⟩
      · rw [h, hB0]
      · exact h
    · have hU : Unanswered B.s ti = true := by
        cases e : Unanswered B.s ti
        · exact absurd (w1 e) hB0
        · rfl
      rcases settle_keeps_unanswered B ti hBN hBt hU with h | h
      · exact h
      · rw [h] at hu
        exact absurd hu (by decide)
  · obtain ⟨g, hg, hgk, hgid⟩ := NR.old hNR hBe hf hk
    obtain ⟨-, hgr⟩ := w4 g hg hgk
    rw [hgid] at hgr
    obtain ⟨hid, hr⟩ := hRM.2.2 ti
    rcases hr with hr | ⟨hr0, hm⟩
    · exact Or.inl (hr.trans hgr)
    · by_cases hf0 : f.id = 0
      · exact Or.inl (hr0.trans hf0.symm)
      · right
        have hmo := hm (by rw [hgr]; exact hf0)
        unfold roundMoot at hmo
        rw [hBi, ← hid, hgr] at hmo
        exact hmo

/-! ### (c) at the settle event -/

/-- (c) at the settle event from `s`, `out` the step's output: each task keeps its id, and keeps its episode or holds
none, the episode it held then mooted among the step's effects; and the step opens no round obligation (`IsRound`). -/
def SettleRoundOK (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.length = s.tasks.length ∧
    (∀ k, (out.1.tasks.getD k default).id = (s.tasks.getD k default).id ∧
      ((out.1.tasks.getD k default).round = (s.tasks.getD k default).round ∨
        ((out.1.tasks.getD k default).round = 0 ∧
          ((s.tasks.getD k default).round ≠ 0 → Moots out.2 (roundMoot s.issue (s.tasks.getD k default)))))) ∧
    ∀ f ∈ out.2, ¬ IsRound f

/-- Effects that begin with effects none of which is a round effect, then add none a round effect, hold none. -/
theorem NR.comp {I : String} {x y : Stepping} (hx : NR [] I x) (hy : NR (x.effects.map km) I y) : NR [] I y := by
  obtain ⟨-, ks, he, hk⟩ := hx
  obtain ⟨hi, ks', he', hk'⟩ := hy
  refine ⟨hi, ks ++ ks', ?_, fun k hk'' => (List.mem_append.mp hk'').elim (hk k) (hk' k)⟩
  rw [he', he]
  simp only [List.nil_append]

/-- A stage of the settle after the settle of the attestations that keeps each task's key (`KK`) and adds no round
effect keeps `RM`, and the step's effects still hold no round effect. -/
theorem RM.stage {A : List Task} {I : String} {n : Nat} {x y : Stepping} (h : RM A I n x ∧ NR [] I x)
    (hK : KK x.s.tasks y) (hR : NR (x.effects.map km) x.s.issue y) : RM A I n y ∧ NR [] I y := by
  obtain ⟨hx, hn⟩ := h
  have hR' : NR (x.effects.map km) I y := by
    obtain ⟨hi, hks⟩ := hR
    exact ⟨hi.trans hn.1, hks⟩
  exact ⟨RM.step hx hK hR', NR.comp hn hR'⟩

theorem settle_round (s : State) (at_ : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    SettleRoundOK s (settle s at_) := by
  -- Each stage is generalized once its facts are read, so no unification looks inside a stage: the settle of the
  -- attestations now repeats its pass (`settleRounds`, main's #11227).
  have h1 : RM s.tasks s.issue 0 (settleAttestations { s, effects := [], «at» := at_ }) ∧
      NR [] s.issue (settleAttestations { s, effects := [], «at» := at_ }) :=
    RM.settleAttestations (RM.refl { s, effects := [], «at» := at_ } s.issue (Nat.zero_le _)) rfl hN
  unfold settle
  dsimp only
  generalize settleAttestations { s, effects := [], «at» := at_ } = xa at h1 ⊢
  have nodup : ∀ y, RM s.tasks s.issue 0 y → (y.s.tasks.map (·.id)).Nodup := fun y hy => by
    rw [RM.ids hy]; exact hN
  have h2 := RM.stage h1 (KK.endOverRuns (starting := none) (KeysKept.refl _))
    (NR.endOverRuns ⟨rfl, [], by simp, by simp⟩)
  generalize endOverRuns xa none = xe at h2 ⊢
  have h3 := RM.stage h2 (KK.releaseHeldRetro (KeysKept.refl _) (nodup _ h2.1))
    (NR.releaseHeldRetro ⟨rfl, [], by simp, by simp⟩)
  generalize releaseHeldRetro xe = xr at h3 ⊢
  have h4 := RM.stage h3 (KK.joinCarried (KeysKept.refl _)) (NR.joinCarried ⟨rfl, [], by simp, by simp⟩)
  generalize joinCarried xr = xj at h4 ⊢
  -- ee7c1f79: the start of the carried reruns keeps every task and adds no round effect (`oweRerun`); the family is
  -- named (`P :=`), not left to higher-order unification.
  have h5 := RM.stage h4
    (Rows.oweCarriedReruns_induct (P := KK xj.s.tasks) xj (KeysKept.refl _) (fun _ _ _ hx => KK.oweRerun hx))
    (Rows.oweCarriedReruns_induct (P := NR (xj.effects.map km) xj.s.issue) xj ⟨rfl, [], by simp, by simp⟩
      (fun _ _ _ hx => NR.oweRerun hx))
  generalize oweCarriedReruns xj = xo at h5 ⊢
  obtain ⟨h6, n6⟩ := RM.returnLacking h5.1 h5.2.1
  have n6' := NR.comp h5.2 n6
  generalize returnLacking xo = xl at h6 n6' ⊢
  refine ⟨h6.2.1, fun k => ⟨(h6.2.2 k).1, ?_⟩, NR.none n6'⟩
  rcases (h6.2.2 k).2 with h | ⟨h, hm⟩
  · exact Or.inl h
  · refine Or.inr ⟨h, fun hA => ?_⟩
    have := hm hA
    rw [List.drop_zero] at this
    exact this

theorem step_settle (s : State) (e : Event) (h : e.kind = EventSettle) : step s e = settle s e.«at» := by
  have h1 : (EventSettle == EventReport) = false := by decide
  have h2 : (EventSettle == EventDelivered) = false := by decide
  have h3 : (EventSettle == EventPullRequest) = false := by decide
  have h4 : (EventSettle == EventAgentAvailable) = false := by decide
  have h5 : (EventSettle == EventAwaitAgent) = false := by decide
  unfold step
  rw [h]
  simp only [h1, h2, h3, h4, h5, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte]

/-- (c), INFRA-6532 spec R7 revised 2026-12-19: the round's obligation is open only while the round runs unanswered,
at the step's events that settle a round. A round runs unanswered (`Unanswered`) where the task runs, waits for
nothing and is owed to no one (`roundDue`), stands at its round (`roundStands`), and its round does not wait on GitHub
(`roundWaits`): `openRound`'s guard, whose negation is `endRound`'s (Step.lean, 2026-12-19). Main's wording (the round
waits on GitHub, or the task left its round) is the special case `not_unanswered`.

- After every pull request event that settles a round (`SettlesRound`, from a state whose task ids are distinct, the
  loader's contract), the event's task, where its round no longer runs unanswered (it waits on GitHub; a decision at
  the head moved or returned it; or a decision whose failed inputs return left it waiting at its review), holds no
  episode, and an episode it held before the step is mooted among the step's effects, naming that episode
  (`roundMoot`); and every round's open (`IsRound`) the step asked is for a round that runs unanswered, whose episode
  the task holds (the event opens one only where its cause is the completion's own word, `byCompletion`, which no
  engine fact carries).
- After the reviewer's completion: at the end of its lines (`clearRound`, `settleRound … byCompletion`, `endRound`;
  4acf7572 deleted the round's wait on GitHub, `waitOnGitHub`), the task, where its round no longer runs unanswered,
  holds no episode; it holds none or the one of the round's open this completion asked; and every round's open asked
  is for a round that runs unanswered, whose episode the task holds (`CompletionRoundOK`). At the end of the step,
  after the settle of the attestations that ends `report` (`settleAttestations`), the task, where its round no longer
  runs unanswered, holds no episode, and every round's open the step asked is held by the task or mooted in the same
  step, the moot naming its episode (`CompletionEndOK`; the settle may rejoin the task, which moots the episode,
  `witness_asked_then_rejoined`). The episode the task held before the completion is cleared, not mooted: since
  c2101c3a `report` closes it `answered` as its last effect (Go `core/workflow/step.go:293-299` at c2101c3a;
  `witness_completion_waits`, `completion_clears_without_moot`).
- After every settle event (`EventSettle`), each task keeps its id, and keeps its episode or holds none, the episode
  it held then mooted among the step's effects, naming that episode; and the step opens no round obligation
  (`SettleRoundOK`; a rejoin moves a task off its round and moots its episode, `settle_moots_episode`).

Left out: the implementing gate's own event (cause "", or a change at implementing: `pullRequestEvent` settles no
round), a passed task whose work is on main (`roundEvent` settles nothing there), and since c2101c3a the expiry of a
deferred merge-state read and a review where no round stands or is held (`roundEvent` settles nothing there either;
`settlesRound_before_expiry`, `settlesRound_before_review`), as `SettlesRound` says; and every other event, which
settles no round (a report of another step ends with the same settle of the attestations, whose rejoin moots the
episode it clears, `RM.settleAttestations`). Main's wording of the moot ("a round ≠ 0 it held before the step is
mooted") holds at the pull request event and at the settle event, and not at the completion, where the brief's clear
replaces it (`completion_clears_without_moot`). -/
theorem step_round_open_only_while_unanswered :
    (∀ (s : State) (e : Event), e.kind = EventPullRequest → (s.tasks.map (·.id)).Nodup →
      SettlesRound s e.pullRequest → PullRequestRoundOK s (taskIndex s.tasks e.pullRequest.task).1 (step s e)) ∧
    (∀ (st : Stepping) (ti : Nat) (row : Row) («at» : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord),
      (st.s.tasks.map (·.id)).Nodup → ti < st.s.tasks.length →
      CompletionRoundOK st ti (endRound (settleRound (clearRound st ti).2 ti row byCompletion «at» c n w) ti) ∧
      CompletionEndOK st ti
        (settleAttestations (endRound (settleRound (clearRound st ti).2 ti row byCompletion «at» c n w) ti))) ∧
    (∀ (s : State) (e : Event), e.kind = EventSettle → (s.tasks.map (·.id)).Nodup → SettleRoundOK s (step s e)) :=
  ⟨fun s e he hN h => by rw [step_pull s e he]; exact pullRequestStep_round s e.«at» e.pullRequest hN h,
   fun st ti row at_ c n w hN hti =>
     ⟨completion_round st ti row at_ c n w hN hti, completion_settled st ti row at_ c n w hN hti⟩,
   fun s e he hN => by rw [step_settle s e he]; exact settle_round s e.«at» hN⟩

namespace Witness

/-- Task `a` of `rejoinState` holding no episode, at its review, its reviewer completed at `h2` with no decision, its
own pull request open at `h2`; its join of `b` is not current. -/
def askRejoin : Stepping :=
  { s := { rejoinState with tasks := [taskB, { taskA with round := 0 }], pullRequest := pull "clean",
                            rows := [reviewRow] },
    effects := [], «at» := 200 }

end Witness

/-- The end-of-step clause where the completion opens a round and the settle then rejoins the task: the completion's
lines open the round obligation (`IsRound`) and the task holds its id; after the settle of the attestations the task
holds no episode, and the round's open is mooted in the same step, naming its episode. -/
theorem witness_asked_then_rejoined :
    let B :=
      endRound (settleRound (clearRound askRejoin 1).2 1 reviewRow byCompletion 200 default default default) 1
    let out := settleAttestations B
    (∃ f ∈ B.effects, IsRound f ∧ (B.s.tasks.getD 1 default).round = f.id) ∧
      (out.s.tasks.getD 1 default).round = 0 ∧
      ∃ f ∈ out.effects, IsRound f ∧
        Moots out.effects { kind := "round", subject := roundSubject askRejoin.s.issue "a", episode := f.id,
                             by_ := Core.NoLongerWanted } := by
  decide +kernel

/-- info: 'Workflow.RoundObligation.completion_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_settled
/-- info: 'Workflow.RoundObligation.settle_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_round
/-- info: 'Workflow.RoundObligation.settlePass_keeps_unanswered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settlePass_keeps_unanswered
/-- info: 'Workflow.RoundObligation.settle_keeps_unanswered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_keeps_unanswered
/-- info: 'Workflow.RoundObligation.witness_asked_then_rejoined' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_asked_then_rejoined
/-- info: 'Workflow.RoundObligation.openRound_no_round_while_waiting' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms openRound_no_round_while_waiting
/-- info: 'Workflow.RoundObligation.endRound_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endRound_round
/-- info: 'Workflow.RoundObligation.settleRound_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_cases
/-- info: 'Workflow.RoundObligation.roundAfter_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundAfter_cases
/-- info: 'Workflow.RoundObligation.endRound_opensLast' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endRound_opensLast
/-- info: 'Workflow.RoundObligation.roundAfter_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundAfter_asks_no_read
/-- info: 'Workflow.RoundObligation.pullRequestStep_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequestStep_round
/-- info: 'Workflow.RoundObligation.completion_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_round
/--
info: 'Workflow.RoundObligation.step_round_open_only_while_unanswered' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms step_round_open_only_while_unanswered
/-- info: 'Workflow.RoundObligation.witness_completion_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_completion_waits
/-- info: 'Workflow.RoundObligation.completion_clears_without_moot' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_clears_without_moot
/-- info: 'Workflow.RoundObligation.witness_completion_opens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_completion_opens
/-- info: 'Workflow.RoundObligation.witness_review_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_review_waits
/-- info: 'Workflow.RoundObligation.witness_review_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_review_returns
/-- info: 'Workflow.RoundObligation.witness_running_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_running_keeps
/-- info: 'Workflow.RoundObligation.rejoinAttester_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinAttester_round
/-- info: 'Workflow.RoundObligation.rejoin_moots_episode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_moots_episode
/-- info: 'Workflow.RoundObligation.settle_moots_episode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_moots_episode
/-- info: 'Workflow.RoundObligation.witness_completion_waits_before' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms witness_completion_waits_before
/--
info: 'Workflow.RoundObligation.settlesRound_before_expiry' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settlesRound_before_expiry
/--
info: 'Workflow.RoundObligation.settlesRound_before_review' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settlesRound_before_review

end Workflow.RoundObligation
