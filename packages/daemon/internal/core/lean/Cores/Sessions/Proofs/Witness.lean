import Cores.Sessions.Properties

/-!
# A run that reaches the restoring park of an issue in backlog

A park restoring the issue's pod after a re-admission keeps that admission as its own when the issue
moves to backlog again; its `then` is a park, which gives the allocation back. The run below reaches
that state, which only the last disjunct of `backlogSlotJustified` admits.
-/

namespace Sessions.Witness

def l : Limits := {
  registerBound := 360000, readyBound := 360000, stopBound := 10000,
  launchFailureLimit := 3, launchWindow := 3600000, launchBackoff := 2000, launchBackoffDoublings := 5,
  launchBackoffMax := 64000, drainBound := 1800000, opRetryFirst := 60000, opRetryMax := 600000,
  rateBurst := 1, rateExemptAfter := 600000 }

/-- Issue `I` is admitted, parked, saved and released, back in the workflow, and admitted again: its
park restores the pod. -/
def restoring : List Event := [
  { kind := EventIssueFacts, «at» := 1, issueFacts := { issue := "I", status := Workflow, pod := "p" } },
  { kind := EventAdmitted, «at» := 1, admitted := { issue := "I", admission := 1 } },
  { kind := EventIssueFacts, «at» := 2, issueFacts := { issue := "I", status := Backlog, pod := "p" } },
  { kind := EventSaved, «at» := 3, saved := { effect := 1, ok := true } },
  { kind := EventReleased, «at» := 4, released := { effect := 2, outcome := ReleaseReleased } },
  { kind := EventIssueFacts, «at» := 5, issueFacts := { issue := "I", status := Workflow, pod := "p" } },
  { kind := EventAdmitted, «at» := 6, admitted := { issue := "I", admission := 2 } }]

/-- `I` moves to backlog while its park restores. -/
def toBacklog : Event := { kind := EventIssueFacts, «at» := 7, issueFacts := { issue := "I", status := Backlog, pod := "p" } }

theorem restoring_keeps_admission :
    ((step l (runState step l {} restoring) toBacklog).1.issues.map fun i =>
      (i.status, i.admission, i.op.kind, i.op.phase, i.op.admission, i.op.then)) =
      [(Backlog, 0, OpPark, PhaseRestoring, 2, OpPark)] := by
  decide +kernel

/-- Only the `then` disjunct admits the kept allocation. -/
theorem only_then_admits :
    ((step l (runState step l {} restoring) toBacklog).1.issues.all fun i =>
      i.op.admission != 0 && i.op.phase != PhaseReleased && !keptPhases.contains i.op.phase) = true := by
  decide +kernel

theorem restoring_justified :
    ∀ i ∈ (step l (runState step l {} restoring) toBacklog).1.issues, i.status = Backlog →
      backlogSlotJustified i = true := by
  decide +kernel

end Sessions.Witness
