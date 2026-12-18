import Cores.Workflow.MergedGate
import Cores.Workflow.Witnesses.MergedGate

/-!
# MergedGateUnloaded: a load that leaves out a task's own pull request owes the merger for a merge already made

LEGION's rule of 2026-12-17 23:11Z (INFRA-3570): the core decides each merge from that task's own pull request, which
the loader reads with every task (`PullRequestRowOfTask`). `MergedGate.merged_gate_takes_merge` therefore reads the
moving task's own pull request (`onMainByOwnPullRequest`), not the state's, which is the event task's: a move of a task
the event does not name (a settle's `settleAttestations` or `releaseHeldRetro`) would take another task's merge.

Where the load leaves a task's own pull request out, the merge already made is not seen: the gate still opens, because
the task's work is on main (`onMain`, LEGION's decisions of 2026-12-17 23:45Z and 2026-12-18 00:51Z, here by
`passedHeadOnMain`), and the move enters the merge as one not yet made, owing the merger's start. The issue's own pull
request, which the loader does load, is `m`'s and merged, so a core reading the state's pull request would take it.

`unloadedCase` is that load: `Witnesses.MergedGate`'s gate (`m` merges and waits at the gate, the read of its head
lacking `a`; `a` done) with `m`'s work on main, no pull request of its own, and the issue's pull request `m`'s, merged.
`unloaded_owes_merger` is the guarded case: `m` runs at its merge and the merger's start is owed, so no merge is taken.
`control` is the loaded case, `loadedCase` (the same with `m`'s own pull request loaded): the move takes the merge.
`refutes`: the merged gate's statement over the work on main alone (`TakesMergeOnMain`), with no reading of the task's
own pull request, is false, so that reading is a hypothesis the theorem needs, not a decoration.

On the #10082 line, where that reading is already the take's rule (`takesMergeAtMove` of the moving task's own pull
request), this fault fires no longer: its case takes the task's own merge. That line carries the same case as a
witness, `Witnesses.MergedGateUnloaded.unloaded_takes_merge` with its control; on the rebase onto it, that witness
replaces this file. That line's `Task` also carries the fields this branch adds, in its own order after
`agentHeldByChildren`: `passedHeadOnMain` (p+21), `readCompared` (p+22), `readComparedKnown` (p+23),
`pullRepo` (p+24), `pullNumber` (p+25), `retroHeldMovedBack` (p+26); the rebase takes those and drops this branch's
copies of `passedHeadOnMain`, `pullRepo` and `pullNumber`.
-/

namespace Workflow.Faults.MergedGateUnloaded

open Workflow Workflow.SettleAttest Workflow.MergedGate Workflow.Witnesses.MergedGate
  Workflow.Witnesses.OwnHeadRead

/-- `MergedAtGate` with the task's work on main alone: the task's own pull request is not read. Every other input is
`MergedAtGate`'s, the merger's free agent among them (LEGION's merger-agent rule of 2026-12-18, agreed 03:02Z), so
the only reading dropped is the task's own pull request. -/
def OnMainAtGate (x : Stepping) (j : Nat) : Prop :=
  let T := x.s.tasks.getD j default
  j < x.s.tasks.length ∧ (x.s.tasks.map (·.id)).Nodup ∧ x.s.attests = true ∧ GateRead T ∧
    T.wait = WaitAttestation ∧ T.state ≠ TaskPassed ∧ onMain T = true ∧
    (∀ u ∈ x.s.tasks, u.id ≠ T.id → inputDone u = true) ∧ x.s.closeHeld = false ∧
    (stepAt T (T.«at» + 1)).1.phase = Merging ∧
    (retroHoldOf x.s { { T with wait := "" } with «at» := T.«at» + 1 }).2 = false ∧
    (passAttested x j).2.s.runningAgentsKnown = true ∧ (passAttested x j).2.s.runningAgents = [] ∧
    (passAttested x j).2.s.agentWaiters = []

instance (x : Stepping) (j : Nat) : Decidable (OnMainAtGate x j) := by unfold OnMainAtGate; infer_instance

/-- `merged_gate_takes_merge` without the reading of the task's own pull request. -/
def TakesMergeOnMain : Prop :=
  ∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord), OnMainAtGate x j → TakesMerge x j c n w

/-- The settle's stepping at `m`'s move with `m`'s own pull request loaded. -/
def loadedCase : Stepping :=
  { s := { mergedLacking with
      runningAgentsKnown := true, runningAgents := [], agentWaiters := []
      tasks := [aTask, { mTask lackingRead PullRequestMerged false with passedHeadOnMain := true }] }
    effects := [], «at» := 100 }

/-- The same with `m`'s own pull request left out of the load, its work on main, and the issue's pull request `m`'s,
merged. -/
def unloadedCase : Stepping :=
  { s := { mergedLacking with
      runningAgentsKnown := true, runningAgents := [], agentWaiters := []
      tasks := [aTask, { mTask lackingRead "" false with
        pullHead := "", pullRepo := "", pullNumber := 0, passedHeadOnMain := true }] }
    effects := [], «at» := 100 }

/-- The load that leaves `m`'s own pull request out: the gate opens on its work on main, and the move enters the merge
as one not yet made: `m` runs at its merge and the merger's start is owed. -/
theorem unloaded_owes_merger :
    OnMainAtGate unloadedCase 1 ∧ onMainByOwnPullRequest (unloadedCase.s.tasks.getD 1 default) = false ∧
    unloadedCase.s.pullRequest.state = PullRequestMerged ∧ unloadedCase.s.pullRequest.task = "m" ∧
    ((moveOn unloadedCase 1 default default default).s.tasks.getD 1 default).state = TaskRunning ∧
    ((moveOn unloadedCase 1 default default default).s.tasks.getD 1 default).«at» = 2 ∧
    ((moveOn unloadedCase 1 default default default).effects.any fun f =>
      f.kind == EffectOweTask && f.owe.task == "m" && f.owe.role == Merger) = true ∧
    ¬ TakesMerge unloadedCase 1 default default default := by
  decide +kernel

/-- The control, the task's own pull request loaded: the same gate; the move takes the merge. -/
theorem control :
    OnMainAtGate loadedCase 1 ∧ MergedAtGate loadedCase 1 ∧ TakesMerge loadedCase 1 default default default := by
  decide +kernel

/-- The merged gate's statement over the work on main alone is false: `unloadedCase` meets every other hypothesis, and
its move owes the merger instead of taking the merge. -/
theorem refutes : ¬ TakesMergeOnMain := by
  intro h
  obtain ⟨hcase, -, -, -, -, -, -, hnot⟩ := unloaded_owes_merger
  exact hnot (h unloadedCase 1 default default default hcase)

/-- info: 'Workflow.Faults.MergedGateUnloaded.unloaded_owes_merger' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unloaded_owes_merger
/-- info: 'Workflow.Faults.MergedGateUnloaded.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergedGateUnloaded.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergedGateUnloaded
