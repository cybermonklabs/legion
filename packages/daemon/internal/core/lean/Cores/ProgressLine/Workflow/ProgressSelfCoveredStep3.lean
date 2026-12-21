import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep2

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the writers of the evidence and the events but the report (INFRA-6532)

A row the walk may write (`RowOK`): on the own key of a task that implements, at a place behind it that its attestation
reads, a pass at its passed head. `putAttestation` of such a row keeps `SelfFrame` (`frame_put`); a report's evidence is
such rows (`keep_frame`). An own row of the task's join attempt and of an entry no older than the evidence's own row at
that key is accepted (`own_put_fresh`). The events but the report keep `SelfFrame` (`KSR`, the walk over an event's
output).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The writers of the evidence -/

/-- A row the walk may put into the evidence of a state with tasks `tasks` on a plan whose attests is `att`: where it is
on the own key of a task that implements, at a place behind that task that its attestation reads, it is a pass at that
task's passed head. -/
def RowOK (tasks : List Task) (att : Bool) (a : Attestation) : Prop :=
  ∀ u ∈ tasks, implements u = true → a.task = u.id → a.attester = u.id → Behind u a.position →
    AttAt att u a.position → a.sourceHead = u.passedHead ∧ a.verdict = VerdictPass

/-- `putAttestation` keeps a task's own current pass at a place where the row, on that key, is a pass at its passed
head. -/
theorem own_put {ev : List Attestation} {a : Attestation} {u : Task} {p : Int64} (hs : EvSorted ev)
    (ha : a.task = u.id → a.attester = u.id → a.position = p → a.sourceHead = u.passedHead ∧ a.verdict = VerdictPass)
    (h : OwnAt ev u p) : OwnAt (putAttestation ev a) u p := by sorry

/-- A row the walk may put keeps the frame. -/
theorem frame_put {s : State} {a : Attestation} (hF : SelfFrame s) (ha : RowOK s.tasks s.attests a) :
    SelfFrame { s with evidence := putAttestation s.evidence a } := by sorry

theorem eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {u t : Task} (hu : u ∈ l) (ht : t ∈ l)
    (h : u.id = t.id) : u = t := by sorry

