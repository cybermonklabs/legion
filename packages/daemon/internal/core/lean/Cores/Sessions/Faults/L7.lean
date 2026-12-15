import Cores.Sessions.Properties

/-!
# Planted fault L7: idle release

Today's rule (`IdleRelease`, `workflow/idle.go`): the pod of an admitted issue whose agents are all
quiet is released, even while a worker's declared wait is pending. `stepL7` is the copy's step with
that rule put back after it. The 15-minute reminder of row L7 dies with the pod: the sequence below
refutes `no_idle_pod_stop`, and the unchanged step keeps it on the same sequence.
-/

namespace Sessions.Faults.L7

/-- Today's idle release: each admitted workflow issue with a pod, no operation, and every agent
quiet has its pod released. -/
def idleRelease (r : State × List Effect) : State × List Effect :=
  r.1.issues.foldl (fun (r : State × List Effect) i =>
    let quiet := r.1.agents.all fun a => a.issue != i.key || a.work.quiet
    if i.status == Workflow && i.admission != 0 && i.pod != "" && i.op.kind == OpNone && quiet then
      let id := r.1.lastEffect + 1
      ({ r.1 with lastEffect := id },
        r.2 ++ [{ id, kind := EffectReleasePod, podWork := { issue := i.key, epoch := i.epoch } }])
    else r) r

def stepL7 : StepFn := fun l s e => idleRelease (step l s e)

def l : Limits := { sessions_defaults with }
where sessions_defaults : Limits := {
  registerBound := 360000, readyBound := 360000, stopBound := 10000,
  launchFailureLimit := 3, launchWindow := 3600000, launchBackoff := 2000, launchBackoffDoublings := 5,
  launchBackoffMax := 64000, drainBound := 1800000, opRetryFirst := 60000, opRetryMax := 600000,
  rateBurst := 1, rateExemptAfter := 600000 }

/-- An admitted issue with its pod; its quiet worker waits 15 minutes for a reminder. -/
def prefix_ : List Event :=
  [{
      kind := EventIssueFacts, «at» := 1,
      issueFacts := { issue := "I", status := Workflow, rank := 1, owners := ["arch"], pod := "p" } },
   { kind := EventAdmitted, «at» := 1, admitted := { issue := "I", admission := 7 } },
   {
      kind := EventDesired, «at» := 1,
      desired := { agent := "w", issue := "I", noPlugin := true, wants := [{ reason := ReasonStep, ref := "T1" }] } },
   { kind := EventWork, «at» := 3, agent := "w", work := { quiet := true } },
   { kind := EventWaitDeclared, «at» := 3, waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }]

/-- Ten minutes later, the wait still pending. -/
def tick : Event := { kind := EventTick, «at» := 600003 }

theorem refutes : ¬ NoIdlePodStop stepL7 := by
  intro h
  have h1 := (h.2 l _ tick (reach_of_events stepL7 l prefix_)).1
  revert h1
  decide +kernel

/-- The unchanged step on the same sequence releases no pod. -/
theorem valid : ((step l (runState step l {} prefix_) tick).2.filter (·.kind == EffectReleasePod)).length = 0 := by
  decide +kernel

def readyPrefix : List Event :=
  prefix_.take 3 ++
    [{ kind := EventRegistered, «at» := 2, registered := { agent := "w", launch := 1, session := "s" } },
     { kind := EventReady, «at» := 2, ready := { agent := "w", launch := 1 } }] ++
    prefix_.drop 3

private def readyState (fault : Bool) : State := {
  now := 3, lastEffect := if fault then 13 else 10, lastSeq := 1, lastEpisode := 1,
  issues := [{ key := "I", status := Workflow, admission := 7, rank := 1, owners := ["arch"], pod := "p" }],
  agents := [{ key := "w", issue := "I", noPlugin := true, wants := [{ reason := ReasonStep, ref := "T1" }],
               proc := ProcReady, launch := 1, effect := if fault then 2 else 1,
               conversation := { session := "s" }, mode := "spawn", work := { quiet := true },
               told := { launch := 1, ready := true, sendable := true, recipient := true, owner := "arch",
                         owners := ["arch"], waiting := true } }],
  waits := [{ id := "remind", agent := "w", run := "r", «until» := 900003, episode := 1 }],
  pending := [{ id := if fault then 2 else 1, kind := EffectStartSession }]
}

private theorem readyFaultState : runState stepL7 l {} readyPrefix = readyState true := by decide +kernel
private theorem readyGoodState : runState step l {} readyPrefix = readyState false := by decide +kernel

theorem ready_refutes : ¬ NoIdlePodStop stepL7 := by
  intro h
  have h1 := (h.2 l _ tick (reach_of_events stepL7 l readyPrefix)).1
  rw [readyFaultState] at h1
  revert h1
  decide +kernel

theorem ready_valid : ((step l (runState step l {} readyPrefix) tick).2.filter
    (·.kind == EffectReleasePod)).length = 0 := by
  rw [readyGoodState]
  decide +kernel

/-- info: 'Sessions.Faults.L7.ready_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ready_refutes

/-- info: 'Sessions.Faults.L7.ready_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ready_valid

/-- info: 'Sessions.Faults.L7.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Sessions.Faults.L7.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.L7
