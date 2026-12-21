import Cores.ProgressLine.Workflow.ProgressPullKeptStep

namespace ProgressLine
open _root_.Workflow

/-!
# The engine's review functions keep the walk `KeepsPQ` (INFRA-6532)

The review handler (`reviewHandler`, `ReviewHandler.lean`) and the round's settle (`Progress.roundSettle`) write only
reviewer rows, evidence, linked pull requests and notices, and settle the round through the engine's moves
(`engineSettleReview`): a move writes its task at its next place and enters it (`engineEnter`), which writes the step's
row afresh, so a task that comes to its merge has no completed merger row there. `reviewHandler_mergerKept`,
`roundSettle_mergerKept`: each keeps `MergerKept` from a state that keeps `PullKept`.
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress PullKeptWalk

section
variable {a x : Stepping} {ex : List String}

theorem KeepsPQ.engineTell {e : Effect} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineTell x e) ex :=
  KeepsPQ.of_same h rfl rfl rfl

theorem KeepsPQ.keepCore {b : Stepping} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.keepCore b x) ex :=
  KeepsPQ.of_same h rfl rfl rfl

theorem KeepsPQ.arrived (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.arrived x) ex :=
  KeepsPQ.of_same h rfl rfl rfl

theorem KeepsPQ.seeReview {v : ReviewFact} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.seeReview x v) ex := by
  unfold _root_.ProgressLine.Workflow.seeReview
  split
  · exact KeepsPQ.of_same h rfl rfl rfl
  · exact h

theorem KeepsPQ.engineWait {ti : Nat} (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineWait x ti) ex := by
  unfold _root_.ProgressLine.Workflow.engineWait
  dsimp only
  split
  · exact h
  · exact KeepsPQ.putSame h rfl rfl rfl rfl rfl rfl rfl (TaskPN.congr (h.pn.task ti) rfl rfl)

/-- The step a task stands at where it stands at no step is the default one, which is no merge. -/
theorem stepAt_fst_of_not {t : Task} {p : Int64} {step : LineStep} (h : stepAt t p = (step, false)) :
    step = default := by
  unfold stepAt at h
  split at h
  · exact (Prod.mk.inj h).1.symm
  · exact absurd (Prod.mk.inj h).2 (by decide)

/-- The engine's entry of a task the walk moved, from a stepping whose every task of the moved id is the task at the
entered index: its row written afresh (`KeepsPQ.rowsIf`), and at a merge it takes on its move, its task verifying. -/
theorem KeepsPQ.engineEnterAt {ti : Nat} {e : String} (h : KeepsPQ a x (e :: ex))
    (hT : ∀ u ∈ x.s.tasks, u.id = e → u = x.s.tasks.getD ti default) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineEnter x ti) ex := by
  rcases hs : stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» with ⟨step, ok⟩
  cases ok
  · have hst := stepAt_fst_of_not hs
    have hE : _root_.ProgressLine.Workflow.engineEnter x ti = x := by
      ok_unfold [_root_.ProgressLine.Workflow.engineEnter]
      simp only [hs, Bool.not_false, ↓reduceIte, Id.run_pure]
    rw [hE]
    refine KeepsPQ.unX h fun _ u hu hue => ?_
    rw [hT u hu hue]
    refine nmd_phase fun hm => ?_
    unfold phaseAt at hm
    rw [hs, hst] at hm
    exact absurd hm (by decide)
  · have h2 := KeepsPQ.rowsIf h hT (by rw [hs])
    have h2t := rowsIf_tasks x (x.s.tasks.getD ti default) step
    ok_unfold [_root_.ProgressLine.Workflow.engineEnter]
    simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte, rowsIf_ite]
    generalize Rows.EnterExact.rowsIf x (x.s.tasks.getD ti default) step = Y at h2 h2t ⊢
    repeat' kq_step
    all_goals exact TaskPN.notPassed (h.pn.task ti) rfl (by dsimp only; decide)