/-- A row whose attester implements nothing, a task of the state, is on no own key of a task that implements. -/
theorem rowOK_of_attester {s : State} {a : Attestation} {t : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (ht : t ∈ s.tasks) (himp : implements t = false) (hat : a.attester = t.id) : RowOK s.tasks s.attests a := by sorry

/-- A row of a pass, at the passed head of the task of its input id, is one the walk may put. -/
theorem rowOK_pass {s : State} {a : Attestation} (hN : (s.tasks.map (·.id)).Nodup)
    (hs : a.sourceHead = (taskOf s.tasks a.task).1.passedHead) (hv : a.verdict = VerdictPass) :
    RowOK s.tasks s.attests a := by sorry

/-- A row at a place not behind the task of its own key, where it is on one, is one the walk may put. -/
theorem rowOK_ahead {s : State} {a : Attestation} {t : Task} (hN : (s.tasks.map (·.id)).Nodup)
    (ht : t ∈ s.tasks) (hat : a.attester = t.id) (hp : a.position = t.«at») (hb : ¬ Behind t t.«at») :
    RowOK s.tasks s.attests a := by sorry

/-- The evidence loop of `keepAttestations` (`keepEvidence`) keeps the frame where each row is one the walk may put,
and keeps the tasks and the plan. -/
theorem keepEvidence_frame (kept : List Attestation) (st : Stepping) (hF : SelfFrame st.s)
    (hk : ∀ a ∈ kept, RowOK st.s.tasks st.s.attests a) :
    SelfFrame (keepEvidence st kept).s ∧ (keepEvidence st kept).s.tasks = st.s.tasks ∧
      (keepEvidence st kept).s.attests = st.s.attests := by sorry

theorem joinedLoop (u : Task) (r : Report) (acc : List Input) :
    Id.run (forIn r.read.inputs { u with joinedHead := r.commit, joinedInputs := acc } fun «in» t =>
      if («in».key != t.id) = true then pure (ForInStep.yield { t with joinedInputs := t.joinedInputs ++ [«in»] })
      else pure (ForInStep.yield t)) =
      { u with joinedHead := r.commit, joinedInputs := acc ++ r.read.inputs.filter (fun i => i.key != u.id) } := by sorry

theorem joinedOf_eq (u : Task) (r : Report) :
    joinedOf u r =
      { u with joinedHead := r.commit, joinedInputs := r.read.inputs.filter (fun i => i.key != u.id) } := by sorry

/-- **A report's evidence keeps the frame** where each row it keeps is one the walk may put, and the inputs its read
names, where it names a head, stand in key order. -/
theorem keep_frame {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (hF : SelfFrame st.s)
    (hk : ∀ a ∈ kept, RowOK st.s.tasks st.s.attests a) (hr : InputsSorted r.read.inputs) :
    SelfFrame (keepAttestations st ti r kept).s := by sorry

theorem i64_cmp_lt {a b : Int64} : compare a b = .lt ↔ a < b := by sorry

/-! ## An own row no older than the evidence's -/

/-- The evidence's own row of `u` at `p`, where it has one, is of an earlier join attempt of `u`, or of its join attempt
and an entry no later than `e`. -/
def FreshAt (ev : List Attestation) (u : Task) (p e : Int64) : Prop :=
  (evidenceOf ev u.id u.id p).2 = true →
    (evidenceOf ev u.id u.id p).1.attempt < u.joinAttempt ∨
      (evidenceOf ev u.id u.id p).1.attempt = u.joinAttempt ∧ (evidenceOf ev u.id u.id p).1.entry ≤ e

/-- **An own row of the join attempt and of an entry no older than the evidence's is the row of its key** after
`putAttestation`, over evidence in key order. -/
theorem own_put_fresh {ev : List Attestation} {u : Task} {p e : Int64} {a : Attestation} (hs : EvSorted ev)
    (hf : FreshAt ev u p e) (h1 : a.task = u.id) (h2 : a.attester = u.id) (h3 : a.position = p)
    (h4 : a.attempt = u.joinAttempt) (h5 : a.entry = e) :
    evidenceOf (putAttestation ev a) u.id u.id p = (a, true) := by sorry

/-- After an own row of the join attempt and the entry `e` is the row of its key, the evidence is fresh for `e`. -/
theorem freshAt_of_row {ev : List Attestation} {u : Task} {p e : Int64} {a : Attestation}
    (h : evidenceOf ev u.id u.id p = (a, true)) (h4 : a.attempt = u.joinAttempt) (h5 : a.entry = e) :
    FreshAt ev u p e := by sorry

/-- A row on another key keeps the evidence fresh. -/
theorem freshAt_put_ne {ev : List Attestation} {u : Task} {p e : Int64} {a : Attestation} (hf : FreshAt ev u p e)
    (hm : evMatch u.id u.id p a = false) : FreshAt (putAttestation ev a) u p e := by sorry

/-! ## The output of an event -/

/-- The output of an event keeps the frame of the reference `a`: it is the state of a stepping `KS a` holds of. -/
def KSR (a : Stepping) (p : State × List Effect) : Prop := ∃ y : Stepping, KS a y ∧ y.s = p.1

theorem ksR_mk {a x : Stepping} {l : List Effect} (h : KS a x) : KSR a (x.s, l) := by sorry

theorem ksR_ref {a : Stepping} {l : List Effect} (hF : SelfFrame a.s) : KSR a (a.s, l) := by sorry

theorem ksR_pure {a : Stepping} {p : State × List Effect} (h : KSR a p) :
    KSR a (pure p : Id (State × List Effect)) := by sorry

theorem ksR_run {a : Stepping} {x : Id (State × List Effect)} (h : KSR a x) : KSR a (Id.run x) := by sorry

theorem ksR_ite {a : Stepping} {x y : Id (State × List Effect)} {c : Prop} [Decidable c] (hx : KSR a x)
    (hy : KSR a y) : KSR a (if c then x else y) := by sorry

theorem ksR_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (State × List Effect)} (hm : KS a m)
    (hk : ∀ y, KS a y → KSR a (k y)) : KSR a (m >>= k : Id (State × List Effect)) := by sorry

theorem ksR_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)}
    {k : Stepping × β → Id (State × List Effect)} (hm : KS a (Id.run m).1)
    (hk : ∀ y : Stepping × β, KS a y.1 → KSR a (k y)) : KSR a (m >>= k : Id (State × List Effect)) := by sorry

theorem ksR_state {a : Stepping} {S : State} {l : List Effect} (h : KS a ⟨S, [], 0⟩) : KSR a (S, l) := by sorry

