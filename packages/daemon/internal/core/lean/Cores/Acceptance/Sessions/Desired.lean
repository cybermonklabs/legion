import Cores.Sessions.Proofs
import Cores.Sessions.Faults.Common

/-!
# Acceptance: what `relaunch_only_desired` and `slot_holders_justified` accept as desired

Both statements read "desired" as the copy's `State.wanted`: some want whose reason `eligible`
admits. `eligible` ignores `Agent.taskStopped`, and admits the reason `architect`.

INFRA-3570 spec v51 R42: "An owner's stop of a task under R16 is a change of the plan, so the
stopped task wants no agent." R36: a stopped task does not "occupy a slot". INFRA-6532 R9 lists the
desired sessions after a pod loss as "the agent of an open step, the retro, the merger, the
production check (v51 R42), or a notice's recipient (R14)"; R42's desired state holds each open
step's agent, the retro, the merger and the production check.

- `stopped_task_relaunched`: a person stops the worker's task while the plan still names its step
  (the input `TestAStoppedTasksWaitIsNotWoken` and the generator send: `taskStopped` with the step
  want); the copy keeps the session and the issue's admission, and after a pod loss it starts the
  stopped task's agent again. `stopped_task_accepted` is the registered theorems' instance on that
  very step: both hold.
- `architect_relaunched`: an architect with only its `architect` want, owing nothing and told
  nothing, is started again after a pod loss; `architect_accepted` is the instance.
-/

namespace Sessions.Acceptance.Desired

open Sessions Sessions.Faults

def wantStopped (at_ : Core.Time) (a k : String) (wants : List Want) : Event :=
  { kind := EventDesired, «at» := at_, desired := { agent := a, issue := k, noPlugin := true, wants, taskStopped := true } }

def stoppedPrefix : List Event :=
  [issueIn 1 "I" Workflow 1 "p", podSeen 1 "I" "p" "u" "v", admit 2 "I" 7, want 3 "w" "I" stepWant] ++ boot 4 "w" 1 ++
  [wantStopped 5 "w" "I" stepWant]

def podLossW : Event :=
  { kind := EventPodEnded, «at» := 6, podEnded := { pod := "p", ended := [{ agent := "w", launch := 1, cause := "pod gone" }] } }

theorem stopped_task_relaunched :
    let s := runState step lf {} stoppedPrefix
    let r := step lf s podLossW
    ((s.agent? "w").map (fun a => (a.proc, a.taskStopped, s.blocked a, s.wanted a)) =
        some (ProcReady, true, BlockedTaskStopped, true)) ∧
    ((s.issue? "I").map (fun i => (i.status, i.admission)) = some (Workflow, 7)) ∧
    ((r.2.filter (·.kind == EffectStartSession)).map (fun x => (x.startSession.agent, x.startSession.launch)) =
        [("w", 2)]) ∧
    ((r.1.agent? "w").map (fun a => (a.taskStopped, r.1.blocked a)) = some (true, BlockedTaskStopped)) ∧
    ((r.1.issue? "I").map (fun i => (i.status, i.admission)) = some (Workflow, 7)) := by
  decide +kernel

/-- The registered statements, at that step: each start names a wanted agent, and the backlog,
late-admission and start clauses of `slot_holders_justified` hold. -/
theorem stopped_task_accepted :
    (∀ x ∈ (step lf (runState step lf {} stoppedPrefix) podLossW).2, x.kind = EffectStartSession →
      (step lf (runState step lf {} stoppedPrefix) podLossW).1.startedWanted x.startSession.agent) ∧
    SlotHoldersJustified step :=
  ⟨(relaunch_only_desired lf _ podLossW (reach_of_events step lf stoppedPrefix)).1, slot_holders_justified⟩

def archPrefix : List Event :=
  [issueIn 1 "I" Workflow 1 "p", podSeen 1 "I" "p" "u" "v", admit 2 "I" 7,
   want 3 "arch" "I" [{ reason := ReasonArchitect, ref := "I" }]] ++ boot 4 "arch" 1

def podLossA : Event :=
  { kind := EventPodEnded, «at» := 6, podEnded := { pod := "p", ended := [{ agent := "arch", launch := 1, cause := "pod gone" }] } }

theorem architect_relaunched :
    let r := step lf (runState step lf {} archPrefix) podLossA
    ((r.2.filter (·.kind == EffectStartSession)).map (fun x => (x.startSession.agent, x.startSession.launch)) =
        [("arch", 2)]) ∧
    ((r.1.agent? "arch").map (fun a => (a.wants.map (·.reason), a.work.owes)) = some ([ReasonArchitect], false)) := by
  decide +kernel

theorem architect_accepted :
    ∀ x ∈ (step lf (runState step lf {} archPrefix) podLossA).2, x.kind = EffectStartSession →
      (step lf (runState step lf {} archPrefix) podLossA).1.startedWanted x.startSession.agent :=
  (relaunch_only_desired lf _ podLossA (reach_of_events step lf archPrefix)).1

#print axioms stopped_task_relaunched
#print axioms stopped_task_accepted
#print axioms architect_relaunched
#print axioms architect_accepted

end Sessions.Acceptance.Desired
