import Cores.ProgressLine.Workflow.EvidenceSortedStep
import Cores.ProgressLine.Workflow.HeadsWalk
import Cores.ProgressLine.Workflow.StaleEvidenceRules

namespace ProgressLine
open _root_.Workflow

/-!
# One rerun per pass of an input (INFRA-6532, #10082, (ii))

LEGION's decision of 2026-12-18 07:39Z reruns an attester whose own evidence for an input it reads is stale. This
module bounds those reruns, at the evidence level (LEGION's choice of the coordinator's form (A), 2026-12-18):

- (a) A pass writes a current row at each input's passed head. A test's or a step's pass, through its report
  (`pass_writes_current`); a reviewer's, through its round's approval (`approve_writes_current`).
- (b) The outcomes of the rerun's report. A refusal, the all-on-main failure (`onMain_failure_refused`) or any other,
  records nothing (`report_refused_records_nothing`); a failure takes each input it names off main back, which then
  runs, so no join of it is ready until it passes again (`fail_outcome`); a pass is (a).
- (c) No core event alone, with no agent's report and no engine's write of a pull request between, makes an input pass
  again or changes the evidence (`core_event_keeps`, `core_events_keep`, `HeadsWalk.lean`).
- The frame of the report's step after its write (`afterKeep_frame`): from the write through the report's moves, every
  task but the reporter keeps its passed head, and the evidence is what the write left. The bound needs it: the first
  settle that could rerun the attester is the report step's own (`report.settleStep`).
- The bound (`rerun_once`): once a rerun's test or step passes, its own row of each input it reads is a current pass
  at the step's end, and stays so through any run of core events alone.

The premises the bound names are sorted evidence (every step keeps it, `EvidenceSortedStep.step_sorted`) and no row
of the attester's there of a later attempt or run (`NoLaterRow`, which `putAttestation` would keep). Its witness and
controls on ProgressProof's route are `Witnesses/RerunOnce.lean`.
-/

namespace Workflow

namespace StaleEvidenceOnce

set_option linter.unusedSimpArgs false

open EvidenceSorted StaleEvidence

/-! ## Join inputs, sorted by key -/

/-- The order `putInput` keeps a list of inputs in. -/
def inputCmp (x y : Input) : Ordering := compare x.key y.key

theorem inputLaws : CmpLaws inputCmp := by sorry

/-- A list of inputs sorted strictly by key. -/
def InputsSorted (l : List Input) : Prop := l.Pairwise fun x y => inputCmp x y = .lt

theorem putInput_spec {l : List Input} (hs : InputsSorted l) (a : Input) :
    InputsSorted (putInput l a) ∧ a ∈ putInput l a ∧ ∀ y, y.key ≠ a.key → (y ∈ putInput l a ↔ y ∈ l) := by sorry

/-- In a sorted list of inputs, `headOf` reads the head of the input of the key. -/
theorem headOf_sorted {l : List Input} (hs : InputsSorted l) {x : Input} (hx : x ∈ l) : headOf l x.key = x.head := by sorry

/-! ## The inputs a completion reads -/

/-- The loop of `completionInputs` over the attested inputs, from a sorted list: where it returns nothing early, it
ends with a sorted list holding each input at its passed head. -/
theorem completion_loop (s : State) (t : Task) (ids : List String) (start : List Input) (hs : InputsSorted start)
    (f : String → Option (List Input × Bool) × List Input → Id (ForInStep (Option (List Input × Bool) × List Input)))
    (hf : ∀ id b, b.1 = none → f id b = pure (.done (some ([], false), b.2)) ∨
      f id b = pure (.yield (none, putInput b.2 { key := id, head := (taskOf s.tasks id).1.passedHead })))
    (hnone : (forIn ids (none, start) f).run.1 = none) :
    InputsSorted (forIn ids (none, start) f).run.2 ∧
      ∀ id ∈ ids, { key := id, head := (taskOf s.tasks id).1.passedHead } ∈ (forIn ids (none, start) f).run.2 := by sorry

