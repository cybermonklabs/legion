import Cores.Workflow.Progress
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.SettleRules
import Cores.Workflow.DoneOnly

/-!
# Every pass and every read in the evidence records a read head (`PassReadHead`, INFRA-6532)

`PassReadHead s`: each attestation of `s.evidence` whose verdict is a pass or a read records a read head. Reads are in it
since INFRA-6532 t-g1-wom phase 2: where the report decides a review step, the engine keeps a read as a pass at its read
head (Go 7c46b7a8's `passAttestedByReport`, the copy's `enginePassAttestedByReport`, `good_enginePassRead`), so a read
with no read head would become a pass with none; `noReadHead_read_control` shows the rule refuses one. #10082's core
writes
the evidence at three sites, each through `putAttestation` (`Attest.lean:183-187`), which keeps the old rows and puts
the new one:

- a report's evidence (`keepAttestations`, `Attest.lean:533-536`, of `attestationOf`'s rows, `Attest.lean:486-522`):
  each row's read head is the report's commit (`attestationsKept`, `Attest.lean:408-423`), and `attestationOf` keeps
  rows only past its check of every expected input (`Attest.lean:518-521`), which refuses a report with no commit
  (`ATTESTATION_OLD_HEAD`); where the step attests an input, that input is expected (`completionInputs`,
  `Attest.lean:146-163`), so a kept row comes with a commit (`attestationOf_good`);
- a review round's approval (`approveAttestation`, `Review.lean:363-388`): its rows are passes at the decision's head,
  and it writes nothing where that head is empty (`Review.lean:368-369`);
- a review round's rejection (`rejectedAttestation`, `Review.lean:429-459`): its one row is a fail
  (`Review.lean:458-459`).

