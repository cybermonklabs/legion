import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: a `task_ready` of a positive entry opens nothing

The faulted step drops the Opens of a `task_ready` whose entry is positive, and the records they
owe, as if every entry were one its role was given already. At the step that makes the worker's
first entry of its role ready it refutes `delivery_task_ready_cases`: the task is taken, no
superseded task carries a record or had one opened, the agent is told of and not blocked, and the
worker has the only session, so its deliver obligation opens. The unchanged copy opens it there.
-/

namespace Delivery.Faults.OpenNothingAtEntry

open Delivery Delivery.Witness Delivery.Faults.C5

instance (ev : TaskReady) (u : Task) : Decidable (Supersedes ev u) := by unfold Supersedes; infer_instance
instance (s : State) (ev : TaskReady) : Decidable (TakenReady s ev) := by unfold TakenReady; infer_instance
instance (s : State) (ev : TaskReady) : Decidable (NoneCarried s ev) := by unfold NoneCarried; infer_instance
instance (fx : List Effect) (u : Task) : Decidable (OpenedFor fx u) := by unfold OpenedFor; infer_instance
instance (fx : List Effect) (k sub o : String) (b : Core.Bound) : Decidable (OpensOne fx k sub o b) := by
  unfold OpensOne; infer_instance

def stepF : StepFn := rewrite fun s e r =>
  if e.kind == EventTaskReady && e.taskReady.entry > 0 then
    ({ r.1 with
        owed := r.1.owed.filter fun o => !(opens r.2).any fun x =>
          x.«open».kind == o.kind && x.«open».subject == o.subject && x.«open».episode == o.episode,
        lastEpisode := s.lastEpisode },
      r.2.filter (·.kind != EffectOpen))
  else r

/-- The worker's entry 1 of its role. -/
def entryOne : TaskReady :=
  { (default : TaskReady) with task := "T1", agent := worker, run := "R1", role := "implementer", entry := 1 }

/-- The worker's entry 1 of its role ready. -/
def readyEntry : Event :=
  { (default : Event) with kind := EventTaskReady, «at» := 2000, taskReady := entryOne }

set_option maxRecDepth 100000 in
/-- At the worker's entry 1 after `upPrefix`, the faulted step meets every hypothesis of the second
case of `TaskReadyCases` but `SubjectOwn`, which holds since the worker has the only session, and opens
no deliver obligation. -/
theorem faulted_case :
    let s := runOf stepF defaults default upPrefix
    let fx := (stepF defaults s readyEntry).2
    TakenReady s entryOne ∧ NoneCarried s entryOne ∧ (s.sessOf worker).known = true ∧
      (s.sessOf worker).facts.blocked = "" ∧
      (∀ o ∈ s.owed, o.kind = KindDeliver → o.subject ≠ deliverSubject worker "T1") ∧
      (∀ x ∈ s.sessions, x.agent = worker) ∧ (∀ u ∈ s.tasks, Supersedes entryOne u → ¬ OpenedFor fx u) ∧
      ¬ OpensOne fx KindDeliver (deliverSubject worker "T1") (s.sessOf worker).facts.owner
        (if (s.sessOf worker).up then Core.DeliverBound else Core.StartBound) := by
  decide +kernel

theorem refutes : ¬ TaskReadyCases stepF := by
  intro h
  have hc := (h defaults (runOf stepF defaults default upPrefix) readyEntry
    (reach_runOf _ _ _ _ Reach.init) rfl).2.1
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8⟩ := faulted_case
  exact h8 (hc h1 h2 h3 h4 h5 (fun x hx hne => absurd (h6 x hx) hne) h7)

set_option maxRecDepth 100000 in
/-- The unchanged copy opens the task's deliver obligation, owed by the worker's owner under the
deliver bound, at the same event. -/
theorem valid :
    let s := runOf step defaults default upPrefix
    OpensOne (step defaults s readyEntry).2 KindDeliver (deliverSubject worker "T1") (s.sessOf worker).facts.owner
      (if (s.sessOf worker).up then Core.DeliverBound else Core.StartBound) := by
  decide +kernel

/-- info: 'Delivery.Faults.OpenNothingAtEntry.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.OpenNothingAtEntry.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.OpenNothingAtEntry