/-- The engine's entry of a task a move wrote at its index (`engineMoveOn`, `engineReturnWork`,
`engineReturnAttested`): where the index stands in the tasks, every task of the written id is the written one, so the
entry writes its row afresh; past the tasks the write changes nothing and the entry finds no step. -/
theorem KeepsPQ.engineEnter {ti : Nat} {T : Task} (h : KeepsPQ a x ex) (hT : TaskPN a.s ti T)
    (hid : T.id = (x.s.tasks.getD ti default).id) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineEnter (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask x.s.tasks ti T }) ti) ex := by
  by_cases hti : ti < x.s.tasks.length
  · have hX : KeepsPQ a (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask x.s.tasks ti T }) (T.id :: ex) :=
      KeepsPQ.arrived (KeepsPQ.putX h rfl rfl rfl hT)
    have hg : (putTask x.s.tasks ti T).getD ti default = T := by
      unfold putTask
      simp [List.getD_eq_getElem?_getD, hti]
    have hlen : ti < (putTask x.s.tasks ti T).length := by unfold putTask; simpa using hti
    refine KeepsPQ.engineEnterAt hX fun u hu hue => ?_
    change (putTask x.s.tasks ti T).getD ti default = T at hg
    change u = (putTask x.s.tasks ti T).getD ti default
    rw [hg]
    have hTm : T ∈ putTask x.s.tasks ti T := by
      have hm := Rows.getD_mem hlen
      rwa [hg] at hm
    exact C5Frames.eq_of_ids_nodup hX.pn.nodup hu hTm hue
  · have hput : putTask x.s.tasks ti T = x.s.tasks := by
      unfold putTask
      exact List.set_eq_of_length_le (by omega)
    have hg : x.s.tasks.getD ti default = default := getD_default_of_le (by omega)
    have hs : stepAt (default : Task) (default : Task).«at» = (default, false) := by
      unfold stepAt; exact ite_eq_left (by decide)
    have hE : _root_.ProgressLine.Workflow.engineEnter (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask x.s.tasks ti T }) ti =
        _root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask x.s.tasks ti T } := by
      ok_unfold [_root_.ProgressLine.Workflow.engineEnter]
      (simp only [_root_.ProgressLine.Workflow.arrived, hput, hg, hs, Bool.not_false, ↓reduceIte]) <;> rfl
    rw [hE]
    exact KeepsPQ.arrived (KeepsPQ.upd h (by rw [hput]) rfl rfl)

theorem KeepsPQ.engineTellStuckMergeState {t : Task} {row : Row} {r : Round} {said : String} (h : KeepsPQ a x ex)
    (hrow : RowHeld a x row) : KeepsPQ a (_root_.ProgressLine.Workflow.engineTellStuckMergeState x t row r said) ex := by
  ok_unfold [_root_.ProgressLine.Workflow.engineTellStuckMergeState]
  repeat' kq_step

theorem KeepsPQ.engineStuckRound {t : Task} {row : Row} {before r : Round} {answered : Bool} {said : String}
    (h : KeepsPQ a x ex) (hrow : RowHeld a x row) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineStuckRound x t row before r answered said) ex := by
  ok_unfold [_root_.ProgressLine.Workflow.engineStuckRound]
  repeat' kq_step

theorem KeepsPQ.engineRejectionReturnsWork {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : KeepsPQ a x ex) : KeepsPQP a ex (_root_.ProgressLine.Workflow.engineRejectionReturnsWork x t row failed other) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineRejectionReturnsWork]
  repeat' kq_step

theorem KeepsPQ.engineRejectedAttestation {t : Task} {row : Row} {other : Nat} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (_root_.ProgressLine.Workflow.engineRejectedAttestation x t row other) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineRejectedAttestation]
  repeat' kq_step
  all_goals first
    | exact KeepsPQ.engineRejectionReturnsWork ‹_›
    | skip

theorem KeepsPQ.engineFinishPass (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineFinishPass x) ex := by
  ok_unfold [_root_.ProgressLine.Workflow.engineFinishPass]
  repeat' kq_step

theorem KeepsPQ.engineFinishRounds : ∀ (n : Nat) {x : Stepping}, KeepsPQ a x ex →
    KeepsPQ a (_root_.ProgressLine.Workflow.engineFinishRounds n x) ex
  | 0, _, h => h
  | n + 1, x, h => by
    unfold _root_.ProgressLine.Workflow.engineFinishRounds
    dsimp only
    split
    · exact KeepsPQ.engineFinishPass h
    · exact KeepsPQ.engineFinishRounds n (KeepsPQ.engineFinishPass h)

theorem KeepsPQ.engineFinishAttested (h : KeepsPQ a x ex) : KeepsPQ a (_root_.ProgressLine.Workflow.engineFinishAttested x) ex :=
  KeepsPQ.engineFinishRounds _ h

