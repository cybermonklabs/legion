import Cores.Workflow.Step

namespace Workflow.Faults.HoldCutover

private def impl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

private def retro : LineStep :=
  { (default : LineStep) with phase := Retro, role := Implementer, claim := "i", agent := "shared" }

private def testing : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "shared" }

private def terminal : Task :=
  { (default : Task) with id := "a", line := [impl, retro], «at» := 2, state := TaskRunning }

private def ordinary : Task := { terminal with line := [impl, testing] }

private def initial (t : Task) : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tree := "L-1", generation := 3,
      owner := "L-1/architect", explicitPlan := true, tasks := [t] },
    effects := [], «at» := 300 }

private def finished : Notice :=
  { (default : Notice) with kind := "phase-finished", phase := Implementing, role := Implementer }

private def enters (st : Stepping) (t : Task) : Stepping := enter st t false default "" finished

private def owesAt (s : State) (t : Task) : Bool :=
  s.owed.any fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role

private def child : OpenChild := { key := "L-8", status := "todo", cycle := "" }

/-- An unrelated child does not hold the retro of an explicit task. Misclassifying the explicit
plan as the default plan produces a child wait. A real default's child input is still retained. -/
theorem unrelated_terminal_child_refuted :
    let input := { initial terminal with s.openChildren := [child], s.beneath := [child.key] }
    let actual := enters input terminal
    let plant := enters { input with s.explicitPlan := false } terminal
    owesAt actual.s terminal = true ∧ owesAt plant.s terminal = false ∧ plant.s.childrenWait.start = Retro ∧
    plant.s.childrenWait.owner = terminal.id := by
  decide +kernel

/-- The same ownership boundary holds before a nonterminal start. The old blanket check would
apply the child-input rule to the explicit task as well. -/
theorem blanket_child_veto_refuted :
    let input := { initial ordinary with s.openChildren := [child] }
    let actual := enters input ordinary
    let plant := enters { input with s.explicitPlan := false } ordinary
    owesAt actual.s ordinary = true ∧ owesAt plant.s ordinary = false ∧ plant.s.childrenWait.start = Testing := by
  decide +kernel

/-- Restore the old cross-root veto at the entry to retro, when a different root still rests on
this issue's approval. This fact belongs to the removed veto, not to the task's own approval. -/
private def enterWithRestingVeto (st : Stepping) (t : Task) (resting : List String) : Stepping :=
  if resting.isEmpty then enters st t
  else tellEnded { st with s.tasks := [ { t with state := "held_for_children" } ] } finished

/-- A resting root cannot keep owed retro work from entering. The planted veto is observable, and
it does not block the same entry when no other root rests on the approval. -/
theorem resting_root_veto_refuted :
    owesAt (enters (initial terminal) terminal).s terminal = true ∧
    owesAt (enterWithRestingVeto (initial terminal) terminal ["L-9"]).s terminal = false ∧
    owesAt (enterWithRestingVeto (initial terminal) terminal []).s terminal = true := by
  decide +kernel

private def waiting : Task := { ordinary with wait := WaitAgent }
private def heldStart : Owe :=
  { (default : Owe) with task := "a", place := 2, role := Tester, claim := "t", phase := Testing }

private def waitingState : State :=
  { (initial waiting).s with
    lastEffect := 7, runningAgentsKnown := true,
    tasks := [waiting, { terminal with id := "b", state := TaskAwaitingChildren }],
    childrenWait := { owner := "b", start := Retro, reason := "", since := 150, children := [child.key] },
    agentWaiters := [{
      generation := 3, task := "a", place := 2, role := Tester, claim := "t", agent := "shared",
      claimAgent := "t", since := 100, episode := 7, start := heldStart }] }

private def available := NewAgentAvailable 300 3

/-- A terminal wait has no worker. A plant that loads the terminal waiter as an agent occupant
wrongly blocks another task, while an actual running occupant still blocks it. -/
theorem terminal_occupant_refuted :
    let occupied := { waitingState with runningAgents := [{ task := "b", place := 2, agent := "shared", claimAgent := "i" }] }
    let running := { occupied with tasks := [waiting, { terminal with id := "b" }], childrenWait := default }
    owesAt (step waitingState available).1 waiting = true ∧
    owesAt (step occupied available).1 waiting = false ∧ owesAt (step running available).1 waiting = false := by
  decide +kernel

/-- A current agent wait raises a fresh entry when the agent is free. Reloading the task as the
obsolete generic `held` state instead discards the saved start without owing the work. -/
theorem generic_held_loader_refuted :
    let state := { waitingState with tasks := [{ waiting with state := "held" }, waitingState.tasks.getD 1 default] }
    let next := (step waitingState available).1
    next.owed.any (fun o => o.task == "a" && o.place == 2 && o.role == Tester && o.entry == 1) = true ∧
    owesAt (step state available).1 waiting = false := by
  decide +kernel

