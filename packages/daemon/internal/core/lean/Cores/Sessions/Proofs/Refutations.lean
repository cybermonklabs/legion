import Cores.Sessions.Properties

/-!
# Statements the copy's `step` refutes

`eligible` takes a want of reason `controller` as eligible whatever the agent's issue, so a worker of
an issue in backlog that holds such a want is started: the third clause of `SlotHoldersJustified`
fails on the two events below.
-/

namespace Sessions.Refutations

def l : Limits := {
  registerBound := 360000, readyBound := 360000, stopBound := 10000,
  launchFailureLimit := 3, launchWindow := 3600000, launchBackoff := 2000, launchBackoffDoublings := 5,
  launchBackoffMax := 64000, drainBound := 1800000, opRetryFirst := 60000, opRetryMax := 600000,
  rateBurst := 1, rateExemptAfter := 600000 }

/-- Issue `I` enters the backlog. -/
def backlogIssue : List Event := [{ kind := EventIssueFacts, «at» := 1, issueFacts := { issue := "I", status := Backlog } }]

/-- A worker of `I` whose one want is of reason `controller`. -/
def controllerWant : Event := {
  kind := EventDesired, «at» := 1,
  desired := { agent := "w", issue := "I", noPlugin := true, wants := [{ reason := ReasonController }] } }

theorem backlog_start :
    ((step l (runState step l {} backlogIssue) controllerWant).2.filter (·.kind == EffectStartSession)).map
      (·.startSession.issue) = ["I"] := by
  decide +kernel

theorem slot_holders_justified_false : ¬ SlotHoldersJustified step := by
  intro h
  have h3 := (h l _ controllerWant (reach_of_events step l backlogIssue)).2.2
  revert h3
  decide +kernel

end Sessions.Refutations
