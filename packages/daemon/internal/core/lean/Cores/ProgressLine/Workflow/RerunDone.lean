import Cores.ProgressLine.Workflow.SettleStill
import Cores.ProgressLine.Workflow.SettleWaits
import Cores.ProgressLine.Workflow.SettleKeeps

namespace ProgressLine
open _root_.Workflow

/-!
# The rerun of the done attesters, the first step of each pass of the settle (INFRA-6532, #10082)

LEGION decided at 2026-12-18 08:34Z that the stale-evidence rerun covers done attesters, and at 15:08Z (a) that it runs
only while the issue is in the workflow and no task of it is verifying, and (b) that it runs before the pass reads any
gate. The copy runs it as `rerunDone`, first in every pass (`settlePassDone`, `Step.lean`).

- `rerunDone_tasks`: the rerun rejoins exactly the tasks `rerunsDone` takes on its input, each in place, and changes
  nothing else of the state but the owed starts and the effects.
- `rerunsDone_guard`: `rerunsDone` takes no task where the issue is out of the workflow or a task of it verifies.
- `rerunDone_clear`: after the rerun no task is one it takes; `rerunDone_idem`: a second rerun changes nothing.
- `rerunDone_keeps_done`: the rerun keeps each done task, but one `rerunsDone` takes, under guard (a).
- `rerunDone_rejoined`: a task the rerun takes is running and waits for its join; `passDone_keeps_join`: every later
  pass keeps a task that runs and waits for its join, so no pass of the same settle takes it again.
- `still_clear`: a pass that moves no task, from a state where the rerun takes no task, leaves a state where it takes
  none: the finish makes done only a task it covers, whose evidence is then not stale, and a rejoin makes no join
  ready. `SettleFixpoint.settle_bound` reads it.
-/

namespace Workflow

namespace RerunDone

open SettleFrame SettleAttest RejoinMono SettleStill SettleWaits SettleRepeat

set_option linter.unusedSimpArgs false

/-! ## What `rerunsDone` reads -/

theorem rerunsDone_iff (s : State) (t : Task) :
    rerunsDone s t = true ↔ t.state = TaskDone ∧ implements t = false ∧
      (joinInputs s.tasks t).2 = true ∧ (stepAt t (firstAttesting t)).2 = true ∧ ownEvidenceStale s t = true ∧
      s.outOfWorkflow = false ∧ s.tasks.any (fun u => u.state == TaskVerifying) = false := by sorry

/-- **Guard (a)**: the rerun takes no task where the issue is out of the workflow or a task of it verifies. -/
theorem rerunsDone_guard {s : State} {t : Task} (h : rerunsDone s t = true) :
    s.outOfWorkflow = false ∧ ∀ u ∈ s.tasks, u.state ≠ TaskVerifying := by sorry

theorem rejoined_verifying (t : Task) : (Rejoined t).state ≠ TaskVerifying := by sorry

theorem any_verifying_rej {a b : List Task} (h : RejoinLe a b)
    (hb : b.any (fun u => u.state == TaskVerifying) = true) : a.any (fun u => u.state == TaskVerifying) = true := by sorry

/-- A rejoin that keeps every verifying task makes no task one the rerun takes: it makes no join ready and keeps every
stale read. -/
theorem rerunsDone_rej {sa sb : State} (h : Rej sa sb) (ho : sb.outOfWorkflow = sa.outOfWorkflow)
    (hv : sa.tasks.any (fun u => u.state == TaskVerifying) = true →
      sb.tasks.any (fun u => u.state == TaskVerifying) = true) (t : Task)
    (hb : rerunsDone sb t = true) : rerunsDone sa t = true := by sorry

/-! ## What the rerun does -/

/-- The task `t` after the rerun that reads `s0`: rejoined where `rerunsDone` takes it, else as it was. -/
def rerunOf (s0 : State) (t : Task) : Task := if rerunsDone s0 t = true then Rejoined t else t

theorem rerunOf_id (s0 : State) (t : Task) : (rerunOf s0 t).id = t.id := by sorry

theorem map_rerunOf_id (s0 : State) (l : List Task) : (l.map (rerunOf s0)).map (·.id) = l.map (·.id) := by sorry