theorem KeepsPQ.engineMergeAttested {ti : Nat} (h : KeepsPQ a x ex) :
    KeepsPQP a ex (_root_.ProgressLine.Workflow.engineMergeAttested x ti) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineMergeAttested]
  repeat' kq_step

/-- A rejoined task stands at its first attesting step, on its line. -/
theorem phaseAt_rejoined (t : Task) :
    phaseAt (SettleAttest.Rejoined t) = (stepAt t (firstAttesting t)).1.phase := rfl

/-- The rejoin of an attester whose own work is on main writes its task running at its first attesting step, which
is no merge (`phase_firstAttesting`), or the wait for its attestation. -/
theorem KeepsPQ.engineRejoinAttester {ti : Nat} (h : KeepsPQ a x ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineRejoinAttester x ti) ex := by
  have hph : phaseAt (SettleAttest.Rejoined (x.s.tasks.getD ti default)) ≠ Merging := by
    rw [phaseAt_rejoined]; exact phase_firstAttesting (h.lineFacts ti)
  -- The clear of the entered round (`clearRejoinedRound_frame`) writes the rows and the linked pull requests alone, and
  -- each row it rewrites (`rejoinedRow`) keeps its task, place, role and completion: the rows stay sorted, and the
  -- merger's row the walk reads at each key keeps its completion.
  have hmapped : ∀ (y : Stepping) (f : Row → Row) (L : List PullRequest),
      (∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role ∧ (f r).completed = r.completed) →
      KeepsPQ a y ex → KeepsPQ a { y with s.rows := y.s.rows.map f, s.linked := L } ex := by
    intro y f L hf hy
    have hrowOf : ∀ (task : String) (place : Int64) (role : String) (rows : List Row),
        (rowOf (rows.map f) task place role).2 = (rowOf rows task place role).2 ∧
          (rowOf (rows.map f) task place role).1.completed = (rowOf rows task place role).1.completed := by
      intro task place role rows
      induction rows with
      | nil => exact ⟨rfl, rfl⟩
      | cons r rows ih =>
        obtain ⟨h1, h2, h3, h4⟩ := hf r
        rw [List.map_cons, rowOf_cons, rowOf_cons, h1, h2, h3]
        split
        · exact ⟨rfl, h4⟩
        · exact ih
    have hrowAt : ∀ (task : String) (place : Int64) (role : String),
        (rowAt (y.s.rows.map f) task place role).completed = (rowAt y.s.rows task place role).completed := by
      intro task place role
      obtain ⟨hk, hc⟩ := hrowOf task place role y.s.rows
      cases hfound : (rowOf y.s.rows task place role).2
      · rw [hfound] at hk
        rw [rowAt_completed_of_not_found hk, rowAt_completed_of_not_found hfound]
      · rw [hfound] at hk
        rw [rowAt_of_found hk, rowAt_of_found hfound]
        exact hc
    refine ⟨KeepsPN.mk hy.pn rfl, hy.roles, hy.pr, ?_, ?_⟩
    · have hs : Heads.RowsSorted y.s.rows := hy.sorted
      show Heads.RowsSorted (y.s.rows.map f)
      unfold Heads.RowsSorted at hs ⊢
      rw [List.pairwise_map]
      refine List.Pairwise.imp ?_ hs
      intro u v huv
      obtain ⟨a1, a2, a3, -⟩ := hf u
      obtain ⟨b1, b2, b3, -⟩ := hf v
      exact Heads.RowBefore.congr ⟨a1, a2, a3⟩ ⟨b1, b2, b3⟩ huv
    · intro hp u hu hid hd
      have h3 : (rowAt (y.s.rows.map f) u.id u.«at» Merger).completed ≠ 0 := hd.2.2
      rw [hrowAt] at h3
      exact hy.done hp u hu hid ⟨hd.1, hd.2.1, h3⟩
  have hC : ∀ (y : Stepping) (R : Task) (q : Int64) (st : LineStep), KeepsPQ a y ex →
      KeepsPQ a (clearRejoinedRound y R q st) ex := by
    intro y R q st hy
    rw [_root_.ProgressLine.Workflow.clearRejoinedRound_frame]
    exact hmapped y _ _ (fun r => by split <;> exact ⟨rfl, rfl, rfl, rfl⟩) hy
  unfold _root_.ProgressLine.Workflow.engineRejoinAttester
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact KeepsPQ.engineWait h
    | (refine KeepsPQ.arrived (KeepsPQ.engineTell (hC _ _ _ _ ?_))
       exact KeepsPQ.put h rfl rfl rfl (TaskPN.rejoined (h.pn.task ti)) fun _ _ => nmd_phase hph)

