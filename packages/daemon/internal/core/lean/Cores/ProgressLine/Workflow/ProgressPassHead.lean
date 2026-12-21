import Cores.ProgressLine.Workflow.Progress
import Cores.ProgressLine.Workflow.AwaitAgentRepeat
import Cores.ProgressLine.Workflow.SettleRules
import Cores.ProgressLine.Workflow.CoverSpec

namespace ProgressLine
open _root_.Workflow

/-!
# Every pass in the evidence records a read head (`PassReadHead`, INFRA-6532)

`PassReadHead s`: each attestation of `s.evidence` whose verdict is a pass records a read head. The copy writes the
evidence at three sites, each through `putAttestation` (`Attest.lean:177-181`), which keeps the old rows and puts the
new one:

- a report's evidence (`keepAttestations`, `Attest.lean:507-510`, of `attestationOf`'s rows, `Attest.lean:460-496`):
  each row's read head is the report's commit (`attestationsKept`, `Attest.lean:402-417`), and `attestationOf` keeps
  rows only past its check of every expected input (`Attest.lean:492-495`), which refuses a report with no commit
  (`ATTESTATION_OLD_HEAD`); where the step attests an input, that input is expected (`completionInputs`,
  `Attest.lean:152-156`), so a kept row comes with a commit (`attestationOf_good`);
- a review round's approval (`approveAttestation`, `Review.lean:359-384`): its rows are passes at the decision's head,
  and it writes nothing where that head is empty (`Review.lean:363-365`);
- a review round's rejection (`rejectedAttestation`, `Review.lean:425-455`): its one row is a fail
  (`Review.lean:452-455`).

The engine writes the evidence only through the same two review functions: its review handler and its settle of a
review round (`EngineWrite.reviewHandler`, `EngineWrite.roundSettle`, `Fact.lean`) run `approveAttestation` and
`rejectedAttestation`; no other engine write and no `CloseAct` changes it. So every core event keeps `PassReadHead`,
whatever the state (`step_passReadHead`), every engine write does (`write_passReadHead`), and hence every act list a
fact's contract admits, every fact and every run of facts (`factOf_passReadHead`, `runFacts_passReadHead`).

