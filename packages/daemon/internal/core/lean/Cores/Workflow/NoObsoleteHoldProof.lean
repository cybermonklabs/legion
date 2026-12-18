import Cores.Workflow.NoObsoleteHoldContract
import Cores.Workflow.NoObsoleteHoldSettleAll
import Cores.Workflow.NoObsoleteHoldHand

/-!
# No obsolete hold on open work: the guarantee, proved

INFRA-6532's guarantee 5 over the workflow core (`NoObsoleteHold.lean`), as LEGION agreed it at 2026-12-17 22:45Z and
2026-12-18 01:52Z, over the fact as the runner applies it (`Fact.lean`, Main's decision of 2026-12-18): from every
state that meets the loader's contract, every fact (its acts, its `Settle`, the engine's acts inside the close, its
`AgentAvailable`) leaves every task the core holds with a current reason the spec names (`fact_keeps`); and every run of
such facts ends so (`run_keeps`). No exclusion stands: the settle repeats its pass until it changes nothing (LEGION
2026-12-18 01:41Z), so it leaves no task its next pass would act on (`settle_leaves_all`).

The forms with the old exclusion (`Unsettled`), `fact_keeps_no_obsolete_hold` and `run_keeps_no_obsolete_hold`, stay as
the planted holds (`Faults/Hold*.lean`) refute them; each follows from the guarantee itself (`FactKeeps.mono`).
-/

namespace Workflow.NoObsoleteHold

/-- **Every fact keeps the loader's contract and leaves no obsolete hold.** -/
theorem fact_keeps : FactKeepsNoObsoleteHold step :=
  fact_keeps_all_of contract_kept settle_leaves_all Hand.close_act_keeps Hand.hand_on_leaves

/-- **Every run of facts ends with no obsolete hold.** -/
theorem run_keeps : RunKeepsNoObsoleteHold step :=
  run_of_fact fact_keeps

/-- Every fact keeps the loader's contract and leaves no obsolete hold, but for the old exclusion. -/
theorem fact_keeps_no_obsolete_hold : FactKeepsNoObsoleteHoldExcept step :=
  FactKeeps.mono (fun _ h => NoObsoleteHold.except h) fact_keeps

/-- Every run of facts ends with no obsolete hold, but for the old exclusion. -/
theorem run_keeps_no_obsolete_hold : RunKeepsNoObsoleteHoldExcept step :=
  run_of_fact fact_keeps_no_obsolete_hold

/-- info: 'Workflow.NoObsoleteHold.fact_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_keeps
/-- info: 'Workflow.NoObsoleteHold.run_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps
/-- info: 'Workflow.NoObsoleteHold.fact_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_keeps_no_obsolete_hold
/-- info: 'Workflow.NoObsoleteHold.run_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_no_obsolete_hold

end Workflow.NoObsoleteHold