theorem KSR.frame {a : Stepping} {p : State × List Effect} (hF : SelfFrame a.s) (h : KSR a p) : SelfFrame p.1 := by sorry

open Lean Elab Tactic Meta in
/-- One step of `KSR` by the head of the output the goal names, else `ks_step`. -/
elab "ksr_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isAppOf ``_root_.ProgressLine.Workflow.SelfCovStep.KSR then
    let x := tgt.appArg!.consumeMData
    if x.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    let env ← getEnv
    let t ← (match x.getAppFn.constName? with
      | some ``ite => `(tactic| first | split | apply ksR_ite)
      | some ``dite => `(tactic| split)
      | some ``Bind.bind => `(tactic| first | apply ksR_bind | apply ksR_bind_fst)
      | some ``Id.run => `(tactic| apply ksR_run)
      | some ``Pure.pure => `(tactic| apply ksR_pure)
      | some ``Prod.mk => `(tactic| first | apply ksR_mk | exact ksR_ref (by assumption) | apply ksR_state |
          fail "ksr_step")
      | some c =>
        if isMatcherCore env c then `(tactic| split)
        else throwError "ksr_step: no step for {x}"
      | none => throwError "ksr_step: no step for {x}" : TacticM (TSyntax `tactic))
    evalTactic t
  else
    evalTactic (← `(tactic| ks_step))

/-! ## The phase of a task's place -/

theorem phase_of_standing {t : Task} {p : Phase} (h : standing t = p) (h1 : p ≠ Admitted) (h2 : p ≠ Held)
    (h3 : p ≠ AwaitingChildren) (h4 : p ≠ Verifying) (h5 : p ≠ Done) : (stepAt t t.«at»).1.phase = p := by sorry

/-- A task whose place is no attesting phase may move on. -/
theorem MoveOK.of_phase {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (h1 : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Testing)
    (h2 : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Reviewing)
    (h3 : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ StepPhase) :
    MoveOK a x ti := by sorry

/-- A task standing at an implementation, a plan or a retro may move on. -/
theorem MoveOK.of_standing {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (hs : standing (x.s.tasks.getD ti default) = Implementing ∨ standing (x.s.tasks.getD ti default) = Planning ∨
      standing (x.s.tasks.getD ti default) = Retro) : MoveOK a x ti := by sorry

/-! ## The events but the report -/

theorem delivered_frame (s : State) (e : Core.EffectID) (hF : SelfFrame s) :
    SelfFrame (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).s := by sorry

theorem settle_frame (s : State) (at_ : Core.Time) (hF : SelfFrame s) : SelfFrame (settle s at_).1 := by sorry

theorem settleStart_frame (s : State) (at_ : Core.Time) (p : StartPlace) (hF : SelfFrame s) :
    SelfFrame (settleStart s at_ p).1 := by sorry

/-- The end of the merge run (`endMergeRun`, `Step.lean:598-609`) moots an owed task, emits an end_step and drops the
run from the open runs: no task, evidence or plan. -/
theorem KS.endMergeRun {a x : Stepping} {r : OpenRun} (h : KS a x) : KS a (endMergeRun x r) := by sorry

/-- Rule 2's pull request at the merge (`atMergePull`, `Step.lean:611-629`): it ends the open merge run, tells its
merger, or enters the task at its merge (`enter`, `EnterOK`). -/
theorem KS.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KS a x) (ht : EnterOK a t) :
    KS a (atMergePull x t pr) := by sorry

/-- A task of the reference at an index of its list is entered as `EnterOK` reads it (distinct ids). -/
theorem EnterOK.of_ref {s : State} {E : List Effect} {t : Core.Time} (hF : SelfFrame s) {i : Nat}
    (hi : i < s.tasks.length) : EnterOK { s, effects := E, «at» := t } (s.tasks.getD i default) := by sorry

set_option maxHeartbeats 1000000 in
theorem pullRequestEvent_frame (s : State) (at_ : Core.Time) (p : PullRequestEvent) (hF : SelfFrame s) :
    SelfFrame (pullRequestEvent s at_ p).1 := by sorry

theorem agentAvailable_frame (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hF : SelfFrame s) : SelfFrame (agentAvailable s at_ g point).1 := by sorry

theorem awaitAgent_frame (s : State) (at_ : Core.Time) (start : Owe) (hF : SelfFrame s) :
    SelfFrame (awaitAgent s at_ start).1 := by sorry

end SelfCovStep

end Workflow

end ProgressLine