The corollary (`coverBad_eq`, `not_noReadHead`, `run_no_noReadHead`): where `PassReadHead` holds, `attesterCovered`'s
check of an input (`DoneOnly.coverBad`) fails exactly where the stale-evidence rerun's test (`ownEvidenceStaleAt`,
`Attest.lean:666-669`, the rule's `StaleEvidence.StaleRow`) holds, or the input has no passed head, or another task's
input has not passed its steps; an empty read head alone never makes the two differ, so no state a run reaches from a
`PassReadHead` state holds a current pass with no read head (`ProgressCloseCx3.noReadHead`'s configuration). The
control (`noReadHead_control`): `PassReadHead` fails of every state with `noReadHead`'s evidence, and holds where that
pass records a read head.

The walk is `StartRunFrame.lean`'s (`Rf`), over the evidence: `Ph st` says the stepping's evidence keeps the rule, and
`ph_step` takes one step of it by the head of the goal's term.
-/

namespace Workflow

namespace Progress

/-- **The invariant.** Every pass in the evidence records a read head. -/
def PassReadHead (s : State) : Prop :=
  ∀ a ∈ s.evidence, a.verdict = VerdictPass → a.readHead ≠ ""

end Progress

namespace PassHead

open Progress

set_option linter.unusedSimpArgs false

/-- One attestation keeps the rule. -/
def Good (a : Attestation) : Prop := a.verdict = VerdictPass → a.readHead ≠ ""

theorem good_of_verdict {a : Attestation} (h : a.verdict ≠ VerdictPass) : Good a := by sorry

theorem good_of_head {a : Attestation} (h : a.readHead ≠ "") : Good a := by sorry

theorem fail_ne_pass : VerdictFail ≠ VerdictPass := by sorry

theorem read_ne_pass : VerdictRead ≠ VerdictPass := by sorry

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

theorem ph_init (s : State) (t : Core.Time) (h : PassReadHead s) : Ph { s, effects := [], «at» := t } := by sorry

theorem ph_emit {st : Stepping} {f : Effect} (h : Ph st) : Ph (emit st f).2 := by sorry

theorem ph_ite {a b : Stepping} {c : Prop} [Decidable c] (ha : Ph a) (hb : Ph b) : Ph (if c then a else b) := by sorry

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
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ := by sorry

/-- `putAttestation` keeps the old rows and puts the new one. -/
theorem mem_putAttestation {ev : List Attestation} {a x : Attestation} (h : x ∈ putAttestation ev a) :
    x ∈ ev ∨ x = a := by sorry

theorem good_put {ev : List Attestation} {a : Attestation} (hev : ∀ x ∈ ev, Good x) (ha : Good a) :
    ∀ x ∈ putAttestation ev a, Good x := by sorry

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
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ := by sorry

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
      agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, effects, at'⟩ := by sorry

theorem ph_bind {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Ph m) (hk : ∀ y, Ph y → Ph (k y)) :
    Ph (m >>= k) := by sorry

theorem phP_bind {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Ph m)
    (hk : ∀ y, Ph y → PhP (k y)) : PhP (m >>= k : Id (Bool × Stepping)) := by sorry

theorem ph_pure {x : Stepping} (h : Ph x) : Ph (pure x : Id Stepping) := by sorry

theorem ph_run {x : Id Stepping} (h : Ph x) : Ph (Id.run x) := by sorry

theorem phP_run {x : Id (Bool × Stepping)} (h : PhP x) : PhP (Id.run x) := by sorry

theorem phP_pure {b : Bool} {x : Stepping} (h : Ph x) : PhP (pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem phP_mk {b : Bool} {x : Stepping} (h : Ph x) : PhP (b, x) := by sorry

theorem phP_ite {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c] (ha : PhP a) (hb : PhP b) :
    PhP (if c then a else b) := by sorry

theorem ph_forIn {α : Type} {init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : Ph init) (hf : ∀ a ∈ l, ∀ y, Ph y → PhStep (f a y)) : Ph (forIn l init f) := by sorry

theorem ph_forIn_fst {α β : Type} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ph init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ph y.1 → PhStepM (f a y)) : Ph (Id.run (forIn l init f)).1 := by sorry

theorem ph_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping} (hm : Ph (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ph y.1 → Ph (k y)) : Ph (m >>= k : Id Stepping) := by sorry

theorem phStepM_yield {β : Type} {a : Stepping} {b : β} (h : Ph a) :
    PhStepM (pure (ForInStep.yield ⟨a, b⟩) : Id _) := by sorry

theorem phStepM_done {β : Type} {a : Stepping} {b : β} (h : Ph a) :
    PhStepM (pure (ForInStep.done ⟨a, b⟩) : Id _) := by sorry

theorem phStepM_yield_var {β : Type} {y : Stepping × β} (h : Ph y.1) :
    PhStepM (pure (ForInStep.yield y) : Id _) := by sorry

theorem phStepM_done_var {β : Type} {y : Stepping × β} (h : Ph y.1) :
    PhStepM (pure (ForInStep.done y) : Id _) := by sorry

theorem phStep_bind {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Ph m)
    (hk : ∀ y, Ph y → PhStep (k y)) : PhStep (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem phStep_yield {y : Stepping} (h : Ph y) : PhStep (pure (ForInStep.yield y) : Id _) := by sorry

theorem phStep_done {y : Stepping} (h : Ph y) : PhStep (pure (ForInStep.done y) : Id _) := by sorry

theorem phStep_ite {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (ha : PhStep a) (hb : PhStep b) :
    PhStep (if c then a else b) := by sorry

theorem optPh_forIn {α β : Type} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptPh init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptPh y.1 → OptPhStep (f a y)) :
    OptPh (Id.run (forIn l init f)).1 := by sorry

theorem phP_bind_early {β : Type} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)}
    (hm : OptPh (Id.run m).1) (hk : ∀ y : Option (Bool × Stepping) × β, OptPh y.1 → PhP (k y)) :
    PhP (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optPhStep_done {β : Type} {b : Bool} {x : Stepping} {c : β} (h : Ph x) :
    OptPhStep (pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optPhStep_yield_none {β : Type} {c : β} : OptPhStep (pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optPhStep_yield_same {β : Type} {o : Option (Bool × Stepping)} {c : β} (h : OptPh o) :
    OptPhStep (pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optPh_some {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptPh o) (hr : o = some r) :
    PhP (pure r : Id (Bool × Stepping)) := by sorry

theorem optPh_none : OptPh none := by sorry

theorem ph_emit' {st : Stepping} {f : Effect} (h : Ph st) : Ph (emit st f).2 := by sorry

/-- The output of an event keeps the rule. -/
def PhR (p : State × List Effect) : Prop := PassReadHead p.1

theorem ph_init' {s : State} {e : List Effect} {t : Core.Time} (h : PassReadHead s) : Ph ⟨s, e, t⟩ := by sorry

theorem phR_mk {x : Stepping} {l : List Effect} (h : Ph x) : PhR (x.s, l) := by sorry

theorem phR_same {s : State} {l : List Effect} (h : PassReadHead s) : PhR (s, l) := by sorry

theorem phR_state {e : State} {l : List Effect} (h : Ph ⟨e, [], 0⟩) : PhR (e, l) := by sorry

theorem phR_pure {p : State × List Effect} (h : PhR p) : PhR (pure p : Id (State × List Effect)) := by sorry

theorem phR_run {x : Id (State × List Effect)} (h : PhR x) : PhR (Id.run x) := by sorry

theorem phR_ite {a b : Id (State × List Effect)} {c : Prop} [Decidable c] (ha : PhR a) (hb : PhR b) :
    PhR (if c then a else b) := by sorry

theorem phR_bind {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : Ph m)
    (hk : ∀ y, Ph y → PhR (k y)) : PhR (m >>= k : Id (State × List Effect)) := by sorry

theorem phR_bind_fst {β : Type} {m : Id (Stepping × β)} {k : Stepping × β → Id (State × List Effect)}
    (hm : Ph (Id.run m).1) (hk : ∀ y : Stepping × β, Ph y.1 → PhR (k y)) :
    PhR (m >>= k : Id (State × List Effect)) := by sorry

theorem ph_of_s {y : Stepping} {e : List Effect} {t : Core.Time} (h : Ph y) : Ph ⟨y.s, e, t⟩ := by sorry

theorem prh_s {y : Stepping} (h : Ph y) : PassReadHead y.s := by sorry

theorem prh_fst {p : State × List Effect} (h : PhR p) : PassReadHead p.1 := by sorry

theorem prh_state {e : State} (h : Ph ⟨e, [], 0⟩) : PassReadHead e := by sorry

theorem prh_ite {a b : State} {c : Prop} [Decidable c] (ha : PassReadHead a) (hb : PassReadHead b) :
    PassReadHead (if c then a else b) := by sorry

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
  unless pred == some ``_root_.ProgressLine.Workflow.PassHead.Ph || pred == some ``_root_.ProgressLine.Workflow.PassHead.PhP ||
      pred == some ``_root_.ProgressLine.Workflow.PassHead.PhStep || pred == some ``_root_.ProgressLine.Workflow.PassHead.PhStepM ||
      pred == some ``_root_.ProgressLine.Workflow.PassHead.OptPh || pred == some ``_root_.ProgressLine.Workflow.PassHead.OptPhStep ||
      pred == some ``_root_.ProgressLine.Workflow.PassHead.PhR || pred == some ``_root_.ProgressLine.Workflow.Progress.PassReadHead do
    throwError "ph_step: the goal is no evidence frame predicate"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.Progress.PassReadHead then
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
  if pred == some ``_root_.ProgressLine.Workflow.PassHead.OptPh then
    evalTactic (← `(tactic| first | exact optPh_none | apply optPh_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply phStepM_done_var; assumption | apply phStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply phStepM_yield_var; assumption | apply phStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.PassHead.OptPhStep then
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
      if pred == some ``_root_.ProgressLine.Workflow.PassHead.Ph then `(tactic| first | apply ph_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhP then `(tactic| first | apply phP_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhStep then `(tactic| first | apply phStep_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhR then `(tactic| first | apply phR_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhP then `(tactic| first | apply phP_bind | apply phP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhStep then `(tactic| apply phStep_bind)
        else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhR then `(tactic| first | apply phR_bind | apply phR_bind_fst)
        else `(tactic| first | apply ph_bind | apply ph_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ph_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ph_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhP then `(tactic| apply phP_run)
        else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhR then `(tactic| apply phR_run)
        else `(tactic| apply ph_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply phStep_yield)
          | _ => `(tactic| apply phStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhP then
          if x.appArg!.isFVar then `(tactic| (apply optPh_some <;> assumption)) else `(tactic| apply phP_pure)
        else if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhR then `(tactic| apply phR_pure)
        else `(tactic| apply ph_pure)
      else if c == ``Prod.mk then
        if pred == some ``_root_.ProgressLine.Workflow.PassHead.PhR then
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
          let lemma := Name.str `_root_.ProgressLine.Workflow.PassHead.Ph c'.componentsRev.head!.toString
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
        let lemma := Name.str `_root_.ProgressLine.Workflow.PassHead.Ph c.componentsRev.head!.toString
        unless env.contains lemma do throwError "ph_step: no lemma {lemma}"
        let id := mkIdent lemma
        `(tactic| apply $id)
    | none => throwError "ph_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ## The rows each writer puts -/

/-- A loop that puts each attestation of `l` into the stepping's evidence keeps the rule where each of them does. -/
theorem ph_forIn_put {l : List Attestation} {x : Stepping} {f : Attestation → Stepping → Id (ForInStep Stepping)}
    (hf : ∀ a b, (Id.run (f a b)).value.s.evidence = putAttestation b.s.evidence a)
    (hl : ∀ a ∈ l, Good a) (h : Ph x) : Ph (Id.run (forIn l x f)) := by sorry

/-- Every row `attestationsKept` builds records the report's commit as its read head (`Attest.lean:415-416`). -/
theorem attestationsKept_readHead (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    ∀ a ∈ attestationsKept s t row entry r, a.readHead = r.commit := by sorry

/-- Where the step attests no input, `attestationsKept` builds no row (`Attest.lean:409`). -/
theorem attestationsKept_nil {s : State} {t : Task} {row : Row} {entry : Run} {r : Report}
    (h : attestedInputs s t t.«at» = []) : attestationsKept s t row entry r = [] := by sorry

theorem putInput_ne (l : List Input) (x : Input) : putInput l x ≠ [] := by sorry

/-- The loop of `completionInputs` over the attested inputs (`Attest.lean:152-156`): it stops with `([], false)`, or runs
to its end putting an input each pass, so where it ran over some input and did not stop, its inputs are not empty. -/
theorem putLoop {l : List String} (hl : l ≠ []) {acc : List Input}
    {f : String → Option (List Input × Bool) × List Input → Id (ForInStep (Option (List Input × Bool) × List Input))}
    (hf : ∀ x u, f x u = pure (.done (some ([], false), u.2)) ∨ ∃ y, y ≠ [] ∧ f x u = pure (.yield (none, y))) :
    ((Id.run (forIn l (none, acc) f)).1 = none ∨ (Id.run (forIn l (none, acc) f)).1 = some ([], false)) ∧
      ((Id.run (forIn l (none, acc) f)).1 = none → (Id.run (forIn l (none, acc) f)).2 ≠ []) := by sorry

/-- Where `completionInputs` is ready and the step attests some input, its expected inputs are not empty: it put each
attested input (`Attest.lean:152-157`). -/
theorem completionInputs_ne {s : State} {t : Task} {p : Int64} (hr : (completionInputs s t p).2 = true)
    (hn : attestedInputs s t p ≠ []) : (completionInputs s t p).1 ≠ [] := by sorry

/-- The check of every expected input `attestationOf` makes before it keeps rows (`Attest.lean:492-495`): it stops with
a refusal that keeps no row, or runs to its end, and where it ran over some input, the report has a commit. -/
theorem oldHeadLoop {commit : String} {l : List Input}
    {f : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hf : ∀ x u, (∃ v : List Attestation × String × String, v.1 = [] ∧ f x u = pure (.done (some v, ()))) ∨
      (commit ≠ "" ∧ f x u = pure (.yield (none, ())))) :
    (∀ v, (Id.run (forIn l (none, ()) f)).1 = some v → v.1 = []) ∧
      ((Id.run (forIn l (none, ()) f)).1 = none → l ≠ [] → commit ≠ "") := by sorry

/-- A member of `if c then [] else X` is a member of `X`, where `c` fails. -/
theorem mem_ite_nil {α : Type} {c : Prop} [Decidable c] {a : α} {X : List α} (h : a ∈ (if c then [] else X)) :
    ¬ c ∧ a ∈ X := by sorry

/-- **Every row a report keeps records a read head where it is a pass**, whatever the state and the report: each early
return of `attestationOf` keeps no row, and its rows (`attestationsKept`) come after its check of every expected input,
which refuses a report with no commit; where the step attests some input, that input is expected
(`completionInputs_ne`), so the check ran and the commit, each row's read head, is not empty. -/
theorem attestationOf_good (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    ∀ a ∈ (attestationOf s t row entry r current late).1, Good a := by sorry

/-! ## Every function of the step keeps the frame -/

theorem Ph.tellEnded {st : Stepping} {n : Notice} (h : Ph st) : Ph (tellEnded st n) := by sorry

theorem Ph.owe {st : Stepping} {k : EffectKind} {o : Owe} (h : Ph st) : Ph (owe st k o) := by sorry

theorem Ph.mootOwed {st : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Ph st) :
    Ph (mootOwed st m by_) := by sorry

theorem Ph.closeOwed {st : Stepping} {m : Owed → Bool} {outcome : String} (h : Ph st) :
    Ph (closeOwed st m outcome) := by sorry

theorem Ph.forgetRunningAgent {st : Stepping} {task : String} (h : Ph st) : Ph (forgetRunningAgent st task) := by sorry

theorem Ph.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ph st) :
    Ph (rememberRunningAgent st t step claim) := by sorry

theorem Ph.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ph st) :
    Ph (rememberHeldRetroAgent st task) := by sorry

theorem Ph.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ph st) :
    Ph (setAgentWaitFailure st episode failed) := by sorry

theorem Ph.removeAgentWait {st : Stepping} {i : Nat} (h : Ph st) : Ph (removeAgentWait st i) := by sorry

theorem Ph.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ph st) :
    Ph (mootAgentWait st i by_) := by sorry

theorem Ph.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ph st) :
    Ph (mootAgentTask st task by_) := by sorry

theorem Ph.waitAgent {st : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time} (h : Ph st) :
    Ph (waitAgent st t step start since) := by sorry

theorem Ph.spend {st : Stepping} {r : Report} (h : Ph st) : Ph (spend st r) := by sorry

theorem Ph.tellPullRequestAtAnotherHead {st : Stepping} {t : Task} {c : String} {pr : PullRequest} (h : Ph st) :
    Ph (tellPullRequestAtAnotherHead st t c pr) := by sorry

theorem Ph.tellInputHead {st : Stepping} {input source verdict head : String} (h : Ph st) :
    Ph (tellInputHead st input source verdict head) := by sorry

theorem Ph.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ph st) :
    Ph (queueAttestationRead st s' t) := by sorry

/-- A report's evidence keeps the rule where each row it keeps does. -/
theorem Ph.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (hk : ∀ a ∈ kept, Good a) (h : Ph st) : Ph (keepAttestations st ti r kept) := by sorry

theorem Ph.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ph st) :
    Ph (tellLateReview st ti entry c row) := by sorry

theorem Ph.waitAttestation {st : Stepping} {ti : Nat} (h : Ph st) : Ph (waitAttestation st ti) := by sorry

theorem Ph.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ph st) :
    Ph (mergerCompleted st r entry) := by sorry

theorem Ph.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ph st) :
    Ph (holdRetro st ti t hold n) := by sorry

theorem Ph.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Ph st) : Ph (awaitChildren st ti t mb c n) := by sorry

theorem Ph.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ph st) :
    Ph (holdsStart st t mb c n).2 := by sorry

