import Cores.Workflow.ProgressPassHead
import Cores.Workflow.DoneKeptStep
import Cores.Workflow.ProgressWrites

/-!
# What a fact keeps besides the invariant (`Kept`, INFRA-6532)

Guarantee 1 (`ProgressStated.lean`) reads its start state through two invariants: `Inv` (`Progress.lean`: the input's
contract, no #10082 hold, every task's history, the running steps) and `Kept`, the invariants of the evidence and the
attesting tasks the close reads. Each part of `Kept` is kept by every core event, every engine write (`EngineWrite`),
every close and every fact, so a run that starts where it holds keeps it at every fact (`runFacts_kept`):

- `passReadHead`: every pass in the evidence records a read head (`ProgressPassHead.lean`). With it, no attester's
  coverage fails on an empty read head alone (`not_noReadHead`, `coverBad_eq`).
- `verifyingMerges`: every task that verifies merges (`VerifyingMerges`). The core makes a task verifying only in the
  take of a merge (`takeMerge`), at a step whose phase is the merge, so of a task that merges: the walk of 7a(3)
  carries it (`DoneKept.TaskPast`, `step_verifyingMerges`). The engine's take (`EngineWrite.engineMove`) moves to
  verifying only a task that merges (LEGION, 2026-12-21 00:27Z, `corerun/workflowcore/line.go:213-216`), and no other
  write the copy models writes a task's state to verifying or changes the line of a task that verifies
  (`write_kept`). With at most one task that merges (`OneMerge`), no task verifies while the merge task waits at its
  gate (`ProgressCloseSettle.noVerifying_of_runningMerge`).

While a task verifies, the rerun's guard skips every done attester (`rerunsDone`). `Kept` needs no part for it: an
attesting task whose attestation reaches a finished attester that has not covered it waits for the task that verifies
(`WaitsFor.verifyingRerun`, Main's decision of 2026-12-21), and the rejoin holds a passed task waiting for that
verifying (`waitVerifying`, LEGION's (B') of 2026-12-20 00:57:40Z); M10 reads both.

A write no constructor models (`EngineWrite.unlisted`) admits any state: `write_kept`'s case for it is a `sorry` named
by the gap, so `factOf_kept` and `runFacts_kept` print `sorryAx`. The engine's review handler and its settle of a
review round keep `PassReadHead` (`reviewHandler_passReadHead`, `roundSettle_passReadHead`) and `VerifyingMerges`
(`reviewHandler_verifyingMerges`, `roundSettle_verifyingMerges`): their one write of a task's state to verifying is
the take at a step whose phase is `Merging` (`engineEnter`).

A fact's core events keep `VerifyingMerges` where the state's task ids are distinct (`step_verifyingMerges`): the
walk reads the task of each id. The contract on acts gives the loader's contract after each write and the core's
events keep the ids, so the facts carry the distinct ids along (`KeptActs`, `factOf_kept`).

The record starts with no evidence and no task verifying, where `Kept` holds (`kept_empty`), and only the core's events
and the engine's writes change it (`Fact.lean`), so `Kept` of a loaded state is a fact of the record's history, as `Inv`
is.
-/

namespace Workflow
namespace Progress

open PassHead

/-- The done-attester rerun's test (`rerunsDone`, `Step.lean`) without its guard that no task verifies: a done task
that implements nothing, its join ready, its first attesting place a step, its own evidence stale, the issue in the
workflow. -/
def RerunsUnguarded (s : State) (t : Task) : Prop :=
  t.state = TaskDone ∧ implements t = false ∧ (joinInputs s.tasks t).2 = true ∧
    (stepAt t (firstAttesting t)).2 = true ∧ ownEvidenceStale s t = true ∧ s.outOfWorkflow = false

instance (s : State) (t : Task) : Decidable (RerunsUnguarded s t) := by unfold RerunsUnguarded; infer_instance

/-- While a task `v` verifies, every other task is done or passed, and the done-attester rerun's test, read without
its guard that skips it while a task verifies, holds of no task (`RerunsUnguarded`). No part of `Kept`: no fact keeps
it (`VerifyingDoneInputs.pull_repass_breaks`), and the close's proof reads it nowhere (`WaitsFor.verifyingRerun`); the
witnesses state it of their states (`Close.Residue.w1_staleJoin`). -/
def VerifyingGuardIdle (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying →
    (∀ u ∈ s.tasks, u.id ≠ v.id → u.state = TaskDone ∨ u.state = TaskPassed) ∧ ∀ t ∈ s.tasks, ¬ RerunsUnguarded s t

instance (s : State) : Decidable (VerifyingGuardIdle s) := by unfold VerifyingGuardIdle; infer_instance

/-- Every task that verifies merges: its line holds a merge step (`merges`). -/
def VerifyingMerges (s : State) : Prop := ∀ t ∈ s.tasks, t.state = TaskVerifying → merges t = true

instance (s : State) : Decidable (VerifyingMerges s) := by unfold VerifyingMerges; infer_instance

/-- The invariants of the evidence and the attesting tasks a fact keeps besides `Inv`. -/
structure Kept (s : State) : Prop where
  passReadHead : PassReadHead s
  verifyingMerges : VerifyingMerges s

/-- A state with no evidence where no task verifies keeps `Kept`. -/
theorem kept_empty {s : State} (h : s.evidence = [])
    (hv : s.tasks.any (fun t => t.state == TaskVerifying) = false) : Kept s := by
  have hno : ∀ v ∈ s.tasks, v.state ≠ TaskVerifying := fun v hvm hvs => by
    have hany : (s.tasks.any fun t => t.state == TaskVerifying) = true :=
      List.any_eq_true.mpr ⟨v, hvm, by simp [hvs]⟩
    rw [hv] at hany
    exact absurd hany (by decide)
  exact ⟨fun a ha => (by rw [h] at ha; cases ha), fun v hvm hvs => absurd hvs (hno v hvm)⟩

/-! ## `VerifyingMerges` over the core's events -/

/-- A task of `s` at index `i`, or the default task where `i` is past the list, that verifies merges. -/
theorem VerifyingMerges.getD {s : State} (h : VerifyingMerges s) (i : Nat) :
    (s.tasks.getD i default).state = TaskVerifying → merges (s.tasks.getD i default) = true := by
  by_cases hi : i < s.tasks.length
  · exact h _ (Rows.getD_mem hi)
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]
    intro hv
    exact absurd hv (by decide)

/-- **A stepping the walk of 7a(3) reaches keeps `VerifyingMerges` and the distinct task ids**: a task it holds
verifying verifies in the input, which merges, or merges itself (`DoneKept.TaskPast`), and its line is the input's
task's there. -/
theorem verifyingMerges_of_pastOut {s : State} {out : State × List Effect} (h : DoneKept.PastOut s out)
    (hV : VerifyingMerges s) : VerifyingMerges out.1 ∧ (out.1.tasks.map (·.id)).Nodup := by
  obtain ⟨x, hx, hk⟩ := h
  rw [hx]
  refine ⟨fun t ht hv => ?_, hk.nodup⟩
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem ht
  have hgi : x.s.tasks.getD i default = x.s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hlen : i < s.tasks.length := by
    have := hk.2.2.1
    simp only at this
    omega
  have hsi : s.tasks.getD i default = s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlen, Option.getD_some]
  obtain ⟨hsh, -, hver⟩ := hk.task i
  simp only [hgi, hsi] at hsh hver
  rcases hver hv with h1 | h1
  · rw [DoneKept.merges_of_shape hsh]
    exact hV _ (List.getElem_mem hlen) h1
  · exact h1