/-- The fold of the rerun: each task `rerunsDone` takes on `s0` rejoined in place, its join asked, the state else kept
but its owed starts and last effect. -/
theorem rerun_fold (s0 : State) (e0 : List Effect) (hN : (s0.tasks.map (·.id)).Nodup) :
    ∀ (rest pre : List Task) (x : Stepping), pre ++ rest = s0.tasks →
      x.s.tasks = pre.map (rerunOf s0) ++ rest →
      x.s = { s0 with tasks := x.s.tasks, owed := x.s.owed, lastEffect := x.s.lastEffect } →
      (∃ m, x.effects = e0 ++ m ∧ ∀ t ∈ pre, rerunsDone s0 t = true → AsksJoin t m) →
      (rest.foldl (rerunStep s0) x).s.tasks = s0.tasks.map (rerunOf s0) ∧
      (rest.foldl (rerunStep s0) x).s =
        { s0 with tasks := (rest.foldl (rerunStep s0) x).s.tasks, owed := (rest.foldl (rerunStep s0) x).s.owed,
                  lastEffect := (rest.foldl (rerunStep s0) x).s.lastEffect } ∧
      ∃ m, (rest.foldl (rerunStep s0) x).effects = e0 ++ m ∧
        ∀ t ∈ s0.tasks, rerunsDone s0 t = true → AsksJoin t m
  := by sorry

/-- **What the rerun does.** On a plan that attests and a tree that does not linger, the rerun rejoins in place
exactly the tasks `rerunsDone` takes on its input, asks each one's join, and keeps the rest of the state but its owed
starts and last effect. -/
theorem rerunDone_tasks (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hg : ¬ (st.s.attests = false ∨ st.s.lingers = true)) :
    (rerunDone st).s.tasks = st.s.tasks.map (rerunOf st.s) ∧
      (rerunDone st).s = { st.s with tasks := (rerunDone st).s.tasks, owed := (rerunDone st).s.owed,
                                     lastEffect := (rerunDone st).s.lastEffect } ∧
      ∃ m, (rerunDone st).effects = st.effects ++ m ∧ ∀ t ∈ st.s.tasks, rerunsDone st.s t = true → AsksJoin t m := by sorry