theorem Ph.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Ph st) :
    Ph (tellStuckMergeState st t row r) := by sorry

theorem Ph.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ph st) : Ph (tellReviewerOnce st t row other kind words) := by sorry

theorem Ph.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Ph st) : Ph (openRound st ti w) := by sorry

theorem Ph.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Ph st) :
    Ph (stuckRound st t row before r) := by sorry

theorem Ph.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ph st) :
    Ph (tellRejection st t row other) := by sorry

/-- A bind whose first part meets an invariant `I` every continuation reads. -/
theorem phP_bind_inv {β : Type} {m : Id β} {k : β → Id (Bool × Stepping)} (I : β → Prop) (hm : I (Id.run m))
    (hk : ∀ y, I y → PhP (k y)) : PhP (m >>= k : Id (Bool × Stepping)) := by sorry

theorem value_ite {β : Type} {c : Prop} [Decidable c] (a b : ForInStep β) :
    (if c then a else b).value = if c then a.value else b.value := by sorry

/-- A review round's approval keeps the rule: its rows are passes at the decision's head, which it checked is not
empty (`Review.lean:363-365, 378-380`). -/
theorem Ph.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ph st) :
    Ph (approveAttestation st t row).2 := by sorry

/-- A review round's rejection keeps the rule: the one row it writes is a fail (`Review.lean:452-455`). -/
theorem Ph.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ph st) :
    Ph (rejectedAttestation st t row).2 := by sorry

