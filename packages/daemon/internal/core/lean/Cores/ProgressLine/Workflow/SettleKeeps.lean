import Cores.ProgressLine.Workflow.SettleRules

namespace ProgressLine
open _root_.Workflow

/-!
# What the passes of a `Settle` keep, and the join of the carried joins

No pass of a `Settle` writes the event's time, `OpenRuns`, `Generation`, `Lingers`, `MergeCannotLand`,
`OutOfWorkflow` or `TreeWaits` (`Kept`). `Kept.releaseVerifying`, `Kept.settleAttestations` (through each pass,
`Kept.settlePass`) and `Kept.releaseHeldRetro` cover the verifying-wait release, the attestation settle and the release,
so the run end reads the input's `OpenRuns` and the release writes the event's time. The proofs follow `Al` of
Proofs.lean, one lemma per function, chosen by the head of the term (`kept_step`).

`JoinedAgain` states the join pass and `joinedAgain_joinCarried` proves the copy's `joinCarried` meets it.
-/

namespace Workflow.SettleKeeps

open Workflow

set_option linter.unusedSimpArgs false

/-- `st` keeps `a`'s time, open runs, Generation, Lingers, MergeCannotLand, OutOfWorkflow and TreeWaits. -/
def Kept (a st : Stepping) : Prop :=
  st.«at» = a.«at» ∧ st.s.openRuns = a.s.openRuns ∧ st.s.generation = a.s.generation ∧ st.s.lingers = a.s.lingers ∧
    st.s.mergeCannotLand = a.s.mergeCannotLand ∧ st.s.outOfWorkflow = a.s.outOfWorkflow ∧
    st.s.treeWaits = a.s.treeWaits

theorem Kept.refl (a : Stepping) : Kept a a := by sorry

theorem Kept.trans {a b c : Stepping} (h1 : Kept a b) (h2 : Kept b c) : Kept a c := by sorry

def KeptP (a : Stepping) (p : Bool × Stepping) : Prop := Kept a p.2

def KeptStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => Kept a y
  | .done y => Kept a y

def KeptStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Kept a z.1
  | .done z => Kept a z.1

def OptKept (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeptP a r

def OptKeptStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKept a z.1
  | .done z => OptKept a z.1

variable {a : Stepping}

theorem kept_emit {st : Stepping} {f : Effect} (h : Kept a st) : Kept a (emit st f).2 := by sorry

theorem kept_ite {x y : Stepping} {c : Prop} [Decidable c] (hx : Kept a x) (hy : Kept a y) :
    Kept a (if c then x else y) := by sorry

theorem kept_update {x : Stepping} {issue tree owner : String} {mergerOwed : Bool} {receipts : List MergerReceipt}
    {attests : Bool} {evidence : List Attestation} {told : List Told} {pullRequest : PullRequest}
    {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run} {rows : List Row}
    {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {effects : List Effect} (h : Kept a x) :
    Kept a ⟨⟨issue, tree, x.s.generation, owner, x.s.lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, x.s.outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, x.s.openRuns, x.s.treeWaits, x.s.mergeCannotLand⟩,
      effects, x.«at»⟩ := by sorry

theorem kept_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Kept a m) (hk : ∀ y, Kept a y → Kept a (k y)) :
    Kept a (m >>= k) := by sorry

theorem keptP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Kept a m)
    (hk : ∀ y, Kept a y → KeptP a (k y)) : KeptP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem kept_pure {x : Stepping} (h : Kept a x) : Kept a (pure x : Id Stepping) := by sorry

theorem kept_run {x : Id Stepping} (h : Kept a x) : Kept a (Id.run x) := by sorry

theorem keptP_run {x : Id (Bool × Stepping)} (h : KeptP a x) : KeptP a (Id.run x) := by sorry

theorem keptP_pure {b : Bool} {x : Stepping} (h : Kept a x) : KeptP a (pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem keptP_mk {b : Bool} {x : Stepping} (h : Kept a x) : KeptP a (b, x) := by sorry

theorem keptP_ite {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeptP a x) (hy : KeptP a y) :
    KeptP a (if c then x else y) := by sorry

theorem kept_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Kept a init) (hf : ∀ x ∈ l, ∀ y, Kept a y → KeptStep a (f x y)) : Kept a (forIn l init f) := by sorry

