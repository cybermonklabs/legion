import Cores.Delivery.Witnesses

/-!
# The C5 faults' shared sequence

One worker, told of and up, whose task `T1` becomes ready: the step that applies it opens the task's
deliver obligation (episode 1) and renders the task. Each planted fault of the delivery core's C5
theorems (`Cores.Delivery.Faults.*`) runs the prefix through its faulted step and refutes its theorem
at one event after it; the unchanged copy keeps the theorem at the same event.
-/

namespace Delivery.Faults.C5

open Delivery Delivery.Witness

instance (o : Core.Open) : Decidable (OpenShape o) := by unfold OpenShape; infer_instance
instance (e : Event) (c : Core.Close) : Decidable (CloseAt e c) := by unfold CloseAt; infer_instance
instance (e : Event) (m : Core.Moot) : Decidable (MootAt e m) := by unfold MootAt; infer_instance

/-- The worker told of and up. -/
def upPrefix : List Event := [factsOf 1000 worker readyFacts, upOf 1000 worker]

def readyT1 : Event := taskReadyOf 2000 "T1" worker

/-- The worker's task `T1` ready, its obligation open. -/
def oneTask : List Event := upPrefix ++ [readyT1]

def withdrawT1 : Event :=
  { (default : Event) with
    kind := EventTaskWithdrawn, «at» := 3000, withdrawn := ⟨"T1", "the plan changed", worker⟩ }

def downWorker : Event :=
  { (default : Event) with kind := EventDown, «at» := 3000, down := ⟨worker, 1, "died", false, false⟩ }

def workPointT1 : Event :=
  { (default : Event) with
    kind := EventWorkPoint, «at» := 200000, workPoint := ⟨KindDeliver, deliverSubject worker "T1", 1⟩ }

def acceptedPublish : Event :=
  { (default : Event) with kind := EventPublished, «at» := 3000, published := ⟨1, PublishAccepted⟩ }

/-- A step with its effects and next state rewritten by `g`, which reads the state and the event. -/
def rewrite (g : State → Event → State × List Effect → State × List Effect) : StepFn :=
  fun l s e => g s e (step l s e)

/-- An effect of kind `k`, numbered after the step's last. -/
def appended (r : State × List Effect) (x : Effect) : State × List Effect :=
  ({ r.1 with lastEffect := r.1.lastEffect + 1 }, r.2 ++ [{ x with id := r.1.lastEffect + 1 }])

end Delivery.Faults.C5