/-- **Every core event keeps `VerifyingMerges`**, from a state whose task ids are distinct, and keeps them distinct. -/
theorem step_verifyingMerges (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) (h : VerifyingMerges s) :
    VerifyingMerges (step s e).1 ∧ ((step s e).1.tasks.map (·.id)).Nodup :=
  verifyingMerges_of_pastOut (DoneKept.step_pastOut s e hN) h

/-! ## `Kept`'s parts over the engine's writes -/

/-- A write of one task that, where it verifies, merges keeps `VerifyingMerges`. -/
theorem verifyingMerges_withTask {s : State} {i : Nat} {t : Task} (h : VerifyingMerges s)
    (ht : t.state = TaskVerifying → merges t = true) : VerifyingMerges (withTask s i t) := by
  intro u hu hv
  rcases List.mem_or_eq_of_mem_set hu with h1 | h1
  · exact h u h1 hv
  · subst h1
    exact ht hv

/-- A list of tasks, each the state's task at its index in state and line, keeps `VerifyingMerges`. -/
theorem verifyingMerges_pointwise {s : State} {tasks : List Task} (h : VerifyingMerges s)
    (hk : ∀ k, k < tasks.length → (tasks.getD k default).state = (s.tasks.getD k default).state ∧
      merges (tasks.getD k default) = merges (s.tasks.getD k default)) :
    ∀ t ∈ tasks, t.state = TaskVerifying → merges t = true := by
  intro t ht hv
  obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem ht
  have hg : tasks.getD k default = tasks[k] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk', Option.getD_some]
  obtain ⟨hs, hm⟩ := hk k hk'
  rw [hg] at hs hm
  rw [hm]
  exact h.getD k (hs ▸ hv)