theorem kept_forIn_range {n : Nat} {init : Stepping} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Kept a init) (hf : ∀ i, ∀ y, Kept a y → KeptStep a (f i y)) : Kept a (forIn [:n] init f) := by sorry

theorem kept_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Kept a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Kept a y.1 → KeptStepM a (f x y)) : Kept a (Id.run (forIn l init f)).1 := by sorry

theorem kept_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Kept a (Id.run m).1)
    (hk : ∀ y : Stepping × β, Kept a y.1 → Kept a (k y)) : Kept a (m >>= k : Id Stepping) := by sorry

theorem keptStepM_yield {β : Type} {x : Stepping} {b : β} (h : Kept a x) :
    KeptStepM a (pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem keptStepM_done {β : Type} {x : Stepping} {b : β} (h : Kept a x) :
    KeptStepM a (pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem keptStepM_yield_var {β : Type} {y : Stepping × β} (h : Kept a y.1) :
    KeptStepM a (pure (ForInStep.yield y) : Id _) := by sorry

theorem keptStepM_done_var {β : Type} {y : Stepping × β} (h : Kept a y.1) :
    KeptStepM a (pure (ForInStep.done y) : Id _) := by sorry

theorem keptStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Kept a m)
    (hk : ∀ y, Kept a y → KeptStep a (k y)) : KeptStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem keptStep_yield {y : Stepping} (h : Kept a y) : KeptStep a (pure (ForInStep.yield y) : Id _) := by sorry

theorem keptStep_done {y : Stepping} (h : Kept a y) : KeptStep a (pure (ForInStep.done y) : Id _) := by sorry

theorem keptStep_ite {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeptStep a x)
    (hy : KeptStep a y) : KeptStep a (if c then x else y) := by sorry

theorem optKept_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKept a init.1) (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKept a y.1 → OptKeptStep a (f x y)) :
    OptKept a (Id.run (forIn l init f)).1 := by sorry

theorem keptP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptKept a (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptKept a y.1 → KeptP a (k y)) :
    KeptP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKeptStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Kept a x) :
    OptKeptStep a (pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKeptStep_yield_none {β : Type} {c : β} : OptKeptStep a (pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKeptStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptKept a o) :
    OptKeptStep a (pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKept_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKept a o) (hr : o = some r) :
    KeptP a (pure r : Id (Bool × Stepping)) := by sorry

theorem optKept_none : OptKept a none := by sorry

/-- Unfold one function and normalize its body for `kept_step`. -/
macro "kept_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, $ls,*]))

open Lean Elab Tactic Meta in
/-- One step of `Kept`, `KeptP` or `KeptStep` by the head of the term the goal names. -/
elab "kept_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "kept_step: expected an applied predicate"
  let pred := tgt.getAppFn.constName?
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``OptKept then
    evalTactic (← `(tactic| first | exact optKept_none | apply optKept_forIn))
    return
  if pred == some ``KeptStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply keptStepM_done_var; assumption | apply keptStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply keptStepM_yield_var; assumption | apply keptStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``OptKeptStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKeptStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKeptStep_yield_none | apply optKeptStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Kept then `(tactic| first | apply kept_ite | split)
      else if pred == some ``KeptP then `(tactic| first | apply keptP_ite | split)
      else if pred == some ``KeptStep then `(tactic| first | apply keptStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``KeptP then `(tactic| first | apply keptP_bind | apply keptP_bind_early)
        else if pred == some ``KeptStep then `(tactic| apply keptStep_bind)
        else `(tactic| first | apply kept_bind | apply kept_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kept_forIn | apply kept_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kept_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``KeptP then `(tactic| apply keptP_run) else `(tactic| apply kept_run)
      else if c == ``Pure.pure then
        if pred == some ``KeptStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply keptStep_yield)
          | _ => `(tactic| apply keptStep_done)
        else if pred == some ``KeptP then
          if x.appArg!.isFVar then `(tactic| (apply optKept_some <;> assumption)) else `(tactic| apply keptP_pure)
        else `(tactic| apply kept_pure)
      else if c == ``Prod.mk then `(tactic| apply keptP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply kept_emit)
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.SettleKeeps.Kept c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "kept_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply kept_update)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.SettleKeeps.Kept c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kept_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The functions the attestation settle and the release call -/

theorem Kept.tellEnded {st : Stepping} {n : Notice} (h : Kept a st) : Kept a (tellEnded st n) := by sorry

theorem Kept.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Kept a st) : Kept a (owe st k o) := by sorry

theorem Kept.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Kept a st) :
    Kept a (mootOwed st m by_) := by sorry

theorem Kept.forgetRunningAgent {st : Stepping} {task : String} (h : Kept a st) :
    Kept a (forgetRunningAgent st task) := by sorry

theorem Kept.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Kept a st) :
    Kept a (rememberRunningAgent st t step claim) := by sorry

