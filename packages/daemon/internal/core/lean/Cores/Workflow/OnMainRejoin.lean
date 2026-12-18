import Cores.Workflow.SettleAttest

/-!
# The stale-join rejoin of an attester whose own work is on main keeps its merged work (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 20:16Z: the settle's stale-join rejoin (`RejoinsIdle`, doc.go lines 654-657) takes a
task that implements nothing, passed or running with no wait, whose join went stale, also where its own work is on main
(`onMain`). Main's engine does so: `workflow/attestation.go:672-677` at 689380f4 (and 3161ca6b) reads no own pull
request in that clause, for a passed task and for one running with no wait alike, and its `rejoinAttester` (`:586-615`)
refuses only a task that implements. Before the decision the copy skipped such a task (`!onMain t`), so a tester whose
own pull request a person merged kept its pass of an input's old head, and the input was never attested
(`Faults/OnMainStaleJoinSkips.lean`, ClassifyB's state).

The rejoin runs the task's attesting step again and sends none of its merged work back: it implements nothing, and the
rejoin keeps its id, its own pull request's merge (`pullState`, `pullMergedIntoIssueBase`), the loader's fact
`passedHeadOnMain` and its passed head (`passedHead`).

- `rejoins_on_main` (`RejoinsOnMain`): over every stepping with distinct task ids, on a plan that attests and a tree
  that does not linger, the settle of the attestations rejoins each task on main in `RejoinsIdle` whose first attesting
  place is on its line: back at that place, running, waiting for its join, its count raised by one (the next move M5),
  and those five fields kept (`KeepsMergedWork`).
- Over every step, no task on main is sent back but by this rejoin of one that implements nothing
  (`MergedNeverBack.lean`, `step_merged_never_back`), and over every run but by such rejoins (`run_merged_never_back`).
-/

namespace Workflow

namespace OnMainRejoin

open SettleAttest

/-- `T'`, the settle's output of the input's task `T`: `T` rejoined (back at its first attesting place, running, waiting
for its join, its count raised by one), its merged work kept: its id, its own pull request's merge, `passedHeadOnMain`
and its passed head. -/
def KeepsMergedWork (T T' : Task) : Prop :=
  T'.id = T.id ∧ T'.pullState = T.pullState ∧ T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase ∧
    T'.passedHeadOnMain = T.passedHeadOnMain ∧ T'.passedHead = T.passedHead ∧
    T'.«at» = firstAttesting T ∧ T'.state = TaskRunning ∧ T'.wait = WaitJoin ∧ T'.pass = T.pass + 1

instance (T T' : Task) : Decidable (KeepsMergedWork T T') := by unfold KeepsMergedWork; infer_instance

/-- The rule over a settle of the attestations `pass` (LEGION 2026-12-18 20:16Z): from every stepping with distinct task
ids, on a plan that attests and a tree that does not linger, each task on main that the stale-join rejoin takes
(`RejoinsIdle`), its first attesting place on its line, is rejoined, its merged work kept. -/
def RejoinsOnMain (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j < st.s.tasks.length, onMain (st.s.tasks.getD j default) = true →
      RejoinsIdle st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      KeepsMergedWork (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- **The rule.** The copy's settle of the attestations rejoins each task on main that the stale-join rejoin takes,
and keeps its merged work: `settle_rule`'s rejoin, `outT = Rejoined T`. -/
theorem rejoins_on_main : RejoinsOnMain settleAttestations := by
  intro st hN ha hl j hj _ hR hok
  obtain ⟨m, -, hA⟩ := settle_rule st hN ha hl
  rw [((hA j hj).2.1 (Or.inl hR) hok).1]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- info: 'Workflow.OnMainRejoin.rejoins_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoins_on_main

end OnMainRejoin

end Workflow
