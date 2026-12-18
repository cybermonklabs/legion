import Cores.Workflow.Progress
import Cores.Workflow.ProgressClose
import Cores.Workflow.ProgressKept

/-!
# The guarantee as it is stated: progress over a fact and over a run, the close's exclusions carried

INFRA-6532. The close of a fact leaves a next move for every open task only where its result holds none of the
configurations `Close.Excluded` names (`ProgressClose.lean`): each is a state today's copy leaves with no next move,
built as a counterexample and named as a #10082 defect. So the guarantee is stated in two parts: the invariant after
every fact, unconditionally, and a next move for every open task where the fact's result is not excluded.

The statements live here, apart from their proof (`ProgressFact.lean`), so that a planted fault can refute them
without building the proof of the close.
-/

namespace Workflow
namespace Progress

open Close (Excluded)

/-- **Progress over a fact, the close's exclusions carried**: every fact whose acts meet the contract, from a state that
keeps the invariant and the evidence's invariants (`Kept`, `ProgressKept.lean`), keeps the invariant; and where its
result holds none of the excluded configurations and each notice the result owes reaches its recipient, every open
task of an issue that wants agents has a next move. -/
def FactKeepsProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid : List Act),
    Inv s → Kept s → FactActs stepFn «at» mid s [] acts →
    Inv (factOf stepFn s acts «at» mid) ∧
      (Excluded (factOf stepFn s acts «at» mid) →
        (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid) t n → reaches n) →
        Progressing reaches (factOf stepFn s acts «at» mid))

/-- **Progress over a run, the close's exclusions carried**: at every state a run of facts reaches from one that keeps
the invariant and `Kept`, where that state holds none of the excluded configurations and each notice it owes reaches
its recipient, every open task of an issue that wants agents has a next move. -/
def RunKeepsProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act)), Inv s → Kept s →
    FactsOK stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
      Excluded (runFacts stepFn s (facts.take k)) →
      (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
      Progressing reaches (runFacts stepFn s (facts.take k))

end Progress
end Workflow