theorem Kept.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Kept a st) :
    Kept a (rememberHeldRetroAgent st task) := by sorry

theorem Kept.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Kept a st) :
    Kept a (mootAgentTask st task by_) := by sorry

theorem Kept.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Kept a st) : Kept a (waitAgent st t step start since) := by sorry

theorem Kept.tellInputHead {st : Stepping} {input source verdict head : String} (h : Kept a st) :
    Kept a (tellInputHead st input source verdict head) := by sorry

theorem Kept.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Kept a st) :
    Kept a (queueAttestationRead st s' t) := by sorry

theorem Kept.waitAttestation {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (waitAttestation st ti) := by sorry

theorem Kept.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Kept a st) :
    Kept a (holdRetro st ti t hold n) := by sorry

theorem Kept.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Kept a st) : Kept a (awaitChildren st ti t mb c n) := by sorry

theorem Kept.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Kept a st) :
    Kept a (holdsStart st t mb c n).2 := by sorry

theorem Kept.finishPass {st : Stepping} (h : Kept a st) : Kept a (finishPass st) := by sorry

theorem Kept.finishRounds {st : Stepping} : ∀ {n : Nat}, Kept a st → Kept a (finishRounds n st)
  := by sorry

theorem Kept.finishAttested {st : Stepping} (h : Kept a st) : Kept a (finishAttested st) := by sorry

theorem Kept.mergeAttested {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (mergeAttested st ti).2 := by sorry

theorem Kept.passAttested {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (passAttested st ti).2 := by sorry

theorem Kept.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Kept a st) :
    Kept a (clearRejoinedRound st t place step) := by sorry

theorem Kept.waitVerifying {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (waitVerifying st ti) := by sorry

theorem Kept.releaseVerifying {st : Stepping} (h : Kept a st) : Kept a (Workflow.releaseVerifying st) := by sorry

theorem Kept.rejoinAttester {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (rejoinAttester st ti) := by sorry

theorem Kept.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Kept a st) : Kept a (takeMerge st t line claim n) := by sorry

theorem Kept.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Kept a st) :
    Kept a (enterReady st t step claim mb c reason n fromAgent failed) := by sorry

theorem Kept.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Kept a st) : Kept a (enter st t mb c reason n) := by sorry

theorem Kept.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Kept a st) :
    Kept a (moveOn st ti c n w) := by sorry

theorem Kept.reenterReview {st : Stepping} {ti : Nat} (h : Kept a st) : Kept a (reenterReview st ti) := by sorry

theorem Kept.settlePass {st : Stepping} (h : Kept a st) : Kept a (settlePass st) := by sorry

theorem Kept.settleAttestations {st : Stepping} (h : Kept a st) : Kept a (settleAttestations st) := by sorry

theorem Kept.releaseHeldRetro {st : Stepping} (h : Kept a st) : Kept a (releaseHeldRetro st) := by sorry

/-! ## The join of the carried joins -/

