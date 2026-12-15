import Cores.Sessions.Faults.Common

/-!
# Acceptance: a step that opens no withdrawn wait again at the resume breaks `c5_waits`

R7: "The return to `todo` or the resume creates them again as new episodes." At 5139013039e7
`C5Waits` asked for exactly one `Open` only at a `wait_declared`; at a return to the workflow or a
resume it only shaped whatever `Open` came. `noReopen` is the copy's step that treats each return to
the workflow and each resume as a tick: it opens no withdrawn wait again, and met the old statement.
`C5Waits` now asks the `Open` of each wait the event releases (`reopensAt`):
`noReopen_breaks_c5_waits`. `resume_opens_nothing` is the run, with the copy's step as its control.
-/

namespace Sessions.Acceptance.C5Reopen

open Sessions Sessions.Faults

def asTick (e : Event) : Event := { kind := EventTick, «at» := e.at }

def isReopen (e : Event) : Bool :=
  (e.kind == EventIssueFacts && e.issueFacts.status == Workflow) || (e.kind == EventPauseSet && e.paused == false)

def noReopen : StepFn := fun l s e => if isReopen e then step l s (asTick e) else step l s e

/-- A wait declared under a pause, then the resume. -/
def paused : List Event := [want 1 "w" "I" stepWant, { kind := EventPauseSet, «at» := 2, paused := true },
  { kind := EventWaitDeclared, «at» := 3, waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }]

def resume : Event := { kind := EventPauseSet, «at» := 4, paused := false }

theorem noReopen_breaks_c5_waits : ¬ C5Waits noReopen := by
  intro h
  have h1 := (h.2 lf _ resume (reach_of_events noReopen lf paused)).1.2.2.2.2.2.1
  revert h1
  decide +kernel

/-- The copy opens the withdrawn wait at the resume; the planted step opens nothing. -/
theorem resume_opens_nothing :
    (opens (step lf (runState step lf {} paused) resume).2).length = 1 ∧
    (opens (noReopen lf (runState noReopen lf {} paused) resume).2).length = 0 := by
  decide +kernel

/-- info: 'Sessions.Acceptance.C5Reopen.noReopen_breaks_c5_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noReopen_breaks_c5_waits

/-- info: 'Sessions.Acceptance.C5Reopen.resume_opens_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resume_opens_nothing

end Sessions.Acceptance.C5Reopen
