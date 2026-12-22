import Cores.Workflow.StartOneDecider
import Cores.Workflow.SettleRules
import Cores.Workflow.C5Settle

/-!
# The approval of the task's own pull request moves only on the pull request event

INFRA-3570 spec v117, R13, with the owner's answer to D7 (INFRA-3570 ask cb294037): the approval of a task's own pull
request is yes or no (`Approval`). It stays no until a review that approves the head sets it to yes (`startApproval`),
and an event that resets it sets it to no when the event happens (`resetApproval`, `resetOn`). The copy writes
`State.pullRequest.approval` only on the pull request event: on S3's review and change paths (`reviewOn`, `changeOn`),
and in the implementing gate's own event (`gatePull`, `pullRequestEvent_approval`). Every other event keeps it
(`step_approval_kept_off_pull`): no report, delivery, settle, run end or agent event sets an approval to yes, or resets
one.

`Ak F st` is the frame the proof walks the step's functions with, as `Rf` walks them for the open runs
(`StartRunFrame.lean`): the stepping's approval is `F.approval`; where that reads no, the merger's mark is `F.mark` (the
mark the walk started from), a hold (`HoldOr`), or, since S3's Go c2101c3a, a merge where a line of `F.lines` has no
reviewer's step (`MarkOk`: `tellMerger` merges such a line once no stale step runs again, whatever the approval reads,
Go `core/workflow/approval.go:150` and `:156` at c2101c3a); and every task of the stepping stands on a line of
`F.lines`, the lines of the walk's input, or on the empty line of the task a lookup that finds nothing answers
(`LinesOk`): no function of the step writes a task's line. `ApprovalBool.lean` reads this for "a merge of a head happens
only when the approval reads yes, or the task's line has no reviewer's step". `ak_step` takes one step of it by the head
of the goal's term; a record write that writes the tasks writes back a task on a line of the frame (`linesOk_putTask`,
`LineOk`). The approval's writers (`startApproval`, `resetApproval`, `resetOn`, `carryLegacyApproval`, `gatePull`,
`reviewOn`, `changeOn`) have their frame lemmas in `ApprovalBool.lean`; `tellMerger` writes the merger's mark beside the
approval: a hold where the approval reads no, or a merge on a line with no reviewer's step.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## The frame -/

/-- The merger's mark `m` is `m0`, or a hold of some head (`tellMerger`'s `hold@<head>`). -/
def HoldOr (m0 m : String) : Prop := m = m0 ∨ ∃ h, m = "hold" ++ "@" ++ h

/-- The line `l` has no reviewer's step as `tellMerger` reads a task's line (Go `needsReview := rolePlace(t, Reviewer)
!= 0`, `core/workflow/approval.go:150` at c2101c3a): the reviewer's place of a task on `l`, standing at some place, reads
0. `rolePlace` reads of a task its line and its place alone. -/
def noReviewerStep (l : List LineStep) : Prop :=
  ∃ a : Int64, rolePlace { (default : Task) with line := l, «at» := a } Reviewer = 0

/-- A task whose reviewer's place reads 0 stands on a line with no reviewer's step. -/
theorem noReviewerStep_of {t : Task} (h : rolePlace t Reviewer = 0) : noReviewerStep t.line := ⟨t.«at», h⟩

/-- The merger's mark `m` where the approval reads no: `m0` or a hold of some head (`HoldOr`), or, since S3's Go
c2101c3a, a merge of some head where a line of `lines` has no reviewer's step: `tellMerger` merges such a line once no
stale step runs again, whatever the approval reads (`merges := len(t.Reruns) == 0 && (!needsReview ||
pr.Approval.Yes)`, Go `core/workflow/approval.go:156` at c2101c3a). -/
def MarkOk (m0 : String) (lines : List (List LineStep)) (m : String) : Prop :=
  HoldOr m0 m ∨ (∃ h, m = "merge" ++ "@" ++ h) ∧ ∃ l ∈ lines, noReviewerStep l