/-- doc.go: a running task whose Wait is join, JoinUnqueued and not AgentHeldByChildren, at a place of its line, so
its step at At has a Role, Place and Phase. -/
def JoinsAgain (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitJoin ∧ t.joinUnqueued = true ∧ t.agentHeldByChildren = false ∧
    (stepAt t t.«at»).2 = true

instance (t : Task) : Decidable (JoinsAgain t) := by unfold JoinsAgain; infer_instance

/-- doc.go: `t` joined again (join, Carried) at its JoinAttempt, with the Role, Place and Phase of its step at At. -/
def carriedJoin (t : Task) : Effect :=
  { (default : Effect) with
    kind := EffectJoin
    join := { (default : Join) with
      task := t.id, attempt := t.joinAttempt, role := (stepAt t t.«at»).1.role, place := t.«at»,
      phase := (stepAt t t.«at»).1.phase, carried := true } }

/-- doc.go: `t` after the pass: JoinUnqueued becomes false where `t` is joined again. -/
def joinedTask (t : Task) : Task := if JoinsAgain t then { t with joinUnqueued := false } else t

/-- The joins of the tasks `ts`, in their order. -/
def carriedJoins (ts : List Task) : List Effect := (ts.filter fun t => decide (JoinsAgain t)).map carriedJoin

/-- Effects numbered one after another after the id `last`. -/
def numbered : Core.EffectID → List Effect → List Effect
  | _, [] => []
  | last, e :: es => { e with id := last + 1 } :: numbered (last + 1) es

/-- The last id `numbered last es` gives. -/
def lastOf : Core.EffectID → List Effect → Core.EffectID
  | last, [] => last
  | last, _ :: es => lastOf (last + 1) es

/-- doc.go's fourth pass from the stepping `C`: where Lingers is false, each task `JoinsAgain` names is joined again
in task order, and its JoinUnqueued becomes false; where the tree lingers, nothing. -/
def JoinedAgain (C D : Stepping) : Prop :=
  (C.s.lingers = true → D = C) ∧
  (C.s.lingers = false →
    D = { s := { C.s with tasks := C.s.tasks.map joinedTask, lastEffect := lastOf C.s.lastEffect (carriedJoins C.s.tasks) },
          effects := C.effects ++ numbered C.s.lastEffect (carriedJoins C.s.tasks),
          «at» := C.«at» })

theorem numbered_append : ∀ (last : Core.EffectID) (es : List Effect) (e : Effect),
    numbered last (es ++ [e]) = numbered last es ++ [{ e with id := lastOf last es + 1 }] ∧
    lastOf last (es ++ [e]) = lastOf last es + 1
  := by sorry

theorem forIn_range_induct {β : Type} (n : Nat) (init : β) (f : Nat → β → Id (ForInStep β))
    (P : Nat → β → Prop) (h0 : P 0 init)
    (hs : ∀ k b, k < n → P k b → ∃ b', f k b = ForInStep.yield b' ∧ P (k + 1) b') :
    P n (forIn (List.range' 0 n) init f) := by sorry

theorem joinsAgain_bool (t : Task) :
    (!(stepAt t t.«at»).2 || t.state != TaskRunning || t.wait != WaitJoin || !t.joinUnqueued ||
      t.agentHeldByChildren) = !decide (JoinsAgain t) := by sorry

theorem take_set_step (l : List Task) (k : Nat) (hk : k < l.length) (x : Task) :
    ((l.take k).map joinedTask ++ l.drop k).set k x = (l.take k).map joinedTask ++ x :: l.drop (k + 1) := by sorry

theorem take_succ_map (l : List Task) (k : Nat) (hk : k < l.length) :
    (l.take (k + 1)).map joinedTask ++ l.drop (k + 1) =
      (l.take k).map joinedTask ++ joinedTask l[k] :: l.drop (k + 1) := by sorry

theorem carriedJoins_take_succ (l : List Task) (k : Nat) (hk : k < l.length) :
    carriedJoins (l.take (k + 1)) =
      carriedJoins (l.take k) ++ (if JoinsAgain l[k] then [carriedJoin l[k]] else []) := by sorry

/-- The join pass after the tasks before `k`. -/
def joinsSoFar (C : Stepping) (k : Nat) : Stepping :=
  { s := { C.s with
      tasks := (C.s.tasks.take k).map joinedTask ++ C.s.tasks.drop k,
      lastEffect := lastOf C.s.lastEffect (carriedJoins (C.s.tasks.take k)) },
    effects := C.effects ++ numbered C.s.lastEffect (carriedJoins (C.s.tasks.take k)),
    «at» := C.«at» }

theorem joinsSoFar_getD (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (joinsSoFar C k).s.tasks.getD k default = C.s.tasks[k] := by sorry

theorem joinsSoFar_step (C : Stepping) (k : Nat) (hk : k < C.s.tasks.length) :
    (if JoinsAgain C.s.tasks[k] then
      (emit { joinsSoFar C k with
          s.tasks := putTask (joinsSoFar C k).s.tasks k { C.s.tasks[k] with joinUnqueued := false } }
        (carriedJoin C.s.tasks[k])).2
     else joinsSoFar C k) = joinsSoFar C (k + 1) := by sorry

theorem joinedAgain_joinCarried (C : Stepping) : JoinedAgain C (joinCarried C) := by sorry

end Workflow.SettleKeeps

end ProgressLine
