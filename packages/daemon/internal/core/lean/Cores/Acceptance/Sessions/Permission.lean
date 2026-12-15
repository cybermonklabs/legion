import Cores.Sessions.Proofs
import Cores.Sessions.Faults.Common

/-!
# Acceptance: the sessions statements against a do-nothing step, a step that never starts, and a
# step whose session stops carry `release`

`idStep` changes nothing and emits nothing. `noStart` is the copy's `step` with every
`start_session` effect removed: after a pod loss it relaunches no one, the merger, the production
check and a notice's recipient included. Each statement below holds for them, so none of
`no_idle_pod_stop`, `relaunch_only_desired` and the sessions part of `slot_holders_justified`
requires any start, relaunch, release or return of a slot to happen.

`relStop` is the copy's step with `release := true` on every `stop_session`; `no_idle_pod_stop`
reads only `release_pod` and the state, so it holds for `relStop` too (`relStop_no_idle_pod_stop`),
and `relStop_releases` shows such a stop of an admitted workflow issue's session.
-/

namespace Sessions.Acceptance.Permission

open Sessions

/-- The do-nothing step. -/
def idStep : StepFn := fun _ s _ => (s, [])

theorem reach_id {l : Limits} {s : State} (h : Reach idStep l s) : s = {} := by
  induction h with
  | init => rfl
  | step e _ ih => simpa [idStep] using ih

theorem id_no_idle_pod_stop : NoIdlePodStop idStep := by
  intro l s e hr
  obtain rfl := reach_id hr
  simp [idStep]

theorem id_relaunch_only_desired : RelaunchOnlyDesired idStep := by
  intro l s e hr
  obtain rfl := reach_id hr
  simp [idStep]

theorem id_slot_holders_justified : SlotHoldersJustified idStep := by
  intro l s e hr
  obtain rfl := reach_id hr
  simp [idStep, State.issue?]

/-- The copy's step with every `start_session` dropped: nothing ever (re)launches. -/
def noStart : StepFn := fun l s e =>
  let r := step l s e
  (r.1, r.2.filter (·.kind != EffectStartSession))

theorem noStart_relaunch_only_desired : RelaunchOnlyDesired noStart := by
  intro l s e _
  refine ⟨?_, ?_⟩ <;>
  · intro x hx hk
    simp only [noStart, List.mem_filter] at hx
    simp [hk] at hx

/-- The copy's step with `release := true` on every `stop_session`, the flag the copy sets only for
a closed issue's session. `NoIdlePodStop` reads only `release_pod` effects and the state, both
unchanged, so the planted step satisfies it. -/
def relStop : StepFn := fun l s e =>
  ((step l s e).1, (step l s e).2.map fun x =>
    if x.kind == EffectStopSession then { x with stopSession := { x.stopSession with release := true } } else x)

theorem relStop_fst (l : Limits) (s : State) (e : Event) : (relStop l s e).1 = (step l s e).1 := by
  simp only [relStop]

theorem reach_relStop {l : Limits} {s : State} (h : Reach relStop l s) : Reach step l s := by
  induction h with
  | init => exact .init
  | step e _ ih => rw [relStop_fst]; exact .step e ih

theorem relStop_no_idle_pod_stop : NoIdlePodStop relStop := by
  intro l s e hr
  have h := no_idle_pod_stop l s e (reach_relStop hr)
  dsimp only [relStop] at h ⊢
  generalize step l s e = R at h ⊢
  obtain ⟨h1, h2, h3⟩ := h
  refine ⟨?_, h2, h3⟩
  intro x hx hk
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hx
  by_cases hs : y.kind = EffectStopSession
  · simp [hs] at hk
  · simp only [beq_iff_eq, hs, ↓reduceIte] at hk ⊢
    exact h1 y hy hk

/-- An admitted workflow issue whose plan stops wanting its ready worker: the planted step's stop of
that session carries `release := true`; the copy's carries `false`. -/
def unwantedEvs : List Event :=
  [Faults.issueIn 1 "I" Workflow 1 "p", Faults.podSeen 1 "I" "p" "u" "v", Faults.admit 2 "I" 7,
   Faults.want 3 "w" "I" Faults.stepWant] ++ Faults.boot 4 "w" 1 ++ [Faults.want 5 "w" "I" []]

theorem relStop_releases :
    ((run relStop Faults.lf {} unwantedEvs).2.filter (·.kind == EffectStopSession)).map (·.stopSession.release) = [true] ∧
    ((run step Faults.lf {} unwantedEvs).2.filter (·.kind == EffectStopSession)).map (·.stopSession.release) = [false] := by
  decide +kernel

#print axioms id_no_idle_pod_stop

#print axioms id_relaunch_only_desired
#print axioms id_slot_holders_justified
#print axioms noStart_relaunch_only_desired
#print axioms relStop_no_idle_pod_stop
#print axioms relStop_releases

end Sessions.Acceptance.Permission