theorem Ph.finishPass {st : Stepping} (h : Ph st) : Ph (finishPass st) := by sorry

theorem Ph.finishRounds {st : Stepping} : ∀ {n : Nat}, Ph st → Ph (finishRounds n st)
  := by sorry

theorem Ph.finishAttested {st : Stepping} (h : Ph st) : Ph (finishAttested st) := by sorry

/-- The merge's gate: the finish, then the read of its task where that task is not on main
(`SettleAttest.mergeAttested_reads`). -/
theorem Ph.mergeAttested {st : Stepping} {ti : Nat} (h : Ph st) : Ph (mergeAttested st ti).2 := by sorry

theorem Ph.passAttested {st : Stepping} {ti : Nat} (h : Ph st) : Ph (passAttested st ti).2 := by sorry

theorem Ph.rejoinAttester {st : Stepping} {ti : Nat} (h : Ph st) : Ph (rejoinAttester st ti) := by sorry

theorem Ph.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ph st) : Ph (takeMerge st t line claim n) := by sorry

theorem Ph.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {mb fromAgent : Bool}
    {c : Handoff} {n : Notice} {failed : FailedInput} (h : Ph st) :
    Ph (enterReady st t step claim mb c reason n fromAgent failed) := by sorry

theorem Ph.enter {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Ph st) : Ph (enter st t mb c reason n) := by sorry

