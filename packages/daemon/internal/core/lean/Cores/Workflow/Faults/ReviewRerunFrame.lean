import Cores.Workflow.Rows.RerunFrame

/-!
# Review of rule 4: outside `returnWork`, nothing states that a start is not fresh or that a count is kept

Rule 4's "once each per place" rests on the count rising by one per run again and on no other event writing it,
and a fresh agent belongs only to a run again at the limit. Outside `returnWork` the rule-4 statements read one
count (`moveOn_resets`, `returnInput_resets`) and the fresh mark of the starts an agent wait hands on
(`waitAgent_keeps_fresh`, `agentAvailable_keeps_fresh`). Two wrong functions meet them:

- `freshNext`, a `moveOn` that marks the next place's start fresh: a fresh agent where nothing ran again
  (`freshNext_control`). It meets `MoveOnResets`, `moveOn_resets` over any function shaped as `moveOn`.
- `dropsReruns`, an `agentAvailable` that writes every task's count back to 0 (as a path that rebuilds a task and
  forgets the field would): it meets `KeepsFresh`, `agentAvailable_keeps_fresh` over any function shaped as
  `agentAvailable`, and a task four runs again in, at the limit 5, gets no fresh agent on its next run again
  (`dropsReruns_control`).

`Rows/RerunFrame.lean` states the frame over the whole step (`RerunFrame`), and both wrong functions break it:
`freshNextStep` answers a pass with `freshNext` (`not_frame_freshNext`), and `dropsStep` answers an
`agent_available` with `dropsReruns` (`not_frame_dropsReruns`). The copy's `step` meets it (`rerun_frame`, the
control), and on the same states and events it marks no start fresh and keeps the count (`copy_control`).

(`moveOn`'s frame of the other tasks is `SettleFrame.moveOn_frame`, outside rule 4, in `ProofsSettle`, which does not
build at 8dde7084: its import `ProofsBase` fails on `TaskStopped` and `EffectStop`.)
-/

namespace Workflow.Faults.ReviewRerunFrame

open Workflow Workflow.Rows Workflow.Rows.Rerun Workflow.Rows.Fixtures
open Workflow.Rows.RerunFrame (RerunFrame rerun_frame)

/-- A function shaped as `moveOn`. -/
abbrev MoveFn := Stepping → Nat → Handoff → Notice → StepRecord → Stepping

/-- `moveOn_resets`, over any function shaped as `moveOn`. -/
def MoveOnResets (mv : MoveFn) : Prop :=
  ∀ st ti c ended worked, ((mv st ti c ended worked).s.tasks.getD ti default).reruns = 0

theorem copy_resets : MoveOnResets moveOn := fun st ti c ended worked => moveOn_resets st ti c ended worked

