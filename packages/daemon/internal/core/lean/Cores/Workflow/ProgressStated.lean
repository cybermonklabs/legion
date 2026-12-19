import Cores.Workflow.Progress
import Cores.Workflow.ProgressKept
import Cores.Workflow.ProgressWrites
import Cores.Workflow.DoneKept

/-!
# Guarantee 1 as it is stated, over a fact and over a run, and 8a whole

INFRA-6532, in the owner's form of 2026-12-18 23:17Z: guarantee 1 (LEGION's progress guarantee) is stated in full, with
no exclusion hypothesis. From a state that meets the loader's contract (`InvL`: `ContractL`; where no hold stands, the
running steps `Occupants`; and where no hold and no PR-9 state stands, every task's history `Ledger []`) and the
evidence's invariants (`Kept`, `ProgressKept.lean`), every fact whose acts meet the contract on acts (`FactActsL`) keeps
both, and, where each notice the fact's result owes reaches its recipient, leaves a next move for every open task of an
issue that wants agents (`Progressing`). The same holds at every state of a run of facts.

Each premise is a contract a Go test discharges or a named gap (INFRA-6532's assumption ledger maps them). Three
configurations #10082's Go reaches are not excluded by any premise: a hold (`NoHolds`: the loader
gives held task states and lists held tasks among the running steps, `corerun/workflowcore/line.go:198-222`; the plan's
p-core-holds removes the holds after the cutover), a carried running task that carries nothing
(`Writes.ReadmitStalls`: `record/plan.go`'s `CarryPlan`; p-guarantee-reach PR-9), and an owe beside an open run of
another place or generation (`OwesApart`; the classification's SHARED row "Re-admission carrying open runs
(OwesApart)"). `ContractL` is `Contract` without `OwesApart`; `InvL` reads `Occupants` only where no hold stands and
`Ledger []` only where neither a hold nor a PR-9 state stands; the write clause of `ActsL` reads `ContractL`, and
`Occupants` where no hold stands. `ProgressFinal.lean` splits on each of the three configurations: a hold and an
owe beside an old run at the fact's first state and after each write of the engine, its acts' and its close's; the PR-9
state at the fact's first state (after a write, `writeKeeps`' readmit split covers it).

On #10082's core the statement is false where a SHARED stall stands: main has the same stall, and its fix lands after
the cutover as its own pull request. The proof (`ProgressFact.lean`, `ProgressFinal.lean`) splits each such case on
exactly its configuration, and that branch is a `sorry` that names its classification row and its after-cutover pull
request; a step that reads an engine write no constructor of `EngineWrite` models is a `sorry` that names that gap.
`README.md` lists each of these cases. So the guarantee's theorems print `sorryAx`, and no hypothesis of the statement
leaves a case out.

8a whole (`PlanCarriedOut`, INFRA-3570's plan v90; LEGION agreed it on 2026-12-18 at 01:12Z): no step removes a task or
changes a task's id or line (`DoneKept.StepKeepsTasks`, `DoneKept.RunKeepsTasks`), and every open task keeps a next
move (guarantee 1, over a fact and over a run).

The statements live here, apart from their proof, so that a planted fault can refute them without building the proof.
-/

namespace Workflow
namespace Progress

/-! ## The loader's contract and the contract on acts, as the statement reads them -/

/-- The loader's contract the statement reads: every part of `Contract` (`Progress.lean`) but `OwesApart`. Its part
`NoMergeWaits` (no held start is a merge's) the loader keeps because the core's wait is the one writer of a wait for an
agent and never waits at a merge (`Progress.lean`'s `NoMergeWaits` cites the Go); every core event keeps it
(`ProgressEntry.waitAgent_keeps`). -/
def ContractL (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ EntriesBelow s ∧ (RunsApart s ∧ NoMergeWaits s) ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

/-- The state the statement starts from: the loader's contract; where no hold stands, the running steps; and where no
hold and no PR-9 state (`Writes.ReadmitStalls`) stands, every task's history. -/
def InvL (s : State) : Prop :=
  ContractL s ∧ (NoHolds s → Occupants s ∧ (¬ Writes.ReadmitStalls s → Ledger [] s))

/-- The contract on a list of acts as the statement reads it: `ActsOK` (`Progress.lean`) whose write clause asks of the
state a write leaves `ContractL`, and the running steps where no hold stands; no `NoHolds` or `OwesApart`. -/
def ActsL (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      ActsL stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ ContractL s' ∧ (NoHolds s' → Occupants s') ∧
      ActsL stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- `ActsThen` (`Progress.lean`) as the statement reads it: its write clause asks `ContractL`, and the running steps where
no hold stands, as `ActsL`'s does. -/
def ActsThenL (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop)
    (final : State → List (String × Int64) → Prop) : State → List (String × Int64) → List Act → Prop
  | s, P, [] => final s P
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      ActsThenL stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ ContractL s' ∧ (NoHolds s' → Occupants s') ∧
      ActsThenL stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- The contract on the close of a fact as the statement reads it: `CloseOK` over `ActsThenL` and `ActsL`. -/
def CloseOKL (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) (s : State) :
    Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    ActsThenL stepFn CloseAct
      (fun x P => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsL stepFn CloseAct (fun _ => True)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 P post)
      (stepFn s (NewSettle «at»)).1 [] mid

/-- The contract on a fact as the statement reads it: `FactActs` over `ActsL` and `CloseOKL`. -/
def FactActsL (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsL stepFn (fun _ _ => True) (CloseOKL stepFn «at» mid post)

/-- Every fact of a run meets `FactActsL`, from the state the facts before it left. -/
def FactsOKL (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActsL stepFn «at» mid post s [] acts ∧ FactsOKL stepFn (factOf stepFn s acts «at» mid post) facts

/-- `p` holds of the fact's first state and of the state each write of the engine leaves, among its acts and its
close's, before its `AgentAvailable` and after it: the states the fact reads before its core events move them. -/
def AtWrites (p : State → Prop) (s : State) (acts mid post : List Act) : Prop :=
  p s ∧ ∀ s', Act.write s' ∈ acts ∨ Act.write s' ∈ mid ∨ Act.write s' ∈ post → p s'

theorem contract_of_L {s : State} (h : ContractL s) (ha : OwesApart s) : Contract s := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, ha, h8, h9, h10⟩

theorem contractL_of {s : State} (h : Contract s) : ContractL s := by
  obtain ⟨h1, h2, h3, h4, h5, h6, -, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h8, h9, h10⟩

theorem invL_of {s : State} (h : Inv s) : InvL s := ⟨contractL_of h.1, fun _ => ⟨h.2.2.2, fun _ => h.2.2.1⟩⟩

theorem inv_of_L {s : State} (h : InvL s) (hn : NoHolds s) (hr : ¬ Writes.ReadmitStalls s) (ha : OwesApart s) :
    Inv s :=
  ⟨contract_of_L h.1 ha, hn, (h.2 hn).2 hr, (h.2 hn).1⟩

/-- `ActsL`, where every write leaves no hold and no owe beside a run of another place or generation, is `ActsOK`. -/
theorem actsOK_of_actsL {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → Prop} (hf : ∀ x, final' x → final x) (acts : List Act) :
    ∀ (s : State) (P : List (String × Int64)), ActsL stepFn guard final' s P acts →
      (∀ s', Act.write s' ∈ acts → NoHolds s' ∧ OwesApart s') → ActsOK stepFn guard final s P acts := by
  induction acts with
  | nil =>
    intro s P h _
    simp only [ActsL] at h
    simp only [ActsOK]
    exact ⟨h.1, hf _ h.2⟩
  | cons a acts ih =>
    intro s P h hw
    cases a with
    | event e =>
      simp only [ActsL] at h
      simp only [ActsOK]
      exact ⟨h.1, h.2.1, h.2.2.1, ih _ _ h.2.2.2 fun s' hs => hw s' (by simp [hs])⟩
    | write s' =>
      simp only [ActsL] at h
      simp only [ActsOK]
      obtain ⟨hg, Q, R, hE, hC, hO, h3⟩ := h
      obtain ⟨hn, ha⟩ := hw s' (by simp)
      exact ⟨hg, Q, R, hE, contract_of_L hC ha, hn, hO hn, ih _ _ h3 fun s'' hs => hw s'' (by simp [hs])⟩

/-- `ActsOK` is `ActsL`. -/
theorem actsL_of_actsOK {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → Prop} (hf : ∀ x, final x → final' x) (acts : List Act) :
    ∀ (s : State) (P : List (String × Int64)), ActsOK stepFn guard final s P acts →
      ActsL stepFn guard final' s P acts := by
  induction acts with
  | nil =>
    intro s P h
    simp only [ActsOK] at h
    simp only [ActsL]
    exact ⟨h.1, hf _ h.2⟩
  | cons a acts ih =>
    intro s P h
    cases a with
    | event e =>
      simp only [ActsOK] at h
      simp only [ActsL]
      exact ⟨h.1, h.2.1, h.2.2.1, ih _ _ h.2.2.2⟩
    | write s' =>
      simp only [ActsOK] at h
      simp only [ActsL]
      obtain ⟨hg, Q, R, hE, hC, -, hO, h3⟩ := h
      exact ⟨hg, Q, R, hE, contractL_of hC, fun _ => hO, ih _ _ h3⟩

/-- `ActsThenL`, where every write leaves no hold and no owe beside a run of another place or generation, is
`ActsThen`. -/
theorem actsThen_of_actsThenL {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → List (String × Int64) → Prop} (hf : ∀ x P, final' x P → final x P) (acts : List Act) :
    ∀ (s : State) (P : List (String × Int64)), ActsThenL stepFn guard final' s P acts →
      (∀ s', Act.write s' ∈ acts → NoHolds s' ∧ OwesApart s') → ActsThen stepFn guard final s P acts := by
  induction acts with
  | nil =>
    intro s P h _
    exact hf _ _ h
  | cons a acts ih =>
    intro s P h hw
    cases a with
    | event e =>
      simp only [ActsThenL] at h
      simp only [ActsThen]
      exact ⟨h.1, h.2.1, h.2.2.1, ih _ _ h.2.2.2 fun s' hs => hw s' (by simp [hs])⟩
    | write s' =>
      simp only [ActsThenL] at h
      simp only [ActsThen]
      obtain ⟨hg, Q, R, hE, hC, hO, h3⟩ := h
      obtain ⟨hn, ha⟩ := hw s' (by simp)
      exact ⟨hg, Q, R, hE, contract_of_L hC ha, hn, hO hn, ih _ _ h3 fun s'' hs => hw s'' (by simp [hs])⟩

/-- `ActsThen` is `ActsThenL`. -/
theorem actsThenL_of_actsThen {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → List (String × Int64) → Prop} (hf : ∀ x P, final x P → final' x P) (acts : List Act) :
    ∀ (s : State) (P : List (String × Int64)), ActsThen stepFn guard final s P acts →
      ActsThenL stepFn guard final' s P acts := by
  induction acts with
  | nil =>
    intro s P h
    exact hf _ _ h
  | cons a acts ih =>
    intro s P h
    cases a with
    | event e =>
      simp only [ActsThen] at h
      simp only [ActsThenL]
      exact ⟨h.1, h.2.1, h.2.2.1, ih _ _ h.2.2.2⟩
    | write s' =>
      simp only [ActsThen] at h
      simp only [ActsThenL]
      obtain ⟨hg, Q, R, hE, hC, -, hO, h3⟩ := h
      exact ⟨hg, Q, R, hE, contractL_of hC, fun _ => hO, ih _ _ h3⟩

theorem closeOK_of_L {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act} {s : State}
    (h : CloseOKL stepFn tm mid post s)
    (hw : ∀ s', Act.write s' ∈ mid ∨ Act.write s' ∈ post → NoHolds s' ∧ OwesApart s') :
    CloseOK stepFn tm mid post s :=
  ⟨h.1, actsThen_of_actsThenL
    (fun _ P hx => ⟨hx.1, actsOK_of_actsL (fun _ hy => hy) post _ P hx.2 fun s' hs => hw s' (Or.inr hs)⟩)
    mid _ [] h.2 fun s' hs => hw s' (Or.inl hs)⟩

theorem closeOKL_of {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act} {s : State}
    (h : CloseOK stepFn tm mid post s) : CloseOKL stepFn tm mid post s :=
  ⟨h.1, actsThenL_of_actsThen (fun _ P hx => ⟨hx.1, actsL_of_actsOK (fun _ hy => hy) post _ P hx.2⟩) mid _ [] h.2⟩

/-- A fact that meets `FactActsL`, whose writes, its acts' and its close's, leave no hold and no owe beside a run of
another place or generation, meets `FactActs`. -/
theorem factActs_of_L {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act}
    {s : State} {acts : List Act} (h : FactActsL stepFn tm mid post s [] acts)
    (hw : ∀ s', Act.write s' ∈ acts ∨ Act.write s' ∈ mid ∨ Act.write s' ∈ post → NoHolds s' ∧ OwesApart s') :
    FactActs stepFn tm mid post s [] acts :=
  actsOK_of_actsL (fun x hx => closeOK_of_L hx fun s' hs => hw s' (Or.inr hs)) acts s [] h
    fun s' hs => hw s' (Or.inl hs)

/-- A fact that meets `FactActs` meets `FactActsL`. -/
theorem factActsL_of {stepFn : State → Event → State × List Effect} {tm : Core.Time} {mid post : List Act} {s : State}
    {acts : List Act} (h : FactActs stepFn tm mid post s [] acts) : FactActsL stepFn tm mid post s [] acts :=
  actsL_of_actsOK (fun _ hx => closeOKL_of hx) acts s [] h

/-- A run whose facts meet `FactsOK` meets `FactsOKL`. -/
theorem factsOKL_of {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), FactsOK stepFn s facts →
      FactsOKL stepFn s facts
  | [], _, _ => trivial
  | (_, _, _, _) :: facts, _, ⟨h1, h2⟩ => ⟨factActsL_of h1, factsOKL_of facts _ h2⟩

/-! ## The statement -/

/-- Guarantee 1 over a fact under the proof's invariant (`Inv`, `FactActs`): the form `ProgressFact.lean` proves from
its parts. -/
def FactKeepsInv (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    Inv s → Kept s → FactActs stepFn «at» mid post s [] acts →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
    Inv (factOf stepFn s acts «at» mid post) ∧ Kept (factOf stepFn s acts «at» mid post) ∧
      Progressing reaches (factOf stepFn s acts «at» mid post)

/-- **Guarantee 1 over a fact**: every fact whose acts meet the contract, from a state that meets the loader's contract
and the evidence's invariants (`Kept`), keeps both; and where each notice its result owes reaches its recipient, every
open task of an issue that wants agents has a next move. The fact's close is Go's (`closeFact`): the engine's acts
`mid` before its `AgentAvailable` and `post` after it. -/
def FactKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    InvL s → Kept s → FactActsL stepFn «at» mid post s [] acts →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
    InvL (factOf stepFn s acts «at» mid post) ∧ Kept (factOf stepFn s acts «at» mid post) ∧
      Progressing reaches (factOf stepFn s acts «at» mid post)

/-- **Guarantee 1 over a run**: at every state a run of facts reaches from one that meets the loader's contract and
`Kept`, where each notice owed there reaches its recipient, every open task of an issue that wants agents has a next
move. -/
def RunKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act × List Act)), InvL s →
    Kept s → FactsOKL stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
      (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
      Progressing reaches (runFacts stepFn s (facts.take k))

/-- **8a whole**: `DoneKept.PlanCarriedOut` with guarantee 1 over a fact and over a run as its `G1`: every task of an
accepted plan stays, over every step and every run of steps, and every open task keeps a next move, over every fact
and every run of facts (`planCarriedOut_iff`). -/
def PlanCarriedOut (stepFn : State → Event → State × List Effect) : Prop :=
  DoneKept.PlanCarriedOut (fun f => FactKeepsProgress f ∧ RunKeepsProgress f) stepFn

/-- 8a whole, its four parts. -/
theorem planCarriedOut_iff (stepFn : State → Event → State × List Effect) :
    PlanCarriedOut stepFn ↔ DoneKept.StepKeepsTasks stepFn ∧ DoneKept.RunKeepsTasks stepFn ∧
      FactKeepsProgress stepFn ∧ RunKeepsProgress stepFn := Iff.rfl

end Progress
end Workflow

/-- info: 'Workflow.Progress.contract_of_L' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.contract_of_L
/-- info: 'Workflow.Progress.contractL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.contractL_of
/-- info: 'Workflow.Progress.invL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.invL_of
/-- info: 'Workflow.Progress.inv_of_L' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.inv_of_L
/-- info: 'Workflow.Progress.actsOK_of_actsL' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.actsOK_of_actsL
/-- info: 'Workflow.Progress.actsL_of_actsOK' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.actsL_of_actsOK
/-- info: 'Workflow.Progress.actsThen_of_actsThenL' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.actsThen_of_actsThenL
/-- info: 'Workflow.Progress.actsThenL_of_actsThen' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.actsThenL_of_actsThen
/-- info: 'Workflow.Progress.factActs_of_L' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factActs_of_L
/-- info: 'Workflow.Progress.factActsL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factActsL_of
/-- info: 'Workflow.Progress.factsOKL_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.factsOKL_of