/-- The rerun of the done attesters from `st` to `R`, the first step of each pass of the settle (LEGION 2026-12-18
08:34Z and 15:08Z): on a plan that does not attest, or a tree that lingers, nothing; else each task `rerunsDone` takes on
`st` (done, implementing nothing, not on main, its join ready, its first attesting place on its line, its own evidence
stale, its issue in the workflow and no task of it verifying) rejoined in place, its join asked, and the rest of the
state kept but the owed starts and the last effect. The copy's `rerunDone` is this rerun. -/
def DoneRerun (st R : Stepping) : Prop :=
  R = rerunDone st ∧ ((st.s.attests = false ∨ st.s.lingers = true) → R = st) ∧
  ((st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    R.s.tasks = st.s.tasks.map (rerunOf st.s) ∧
    R.s = { st.s with tasks := R.s.tasks, owed := R.s.owed, lastEffect := R.s.lastEffect } ∧
    ∃ m, R.effects = st.effects ++ m ∧ ∀ t ∈ st.s.tasks, rerunsDone st.s t = true → AsksJoin t m)

/-- The copy's rerun meets `DoneRerun`. -/
theorem copy_rerun (st : Stepping) : DoneRerun st (rerunDone st) := by sorry

theorem rerunOf_cases (s0 : State) (t : Task) :
    rerunOf s0 t = t ∧ rerunsDone s0 t = false ∨ rerunOf s0 t = Rejoined t ∧ rerunsDone s0 t = true := by sorry

/-- The rerun is a rejoin, as the attestation readers read it. -/
theorem rerunDone_rej (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Rej st.s (rerunDone st).s := by sorry

theorem rerunDone_outOfWorkflow (st : Stepping) : (rerunDone st).s.outOfWorkflow = st.s.outOfWorkflow := by sorry

theorem rerunDone_lingers (st : Stepping) : (rerunDone st).s.lingers = st.s.lingers := by sorry

theorem rerunDone_ids (st : Stepping) : (rerunDone st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by sorry

theorem rerunDone_attests (st : Stepping) : (rerunDone st).s.attests = st.s.attests := by sorry

/-- Each task of the rerun's output is its input's at its index, or that task rejoined where `rerunsDone` took it. -/
theorem rerunDone_task (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat) :
    (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (rerunsDone st.s (st.s.tasks.getD j default) = true ∧ (st.s.attests = true ∧ st.s.lingers = false) ∧
        (rerunDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)) := by sorry

/-- **Done stays done across the rerun, but under guard (a).** The rerun keeps each done task, but one `rerunsDone`
takes on its input: done, implementing nothing, not on main, its join ready and its evidence stale, its issue in the
workflow and no task of it verifying. -/
theorem rerunDone_keeps_done (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat) :
    (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default ∨
      (rerunsDone st.s (st.s.tasks.getD j default) = true ∧ st.s.outOfWorkflow = false ∧
        (∀ u ∈ st.s.tasks, u.state ≠ TaskVerifying) ∧
        (rerunDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default)) := by sorry

/-- A task the rerun takes runs and waits for its join. -/
theorem rerunDone_rejoined (t : Task) : (Rejoined t).state = TaskRunning ∧ (Rejoined t).wait = WaitJoin := by sorry

theorem rejoined_rerunsDone (s : State) (t : Task) : rerunsDone s (Rejoined t) = false := by sorry

theorem rerunsDone_default (s : State) : rerunsDone s default = false := by sorry

theorem rerunOf_verifying {s0 : State} (hv : s0.tasks.any (fun u => u.state == TaskVerifying) = true) (t : Task) :
    rerunOf s0 t = t := by sorry

theorem getD_beyond {l : List Task} {j : Nat} (h : l.length ≤ j) : l.getD j default = default := by sorry

/-- **After the rerun no task is one it takes.** -/
theorem rerunDone_clear (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hg : ¬ (st.s.attests = false ∨ st.s.lingers = true)) :
    ∀ j, rerunsDone (rerunDone st).s ((rerunDone st).s.tasks.getD j default) = false := by sorry

/-- Where the rerun takes no task, it changes nothing. -/
theorem rerunDone_fixed (st : Stepping) (h : ∀ u ∈ st.s.tasks, rerunsDone st.s u = false) : rerunDone st = st := by sorry

theorem all_of_getD {l : List Task} {P : Task → Prop} (h : ∀ j, P (l.getD j default)) : ∀ u ∈ l, P u := by sorry

/-- A second rerun with nothing between changes nothing. -/
theorem rerunDone_idem (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    rerunDone (rerunDone st) = rerunDone st := by sorry

/-- One step of the settle's loop keeps `Inv` and each task that runs and waits for its join. -/
theorem joins_body (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (n : Nat)
    (hn : n < (finishAttested st).s.tasks.length) (x : Stepping)
    (hx : Inv st (finishAttested st).s.tasks n x ∧ Joins st x) :
    ∃ y, settleBody (finishAttested st).s ((finishAttested st).s.tasks.getD n default) x = ForInStep.yield y ∧
      (Inv st (finishAttested st).s.tasks (n + 1) y ∧ Joins st y) := by sorry

/-- Each stepping the settle's loop holds when it reaches a task (`settleAt`) keeps each task that runs and waits for
its join. -/
theorem joins_settleAt (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ n, n ≤ (finishAttested st).s.tasks.length →
      Inv st (finishAttested st).s.tasks n (settleAt st n) ∧ Joins st (settleAt st n)
  := by sorry

/-! ## A rerun task stays rerun for the rest of the settle -/

/-- The rerun keeps each task that runs and waits for its join: it takes only done tasks. -/
theorem joins_rerun (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Joins st (rerunDone st) := by sorry

theorem joins_passDone (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Joins st (settlePassDone st) := by sorry

theorem passDone_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ((settlePassDone st).s.tasks.map (·.id)).Nodup := by sorry

theorem joins_passes : ∀ (k : Nat) (y : Stepping), (y.s.tasks.map (·.id)).Nodup → Joins y (passes k y)
  := by sorry

/-- **A task the rerun takes stays rerun for the rest of the settle.** It runs and waits for its join
(`rerunDone_rejoined`), and every later pass keeps such a task as it is, so no later pass takes it again: `rerunsDone`
takes only done tasks. -/
theorem rerun_stays (y : Stepping) (hN : (y.s.tasks.map (·.id)).Nodup) (j : Nat)
    (hs : (y.s.tasks.getD j default).state = TaskRunning) (hw : (y.s.tasks.getD j default).wait = WaitJoin) :
    ∀ k, (passes k y).s.tasks.getD j default = y.s.tasks.getD j default ∧
      rerunsDone (passes k y).s ((passes k y).s.tasks.getD j default) = false := by sorry

/-! ## A pass that moves no task leaves no task the rerun takes -/

theorem verifying_ne_passed : TaskVerifying ≠ TaskPassed := by sorry

/-- **A still pass makes no task one the rerun takes.** From a state where the rerun takes no task, a pass that moves
no task leaves a state where it takes none: a task the finish makes done is covered, so its evidence is not stale; a
rejoin makes no join ready; the rest is the input's. -/
theorem still_clear (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) (hc : ∀ u ∈ x.s.tasks, rerunsDone x.s u = false) :
    ∀ u ∈ (settlePass x).s.tasks, rerunsDone (settlePass x).s u = false := by sorry

end RerunDone


end Workflow

end ProgressLine