/-- A mark that is `MarkOk` of `m1`, itself `MarkOk` of `m0`, is `MarkOk` of `m0` (`pullRequestStep` runs the
replacement's reset before the event, each telling the merger). -/
theorem markOk_trans {m0 m1 m2 : String} {lines : List (List LineStep)} (h1 : MarkOk m0 lines m1)
    (h2 : MarkOk m1 lines m2) : MarkOk m0 lines m2 := by
  rcases h2 with (h | h) | h
  · exact h ▸ h1
  · exact Or.inl (Or.inr h)
  · exact Or.inr h

/-- What a walk keeps of the own pull request and the tasks: its approval, the merger's mark it started from, and the
lines of the tasks it started from. -/
structure Frame where
  approval : Approval
  mark : String
  lines : List (List LineStep)

/-- The frame of a step's input `s`. -/
def Frame.of (s : State) : Frame := ⟨s.pullRequest.approval, s.pullRequest.mergerTold, s.tasks.map (·.line)⟩

/-- A line of `lines`, or the empty line of the task a lookup that finds nothing answers (`List.getD _ _ default`). -/
def LineOk (lines : List (List LineStep)) (l : List LineStep) : Prop := l ∈ lines ∨ l = []

/-- Every task of `tasks` stands on a line of `lines`, or on the empty line. -/
def LinesOk (lines : List (List LineStep)) (tasks : List Task) : Prop := ∀ t ∈ tasks, LineOk lines t.line

/-- The approval of the stepping's own pull request is `F.approval`; where it reads no, the merger's mark is `F.mark`,
a hold, or a merge on a line of `F.lines` with no reviewer's step (`MarkOk`); and every task stands on a line of
`F.lines` (`LinesOk`). Restated for S3's Go c2101c3a (old form: the first two conjuncts, the mark `F.mark` or a hold):
a line with no reviewer's step merges on no approval (`Faults/MergerHoldsWithoutReviewer.lean`), so the frame keeps the
lines that read it (`Faults/ApprovalLineWritten.lean` plants a writer of a line). -/
def Ak (F : Frame) (st : Stepping) : Prop :=
  st.s.pullRequest.approval = F.approval ∧
    (F.approval.yes = false → MarkOk F.mark F.lines st.s.pullRequest.mergerTold) ∧ LinesOk F.lines st.s.tasks

def AkP (A : Frame) (p : Bool × Stepping) : Prop := Ak A p.2

def AkStep (A : Frame) : ForInStep Stepping → Prop
  | .yield y => Ak A y
  | .done y => Ak A y

def AkStepM (A : Frame) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ak A z.1
  | .done z => Ak A z.1

def OptAk (A : Frame) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → AkP A r

def OptAkStep (A : Frame) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptAk A z.1
  | .done z => OptAk A z.1

/-! ### The lines of the tasks -/

theorem linesOk_self (s : State) : LinesOk (s.tasks.map (·.line)) s.tasks := by
  intro t ht
  exact Or.inl (List.mem_map_of_mem ht)

/-- A line of the tasks of a stepping the step reached first is a line of the step's input, or the empty line: what
stands on those tasks' lines stands on the input's (`pullRequestStep`'s reset of a replacement, then its event). -/
theorem lineOk_trans {L : List (List LineStep)} {a : List Task} {l : List LineStep} (h1 : LinesOk L a)
    (h2 : LineOk (a.map (·.line)) l) : LineOk L l := by
  rcases h2 with h | h
  · obtain ⟨u, hu, hl⟩ := List.mem_map.mp h
    exact hl ▸ h1 u hu
  · exact Or.inr h

theorem linesOk_trans {L : List (List LineStep)} {a b : List Task} (h1 : LinesOk L a)
    (h2 : LinesOk (a.map (·.line)) b) : LinesOk L b := fun t ht => lineOk_trans h1 (h2 t ht)

/-- A task written back on a line of `lines` keeps every task on one. -/
theorem linesOk_putTask {L : List (List LineStep)} {tasks : List Task} {i : Nat} {v : Task} (h : LinesOk L tasks)
    (hv : LineOk L v.line) : LinesOk L (putTask tasks i v) := by
  intro x hx
  simp only [putTask] at hx
  rcases List.mem_or_eq_of_mem_set hx with hx | rfl
  · exact h x hx
  · exact hv

/-- The task a lookup reads stands on a line of `lines`: a task of the list, or the empty task. -/
theorem linesOk_getD {L : List (List LineStep)} {tasks : List Task} {i : Nat} (h : LinesOk L tasks) :
    LineOk L (tasks.getD i default).line := by
  by_cases hi : i < tasks.length
  · simpa [List.getD_eq_getElem?_getD, hi] using h tasks[i] (List.getElem_mem hi)
  · simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    exact Or.inr rfl

/-- A loop over a task whose every pass keeps the task's line keeps it (`keepAttestations`' read inputs). -/
theorem forIn_line {α : Type} (xs : List α) (t : Task) (f : α → Task → Id (ForInStep Task))
    (hf : ∀ a t, (Id.run (f a t)).value.line = t.line) : (Id.run (forIn xs t f)).line = t.line := by
  induction xs generalizing t with
  | nil => rfl
  | cons a xs ih =>
    rw [List.forIn_cons]
    have h1 := hf a t
    generalize f a t = m at h1 ⊢
    cases m with
    | done y => exact h1
    | yield y => exact (ih y).trans h1

/-- A task a loop writes field by field keeps the line of the task it started from. -/
theorem lineOk_forIn {α : Type} {L : List (List LineStep)} (xs : List α) (t : Task)
    (f : α → Task → Id (ForInStep Task)) (h : LineOk L t.line) (hf : ∀ a t, (Id.run (f a t)).value.line = t.line) :
    LineOk L (Id.run (forIn xs t f)).line := by
  rw [forIn_line xs t f hf]
  exact h

/-- A task of the input's state stands on a line of the input's frame. -/
theorem lineOk_input (s : State) (i : Nat) : LineOk (Frame.of s).lines (s.tasks.getD i default).line :=
  linesOk_getD (linesOk_self s)

/-- A task on the empty line stands at no merge: its place holds no step. -/
theorem standing_of_nil_line {t : Task} (h : t.line = []) : standing t ≠ Merging := by
  have hs : stepAt t t.«at» = (default, false) ∨ stepAt t t.«at» = (default, true) := by
    unfold stepAt
    split
    · exact Or.inl rfl
    · right
      simp [h]
  unfold standing
  rcases hs with hs | hs <;> rw [hs] <;> (repeat' split) <;> decide

variable {A : Frame}

theorem Ak.linesOk {st : Stepping} (h : Ak A st) : LinesOk A.lines st.s.tasks := h.2.2

theorem Ak.lineOk_getD {st : Stepping} {i : Nat} (h : Ak A st) : LineOk A.lines (st.s.tasks.getD i default).line :=
  linesOk_getD h.2.2

/-- A task written back on a line of the frame keeps it. -/
theorem Ak.writeTask {st : Stepping} {i : Nat} {v : Task} (h : Ak A st) (hv : LineOk A.lines v.line) :
    Ak A { st with s.tasks := putTask st.s.tasks i v } := ⟨h.1, h.2.1, linesOk_putTask h.2.2 hv⟩

theorem ak_init (s : State) (t : Core.Time) : Ak (Frame.of s) { s, effects := [], «at» := t } :=
  ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩

/-- A stepping whose approval reads `A.approval`, whose mark reads the frame where it reads no, and whose tasks stand on
the frame's lines keeps the frame. -/
theorem ak_eq {st : Stepping} (h : st.s.pullRequest.approval = A.approval)
    (hm : A.approval.yes = false → MarkOk A.mark A.lines st.s.pullRequest.mergerTold)
    (hl : LinesOk A.lines st.s.tasks) : Ak A st := ⟨h, hm, hl⟩

theorem ak_emit {st : Stepping} {f : Effect} (h : Ak A st) : Ak A (emit st f).2 := by
  unfold emit
  exact h

theorem ak_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Ak A a) (hb : Ak A b) : Ak A (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping whose pull request keeps the input's approval and the merger's mark, whatever else it writes:
`ak_step` closes the first two side goals by `rfl`, as a write like `{ st with s.rows := rows }` keeps `.approval` and
`.mergerTold` definitionally, and the third by the lines of the tasks it writes (`LinesOk`, `LineOk`). -/
theorem ak_update {x : Stepping} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {evidence : List Attestation} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time}
    (h : Ak A x) (hp : pullRequest.approval = x.s.pullRequest.approval)
    (hm : pullRequest.mergerTold = x.s.pullRequest.mergerTold)
    (hl : LinesOk A.lines x.s.tasks → LinesOk A.lines tasks) :
    Ak A ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  ⟨hp.trans h.1, fun hy => hm ▸ h.2.1 hy, hl h.2.2⟩

theorem ak_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Ak A m) (hk : ∀ y, Ak A y → Ak A (k y)) :
    Ak A (m >>= k) := hk _ hm

theorem akP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Ak A m)
    (hk : ∀ y, Ak A y → AkP A (k y)) : AkP A (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ak_pure {x : Stepping} (h : Ak A x) : Ak A (pure x : Id Stepping) := h

theorem ak_run {x : Id Stepping} (h : Ak A x) : Ak A (Id.run x) := h

theorem akP_run {x : Id (Bool × Stepping)} (h : AkP A x) : AkP A (Id.run x) := h

theorem akP_pure {b : Bool} {x : Stepping} (h : Ak A x) : AkP A (pure (b, x) : Id (Bool × Stepping)) := h

theorem akP_mk {b : Bool} {x : Stepping} (h : Ak A x) : AkP A (b, x) := h

theorem akP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : AkP A a) (hb : AkP A b) :
    AkP A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ak_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Ak A init) (hf : ∀ a ∈ l, ∀ y, Ak A y → AkStep A (f a y)) : Ak A (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ak_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ak A init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ak A y.1 → AkStepM A (f a y)) : Ak A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ak_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Ak A (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ak A y.1 → Ak A (k y)) : Ak A (m >>= k : Id Stepping) := hk _ hm

