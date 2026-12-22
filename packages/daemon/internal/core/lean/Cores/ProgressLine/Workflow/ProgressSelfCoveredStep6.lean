import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep5
import Cores.ProgressLine.Workflow.ProgressReportFrame

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the report (INFRA-6532)

What rule 17 writes before it moves a task (`takenSt`) keeps the frame (`taken_frame`), leaves the report's task with
the fields the clause reads (`taken_task`), and, where a passing completion of a task that implements is of its current
step and its attestation reads that step's place, holds its own current pass there (`taken_own`); at a review, its own
row there is of the reviewer's run (`taken_fresh`). The moves after it (`afterTaken`) keep the frame
(`afterTaken_frame`), and so does every report under its contracts (`report_frame`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-- The fields the clause and the walk read of a task. -/
def SameTask (T u : Task) : Prop :=
  T.id = u.id ∧ T.line = u.line ∧ T.state = u.state ∧ T.«at» = u.«at» ∧ T.wait = u.wait ∧
    T.passedHead = u.passedHead ∧ T.joinAttempt = u.joinAttempt

theorem frame_congr {s s' : State} (h : SelfFrame s) (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) : SelfFrame s' := by sorry

theorem keepEvidence_single (X : Stepping) (a : Attestation) :
    (keepEvidence X [a]).s.evidence = putAttestation X.s.evidence a := by sorry

/-- `takenSt`: what rule 17 writes before the evidence keeps the tasks, the evidence, the plan and the runs. -/
theorem takenSt_shape (s : State) (at_ : Core.Time) (r : Report) :
    ∃ X : Stepping, X.s.tasks = s.tasks ∧ X.s.evidence = s.evidence ∧ X.s.attests = s.attests ∧
      X.s.runs = s.runs ∧
      takenSt s at_ r = if (Case.current s r && s.attests) = true then
        keepAttestations X (Case.index s r) r (keptOf s r) else X := by sorry

/-- What a taken report reads of its task and its code. -/
theorem taken_basics {s : State} {r : Report} (hT : Taken s r) (hR : ReportOK s r) :
    Case.index s r < s.tasks.length ∧ Case.task s r ∈ s.tasks ∧ (Case.task s r).id = scopeTask s r ∧
      (Case.task s r).state ≠ TaskPassed ∧ r.serving ≠ 0 ∧
      (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1 =
        "" := by sorry

/-- **What rule 17 writes before it moves a task keeps the frame**: a report's rows are of its task's own place, which
waits for nothing and has not passed (`kept_rowOK`), and its read's inputs stand in key order (`ReadSorted`). -/
theorem taken_frame {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) : SelfFrame (takenSt s at_ r).s := by sorry

/-- **What rule 17 writes before it moves a task leaves the report's task as the clause reads it.** -/
theorem taken_task {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) :
    (takenSt s at_ r).s.tasks.length = s.tasks.length ∧
      SameTask ((takenSt s at_ r).s.tasks.getD (Case.index s r) default) (Case.task s r) ∧
      (takenSt s at_ r).s.attests = s.attests ∧ (takenSt s at_ r).s.runs = s.runs := by sorry

/-! ## The report's own row -/

/-- A task standing at a step's phase runs or passed at a step of its line, of that phase. -/
theorem standing_step {t : Task} {p : Phase} (h : standing t = p) (h1 : p ≠ Admitted) (h2 : p ≠ Held)
    (h3 : p ≠ AwaitingChildren) (h4 : p ≠ Verifying) (h5 : p ≠ Done) :
    (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ (stepAt t t.«at»).2 = true ∧ (stepAt t t.«at»).1.phase = p := by sorry

theorem rolePlace_at {t : Task} {role : String} (hok : (stepAt t t.«at»).2 = true)
    (hr : (stepAt t t.«at»).1.role = role) : rolePlace t role = t.«at» := by sorry

theorem at_ne_zero {t : Task} (hok : (stepAt t t.«at»).2 = true) : t.«at» ≠ 0 := by sorry

/-- The run a report at its task's own step reads: the role's run at the task's place. -/
theorem entry_at {s : State} {r : Report} (hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true)
    (hr : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role) :
    (Case.entry s r).entry = (entryRun s.runs (Case.task s r).id (Case.task s r).«at» r.role).1.entry := by sorry

/-- A completion of a task that implements is ready only where its passed head is recorded (`Attest.lean:152-155`). -/
theorem completion_head {s : State} {u : Task} {p : Int64} (himp : implements u = true) (ha : AttAt s.attests u p)
    (hr : (completionInputs s u p).2 = true) : (taskOf s.tasks u.id).1.passedHead ≠ "" := by sorry

/-- Every row a report keeps at its task's attesting place is of the run's entry and the join attempt
(`Attest.lean:415-416`). -/
theorem attestationsKept_run (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    ∀ a ∈ attestationsKept s t row entry r, a.entry = entry.entry ∧ a.attempt = t.joinAttempt := by sorry

/-- Keeping rows each of which, on `u`'s own key at `p`, is of `u`'s join attempt and the entry `e` keeps the evidence
fresh for `e`. -/
theorem fresh_keep {u : Task} {p e : Int64} (kept : List Attestation) (X : Stepping) (hs : EvSorted X.s.evidence)
    (hf : FreshAt X.s.evidence u p e)
    (hk : ∀ a ∈ kept, a.task = u.id → a.attester = u.id → a.position = p → a.attempt = u.joinAttempt ∧ a.entry = e) :
    FreshAt (keepEvidence X kept).s.evidence u p e := by sorry

/-- What a report of its task's current step reads where that task implements and its attestation reads its place:
the step's phase is a testing, reviewing or plan role's, the report's role is the step's, its run is the role's run at
that place, its own row there is fresh, and its rows are `attestationsKept`'s. -/
theorem taken_step {s : State} {r : Report} (_hF : SelfFrame s) (hT : Taken s r) (hR : ReportOK s r)
    (hC : Case.current s r = true) (himp : implements (Case.task s r) = true)
    (ha : AttAt s.attests (Case.task s r) (Case.task s r).«at») (hrun : (Case.task s r).state = TaskRunning) :
    (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role ∧
      (Case.entry s r).entry = (entryRun s.runs (Case.task s r).id (Case.task s r).«at» r.role).1.entry ∧
      FreshAt s.evidence (Case.task s r) (Case.task s r).«at» (Case.entry s r).entry ∧
      ((stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Retro ∧
        (stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Merging →
        keptOf s r = attestationsKept s (Case.task s r) (Case.row s r) (Case.entry s r) r ∧
          (completionInputs s (Case.task s r) (Case.task s r).«at»).2 = true) := by sorry

/-- **A passing completion of a task that implements, of its current testing or plan role's step, at a place its
attestation reads, leaves its own current pass there**: its row is the pass at its passed head (`attestationsKept_own`,
`headOf_completion`), of the join attempt and the run's entry, which the evidence's own row is no newer than
(`ReportFresh`), so it is the row of its key (`own_put_fresh`). -/
theorem taken_own {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) (hC : Case.current s r = true)
    (hst : standing (Case.task s r) = Testing ∨ standing (Case.task s r) = StepPhase) (hv : r.verdict = VerdictPass)
    (himp : implements (Case.task s r) = true) (ha : AttAt s.attests (Case.task s r) (Case.task s r).«at») :
    OwnAt (takenSt s at_ r).s.evidence (Case.task s r) (Case.task s r).«at» := by sorry

/-- **A review of a task that implements, of its current reviewing step, at a place its attestation reads, leaves its
own row there of the reviewer's run**, so the round's approval may write its own pass (`approve_own`). -/
theorem taken_fresh {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hT : Taken s r)
    (hR : ReportOK s r) (hC : Case.current s r = true) (hst : standing (Case.task s r) = Reviewing)
    (himp : implements (Case.task s r) = true) (ha : AttAt s.attests (Case.task s r) (Case.task s r).«at») :
    FreshAt (takenSt s at_ r).s.evidence (Case.task s r) (Case.task s r).«at»
      (entryRun s.runs (Case.task s r).id (rolePlace (Case.task s r) Reviewer) Reviewer).1.entry := by sorry

/-! ## The moves after rule 17's writes -/

/-- A stepping holds what the walk reads. -/
def SF (x : Stepping) : Prop := SelfFrame x.s

theorem sf_lift {x y : Stepping} (h : SF x → KS x y) (hx : SF x) : SF y := by sorry

theorem sf_emit {x : Stepping} {f : Effect} (hx : SF x) : SF (emit x f).2 := by sorry

theorem sf_rows {x : Stepping} {R : List Row} (hx : SF x) : SF { x with s.rows := R } := by sorry

theorem sf_mergerOwed {x : Stepping} (hx : SF x) : SF { x with s.mergerOwed := false } := by sorry

theorem sf_mergerCompleted {x : Stepping} {r : Report} {e : Run} (hx : SF x) : SF (mergerCompleted x r e) := by sorry

theorem sf_tellLateReview {x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (hx : SF x) :
    SF (tellLateReview x ti entry c row) := by sorry

theorem sf_tellPull {x : Stepping} {t : Task} {c : String} {pr : PullRequest} (hx : SF x) :
    SF (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem sf_moveOn {x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (hx : SF x)
    (hm : MoveOK x x ti) (hti : ti < x.s.tasks.length) : SF (moveOn x ti c n w) := by sorry

theorem sf_returnWork {x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (hx : SF x) (hti : ti < x.s.tasks.length)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed)
    (hrt : 0 < rt → rt ≤ (x.s.tasks.getD ti default).«at») : SF (returnWork x ti rt c reason n w) := by sorry

theorem sf_settleRound {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (hx : SF x) (hti : ti < x.s.tasks.length)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed)
    (hfr : implements (x.s.tasks.getD ti default) = true →
      AttAt x.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      FreshAt x.s.evidence (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»
        (entryRun x.s.runs (x.s.tasks.getD ti default).id (rolePlace (x.s.tasks.getD ti default) Reviewer)
          Reviewer).1.entry) :
    SF (settleRound x ti row before at' c n w) := by sorry

theorem sf_run {x : Id Stepping} (hx : SF x) : SF (Id.run x) := by sorry

theorem sf_pure {x : Stepping} (hx : SF x) : SF (pure x : Id Stepping) := by sorry

theorem sf_ite {c : Prop} [Decidable c] {a b : Stepping} (ha : c → SF a) (hb : ¬ c → SF b) :
    SF (if c then a else b) := by sorry

open Lean Elab Tactic Meta in
/-- One step of `SF` by the head of the stepping the goal names. -/
elab "sf_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.isAppOf ``_root_.ProgressLine.Workflow.SelfCovStep.SF do throwError "sf_step: no SF goal"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet || x.getAppFn.isLambda || x.isAppOf ``letFun then
    evalTactic (← `(tactic| dsimp only))
    return
  let env ← getEnv
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let t ← (match n with
    | some ``ite => `(tactic| first | (refine sf_ite (fun _ => ?_) (fun _ => ?_)) | split)
    | some ``Id.run => `(tactic| apply sf_run)
    | some ``Pure.pure => `(tactic| apply sf_pure)
    | some ``dite => `(tactic| split)
    | some ``Prod.snd => `(tactic| apply sf_emit)
    | some ``Workflow.moveOn => `(tactic| apply sf_moveOn)
    | some ``Workflow.returnWork => `(tactic| apply sf_returnWork)
    | some ``Workflow.settleRound => `(tactic| apply sf_settleRound)
    | some ``Workflow.mergerCompleted => `(tactic| apply sf_mergerCompleted)
    | some ``Workflow.tellLateReview => `(tactic| apply sf_tellLateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead => `(tactic| apply sf_tellPull)
    | some ``Workflow.Stepping.mk => `(tactic| first | apply sf_rows | apply sf_mergerOwed)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else throwError "sf_step: no step for {x}"
    | none => throwError "sf_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-- `MoveOK` of a stepping whose task at `ti` is `t` in the fields the clause reads. -/
theorem moveOK_same {K : Stepping} {ti : Nat} {t : Task} (hS : SameTask (K.s.tasks.getD ti default) t)
    (h : implements t = true → AttAt K.s.attests t t.«at» → OwnAt K.s.evidence t t.«at») : MoveOK K K ti := by sorry

theorem rolePlace_congr {T t : Task} {role : String} (hl : T.line = t.line) (hat : T.«at» = t.«at») :
    rolePlace T role = rolePlace t role := by sorry

/-- The freshness `settleRound_frame` reads, of a task with the fields the clause reads. -/
theorem fresh_same {T t : Task} {ev : List Attestation} {runs : List Run} {att : Bool} (hS : SameTask T t)
    (h : implements t = true → AttAt att t t.«at» →
      FreshAt ev t t.«at» (entryRun runs t.id (rolePlace t Reviewer) Reviewer).1.entry) :
    implements T = true → AttAt att T T.«at» →
      FreshAt ev T T.«at» (entryRun runs T.id (rolePlace T Reviewer) Reviewer).1.entry := by sorry

/-- A task standing at a plan, a retro or an implementation has no attesting place at its own place. -/
theorem noatt_of_standing {att : Bool} {t : Task}
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hs : standing t = Planning ∨ standing t = Retro ∨ standing t = Implementing) : ¬ AttAt att t t.«at» := by sorry

theorem cur_of {b : Bool} (h : ¬ (!b) = true) : b = true := by sorry

theorem beq_one {a p : String} (h : (a == p) = true) : a = p := by sorry

theorem beq_or {a p q : String} (h : (a == p || a == q) = true) : a = p ∨ a = q := by sorry

/-- `MoveOK` of a task standing at a plan, a retro or an implementation. -/
theorem moveOK_noatt {K : Stepping} {ti : Nat} {t : Task} {att : Bool} (hS : SameTask (K.s.tasks.getD ti default) t)
    (hKa : K.s.attests = att)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hs : standing t = Planning ∨ standing t = Retro ∨ standing t = Implementing) : MoveOK K K ti := by sorry

/-- **The moves after rule 17's writes keep the frame**: each move is of the report's own task, which stands in the
list, has not passed, and moves on only from a plan, a retro, an implementation, or a passing testing or plan role's
step where it holds its own current pass (`taken_own`); a review's round reads its fresh own row (`taken_fresh`), and a
failing step returns before its place (`ProgressReport.returnTo_lt`). -/
theorem afterTaken_frame {s : State} {at_ : Core.Time} {r : Report} (hF : SelfFrame s) (hR : ReportOK s r)
    (hT : Taken s r) : SelfFrame (afterTaken s at_ r).s := by sorry

/-- **Every report keeps the frame** under its contracts (`ReportOK`): its refusals and repeats write no task and no
evidence (`report_cases`, ProofsBase.lean's one lemma per refusal), and a taken report writes its rows, moves at most its
own task (`afterTaken_frame`), then settles the attestations (`KS.settleAttestations`). -/
theorem report_frame (s : State) (at_ : Core.Time) (r : Report) (hF : SelfFrame s) (hR : ReportOK s r) :
    SelfFrame (report s at_ r).1 := by sorry

end SelfCovStep

end Workflow

end ProgressLine