theorem Ph.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ph st) :
    Ph (moveOn st ti c n w) := by sorry

theorem Ph.returnInput {st : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : Ph st) : Ph (returnInput st id place why c) := by sorry

theorem Ph.returnInputs {st : Stepping} {ids : List String} {base : FailedInput} {c : Handoff}
    (h : Ph st) : Ph (returnInputs st ids base c) := by sorry

theorem Ph.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ph st) :
    Ph (returnAttested st ti c).2 := by sorry

theorem Ph.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ph st) : Ph (returnWork st ti rt c reason n w) := by sorry

/-- The stale-pass rerun of a review enters the task again (`enter`), writing no evidence. -/
theorem Ph.reenterReview {st : Stepping} {ti : Nat} (h : Ph st) : Ph (reenterReview st ti) := by sorry

/-! ### The engine's review functions (`ReviewHandler.lean`) -/

/-- The engine's refusal of a rejection whose failure is main's writes a told mark and the reviewer's message
(`engineRejectionReturnsWork`), no evidence. -/
theorem Ph.engineRejectionReturnsWork {st : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : Ph st) : Ph (engineRejectionReturnsWork st t row failed other).2 := by sorry

/-- The engine's rejection writes one row, a fail (`ReviewHandler.lean`, `engineRejectedAttestation`). -/
theorem Ph.engineRejectedAttestation {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ph st) :
    Ph (engineRejectedAttestation st t row other).2 := by sorry