/-- A list of tasks none of which verifies keeps `VerifyingMerges`. -/
theorem verifyingMerges_none {tasks : List Task} (h : ∀ t ∈ tasks, t.state ≠ TaskVerifying) :
    ∀ t ∈ tasks, t.state = TaskVerifying → merges t = true :=
  fun t ht hv => absurd hv (h t ht)

/-! ## `VerifyingMerges` over the engine's review writes

The engine's review code (`ReviewHandler.lean`) writes a task's state to verifying only in its take at a step whose
phase is `Merging` (`engineEnter`), so of a task that merges (`merges_of_phase`). Every other task it writes keeps its
state and line, or is done, passed or running. The walk follows `Writes.moves_reviewHandler`'s, with no premise: each
write of one task puts a task that verifies only where it merges, at any index. -/

/-- A state whose tasks are another's keeps `VerifyingMerges`. -/
theorem verifyingMerges_congr {x y : State} (h : VerifyingMerges x) (ht : y.tasks = x.tasks) :
    VerifyingMerges y := by
  intro t hm hv
  rw [ht] at hm
  exact h t hm hv

/-- A write of one task that, where it verifies, merges keeps `VerifyingMerges`. -/
theorem verifyingMerges_put {x y : State} {i : Nat} {v : Task} (h : VerifyingMerges x)
    (ht : y.tasks = putTask x.tasks i v) (hv : v.state = TaskVerifying → merges v = true) : VerifyingMerges y := by
  intro u hu hs
  rw [ht] at hu
  unfold putTask at hu
  rcases List.mem_or_eq_of_mem_set hu with h1 | h1
  · exact h u h1 hs
  · subst h1
    exact hv hs

/-- The engine's finish of passed tasks makes a task done, or leaves it (`Writes.Finish`). -/
theorem verifyingMerges_finish {x y : State} (hF : Writes.Finish x y) (h : VerifyingMerges x) :
    VerifyingMerges y := by
  intro t' ht' hv
  obtain ⟨k, -, rfl⟩ := Writes.mem_getD ht'
  rcases hF.tasks k with he | ⟨-, hd, -⟩
  · rw [he] at hv ⊢
    exact h.getD k hv
  · rw [hd] at hv
    exact absurd hv (by decide)

/-- The engine's wait writes the task's wait alone (`engineWait`). -/
theorem verifyingMerges_engineWait {y : Stepping} {ti : Nat} (h : VerifyingMerges y.s) :
    VerifyingMerges (engineWait y ti).s := by
  unfold engineWait
  dsimp only
  split
  · exact h
  · exact verifyingMerges_put h rfl (h.getD ti)

/-- The engine's entry writes a task's state to verifying only at a step whose phase is `Merging`, so of a task that
merges (`engineEnter`, `merges_of_phase`). -/
theorem verifyingMerges_engineEnter {y : Stepping} {ti : Nat} (h : VerifyingMerges y.s) :
    VerifyingMerges (engineEnter y ti).s := by
  unfold engineEnter
  dsimp only [Id.run, pure]
  generalize hst : stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at» = p
  obtain ⟨step, ok⟩ := p
  dsimp only
  repeat' split
  all_goals first
    | exact h
    | exact verifyingMerges_congr h rfl
    | (refine verifyingMerges_put h rfl fun _ => ?_
       show merges (y.s.tasks.getD ti default) = true
       refine merges_of_phase (p := (y.s.tasks.getD ti default).«at») ?_
       rw [hst]
       rename_i hc _
       simp only [Bool.and_eq_true, beq_iff_eq] at hc
       exact hc.1)

