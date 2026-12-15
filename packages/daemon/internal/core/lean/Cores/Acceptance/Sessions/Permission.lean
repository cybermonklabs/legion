import Cores.Sessions.Faults.Common

/-!
# Acceptance: a do-nothing step, a step that never starts, and a step whose session stops carry
# `release`, each break the sessions statements

At 5139013039e7 `idStep` (changes nothing, emits nothing) met `no_idle_pod_stop`,
`relaunch_only_desired` and `slot_holders_justified`; `noStart` (the copy with every `start_session`
dropped) met `relaunch_only_desired`; `relStop` (the copy with `release := true` on every
`stop_session`) met `no_idle_pod_stop`, which read only `release_pod`. Now:
- each statement holds `PlanTracked`, which an `issue_facts` the step does not record breaks
  (`id_untracked`), so `idStep` meets none (`id_breaks_all`);
- `relaunch_only_desired`'s third clause asks a desired agent whose launch a pod loss ended to be
  started, wait in the line, fail or wait out its backoff, and `noStart` leaves it launching with no
  `start_session` (`noStart_breaks_relaunch`);
- `no_idle_pod_stop`'s second clause lets a `stop_session` release its pod only for an agent of a
  closed issue (`relStop_breaks_no_idle_pod_stop`).
The controls: `relStop_releases` (the copy's stop of the same session carries `release := false`),
`noStart_control` (the copy starts the agent on the same sequence).
-/

namespace Sessions.Acceptance.Permission

open Sessions

/-- The do-nothing step. -/
def idStep : StepFn := fun _ s _ => (s, [])

theorem id_untracked : ¬ PlanTracked idStep := by
  intro h
  have h1 := h Faults.lf {} (Faults.issueIn 1 "I" Workflow 1) .init
  revert h1
  decide +kernel

theorem id_breaks_all :
    ¬ NoIdlePodStop idStep ∧ ¬ RelaunchOnlyDesired idStep ∧ ¬ SlotHoldersJustified idStep :=
  ⟨fun h => id_untracked h.1, fun h => id_untracked h.1, fun h => id_untracked h.1⟩

/-- The copy's step with every `start_session` dropped: nothing ever (re)launches. -/
def noStart : StepFn := fun l s e =>
  let r := step l s e
  (r.1, r.2.filter (·.kind != EffectStartSession))

/-- An admitted issue with its pod; its worker started and ready; then the pod goes. -/
def podLossEvs : List Event :=
  [Faults.issueIn 1 "I" Workflow 1 "p", Faults.podSeen 1 "I" "p" "u" "v", Faults.admit 2 "I" 7,
   Faults.want 3 "w" "I" Faults.stepWant] ++ Faults.boot 4 "w" 1

def podLoss : Event :=
  { kind := EventPodEnded, «at» := 6, podEnded := { pod := "p", ended := [{ agent := "w", launch := 1, cause := "pod gone" }] } }

theorem noStart_breaks_relaunch : ¬ RelaunchOnlyDesired noStart := by
  intro h
  have h1 := (h.2 Faults.lf _ podLoss (reach_of_events noStart Faults.lf podLossEvs)).2.2
  revert h1
  decide +kernel

/-- Control: the copy starts the agent again on the same sequence. -/
theorem noStart_control :
    ((step Faults.lf (runState step Faults.lf {} podLossEvs) podLoss).2.filter (·.kind == EffectStartSession)).map
      (fun x => (x.startSession.agent, x.startSession.launch)) = [("w", 2)] := by
  decide +kernel

/-- The copy's step with `release := true` on every `stop_session`, the flag the copy sets only for a
closed issue's session. -/
def relStop : StepFn := fun l s e =>
  ((step l s e).1, (step l s e).2.map fun x =>
    if x.kind == EffectStopSession then { x with stopSession := { x.stopSession with release := true } } else x)

/-- An admitted workflow issue whose plan stops wanting its ready worker. -/
def unwantedEvs : List Event :=
  [Faults.issueIn 1 "I" Workflow 1 "p", Faults.podSeen 1 "I" "p" "u" "v", Faults.admit 2 "I" 7,
   Faults.want 3 "w" "I" Faults.stepWant] ++ Faults.boot 4 "w" 1

def unwant : Event := Faults.want 5 "w" "I" []

theorem relStop_breaks_no_idle_pod_stop : ¬ NoIdlePodStop relStop := by
  intro h
  have h1 := (h.2 Faults.lf _ unwant (reach_of_events relStop Faults.lf unwantedEvs)).2.1
  revert h1
  decide +kernel

/-- Control: the planted step's stop of that session carries `release := true`; the copy's carries
`false`. -/
theorem relStop_releases :
    ((run relStop Faults.lf {} (unwantedEvs ++ [unwant])).2.filter (·.kind == EffectStopSession)).map
      (·.stopSession.release) = [true] ∧
    ((run step Faults.lf {} (unwantedEvs ++ [unwant])).2.filter (·.kind == EffectStopSession)).map
      (·.stopSession.release) = [false] := by
  decide +kernel

/-- info: 'Sessions.Acceptance.Permission.id_untracked' does not depend on any axioms -/
#guard_msgs in #print axioms id_untracked

/-- info: 'Sessions.Acceptance.Permission.id_breaks_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms id_breaks_all

/-- info: 'Sessions.Acceptance.Permission.noStart_breaks_relaunch' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noStart_breaks_relaunch

/-- info: 'Sessions.Acceptance.Permission.noStart_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noStart_control

/--
info: 'Sessions.Acceptance.Permission.relStop_breaks_no_idle_pod_stop' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms relStop_breaks_no_idle_pod_stop

/-- info: 'Sessions.Acceptance.Permission.relStop_releases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms relStop_releases

end Sessions.Acceptance.Permission
