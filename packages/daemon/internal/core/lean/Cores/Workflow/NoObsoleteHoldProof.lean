import Cores.Workflow.NoObsoleteHoldContract
import Cores.Workflow.NoObsoleteHoldSettle
import Cores.Workflow.NoObsoleteHoldHand

/-!
# No obsolete hold on open work: the guarantee, proved

INFRA-6532's guarantee 5 over the workflow core (`NoObsoleteHold.lean`), as LEGION agreed it at 2026-12-17 22:45Z and
2026-12-18 01:52Z, over the fact as the runner applies it (`Fact.lean`, Main's decision of 2026-12-18): from every
state that meets the loader's contract, every fact (its acts, its `Settle`, the engine's acts inside the close, its
`AgentAvailable`) leaves every task the core holds with a current reason the spec names, but for the one exclusion
(`Unsettled`, LEGION 2026-12-18 01:41Z) that goes when the settle repeats its pass (SettleFixpoint,
`infra-6532/settle-fixpoint`); and every run of such facts ends so.
-/

namespace Workflow.NoObsoleteHold

/-- Every fact keeps the loader's contract and leaves no obsolete hold, but for the one exclusion. -/
theorem fact_keeps_no_obsolete_hold : FactKeepsNoObsoleteHoldExcept step :=
  fact_keeps_of contract_kept settle_leaves Hand.close_act_keeps Hand.hand_on_leaves

/-- Every run of facts ends with no obsolete hold, but for the one exclusion. -/
theorem run_keeps_no_obsolete_hold : RunKeepsNoObsoleteHoldExcept step :=
  run_of_fact fact_keeps_no_obsolete_hold

/-- info: 'Workflow.NoObsoleteHold.fact_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_keeps_no_obsolete_hold
/-- info: 'Workflow.NoObsoleteHold.run_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_no_obsolete_hold

end Workflow.NoObsoleteHold