/-- The engine's gate finishes passed tasks alone (`Writes.finish_mergeAttested`). -/
theorem verifyingMerges_gate {y : Stepping} {ti : Nat} (h : VerifyingMerges y.s) :
    Opt (fun p : Bool × Stepping => VerifyingMerges p.2.s) (some (engineMergeAttested y ti)) :=
  opt_some (verifyingMerges_finish Writes.finish_mergeAttested h)

/-- `engineMoveOn`'s tail (`Writes.moveTail`): the task passes its line's end, passed or done, or arrives at its next
place and is entered. -/
theorem verifyingMerges_moveTail {z : Stepping} {ti : Nat} (h : VerifyingMerges z.s) :
    Opt (fun y : Stepping => VerifyingMerges y.s) (Writes.moveTail z ti) := by
  unfold Writes.moveTail
  dsimp only
  refine opt_dite (fun _ => ?_) (fun _ => ?_)
  · refine opt_pure (verifyingMerges_put h rfl fun hv => absurd hv ?_)
    show doneState z.s (z.s.tasks.getD ti default) ≠ TaskVerifying
    unfold doneState
    split <;> decide
  · exact opt_pure (verifyingMerges_engineEnter (verifyingMerges_put h rfl (h.getD ti)))

/-- **`transition(TriggerReviewApproved)` keeps `VerifyingMerges`** (`engineMoveOn`): the pass's heads, the gate, the
wait, and the tail. -/
theorem verifyingMerges_engineMoveOn {x : Stepping} {ti : Nat} {row : Row} (h : VerifyingMerges x.s) :
    Opt (fun y : Stepping => VerifyingMerges y.s) (engineMoveOn x ti row) := by
  have T1 : ∀ a b, VerifyingMerges ({ x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }) } : Stepping).s :=
    fun _ _ => verifyingMerges_put h rfl (h.getD ti)
  unfold engineMoveOn
  dsimp only
  repeat' (first
    | with_reducible exact verifyingMerges_moveTail h
    | with_reducible exact verifyingMerges_moveTail (T1 _ _)
    | with_reducible exact verifyingMerges_moveTail hp
    | with_reducible refine opt_dite (fun _ => ?_) (fun _ => ?_)
    | with_reducible refine opt_bind (verifyingMerges_gate h) fun p hp => ?_
    | with_reducible refine opt_bind (verifyingMerges_gate (T1 _ _)) fun p hp => ?_)
  all_goals exact opt_pure (verifyingMerges_engineWait hp)

/-- The engine's `returnAttested`: the wait, the tells, and each failed input that passed returned running to its
last implementation step and entered. -/
theorem verifyingMerges_engineReturnAttested {y : Stepping} {ti : Nat} {row : Row} (h : VerifyingMerges y.s) :
    Opt (fun z : Stepping => VerifyingMerges z.s) (engineReturnAttested y ti row) := by
  unfold engineReturnAttested
  dsimp only
  split
  · exact opt_failure_bind
  refine opt_bind (J := fun z : Stepping => VerifyingMerges z.s)
    (opt_forIn (I := fun z : Stepping => VerifyingMerges z.s) _ _ _ (verifyingMerges_engineWait h)
      fun id _ b hb => opt_pure (verifyingMerges_congr hb (Writes.keepTell_tasks _ _ _ _ _))) fun z hz => ?_
  refine opt_bind (J := fun w : Stepping => VerifyingMerges w.s)
    (opt_forIn (I := fun w : Stepping => VerifyingMerges w.s) _ _ _ hz fun id _ b hb => ?_) fun w hw => ?_
  · dsimp only [ForInStep.value]
    split
    · exact opt_pure hb
    split
    · exact opt_failure_bind
    · exact opt_pure (verifyingMerges_engineEnter (verifyingMerges_put hb rfl fun hv => absurd hv (by
        dsimp only
        decide)))
  · exact opt_pure hw

