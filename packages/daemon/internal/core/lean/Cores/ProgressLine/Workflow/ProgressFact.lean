import Cores.ProgressLine.Workflow.ProgressStated
import Cores.ProgressLine.Workflow.ProgressWhole
import Cores.ProgressLine.Workflow.ProgressCloseWhole
import Cores.ProgressLine.Workflow.ProgressWrites

namespace ProgressLine
open _root_.Workflow

/-!
# Progress over every fact and every run of the copy, the close's stated exclusions carried

The close of a fact leaves a next move for every open task only where its result holds none of the configurations
`Close.Excluded` names (`ProgressClose.lean`): each is a state today's copy leaves with no next move, built as a
counterexample in `ProgressCloseCx.lean`, `ProgressCloseCx2.lean` and `ProgressCloseCx3.lean`, and named as a #10082
defect. So the guarantee over a fact is stated in two parts: the invariant after every fact, unconditionally, and a
next move for every open task where the fact's result is not excluded.

The start state keeps `KeptAll` (`ProgressKeptAll.lean`) and each fact meets `FactLoads`; every fact keeps `KeptAll`
(`factOf_keptAll`), so its result does, and there three of the excluded configurations hold of nothing
(`excluded_of_stated`): the guarantee states only `Close.StatedExcluded`, and the close (`close_progress`) reads the
result's `Kept` and all of `Close.Excluded`. The copy's settle fixpoint (LEGION 2026-12-18 01:41Z), its stale-evidence
rerun (07:39Z), the decisions of 08:34Z on #10082, the rerun of the done attesters (15:08Z), the merge's gate on main
(15:49Z, which LEGION's ruling (B) of 2026-12-19 21:37:45Z superseded with Go's gate), the reach rules (19:40Z, 20:55Z)
and the waiting rejoin on main (2026-12-19 02:28:59Z) removed or narrowed the rest (`ProgressClose.lean`).
-/

namespace Workflow
namespace Progress

open Close (Excluded StatedExcluded CloseProgressExcluded closeProgressExcluded_step)

/-- Progress over a fact of the copy, the close's stated exclusions carried, from its three parts: every event keeps
the invariant (`AllEventsKeep`), every write does (`WriteKeeps`), and the close leaves a next move outside `Excluded`
(`CloseProgressExcluded`). `KeptAll` of the result is `factOf_keptAll`'s; `Excluded` of the result in the workflow is
`excluded_of_stated`'s, and out of the workflow `Progressing` reads nothing. -/
theorem fact_keeps_progress_excluded_of (hE : AllEventsKeep step) (hW : WriteKeeps)
    (hC : CloseProgressExcluded step) : FactKeepsProgressExcluded step := by sorry

/-- Progress over a run of the copy, the close's stated exclusions carried, from progress over a fact: each fact keeps
`Inv` and `KeptAll` (`factOf_keptAll`). -/
theorem run_keeps_progress_excluded_of (hF : FactKeepsProgressExcluded step) : RunKeepsProgressExcluded step := by sorry

/-- **The copy's `step`**: progress over a fact, the close's stated exclusions carried, from the event parts. The
writes (`writeKeeps`), `KeptAll` over a fact (`factOf_keptAll`) and the close (`closeProgressExcluded_step`) are proved;
each `EventKeeps` is proved in `ProgressReport.lean`, `ProgressEvents.lean`, `ProgressSettle.lean` and
`ProgressEventsWhole.lean`. -/
theorem fact_keeps_progress_step_of (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) :
    FactKeepsProgressExcluded step := by sorry

/-- **The copy's `step`**: progress over a run, the close's stated exclusions carried, from the event parts. -/
theorem run_keeps_progress_step_of (hR : EventKeeps step EventReport) (hD : EventKeeps step EventDelivered)
    (hP : EventKeeps step EventPullRequest) (hA : EventKeeps step EventAgentAvailable)
    (hW : EventKeeps step EventAwaitAgent) (hS : EventKeeps step EventSettle)
    (hT : EventKeeps step EventSettleStart) (hO : EventKeeps step EventWorkPoint) :
    RunKeepsProgressExcluded step := by sorry

end Progress
end Workflow


end ProgressLine
