import Cores.Acceptance.Daemon.RouteEffectsUnconstrained
import Cores.Daemon.Faults.WorkflowStart
import Cores.Daemon.Faults.WorkflowNoOwnerCheck
import Cores.Daemon.Faults.WorkflowDropsOpen

/-!
# Acceptance: the registered fault `workflow-start-close-without-owe` satisfies every routed statement

The entry registers `dropOwe` (`Faults/WorkflowStart.lean`: at a work point the start closes and the
step's owe is dropped) as refuting `start_cases`, which is `startChecks stepWorkflow = true`, a
Boolean check of two fixed runs. No statement of R9 rejects it: its states are `stepWorkflow`'s and
it drops only workflow-part effects, so `routed_effects_free` gives all six routed statements
(`dropOwe_satisfies_all`). The owed step after a free start is then never sent, and only the fixed
runs of `startCases` see it.

Control: `SameButEffects` is not a condition every route meets. The registered faults
`stepNoOwnerCheck` and `stepDropsOpen`, which the routed statements reject, fail it
(`no_owner_check_not_same`, `drops_open_not_same`).
-/

namespace AcceptDaemon.StartFault

open Daemon Core AcceptDaemon.RouteEffects Daemon.Faults.WorkflowStart

theorem dropOwe_same : SameButEffects dropOwe := by
  intro l s e
  unfold dropOwe
  split
  · rename_i hp
    refine ⟨rfl, ?_, ?_, ?_⟩
    · intro f hf hfp
      exact (workflow_obligation_created l s e).1 f (List.mem_filter.mp hf).1 hfp
    · intro f hf _ _
      exact (List.mem_filter.mp hf).1
    · intro f hf hfp _
      refine List.mem_filter.mpr ⟨hf, ?_⟩
      simp [startOwe, hfp, partTable, partWorkflow]
  · refine ⟨rfl, ?_, fun f hf _ _ => hf, fun f hf _ _ => hf⟩
    exact (workflow_obligation_created l s e).1

theorem dropOwe_satisfies_all :
    WorkflowCreated dropOwe ∧ WorkflowKept dropOwe ∧ WorkflowOwnerTold dropOwe ∧
      WorkflowOutageHolds dropOwe ∧ WorkflowNoticeKept dropOwe ∧ WorkflowNoticeCarried dropOwe :=
  routed_effects_free dropOwe dropOwe_same

#print axioms dropOwe_satisfies_all

theorem no_owner_check_not_same : ¬ SameButEffects Daemon.Faults.WorkflowCompare.stepNoOwnerCheck :=
  fun h => Daemon.Faults.no_owner_check_breaks_workflow_owner_told_at_check
    (routed_effects_free _ h).2.2.1

theorem drops_open_not_same : ¬ SameButEffects Daemon.Faults.stepDropsOpen :=
  fun h => Daemon.Faults.drops_open_breaks_workflow_obligation_created (routed_effects_free _ h).1

#print axioms no_owner_check_not_same
#print axioms drops_open_not_same

end AcceptDaemon.StartFault