/-- **`transition(TriggerReviewRejected)` keeps `VerifyingMerges`** (`engineReturnWork`). -/
theorem verifyingMerges_engineReturnWork {y : Stepping} {ti : Nat} {row : Row} (h : VerifyingMerges y.s) :
    Opt (fun z : Stepping => VerifyingMerges z.s) (engineReturnWork y ti row) := by
  unfold engineReturnWork
  dsimp only
  split
  · exact verifyingMerges_engineReturnAttested h
  · exact opt_pure (verifyingMerges_engineEnter (verifyingMerges_put h rfl (h.getD ti)))

theorem verifyingMerges_engineTellStuckMergeState {y : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : VerifyingMerges y.s) : VerifyingMerges (engineTellStuckMergeState y t row r said).s := by
  unfold engineTellStuckMergeState
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first | exact h | exact verifyingMerges_congr h rfl

theorem verifyingMerges_engineStuckRound {y : Stepping} {t : Task} {row : Row} {before r : Round}
    {answered : Bool} {said : String} (h : VerifyingMerges y.s) :
    VerifyingMerges (engineStuckRound y t row before r answered said).s := by
  unfold engineStuckRound
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first | exact h | exact verifyingMerges_congr h rfl

/-- **The engine's settle of a review round keeps `VerifyingMerges`** (`engineSettleReview`): a rejection writes no
task before it returns the work, an approval writes the evidence alone before it moves the task on, and a stuck round
writes no task. -/
theorem verifyingMerges_engineSettleReview {y : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : VerifyingMerges y.s) :
    Opt (fun z : Stepping => VerifyingMerges z.s) (engineSettleReview y ti row before said answered) := by
  have hR : ∀ t other, VerifyingMerges (engineRejectedAttestation y t row other).2.s :=
    fun t other => verifyingMerges_congr h (Writes.rejected_frame y t row other).2
  unfold engineSettleReview
  dsimp only
  split
  · split
    · split
      · exact opt_pure (hR _ _)
      · exact verifyingMerges_engineReturnWork (hR _ _)
    · exact verifyingMerges_engineReturnWork h
  · split
    · have he := (approveAttestation_shape y (y.s.tasks.getD ti default) row).1
      have hA : VerifyingMerges (approveAttestation y (y.s.tasks.getD ti default) row).2.s :=
        verifyingMerges_congr h (by rw [he.2])
      split
      · exact opt_pure hA
      · exact verifyingMerges_engineMoveOn hA
    · split
      · split
        · exact opt_pure (verifyingMerges_engineTellStuckMergeState h)
        · exact opt_pure (verifyingMerges_engineStuckRound h)
      · exact opt_pure h

theorem verifyingMerges_fst_ite {c : Prop} [Decidable c] {a b : State × List Effect} (ha : VerifyingMerges a.1)
    (hb : VerifyingMerges b.1) : VerifyingMerges (if c then a else b).1 := by
  split
  · exact ha
  · exact hb

/-- The handler's exit after its settle: the settle's state, or, where it errs, the state the handler read. -/
theorem verifyingMerges_settleMatch {s : State} {o : Option Stepping} (hs : VerifyingMerges s)
    (h : ∀ st, o = some st → VerifyingMerges st.s) :
    VerifyingMerges (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by
  cases o with
  | none => exact hs
  | some st => exact h st rfl

/-- **A write of the engine's review handler keeps `VerifyingMerges`** (`EngineWrite.reviewHandler`): each exit is
the state it read, a stepping whose tasks are that state's, or the settle of the round from one
(`verifyingMerges_engineSettleReview`). -/
theorem reviewHandler_verifyingMerges (s : State) («at» : Core.Time) (v : ReviewFact) (h : VerifyingMerges s) :
    VerifyingMerges (Workflow.reviewHandler s «at» v).1 := by
  unfold Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x
  obtain ⟨ti, found⟩ := x
  generalize hb : ({ s := s, effects := [], «at» } : Stepping) = b
  have hK : VerifyingMerges b.s := by rw [← hb]; exact h
  dsimp only [Id.run, pure, bind]
  have hK2 : VerifyingMerges (seeReview b v).s := verifyingMerges_congr hK (Writes.seeReview_tasks b v)
  generalize seeReview b v = b2 at hK2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  repeat' (first
    | with_reducible refine verifyingMerges_fst_ite ?_ ?_
    | refine verifyingMerges_settleMatch h fun st hst => ?_)
  all_goals first
    | with_reducible exact h
    | with_reducible exact hK
    | with_reducible exact hK2
    | (refine verifyingMerges_engineSettleReview ?_ _ hst
       first | exact verifyingMerges_congr hK rfl | exact verifyingMerges_congr hK2 rfl)