theorem Ph.keepCore {b x : Stepping} (h : Ph x) : Ph (keepCore b x) := by sorry

theorem Ph.engineTell {st : Stepping} {e : Effect} (h : Ph st) : Ph (engineTell st e) := by sorry

theorem Ph.arrived {st : Stepping} (h : Ph st) : Ph (arrived st) := by sorry

theorem Ph.seeReview {st : Stepping} {v : ReviewFact} (h : Ph st) : Ph (seeReview st v) := by sorry

theorem Ph.engineWait {st : Stepping} {ti : Nat} (h : Ph st) : Ph (engineWait st ti) := by sorry

theorem Ph.engineEnter {st : Stepping} {ti : Nat} (h : Ph st) : Ph (engineEnter st ti) := by sorry

theorem Ph.engineTellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : Ph st) : Ph (engineTellStuckMergeState st t row r said) := by sorry

theorem Ph.engineStuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : Ph st) : Ph (engineStuckRound st t row before r answered said) := by sorry

/-! ### The engine's finish of passed tasks and its gate -/

/-- One round of the engine's finish tells the attested heads and makes tasks done, writing no evidence
(`engineFinishPass`). -/
theorem Ph.engineFinishPass {st : Stepping} (h : Ph st) : Ph (engineFinishPass st) := by sorry

theorem Ph.engineFinishRounds : ∀ (n : Nat) {st : Stepping}, Ph st → Ph (engineFinishRounds n st)
  := by sorry

theorem Ph.engineFinishAttested {st : Stepping} (h : Ph st) : Ph (engineFinishAttested st) := by sorry

/-- The engine's gate finishes the passed tasks and reads; it writes no evidence (`engineMergeAttested`). -/
theorem Ph.engineMergeAttested {st : Stepping} {ti : Nat} (h : Ph st) : Ph (engineMergeAttested st ti).2 := by sorry

/-! ### The engine's moves, which may err (`Option`) -/

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by sorry

theorem opt_none {α : Type} {I : α → Prop} : Opt I none := by sorry

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by sorry

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by sorry

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by sorry

theorem opt_mono {α : Type} {I J : α → Prop} {o : Option α} (h : Opt I o) (hIJ : ∀ x, I x → J x) : Opt J o := by sorry

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by sorry

/-- A pass that errs (`failure`) has no result. -/
theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) := by sorry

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

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by sorry

/-- The engine's gate in an `Option` walk, where `engineMoveOn` reads its pure result (`some`). -/
theorem optPh_gate {st : Stepping} {ti : Nat} (h : Ph st) :
    Opt (fun p : Bool × Stepping => Ph p.2) (some (engineMergeAttested st ti)) := by sorry

theorem Ph.engineMoveOn {st : Stepping} {ti : Nat} {row : Row} (h : Ph st) : Opt Ph (engineMoveOn st ti row) := by sorry

/-- The rejoin of an attester whose own work is on main writes its task and a join, no evidence
(`engineRejoinAttester`). -/
theorem Ph.engineRejoinAttester {st : Stepping} {ti : Nat} (h : Ph st) : Ph (engineRejoinAttester st ti) := by sorry

theorem Ph.engineReturnAttested {st : Stepping} {ti : Nat} {row : Row} (h : Ph st) :
    Opt Ph (engineReturnAttested st ti row) := by sorry

theorem Ph.engineReturnWork {st : Stepping} {ti : Nat} {row : Row} (h : Ph st) :
    Opt Ph (engineReturnWork st ti row) := by sorry

/-- The engine's settle of a review round writes the evidence only through its rejection and approval. -/
theorem Ph.engineSettleReview {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : Ph st) : Opt Ph (engineSettleReview st ti row before said answered) := by sorry