private def fails : Task := { (default : Task) with id := "a", line := [testing], «at» := 1, state := TaskRunning }
private def failingState : State :=
  { (initial fails).s with
    runs := [{ (default : Run) with task := "a", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" } }
private def failure := NewReport 200
  { (default : Report) with
    key := "failed-test", claim := "t", role := Tester, task := "a", generation := 3,
    serving := 3, entry := 1, commit := "h1", verdict := VerdictFail, body := "{}", record := "rec", version := 1,
    session := "s" }

/-- A task with no earlier implementation step repeats the failed place once. A plant that runs
`stopUnreturned` in front of the report does not owe the next entry. -/
theorem stop_unreturned_refuted :
    let next := (step failingState failure).1
    let planted := { failingState with tasks := [{ fails with state := TaskStopped }] }
    next.owed.any (fun o => o.task == "a" && o.place == 1 && o.role == Tester && o.entry == 2) = true ∧
    (next.tasks.getD 0 default).pass = 1 ∧ owesAt (step planted failure).1 fails = false := by
  decide +kernel

private def waitingB : Task := { waiting with id := "b" }

private def backingState : State :=
  let first := waitingState.agentWaiters.getD 0 default
  { waitingState with
    tasks := [waiting, waitingB], childrenWait := default, lastEffect := 9,
    agentWaiters := [{ first with episode := 5 },
      { first with task := "b", episode := 9, start := { first.start with task := "b" } }] }

private def actorMove := NewBackward 300
  { (default : Backward) with task := "a", role := Tester, to := Implementing, returnTo := 1 }

private def actorRetry := NewRetry 300
  { (default : Retry) with task := "a", role := Tester, fresh := true }

private def supersededWait (task : String) (episode : Int64) (effects : List Effect) : Bool :=
  effects.any fun f => f.kind == EffectMoot && f.moot.kind == "start" &&
    f.moot.subject == s!"L-7/{task}/2/tester/agent-wait" &&
    f.moot.episode == episode && f.moot.by_ == Core.EntrySuperseded

/-- A backward move enters the previous place and can withdraw the selected task's saved
start. Its kind was absent from the old event list. A fresh retry can replace that same wait. -/
theorem selected_wait_withdrawal :
    ((step backingState actorMove).1.tasks.getD 0 default).«at» = 1 ∧
    supersededWait "a" 5 (step backingState actorMove).2 = true ∧
    supersededWait "a" 5 (step backingState actorRetry).2 = true ∧
    supersededWait "b" 9 (step backingState actorMove).2 = false ∧
    supersededWait "b" 9 (step backingState actorRetry).2 = false := by
  decide +kernel

/-- Plant a withdrawal of the other task's actual waiter before executing the backward move.
The selected task's own withdrawal alone would not detect this extra wrong-task effect. -/
theorem other_wait_withdrawal_refuted :
    let wrong := mootAgentWait { s := backingState, effects := [], «at» := 300 } 1 Core.EntrySuperseded
    supersededWait "b" 9 (wrong.effects ++ (step wrong.s actorMove).2) = true ∧
    supersededWait "b" 9 (step backingState actorMove).2 = false := by
  decide +kernel

private def stopped : State :=
  { (default : State) with
    issue := "L-7", generation := 3,
    tasks := [{ (default : Task) with id := "a", «at» := 1, state := TaskStopped, line := [impl] }],
    runs := [{ (default : Run) with
      task := "a", place := 1, role := Implementer, claim := "i", entry := 1, phase := Implementing, given := true }] }

private def lateStopReport := NewReport 200
  { (default : Report) with
    key := "late-report", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3,
    entry := 1, body := "{}", record := "rec" }

private def refusesAt (s : State) (p : Phase) : Bool :=
  (step s lateStopReport).2.any fun f =>
    f.kind == EffectRefuse && f.refuse.code == "HANDOFF_NOT_CURRENT_PHASE" &&
      f.refuse.words == s!"the implementer does not run phase {p} of L-7; this completion changed nothing"

/-- The report names a real earlier run. Its task stands held, not done. The plant drops the
stopped-phase case by giving that same report the terminal standing of a completed task. -/
theorem stopped_report_reads_held :
    refusesAt stopped Held = true ∧ refusesAt stopped Done = false ∧
    refusesAt { stopped with tasks := stopped.tasks.map fun t => { t with state := TaskDone } } Done = true := by
  decide +kernel

private def duplicateTask : Task := { ordinary with wait := "" }

private def duplicateInput (duplicate : Bool) : Stepping :=
  { (initial waiting).s with
    tasks := if duplicate then [waiting, duplicateTask] else [waiting],
    agentWaiters := waitingState.agentWaiters }
  |> fun s => { s, effects := [], «at» := 300 }

private def duplicateWaitOutput (duplicate : Bool) : State :=
  (awaitChildren (duplicateInput duplicate) 0 duplicateTask false default "" default [child]).s

/-- If a loader could give two tasks with the same ID, a child wait could invalidate the first
task's agent waiter while leaving the duplicate running and with no valid waiter. The unique-ID
control has no such running duplicate. The store prevents this malformed input with its
`plan_tasks` primary key over issue, generation and task; `Plan` reads that key's issue and
generation and `Load` maps those rows once. -/
theorem duplicate_id_changes_wait_ownership :
    let before := (duplicateInput true).s
    let after := duplicateWaitOutput true
    let control := duplicateWaitOutput false
    let w := before.agentWaiters.getD 0 default
    ¬ (before.tasks.map (·.id)).Nodup ∧
    invalidAgentWait before w = "" ∧ invalidAgentWait after w ≠ "" ∧
    after.tasks.getD 1 default = duplicateTask ∧ duplicateTask.state = TaskRunning ∧
    duplicateTask.wait = "" ∧ after.owed = [] ∧
    (control.tasks.map (·.id)).Nodup ∧ (control.tasks.getD 0 default).state = TaskAwaitingChildren := by
  decide +kernel

end Workflow.Faults.HoldCutover