/-- `forIn_pos_early` of a loop named by an equation about its result. -/
theorem forIn_eq_early {α β : Type} [Inhabited α] {l : List α} {init : β} {f : α → β → Id (ForInStep β)} {r : β}
    (h : forIn l init f = r) (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q r ∨ P l.length r := by sorry

/-- The join's inputs, where its join is ready, are sorted by key. -/
theorem joinInputs_sorted (tasks : List Task) (t : Task) (h : (joinInputs tasks t).2 = true) :
    InputsSorted (joinInputs tasks t).1 := by sorry

/-- The loop of `completionInputs` returns early only with no inputs, not ready. -/
theorem completion_loop_some (s : State) (ids : List String) (start : List Input)
    (f : String → Option (List Input × Bool) × List Input → Id (ForInStep (Option (List Input × Bool) × List Input)))
    (hf : ∀ id b, b.1 = none → f id b = pure (.done (some ([], false), b.2)) ∨
      f id b = pure (.yield (none, putInput b.2 { key := id, head := (taskOf s.tasks id).1.passedHead })))
    {r : List Input × Bool} (hsome : (forIn ids (none, start) f).run.1 = some r) : r = ([], false) := by sorry

/-- A completion's inputs, where they are ready, hold each attested input at its passed head. -/
theorem completionInputs_head (s : State) (t : Task) (p : Int64) (himp : implements t = false)
    (h : (completionInputs s t p).2 = true) {id : String} (hid : id ∈ attestedInputs s t p) :
    headOf (completionInputs s t p).1 id = (taskOf s.tasks id).1.passedHead := by sorry

/-! ## (a) A pass writes a current row at each input's passed head -/

/-- With no failure, the report settles on no failed input. -/
theorem attestationReport_nofail (task : String) (inputs failed : List String) :
    (attestationReport task inputs failed false).1 = [] := by sorry

/-- The row a report at `t`'s attesting place keeps of input `id`. -/
def keptRow (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (id : String) : Attestation :=
  let fails := r.verdict == VerdictFail ||
    r.role == Reviewer && (r.failedTasks.length > 0 || row.decision.state == DecisionChangesRequested)
  let failed := (attestationReport t.id (attestedInputs s t t.«at») r.failedTasks fails).1
  { task := id, attester := t.id, position := t.«at», entry := entry.entry, attempt := t.joinAttempt,
    sourceHead := headOf (completionInputs s t t.«at»).1 id, readHead := r.commit,
    verdict := if failed.contains id then VerdictFail else if (r.role == Reviewer && !fails) then VerdictRead
      else VerdictPass,
    report := r.record }

theorem forIn_snoc {α β : Type} (l : List α) (acc : List β) (f : α → List β → Id (ForInStep (List β))) (g : α → β)
    (hf : ∀ x acc, f x acc = pure (ForInStep.yield (acc ++ [g x]))) : (forIn l acc f).run = acc ++ l.map g := by sorry

/-- The rows a report keeps: one per attested input, each its `keptRow`. -/
theorem attestationsKept_eq (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    attestationsKept s t row entry r = (attestedInputs s t t.«at»).map (keptRow s t row entry r) := by sorry

theorem bind_id' {α β : Type} (x : Id α) (f : α → Id β) : (x >>= f) = f x := by sorry

/-- Closes a step of the copy's old-head loop, branch by branch (`AttestRules`'s own). -/
local macro "head_steps" : tactic =>
  `(tactic| ((intro _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all [AttestRules.OldAt])))

/-- Where the copy's `attestationOf` of a current report at `t`'s attesting place refuses nothing, has inputs and is no
late review, it keeps `attestationsKept`, its completion ready. -/
theorem attestationOf_pass (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true) (hne : attestedInputs s t t.«at» ≠ [])
    (hc : (attestationOf s t row entry r true false).2.1 = "") :
    (attestationOf s t row entry r true false).1 = attestationsKept s t row entry r ∧
      (completionInputs s t t.«at»).2 = true := by sorry

/-- No row the evidence holds for a key of `K` is of a later attempt or run than the row of `K` that writes it, so each
write takes (`putAttestation` keeps the later row). -/
def NoLater (ev K : List Attestation) : Prop :=
  ∀ a ∈ K, ¬ ((evidenceOf ev a.task a.attester a.position).2 = true ∧
    (compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
      (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) = .lt)

theorem compare_then_self {α β : Type} [Ord α] [Ord β] [Std.LawfulEqOrd α] [Std.LawfulEqOrd β] (a : α) (b : β) :
    (compare a a).then (compare b b) ≠ .lt := by sorry

/-- Rows written one after another leave the row of every other key as it was. -/
theorem foldl_put_other : ∀ (K ev : List Attestation), Sorted ev → ∀ {task attester : String} {position : Int64},
    (∀ c ∈ K, ¬ Matches c task attester position) →
    evidenceOf (K.foldl putAttestation ev) task attester position = evidenceOf ev task attester position
  := by sorry

/-- **The rows written are the rows read.** On sorted evidence, rows of distinct keys, written one after another where
none is older than the row it replaces, are each the row `evidenceOf` reads back for its key. -/
theorem foldl_put_reads : ∀ (K ev : List Attestation), Sorted ev → (∀ a ∈ K, ∀ b ∈ K, SameKey a b → a = b) →
    NoLater ev K → ∀ a ∈ K, evidenceOf (K.foldl putAttestation ev) a.task a.attester a.position = (a, true)
  := by sorry

/-- No row `t` holds of an input in `ids` at its place is of a later join attempt or run than `t`'s at the run's
`entry`: a write of `t`'s rows there takes (`putAttestation` keeps the later row). -/
def NoLaterRow (ev : List Attestation) (t : Task) (entry : Int64) (ids : List String) : Prop :=
  ∀ id ∈ ids, ¬ ((evidenceOf ev id t.id t.«at»).2 = true ∧
    (compare t.joinAttempt (evidenceOf ev id t.id t.«at»).1.attempt).then
      (compare entry (evidenceOf ev id t.id t.«at»).1.entry) = .lt)

/-- **(a), the pass of a tester or a step.** A current report at `t`'s attesting place that passes (not a reviewer's,
its verdict a pass), that `attestationOf` refuses nothing of and that is no late review, keeps, for every input `t`
reads there, `t`'s row of that input and place at the input's passed head, a pass; on sorted evidence where no row is
of a later attempt or run, each is the row `evidenceOf` reads back. -/
theorem pass_writes_current (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true) (himp : implements t = false)
    (hv : r.verdict = VerdictPass) (hrole : r.role ≠ Reviewer)
    (hc : (attestationOf s t row entry r true false).2.1 = "") (ev : List Attestation) (hs : Sorted ev)
    (hnl : NoLaterRow ev t entry.entry (attestedInputs s t t.«at»)) {id : String}
    (hid : id ∈ attestedInputs s t t.«at») :
    (evidenceOf ((attestationOf s t row entry r true false).1.foldl putAttestation ev) id t.id t.«at»).2 = true ∧
      (evidenceOf ((attestationOf s t row entry r true false).1.foldl putAttestation ev) id t.id t.«at»).1.sourceHead =
        (taskOf s.tasks id).1.passedHead ∧
      (evidenceOf ((attestationOf s t row entry r true false).1.foldl putAttestation ev) id t.id t.«at»).1.verdict =
        VerdictPass := by sorry

/-- The run `entryRun` finds is of the role asked, or none. -/
theorem entryRun_role (runs : List Run) (task : String) (place : Int64) (role : String) :
    (entryRun runs task place role).1 = default ∨ (entryRun runs task place role).1.role = role := by sorry

/-- The run `roleEntryRun` finds is of the role asked, or none. -/
theorem roleEntryRun_role (runs : List Run) (role : String) :
    (roleEntryRun runs role).1 = default ∨ (roleEntryRun runs role).1.role = role := by sorry

/-- A report not of a reviewer is no late review: the late review is judged on the reviewer's run. -/
theorem late_of_not_reviewer (s : State) (r : Report) (hrole : r.role ≠ Reviewer) :
    lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by sorry

/-! ## The report's write, then the rest of its step -/

/-- The rows a current report keeps, as rule 17 computes them (`report`, `Step.lean:666-667`). -/
abbrev keptNow (s : State) (r : Report) : List Attestation :=
  (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true
    (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).1

/-- What rule 17 does with a taken current report of a passing test or step once it has kept the report's rows: rows,
emits, the late review's tells and the report's own task's move on. -/
inductive AfterKeep (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | keep {st : Stepping} (row : Row) : st = takenWith s t r row →
      AfterKeep s t r (keepAttestations st (Case.index s r) r (keptNow s r))
  | plain {st : Stepping} (f : Effect) : AfterKeep s t r st → AfterKeep s t r (emit st f).2
  | rows {st : Stepping} (rows : List Row) : AfterKeep s t r st → AfterKeep s t r { st with s.rows := rows }
  | lateReview {st : Stepping} (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) : AfterKeep s t r st →
      AfterKeep s t r (tellLateReview st ti entry c row)
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : AfterKeep s t r st →
      AfterKeep s t r (moveOn st (Case.index s r) c n w)
  | ite {a b : Stepping} {p : Prop} [Decidable p] : AfterKeep s t r a → AfterKeep s t r b →
      AfterKeep s t r (if p then a else b)

/-- The output of such a report: an `AfterKeep` stepping, settled. -/
def FinishesK (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, AfterKeep s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem finishesK_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : FinishesK s t r a.run) (hb : FinishesK s t r b.run) :
    FinishesK s t r (if p then a else b).run := by sorry

theorem finishesK_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : AfterKeep s t r st) :
    FinishesK s t r (pure (report.settleStep st) : Id (State × List Effect)).run := by sorry

theorem finishesK_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : AfterKeep s t r st) :
    FinishesK s t r (report.settleStep st) := by sorry

open Lean Elab Tactic Meta in
/-- One step of `AfterKeep` by the head of the stepping the goal names. -/
elab "after_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let ctor ← (match n with
    | some ``ite => `(tactic| apply AfterKeep.ite)
    | some ``Prod.snd => do
      let inner := match x with
        | .proj _ _ e => e
        | _ => x.appArg!
      let f ← Term.exprToSyntax inner.appArg!
      `(tactic| refine AfterKeep.plain (f := $f) ?_)
    | some ``Workflow.moveOn => `(tactic| apply AfterKeep.moveOn)
    | some ``Workflow.tellLateReview => `(tactic| apply AfterKeep.lateReview)
    | some ``Workflow.keepAttestations => `(tactic| (apply AfterKeep.keep; rfl))
    | some ``Workflow.Stepping.mk => `(tactic| apply AfterKeep.rows)
    | _ => throwError "after_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

open C5Reach in
set_option maxHeartbeats 1000000 in
/-- A taken current report of a test or a step that passes, not a reviewer's, on a plan that attests: its output is an
`AfterKeep` stepping, settled. -/
theorem report_pass_after {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r)
    (ha : s.attests = true) (hst : Case.stands s r = Testing ∨ Case.stands s r = StepPhase)
    (hv : r.verdict = VerdictPass) (hrole : r.role ≠ Reviewer) : FinishesK s t r (report s t r) := by sorry

/-! ## The frame of the report's moves after its write -/

theorem KeepsHeads.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsHeads a x) : KeepsHeads a (Workflow.keepAttestations x ti r kept) := by sorry

theorem keepEvidence_loop (kept : List Attestation) : ∀ st : Stepping,
    (Id.run (forIn kept st fun a r' => ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a })).s.evidence =
      kept.foldl putAttestation st.s.evidence := by sorry

/-- The evidence a report's write leaves: its rows, written one after another. -/
theorem keepAttestations_evidence (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (keepAttestations st ti r kept).s.evidence = kept.foldl putAttestation st.s.evidence := by sorry

theorem KeepsHeads.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsHeads a x) : KeepsHeads a (Workflow.tellLateReview x ti entry c row) := by sorry

/-- **The frame of the report's moves after its write.** From the report's write of its rows through the rest of its
step before the settle: every task but the report's own keeps its id and passed head, and the evidence is what the
write left. -/
theorem afterKeep_frame {s : State} {t : Core.Time} {r : Report} (hN : (s.tasks.map (·.id)).Nodup) {st : Stepping}
    (h : AfterKeep s t r st) :
    KeepsHeadsBut (Case.index s r) { s, effects := [], «at» := t } st ∧
      st.s.evidence = (keptNow s r).foldl putAttestation s.evidence := by sorry

/-- A task other than the one at `xi` keeps its passed head, read by id. -/
theorem taskOf_head_but {xi : Nat} {a b : Stepping} (h : KeepsHeadsBut xi a b) {id : String}
    (hne : id ≠ (a.s.tasks.getD xi default).id) :
    (taskOf b.s.tasks id).1.passedHead = (taskOf a.s.tasks id).1.passedHead := by sorry

/-! ## The bound -/

/-- **One rerun per pass of an input.** Once a rerun attester's attesting step, a test or a step that implements
nothing, reports a pass that the core takes, each input `id` it reads there is left, at the step's end, with the
attester's own row at that place a current pass at the input's passed head: the settle reads no stale evidence of it
there (`ownEvidenceStaleAt` false), so it reruns the attester for it no more. And no run of core events alone, with no
agent's report and no engine's write of a pull request between (`CoreAlone`), makes it stale again: only a new pass
of the input, or a new report, can. The premises: distinct task ids and evidence sorted by `putAttestation`'s key (kept
by every step, `EvidenceSortedStep.step_sorted`), and no row of the attester's there of a later attempt or run
(`NoLaterRow`), which `putAttestation` would keep. The reviewer's pass is its round's approval, whose rows are passes
at each input's passed head (`approve_writes_current`). -/
theorem rerun_once (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup)
    (hs : Sorted s.evidence) (hT : Taken s r) (hC : Current s r) (ha : s.attests = true)
    (hst : Case.stands s r = Testing ∨ Case.stands s r = StepPhase) (hv : r.verdict = VerdictPass)
    (hrole : r.role ≠ Reviewer) (himp : implements (Case.task s r) = false)
    (hsp : isStepPlace (Case.task s r) (Case.task s r).«at» = true)
    (hnl : NoLaterRow s.evidence (Case.task s r) (Case.entry s r).entry
      (attestedInputs s (Case.task s r) (Case.task s r).«at»))
    {id : String} (hid : id ∈ attestedInputs s (Case.task s r) (Case.task s r).«at») (hne : id ≠ (Case.task s r).id)
    (es : List Event) (hes : ∀ e ∈ es, CoreAlone e) :
    ownEvidenceStaleAt (stepAll (step s (NewReport t r)).1 es) (Case.task s r) (Case.task s r).«at» id = false := by sorry

/-! ## (b) The four outcomes of the rerun's report -/

/-- A stepping that records nothing of `s`: its tasks and evidence are `s`'s. -/
def SameTE (s : State) (X : Stepping) : Prop := X.s.tasks = s.tasks ∧ X.s.evidence = s.evidence

theorem SameTE.emit {s : State} {X : Stepping} {f : Effect} (h : SameTE s X) : SameTE s (emit X f).2 := by sorry

theorem SameTE.owe {s : State} {X : Stepping} {k : EffectKind} {o : Owe} (h : SameTE s X) : SameTE s (owe X k o) := by sorry

theorem SameTE.ite {s : State} {X Y : Stepping} {p : Prop} [Decidable p] (hx : SameTE s X) (hy : SameTE s Y) :
    SameTE s (if p then X else Y) := by sorry

theorem sameTE_refuse {s : State} {X : Stepping} {st : Int64} {c w : String} (h : SameTE s X) :
    (refuse X st c w).1.tasks = s.tasks ∧ (refuse X st c w).1.evidence = s.evidence := by sorry

open C5Reach in
/-- **(b), the refusals.** A report the core does not take records nothing: the step leaves every task and the
evidence as they were. That is the refused all-on-main failure (`onMain_failure_refused`) and every other refusal, so
the attester stays at its step with its report owed. -/
theorem report_refused_records_nothing (s : State) (t : Core.Time) (r : Report) (h : ¬ Taken s r) :
    (report s t r).1.tasks = s.tasks ∧ (report s t r).1.evidence = s.evidence := by sorry

/-- An attestation refused for an all-on-main failure (`FAILED_INPUTS_ON_MAIN`) is a report the core does not take. -/
theorem onMain_failure_refused (s : State) (r : Report)
    (h : (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1 =
      "FAILED_INPUTS_ON_MAIN") : ¬ Taken s r := by sorry

/-- A join is ready only where each input it joins has passed: each id it reads, and each carried need it skips (the
carried case reads only a passed need). -/
theorem joinInputs_ready_passed (tasks : List Task) (t : Task) (h : (joinInputs tasks t).2 = true) :
    ∀ id ∈ t.needs ++ implementationInputs tasks t, stepsPassed (taskOf tasks id).1 = true := by sorry

/-- A completion's inputs are ready only where each input it attests, other than the attester itself, has passed. -/
theorem completion_ready_passed (s : State) (t : Task) (p : Int64) (himp : implements t = false)
    (h : (completionInputs s t p).2 = true) : ∀ id ∈ attestedInputs s t p, id ≠ t.id →
      stepsPassed (taskOf s.tasks id).1 = true := by sorry

/-- The tasks a report that refuses nothing over its named tasks fails are inputs its step attests. -/
theorem names_mem {inputs : List String} {row : Row} {r : Report} (hn : AttestRules.namedCode inputs row r = "") :
    ∀ id ∈ AttestRules.Names inputs row r, id ∈ inputs := by sorry

/-- Where `attestationOf` of a current report at an attesting place refuses nothing, neither do its named tasks. -/
theorem namedCode_of_pass (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (late : Bool)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true)
    (hc : (attestationOf s t row entry r true late).2.1 = "") :
    AttestRules.namedCode (attestedInputs s t t.«at») row r = "" := by sorry

/-- **(b), the failure.** Where a current report at `t`'s attesting place refuses nothing and fails input `id`, other
than `t`, whose work is not on main: `id` is an input `t` attests there, it has passed, so it is revocable and the
return takes it (`returnInputs`); the task returned runs, not passed; and a task that joins it while it runs has no
join ready, so `t` does not run again until `id` passes again. -/
theorem fail_outcome (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (hat : s.attests = true) (hsp : isStepPlace t t.«at» = true) (himp : implements t = false)
    (hc : (attestationOf s t row entry r true false).2.1 = "") {id : String}
    (hf : id ∈ (attestationReport t.id (attestedInputs s t t.«at») r.failedTasks
      (r.verdict == VerdictFail ||
        r.role == Reviewer && (decide (r.failedTasks.length > 0) || row.decision.state == DecisionChangesRequested))).1)
    (hm : onMain (taskOf s.tasks id).1 = false) (hself : id ≠ t.id) :
    id ∈ attestedInputs s t t.«at» ∧ revocable (taskOf s.tasks id).1 = true ∧
      stepsPassed (returnedInput s id) = false ∧
      ∀ (tasks : List Task) (u : Task), stepsPassed (taskOf tasks id).1 = false →
        id ∈ u.needs ++ implementationInputs tasks u → (joinInputs tasks u).2 = false := by sorry

/-! ## (a) The reviewer's pass: its round's approval -/

/-- The row the approval of `t`'s round writes of input `id`. -/
def approvalRow (st : Stepping) (t : Task) (row : Row) (id : String) : Attestation :=
  { task := id, attester := t.id, position := t.«at»,
    entry := (entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry, attempt := t.joinAttempt,
    sourceHead := (taskOf st.s.tasks id).1.passedHead, readHead := row.decision.head, verdict := VerdictPass,
    report := row.record }

/-- The approval's loop over its inputs: where it returns early, it returns no approval; else its rows are each
input's row, in order. -/
theorem approve_loop (l : List String) (g : String → Attestation) (st : Stepping)
    (f : String → Option (Bool × Stepping) × List Attestation →
      Id (ForInStep (Option (Bool × Stepping) × List Attestation)))
    (hf : ∀ id b, f id b = pure (.done (some (false, st), b.2)) ∨ f id b = pure (.yield (none, b.2 ++ [g id]))) :
    ((forIn (m := Id) l (none, []) f).1 = none → (forIn (m := Id) l (none, []) f).2 = l.map g) ∧
      ∀ o, (forIn (m := Id) l (none, []) f).1 = some o → o = (false, st) := by sorry

/-- **(a), the reviewer's pass.** Where the approval of `t`'s round takes (`approveAttestation` answers true) and `t`
attests inputs there, it writes, for each, `t`'s row of that input and place at the input's passed head, a pass; on
sorted evidence where no row is of a later attempt or run, each is the row `evidenceOf` reads back. -/
theorem approve_writes_current (st : Stepping) (t : Task) (row : Row) (hs : Sorted st.s.evidence)
    (hnl : NoLaterRow st.s.evidence t (entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry
      (attestedInputs st.s t t.«at»))
    (hA : (approveAttestation st t row).1 = true) {id : String} (hid : id ∈ attestedInputs st.s t t.«at») :
    (evidenceOf (approveAttestation st t row).2.s.evidence id t.id t.«at»).2 = true ∧
      (evidenceOf (approveAttestation st t row).2.s.evidence id t.id t.«at»).1.sourceHead =
        (taskOf st.s.tasks id).1.passedHead ∧
      (evidenceOf (approveAttestation st t row).2.s.evidence id t.id t.«at»).1.verdict = VerdictPass := by sorry

end StaleEvidenceOnce

end Workflow

end ProgressLine