end

/-! ### The engine's moves, which may err (`Option`) -/

/-- The walk's invariant as a predicate of the stepping, for `PassedNoMerge.Opt`. -/
def KeepsPQO (a : Stepping) (ex : List String) (y : Stepping) : Prop := KeepsPQ a y ex

/-- The walk of an engine move that may err, for `KeepsPQ`: its branches, its errors, its binds of the engine's moves
(each named lemma gives the invariant of the move's result), and the steppings it returns. -/
syntax "opt_kq" ("[" term,* "]")? : tactic

macro_rules
  | `(tactic| opt_kq) => `(tactic| opt_kq [])
  | `(tactic| opt_kq [$ls,*]) => do
    let binds ← ls.getElems.mapM fun l => `(tacticSeq| refine PassedNoMerge.opt_bind_same ($l ?_) fun _ _ => ?_)
    let directs ← ls.getElems.mapM fun l => `(tacticSeq| refine $l ?_)
    `(tactic| (
      repeat' (first
        | exact PassedNoMerge.opt_failure
        | exact PassedNoMerge.opt_failure_bind
        | with_reducible apply PassedNoMerge.opt_ite
        | with_reducible apply PassedNoMerge.opt_pure
        | first | fail "no bind" $[| $binds]*
        | first | fail "no move" $[| $directs]*
        | split)
      all_goals (try dsimp only [ForInStep.value, KeepsPQO])
      all_goals (repeat' kq_step)))

section
variable {a x : Stepping} {ex : List String}

/-- The engine's gate in an `Option` walk, where `engineMoveOn` reads its pure result (`some`). -/
theorem optKq_gate_bind {ti : Nat} {k : Bool × Stepping → Option Stepping} (h : KeepsPQ a x ex)
    (hk : ∀ p : Bool × Stepping, KeepsPQ a p.2 ex → PassedNoMerge.Opt (KeepsPQO a ex) (k p)) :
    PassedNoMerge.Opt (KeepsPQO a ex) (some (_root_.ProgressLine.Workflow.engineMergeAttested x ti) >>= k) :=
  PassedNoMerge.opt_bind (J := fun p : Bool × Stepping => KeepsPQ a p.2 ex)
    (PassedNoMerge.opt_some (KeepsPQ.engineMergeAttested (ti := ti) h)) hk

/-- The task `engineMoveOn` writes past its line: done or verifying (`doneState`), its wait ended. -/
abbrev movedDone (x : Stepping) (L : List Task) (ti : Nat) : Task :=
  { L.getD ti default with state := doneState { x.s with tasks := L } (L.getD ti default), wait := "" }

/-- The task `engineMoveOn` writes at its next place, its wait ended. -/
abbrev movedNext (L : List Task) (ti : Nat) : Task :=
  { L.getD ti default with «at» := (L.getD ti default).«at» + 1, wait := "" }

/-- `engineMoveOn`'s move past the task's line, from the tasks `L` of a stepping the walk reaches: no task it writes
runs. -/
theorem KeepsPQ.moveDone {L : List Task} {ti : Nat} (h : KeepsPQ a { x with s.tasks := L } ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask L ti (movedDone x L ti) }) ex := by
  refine KeepsPQ.arrived (KeepsPQ.put h rfl rfl rfl ?_ fun _ _ => nmd_state ?_)
  · exact TaskPN.doneStateOf (h.pn.task ti) (by unfold movedDone; rfl) (by unfold movedDone; rfl)
  · unfold movedDone
    exact C5Reach.doneState_ne _ _

/-- `engineMoveOn`'s move to the task's next place, entered (`KeepsPQ.engineEnter`). -/
theorem KeepsPQ.moveNext {L : List Task} {ti : Nat} (h : KeepsPQ a { x with s.tasks := L } ex) :
    KeepsPQ a (_root_.ProgressLine.Workflow.engineEnter (_root_.ProgressLine.Workflow.arrived { x with s.tasks := putTask L ti (movedNext L ti) }) ti) ex :=
  KeepsPQ.engineEnter (x := { x with s.tasks := L }) h (TaskPN.congr (h.pn.task ti) rfl rfl) rfl

set_option maxHeartbeats 2000000 in
/-- The engine's move on: its head recorded, its gate, and the move past its line (`doneState`) or to its next place,
entered (`KeepsPQ.engineEnter`). -/
theorem KeepsPQ.engineMoveOn {ti : Nat} {row : Row} (h : KeepsPQ a x ex) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineMoveOn x ti row) := by
  unfold _root_.ProgressLine.Workflow.engineMoveOn
  dsimp only
  repeat' (first
    | exact PassedNoMerge.opt_failure
    | exact PassedNoMerge.opt_failure_bind
    | with_reducible apply PassedNoMerge.opt_ite
    | with_reducible apply PassedNoMerge.opt_pure
    | refine optKq_gate_bind ?_ fun _ _ => ?_
    | split)
  all_goals (try dsimp only [ForInStep.value, KeepsPQO])
  all_goals first
    | assumption
    | (apply KeepsPQ.moveDone; repeat' kq_step)
    | (apply KeepsPQ.moveNext; repeat' kq_step)
    | (repeat' kq_step)
  all_goals assumption

theorem KeepsPQ.engineReturnAttested {ti : Nat} {row : Row} (h : KeepsPQ a x ex) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineReturnAttested x ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnAttested
  dsimp only
  split
  · exact PassedNoMerge.opt_failure_bind
  refine PassedNoMerge.opt_bind (J := KeepsPQO a ex) (PassedNoMerge.opt_forIn _ _ _ (KeepsPQO a ex) ?_
    fun id _ b hb => PassedNoMerge.opt_pure (KeepsPQ.keepCore (KeepsPQ.tellInputHead hb))) fun y hy => ?_
  · split
    · exact h
    · exact KeepsPQ.engineWait h
  refine PassedNoMerge.opt_bind (J := KeepsPQO a ex)
    (PassedNoMerge.opt_forIn _ _ _ (KeepsPQO a ex) hy fun id _ b hb => ?_) fun z hz => ?_
  · opt_kq
    all_goals first | rfl | skip
  · split
    · exact PassedNoMerge.opt_pure (KeepsPQ.engineRejoinAttester hz)
    · exact PassedNoMerge.opt_pure hz

theorem KeepsPQ.engineReturnWork {ti : Nat} {row : Row} (h : KeepsPQ a x ex) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineReturnWork x ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnWork
  dsimp only
  opt_kq [KeepsPQ.engineReturnAttested]
  all_goals first | rfl | skip

/-- The engine's settle of a review round: its rejection and approval write evidence alone, then the return or the
move keeps the walk; a stuck round writes the reviewer's row it reads (`RowHeld`). -/
theorem KeepsPQ.engineSettleReview {ti : Nat} {row : Row} {before : Round} {said : String} {answered : Bool}
    (h : KeepsPQ a x ex) (hrow : RowHeld a x row) :
    PassedNoMerge.Opt (KeepsPQO a ex) (_root_.ProgressLine.Workflow.engineSettleReview x ti row before said answered) := by
  unfold _root_.ProgressLine.Workflow.engineSettleReview
  dsimp only
  opt_kq [KeepsPQ.engineReturnWork, KeepsPQ.engineMoveOn]
  all_goals assumption

/-- A row of no merger's role is read as the walk reads every row. -/
theorem rowHeld_of_role {row : Row} (h : row.role ≠ Merger) : RowHeld a x row := fun _ hr => absurd hr h

end

/-- The walk's end keeps `MergerKept`: where the start's own pull request has no state, no task is `MergerDone`. -/
theorem mergerKept_of_keeps {a X : Stepping} (h : KeepsPQ a X []) : MergerKept X.s := by
  intro u hu hd hp
  rw [h.pr] at hp
  exact h.done hp u hu List.not_mem_nil hd

/-! ### The walk of an event's output (`KeepsPQR`), as `kp_step` walks `KeepsPNR` -/

section
variable {a : Stepping}
open PullKeptStep

theorem kqR_ite {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KeepsPQR a x)
    (hy : KeepsPQR a y) : KeepsPQR a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kqR_bind {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KeepsPQ a m [])
    (hk : ∀ y, KeepsPQ a y [] → KeepsPQR a (k y)) : KeepsPQR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kqR_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : KeepsPQ a (Id.run m).1 []) (hk : ∀ y : Stepping × β, KeepsPQ a y.1 [] → KeepsPQR a (k y)) :
    KeepsPQR a (m >>= k : Id (State × List Effect)) := hk _ hm

theorem kqR_run {x : Id (State × List Effect)} (h : KeepsPQR a x) : KeepsPQR a (Id.run x) := h

theorem kqR_pure {p : State × List Effect} (h : KeepsPQR a p) :
    KeepsPQR a (Pure.pure p : Id (State × List Effect)) := h

end

open Lean Elab Tactic Meta in
/-- One step of the walk of an event's output (`KeepsPQR`) by the head of the output, as `kp_step` walks `KeepsPNR`;
else one step of `kq_step`. -/
elab "kqR_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.getAppFn.constName? == some ``_root_.ProgressLine.Workflow.PullKeptStep.KeepsPQR do
    evalTactic (← `(tactic| kq_step))
    return
  let x := tgt.appArg!.consumeMData
  if x.isLet then
    -- Keep `{ s, … }.s.tasks` as it stands, so a record update of the stepping names it (`kq_step`'s lemmas read the
    -- written stepping off the update's fields).
    evalTactic (← `(tactic| dsimp (config := { proj := false }) only))
    return
  let env ← getEnv
  let hd := x.getAppFn.constName?
  if hd == some ``ite then
    evalTactic (← `(tactic| first | apply kqR_ite | split))
  else if hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
    evalTactic (← `(tactic| split))
  else if hd == some ``Bind.bind then
    evalTactic (← `(tactic| first | apply kqR_bind | apply kqR_bind_fst))
  else if hd == some ``Id.run then
    evalTactic (← `(tactic| apply kqR_run))
  else if hd == some ``Pure.pure then
    evalTactic (← `(tactic| apply kqR_pure))
  else if hd == some ``Prod.mk then
    evalTactic (← `(tactic| first | apply PullKeptStep.kqR_mk | apply PullKeptStep.kqR_state))
  else
    evalTactic (← `(tactic| dsimp (config := { proj := false }) only))

namespace PullKeptEngine

open PullKeptStep

set_option maxHeartbeats 4000000 in
/-- **The review handler keeps `MergerKept`**: it writes the reviewer's row (no merger's), the linked pull requests and
its notices, and settles the round through the engine's moves. -/
theorem reviewHandler_mergerKept (s : State) (at_ : Core.Time) (v : ReviewFact) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : MergerKept (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 := by
  have h0 : KeepsPQ { s, effects := [], «at» := at_ } { s, effects := [], «at» := at_ } [] :=
    KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger []
  have hR : KeepsPQR { s, effects := [], «at» := at_ } (_root_.ProgressLine.Workflow.reviewHandler s at_ v) := by
    ok_unfold [_root_.ProgressLine.Workflow.reviewHandler]
    repeat' kqR_step
    all_goals first
      | exact h0
      | exact KeepsPN.refl _ hN
      | exact KeepsPQ.upd h0 rfl rfl rfl
      | (rename_i hs
         refine KeepsPQ.engineSettleReview ?h (rowHeld_of_role ?r) _ hs
         case r => role_ne
         case h =>
           repeat' kq_step
           all_goals first | exact h0 | exact KeepsPN.refl _ hN | role_ne | (apply KeepsPQ.pn; exact h0))
  obtain ⟨E, t, hX⟩ := hR
  exact mergerKept_of_keeps hX

set_option maxHeartbeats 1000000 in
/-- **The round's settle keeps `MergerKept`**: it settles the round of the reviewer's row through the engine's moves. -/
theorem roundSettle_mergerKept (s : State) (at_ : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup) :
    MergerKept (Progress.roundSettle s at_ task before said answered).1 := by
  have h0 : KeepsPQ { s, effects := [], «at» := at_ } { s, effects := [], «at» := at_ } [] :=
    KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger []
  unfold Progress.roundSettle
  dsimp only
  repeat' split
  all_goals first
    | exact hK.merger
    | (rename_i hs
       exact mergerKept_of_keeps (KeepsPQ.engineSettleReview h0 (rowHeld_of_role (by role_ne)) _ hs))

end PullKeptEngine

end Workflow

/--
info: 'ProgressLine.Workflow.PullKeptEngine.reviewHandler_mergerKept' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PullKeptEngine.reviewHandler_mergerKept

/--
info: 'ProgressLine.Workflow.PullKeptEngine.roundSettle_mergerKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PullKeptEngine.roundSettle_mergerKept

end ProgressLine