/-- **A write of the engine's settle of a review round keeps `VerifyingMerges`** (`EngineWrite.roundSettle`,
`verifyingMerges_engineSettleReview`); where the settle errs it writes nothing. -/
theorem roundSettle_verifyingMerges (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (h : VerifyingMerges s) : VerifyingMerges (roundSettle s «at» task before said answered).1 := by
  unfold roundSettle
  generalize hx : taskIndex s.tasks task = x
  obtain ⟨ti, found⟩ := x
  dsimp only
  cases found
  · exact h
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · rename_i st hst
      exact verifyingMerges_engineSettleReview (y := { s := s, effects := [], «at» }) h st hst
    · exact h

/-- **Every engine write `EngineWrite` models keeps `PassReadHead` and `VerifyingMerges`.** None of them changes the
evidence but a re-admission that does not carry the plan, which leaves none of the new generation (`Fact.lean`; the
read's answer writes the task's joined inputs and the inputs the read compared, `answeredTask`), and the review handler
and its settle of a round, whose evidence writes keep the rule (`reviewHandler_passReadHead`,
`roundSettle_passReadHead`). None writes a task's state to verifying but the engine's take (`engineMove`), of a task
that merges, and the review writes' take at a merge step (`reviewHandler_verifyingMerges`,
`roundSettle_verifyingMerges`); none changes the line of a task that verifies: the first start's write of the lines
(`runStarted`) finds every task unstarted. A write no constructor models (`unlisted`) admits any state: that case is a
`sorry`, named by its gap. -/
theorem write_kept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) (h : PassReadHead s)
    (hV : VerifyingMerges s) : PassReadHead s' ∧ VerifyingMerges s' := by
  cases hw with
  | readAnswer i inputs digest => exact ⟨h, verifyingMerges_withTask hV (hV.getD i)⟩
  | joinAnswer i head inputs => exact ⟨h, verifyingMerges_withTask hV (hV.getD i)⟩
  | startRun => exact ⟨h, hV⟩
  | runEnd => exact ⟨h, hV⟩
  | gitHub pr linked rows tasks hG =>
    obtain ⟨-, -, -, hlen, hks⟩ := hG
    refine ⟨h, verifyingMerges_pointwise hV fun k hk => ?_⟩
    have e := (hks k hk).1
    exact ⟨(congrArg Task.state e).trans rfl, (congrArg merges e).trans rfl⟩
  | snapshot => exact ⟨h, hV⟩
  | readmit _ hr =>
    obtain ⟨-, -, hlen, hks, -, he⟩ := hr
    refine ⟨by rw [he]; exact h, verifyingMerges_pointwise hV fun k hk => ?_⟩
    have e := (hks k (hlen ▸ hk)).1
    exact ⟨(congrArg Task.state e).trans rfl, (congrArg merges e).trans rfl⟩
  | readmitFresh _ hr =>
    refine ⟨fun a ha => ?_, verifyingMerges_none fun t ht => ?_⟩
    · rw [hr.2.2.2.2.1] at ha
      cases ha
    · rw [hr.2.2.1 t ht]
      dsimp only
      decide
  | firstPlan _ hr =>
    obtain ⟨-, hU, he⟩ := hr
    refine ⟨by rw [he]; exact h, verifyingMerges_none fun t ht => ?_⟩
    rw [(hU t ht).1.1]
    decide
  | runStarted _ hr =>
    obtain ⟨hU, hlen, hks, he⟩ := hr
    refine ⟨by rw [he]; exact h, verifyingMerges_none fun t ht => ?_⟩
    obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
    have hk' : k < s.tasks.length := hlen ▸ hk
    have e := (hks k hk').1
    have hg : s'.tasks.getD k default = s'.tasks[k] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
    rw [← hg, congrArg Task.state e, (hU _ (Rows.getD_mem hk')).1]
    decide
  | ancestry tasks hA =>
    obtain ⟨-, hks⟩ := hA
    refine ⟨h, verifyingMerges_pointwise hV fun k hk => ?_⟩
    have e := (hks k hk).1
    exact ⟨(congrArg Task.state e).trans rfl, (congrArg merges e).trans rfl⟩
  | engineMove i t _ _ _ _ hm => exact ⟨h, verifyingMerges_withTask hV hm⟩
  | wanted => exact ⟨h, hV⟩
  | readyJoin i => exact ⟨h, verifyingMerges_withTask hV (hV.getD i)⟩
  | moved => exact ⟨h, hV⟩
  | clearHandoff => exact ⟨h, hV⟩
  | stopTask i => exact ⟨h, verifyingMerges_withTask hV fun hv => absurd hv (by dsimp only; decide)⟩
  | childrenHold i => exact ⟨h, verifyingMerges_withTask hV fun hv => absurd hv (by dsimp only; decide)⟩
  | reviewHandler «at» v =>
    exact ⟨reviewHandler_passReadHead s «at» v h, reviewHandler_verifyingMerges s «at» v hV⟩
  | roundSettle «at» task before said answered =>
    exact ⟨roundSettle_passReadHead s «at» task before said answered h,
      roundSettle_verifyingMerges s «at» task before said answered hV⟩
  | unlisted s' =>
    -- GAP: EngineWrite.unlisted: engine writes no constructor models (engine-writes-1f57.md G1-G31, W1-W5). Closed by: the complete EngineWrite, proved on infra-6532/progress (INFRA-6532 plan task t-progress, dispatch://INFRA-6532/artifact/plan-md#b-t-progress), its own pull request after the cutover. A proof-coverage gap (assumption ledger R-1 and PG-W0: engine writes no constructor models), not a defect main shares.
    sorry

/-! ## Every act list, every fact and every run -/

/-- What the acts of a fact keep: every pass records a read head, every task that verifies merges, and the task ids
are distinct. -/
def KeptActs (s : State) : Prop := PassReadHead s ∧ VerifyingMerges s ∧ (s.tasks.map (·.id)).Nodup

/-- Every act list the contract on acts admits keeps `KeptActs`, whatever its guard, and ends where `final` holds: the
contract gives the loader's contract, so distinct task ids, after each write. -/
theorem acts_kept {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), KeptActs s →
      ActsOK step guard final s P acts → KeptActs (runActs step s acts) ∧ final (runActs step s acts)
  | [], _, _, h, hF => ⟨h, hF.2⟩
  | .event e :: acts, s, P, h, hF => by
    obtain ⟨-, -, -, hF⟩ := hF
    obtain ⟨hV, hN⟩ := step_verifyingMerges s e h.2.2 h.2.1
    exact acts_kept acts (step s e).1 (pendAfter P e) ⟨step_passReadHead s e h.1, hV, hN⟩ hF
  | .write s' :: acts, s, P, h, hF => by
    obtain ⟨-, Q, R, hw, hc, -, -, hF⟩ := hF
    obtain ⟨hP, hV⟩ := write_kept hw h.1 h.2.1
    exact acts_kept acts s' _ ⟨hP, hV, hc.1.1⟩ hF

/-- The close of a fact keeps `KeptActs`: its `Settle`, the engine's acts before its `AgentAvailable`, the
`AgentAvailable`, and the engine's acts after it. -/
theorem close_kept (s : State) («at» : Core.Time) (mid post : List Act) (h : KeptActs s)
    (hC : CloseOK step «at» mid post s) : KeptActs (closeFact step s «at» mid post) := by
  obtain ⟨-, hM⟩ := hC
  obtain ⟨hV1, hN1⟩ := step_verifyingMerges s (NewSettle «at») h.2.2 h.2.1
  obtain ⟨h2, -, hpost⟩ := acts_kept mid _ [] ⟨step_passReadHead s (NewSettle «at») h.1, hV1, hN1⟩ hM
  obtain ⟨hV3, hN3⟩ := step_verifyingMerges _ _ h2.2.2 h2.2.1
  exact (acts_kept post _ [] ⟨step_passReadHead _ _ h2.1, hV3, hN3⟩ hpost).1

/-- Every fact keeps `KeptActs`. -/
theorem factOf_keptActs {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : KeptActs s)
    (hF : FactActs step «at» mid post s [] acts) : KeptActs (factOf step s acts «at» mid post) := by
  obtain ⟨h1, hc⟩ := acts_kept acts s [] h hF
  exact close_kept _ «at» mid post h1 hc

/-- **Every fact keeps `Kept`**, from a state whose task ids are distinct. -/
theorem factOf_kept {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (hN : (s.tasks.map (·.id)).Nodup) (h : Kept s) (hF : FactActs step «at» mid post s [] acts) :
    Kept (factOf step s acts «at» mid post) :=
  have hA := factOf_keptActs ⟨h.passReadHead, h.verifyingMerges, hN⟩ hF
  ⟨hA.1, hA.2.1⟩

/-- Every run of facts keeps `KeptActs`. -/
theorem runFacts_keptActs : ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), KeptActs s →
    FactsOK step s facts → KeptActs (runFacts step s facts)
  | [], _, h, _ => h
  | (acts, «at», mid, post) :: facts, s, h, hok => by
    have hok' : FactActs step «at» mid post s [] acts ∧ FactsOK step (factOf step s acts «at» mid post) facts := hok
    rw [runFacts]
    exact runFacts_keptActs facts _ (factOf_keptActs h hok'.1) hok'.2

/-- Every run of facts keeps `Kept`, from a state whose task ids are distinct. -/
theorem runFacts_kept_all : ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State),
    (s.tasks.map (·.id)).Nodup → Kept s → FactsOK step s facts → Kept (runFacts step s facts)
  | [], _, _, h, _ => h
  | (acts, «at», mid, post) :: facts, s, hN, h, hok => by
    have hok' : FactActs step «at» mid post s [] acts ∧ FactsOK step (factOf step s acts «at» mid post) facts := hok
    rw [runFacts]
    exact runFacts_kept_all facts _ (factOf_keptActs ⟨h.passReadHead, h.verifyingMerges, hN⟩ hok'.1).2.2
      (factOf_kept hN h hok'.1) hok'.2

/-- Every run of facts keeps `Kept`, at each of its prefixes, from a state whose task ids are distinct. -/
theorem runFacts_kept (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (hN : (s.tasks.map (·.id)).Nodup) (h : Kept s) (hok : FactsOK step s facts) :
    Kept (runFacts step s (facts.take k)) :=
  runFacts_kept_all _ s hN h (factsOK_take facts s k hok)

/-- **No state a run reaches from a `KeptActs` state holds a current pass with no read head**
(`ProgressCloseCx3.noReadHead`'s configuration): `PassReadHead` holds at every prefix of the run
(`runFacts_keptActs`), and it excludes that configuration (`not_noReadHead`). -/
theorem run_no_noReadHead (facts : List (List Act × Core.Time × List Act × List Act)) (s : State) (k : Nat)
    (h : KeptActs s) (hok : FactsOK step s facts) (t : Task) (p : Int64) (id : String) :
    let s' := runFacts step s (facts.take k)
    ¬ ((evidenceOf s'.evidence id t.id p).2 = true ∧
      (evidenceOf s'.evidence id t.id p).1.sourceHead = (taskOf s'.tasks id).1.passedHead ∧
      (evidenceOf s'.evidence id t.id p).1.verdict = VerdictPass ∧ (evidenceOf s'.evidence id t.id p).1.readHead = "") :=
  not_noReadHead (runFacts_keptActs _ s h (factsOK_take facts s k hok)).1

/-- info: 'Workflow.Progress.kept_empty' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_empty
/-- info: 'Workflow.Progress.step_verifyingMerges' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_verifyingMerges
/--
info: 'Workflow.Progress.reviewHandler_verifyingMerges' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms reviewHandler_verifyingMerges
/--
info: 'Workflow.Progress.roundSettle_verifyingMerges' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms roundSettle_verifyingMerges
/-- info: 'Workflow.Progress.write_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms write_kept
/-- info: 'Workflow.Progress.factOf_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms factOf_kept
/-- info: 'Workflow.Progress.runFacts_kept' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms runFacts_kept
/-- info: 'Workflow.Progress.run_no_noReadHead' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_no_noReadHead

end Progress
end Workflow
