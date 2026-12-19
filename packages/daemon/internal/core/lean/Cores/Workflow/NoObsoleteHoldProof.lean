import Cores.Workflow.NoObsoleteHoldContract
import Cores.Workflow.NoObsoleteHoldSettle
import Cores.Workflow.NoObsoleteHoldHand

/-!
# No obsolete hold on open work: the guarantee with its two exclusions, proved

INFRA-6532's guarantee 5 over the workflow core (`NoObsoleteHold.lean`), as LEGION agreed it at 2026-12-17 22:45Z and
2026-12-18 01:52Z, over the fact as the runner applies it (`Fact.lean`, Main's decisions of 2026-12-18 and
2026-12-19): from every state that meets the loader's contract, every fact (its acts, its `Settle`, the engine's acts
before its `AgentAvailable`, it, and the acts of that apply's own end) leaves every task the core holds with a current
reason the spec names, and every run of such facts ends so; but for the two exclusions this branch carries
(`NoObsoleteHold.lean`): `Unsettled` (the settle's single pass, until the settle repeats its pass, LEGION 2026-12-18
01:41Z) and `ForeignRow` on the events (a report of another role taken as current, a pull request event read on the
implementer's row of another role's step, until LEGION's decisions of 2026-12-18 03:02Z and 03:24Z land). This is not
the unconditional guarantee `FactKeepsNoObsoleteHold`.
-/

namespace Workflow.NoObsoleteHold

/-- Every fact keeps the loader's contract and leaves no obsolete hold, but for the two exclusions. -/
theorem fact_keeps_no_obsolete_hold : FactKeepsNoObsoleteHoldExcept step :=
  fact_keeps_of contract_kept settle_leaves Hand.close_act_keeps Hand.hand_on_leaves Hand.avail_act_keeps

/-- Every run of facts ends with no obsolete hold, but for the two exclusions. -/
theorem run_keeps_no_obsolete_hold : RunKeepsNoObsoleteHoldExcept step :=
  run_of_fact fact_keeps_no_obsolete_hold

/-- info: 'Workflow.NoObsoleteHold.fact_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_keeps_no_obsolete_hold
/-- info: 'Workflow.NoObsoleteHold.run_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_no_obsolete_hold

end Workflow.NoObsoleteHold