theorem akStepM_yield {β : Type} {a : Stepping} {b : β} (h : Ak A a) :
    AkStepM A (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem akStepM_done {β : Type} {a : Stepping} {b : β} (h : Ak A a) :
    AkStepM A (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem akStepM_yield_var {β : Type} {y : Stepping × β} (h : Ak A y.1) :
    AkStepM A (pure (ForInStep.yield y) : Id _) := h

theorem akStepM_done_var {β : Type} {y : Stepping × β} (h : Ak A y.1) :
    AkStepM A (pure (ForInStep.done y) : Id _) := h

theorem akStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Ak A m)
    (hk : ∀ y, Ak A y → AkStep A (k y)) : AkStep A (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem akStep_yield {y : Stepping} (h : Ak A y) : AkStep A (pure (ForInStep.yield y) : Id _) := h

theorem akStep_done {y : Stepping} (h : Ak A y) : AkStep A (pure (ForInStep.done y) : Id _) := h

theorem akStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : AkStep A a) (hb : AkStep A b) :
    AkStep A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optAk_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptAk A init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptAk A y.1 → OptAkStep A (f a y)) :
    OptAk A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem akP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptAk A (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptAk A y.1 → AkP A (k y)) :
    AkP A (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optAkStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Ak A x) :
    OptAkStep A (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optAkStep_yield_none {β : Type} {c : β} : OptAkStep A (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optAkStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptAk A o) :
    OptAkStep A (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optAk_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptAk A o) (hr : o = some r) :
    AkP A (pure r : Id (Bool × Stepping)) := h r hr

theorem optAk_none : OptAk A none := by
  intro r hr
  cases hr

theorem ak_emit' {st : Stepping} {f : Effect} (h : Ak A st) : Ak A (emit st f).2 := ak_emit h

open Lean Elab Tactic Meta in
/-- One step of `Ak`, `AkP` or `AkStep` by the head of the term the goal names (`rf_step`'s walk, `StartRunFrame.lean`).
A record write of a stepping goes through `ak_update`, its first two side goals closed by `rfl`, which also names the
stepping it writes; its third, the lines of the tasks it writes (`LinesOk`), is the stepping's, or one task written back
(`putTask`) on a line of the frame (`LineOk`): a field write of a task read from a stepping of the frame, the task a
function was handed with its line, or a loop over the task's fields (`lineOk_forIn`). -/
elab "ak_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "ak_step: expected an applied approval frame predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  let env ← getEnv
  if pred == some ``Workflow.LinesOk then
    let t ← (if x.isAppOf ``Workflow.putTask then `(tactic| apply linesOk_putTask)
      else if x.isAppOf ``ite || x.isAppOf ``dite then `(tactic| split)
      else `(tactic| first | assumption | (apply Ak.linesOk; assumption) | apply Ak.linesOk) :
      TacticM (TSyntax `tactic))
    evalTactic t
    return
  if pred == some ``Workflow.LineOk then
    let u := match x with
      | .proj _ _ e => e
      | _ => if x.isAppOf ``Workflow.Task.line then x.appArg! else x
    let u := u.consumeMData
    let u := if u.isAppOf ``Id.run then u.appArg!.consumeMData else u
    let t ← (if u.isFVar then `(tactic| first | assumption | exact Or.inr rfl)
      else if u.isAppOf ``Workflow.Task.mk || u.isLet || u.headBeta != u then `(tactic| dsimp only)
      else if u.isAppOf ``List.getD then
        `(tactic| first | exact Ak.lineOk_getD (by assumption) | exact linesOk_getD (by assumption) |
          apply Ak.lineOk_getD | apply linesOk_getD)
      else if u.isAppOf ``ForIn.forIn then `(tactic| apply lineOk_forIn)
      else if u.isAppOf ``ite || u.isAppOf ``dite || isMatcherCore env (u.getAppFn.constName?.getD .anonymous) then
        `(tactic| split)
      else `(tactic| first | assumption | exact Or.inr rfl | dsimp only) : TacticM (TSyntax `tactic))
    evalTactic t
    return
  -- A pass of a loop over a task's fields keeps its line (`lineOk_forIn`'s side goal).
  if pred == some ``Eq then
    evalTactic (← `(tactic| first | rfl | split | dsimp only))
    return
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptAk then
    evalTactic (← `(tactic| first | exact optAk_none | apply optAk_forIn))
    return
  if pred == some ``Workflow.AkStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply akStepM_done_var; assumption | apply akStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply akStepM_yield_var; assumption | apply akStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptAkStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optAkStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optAkStep_yield_none | apply optAkStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.Ak then `(tactic| first | apply ak_ite | split)
      else if pred == some ``Workflow.AkP then `(tactic| first | apply akP_ite | split)
      else if pred == some ``Workflow.AkStep then `(tactic| first | apply akStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.AkP then `(tactic| first | apply akP_bind | apply akP_bind_early)
        else if pred == some ``Workflow.AkStep then `(tactic| apply akStep_bind)
        else `(tactic| first | apply ak_bind | apply ak_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ak_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ak_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.AkP then `(tactic| apply akP_run) else `(tactic| apply ak_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.AkStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply akStep_yield)
          | _ => `(tactic| apply akStep_done)
        else if pred == some ``Workflow.AkP then
          if x.appArg!.isFVar then `(tactic| (apply optAk_some <;> assumption)) else `(tactic| apply akP_pure)
        else `(tactic| apply ak_pure)
      else if c == ``Prod.mk then `(tactic| apply akP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply ak_emit')
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.Ak c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "ak_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| refine ak_update ?_ (by rfl) (by rfl) ?_)
      else do
        let lemma := mkIdent (Name.str `Workflow.Ak c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "ak_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## Every function of the step but the approval's writers keeps the frame -/

theorem Ak.tellEnded {st : Stepping} {n : Notice} (h : Ak A st) : Ak A (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact ak_emit h
  · exact h

theorem Ak.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Ak A st) : Ak A (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' ak_step

theorem Ak.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' ak_step

theorem Ak.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Ak A st) :
    Ak A (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' ak_step

/-- The leave of a place (`leftFrom`, LEGION 2026-12-19 04:37:14Z) moots owed starts: no pull request. -/
theorem Ak.leftFrom {st : Stepping} {t : Task} {place : Int64} (h : Ak A st) : Ak A (leftFrom st t place) := by
  ok_unfold [Workflow.leftFrom]
  repeat' ak_step

/-- The round clear of a rejoin (`clearRejoinedRound`) writes rows and linked pull requests: not the issue's own. -/
theorem Ak.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Ak A st) :
    Ak A (clearRejoinedRound st t place step) := by
  rw [clearRejoinedRound_eq]
  exact h

theorem Ak.forgetRunningAgent {st : Stepping} {task : String} (h : Ak A st) : Ak A (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Ak.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ak A st) :
    Ak A (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Ak.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ak A st) :
    Ak A (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]
  exact h

theorem Ak.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ak A st) :
    Ak A (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Ak.removeAgentWait {st : Stepping} {i : Nat} (h : Ak A st) : Ak A (removeAgentWait st i) := h

theorem Ak.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait emit
  exact h

theorem Ak.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask, Workflow.withdrawAgentWaits]
  repeat' ak_step

/-- The wait writes the task it is handed (`t`) at its id's index: that task stands on a line of the frame. -/
theorem Ak.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Ak A st)
    (ht : LineOk A.lines t.line) : Ak A (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' ak_step

theorem Ak.spend {st : Stepping} {r : Report} (h : Ak A st) : Ak A (spend st r) := h

theorem Ak.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Ak A st) :
    Ak A (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ak_step

theorem Ak.tellInputHead {st : Stepping} {input source verdict head : String} (h : Ak A st) :
    Ak A (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ak_step

theorem Ak.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ak A st) :
    Ak A (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ak_step

theorem Ak.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Ak A st) :
    Ak A (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' ak_step

theorem Ak.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ak A st) :
    Ak A (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ak_step

theorem Ak.waitAttestation {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' ak_step

theorem Ak.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ak A st) :
    Ak A (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ak_step

theorem Ak.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ak A st)
    (ht : LineOk A.lines t.line) : Ak A (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ak_step

theorem Ak.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : Ak A st) (ht : LineOk A.lines t.line) : Ak A (awaitChildren st ti t mb c reason n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ak_step

theorem Ak.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ak A st) (ht : LineOk A.lines t.line) : Ak A (holdsStart st t mb c reason n).2 := by
  show AkP A _
  ok_unfold [Workflow.holdsStart]
  repeat' ak_step

theorem Ak.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Ak A st) :
    Ak A (tellStuckMergeState st t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ak_step

theorem Ak.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : Ak A st) : Ak A (tellReviewerOnce st t row other kind prompt words) := by
  by_cases hp : prompt = true
  all_goals ok_unfold [Workflow.tellReviewerOnce, hp, eq_self_iff_true]
  all_goals repeat' ak_step

theorem Ak.tellClarification {st : Stepping} {t : Task} {row : Row} {inputs : List String} (h : Ak A st) :
    Ak A (tellClarification st t row inputs) := by
  ok_unfold [Workflow.tellClarification]
  repeat' ak_step

/-- The round's open (`openRound`, since c2101c3a the generic `EffectOpen` of kind `round`) writes the task's `round`
back on its line: no pull request. -/
theorem Ak.openRound {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (openRound st ti) := by
  ok_unfold [Workflow.openRound]
  repeat' ak_step

theorem Ak.stuckRound {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Ak A st) :
    Ak A (stuckRound st t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ak_step

theorem Ak.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : Ak A st) :
    Ak A (tellRejection st t row other by_) := by
  unfold Workflow.tellRejection
  split
  · split
    · split
      · exact Ak.tellClarification h
      · exact h
    · exact Ak.tellReviewerOnce h
  · exact h

/-- The tell of a stuck round (`tellStuck`, Go `core/workflow/review.go:468-474` at c2101c3a). -/
theorem Ak.tellStuck {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Ak A st) :
    Ak A (tellStuck st t row r by_) := by
  unfold Workflow.tellStuck
  exact ak_ite (Ak.tellStuckMergeState h) (Ak.stuckRound h)

/-- The expiry of the wait for GitHub's merge state (`deferredReviewExpired`, Go `core/workflow/review.go:461-480` at
08819779, which replaced `tellDeferredReviewExpired`): it writes the reviewer's row and tells the owner where the round
stands stuck; no pull request, and no task. -/
theorem Ak.deferredReviewExpired {st : Stepping} {t : Task} {pr : PullRequest} {at' : Core.Time} (h : Ak A st) :
    Ak A (deferredReviewExpired st t pr at') := by
  unfold Workflow.deferredReviewExpired
  dsimp only
  split
  · exact h
  · exact ak_ite (Ak.tellStuck h) h

theorem Ak.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ak A st) :
    Ak A (approveAttestation st t row).2 := by
  show AkP A _
  ok_unfold [Workflow.approveAttestation]
  repeat' ak_step

theorem Ak.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ak A st) :
    Ak A (rejectedAttestation st t row).2 := by
  show AkP A _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' ak_step

theorem Ak.finishPass {st : Stepping} (h : Ak A st) : Ak A (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' ak_step

theorem Ak.finishRounds {st : Stepping} : ∀ {n : Nat}, Ak A st → Ak A (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Ak.finishPass h
    · exact Ak.finishRounds (Ak.finishPass h)

theorem Ak.finishAttested {st : Stepping} (h : Ak A st) : Ak A (finishAttested st) := Ak.finishRounds h

/-- The stepping `mergeAttested` hands on (the attested finish, then the attestation read unless the task is on main) is
generalized first: the walk then never evaluates its `onMain` test. -/
theorem Ak.mergeAttested {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (mergeAttested st ti).2 := by
  show AkP A _
  have h1 : Ak A (Workflow.finishAttested st) := Ak.finishAttested h
  ok_unfold [Workflow.mergeAttested]
  generalize hq : (if onMain ((Workflow.finishAttested st).s.tasks.getD ti default) = true then
      Workflow.finishAttested st
    else Workflow.queueAttestationRead (Workflow.finishAttested st) (Workflow.finishAttested st).s
      ((Workflow.finishAttested st).s.tasks.getD ti default)) = q
  have h2 : Ak A q := by
    subst hq
    exact ak_ite h1 (Ak.queueAttestationRead h1)
  repeat' ak_step

theorem Ak.passAttested {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (passAttested st ti).2 := by
  show AkP A _
  ok_unfold [Workflow.passAttested]
  repeat' ak_step

theorem Ak.rejoinAttester {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (rejoinAttester st ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' ak_step

/-- The take of a merge writes the task it is handed (`t`) at its id's index: that task stands on a line of the frame. -/
theorem Ak.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ak A st) (ht : LineOk A.lines t.line) : Ak A (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ak_step

theorem Ak.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Ak A st) (ht : LineOk A.lines t.line) :
    Ak A (enterReady st t step claim mb c reason n fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  repeat' ak_step

/-- The head the merger is told of at the merge (A8, R13; Go `tellMerger`, `core/workflow/approval.go:144-179` at
c2101c3a): the mark as it was, or, where the task at `ti` stands at its merge, `merge` where no stale step runs again
and, on a line with a reviewer's step, the approval reads yes; else `hold`. Restated for c2101c3a (old form: `merge`
exactly where the approval reads yes and no stale step runs again, and no conjunct of the task's standing): a line with
no reviewer's step merges whatever the approval reads (`Faults/MergerHoldsWithoutReviewer.lean`). -/
theorem tellMerger_mark (st : Stepping) (ti : Nat) :
    (tellMerger st ti).s.pullRequest.mergerTold = st.s.pullRequest.mergerTold ∨
      standing (st.s.tasks.getD ti default) = Merging ∧
      (tellMerger st ti).s.pullRequest.mergerTold =
        (if ((st.s.tasks.getD ti default).reruns.isEmpty &&
            (!(rolePlace (st.s.tasks.getD ti default) Reviewer != 0) || st.s.pullRequest.approval.yes)) = true
          then "merge" else "hold") ++ "@" ++ st.s.pullRequest.head := by
  by_cases hs : standing (st.s.tasks.getD ti default) = Merging
  · unfold Workflow.tellMerger
    simp only [Id.run]
    repeat' split
    all_goals first
      | exact Or.inl rfl
      | exact Or.inr ⟨hs, rfl⟩
  · left
    have hg : (standing (st.s.tasks.getD ti default) != Merging || st.s.pullRequest.state != PullRequestOpen) = true := by
      simp [hs]
    unfold Workflow.tellMerger
    simp only [Id.run, hg, ↓reduceIte]
    try rfl

theorem tellMerger_approval (st : Stepping) (ti : Nat) :
    (tellMerger st ti).s.pullRequest.approval = st.s.pullRequest.approval := by
  unfold Workflow.tellMerger
  simp only [Id.run]
  repeat' split
  all_goals rfl

/-- Telling the merger writes no task. -/
theorem tellMerger_keeps_tasks (st : Stepping) (ti : Nat) : (tellMerger st ti).s.tasks = st.s.tasks := by
  unfold Workflow.tellMerger
  simp only [Id.run]
  repeat' split
  all_goals rfl

/-- S3: telling the merger emits a role message and writes the merger's mark beside the approval; where the approval
reads no, the mark is a hold, or, since c2101c3a, a merge on a line with no reviewer's step: a line of the frame, since a
task on the empty line stands at no merge (`standing_of_nil_line`). -/
theorem Ak.tellMerger {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (tellMerger st ti) := by
  refine ⟨(tellMerger_approval st ti).trans h.1, fun hy => ?_, by rw [tellMerger_keeps_tasks]; exact h.2.2⟩
  rcases tellMerger_mark st ti with hm | ⟨hs, hm⟩
  · rw [hm]; exact h.2.1 hy
  · rw [hm, h.1, hy, Bool.or_false]
    split
    · rename_i hc
      have hz : rolePlace (st.s.tasks.getD ti default) Reviewer = 0 := by
        cases hrp : (rolePlace (st.s.tasks.getD ti default) Reviewer != 0)
        · simpa using hrp
        · rw [hrp] at hc
          simp at hc
      refine Or.inr ⟨⟨_, rfl⟩, (st.s.tasks.getD ti default).line, ?_, noReviewerStep_of hz⟩
      rcases Ak.lineOk_getD (i := ti) h with hl | hl
      · exact hl
      · exact absurd hs (standing_of_nil_line hl)
    · exact Or.inl (Or.inr ⟨_, rfl⟩)

/-- At a task standing at its merge on an open pull request whose approval reads no and whose reset wrote why, the
merger's mark is the head's own word, whatever it was before: the early return for a pre-upgrade approval
(`approval.go:151-155` at c2101c3a) reads `resetWhy` empty, and the mark the function writes stands even where it tells
no one. So the mark is a hold, or a merge on a line with no reviewer's step (`resetForReplacement`'s tell). -/
theorem tellMerger_marks_reset {st : Stepping} {ti : Nat} {L : List (List LineStep)} {m0 : String}
    (hs : standing (st.s.tasks.getD ti default) = Merging)
    (hopen : st.s.pullRequest.state = PullRequestOpen)
    (hno : st.s.pullRequest.approval.yes = false)
    (hwhy : (st.s.pullRequest.resetWhy == "") = false)
    (hl : LineOk L (st.s.tasks.getD ti default).line) :
    MarkOk m0 L (tellMerger st ti).s.pullRequest.mergerTold := by
  have hline : (st.s.tasks.getD ti default).line ∈ L := by
    rcases hl with h | h
    · exact h
    · exact absurd hs (standing_of_nil_line h)
  have hmark : (tellMerger st ti).s.pullRequest.mergerTold =
      (if ((st.s.tasks.getD ti default).reruns.isEmpty &&
          (!(rolePlace (st.s.tasks.getD ti default) Reviewer != 0) || st.s.pullRequest.approval.yes)) = true
        then "merge" else "hold") ++ "@" ++ st.s.pullRequest.head := by
    unfold Workflow.tellMerger
    simp only [Id.run, hs, hopen, hno, hwhy, bne_self_eq_false, Bool.or_self, Bool.false_eq_true, Bool.and_false,
      Bool.false_and, ↓reduceIte]
    repeat' split
    all_goals try rfl
    all_goals (rename_i hq; first | (rw [← (by simpa using hq : _ = _)]) | rfl)
  rw [hmark, hno, Bool.or_false]
  split
  · rename_i hc
    have hz : rolePlace (st.s.tasks.getD ti default) Reviewer = 0 := by
      cases hrp : (rolePlace (st.s.tasks.getD ti default) Reviewer != 0)
      · simpa using hrp
      · rw [hrp] at hc
        simp at hc
    exact Or.inr ⟨⟨_, rfl⟩, (st.s.tasks.getD ti default).line, hline, noReviewerStep_of hz⟩
  · exact Or.inl (Or.inr ⟨_, rfl⟩)

/-- The held start of a stale step writes the view it is handed (`view`, the task at the step's own place) at its id's
index: that view stands on a line of the frame. -/
theorem Ak.holdRerun {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Ak A st)
    (ht : LineOk A.lines view.line) : Ak A (holdRerun st view step claim reason) := by
  ok_unfold [Workflow.holdRerun]
  repeat' ak_step

theorem Ak.rerunStart {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Ak A st)
    (ht : LineOk A.lines view.line) : Ak A (rerunStart st view step claim reason) := by
  ok_unfold [Workflow.rerunStart]
  repeat' ak_step

theorem Ak.oweRerun {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (oweRerun st ti) := by
  ok_unfold [Workflow.oweRerun]
  repeat' ak_step

theorem Ak.withdrawAgentWaits {st : Stepping} {which : AgentWaiter → Bool} {by_ : Core.Withdrawal} (h : Ak A st) :
    Ak A (withdrawAgentWaits st which by_) := by
  ok_unfold [Workflow.withdrawAgentWaits]
  repeat' ak_step

theorem Ak.supersedeReruns {st : Stepping} {t : Task} (h : Ak A st) : Ak A (supersedeReruns st t) := by
  ok_unfold [Workflow.supersedeReruns]
  repeat' ak_step

/-- A task bound to its own pull request at its merge (`bindMergePull`, Go `core/workflow/approval.go:286-294` at
08819779) is written back on its own line. -/
theorem Ak.bindMergePull {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (bindMergePull st ti) := by
  unfold Workflow.bindMergePull
  refine ak_ite h ?_
  exact Ak.writeTask h (Ak.lineOk_getD (i := ti) h)

/-- The join of the stale steps (`bindReruns`) writes the task's reruns back on its own line, and owes the first
again: it keeps the approval. -/
theorem Ak.bindReruns {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : Ak A st) : Ak A (bindReruns st ti why stale newCommit) := by
  have hv : LineOk A.lines (st.s.tasks.getD ti default).line := Ak.lineOk_getD (i := ti) h
  unfold Workflow.bindReruns
  dsimp only
  refine ak_ite (Ak.oweRerun ?_) ?_
  all_goals
    refine Ak.writeTask (Ak.supersedeReruns h) ?_
    split
    · exact hv
    · exact hv

/-- A reset's rerun binds the merge's pull request, writes the reruns and the starts, and tells the merger
(`tellMerger`): it keeps the approval. -/
theorem Ak.rerunAgain {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : Ak A st) : Ak A (rerunAgain st ti why stale newCommit) := by
  unfold Workflow.rerunAgain
  exact Ak.tellMerger (Ak.bindReruns (Ak.bindMergePull h))

/-- The reset of a replacement at the task's merge (Go `resetForReplacement`, `core/workflow/approval.go:296-340` at
08819779, which `pullRequestStep` and `oweCarriedReruns` run): where the state's pull request is the replacement of
the one the task's merge stood on, it clears the approval (`Approval{}`), writes why, takes the reviewer's decision
back, binds the reruns and tells the merger; else it changes nothing. So it leaves an approval of the frame that reads
yes only where the input's did, and the mark stands (`tellMerger_marks_reset`). -/
theorem Ak.resetForReplacement {st : Stepping} {ti : Nat} (h : Ak A st) :
    ∃ A', Ak ⟨A', A.mark, A.lines⟩ (resetForReplacement st ti) ∧ (A'.yes = true → A.approval.yes = true) := by
  have hv : LineOk A.lines (st.s.tasks.getD ti default).line := Ak.lineOk_getD (i := ti) h
  unfold Workflow.resetForReplacement
  dsimp only
  split
  · exact ⟨A.approval, h, fun hy => hy⟩
  · next hg =>
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hg
    refine ⟨{ yes := false, head := "" }, ?_, fun hy => by cases hy⟩
    have hstand : standing (st.s.tasks.getD ti default) = Merging := by
      have := hg.1.2.1
      simpa using this
    refine Ak.tellMerger (A := ⟨{ yes := false, head := "" }, A.mark, A.lines⟩) (Ak.bindReruns ?_)
    refine ak_ite ?_ ?_
    all_goals
      refine ⟨rfl, fun _ => ?_, linesOk_putTask h.2.2 hv⟩
      exact Or.inl (Or.inl rfl)

theorem Ak.afterEntry {st : Stepping} {t : Task} {step : LineStep} (h : Ak A st) : Ak A (afterEntry st t step) := by
  ok_unfold [Workflow.afterEntry]
  repeat' ak_step

/-- The entry of a task hands the task it is handed (`t`) to the hold of its start: that task stands on a line of the
frame. -/
theorem Ak.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ak A st) (ht : LineOk A.lines t.line) : Ak A (enter st t mb c reason n) := by
  ok_unfold [Workflow.enter]
  repeat' ak_step

/-- The move on (Go `moveOnWithApproval`, `core/workflow/step.go:332-359` at c2101c3a) emits the binding of an approval
(`EffectBindApproval`) and moves the task at `ti` on its line: no pull request. -/
theorem Ak.moveOnWithApproval {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} {head : String}
    {pull : Int64} (h : Ak A st) : Ak A (moveOnWithApproval st ti c n w head pull) := by
  ok_unfold [Workflow.moveOnWithApproval]
  repeat' ak_step

theorem Ak.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ak A st) :
    Ak A (moveOn st ti c n w) := Ak.moveOnWithApproval h

/-- The hold of a task for the verifying (`waitVerifying`, Go `core/workflow/attest.go:1273-1285` at 62f305f0) writes
that task's wait back at its own index: its line stands. -/
theorem Ak.waitVerifying {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (waitVerifying st ti) := by
  unfold Workflow.waitVerifying
  refine ak_ite h ?_
  exact Ak.writeTask h (Ak.lineOk_getD (i := ti) h)

/-- The hold of the inputs a return would send back while a task verifies (`holdInputs`): each one waits for the
verifying where it can go back, and no line is written. -/
theorem Ak.holdInputs {st : Stepping} : ∀ {ids : List String}, Ak A st → Ak A (holdInputs st ids)
  | [], h => h
  | id :: ids, h => by
    unfold Workflow.holdInputs
    dsimp only
    refine Ak.holdInputs (ids := ids) ?_
    exact ak_ite h (Ak.waitVerifying h)

/-- The settle's release of the tasks held for a verifying (`releaseVerifying`, Go `core/workflow/attest.go:1287-1307`
at 62f305f0) writes each held task's wait back at its own index. -/
theorem Ak.releaseVerifying {st : Stepping} (h : Ak A st) : Ak A (releaseVerifying st) := by
  ok_unfold [Workflow.releaseVerifying, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ak_step

theorem Ak.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Ak A st) : Ak A (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  repeat' ak_step

theorem Ak.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Ak A st) : Ak A (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' ak_step

theorem Ak.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} {reason : String} (h : Ak A st) :
    Ak A (returnAttested st ti c reason).2 := by
  show AkP A _
  ok_unfold [Workflow.returnAttested]
  repeat' ak_step

theorem Ak.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ak A st) : Ak A (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' ak_step

theorem Ak.clearReruns {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (clearReruns st ti) := by
  refine Ak.writeTask h ?_
  exact Ak.lineOk_getD (i := ti) h

theorem Ak.rerunPassed {st : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : Ak A st) :
    Ak A (rerunPassed st ti place w) := by
  ok_unfold [Workflow.rerunPassed]
  repeat' ak_step

theorem Ak.roundOpens {st : Stepping} {ti : Nat} {by_ : String} (h : Ak A st) : Ak A (roundOpens st ti by_) := by
  unfold Workflow.roundOpens
  split
  · exact Ak.openRound h
  · exact h

theorem Ak.settleRound {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ak A st) : Ak A (settleRound st ti row by_ at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' ak_step

/-- A merge's end of the hold (`endHold`) writes the task, enters its place again and ends the held run: no pull
request. -/
theorem Ak.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Ak A st) :
    Ak A (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' ak_step

/-- The end of a hold as work on main (`applyOnMain`) writes the move time, moves the task on and writes its passed
head: no pull request. -/
theorem Ak.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Ak A st) : Ak A (applyOnMain st at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' ak_step

/-! ### S3's pull request event: the frame lemmas beside the approval's writers -/

/-- The end of the round obligation (`endRound`: a Moot of kind round, the task's `round` cleared) writes no pull
request. -/
theorem Ak.endRound {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (endRound st ti) := by
  ok_unfold [Workflow.endRound]
  repeat' ak_step

/-- The clear of the task's `round` at the reviewer's completion (since c2101c3a with the episode it answers beside the
stepping) writes no pull request. -/
theorem Ak.clearRound {st : Stepping} {ti : Nat} (h : Ak A st) : Ak A (clearRound st ti).2 := by
  rw [clearRound_snd]
  refine ak_ite h ?_
  refine Ak.writeTask h ?_
  exact Ak.lineOk_getD (i := ti) h

theorem Ak.decideEach {st : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : Ak A st) : Ak A (decideEach st t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' ak_step

/-- The round after a pull request event settles the round and asks GitHub's merge state; it writes no approval. -/
theorem Ak.roundAfter {A : Frame} {st : Stepping} {ti : Nat} {by_ : String} (h : Ak A st) :
    Ak A (roundAfter st ti by_) := by
  ok_unfold [Workflow.roundAfter]
  repeat' ak_step

theorem Ak.settlePass {st : Stepping} (h : Ak A st) : Ak A (settlePass st) := by
  ok_unfold [Workflow.settlePass]
  repeat' ak_step

/-- The settle of the attestations: its pass, again until a pass is quiet. -/
theorem Ak.settleAttestations {st : Stepping} (h : Ak A st) : Ak A (settleAttestations st) :=
  SettleRepeat.settle_inv (Ak A) (fun _ hx => Ak.settlePass hx) st h

/-- The run end writes the open runs, the owed work and the effects (`RunsEnded`), not the pull request. -/
theorem Ak.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Ak A st) : Ak A (endOverRuns st p) := by
  have hB := SettleRules.runsEnded_endOverRuns st p
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  exact h

theorem Ak.releaseHeldRetro {st : Stepping} (h : Ak A st) : Ak A (releaseHeldRetro st) := by
  ok_unfold [Workflow.releaseHeldRetro, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ak_step

theorem Ak.joinCarried {st : Stepping} (h : Ak A st) : Ak A (joinCarried st) := by
  ok_unfold [Workflow.joinCarried, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ak_step

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`. -/
theorem Ak.returnLacking {st : Stepping} (h : Ak A st) : Ak A (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine ak_run (ak_forIn h fun t _ y hy => akStep_yield ?_)
    unfold lackingStep
    split
    · rw [← returnInput_moved]
      exact Ak.returnInput hy
    · split
      · exact Ak.rejoinAttester hy
      · exact hy

/-! ## Every event -/

/-- The output `out` of a step reads the frame `F`: its own pull request's approval is `F.approval`; where that reads
no, the merger's mark is `F.mark`, a hold, or a merge on a line of `F.lines` with no reviewer's step (`MarkOk`); and its
tasks stand on the lines of `F.lines` (`LinesOk`). Restated for S3's Go c2101c3a with `Ak` (old form: the first two
conjuncts, the mark `F.mark` or a hold). -/
def KeptAs (F : Frame) (out : State × List Effect) : Prop :=
  out.1.pullRequest.approval = F.approval ∧
    (F.approval.yes = false → MarkOk F.mark F.lines out.1.pullRequest.mergerTold) ∧ LinesOk F.lines out.1.tasks

/-- An output whose state is a stepping's reads the frame that stepping keeps. -/
theorem keptAs_of {st : Stepping} {e : List Effect} (h : Ak A st) : KeptAs A (st.s, e) := h

/-- The output of a step keeps the approval of `s`'s own pull request; where it reads no, the merger's mark is `s`'s, a
hold, or a merge on a line of `s`'s with no reviewer's step; and its tasks stand on the lines of `s`'s. -/
def ApprovalKept (s : State) (out : State × List Effect) : Prop := KeptAs (Frame.of s) out

theorem approvalKept_of {s : State} {st : Stepping} (h : Ak (Frame.of s) st) :
    ApprovalKept s (st.s, st.effects) := h

theorem approvalKept_refuse {s : State} {st : Stepping} {status : Int64} {code w : String}
    (h : Ak (Frame.of s) st) : ApprovalKept s (refuse st status code w) := by
  unfold refuse emit
  exact h

theorem approvalKept_same (s : State) : ApprovalKept s (s, []) := ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩

theorem Reach.ak {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Ak (Frame.of s) st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    exact Ak.closeOwed (ak_init _ _)
  | keep _ _ _ ih => exact Ak.keepAttestations ih
  | merger _ _ ih => exact Ak.mergerCompleted ih
  | plain f _ _ ih => exact ak_emit ih
  | rows _ _ ih => exact ih
  | moveOn _ _ _ _ _ ih => exact Ak.moveOn ih
  | returnWork _ _ _ _ _ _ _ ih => exact Ak.returnWork ih
  | settleRound _ _ _ _ _ _ _ _ ih => exact Ak.settleRound ih
  | rerunPassed _ _ _ _ ih => exact Ak.rerunPassed ih
  | clearReruns _ _ ih => exact Ak.clearReruns ih
  | clearRound _ _ ih => exact Ak.clearRound ih
  | endRound _ _ ih => exact Ak.endRound ih
  | lateReview _ _ _ _ _ ih => exact Ak.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Ak.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact ak_ite iha ihb

/-- Every path of a report keeps the approval: a refusal writes none, a late report behind its role's entry owes again,
and a taken report moves and settles its attestations, then, since c2101c3a, closes the round episode its completion
answered (`ProofsBase.Answers`, an effect of no pull request). -/
theorem report_approvalKept (s : State) (t : Core.Time) (r : Report) : ApprovalKept s (report s t r) := by
  have h0 : Ak (Frame.of s) { s, effects := [], «at» := t } := ak_init s t
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact approvalKept_refuse h0
  · rw [report_noRun h]
    unfold servesNoRun
    simp only [Id.run_pure, Id.run_bind]
    split
    · exact approvalKept_refuse h0
    · split
      · exact approvalKept_refuse h0
      · exact approvalKept_refuse h0
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]; exact approvalKept_refuse (Ak.spend h0)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]; exact approvalKept_refuse (Ak.spend h0)
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]; exact approvalKept_refuse h0
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]; exact approvalKept_refuse h0
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]; exact approvalKept_refuse h0
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact approvalKept_refuse (ak_ite (ak_ite (ak_emit h0) (Ak.owe h0)) h0)
  · rcases report_later hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact approvalKept_refuse (Ak.spend h0)
    · rw [hw]; exact approvalKept_refuse h0
  · obtain ⟨st, hR, hout⟩ := report_taken (t := t) h
    rcases hout with hout | ⟨f, -, hout⟩ <;> rw [hout]
    · exact approvalKept_of (Ak.settleAttestations hR.ak)
    · exact approvalKept_of (ak_emit (Ak.settleAttestations hR.ak))

/-- An output whose state is a stepping's keeps the approval that stepping keeps. -/
theorem approvalKept_fst {s : State} {out : State × List Effect} {st : Stepping} (hout : out.1 = st.s)
    (h : Ak (Frame.of s) st) : ApprovalKept s out := by
  unfold ApprovalKept KeptAs
  rw [hout]
  exact h

/-- One pass of a loop over the held starts: what it hands on keeps the frame. -/
macro "ak_pass" : tactic => `(tactic| (
  intro _ _ b hb
  repeat' split
  all_goals dsimp only [Id.run, ForInStep.value]
  all_goals repeat' ak_step))

/-- One start pass keeps the frame: the old start loop of `agentAvailable`, pass by pass. -/
theorem Ak.startPass {st : Stepping} {g : Int64} {p : Option WorkPoint} (h : Ak A st) : Ak A (startPass st g p) := by
  unfold Workflow.startPass
  simp only [id_bind, id_pure, id_run]
  refine forIn_inv (fun b : Stepping × Nat => Ak A b.1) h ?_
  ak_pass

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep what each pass keeps. -/
theorem Ak.startPasses {st : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat} (h : Ak A st) :
    Ak A (startPasses g p n st) :=
  StartPasses.startPasses_induct (P := Ak A) g p (fun _ hy => Ak.startPass hy) n st h

theorem agentAvailable_approvalKept (s : State) (t : Core.Time) (g : Int64) (point : Option WorkPoint) :
    ApprovalKept s (agentAvailable s t g point) := by
  have h0 : Ak (Frame.of s) { s, effects := [], «at» := t } := ak_init s t
  unfold agentAvailable
  split
  · exact approvalKept_same s
  · simp only [id_bind, id_pure, id_run]
    split
    · split
      · refine approvalKept_fst rfl (forIn_inv (fun b : Stepping × Nat => Ak (Frame.of s) b.1) h0 ?_)
        ak_pass
      · refine approvalKept_fst rfl
          (Ak.startPasses (forIn_inv (fun b : Stepping × Nat => Ak (Frame.of s) b.1) h0 ?_))
        ak_pass
    · split
      · exact approvalKept_fst rfl h0
      · exact approvalKept_fst rfl (Ak.startPasses h0)

theorem awaitAgent_approvalKept (s : State) (t : Core.Time) (start : Owe) : ApprovalKept s (awaitAgent s t start) := by
  have h0 : Ak (Frame.of s) { s, effects := [], «at» := t } := ak_init s t
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, -, -, -, h⟩ | ⟨ti, stp, since, -, -, h⟩ <;>
    rw [h]
  · exact approvalKept_same s
  · exact approvalKept_of (Ak.enterReady h0 (lineOk_input s ti))
  · exact approvalKept_of (Ak.waitAgent (Ak.forgetRunningAgent (Ak.mootOwed h0)) (lineOk_input s ti))

/-- The output `out` reads some approval of the frame of `s`'s mark and lines, and reads yes only where `s`'s did.
Restated for Go 08819779's `resetForReplacement` (old form: `ApprovalKept s out`, the approval kept): the settle
resets a replacement at the task's merge (`oweCarriedReruns`, Go `core/workflow/approval.go:296-340`), so it clears
the approval of a task whose merge stood on a pull request a replacement replaced
(`Faults/ApprovalBool.settle_keeps_replaced_false`). -/
def ApprovalKeptOrCleared (s : State) (out : State × List Effect) : Prop :=
  ∃ A', KeptAs ⟨A', s.pullRequest.mergerTold, s.tasks.map (·.line)⟩ out ∧
    (A'.yes = true → s.pullRequest.approval.yes = true)

/-- A frame of the walk, its approval read against `A`'s: what a stepping keeps once a reset of a replacement can
clear the approval on the way. -/
def AkOr (A : Frame) (st : Stepping) : Prop :=
  ∃ A', Ak ⟨A', A.mark, A.lines⟩ st ∧ (A'.yes = true → A.approval.yes = true)

theorem akOr_of {A : Frame} {st : Stepping} (h : Ak A st) : AkOr A st := by
  refine ⟨A.approval, ?_, fun hy => hy⟩
  cases A
  exact h

theorem AkOr.map {A : Frame} {x y : Stepping} (h : AkOr A x) (hk : ∀ B : Frame, Ak B x → Ak B y) : AkOr A y := by
  obtain ⟨A', hA, himp⟩ := h
  exact ⟨A', hk _ hA, himp⟩

theorem AkOr.resetForReplacement {A : Frame} {x : Stepping} {ti : Nat} (h : AkOr A x) :
    AkOr A (Workflow.resetForReplacement x ti) := by
  obtain ⟨A', hA, himp⟩ := h
  obtain ⟨A2, hA2, h2⟩ := Ak.resetForReplacement (A := ⟨A', A.mark, A.lines⟩) hA
  exact ⟨A2, hA2, fun hy => himp (h2 hy)⟩

/-- The settle keeps the approval, or clears it where it resets a replacement at a task's merge. -/
theorem settle_approvalKept (s : State) (t : Core.Time) : ApprovalKeptOrCleared s (settle s t) := by
  have h0 : AkOr (Frame.of s) (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations
      (Workflow.releaseVerifying { s, effects := [], «at» := t })) none))) :=
    akOr_of (Ak.joinCarried (Ak.releaseHeldRetro (Ak.endOverRuns (Ak.settleAttestations
      (Ak.releaseVerifying (ak_init s t))))))
  have h1 := Rows.oweCarriedReruns_induct _ h0 (fun x ti hx => hx.map fun _ hb => Ak.oweRerun (ti := ti) hb)
    (fun x ti hx => AkOr.resetForReplacement (ti := ti) hx)
  obtain ⟨A', hA, himp⟩ := h1.map fun _ hb => Ak.returnLacking hb
  exact ⟨A', hA, himp⟩

theorem settleStart_approvalKept (s : State) (t : Core.Time) (p : StartPlace) : ApprovalKept s (settleStart s t p) :=
  approvalKept_of (Ak.endOverRuns (ak_init s t))

/-- The implementing gate's own event leaves the approval `gatePull` writes on the task's own pull request: the state's,
cleared where the event is a reset event (R13 v117, D7); the merger's mark is the state's, a hold where the approval
reads no, or a merge on a line with no reviewer's step; the tasks stand on the state's lines. -/
theorem pullRequestEvent_frame (s : State) (t : Core.Time) (p : PullRequestEvent) {m0 : String}
    {L : List (List LineStep)} (ho : State.ownsPullRequest s p.pullRequest = true)
    (hm : MarkOk m0 L s.pullRequest.mergerTold) (hl : LinesOk L s.tasks) :
    KeptAs ⟨(gatePull s.pullRequest p).approval, m0, L⟩ (pullRequestEvent s t p) := by
  have h0 : Ak ⟨(gatePull s.pullRequest p).approval, m0, L⟩
      { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } := by
    refine ⟨rfl, fun _ => ?_, hl⟩
    have hmark : (gatePull s.pullRequest p).mergerTold = s.pullRequest.mergerTold := by
      unfold gatePull
      dsimp only
      split
      · split <;> rfl
      · rfl
    rw [show ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
      Stepping).s.pullRequest.mergerTold = (gatePull s.pullRequest p).mergerTold from rfl, hmark]
    exact hm
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, ho, Bool.not_true, Bool.false_eq_true, ↓reduceIte, id_pure, id_run]
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals first
    | exact h0
    | (apply keptAs_of
       repeat' (first | exact h0 | ak_step))

/-- The implementing gate's own event leaves the approval `gatePull` writes (R13 v117, D7); a pull request that is not
the task's own changes nothing. Restated from S1's "takes the task's own pull request as the event carries it", which
let a gate event set yes and kept yes over a new commit. -/
theorem pullRequestEvent_approval (s : State) (t : Core.Time) (p : PullRequestEvent) :
    (pullRequestEvent s t p).1.pullRequest.approval =
      if State.ownsPullRequest s p.pullRequest = true then (gatePull s.pullRequest p).approval
      else s.pullRequest.approval := by
  by_cases ho : State.ownsPullRequest s p.pullRequest = true
  · rw [ite_eq_left ho]
    exact (pullRequestEvent_frame s t p ho (Or.inl (Or.inl rfl)) (linesOk_self s)).1
  · rw [ite_eq_right ho]
    have hf : State.ownsPullRequest s p.pullRequest = false := by simpa using ho
    unfold pullRequestEvent
    simp only [hf, Bool.not_false, ↓reduceIte, id_pure, id_run]

/-- An output that keeps the approval reads it as one that reads yes only where the input's did. -/
theorem approvalKeptOrCleared_of {s : State} {out : State × List Effect} (h : ApprovalKept s out) :
    ApprovalKeptOrCleared s out := ⟨s.pullRequest.approval, h, fun hy => hy⟩

/-- Every event but a pull request event keeps the approval of the task's own pull request, or clears it at the
settle's reset of a replacement; where the approval reads no, the merger's mark stays, becomes a hold, or merges a
line with no reviewer's step. Restated for Go 08819779's `resetForReplacement` (old form: `ApprovalKept s (step s e)`):
the settle resets a replacement at a task's merge (`Faults/ApprovalBool.settle_keeps_replaced_false`). -/
theorem step_kept_off_pull (s : State) (e : Event) (he : e.kind ≠ EventPullRequest) :
    ApprovalKeptOrCleared s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [ite_eq_left h1]; exact approvalKeptOrCleared_of (report_approvalKept s e.«at» e.report)
  rw [ite_eq_right h1]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [ite_eq_left h2]; exact approvalKeptOrCleared_of (approvalKept_of (Ak.closeOwed (ak_init s 0)))
  rw [ite_eq_right h2]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · exact absurd (beq_iff_eq.mp h3) he
  rw [ite_eq_right h3]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [ite_eq_left h4]
    exact approvalKeptOrCleared_of (agentAvailable_approvalKept s e.«at» e.agentGeneration none)
  rw [ite_eq_right h4]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [ite_eq_left h5]; exact approvalKeptOrCleared_of (awaitAgent_approvalKept s e.«at» e.agentStart)
  rw [ite_eq_right h5]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [ite_eq_left h6]; exact settle_approvalKept s e.«at»
  rw [ite_eq_right h6]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [ite_eq_left h7]; exact approvalKeptOrCleared_of (settleStart_approvalKept s e.«at» e.starting)
  rw [ite_eq_right h7]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [ite_eq_left h8]
    exact approvalKeptOrCleared_of (agentAvailable_approvalKept s e.«at» s.generation (some e.point))
  rw [ite_eq_right h8]
  exact approvalKeptOrCleared_of (approvalKept_same s)

/-- Every event but a pull request event leaves an approval that reads yes only where the input's did. Restated for
Go 08819779's `resetForReplacement` (old form: `(step s e).1.pullRequest.approval = s.pullRequest.approval`): the
settle clears the approval of a task whose merge stood on a replaced pull request. -/
theorem step_approval_kept_off_pull (s : State) (e : Event) (he : e.kind ≠ EventPullRequest)
    (hy : (step s e).1.pullRequest.approval.yes = true) : s.pullRequest.approval.yes = true := by
  obtain ⟨A', hK, himp⟩ := step_kept_off_pull s e he
  exact himp (hK.1 ▸ hy)

/-- info: 'Workflow.ak_init' depends on axioms: [propext] -/
#guard_msgs in #print axioms ak_init
/-- info: 'Workflow.Ak.roundAfter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ak.roundAfter
/-- info: 'Workflow.report_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_approvalKept
/-- info: 'Workflow.settle_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_approvalKept
/-- info: 'Workflow.settleStart_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleStart_approvalKept
/-- info: 'Workflow.agentAvailable_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agentAvailable_approvalKept
/-- info: 'Workflow.awaitAgent_approvalKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_approvalKept
/-- info: 'Workflow.pullRequestEvent_approval' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequestEvent_approval
/-- info: 'Workflow.step_approval_kept_off_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_approval_kept_off_pull

end Workflow
