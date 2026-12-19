import Cores.Workflow.Progress
import Cores.Workflow.ProgressKept
import Cores.Workflow.DoneKept

/-!
# Guarantee 1 as it is stated, over a fact and over a run, and 8a whole

INFRA-6532, in the owner's form of 2026-12-18 23:17Z: guarantee 1 (LEGION's progress guarantee) is stated in full, with
no exclusion hypothesis. From a state that keeps the invariant (`Inv`, `Progress.lean`) and the evidence's invariants
(`Kept`, `ProgressKept.lean`), every fact whose acts meet the contract (`FactActs`) keeps both, and, where each notice
the fact's result owes reaches its recipient, leaves a next move for every open task of an issue that wants agents
(`Progressing`). The same holds at every state of a run of facts.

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

/-- **Guarantee 1 over a fact**: every fact whose acts meet the contract, from a state that keeps the invariant and the
evidence's invariants (`Kept`), keeps both; and where each notice its result owes reaches its recipient, every open task
of an issue that wants agents has a next move. -/
def FactKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid : List Act),
    Inv s → Kept s → FactActs stepFn «at» mid s [] acts →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid) t n → reaches n) →
    Inv (factOf stepFn s acts «at» mid) ∧ Kept (factOf stepFn s acts «at» mid) ∧
      Progressing reaches (factOf stepFn s acts «at» mid)

/-- **Guarantee 1 over a run**: at every state a run of facts reaches from one that keeps the invariant and `Kept`,
where each notice owed there reaches its recipient, every open task of an issue that wants agents has a next move. -/
def RunKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act)), Inv s → Kept s →
    FactsOK stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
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
