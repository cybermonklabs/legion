import Cores.Workflow.ProgressPassHead
import Cores.Workflow.DoneKeptStep

/-!
# What a fact keeps besides the invariant (`Kept`, INFRA-6532)

Guarantee 1 (`ProgressStated.lean`) reads its start state through two invariants: `Inv` (`Progress.lean`: the input's
contract, no #10082 hold, every task's history, the running steps) and `Kept`, the invariants of the evidence and the
attesting tasks the close reads. Each part of `Kept` is kept by every core event, every engine write (`EngineWrite`),
every close and every fact, so a run that starts where it holds keeps it at every fact (`runFacts_kept`):

- `passReadHead`: every pass in the evidence records a read head (`ProgressPassHead.lean`). With it, no attester's
  coverage fails on an empty read head alone (`not_noReadHead`, `coverBad_eq`).
- `verifyingGuardIdle`: while a task verifies, every other task is done or passed, and the done-attester rerun, which
  the verifying guard skips (`rerunsDone`), would take no task (`VerifyingGuardIdle`). The rejoin rules need no part:
  while a task verifies the copy's rejoin holds a passed task waiting for that verifying (`waitVerifying`, LEGION's
  (B') of 2026-12-20 00:57:40Z), which the next move M10 reads, and no other task runs.
- `verifyingMerges`: every task that verifies merges (`VerifyingMerges`). The core makes a task verifying only in the
  take of a merge (`takeMerge`), at a step whose phase is the merge, so of a task that merges: the walk of 7a(3)
  carries it (`DoneKept.TaskPast`, `step_verifyingMerges`). The engine's take (`EngineWrite.engineMove`) moves to
  verifying only a task that merges (LEGION, 2026-12-21 00:27Z, `corerun/workflowcore/line.go:213-216`), and no other
  write the copy models writes a task's state to verifying or changes the line of a task that verifies
  (`write_kept`). With at most one task that merges (`OneMerge`), no task verifies while the merge task waits at its
  gate (`ProgressCloseSettle.rerun_back`'s call there).

A write of #10082's engine review handler (`EngineWrite.reviewWrite`) and a write no constructor models
(`EngineWrite.unlisted`) admit any state: `write_kept`'s two cases for them are `sorry`s named by the stall row and the
gap, so `factOf_kept` and `runFacts_kept` print `sorryAx`. `factOf_kept`'s `verifyingGuardIdle` is a `sorry` of its
own: no fact-level proof of it exists yet, and `EngineWrite.unlisted` admits a state that breaks it.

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
its guard that skips it while a task verifies, holds of no task (`RerunsUnguarded`): a done attester whose inputs went
back is the stall the guard leaves (`VerifyingDoneInputs.pull_repass_breaks`). -/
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
  verifyingGuardIdle : VerifyingGuardIdle s
  verifyingMerges : VerifyingMerges s

/-- A state with no evidence where no task verifies keeps `Kept`. -/
theorem kept_empty {s : State} (h : s.evidence = [])
    (hv : s.tasks.any (fun t => t.state == TaskVerifying) = false) : Kept s := by
  have hno : ∀ v ∈ s.tasks, v.state ≠ TaskVerifying := fun v hvm hvs => by
    have hany : (s.tasks.any fun t => t.state == TaskVerifying) = true :=
      List.any_eq_true.mpr ⟨v, hvm, by simp [hvs]⟩
    rw [hv] at hany
    exact absurd hany (by decide)
  exact ⟨fun a ha => (by rw [h] at ha; cases ha), fun v hvm hvs => absurd hvs (hno v hvm),
    fun v hvm hvs => absurd hvs (hno v hvm)⟩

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

/-- **Every engine write `EngineWrite` models keeps `PassReadHead` and `VerifyingMerges`.** None of them changes the
evidence but a re-admission that does not carry the plan, which leaves none of the new generation (`Fact.lean`; the
read's answer writes the task's joined inputs and the inputs the read compared, `answeredTask`). None writes a task's
state to verifying but the engine's take (`engineMove`), of a task that merges, and none changes the line of a task
that verifies: the first start's write of the lines (`runStarted`) finds every task unstarted. A write of #10082's
engine review handler (`reviewWrite`) and a write no constructor models (`unlisted`) admit any state: each is one
`sorry` case, named by its stall row or its gap. -/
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
  | reviewWrite s' =>
    -- SHARED stall: Review handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t, 1). After-cutover PR: the review handler as an engine write (infra-6532/review-handler). Reached by: `Workflow.Progress.Stalls.reviewWrite_stalls` (ProgressStallsReview.lean)
    sorry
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
  ⟨hA.1,
    -- GAP: `VerifyingGuardIdle` over a fact. Closed by: G1SE.DoneInputsProof's fact-level preservation, over the
    -- close (`closeFact`) with its premises `PassedHasRun` and `PassedAtRow`; a write `EngineWrite.unlisted` admits
    -- any state, so the fact-level form also rests on that gap (R-1, PG-W0).
    sorry, hA.2.1⟩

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
