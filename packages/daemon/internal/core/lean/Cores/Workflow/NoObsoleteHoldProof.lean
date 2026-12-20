import Cores.Workflow.NoObsoleteHoldContract
import Cores.Workflow.NoObsoleteHoldSettle
import Cores.Workflow.NoObsoleteHoldHand

/-!
# No obsolete hold on open work: the guarantee with its three exclusions, proved

INFRA-6532's guarantee 5 over the workflow core (`NoObsoleteHold.lean`), as LEGION agreed it at 2026-12-17 22:45Z and
2026-12-18 01:52Z, over the fact as the runner applies it (`Fact.lean`, Main's decisions of 2026-12-18 and
2026-12-19): from every state that meets the loader's contract, every fact (its acts, its `Settle`, the engine's acts
before its `AgentAvailable`, it, and the acts of that apply's own end) leaves every task the core holds with a current
reason the spec names, and every run of such facts ends so; but for the three exclusions this branch carries
(`NoObsoleteHold.lean`, "The three exclusions on this branch"):

- `Unsettled`, until `infra-6532/settle-fixpoint` (t-g1-sf) merges. Go backing: Go's settle makes the same single
  pass (`core/workflow/settle.go:34-42` at dd2687611432).
- `ForeignRow`'s report clause, until `infra-6532/step-own-worker` merges. A gap with no Go backing: it excludes real
  Go behaviour on this base (`core/workflow/step.go:140`).
- `ForeignRow`'s pull request clause, until `infra-6532/pr-own-row` (740bea8a) merges. A gap with no Go backing: it
  excludes real Go behaviour on this base (`core/workflow/held.go:31`).

This is not the unconditional guarantee `FactKeepsNoObsoleteHold`.
-/

namespace Workflow.NoObsoleteHold

/-- Every fact keeps the loader's contract and leaves no obsolete hold, but for the three exclusions: `Unsettled` until
`infra-6532/settle-fixpoint` merges (Go backing: Go's single settle pass), and `ForeignRow`'s report clause until
`infra-6532/step-own-worker` merges and its pull request clause until `infra-6532/pr-own-row` merges (gaps with no Go
backing). -/
theorem fact_keeps_no_obsolete_hold : FactKeepsNoObsoleteHoldExcept step :=
  fact_keeps_of contract_kept settle_leaves Hand.close_act_keeps Hand.hand_on_leaves Hand.avail_act_keeps

/-- Every run of facts ends with no obsolete hold, but for the same three exclusions as `fact_keeps_no_obsolete_hold`,
each until its branch merges. -/
theorem run_keeps_no_obsolete_hold : RunKeepsNoObsoleteHoldExcept step :=
  run_of_fact fact_keeps_no_obsolete_hold

/-- info: 'Workflow.NoObsoleteHold.fact_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_keeps_no_obsolete_hold
/-- info: 'Workflow.NoObsoleteHold.run_keeps_no_obsolete_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_no_obsolete_hold

end Workflow.NoObsoleteHold
