import Cores.Workflow.SettleAttest

/-!
# The rejoins of an attester whose own work is on main keep its merged work (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 20:16Z: the settle's stale-join rejoin (`RejoinsIdle`, doc.go lines 654-657) takes a
task that implements nothing, passed or running with no wait, whose join went stale, also where its own work is on main
(`onMain`). Main's engine does so: `workflow/attestation.go:672-677` at 689380f4 (and 3161ca6b) reads no own pull
request in that clause, for a passed task and for one running with no wait alike, and its `rejoinAttester` (`:586-615`)
refuses only a task that implements. Before the decision the copy skipped such a task (`!onMain t`), so a tester whose
own pull request a person merged kept its pass of an input's old head, and the input was never attested
(`Faults/OnMainStaleJoinSkips.lean`, ClassifyB's state).

LEGION's decision of 2026-12-19 02:28:59Z: the 20:16Z rule covers the settle's other rejoin too, of a task that
implements nothing and waits for its attestation at a step whose work stands, where that work failed or requested
changes or its join is stale (`RejoinsWaiting`, doc.go lines 657-658). Main's engine reads no own pull request there
either (`workflow/attestation.go:719` at 6ad3bb3e). Before the decision the copy skipped such a task on main
(`!onMain t`, as #10082's `core/workflow/attest.go:984` at 1f57adef and `:1030` at 0d2156a2 do), so an attester that
failed its input before it ever passed, and whose own pull request then merged, was moved on and passed at the head
of its rejected row, "", which no finish takes (`Faults/OnMainWaitingPasses.lean`, ProgressProof's heads case).

Each rejoin runs the task's attesting step again and sends none of its merged work back: it implements nothing, and
the rejoin keeps its id, its own pull request's merge (`pullState`, `pullMergedIntoIssueBase`), the loader's fact
`passedHeadOnMain` and its passed head (`passedHead`).

- `rejoins_on_main` (`RejoinsOnMain`): over every stepping with distinct task ids, on a plan that attests and a tree
  that does not linger, each pass of the settle of the attestations (`settlePass`) rejoins each task on main in
  `RejoinsIdle` whose first attesting place is on its line: back at that place, running, waiting for its join, its
  count raised by one (the next move M5), and those five fields kept (`KeepsMergedWork`).
- `rejoins_waiting_on_main` (`RejoinsWaitingOnMain`): the same of each task on main in `RejoinsWaiting`.
- Over every step, no task on main is sent back but by these rejoins of one that implements nothing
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
ids, on a plan that attests and a tree that does not linger, each integration task on main (`ownsWork = false`) that
the stale-join rejoin takes (`RejoinsIdle`), its first attesting place on its line, is rejoined, its merged work kept,
where no task of the stepping its own pass of the settle begins with verifies (`aTaskVerifies`).
`SettleAttest.AttestRule` holds it waiting for that verifying instead. -/
def RejoinsOnMain (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j < st.s.tasks.length, onMain (st.s.tasks.getD j default) = true →
      RejoinsIdle st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      aTaskVerifies (SettleAttest.settleAt st j).s.tasks = false →
      KeepsMergedWork (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- **The rule.** Each pass of the copy's settle of the attestations rejoins each task on main that the stale-join
rejoin takes, and keeps its merged work: `settle_rule`'s rejoin, `outT = Rejoined T`. -/
theorem rejoins_on_main : RejoinsOnMain settlePass := by
  intro st hN ha hl j hj _ hR hok hv
  obtain ⟨m, -, hA⟩ := settle_rule st hN ha hl
  rw [(((hA j hj).2.1 (Or.inl hR) hok).1 hv).1]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- The rule over a settle of the attestations `pass` (LEGION 2026-12-19 02:28:59Z): from every stepping with distinct
task ids, on a plan that attests and a tree that does not linger, each integration task on main that waits for its
attestation at a step whose work stands and that the waiting rejoin takes (`RejoinsWaiting`), its first attesting
place on its line, is rejoined, its merged work kept,
where no task of the stepping its own pass begins with verifies (`aTaskVerifies`). -/
def RejoinsWaitingOnMain (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j < st.s.tasks.length, onMain (st.s.tasks.getD j default) = true →
      RejoinsWaiting st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      aTaskVerifies (SettleAttest.settleAt st j).s.tasks = false →
      KeepsMergedWork (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- **The waiting rule.** Each pass of the copy's settle of the attestations rejoins each task on main that waits for
its attestation and that the waiting rejoin takes, and keeps its merged work: `settle_rule`'s rejoin,
`outT = Rejoined T`. -/
theorem rejoins_waiting_on_main : RejoinsWaitingOnMain settlePass := by
  intro st hN ha hl j hj _ hR hok hv
  obtain ⟨m, -, hA⟩ := settle_rule st hN ha hl
  rw [(((hA j hj).2.1 (Rejoins.waiting hR) hok).1 hv).1]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

private def onMainCase (prWork waiting : Bool) : Stepping :=
  let a : Task :=
    { default with
      id := "a", state := TaskDone, passedHead := "a1",
      line := [{ default with phase := Implementing, role := Implementer, implements := true }] }
  let r : Task :=
    { default with
      id := "r", needs := ["a"], «at» := 1, joinedHead := "old",
      line := [{ default with phase := Reviewing, role := Reviewer, attests := true }],
      state := if waiting then TaskRunning else TaskPassed, wait := if waiting then WaitAttestation else "",
      pullState := PullRequestMerged, pullHead := "h2", passedHead := "h2", pullRequestWork := prWork }
  let s : State :=
    { default with
      attests := true, tasks := [a, r],
      rows := [{ default with task := "r", place := 1, role := Reviewer, completed := 1 }] }
  { s, effects := [], «at» := 100 }

/-- An idle, stale integration task on main rejoins. The existing pull-request task on main finishes without a join. -/
theorem on_main_idle_existing_pull_request :
    RejoinsIdle (onMainCase false false).s ((onMainCase false false).s.tasks.getD 1 default) ∧
    ((settlePass (onMainCase false false)).s.tasks.getD 1 default).wait = WaitJoin ∧
    ¬ RejoinsIdle (onMainCase true false).s ((onMainCase true false).s.tasks.getD 1 default) ∧
    ((settlePass (onMainCase true false)).s.tasks.getD 1 default).state = TaskDone ∧
    (settlePass (onMainCase true false)).effects.any (fun f => f.kind == EffectJoin && f.join.task == "r") = false := by
  decide +kernel

/-- A waiting integration task with a kept completion rejoins even on main. Its pull-request counterpart does not. -/
theorem on_main_waiting_existing_pull_request :
    RejoinsWaiting (onMainCase false true).s ((onMainCase false true).s.tasks.getD 1 default) ∧
    ((settlePass (onMainCase false true)).s.tasks.getD 1 default).wait = WaitJoin ∧
    ¬ RejoinsWaiting (onMainCase true true).s ((onMainCase true true).s.tasks.getD 1 default) ∧
    (settlePass (onMainCase true true)).effects.any (fun f => f.kind == EffectJoin && f.join.task == "r") = false := by
  decide +kernel

/-- info: 'Workflow.OnMainRejoin.rejoins_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoins_on_main
/--
info: 'Workflow.OnMainRejoin.rejoins_waiting_on_main' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rejoins_waiting_on_main

end OnMainRejoin

end Workflow