No other engine write `EngineWrite` models changes the evidence (`Fact.lean`; the read's answer, main's E1, writes the
task's joined inputs and the inputs the read compared, `answeredTask`) but the engine's review handler and its settle
of a review round, whose rows are the engine's rejection, a fail, and approval, passes at the decision's head
(`Ph.engineSettleReview`, `reviewHandler_passReadHead`, `roundSettle_passReadHead`); no `CloseAct` does. A write no
constructor models (`EngineWrite.unlisted`) admits any state, so its case of `write_passReadHead` is a `sorry` named by
the gap. So every core event keeps `PassReadHead`, whatever the state (`step_passReadHead`), every write does
(`write_passReadHead`), and hence every act list a fact's contract admits, every fact and every run of facts
(`factOf_passReadHead`, `runFacts_passReadHead`).

The corollary (`not_noReadHead`, `coverBad_eq`, `run_no_noReadHead`): where `PassReadHead` holds, no attester's own
evidence is a current pass with no read head, so `attesterCovered`'s check of an input (`DoneOnly.coverBad`) fails
exactly where one of its other clauses holds: its last clause, an empty read head, adds nothing to a pass (only to a
fail it takes as cover, of an input on main other than the task it is read for), and no state a run
reaches from a `PassReadHead` state holds `ProgressCloseCx3.noReadHead`'s configuration. The control
(`noReadHead_control`): `PassReadHead` fails of every state with `noReadHead`'s evidence, and holds where that pass
records a read head.

The walk is `StartRunFrame.lean`'s (`Rf`), over the evidence: `Ph st` says the stepping's evidence keeps the rule, and
`ph_step` takes one step of it by the head of the goal's term.
-/

namespace Workflow

namespace Progress

/-- **The invariant.** Every pass and every read in the evidence records a read head (INFRA-6532 t-g1-wom phase 2: a
read is a pass in waiting, which the engine keeps as a pass where the report decides the step, Go 7c46b7a8's
`passAttestedByReport`). -/
def PassReadHead (s : State) : Prop :=
  ∀ a ∈ s.evidence, (a.verdict = VerdictPass ∨ a.verdict = VerdictRead) → a.readHead ≠ ""

end Progress

namespace PassHead

open Progress

set_option linter.unusedSimpArgs false

/-- One attestation keeps the rule. -/
def Good (a : Attestation) : Prop := (a.verdict = VerdictPass ∨ a.verdict = VerdictRead) → a.readHead ≠ ""

theorem good_of_verdict {a : Attestation} (h1 : a.verdict ≠ VerdictPass) (h2 : a.verdict ≠ VerdictRead) : Good a :=
  fun hp => hp.elim (fun h => absurd h h1) (fun h => absurd h h2)

theorem good_of_head {a : Attestation} (h : a.readHead ≠ "") : Good a := fun _ => h

theorem fail_ne_pass : VerdictFail ≠ VerdictPass := by decide

theorem fail_ne_read : VerdictFail ≠ VerdictRead := by decide

theorem read_ne_pass : VerdictRead ≠ VerdictPass := by decide

/-! ## The frame -/

/-- The stepping's evidence keeps the rule. -/
def Ph (st : Stepping) : Prop := ∀ a ∈ st.s.evidence, Good a

def PhP (p : Bool × Stepping) : Prop := Ph p.2

def PhStep : ForInStep Stepping → Prop
  | .yield y => Ph y
  | .done y => Ph y

def PhStepM {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ph z.1
  | .done z => Ph z.1

def OptPh (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → PhP r

def OptPhStep {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptPh z.1
  | .done z => OptPh z.1

theorem ph_init (s : State) (t : Core.Time) (h : PassReadHead s) : Ph { s, effects := [], «at» := t } := h

theorem ph_emit {st : Stepping} {f : Effect} (h : Ph st) : Ph (emit st f).2 := by
  unfold emit
  exact h

theorem ph_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Ph a) (hb : Ph b) : Ph (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A write of a stepping that keeps its evidence, whatever else it writes. -/
theorem ph_update {x : Stepping} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : Ph x) :
    Ph ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, x.s.evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  h

/-- `putAttestation` keeps the old rows and puts the new one. -/
theorem mem_putAttestation {ev : List Attestation} {a x : Attestation} (h : x ∈ putAttestation ev a) :
    x ∈ ev ∨ x = a := by
  unfold putAttestation at h
  dsimp only at h
  split at h
  · exact Or.inl h
  · rcases mem_put_cases h with h | h
    · exact Or.inr h
    · exact Or.inl h

theorem good_put {ev : List Attestation} {a : Attestation} (hev : ∀ x ∈ ev, Good x) (ha : Good a) :
    ∀ x ∈ putAttestation ev a, Good x := by
  intro x hx
  rcases mem_putAttestation hx with h | h
  · exact hev x h
  · rw [h]; exact ha

/-- A write of a stepping that puts one attestation that keeps the rule into its evidence. -/
theorem ph_put {x : Stepping} {a : Attestation} {issue tree owner : String} {generation : Int64}
    {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : Ph x) (ha : Good a) :
    Ph ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, putAttestation x.s.evidence a, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  good_put h ha

/-- A write of the input state `s0` of an event that keeps its evidence. -/
theorem ph_updateS {s0 : State} {issue tree owner : String} {generation : Int64} {lingers mergerOwed : Bool}
    {receipts : List MergerReceipt} {attests : Bool} {told : List Told}
    {pullRequest : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task} {runs : List Run}
    {rows : List Row} {applied : List Applied} {owed : List Owed} {lastEffect : Core.EffectID} {planRoles : List String}
    {outOfWorkflow : Bool} {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot} {linked : List PullRequest}
    {closeHeld : Bool} {entries : List RoleEntry} {agentWaiters : List AgentWaiter} {runningAgentsKnown : Bool}
    {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits mergeCannotLand : Bool}
    {effects : List Effect} {at' : Core.Time} (h : PassReadHead s0) :
    Ph ⟨⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, s0.evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ :=
  h

theorem ph_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Ph m) (hk : ∀ y, Ph y → Ph (k y)) :
    Ph (m >>= k) := hk _ hm

theorem phP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Ph m)
    (hk : ∀ y, Ph y → PhP (k y)) : PhP (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem ph_pure {x : Stepping} (h : Ph x) : Ph (pure x : Id Stepping) := h

theorem ph_run {x : Id Stepping} (h : Ph x) : Ph (Id.run x) := h

theorem phP_run {x : Id (Bool × Stepping)} (h : PhP x) : PhP (Id.run x) := h

theorem phP_pure {b : Bool} {x : Stepping} (h : Ph x) : PhP (pure (b, x) : Id (Bool × Stepping)) := h

theorem phP_mk {b : Bool} {x : Stepping} (h : Ph x) : PhP (b, x) := h

theorem phP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : PhP a) (hb : PhP b) :
    PhP (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ph_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Ph init) (hf : ∀ a ∈ l, ∀ y, Ph y → PhStep (f a y)) : Ph (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ph_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ph init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ph y.1 → PhStepM (f a y)) : Ph (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ph_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Ph (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ph y.1 → Ph (k y)) : Ph (m >>= k : Id Stepping) := hk _ hm

theorem phStepM_yield {β : Type} {a : Stepping} {b : β} (h : Ph a) :
    PhStepM (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem phStepM_done {β : Type} {a : Stepping} {b : β} (h : Ph a) :
    PhStepM (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem phStepM_yield_var {β : Type} {y : Stepping × β} (h : Ph y.1) :
    PhStepM (pure (ForInStep.yield y) : Id _) := h

theorem phStepM_done_var {β : Type} {y : Stepping × β} (h : Ph y.1) :
    PhStepM (pure (ForInStep.done y) : Id _) := h

theorem phStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Ph m)
    (hk : ∀ y, Ph y → PhStep (k y)) : PhStep (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem phStep_yield {y : Stepping} (h : Ph y) : PhStep (pure (ForInStep.yield y) : Id _) := h

theorem phStep_done {y : Stepping} (h : Ph y) : PhStep (pure (ForInStep.done y) : Id _) := h

theorem phStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : PhStep a) (hb : PhStep b) :
    PhStep (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem optPh_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptPh init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptPh y.1 → OptPhStep (f a y)) :
    OptPh (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem phP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptPh (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptPh y.1 → PhP (k y)) :
    PhP (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optPhStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Ph x) :
    OptPhStep (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optPhStep_yield_none {β : Type} {c : β} : OptPhStep (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optPhStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptPh o) :
    OptPhStep (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optPh_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptPh o) (hr : o = some r) :
    PhP (pure r : Id (Bool × Stepping)) := h r hr

theorem optPh_none : OptPh none := by
  intro r hr
  cases hr

theorem ph_emit' {st : Stepping} {f : Effect} (h : Ph st) : Ph (emit st f).2 := ph_emit h

/-- The output of an event keeps the rule. -/
def PhR (p : State × List Effect) : Prop := PassReadHead p.1

theorem ph_init' {s : State} {e : List Effect} {t : Core.Time} (h : PassReadHead s) : Ph ⟨s, e, t⟩ := h

theorem phR_mk {x : Stepping} {l : List Effect} (h : Ph x) : PhR (x.s, l) := h

theorem phR_same {s : State} {l : List Effect} (h : PassReadHead s) : PhR (s, l) := h

theorem phR_state {e : State} {l : List Effect} (h : Ph ⟨e, [], 0⟩) : PhR (e, l) := h

theorem phR_pure {p : State × List Effect} (h : PhR p) : PhR (pure p : Id (State × List Effect)) := h

theorem phR_run {x : Id (State × List Effect)} (h : PhR x) : PhR (Id.run x) := h

theorem phR_ite {a b : Id (State × List Effect)} {c : Prop} [Decidable c] (ha : PhR a) (hb : PhR b) :
    PhR (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem phR_bind {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : Ph m)
    (hk : ∀ y, Ph y → PhR (k y)) : PhR (m >>= k : Id (State × List Effect)) := hk _ hm

theorem phR_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : Ph (Id.run m).1) (hk : ∀ y : Stepping × β, Ph y.1 → PhR (k y)) :
    PhR (m >>= k : Id (State × List Effect)) := hk _ hm

theorem ph_of_s {y : Stepping} {e : List Effect} {t : Core.Time} (h : Ph y) : Ph ⟨y.s, e, t⟩ := h

theorem prh_s {y : Stepping} (h : Ph y) : PassReadHead y.s := h

theorem prh_fst {p : State × List Effect} (h : PhR p) : PassReadHead p.1 := h

theorem prh_state {e : State} (h : Ph ⟨e, [], 0⟩) : PassReadHead e := h

theorem prh_ite {a b : State} {c : Prop} [Decidable c] (ha : PassReadHead a) (hb : PassReadHead b) :
    PassReadHead (if c then a else b) := by
  split
  · exact ha
  · exact hb

open Lean Elab Tactic Meta in
/-- One step of `Ph`, `PhP` or `PhStep` by the head of the term the goal names (`StartRunFrame.rf_step`'s walk). -/
elab "ph_step" : tactic => do
  let tgt ← withTransparency .none <| whnf (← instantiateMVars (← getMainTarget))
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do
    throwError "ph_step: expected an applied evidence frame predicate"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.PassHead.Ph || pred == some ``Workflow.PassHead.PhP ||
      pred == some ``Workflow.PassHead.PhStep || pred == some ``Workflow.PassHead.PhStepM ||
      pred == some ``Workflow.PassHead.OptPh || pred == some ``Workflow.PassHead.OptPhStep ||
      pred == some ``Workflow.PassHead.PhR || pred == some ``Workflow.Progress.PassReadHead do
    throwError "ph_step: the goal is no evidence frame predicate"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.Progress.PassReadHead then
    let isSProj := match x with
      | .proj ``Workflow.Stepping 0 _ => true
      | _ => x.isAppOfArity ``Workflow.Stepping.s 1
    let isFst := match x with
      | .proj ``Prod 0 _ => true
      | _ => x.isAppOfArity ``Prod.fst 3
    if x.isAppOf ``ite then evalTactic (← `(tactic| first | apply prh_ite | split))
    else if isSProj then evalTactic (← `(tactic| apply prh_s))
    else if isFst then evalTactic (← `(tactic| apply prh_fst))
    else if x.isAppOf ``Workflow.State.mk then evalTactic (← `(tactic| apply prh_state))
    else evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.PassHead.OptPh then
    evalTactic (← `(tactic| first | exact optPh_none | apply optPh_forIn))
    return
  if pred == some ``Workflow.PassHead.PhStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply phStepM_done_var; assumption | apply phStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply phStepM_yield_var; assumption | apply phStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.PassHead.OptPhStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optPhStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optPhStep_yield_none | apply optPhStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.PassHead.Ph then `(tactic| first | apply ph_ite | split)
      else if pred == some ``Workflow.PassHead.PhP then `(tactic| first | apply phP_ite | split)
      else if pred == some ``Workflow.PassHead.PhStep then `(tactic| first | apply phStep_ite | split)
      else if pred == some ``Workflow.PassHead.PhR then `(tactic| first | apply phR_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.PassHead.PhP then `(tactic| first | apply phP_bind | apply phP_bind_early)
        else if pred == some ``Workflow.PassHead.PhStep then `(tactic| apply phStep_bind)
        else if pred == some ``Workflow.PassHead.PhR then `(tactic| first | apply phR_bind | apply phR_bind_fst)
        else `(tactic| first | apply ph_bind | apply ph_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ph_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ph_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.PassHead.PhP then `(tactic| apply phP_run)
        else if pred == some ``Workflow.PassHead.PhR then `(tactic| apply phR_run)
        else `(tactic| apply ph_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.PassHead.PhStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply phStep_yield)
          | _ => `(tactic| apply phStep_done)
        else if pred == some ``Workflow.PassHead.PhP then
          if x.appArg!.isFVar then `(tactic| (apply optPh_some <;> assumption)) else `(tactic| apply phP_pure)
        else if pred == some ``Workflow.PassHead.PhR then `(tactic| apply phR_pure)
        else `(tactic| apply ph_pure)
      else if c == ``Prod.mk then
        if pred == some ``Workflow.PassHead.PhR then
          let a := x.getArg! 2
          let isStepState := match a with
            | .proj ``Workflow.Stepping 0 _ => true
            | _ => a.isAppOfArity ``Workflow.Stepping.s 1
          if isStepState then `(tactic| apply phR_mk)
          else if a.isFVar then `(tactic| apply phR_same)
          else `(tactic| apply phR_state)
        else `(tactic| apply phP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| apply ph_emit')
        | some c' =>
          let lemma := Name.str `Workflow.PassHead.Ph c'.componentsRev.head!.toString
          unless env.contains lemma do throwError "ph_step: no lemma {lemma}"
          let id := mkIdent lemma
          `(tactic| apply $id)
        | none => throwError "ph_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        let st := x.getArg! 0
        if st.isAppOf ``Workflow.State.mk then
          let ev := st.getArg! 8
          let base : Option Expr := match ev with
            | .proj ``Workflow.State 8 b => some b
            | _ => if ev.isAppOfArity ``Workflow.State.evidence 1 then some ev.appArg! else none
          let fromStep := match base with
            | some (.proj ``Workflow.Stepping 0 _) => true
            | some b => b.isAppOfArity ``Workflow.Stepping.s 1
            | none => false
          if ev.isAppOf ``Workflow.putAttestation then `(tactic| apply ph_put)
          else if fromStep then `(tactic| apply ph_update)
          else `(tactic| apply ph_updateS)
        else
          let isSProj := match st with
            | .proj ``Workflow.Stepping 0 _ => true
            | _ => st.isAppOfArity ``Workflow.Stepping.s 1
          if isSProj then `(tactic| apply ph_of_s) else `(tactic| apply ph_init')
      else do
        let lemma := Name.str `Workflow.PassHead.Ph c.componentsRev.head!.toString
        unless env.contains lemma do throwError "ph_step: no lemma {lemma}"
        let id := mkIdent lemma
        `(tactic| apply $id)
    | none => throwError "ph_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The rows each writer puts -/

/-- A loop that puts each attestation of `l` into the stepping's evidence keeps the rule where each of them does. -/
theorem ph_forIn_put {l : List Attestation} {x : Stepping} {f : Attestation → Stepping → Id (ForInStep Stepping)}
    (hf : ∀ a b, (Id.run (f a b)).value.s.evidence = putAttestation b.s.evidence a)
    (hl : ∀ a ∈ l, Good a) (h : Ph x) : Ph (Id.run (forIn l x f)) := by
  refine forIn_inv Ph h ?_
  intro a ha b hb
  show ∀ y ∈ (Id.run (f a b)).value.s.evidence, Good y
  rw [hf a b]
  exact good_put hb (hl a ha)

/-- The stamp a fail with no receipt takes as it is written (`stampFail`) writes the receipt alone: its verdict and
read head, which the rule reads, stand. -/
theorem good_stampFail {ts : List Task} {a : Attestation} (h : Good a) : Good (stampFail ts a) := by
  unfold Good
  rw [stampFail_verdict, stampFail_readHead]
  exact h

/-- `ph_forIn_put` for a loop that stamps each attestation as it puts it (`stampFail`). -/
theorem ph_forIn_putStamped {l : List Attestation} {x : Stepping}
    {f : Attestation → Stepping → Id (ForInStep Stepping)}
    (hf : ∀ a b, (Id.run (f a b)).value.s.evidence = putAttestation b.s.evidence (stampFail b.s.tasks a))
    (hl : ∀ a ∈ l, Good a) (h : Ph x) : Ph (Id.run (forIn l x f)) := by
  refine forIn_inv Ph h ?_
  intro a ha b hb
  show ∀ y ∈ (Id.run (f a b)).value.s.evidence, Good y
  rw [hf a b]
  exact good_put hb (good_stampFail (hl a ha))

/-- Every row `attestationsKept` builds records the report's commit as its read head (`Attest.lean:421-422`). -/
theorem attestationsKept_readHead (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    ∀ a ∈ attestationsKept s t row entry r, a.readHead = r.commit := by
  ok_unfold [attestationsKept]
  refine forIn_inv (fun kept : List Attestation => ∀ a ∈ kept, a.readHead = r.commit) (by simp) ?_
  intro id _ b hb
  dsimp only [Id.run, pure, ForInStep.value]
  intro a ha
  rcases List.mem_append.mp ha with ha | ha
  · exact hb a ha
  · rw [List.mem_singleton.mp ha]

/-- Where the step attests no input, `attestationsKept` builds no row (`Attest.lean:409, 420`). -/
theorem attestationsKept_nil {s : State} {t : Task} {row : Row} {entry : Run} {r : Report}
    (h : attestedInputs s t t.«at» = []) : attestationsKept s t row entry r = [] := by
  unfold attestationsKept
  simp only [h]
  rfl

theorem putInput_ne (l : List Input) (x : Input) : putInput l x ≠ [] := by
  intro h
  have := mem_put_self l x (fun x y => compare x.key y.key)
  unfold putInput at h
  rw [h] at this
  exact List.not_mem_nil this

/-- The loop of `completionInputs` over the attested inputs (`Attest.lean:158-162`): it stops with `([], false)`, or runs
to its end putting an input each pass, so where it ran over some input and did not stop, its inputs are not empty. -/
theorem putLoop {l : List String} (hl : l ≠ []) {acc : List Input}
    {f : String → Option (List Input × Bool) × List Input → Id (ForInStep (Option (List Input × Bool) × List Input))}
    (hf : ∀ x u, f x u = pure (.done (some ([], false), u.2)) ∨ ∃ y, y ≠ [] ∧ f x u = pure (.yield (none, y))) :
    ((Id.run (forIn l (none, acc) f)).1 = none ∨ (Id.run (forIn l (none, acc) f)).1 = some ([], false)) ∧
      ((Id.run (forIn l (none, acc) f)).1 = none → (Id.run (forIn l (none, acc) f)).2 ≠ []) := by
  cases l with
  | nil => exact absurd rfl hl
  | cons x xs =>
    rw [List.forIn_cons]
    rcases hf x (none, acc) with hd | ⟨y, hy, hd⟩
    · rw [hd]
      exact ⟨Or.inr rfl, fun h => by cases h⟩
    · rw [hd]
      show (((forIn xs (none, y) f : Id _)).1 = none ∨ _) ∧ _
      refine forIn_inv (fun u : Option (List Input × Bool) × List Input =>
          (u.1 = none ∨ u.1 = some ([], false)) ∧ (u.1 = none → u.2 ≠ [])) ⟨Or.inl rfl, fun _ => hy⟩ ?_
      intro z _ u _
      rcases hf z u with hd' | ⟨y', hy', hd'⟩
      · rw [hd']
        exact ⟨Or.inr rfl, fun h => by cases h⟩
      · rw [hd']
        exact ⟨Or.inl rfl, fun _ => hy'⟩

/-- Where `completionInputs` is ready and the step attests some input, its expected inputs are not empty: it put each
attested input (`Attest.lean:158-163`). -/
theorem completionInputs_ne {s : State} {t : Task} {p : Int64} (hr : (completionInputs s t p).2 = true)
    (hn : attestedInputs s t p ≠ []) : (completionInputs s t p).1 ≠ [] := by
  have tail : ∀ acc : List Input,
      let res := Id.run (forIn (attestedInputs s t p) ((none : Option (List Input × Bool)), acc) fun id __s =>
        if ((taskOf s.tasks id).fst.passedHead == "" || id != t.id && !stepsPassed (taskOf s.tasks id).fst) = true then
          pure (ForInStep.done (some ([], false), __s.snd))
        else pure (ForInStep.yield (none, putInput __s.snd { key := id, head := (taskOf s.tasks id).fst.passedHead })))
      (res.1 = none ∨ res.1 = some ([], false)) ∧ (res.1 = none → res.2 ≠ []) := by
    intro acc
    exact putLoop hn fun x u => by
      split
      · exact Or.inl rfl
      · exact Or.inr ⟨_, putInput_ne _ _, rfl⟩
  unfold completionInputs at hr ⊢
  split at hr
  · rename_i hi
    simp only [hi, ↓reduceIte, Id.run_bind] at hr ⊢
    obtain ⟨h1, h2⟩ := tail (Id.run (forIn t.joinedInputs [] fun «in» __s =>
      if (!"attestation:".toList.isPrefixOf «in».key.toList && !"head:".toList.isPrefixOf «in».key.toList &&
          !"read:".toList.isPrefixOf «in».key.toList) = true then
        pure (ForInStep.yield (__s ++ [«in»]))
      else pure (ForInStep.yield __s)))
    rcases h1 with h1 | h1
    · simp only [h1, Id.run_pure] at hr ⊢
      exact h2 h1
    · simp only [h1, Id.run_pure] at hr
      exact absurd hr (by decide)
  · rename_i hi
    simp only [hi, Bool.false_eq_true, ↓reduceIte] at hr ⊢
    split at hr
    · exact absurd hr (by decide)
    · rename_i hj
      simp only [hj, Bool.false_eq_true, ↓reduceIte, Id.run_bind] at hr ⊢
      obtain ⟨h1, h2⟩ := tail (joinInputs s.tasks t).1
      rcases h1 with h1 | h1
      · simp only [h1, Id.run_pure] at hr ⊢
        exact h2 h1
      · simp only [h1, Id.run_pure] at hr
        exact absurd hr (by decide)

/-- The check of every expected input `attestationOf` makes before it keeps rows (`Attest.lean:518-521`): it stops with
a refusal that keeps no row, or runs to its end, and where it ran over some input, the report has a commit. -/
theorem oldHeadLoop {commit : String} {l : List Input}
    {f : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hf : ∀ x u, (∃ v : List Attestation × String × String, v.1 = [] ∧ f x u = pure (.done (some v, ()))) ∨
      (commit ≠ "" ∧ f x u = pure (.yield (none, ())))) :
    (∀ v, (Id.run (forIn l (none, ()) f)).1 = some v → v.1 = []) ∧
      ((Id.run (forIn l (none, ()) f)).1 = none → l ≠ [] → commit ≠ "") := by
  have inv : ∀ (l : List Input),
      ∀ v, (Id.run (forIn l ((none : Option (List Attestation × String × String)), ()) f)).1 = some v → v.1 = [] := by
    intro l
    refine forIn_inv (fun u : Option (List Attestation × String × String) × Unit => ∀ v, u.1 = some v → v.1 = [])
      (fun v h => by cases h) ?_
    intro x _ u _
    rcases hf x u with ⟨w, hw, hd⟩ | ⟨_, hd⟩
    · rw [hd]
      intro v hv
      cases hv
      exact hw
    · rw [hd]
      intro v hv
      cases hv
  refine ⟨inv l, fun hnone hl => ?_⟩
  cases l with
  | nil => exact absurd rfl hl
  | cons x xs =>
    rw [List.forIn_cons] at hnone
    rcases hf x (none, ()) with ⟨w, _, hd⟩ | ⟨hc, _⟩
    · rw [hd] at hnone
      cases hnone
    · exact hc

/-- A member of `if c then [] else X` is a member of `X`, where `c` fails. -/
theorem mem_ite_nil {α : Type} {c : Prop} [Decidable c] {a : α} {X : List α} (h : a ∈ (if c then [] else X)) :
    ¬ c ∧ a ∈ X := by
  split at h
  · exact absurd h List.not_mem_nil
  · exact ⟨‹_›, h⟩

/-- **Every row a report keeps records a read head where it is a pass**, whatever the state and the report: each early
return of `attestationOf` keeps no row (the pass naming failed tasks refused among them), and its rows
(`attestationsKept`) come after its check of every expected input, which refuses a report with no commit; where the step
attests some input, that input is expected (`completionInputs_ne`), so the check ran and the commit, each row's read
head, is not empty. -/
theorem attestationOf_good (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    ∀ a ∈ (attestationOf s t row entry r current late).1, Good a := by
  intro a ha
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2,
    attestationOf] at ha
  simp only [apply_ite Id.run, apply_ite Prod.fst, Id.run_pure, Id.run_bind] at ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  obtain ⟨hready, ha⟩ := mem_ite_nil ha
  obtain ⟨-, ha⟩ := mem_ite_nil ha
  split at ha
  · rename_i v hv
    have h1 := (oldHeadLoop (commit := r.commit) (fun x u => by
      split
      · exact Or.inl ⟨_, rfl, rfl⟩
      · rename_i hc
        refine Or.inr ⟨fun he => hc ?_, rfl⟩
        simp [he])).1 v hv
    simp only [Id.run_pure, h1] at ha
    exact absurd ha List.not_mem_nil
  · rename_i hv
    have h2 := (oldHeadLoop (commit := r.commit) (fun x u => by
      split
      · exact Or.inl ⟨_, rfl, rfl⟩
      · rename_i hc
        refine Or.inr ⟨fun he => hc ?_, rfl⟩
        simp [he])).2 hv
    simp only [Id.run_pure] at ha
    have hk := attestationsKept_readHead s t row entry r a ha
    refine good_of_head ?_
    rw [hk]
    refine h2 ?_
    have hn : attestedInputs s t t.«at» ≠ [] := by
      intro hnil
      rw [attestationsKept_nil hnil] at ha
      exact List.not_mem_nil ha
    exact completionInputs_ne (by simpa using hready) hn

/-! ## Every function of the step keeps the frame -/

theorem Ph.tellEnded {st : Stepping} {n : Notice} (h : Ph st) : Ph (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact ph_emit h
  · exact h

theorem Ph.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Ph st) : Ph (owe st k o) := by
  ok_unfold [Workflow.owe]
  repeat' ph_step

theorem Ph.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Ph st) :
    Ph (mootOwed st m by_) := by
  ok_unfold [Workflow.mootOwed]
  repeat' ph_step

/-- A task's leaving of its place (`leftFrom`, LEGION 2026-12-19 04:37:14Z) moots starts owed to it there. -/
theorem Ph.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Ph st) : Ph (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · exact Ph.mootOwed h
  · exact h

theorem Ph.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Ph st) :
    Ph (closeOwed st m outcome) := by
  ok_unfold [Workflow.closeOwed]
  repeat' ph_step

theorem Ph.forgetRunningAgent {st : Stepping} {task : String} (h : Ph st) : Ph (forgetRunningAgent st task) := by
  rw [forgetRunningAgent_spec]
  exact h

theorem Ph.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ph st) :
    Ph (rememberRunningAgent st t step claim) := by
  rw [rememberRunningAgent_spec]
  exact h

theorem Ph.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ph st) :
    Ph (rememberHeldRetroAgent st task) := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq st task
  rw [hr]
  exact h

theorem Ph.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ph st) :
    Ph (setAgentWaitFailure st episode failed) := by
  obtain ⟨ws, hr⟩ := setAgentWaitFailure_eq st episode failed
  rw [hr]
  exact h

theorem Ph.removeAgentWait {st : Stepping} {i : Nat} (h : Ph st) : Ph (removeAgentWait st i) := h

theorem Ph.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ph st) :
    Ph (mootAgentWait st i by_) := by
  unfold Workflow.mootAgentWait Workflow.removeAgentWait emit
  exact h

theorem Ph.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ph st) :
    Ph (mootAgentTask st task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' ph_step

theorem Ph.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Ph st) :
    Ph (waitAgent st t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' ph_step

theorem Ph.spend {st : Stepping} {r : Report} (h : Ph st) : Ph (spend st r) := h

theorem Ph.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Ph st) :
    Ph (tellPullRequestAtAnotherHead st t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ph_step

theorem Ph.tellInputHead {st : Stepping} {input source verdict head : String} (h : Ph st) :
    Ph (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ph_step

theorem Ph.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ph st) :
    Ph (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ph_step

/-- A report's evidence keeps the rule where each row it keeps does. -/
theorem Ph.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (hk : ∀ a ∈ kept, Good a) (h : Ph st) : Ph (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' ph_step
  all_goals first | exact good_stampFail (hk _ ‹_›) | exact hk _ ‹_› | skip

theorem Ph.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ph st) :
    Ph (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ph_step

theorem Ph.waitAttestation {st : Stepping} {ti : Nat} (h : Ph st) : Ph (waitAttestation st ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' ph_step

theorem Ph.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ph st) :
    Ph (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ph_step

theorem Ph.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ph st) :
    Ph (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ph_step

theorem Ph.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Ph st) : Ph (awaitChildren st ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ph_step

theorem Ph.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ph st) :
    Ph (holdsStart st t mb c n).2 := by
  show PhP _
  ok_unfold [Workflow.holdsStart]
  repeat' ph_step

theorem Ph.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Ph st) :
    Ph (tellStuckMergeState st t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ph_step

theorem Ph.tellOnce {st : Stepping} {t : Task} {kind : String} {entry : Int64} {pull head claim role body : String}
    (h : Ph st) : Ph (tellOnce st t kind entry pull head claim role body) := by
  ok_unfold [Workflow.tellOnce]
  repeat' ph_step

theorem Ph.tellFailStands {st : Stepping} {t : Task} {role head claim : String} {failed : List String} (h : Ph st) :
    Ph (tellFailStands st t role head claim failed) := by
  unfold Workflow.tellFailStands
  exact Ph.tellOnce h

theorem Ph.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ph st) : Ph (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' ph_step

theorem Ph.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Ph st) : Ph (openRound st ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' ph_step

theorem Ph.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Ph st) :
    Ph (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ph_step

theorem Ph.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ph st) :
    Ph (tellRejection st t row other) := by
  unfold Workflow.tellRejection
  split
  · exact Ph.tellReviewerOnce h
  · exact h

theorem Ph.tellRequestOnMain {st : Stepping} {t : Task} {row : Row} {at' : Core.Time} (h : Ph st) :
    Ph (tellRequestOnMain st t row at') := by
  unfold Workflow.tellRequestOnMain
  dsimp only
  split
  · exact Ph.tellReviewerOnce h
  · exact h

/-- A bind whose first part meets an invariant `I` every continuation reads. -/
theorem phP_bind_inv {β : Type} {m : Id β} {k : β → Id (Bool × Stepping)} (I : β → Prop) (hm : I (Id.run m))
    (hk : ∀ y, I y → PhP (k y)) : PhP (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem value_ite {β : Type} {c : Prop} [Decidable c] (a b : ForInStep β) :
    (if c then a else b).value = if c then a.value else b.value := by
  split <;> rfl

/-- A review round's approval keeps the rule: its rows are passes at the decision's head, which it checked is not
empty (`Review.lean:368-369, 382-384`). -/
theorem Ph.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ph st) :
    Ph (approveAttestation st t row).2 := by
  show PhP _
  ok_unfold [Workflow.approveAttestation]
  split
  · exact h
  split
  · exact h
  rename_i hne
  have hh : row.decision.head ≠ "" := by
    intro he
    simp [he] at hne
  apply phP_run
  refine phP_bind_inv (fun y => OptPh y.1 ∧ ∀ a ∈ y.2, Good a) ?_ ?_
  · refine forIn_inv (fun y : Option (Bool × Stepping) × List Attestation => OptPh y.1 ∧ ∀ a ∈ y.2, Good a)
      ⟨optPh_none, by simp⟩ ?_
    intro id _ b hb
    simp only [Id.run, pure, value_ite]
    dsimp only [ForInStep.value]
    split
    · exact ⟨fun r hr => by cases hr; exact h, hb.2⟩
    · split
      · exact ⟨fun r hr => by cases hr; exact h, hb.2⟩
      · refine ⟨optPh_none, ?_⟩
        intro a ha
        rcases List.mem_append.mp ha with ha | ha
        · exact hb.2 a ha
        · rw [List.mem_singleton.mp ha]
          exact good_of_head hh
  · rintro y ⟨hy1, hy2⟩
    split
    · exact hy1 _ ‹_›
    · apply phP_bind
      · exact ph_forIn_putStamped (fun _ _ => rfl) hy2 h
      · intro z hz
        exact hz

/-- A review round's rejection keeps the rule: the one row it writes is a fail (`Review.lean:455-459`). -/
theorem Ph.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ph st) :
    Ph (rejectedAttestation st t row).2 := by
  show PhP _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' ph_step
  all_goals first | exact good_of_verdict fail_ne_pass fail_ne_read | skip

theorem Ph.finishPass {st : Stepping} (h : Ph st) : Ph (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' ph_step

theorem Ph.finishRounds {st : Stepping} : ∀ {n : Nat}, Ph st → Ph (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    dsimp only
    split
    · exact Ph.finishPass h
    · exact Ph.finishRounds (Ph.finishPass h)

theorem Ph.finishAttested {st : Stepping} (h : Ph st) : Ph (finishAttested st) := Ph.finishRounds h

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem Ph.mergeAttested {st : Stepping} {ti : Nat} (h : Ph st) : Ph (mergeAttested st ti).2 := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact Ph.finishAttested h
  · exact Ph.queueAttestationRead (Ph.finishAttested h)

theorem Ph.passAttested {st : Stepping} {ti : Nat} (h : Ph st) : Ph (passAttested st ti).2 := by
  show PhP _
  ok_unfold [Workflow.passAttested]
  repeat' ph_step

/-- The clear of the round a rejoin enters (`clearRejoinedRound`, LEGION 2026-12-19 11:30:16Z) writes the rows and the
linked pull requests alone, which the rule does not read. -/
theorem Ph.clearRejoinedRound {st : Stepping} {t : Task} {place : Int64} {step : LineStep} (h : Ph st) :
    Ph (clearRejoinedRound st t place step) := by
  rw [Workflow.clearRejoinedRound_eq]
  exact h

theorem Ph.rejoinAttester {st : Stepping} {ti : Nat} (h : Ph st) : Ph (rejoinAttester st ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' ph_step

theorem Ph.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ph st) : Ph (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ph_step

theorem Ph.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Ph st) :
    Ph (enterReady st t step claim mb c reason n fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  repeat' ph_step

theorem Ph.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ph st) : Ph (enter st t mb c reason n) := by
  ok_unfold [Workflow.enter]
  repeat' ph_step

theorem Ph.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ph st) :
    Ph (moveOn st ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' ph_step

/-- The record of a defect of work on main (`recordDefect`, R7) emits its effect alone and writes no evidence. -/
theorem Ph.recordDefect {st : Stepping} {t failed : Task} {role head summary record key : String}
    {allOnMain : Bool} (h : Ph st) : Ph (recordDefect st t failed role head summary record key allOnMain) := by
  ok_unfold [Workflow.recordDefect]
  repeat' ph_step

/-- A failure that names only work on main goes on as after a pass (`goesOnFailed`, R7): a move on. -/
theorem Ph.goesOnFailed {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ph st) :
    Ph (goesOnFailed st ti c n w) := Ph.moveOn h

/-- A fold of steps that each keep the rule keeps it. -/
theorem Ph.foldl {α : Type} {f : Stepping → α → Stepping} (hf : ∀ x a, Ph x → Ph (f x a)) :
    ∀ {l : List α} {x : Stepping}, Ph x → Ph (l.foldl f x)
  | [], _, h => h
  | a :: l, x, h => Ph.foldl (l := l) hf (hf x a h)

/-- The record of a failure's defects of work on main (`recordMergedDefects`, R7): a defect for each named task on
main, and the mark of the row the report wrote; no evidence written. -/
theorem Ph.recordMergedDefects {st : Stepping} {t : Task} {row : Row} {r : Report} (h : Ph st) :
    Ph (recordMergedDefects st t row r).2 := by
  ok_unfold [Workflow.recordMergedDefects]
  repeat' ph_step

/-- The core's record of a report-decided review (`recordReport`, Go ab3771a5) writes the rows alone, no evidence. -/
theorem Ph.recordReport {st : Stepping} {t : Task} {row : Row} {entry : Run} {r : Report} (h : Ph st) :
    Ph (recordReport st t row entry r) := h

private theorem Ph.returnInput0 {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Ph st) : Ph (returnInput st id place why c) := by
  ok_unfold [Workflow.returnInput]
  try simp only [Bool.false_eq_true, ↓reduceIte]
  repeat' ph_step

/-- The receipt a return writes (`markReturned`) changes the found fail's receipt alone, so its verdict and read head,
which the rule reads, stand. -/
theorem good_markReturned {ev : List Attestation} {ts : List Task} {input attester : String} {place : Int64}
    (h : ∀ x ∈ ev, Good x) : ∀ x ∈ markReturned ev ts input attester place, Good x := by
  induction ev with
  | nil => exact h
  | cons a ev ih =>
    have htail : ∀ x ∈ ev, Good x := fun x hx => h x (List.mem_cons_of_mem _ hx)
    simp only [markReturned]
    split
    · intro x hx
      rcases List.mem_cons.mp hx with rfl | hx
      · exact h a List.mem_cons_self
      · exact htail x hx
    · intro x hx
      rcases List.mem_cons.mp hx with heq | hx
      · subst x
        exact h a List.mem_cons_self
      · exact ih htail x hx

/-- The return, marked or not (`returnInput`'s `mark`): the marked one writes the receipt (`good_markReturned`). -/
theorem Ph.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff} {mark : Bool}
    (h : Ph st) : Ph (returnInput st id place why c mark) := by
  cases mark
  · exact Ph.returnInput0 h
  · rw [returnInput_marked_eq]
    exact good_markReturned (Ph.returnInput0 h)

theorem Ph.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Ph st) : Ph (returnInputs st ids base c) := by
  ok_unfold [Workflow.returnInputs]
  repeat' ph_step

theorem Ph.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ph st) :
    Ph (returnAttested st ti c).2 := by
  show PhP _
  ok_unfold [Workflow.returnAttested]
  repeat' ph_step

theorem Ph.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ph st) : Ph (returnWork st ti rt c reason n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' ph_step

/-! ### The engine's review functions (`ReviewHandler.lean`) -/

/-- The engine's refusal of a rejection whose failure is main's writes a told mark and the reviewer's message
(`engineRejectionReturnsWork`), no evidence. -/
theorem Ph.engineRejectionReturnsWork {st : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : Ph st) : Ph (engineRejectionReturnsWork st t row failed other).2 := by
  show PhP _
  ok_unfold [Workflow.engineRejectionReturnsWork]
  repeat' ph_step
  all_goals (unfold Workflow.engineTell; repeat' ph_step)

/-- The engine's refusal of a rejection of a step GitHub does not decide writes a told mark and the reviewer's message
(`engineTellRequestOnMain`), no evidence. -/
theorem Ph.engineTellRequestOnMain {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ph st) :
    Ph (engineTellRequestOnMain st t row other).2 := by
  show PhP _
  ok_unfold [Workflow.engineTellRequestOnMain]
  repeat' ph_step
  all_goals (unfold Workflow.engineTell; repeat' ph_step)

/-- The engine's rejection writes one row, a fail (`ReviewHandler.lean`, `engineRejectedAttestation`). -/
theorem Ph.engineRejectedAttestation {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ph st) :
    Ph (engineRejectedAttestation st t row other).2 := by
  show PhP _
  ok_unfold [Workflow.engineRejectedAttestation]
  repeat' ph_step
  all_goals first
    | exact good_of_verdict fail_ne_pass fail_ne_read
    | exact Ph.engineRejectionReturnsWork ‹_›
    | exact Ph.engineTellRequestOnMain ‹_›
    | skip

theorem Ph.keepCore {b x : Stepping} (h : Ph x) : Ph (keepCore b x) := h

theorem Ph.engineTell {st : Stepping} {e : Effect} (h : Ph st) : Ph (engineTell st e) := h

theorem Ph.arrived {st : Stepping} (h : Ph st) : Ph (arrived st) := h

theorem Ph.seeReview {st : Stepping} {v : ReviewFact} (h : Ph st) : Ph (seeReview st v) := by
  unfold Workflow.seeReview
  split
  · exact h
  · exact h

theorem Ph.engineWait {st : Stepping} {ti : Nat} (h : Ph st) : Ph (engineWait st ti) := by
  unfold Workflow.engineWait
  dsimp only
  split
  · exact h
  · exact h

theorem Ph.engineEnter {st : Stepping} {ti : Nat} (h : Ph st) : Ph (engineEnter st ti) := by
  ok_unfold [Workflow.engineEnter]
  repeat' ph_step

theorem Ph.engineTellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : Ph st) : Ph (engineTellStuckMergeState st t row r said) := by
  ok_unfold [Workflow.engineTellStuckMergeState]
  repeat' ph_step

theorem Ph.engineTellStuckReview {st : Stepping} {t : Task} {r : Round} {said : String} (h : Ph st) :
    Ph (engineTellStuckReview st t r said) := by
  ok_unfold [Workflow.engineTellStuckReview]
  repeat' ph_step

theorem Ph.engineStuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : Ph st) : Ph (engineStuckRound st t row before r answered said) := by
  ok_unfold [Workflow.engineStuckRound]
  repeat' ph_step

/-! ### The engine's finish of passed tasks and its gate -/

/-- One round of the engine's finish tells the attested heads and makes tasks done, writing no evidence
(`engineFinishPass`). -/
theorem Ph.engineFinishPass {st : Stepping} (h : Ph st) : Ph (engineFinishPass st) := by
  ok_unfold [Workflow.engineFinishPass]
  repeat' ph_step

theorem Ph.engineFinishRounds : ∀ (n : Nat) {st : Stepping}, Ph st → Ph (engineFinishRounds n st)
  | 0, _, h => h
  | n + 1, st, h => by
    unfold Workflow.engineFinishRounds
    dsimp only
    split
    · exact Ph.engineFinishPass h
    · exact Ph.engineFinishRounds n (Ph.engineFinishPass h)

theorem Ph.engineFinishAttested {st : Stepping} (h : Ph st) : Ph (engineFinishAttested st) :=
  Ph.engineFinishRounds _ h

/-- The engine's gate finishes the passed tasks and reads; it writes no evidence (`engineMergeAttested`). -/
theorem Ph.engineMergeAttested {st : Stepping} {ti : Nat} (h : Ph st) : Ph (engineMergeAttested st ti).2 := by
  show PhP _
  ok_unfold [Workflow.engineMergeAttested]
  repeat' ph_step
  all_goals first | exact Ph.engineFinishAttested ‹_› | skip

/-! ### The engine's moves, which may err (`Option`) -/

/-- The walk of an engine move that may err, for `Ph`: its branches, its errors, its binds of the engine's moves
(each named lemma gives the invariant of the move's result), and the steppings it returns. -/
syntax "opt_ph" ("[" term,* "]")? : tactic

macro_rules
  | `(tactic| opt_ph) => `(tactic| opt_ph [])
  | `(tactic| opt_ph [$ls,*]) => do
    let binds ← ls.getElems.mapM fun l => `(tacticSeq| refine opt_bind ($l ?_) fun _ _ => ?_)
    let directs ← ls.getElems.mapM fun l => `(tacticSeq| refine $l ?_)
    `(tactic| (
      repeat' (first
        | exact opt_failure
        | exact opt_failure_bind
        | with_reducible apply opt_ite
        | with_reducible apply opt_pure
        | first | fail "no bind" $[| $binds]*
        | first | fail "no move" $[| $directs]*
        | split)
      all_goals (try dsimp only [ForInStep.value])
      all_goals (repeat' (first | assumption | ph_step))))

/-- The engine's gate in an `Option` walk, where `engineMoveOn` reads its pure result (`some`). -/
theorem optPh_gate {st : Stepping} {ti : Nat} (h : Ph st) :
    Opt (fun p : Bool × Stepping => Ph p.2) (some (engineMergeAttested st ti)) :=
  opt_some (Ph.engineMergeAttested h)

theorem Ph.engineMoveOn {st : Stepping} {ti : Nat} {row : Row} (h : Ph st) : Opt Ph (engineMoveOn st ti row) := by
  unfold Workflow.engineMoveOn
  dsimp only
  opt_ph [optPh_gate]

theorem Ph.engineReturnAttested {st : Stepping} {ti : Nat} {row : Row} {named : List String} (h : Ph st) :
    Opt Ph (engineReturnAttested st ti row named) := by
  unfold Workflow.engineReturnAttested
  dsimp only
  split
  · exact opt_failure_bind
  refine opt_bind (J := Ph) (opt_forIn _ _ _ Ph (Ph.engineWait h) fun id _ b hb =>
    opt_pure (Ph.keepCore (Ph.tellInputHead hb))) fun y hy => ?_
  refine opt_bind (J := Ph) (opt_forIn _ _ _ Ph hy fun id _ b hb => ?_) fun z hz => ?_
  · opt_ph
    all_goals exact good_markReturned hb
  · exact opt_pure hz

theorem Ph.engineReturnWork {st : Stepping} {ti : Nat} {row : Row} {named : List String} (h : Ph st) :
    Opt Ph (engineReturnWork st ti row named) := by
  unfold Workflow.engineReturnWork
  dsimp only
  opt_ph [Ph.engineReturnAttested]

/-- A read kept as a pass (`enginePassRead`) keeps its read head, which the rule gave the read. -/
theorem good_enginePassRead {ev : List Attestation} {t : Task} {entry : Int64} {id : String}
    (h : ∀ x ∈ ev, Good x) : ∀ x ∈ enginePassRead ev t entry id, Good x := by
  unfold enginePassRead
  split
  · rename_i hc
    refine good_put h (good_of_head ?_)
    simp only [Bool.and_eq_true, beq_iff_eq] at hc
    have hm := (DoneOnly.evidenceOf_found hc.1.1.1).1
    have hg : (evidenceOf ev id t.id t.«at»).1.readHead ≠ "" := h _ hm (Or.inr hc.2)
    exact hg
  · exact h

theorem good_engineReadsToPasses {t : Task} {entry : Int64} (inputs : List String) :
    ∀ (ev : List Attestation), (∀ x ∈ ev, Good x) → ∀ x ∈ engineReadsToPasses t entry inputs ev, Good x := by
  induction inputs with
  | nil => intro ev h; simpa only [engineReadsToPasses] using h
  | cons id rest ih =>
    intro ev h
    simp only [engineReadsToPasses]
    exact ih _ (good_enginePassRead h)

/-- The engine's keep of a reviewer's reads as passes where its report decides (`enginePassAttestedByReport`). -/
theorem Ph.enginePassAttestedByReport {st : Stepping} {t : Task} {entry : Int64} (h : Ph st) :
    Ph (enginePassAttestedByReport st t entry) :=
  good_engineReadsToPasses _ _ h

/-- The record of the accepted report (`engineRecordReport`) writes a row alone, no evidence. -/
theorem Ph.engineRecordReport {st : Stepping} {t : Task} {row : Row} (h : Ph st) :
    Ph (engineRecordReport st t row).1 := by
  unfold Workflow.engineRecordReport
  dsimp only
  split
  · exact h
  · exact h

theorem Ph.engineByReport {st : Stepping} {ti : Nat} {row : Row} (h : Ph st) : Opt Ph (engineByReport st ti row) := by
  unfold Workflow.engineByReport
  dsimp only
  split
  · exact opt_some h
  · split
    · exact opt_some (Ph.engineWait h)
    · split
      · exact Ph.engineMoveOn (Ph.enginePassAttestedByReport (Ph.engineRecordReport h))
      · split
        · exact Ph.engineMoveOn (Ph.engineRecordReport h)
        · exact Ph.engineReturnWork (Ph.engineRecordReport h)

/-- The engine's settle by the report (`engineSettleByReport`): a tell, then the report's decision. -/
theorem Ph.engineSettleByReport {st : Stepping} {ti : Nat} {row : Row} {r : Round} (h : Ph st) :
    Opt Ph (engineSettleByReport st ti row r) := by
  unfold Workflow.engineSettleByReport
  dsimp only
  split
  · exact Ph.engineByReport (Ph.engineTellRequestOnMain h)
  · exact Ph.engineByReport h

/-- The engine's settle of a review round writes the evidence only through its rejection, its approval and its keep of
reads as passes where the report decides. The settle by the report is taken first and by name (`Ph.engineSettleByReport`):
`opt_ph`'s trial unification of the other writes against it unfolds its decision past the heartbeat bound. -/
theorem Ph.engineSettleReview {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : Ph st) : Opt Ph (engineSettleReview st ti row before said answered) := by
  unfold Workflow.engineSettleReview
  dsimp only
  split
  · exact Ph.engineSettleByReport h
  · opt_ph [Ph.engineReturnWork, Ph.engineMoveOn]

/-- The end of a held completion (`endHold`) enters its task again and ends its run, writing no evidence. -/
theorem Ph.endHold {st : Stepping} {ti : Nat} {reason : String} {worked : StepRecord} (h : Ph st) :
    Ph (endHold st ti reason worked) := by
  ok_unfold [Workflow.endHold]
  repeat' ph_step

/-- A held completion applied as work on main (`applyOnMain`) moves its task on and writes its passed head, writing no
evidence. -/
theorem Ph.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Ph st) : Ph (applyOnMain st at' ti c n w head) := by
  ok_unfold [Workflow.applyOnMain]
  repeat' ph_step

theorem Ph.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ph st) : Ph (settleRound st ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' ph_step

/-- The settle of the attestations: the finish, then a rejoin (`rejoinAttester`) or a move (`moveOn`) of each task. -/
theorem Ph.settleAttestations {st : Stepping} (h : Ph st) : Ph (settleAttestations st) := by
  ok_unfold [Workflow.settleAttestations]
  repeat' ph_step

/-- The run end writes the open runs, the owed starts and the effects alone (`RunsEnded`). -/
theorem Ph.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Ph st) : Ph (endOverRuns st p) := by
  have hB := SettleRules.runsEnded_endOverRuns st p
  unfold SettleRules.RunsEnded at hB
  rw [hB]
  exact h

theorem Ph.releaseHeldRetro {st : Stepping} (h : Ph st) : Ph (releaseHeldRetro st) := by
  ok_unfold [Workflow.releaseHeldRetro, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ph_step

theorem Ph.joinCarried {st : Stepping} (h : Ph st) : Ph (joinCarried st) := by
  ok_unfold [Workflow.joinCarried, Std.Legacy.Range.forIn_eq_forIn_range']
  repeat' ph_step

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`. -/
theorem Ph.returnLacking {st : Stepping} (h : Ph st) : Ph (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · refine ph_run (ph_forIn h fun t _ y hy => phStep_yield ?_)
    unfold lackingStep
    split
    · rw [← returnInput_moved]
      exact Ph.returnInput hy
    · split
      · exact Ph.rejoinAttester hy
      · exact hy

/-! ## Every event keeps the rule -/

theorem Ph.refuse {st : Stepping} {status : Int64} {code words : String} (h : Ph st) :
    PhR (refuse st status code words) := by
  unfold Workflow.refuse emit
  exact h

theorem Ph.refuseSpent {st : Stepping} {r : Report} {code words : String} (h : Ph st) :
    PhR (refuseSpent st r code words) := Ph.refuse (Ph.spend h)

theorem Ph.servesNoRun {st : Stepping} {t : Task} {r : Report} (h : Ph st) : PhR (servesNoRun st t r) := by
  unfold Workflow.servesNoRun
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact h
  · split <;> exact Ph.refuse h

theorem Ph.settleStep {st : Stepping} (h : Ph st) : PhR (report.settleStep st) := Ph.settleAttestations h

/-- A report keeps the rule: its one evidence write is `keepAttestations` of `attestationOf`'s rows
(`attestationOf_good`), and everything after is a function of the step. -/
theorem phR_report (s : State) (at_ : Core.Time) (r : Report) (h : PassReadHead s) : PhR (report s at_ r) := by
  ok_unfold [Workflow.report]
  repeat' ph_step
  all_goals first | exact attestationOf_good _ _ _ _ _ _ _ _ ‹_› | assumption

theorem phR_pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : PassReadHead s) :
    PhR (pullRequestEvent s at_ p) := by
  ok_unfold [Workflow.pullRequestEvent]
  repeat' ph_step
  all_goals assumption

theorem phR_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (h : PassReadHead s) : PhR (agentAvailable s at_ g point) := by
  ok_unfold [Workflow.agentAvailable]
  repeat' ph_step
  all_goals assumption

theorem phR_awaitAgent (s : State) (at_ : Core.Time) (start : Owe) (h : PassReadHead s) :
    PhR (awaitAgent s at_ start) := by
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with hc | ⟨ti, stp, -, -, -, hc⟩ |
      ⟨ti, stp, since, -, -, hc⟩ <;> rw [hc]
  · exact h
  · exact Ph.enterReady (st := { s, effects := [], «at» := at_ }) h
  · exact Ph.waitAgent (Ph.forgetRunningAgent (Ph.mootOwed (st := { s, effects := [], «at» := at_ }) h))

theorem phR_settle (s : State) (at_ : Core.Time) (h : PassReadHead s) : PhR (settle s at_) :=
  Ph.returnLacking (Ph.joinCarried (Ph.releaseHeldRetro (Ph.endOverRuns (Ph.settleAttestations (ph_init s at_ h)))))

theorem phR_settleStart (s : State) (at_ : Core.Time) (p : StartPlace) (h : PassReadHead s) :
    PhR (settleStart s at_ p) :=
  Ph.endOverRuns (ph_init s at_ h)

/-- **Every core event keeps `PassReadHead`**, whatever the state and the event. -/
theorem step_passReadHead (s : State) (e : Event) (h : PassReadHead s) : PassReadHead (step s e).1 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1)]; exact phR_report s e.«at» e.report h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h1)]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h2)]; exact Ph.closeOwed (ph_init s 0 h)
  rw [ite_eq_right_of_eq_false _ _ (eq_false h2)]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h3)]; exact phR_pullRequestEvent s e.«at» e.pullRequest h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h3)]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h4)]; exact phR_agentAvailable s e.«at» e.agentGeneration none h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h4)]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h5)]; exact phR_awaitAgent s e.«at» e.agentStart h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h5)]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h6)]; exact phR_settle s e.«at» h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h6)]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h7)]; exact phR_settleStart s e.«at» e.starting h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h7)]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h8)]; exact phR_agentAvailable s e.«at» s.generation (some e.point) h
  rw [ite_eq_right_of_eq_false _ _ (eq_false h8)]
  exact h

end PassHead

namespace Progress

open PassHead

/-! ## Every write, every act list, every fact and every run -/

/-- A write of the engine's review handler keeps `PassReadHead`: it writes the evidence only through its settle's
rejection, one fail, and approval, passes at the decision's head (`Ph.engineSettleReview`). -/
theorem reviewHandler_passReadHead (s : State) («at» : Core.Time) (v : ReviewFact) (h : PassReadHead s) :
    PassReadHead (Workflow.reviewHandler s «at» v).1 := by
  ok_unfold [Workflow.reviewHandler]
  repeat' ph_step
  all_goals (rename_i hs; exact Ph.engineSettleReview (by repeat' ph_step) _ hs)

/-- A write of the engine's settle of a review round keeps `PassReadHead` (`Ph.engineSettleReview`). -/
theorem roundSettle_passReadHead (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (h : PassReadHead s) : PassReadHead (roundSettle s «at» task before said answered).1 := by
  ok_unfold [Progress.roundSettle]
  repeat' ph_step
  all_goals (rename_i hs; exact Ph.engineSettleReview (by repeat' ph_step) _ hs)

/-- **Every engine write `EngineWrite` models keeps `PassReadHead`**: none of them changes the evidence but a
re-admission that does not carry the plan, which leaves none of the new generation (`Fact.lean`; the read's answer
writes the task's joined inputs and the inputs the read compared, `answeredTask`), and the review handler and its
settle of a round, whose evidence writes keep the rule (`reviewHandler_passReadHead`, `roundSettle_passReadHead`). A
write no constructor models (`unlisted`) admits any state: that case is a `sorry`, named by its gap. -/
theorem write_passReadHead {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (h : PassReadHead s) : PassReadHead s' := by
  cases hw with
  | readAnswer => exact h
  | joinAnswer => exact h
  | startRun => exact h
  | runEnd => exact h
  | gitHub => exact h
  | snapshot => exact h
  | readmit _ hr =>
    obtain ⟨-, -, -, -, -, he⟩ := hr
    rw [he]
    exact h
  | readmitFresh _ hr =>
    intro a ha
    rw [hr.2.2.2.2.1] at ha
    cases ha
  | firstPlan _ hr =>
    obtain ⟨-, -, he⟩ := hr
    rw [he]
    exact h
  | runStarted _ hr =>
    obtain ⟨-, -, -, he⟩ := hr
    rw [he]
    exact h
  | ancestry => exact h
  | engineMove => exact h
  | wanted => exact h
  | readyJoin => exact h
  | moved => exact h
  | clearHandoff => exact h
  | stopTask => exact h
  | childrenHold => exact h
  | reviewHandler «at» v => exact reviewHandler_passReadHead s «at» v h
  | roundSettle «at» task before said answered => exact roundSettle_passReadHead s «at» task before said answered h
  | unlisted s' =>
    -- GAP: EngineWrite.unlisted: engine writes no constructor models (engine-writes-1f57.md G1-G31, W1-W5). Closed by: the complete EngineWrite, proved on infra-6532/progress (INFRA-6532 plan task t-progress, dispatch://INFRA-6532/artifact/plan-md#b-t-progress), its own pull request after the cutover. A proof-coverage gap (assumption ledger R-1 and PG-W0: engine writes no constructor models), not a defect main shares.
    sorry

/-- Every act list the contract on acts admits keeps `PassReadHead`, whatever its guard, and ends where `final` holds. -/
theorem acts_passReadHead {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), PassReadHead s →
      ActsOK step guard final s P acts → PassReadHead (runActs step s acts) ∧ final (runActs step s acts)
  | [], _, _, h, hF => ⟨h, hF.2⟩
  | .event e :: acts, s, P, h, hF => by
    obtain ⟨-, -, -, hF⟩ := hF
    exact acts_passReadHead acts (step s e).1 (pendAfter P e) (step_passReadHead s e h) hF
  | .write s' :: acts, s, P, h, hF => by
    obtain ⟨-, Q, R, hw, -, -, -, hF⟩ := hF
    exact acts_passReadHead acts s' _ (write_passReadHead hw h) hF

/-- The close of a fact keeps `PassReadHead`: its `Settle`, the engine's acts before its `AgentAvailable`, the
`AgentAvailable`, and the engine's acts after it. -/
theorem close_passReadHead (s : State) («at» : Core.Time) (mid post : List Act) (h : PassReadHead s)
    (hC : CloseOK step «at» mid post s) : PassReadHead (closeFact step s «at» mid post) := by
  obtain ⟨-, hM⟩ := hC
  obtain ⟨h2, -, hpost⟩ := acts_passReadHead mid _ [] (step_passReadHead s (NewSettle «at») h) hM
  exact (acts_passReadHead post _ [] (step_passReadHead _ _ h2) hpost).1

/-- **Every fact keeps `PassReadHead`.** -/
theorem factOf_passReadHead {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (h : PassReadHead s) (hF : FactActs step «at» mid post s [] acts) :
    PassReadHead (factOf step s acts «at» mid post) := by
  obtain ⟨h1, hc⟩ := acts_passReadHead acts s [] h hF
  exact close_passReadHead _ «at» mid post h1 hc

/-- **Every run of facts keeps `PassReadHead`.** -/
theorem runFacts_passReadHead :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), PassReadHead s →
      FactsOK step s facts → PassReadHead (runFacts step s facts)
  | [], _, h, _ => h
  | (acts, «at», mid, post) :: facts, s, h, hok => by
    have hok' : FactActs step «at» mid post s [] acts ∧ FactsOK step (factOf step s acts «at» mid post) facts := hok
    rw [runFacts]
    exact runFacts_passReadHead facts _ (factOf_passReadHead h hok'.1) hok'.2

/-- The facts a run's contract admits, cut at any length, are admitted too. -/
theorem factsOK_take {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat), FactsOK stepFn s facts →
      FactsOK stepFn s (facts.take k)
  | [], _, _, _ => by rw [List.take_nil]; trivial
  | _ :: _, _, 0, _ => trivial
  | (_, _, _, _) :: facts, _, k + 1, ⟨hF, hrest⟩ => ⟨hF, factsOK_take facts _ k hrest⟩

/-- Every state a run of facts reaches, at each of its prefixes (as `RunKeepsProgress` reads them), keeps
`PassReadHead`. -/
theorem runFacts_take_passReadHead (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (h : PassReadHead s) (hok : FactsOK step s facts) : PassReadHead (runFacts step s (facts.take k)) :=
  runFacts_passReadHead _ s h (factsOK_take facts s k hok)

/-! ## The corollary: the coverage's check reads no empty read head -/

/-- A pass that `evidenceOf` finds records a read head, where `PassReadHead` holds. -/
theorem readHead_of_found {s : State} {id att : String} {p : Int64} (h : PassReadHead s)
    (hf : (evidenceOf s.evidence id att p).2 = true) (hv : (evidenceOf s.evidence id att p).1.verdict = VerdictPass) :
    (evidenceOf s.evidence id att p).1.readHead ≠ "" :=
  h _ (DoneOnly.evidenceOf_found hf).1 (Or.inl hv)

/-- **No current pass without a read head**: where `PassReadHead` holds, `t`'s own evidence for `id` at `p` is never a
current pass that records no read head (`ProgressCloseCx3.noReadHead`'s configuration), so the close never meets an
attester whose coverage fails on an empty read head alone (`coverBad_eq`). -/
theorem not_noReadHead {s : State} {t : Task} {p : Int64} {id : String} (h : PassReadHead s) :
    ¬ ((evidenceOf s.evidence id t.id p).2 = true ∧
      (evidenceOf s.evidence id t.id p).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
      (evidenceOf s.evidence id t.id p).1.verdict = VerdictPass ∧ (evidenceOf s.evidence id t.id p).1.readHead = "") :=
  fun ⟨hf, _, hv, he⟩ => readHead_of_found h hf hv he

/-- **The coverage's check reads no empty read head of a pass.** Where `PassReadHead` holds, `attesterCovered`'s check
of an input, read for `task` (`DoneOnly.coverBad`, `Attest.lean`), fails exactly where one of its other clauses holds:
the attester has no evidence for the input there, the input has no passed head, another task's input has not passed its
steps, the evidence is at another head, or it does not cover the input (no pass, and no fail of an input other than
`task` whose work is on main). The check's last clause, an empty read head, adds nothing to a pass: it adds only an
empty read head of a verdict other than a pass, which covers where it is a fail of such an input. -/
theorem coverBad_eq {s : State} {X : Task} {task : String} {p : Int64} {id : String} (h : PassReadHead s) :
    DoneOnly.coverBad s X task p id =
      (!(evidenceOf s.evidence id X.id p).snd || (taskOf s.tasks id).fst.passedHead == "" ||
        id != X.id && !stepsPassed (taskOf s.tasks id).fst ||
        (evidenceOf s.evidence id X.id p).fst.sourceHead != (taskOf s.tasks id).fst.passedHead ||
        !((evidenceOf s.evidence id X.id p).fst.verdict == VerdictPass ||
          (evidenceOf s.evidence id X.id p).fst.verdict == VerdictFail && id != task &&
            onMain (taskOf s.tasks id).fst) ||
        (evidenceOf s.evidence id X.id p).fst.verdict != VerdictPass &&
          (evidenceOf s.evidence id X.id p).fst.readHead == "") := by
  unfold DoneOnly.coverBad
  cases hf : (evidenceOf s.evidence id X.id p).2
  · simp
  · by_cases hv : (evidenceOf s.evidence id X.id p).1.verdict = VerdictPass
    · have hr : ((evidenceOf s.evidence id X.id p).1.readHead == "") = false := by
        simpa using readHead_of_found h hf hv
      have hv' : ((evidenceOf s.evidence id X.id p).1.verdict == VerdictPass) = true := by simp [hv]
      simp only [hr, hv', Bool.true_or, Bool.not_true, Bool.or_false, Bool.and_false]
    · have hv' : ((evidenceOf s.evidence id X.id p).1.verdict != VerdictPass) = true := by simp [hv]
      simp only [hv', Bool.true_and]

/-- **No state a run reaches from a `PassReadHead` state holds a current pass with no read head**
(`ProgressCloseCx3.noReadHead`'s configuration): `PassReadHead` holds at every prefix of the run
(`runFacts_take_passReadHead`), and it excludes that configuration (`not_noReadHead`). -/
theorem run_no_noReadHead (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (h : PassReadHead s) (hok : FactsOK step s facts) (t : Task) (p : Int64) (id : String) :
    let s' := runFacts step s (facts.take k)
    ¬ ((evidenceOf s'.evidence id t.id p).2 = true ∧
      (evidenceOf s'.evidence id t.id p).1.sourceHead = (taskOf s'.tasks id).1.passedHead ∧
      (evidenceOf s'.evidence id t.id p).1.verdict = VerdictPass ∧ (evidenceOf s'.evidence id t.id p).1.readHead = "") :=
  not_noReadHead (runFacts_take_passReadHead facts s k h hok)

/-- `ProgressCloseCx3.noReadHead`'s evidence: `m`'s pass of `t` at place 1, at `h1`, that records no read head. -/
def noReadHeadEvidence : List Attestation :=
  [{ (default : Attestation) with
    task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "", verdict := VerdictPass }]

/-- **The control**: `PassReadHead` reads the evidence alone, and fails of every state whose evidence is
`noReadHead`'s (`ProgressCloseCx3.noReadHead := { gateDeadlock with evidence := noReadHeadEvidence }`), while the same
pass with a read head (`ProgressCloseCx3.readHead_control`'s) keeps it. -/
theorem noReadHead_control :
    (∀ s : State, s.evidence = noReadHeadEvidence → ¬ PassReadHead s) ∧
      (∀ s : State, s.evidence = noReadHeadEvidence.map (fun a => { a with readHead := "hm" }) → PassReadHead s) := by
  refine ⟨fun s he h => ?_, fun s he => ?_⟩
  · rw [PassReadHead, he] at h
    exact absurd (h _ List.mem_cons_self (Or.inl rfl)) (by decide)
  · rw [PassReadHead, he]
    decide

/-- A read of `t` by `m` at place 1, at `h1`, that records no read head: a pass in waiting the engine would keep as a
pass with no read head where the report decides the step (Go 7c46b7a8's `passAttestedByReport`). -/
def noReadHeadRead : List Attestation :=
  [{ (default : Attestation) with
    task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "", verdict := VerdictRead }]

/-- **The rule refuses a read with no read head** (INFRA-6532 t-g1-wom phase 2): `PassReadHead` fails of every state
whose evidence is `noReadHeadRead`, and holds where that read records a read head. -/
theorem noReadHead_read_control :
    (∀ s : State, s.evidence = noReadHeadRead → ¬ PassReadHead s) ∧
      (∀ s : State, s.evidence = noReadHeadRead.map (fun a => { a with readHead := "hm" }) → PassReadHead s) := by
  refine ⟨fun s he h => ?_, fun s he => ?_⟩
  · rw [PassReadHead, he] at h
    exact absurd (h _ List.mem_cons_self (Or.inr rfl)) (by decide)
  · rw [PassReadHead, he]
    decide

end Progress

end Workflow

/-- info: 'Workflow.PassHead.step_passReadHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.PassHead.step_passReadHead
/-- info: 'Workflow.Progress.write_passReadHead' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.write_passReadHead
/-- info: 'Workflow.Progress.reviewHandler_passReadHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.reviewHandler_passReadHead
/-- info: 'Workflow.Progress.roundSettle_passReadHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.roundSettle_passReadHead
/-- info: 'Workflow.Progress.acts_passReadHead' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.acts_passReadHead
/-- info: 'Workflow.Progress.factOf_passReadHead' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factOf_passReadHead
/-- info: 'Workflow.Progress.runFacts_passReadHead' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.runFacts_passReadHead
/-- info: 'Workflow.Progress.not_noReadHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.not_noReadHead
/-- info: 'Workflow.Progress.coverBad_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.coverBad_eq
/-- info: 'Workflow.Progress.run_no_noReadHead' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.run_no_noReadHead
/-- info: 'Workflow.Progress.noReadHead_control' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.Progress.noReadHead_control
