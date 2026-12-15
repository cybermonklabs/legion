import Cores.Sessions.Faults.Common

/-!
# Acceptance: a replacement the step asks for itself breaks `no_idle_pod_stop`

At 5139013039e7 `replaceCause` took the previous state's `Issue.replaceAsked` as the person's or the
controller's ask with nothing tying that field to a `replace_pod`. `stepAsk` is the copy's step, then
the issue of an admitted, quiet pod (no operation, a live agent, every agent quiet) gets
`replaceAsked := "idle"`, written by the step itself; on a later event the copy's own
`openReplacements` opens a replacement that releases the pod. It met the old statement.
`no_idle_pod_stop` now holds `PlanTracked`, under which an issue's replacement ask is only a
`replace_pod`'s reason: the step that writes "idle" breaks it (`stepAsk_breaks_no_idle_pod_stop`).
`stepAsk_releases_quiet_pod` is the planted step's release from the empty state; the control
`step_keeps_quiet_pod` is the copy's step on the same sequence, which releases no pod.
-/

namespace Sessions.Acceptance.IdleAsk

open Sessions Sessions.Faults

def quietIssue (s : State) (i : Issue) : Bool :=
  i.status == Workflow && i.admission != 0 && i.pod != "" && i.op.kind == OpNone && i.replaceAsked == "" &&
    s.agents.any (fun a => a.issue == i.key && live a.proc) &&
    s.agents.all (fun a => a.issue != i.key || a.work.quiet)

def markI (s : State) (i : Issue) : Issue :=
  if quietIssue s i then { i with replaceAsked := "idle" } else i

def markIdle (s : State) : State := { s with issues := s.issues.map (markI s) }

/-- The planted step: the copy's step, then each quiet admitted pod marked as asked for. -/
def stepAsk : StepFn := fun l s e => let r := step l s e; (markIdle r.1, r.2)

/-- An admitted issue with its pod and a ready worker, which then goes quiet. -/
def quietPrefix : List Event :=
  [issueIn 1 "I" Workflow 1 "p", podSeen 1 "I" "p" "u" "v", admit 2 "I" 7, want 3 "w" "I" stepWant] ++ boot 4 "w" 1

def goesQuiet : Event := work 5 "w" { quiet := true }

theorem stepAsk_breaks_no_idle_pod_stop : ¬ NoIdlePodStop stepAsk := by
  intro h
  have h1 := h.1 lf _ goesQuiet (reach_of_events stepAsk lf quietPrefix)
  revert h1
  decide +kernel

/-! ## The concrete run -/

/-- Each event is made from the state before it, so a result names the effect in flight. -/
def drive (f : StepFn) (l : Limits) : State → List (State → Event) → State × List Effect
  | s, [] => (s, [])
  | s, m :: ms =>
    let r := f l s (m s)
    let r' := drive f l r.1 ms
    (r'.1, r.2 ++ r'.2)

def opEffect (s : State) : Core.EffectID := ((s.issue? "I").map (·.op.effect)).getD 0
def stopEffect (s : State) : Core.EffectID := ((s.agent? "w").map (·.effect)).getD 0

/-- The quiet worker declares a 15-minute reminder; ten minutes later a tick; then the executors'
answers to whatever is in flight. -/
def seq : List (State → Event) :=
  (quietPrefix ++ [goesQuiet]).map (fun e _ => e) ++
  [fun _ => { kind := EventWaitDeclared, «at» := 5,
              waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } },
   fun _ => { kind := EventTick, «at» := 600005 },
   fun s => { kind := EventFrozen, «at» := 600006, frozen := { effect := opEffect s, ok := true } },
   fun s => { kind := EventSaved, «at» := 600007, saved := { effect := opEffect s, ok := true } },
   fun s => { kind := EventStopped, «at» := 600008, stopped := { effect := stopEffect s, outcome := StopStopped } }]

/-- The planted step opens a replacement with the cause it wrote itself ("idle"), then releases the
quiet admitted issue's pod, the issue still in the workflow with its admission. -/
theorem stepAsk_releases_quiet_pod :
    ((drive stepAsk lf {} (seq.take 8)).1.issue? "I").map (fun i => (i.op.kind, i.op.cause)) =
      some (OpReplace, "idle") ∧
    ((drive stepAsk lf {} seq).2.filter (·.kind == EffectReleasePod)).map (·.podWork.issue) = ["I"] ∧
    ((drive stepAsk lf {} seq).1.issue? "I").map (fun i => (i.status, i.admission, i.op.kind)) =
      some (Workflow, 7, OpReplace) := by
  decide +kernel

/-- Control: the copy's step on the same sequence releases no pod. -/
theorem step_keeps_quiet_pod :
    ((drive step lf {} seq).2.filter (·.kind == EffectReleasePod)).length = 0 := by
  decide +kernel

/-- info: 'Sessions.Acceptance.IdleAsk.stepAsk_breaks_no_idle_pod_stop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepAsk_breaks_no_idle_pod_stop

/-- info: 'Sessions.Acceptance.IdleAsk.stepAsk_releases_quiet_pod' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepAsk_releases_quiet_pod

/-- info: 'Sessions.Acceptance.IdleAsk.step_keeps_quiet_pod' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_quiet_pod

end Sessions.Acceptance.IdleAsk
