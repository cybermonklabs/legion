import Cores.Sessions.Faults.Common

/-!
# Acceptance: the copy starts agents that R42 and R14 do not desire

At 5139013039e7 `relaunch_only_desired` read "desired" as the copy's `State.wanted`, which ignores
`Agent.taskStopped` and admits the reasons `architect`, `retro` and `check` outside the workflow, so
the theorem accepted the starts below. `RelaunchOnlyDesired` now reads `State.desired`, from v51 R42
("the stopped task wants no agent"), R14 and LEGION's ruling of 2026-12-15 (an issue's agent starts
only while its issue is in the workflow; the retro and the production check run in the workflow), and
each start below breaks it. These are defects of LEGION's Go (`facts.go:71-84`), sent to LEGION with
failing Go tests (`infra-6532/stopped-relaunch-test`, `infra-6532/workflow-only-test`); until LEGION
fixes them no theorem claims the copy meets `relaunch_only_desired`.

- `stopped_task_relaunched`: a person stops the worker's task while the plan still names its step;
  after a pod loss the copy starts the stopped task's agent again (`stopped_task_breaks_rule`).
- `architect_relaunched`: an agent with only an `architect` want is started again after a pod loss
  (`architect_breaks_rule`).
- `closed_retro_started`: a retro want of a closed issue starts its agent (`closed_retro_breaks_rule`).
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

theorem stopped_task_breaks_rule : ¬ RelaunchOnlyDesired step := by
  intro h
  have h1 := (h.2 lf _ podLossW (reach_of_events step lf stoppedPrefix)).1
  revert h1
  decide +kernel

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

theorem architect_breaks_rule : ¬ RelaunchOnlyDesired step := by
  intro h
  have h1 := (h.2 lf _ podLossA (reach_of_events step lf archPrefix)).1
  revert h1
  decide +kernel

/-- An issue closes; then the plan wants its retro. -/
def closedPrefix : List Event := [issueIn 1 "I" Workflow 1, issueIn 2 "I" Closed 1]

def retroWant : Event := want 3 "r" "I" [{ reason := ReasonRetro, ref := "I" }]

theorem closed_retro_started :
    ((step lf (runState step lf {} closedPrefix) retroWant).2.filter (·.kind == EffectStartSession)).map
      (·.startSession.agent) = ["r"] := by
  decide +kernel

theorem closed_retro_breaks_rule : ¬ RelaunchOnlyDesired step := by
  intro h
  have h1 := (h.2 lf _ retroWant (reach_of_events step lf closedPrefix)).1
  revert h1
  decide +kernel

/-- info: 'Sessions.Acceptance.Desired.stopped_task_relaunched' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopped_task_relaunched

/-- info: 'Sessions.Acceptance.Desired.stopped_task_breaks_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopped_task_breaks_rule

/-- info: 'Sessions.Acceptance.Desired.architect_relaunched' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms architect_relaunched

/-- info: 'Sessions.Acceptance.Desired.architect_breaks_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms architect_breaks_rule

/-- info: 'Sessions.Acceptance.Desired.closed_retro_started' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closed_retro_started

/-- info: 'Sessions.Acceptance.Desired.closed_retro_breaks_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closed_retro_breaks_rule

end Sessions.Acceptance.Desired
