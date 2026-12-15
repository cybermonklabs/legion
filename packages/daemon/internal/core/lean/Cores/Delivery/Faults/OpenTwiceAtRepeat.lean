import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: a repeated `task_ready` opens its task's obligation again

The faulted step, at a `task_ready` of a task the agent holds already, opens the next episode of
that task's deliver obligation and owes it, so a repeated event opens twice. At the repeat of `T1`
it refutes `delivery_task_ready_cases`: the event is ignored, so its step is a `tick`'s. The
unchanged copy's step there is the `tick`'s.
-/

namespace Delivery.Faults.OpenTwiceAtRepeat

open Delivery Delivery.Witness Delivery.Faults.C5

instance (s : State) (ev : TaskReady) : Decidable (IgnoredReady s ev) := by unfold IgnoredReady; infer_instance

def stepF : StepFn := rewrite fun s e r =>
  if e.kind == EventTaskReady &&
      s.tasks.any (fun u => u.agent == e.taskReady.agent && u.id == e.taskReady.task) then
    let subject := deliverSubject e.taskReady.agent e.taskReady.task
    let ep := r.1.lastEpisode + 1
    let r := appended r (openEffect
      ⟨KindDeliver, subject, ep, (s.sessOf e.taskReady.agent).facts.owner, Core.DeliverBound, 0⟩)
    ({ r.1 with lastEpisode := ep, owed := insertBy owedLt ⟨KindDeliver, subject, ep, subject⟩ r.1.owed }, r.2)
  else r

/-- The first clause of `TaskReadyCases` at one state and event. -/
def IgnoredClause (f : StepFn) (l : Limits) (s : State) (e : Event) : Prop :=
  IgnoredReady s e.taskReady → f l s e = f l s (tickAt e.«at»)

set_option maxRecDepth 100000 in
theorem refutes : ¬ TaskReadyCases stepF := by
  intro h
  have : IgnoredClause stepF defaults (runOf stepF defaults default oneTask) readyT1 :=
    (h defaults _ readyT1 (reach_runOf _ _ _ _ Reach.init) rfl).1
  revert this
  unfold IgnoredClause
  decide +kernel

set_option maxRecDepth 100000 in
/-- The unchanged copy's step at the repeat of `T1` is the step of a `tick` at its time. -/
theorem valid :
    let s := runOf step defaults default oneTask
    step defaults s readyT1 = step defaults s (tickAt readyT1.«at») := by
  decide +kernel

/-- info: 'Delivery.Faults.OpenTwiceAtRepeat.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.OpenTwiceAtRepeat.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.OpenTwiceAtRepeat
