import Cores.Delivery.C5Triggers
import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: a ready task owes nothing until it is sent

The faulted step opens no deliver obligation at a `task_ready`: the rule where a task was owed only
once a send went out, so a task that never went had no deadline. At the step that makes `T1` ready
it refutes `delivery_opens_at_trigger`; the unchanged copy opens the task's obligation first there.
-/

namespace Delivery.Faults.OpenNoTaskReady

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : StepFn := rewrite fun _ e r =>
  if e.kind == EventTaskReady then
    ({ r.1 with owed := r.1.owed.filter (·.kind != KindDeliver), lastEpisode := r.1.lastEpisode - 1 },
      r.2.filter (·.kind != EffectOpen))
  else r

/-- The first clause of `OpensAtTrigger` at one state and event. -/
def TaskClause (f : StepFn) (l : Limits) (s : State) (e : Event) : Prop :=
  e.kind = EventTaskReady → (∀ u ∈ s.tasks, u.agent ≠ e.taskReady.agent) →
    (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject e.taskReady.agent e.taskReady.task) →
    (s.sessOf e.taskReady.agent).known = true → (s.sessOf e.taskReady.agent).facts.blocked = "" →
    (s.sessOf e.taskReady.agent).facts.waiting = false → e.taskReady.entry ≤ 0 →
    ((opens (f l s e).2).head?).map (·.«open») = some
      ⟨KindDeliver, deliverSubject e.taskReady.agent e.taskReady.task, s.lastEpisode + 1,
        (s.sessOf e.taskReady.agent).facts.owner,
        if (s.sessOf e.taskReady.agent).up then Core.DeliverBound else Core.StartBound, 0⟩

set_option maxRecDepth 100000 in
theorem refutes : ¬ OpensAtTrigger stepF := by
  intro h
  have : TaskClause stepF defaults (runOf stepF defaults default upPrefix) readyT1 :=
    (h defaults (runOf stepF defaults default upPrefix) readyT1 (reach_runOf _ _ _ _ Reach.init)).1
  revert this
  unfold TaskClause
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid : TaskClause step defaults (runOf step defaults default upPrefix) readyT1 := by
  unfold TaskClause
  decide +kernel

/-- info: 'Delivery.Faults.OpenNoTaskReady.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.OpenNoTaskReady.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.OpenNoTaskReady
