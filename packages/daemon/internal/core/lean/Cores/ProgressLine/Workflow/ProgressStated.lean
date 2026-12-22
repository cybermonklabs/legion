import Cores.ProgressLine.Workflow.Progress
import Cores.ProgressLine.Workflow.ProgressClose
import Cores.ProgressLine.Workflow.ProgressKeptAll

namespace ProgressLine
open _root_.Workflow

/-!
# The guarantee as it is stated: progress over a fact and over a run, the close's exclusions carried

INFRA-6532. The close of a fact leaves a next move for every open task only where its result holds none of the
configurations `Close.Excluded` names (`ProgressClose.lean`): each is a state today's copy leaves with no next move,
built as a counterexample and named as a #10082 defect. So the guarantee is stated in two parts: the invariant after
every fact, unconditionally, and a next move for every open task where the fact's result is not excluded.

The start state keeps, beside the invariant `Inv`, the invariants of the evidence and the plan every fact keeps
(`KeptAll`, `ProgressKeptAll.lean`: `Kept`; the issue out of the workflow, or `Heads.HeadsKept` or the ended state
`Heads.EndedState` with `Heads.StartsKept`, `Heads.HeadsInv`; `SelfFrame`; `PullKept`), and each fact reads the
loader's and the events' contracts beside its contract `FactActs` (`FactLoads`; a run's, `FactsLoads`). With them three
of the excluded configurations hold of no state a fact leaves, so the guarantee states only the rest
(`Close.StatedExcluded`):

- `mergeAtClosedPull` (`Close.MergeAtClosedPull`, a merge at rest on a pull request the record does not hold) by
  `noMergeAtClosedPull_of_pullKept` (`ProgressPullKept.lean`);
- `ownAttestationStale` and `failedAtHead` (an attester that implements holds stale or failed evidence of itself) by
  `SelfCovStep.excludes_of_frame` (`ProgressSelfCoveredStep9.lean`).

`ProgressKeptAll.excluded_of_stated` gives `Close.Excluded` back from them. The stated `headsUnrecorded` field excludes
an open attester reading an input that passed at no head. A task that implements nothing and has no pull request of its
own can pass at the empty head when its last step names no commit. A dependent attester then cannot join it, although
`Progressing` counts the passed task's read as a move; that read cannot stand at the empty head
(`Witnesses/HeadsUnrecordedStall.lean`, `headsUnrecorded_stalls`).

The statements live here, apart from their proof (`ProgressFact.lean`), so that a planted fault can refute them
without building the proof of the close.
-/

namespace Workflow
namespace Progress

open Close (StatedExcluded)

/-- **Progress over a fact, the close's stated exclusions carried**: every fact whose acts meet the contract and whose
loads meet the loader's and the events' contracts (`FactLoads`), from a state that keeps the invariant and the
invariants of the evidence and the plan (`KeptAll`), keeps the invariant; and where its result holds none of the stated
excluded configurations (`Close.StatedExcluded`) and each notice the result owes reaches its recipient, every open task
of an issue that wants agents has a next move. The fact's close ends with the acts after its `AgentAvailable` (`post`,
`AvailAct`: the start of each held start the hand-on released, `corerun/workflowcore/carry.go:1051-1079` at
HeldReleaseFix 216cc20f; Main's option (a) of 2026-12-19); with no such act (`post = []`) this is the statement before
them. -/
def FactKeepsProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    Inv s → KeptAll s → FactActs stepFn «at» mid post s [] acts → FactLoads stepFn s acts «at» mid post →
    Inv (factOf stepFn s acts «at» mid post) ∧
      (StatedExcluded (factOf stepFn s acts «at» mid post) →
        (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
        Progressing reaches (factOf stepFn s acts «at» mid post))

/-- **Progress over a run, the close's stated exclusions carried**: at every state a run of facts reaches from one
that keeps the invariant and `KeptAll`, its facts meeting the contract and their loads the loader's and the events'
contracts (`FactsLoads`), where that state holds none of the stated excluded configurations and each notice it owes
reaches its recipient, every open task of an issue that wants agents has a next move. Each fact's close ends with the
acts after its `AgentAvailable` (`FactKeepsProgressExcluded`). -/
def RunKeepsProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act × List Act)), Inv s →
    KeptAll s → FactsOK stepFn s facts → FactsLoads stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
      StatedExcluded (runFacts stepFn s (facts.take k)) →
      (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
      Progressing reaches (runFacts stepFn s (facts.take k))

end Progress
end Workflow

end ProgressLine