theorem Ph.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ph st) : Ph (settleRound st ti row before at' c n w) := by sorry

theorem Ph.settlePass {st : Stepping} (h : Ph st) : Ph (settlePass st) := by sorry

/-- The settle of the attestations, its pass (the rerun of the done attesters, each a rejoin, then `settlePass`)
repeated until a pass changes nothing, keeps the rule, as each pass. -/
theorem Ph.settleAttestations {st : Stepping} (h : Ph st) : Ph (settleAttestations st) := by sorry

/-- The run end writes the open runs, the owed starts and the effects alone (`RunsEnded`). -/
theorem Ph.endOverRuns {st : Stepping} {p : Option StartPlace} (h : Ph st) : Ph (endOverRuns st p) := by sorry

theorem Ph.releaseHeldRetro {st : Stepping} (h : Ph st) : Ph (releaseHeldRetro st) := by sorry

theorem Ph.joinCarried {st : Stepping} (h : Ph st) : Ph (joinCarried st) := by sorry

/-- The settle's last pass returns tasks through `returnInput` and rejoins them through `rejoinAttester`. -/
theorem Ph.returnLacking {st : Stepping} (h : Ph st) : Ph (returnLacking st) := by sorry

/-! ## Every event keeps the rule -/

theorem Ph.refuse {st : Stepping} {status : Int64} {code words : String} (h : Ph st) :
    PhR (refuse st status code words) := by sorry

theorem Ph.refuseSpent {st : Stepping} {r : Report} {code words : String} (h : Ph st) :
    PhR (refuseSpent st r code words) := by sorry

theorem Ph.servesNoRun {st : Stepping} {t : Task} {r : Report} (h : Ph st) : PhR (servesNoRun st t r) := by sorry

theorem Ph.settleStep {st : Stepping} (h : Ph st) : PhR (report.settleStep st) := by sorry

/-- A report keeps the rule: its one evidence write is `keepAttestations` of `attestationOf`'s rows
(`attestationOf_good`), and everything after is a function of the step. -/
theorem phR_report (s : State) (at_ : Core.Time) (r : Report) (h : PassReadHead s) : PhR (report s at_ r) := by sorry

/-- The end of a merge run moots its owed task, emits its end step and drops the run; it writes no evidence
(`endMergeRun`, `Step.lean`). -/
theorem Ph.endMergeRun {st : Stepping} {r : OpenRun} (h : Ph st) : Ph (endMergeRun st r) := by sorry

/-- A pull request's event at a task's merge ends its merger's run, tells the merger or enters it; it writes no
evidence (`atMergePull`, `Step.lean`). -/
theorem Ph.atMergePull {st : Stepping} {t : Task} {pr : PullRequest} (h : Ph st) : Ph (atMergePull st t pr) := by sorry

theorem phR_pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : PassReadHead s) :
    PhR (pullRequestEvent s at_ p) := by sorry

theorem phR_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (h : PassReadHead s) : PhR (agentAvailable s at_ g point) := by sorry

theorem phR_awaitAgent (s : State) (at_ : Core.Time) (start : Owe) (h : PassReadHead s) :
    PhR (awaitAgent s at_ start) := by sorry

theorem phR_settle (s : State) (at_ : Core.Time) (h : PassReadHead s) : PhR (settle s at_) := by sorry

theorem phR_settleStart (s : State) (at_ : Core.Time) (p : StartPlace) (h : PassReadHead s) :
    PhR (settleStart s at_ p) := by sorry

/-- **Every core event keeps `PassReadHead`**, whatever the state and the event. -/
theorem step_passReadHead (s : State) (e : Event) (h : PassReadHead s) : PassReadHead (step s e).1 := by sorry

end PassHead

namespace Progress

open PassHead

/-! ## Every write, every act list, every fact and every run -/

/-- A write that keeps the evidence keeps `PassReadHead`. -/
theorem passReadHead_of_evidence {s s' : State} (he : s'.evidence = s.evidence) (h : PassReadHead s) :
    PassReadHead s' := by sorry

/-- The handoff cleared at a move writes rows and linked pull requests alone (`clearHandoff`, `Fact.lean`). -/
theorem clearHandoff_evidence (s : State) (i : Nat) : (clearHandoff s i).evidence = s.evidence := by sorry