/-- `moveOn`, then the last start of the task from the effects it added on marked fresh. -/
def freshNext (st : Stepping) (ti : Nat) (c : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
  { moveOn st ti c ended worked with
    effects := (oweFreshFrom (moveOn st ti c ended worked).effects st.effects.length
      (st.s.tasks.getD ti default).id).1 }

theorem freshNext_resets : MoveOnResets freshNext := fun st ti c ended worked => moveOn_resets st ti c ended worked

/-- Task `a` at the outliner before the implementer, no run again counted. -/
def passing : Stepping := { s := planState [outliner, implementer] 0 5, effects := [], «at» := 200 }

/-- The control: the pass moves `a` to the implementer; the copy owes its start not fresh, `freshNext` fresh. -/
theorem freshNext_control :
    ((moveOn passing 0 default default default).s.tasks.getD 0 default).«at» = 2 ∧
    (moveOn passing 0 default default default).effects.countP (staleStart "a") = 1 ∧
    (moveOn passing 0 default default default).effects.countP (freshStart "a") = 0 ∧
    ((freshNext passing 0 default default default).s.tasks.getD 0 default).«at» = 2 ∧
    (freshNext passing 0 default default default).effects.countP (freshStart "a") = 1 := by
  decide

/-- A function shaped as `agentAvailable`. -/
abbrev AvailFn := State → Core.Time → Int64 → Option WorkPoint → State × List Effect

/-- `agentAvailable_keeps_fresh`, over any function shaped as `agentAvailable`. -/
def KeepsFresh (aa : AvailFn) : Prop :=
  ∀ s at_ g point, ∀ e ∈ (aa s at_ g point).2, e.kind = EffectOweTask →
    ∃ w ∈ s.agentWaiters, w.task = e.owe.task ∧ e.owe.fresh = w.start.fresh

theorem copy_keeps : KeepsFresh agentAvailable := agentAvailable_keeps_fresh

/-- `agentAvailable`, then every task's count of runs again 0. -/
def dropsReruns (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) : State × List Effect :=
  ({ (agentAvailable s at_ g point).1 with
     tasks := (agentAvailable s at_ g point).1.tasks.map fun (t : Task) => { t with reruns := 0 } },
   (agentAvailable s at_ g point).2)

theorem dropsReruns_keeps : KeepsFresh dropsReruns := agentAvailable_keeps_fresh

/-- Task `a` at the outliner with four runs again counted toward the limit 5. -/
def fourIn : State := planState [outliner, implementer] 4 5

/-- The step that follows an `agent_available` at generation 3: `a`'s outliner fails. -/
def failsAfter (s : State) : Stepping := { s, effects := [], «at» := 201 }

/-- The control: after the `agent_available`, the copy keeps `a`'s count 4 and its next run again reaches the
limit 5 and starts fresh; after `dropsReruns` the count is 0, the next run again counts 1 and starts no fresh
agent. -/
theorem dropsReruns_control :
    ((agentAvailable fourIn 200 3 none).1.tasks.getD 0 default).reruns = 4 ∧
    ((dropsReruns fourIn 200 3 none).1.tasks.getD 0 default).reruns = 0 ∧
    (returnWork (failsAfter (agentAvailable fourIn 200 3 none).1) 0 0 default "" false default default).effects.countP
      (freshStart "a") = 1 ∧
    (returnWork (failsAfter (dropsReruns fourIn 200 3 none).1) 0 0 default "" false default default).effects.countP
      (freshStart "a") = 0 := by
  decide

/-! ## The frame over the whole step -/

/-- A step that answers a pass with `freshNext` in place of the move on: the report's task moves on and its next
start is marked fresh. -/
def freshNextStep (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport && e.report.verdict == VerdictPass then
    let st := freshNext { s, effects := [], «at» := e.«at» } (taskIndex s.tasks (scopeTask s e.report)).1
      default default default
    (st.s, st.effects)
  else step s e

/-- A step that answers an `agent_available` with `dropsReruns`. -/
def dropsStep (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAgentAvailable then dropsReruns s e.«at» e.agentGeneration none else step s e

/-- An `agent_available` at generation 3. -/
def available : Event := { (default : Event) with kind := EventAgentAvailable, «at» := 200, agentGeneration := 3 }

/-- On the outliner's pass of `a`, `freshNextStep` emits a fresh start of `a` at the implementer, which no case of
`FreshCause` names: the pass fails no step, and the event is neither an `agent_available` nor an `await_agent`. -/
theorem not_frame_freshNext : ¬ RerunFrame freshNextStep := by
  intro h
  have hf := (h (planState [outliner, implementer] 0 5) passes (by decide)).2.2
  revert hf
  decide

/-- info: 'Workflow.Faults.ReviewRerunFrame.not_frame_freshNext' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_frame_freshNext

/-- On an `agent_available`, `dropsStep` writes `a`'s count 4 to 0, which no case of `CountKept` allows: an
`agent_available` fails no step and takes no task off its place. -/
theorem not_frame_dropsReruns : ¬ RerunFrame dropsStep := by
  intro h
  have hc := (h fourIn available (by decide)).2.1 0 (by decide)
  revert hc
  decide

/-- info: 'Workflow.Faults.ReviewRerunFrame.not_frame_dropsReruns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_frame_dropsReruns

/-- The control: the copy's step meets the frame, and on the same states and events it marks no start of `a`
fresh after the pass and keeps `a`'s count 4 after the `agent_available`. -/
theorem copy_control : RerunFrame step ∧
    (step (planState [outliner, implementer] 0 5) passes).2.countP (freshStart "a") = 0 ∧
    ((step fourIn available).1.tasks.getD 0 default).reruns = 4 :=
  ⟨rerun_frame, by decide, by decide⟩

/-- info: 'Workflow.Faults.ReviewRerunFrame.copy_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_control

end Workflow.Faults.ReviewRerunFrame