/-- The engine's move writes the task, the merger owed and the handoff it clears, not the evidence (`moveWrite`). -/
theorem moveWrite_evidence (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (moveWrite s i t merger).evidence = s.evidence := by sorry

/-- **Every engine write keeps `PassReadHead`**: no write but the review handler's and the round's changes the
evidence (`EngineWrite`, `Fact.lean`), but a new generation empties it; and those two write it as a review round does:
an approval's rows are passes at the decision's head, which it checked is not empty, and a rejection's one row is a
fail (`Ph.engineSettleReview`). -/
theorem write_passReadHead {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (h : PassReadHead s) : PassReadHead s' := by sorry

/-- Every act list the contract on acts admits keeps `PassReadHead`, whatever its guard, and ends where `final` holds. -/
theorem acts_passReadHead {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), PassReadHead s →
      ActsOK step guard final s P acts → PassReadHead (runActs step s acts) ∧ final (runActs step s acts)
  := by sorry

/-- The close of a fact keeps `PassReadHead`: its `Settle`, the engine's acts inside it, its `AgentAvailable`, and the
acts after it. -/
theorem close_passReadHead (s : State) («at» : Core.Time) (mid post : List Act) (h : PassReadHead s)
    (hC : CloseOK step «at» mid post s) : PassReadHead (closeFact step s «at» mid post) := by sorry

/-- **Every fact keeps `PassReadHead`.** -/
theorem factOf_passReadHead {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (h : PassReadHead s) (hF : FactActs step «at» mid post s [] acts) :
    PassReadHead (factOf step s acts «at» mid post) := by sorry

/-- **Every run of facts keeps `PassReadHead`.** -/
theorem runFacts_passReadHead :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), PassReadHead s →
      FactsOK step s facts → PassReadHead (runFacts step s facts)
  := by sorry

/-- The facts a run's contract admits, cut at any length, are admitted too. -/
theorem factsOK_take {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat), FactsOK stepFn s facts →
      FactsOK stepFn s (facts.take k)
  := by sorry

/-- Every state a run of facts reaches, at each of its prefixes (as `RunKeepsProgress` reads them), keeps
`PassReadHead`. -/
theorem runFacts_take_passReadHead (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (h : PassReadHead s) (hok : FactsOK step s facts) : PassReadHead (runFacts step s (facts.take k)) := by sorry

/-! ## The corollary: the coverage and the stale-evidence rerun differ by no empty read head -/

/-- A pass that `evidenceOf` finds records a read head, where `PassReadHead` holds. -/
theorem readHead_of_found {s : State} {id att : String} {p : Int64} (h : PassReadHead s)
    (hf : (evidenceOf s.evidence id att p).2 = true) (hv : (evidenceOf s.evidence id att p).1.verdict = VerdictPass) :
    (evidenceOf s.evidence id att p).1.readHead ≠ "" := by sorry

/-- **No current pass without a read head**: where `PassReadHead` holds, `t`'s own evidence for `id` at `p` is never a
current pass that records no read head. This is the case `OwnAttestationStale` held of an empty read head, which
`not_noReadHead` refutes and `Kept` removed from the close's exclusions (`ProgressCloseSettle.stale_or_failAtHead`). -/
theorem not_noReadHead {s : State} {t : Task} {p : Int64} {id : String} (h : PassReadHead s) :
    ¬ ((evidenceOf s.evidence id t.id p).2 = true ∧
      (evidenceOf s.evidence id t.id p).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
      (evidenceOf s.evidence id t.id p).1.verdict = VerdictPass ∧ (evidenceOf s.evidence id t.id p).1.readHead = "") := by sorry

/-- **The coverage's check and the rerun's test differ by no empty read head.** Where `PassReadHead` holds,
`attesterCovered`'s check of an input (`DoneOnly.coverBad`, `Attest.lean:657-658`) fails exactly where the stale-evidence
rerun's test (`ownEvidenceStaleAt`, `Attest.lean:666-669`; the rule's `StaleEvidence.StaleRow`, `staleAt_iff`) holds, or
the input has no passed head, or another task's input has not passed its steps: the check's last clause, an empty read
head, adds nothing. -/
theorem coverBad_eq {s : State} {X : Task} {p : Int64} {id : String} (h : PassReadHead s) :
    DoneOnly.coverBad s X p id =
      (ownEvidenceStaleAt s X p id || (taskOf s.tasks id).1.passedHead == "" ||
        (id != X.id && !stepsPassed (taskOf s.tasks id).1)) := by sorry

/-- **No state a run reaches from a `PassReadHead` state holds a current pass with no read head**
(`ProgressCloseCx3.noReadHead`'s configuration): `PassReadHead` holds at every prefix of the run
(`runFacts_take_passReadHead`), and it excludes that configuration (`not_noReadHead`). -/
theorem run_no_noReadHead (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (h : PassReadHead s) (hok : FactsOK step s facts) (t : Task) (p : Int64) (id : String) :
    let s' := runFacts step s (facts.take k)
    ¬ ((evidenceOf s'.evidence id t.id p).2 = true ∧
      (evidenceOf s'.evidence id t.id p).1.sourceHead = (taskOf s'.tasks id).1.passedHead ∧
      (evidenceOf s'.evidence id t.id p).1.verdict = VerdictPass ∧ (evidenceOf s'.evidence id t.id p).1.readHead = "") := by sorry

/-- `ProgressCloseCx3.noReadHead`'s evidence: `m`'s pass of `t` at place 1, at `h1`, that records no read head. -/
def noReadHeadEvidence : List Attestation :=
  [{ (default : Attestation) with
    task := "t", attester := "m", position := 1, sourceHead := "h1", readHead := "", verdict := VerdictPass }]

/-- **The control**: `PassReadHead` reads the evidence alone, and fails of every state whose evidence is
`noReadHead`'s (`ProgressCloseCx3.noReadHead := { gateDeadlock with evidence := noReadHeadEvidence }`), while the same
pass with a read head (`ProgressCloseCx3.readHead_control`'s) keeps it. -/
theorem noReadHead_control :
    (∀ s : State, s.evidence = noReadHeadEvidence → ¬ PassReadHead s) ∧
      (∀ s : State, s.evidence = noReadHeadEvidence.map (fun a => { a with readHead := "hm" }) → PassReadHead s) := by sorry

end Progress

end Workflow


end ProgressLine
