import Cores.Workflow.Step

/-!
# The rules of a group of joined steps (R25), in the small design

R25: "Steps of one task that the plan joins run together on one head. When the step before them passed, Legion starts
each of them at that head, and a step whose agent does another step starts at that head when its agent is free (R6).
When one of them failed, Legion returns the task once, after each of them reported on that head, to the earliest step
that the reports name (R7), and the return carries every report."

Four rules of the copy's group of joined steps, each shown on the copy's own functions, with a control or a planted
fault that the check refuses, so each check is one that can fail:

1. **A member's wait for its busy agent is the core's own agent wait, and a reload gives it back.** A member whose agent
   another member holds waits in the agent queue at its own place (`waitMember`), with its start whole; the task waits
   for nothing; the waiter is the one its `await_agent` opens (`waiterOfAwait`), so the queue the runner's kept effects
   give back after a reload is the queue the core held, and the wait stays valid while its member stands
   (`invalidAgentWait`). Once the agent is free, the start that wait holds is the start the member gets, its report
   whole.
2. **One return, to the earliest step the reports on the group's head name, carrying every report.** A stale failure
   of a member that is no reviewer takes back the step the group keeps (`groupReturnTo`) and every other such failure
   reports again on the group's head (`rerunMembers`), so the return the group then makes goes to the earliest step the
   reports on that head name, once, with every member's report.
3. **A member's report after the group decided serves no run.** The settle after the decision ends every member's run,
   so a member's report sent again serves no run: it is refused `HANDOFF_NO_RUN`, unspent, and changes no task.
4. **A completion with no fail passes for the group.** A member that is no reviewer and completed with no fail passes
   (`rowPasses`), so a group holding the planner or the implementer moves on when every member passed.
-/

namespace Workflow.JoinRules

open Workflow

/-! ## The lines -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true,
    type := TypeImplementation }

def planStep : LineStep :=
  { (default : LineStep) with phase := Planning, role := Planner, claim := "p", type := TypePlanning }

/-- A step of a role of the deployment's, of the type review, at the step phase. -/
def roleStep (role claim : String) : LineStep :=
  { (default : LineStep) with phase := StepPhase, role, claim, type := TypeReview }

/-! ## 1. A member's wait for its busy agent -/

/-- Task `a`: its implementation, then its tester and its reviewer joined, both of agent `k`. It stands at its group. -/
def waitTask : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning,
    line := [implStep, { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "k" },
             { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", agent := "k",
               together := true }] }

def waitState : State :=
  { (default : State) with issue := "L-7", tree := "L-1", generation := 1, owner := "L-1/architect", tasks := [waitTask] }

/-- The implementer's report the group's work follows. -/
def work : Handoff :=
  { (default : Handoff) with word := "implementation", role := Implementer, head := "h1", body := "{\"impl\":1}" }

/-- The group's entry from the implementer's pass. -/
def entered : Stepping := enterGroup { s := waitState, effects := [], «at» := 100 } waitTask false work "" default

/-- The `await_agent` effects a stepping emitted, in order. -/
def awaits (st : Stepping) : List Effect := st.effects.filter (·.kind == EffectAwaitAgent)

/-- The state a reload gives: the agent queue read back from the kept `await_agent` effects alone. -/
def reloaded (st : Stepping) : State := { st.s with agentWaiters := (awaits st).map waiterOfAwait }

/-- The tester's start was given and its report taken: its start owed no more and the group holding its report. -/
def testerDone (s : State) : State :=
  { s with owed := [], tasks := s.tasks.map fun t => { t with groupTaken := [2] } }

/-- The start the reviewer gets once its agent is free, from the reloaded queue. -/
def freed : Stepping := startWaitingMembers { s := testerDone (reloaded entered), effects := [], «at» := 300 } 0

/-- Rule 1. The reviewer, whose agent the tester holds, waits for it at its own place 3 with its start whole (the
implementer's report); the task waits for nothing; the queue is the one its `await_agent` opens, so a reload gives it
back; the wait is valid while its member stands; and once the agent is free, the reviewer's start is owed from that
wait, at place 3, with the implementer's report. -/
theorem member_wait_reloads :
    (awaits entered).map (·.owe.place) = [3] ∧
    (awaits entered).map (·.owe.report) = [work] ∧
    (entered.s.tasks.getD 0 default).wait = "" ∧
    entered.s.agentWaiters = (awaits entered).map waiterOfAwait ∧
    reloaded entered = entered.s ∧
    invalidAgentWait entered.s (entered.s.agentWaiters.getD 0 default) = "" ∧
    ((freed.effects.filter (·.kind == EffectOweTask)).map fun f => (f.owe.place, f.owe.report, f.owe.fromAgentWait)) =
      [(3, work, true)] ∧
    freed.s.agentWaiters = [] := by
  decide +kernel

/-- The control: where the reviewer's agent is its own (`m`), it starts with the tester at the group's entry and waits
for nothing. -/
theorem member_free_starts :
    awaits (enterGroup { s := { waitState with tasks := [{ waitTask with
        line := waitTask.line.set 2 { (waitTask.line.getD 2 default) with agent := "m" } }] },
      effects := [], «at» := 100 }
      { waitTask with line := waitTask.line.set 2 { (waitTask.line.getD 2 default) with agent := "m" } }
      false work "" default) = [] := by
  decide +kernel

/-! ## 2. One return, to the earliest step the reports on the group's head name -/

/-- Task `a`: planner, implementer, then a checker and a critic joined. It stands at its group, whose two reports the
group took: `checker` and `critic` name the step each failure named, 0 for none, and `checkerHead`, `criticHead` the
head each report is of; its pull request is at `h2`. -/
def groupTask (returnTo : Int64) : Task :=
  { (default : Task) with
    id := "a", «at» := 3, state := TaskRunning, groupTaken := [3, 4], groupReturnTo := returnTo,
    line := [planStep, implStep, roleStep "checker" "c", { roleStep "critic" "r" with together := true }] }

def failRow (place : Int64) (role claim head : String) (completed : Core.Time) : Row :=
  { (default : Row) with task := "a", place, role, claim, commit := head, verdict := VerdictFail, summary := "fails",
    completed }

def passRow (place : Int64) (role claim head : String) (completed : Core.Time) : Row :=
  { (default : Row) with task := "a", place, role, claim, commit := head, verdict := VerdictPass, summary := "passes",
    completed }

def groupState (returnTo : Int64) (rows : List Row) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 1, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", number := 12, task := "a" },
    tasks := [groupTask returnTo], rows }

/-- The critic failed at `h1`, before a push, naming the planner (1); the checker failed at `h2`, naming none, which
returns to the implementer (2): the group keeps the earliest, 1. -/
def staleNamed : State :=
  groupState 1 [failRow 3 "checker" "c" "h2" 300, failRow 4 "critic" "r" "h1" 200]

def settled (s : State) : Stepping := settleGroup { s := s, effects := [], «at» := 400 } 0

/-- The members a stepping starts again: the place of each task it owes. -/
def owedPlaces (st : Stepping) : List Int64 :=
  (st.effects.filter (·.kind == EffectOweTask)).map (·.owe.place)

/-- Go's `rerunMembers` before the one-target rule, the fault: only the stale members run again, and the group keeps the
step it holds. -/
def rerunKeeps (st : Stepping) (ti : Nat) (stale : List MemberReport) (reason : String) : Stepping :=
  let t := st.s.tasks.getD ti default
  let t := { t with groupTaken := t.groupTaken.filter (fun p => !stale.any (·.place == p)) }
  rerunEach { st with s.tasks := putTask st.s.tasks ti t } ti (stale.map fun m => (m, reason))

/-- Rule 2, the stale report. The critic's report is of `h1`, not the group's head `h2`, and it is a failure the group
keeps one step for: both members run again on `h2`, and the group keeps no step and no report. The planted fault keeps
the planner (1) the stale failure named. -/
theorem stale_failure_reruns_both :
    owedPlaces (settled staleNamed) = [3, 4] ∧
    ((settled staleNamed).s.tasks.getD 0 default).groupTaken = [] ∧
    ((settled staleNamed).s.tasks.getD 0 default).groupReturnTo = 0 ∧
    ((rerunKeeps { s := staleNamed, effects := [], «at» := 400 } 0
      [readMember { s := staleNamed, effects := [], «at» := 400 } (groupTask 1) 4] "").s.tasks.getD 0 default).groupReturnTo
      = 1 := by
  decide +kernel

/-- The group after both members reported again on `h2`: the critic passed, and the checker failed naming `named` (0 for
none), which the group keeps as the step its failure returns to (`returnTo`, the implementer 2 where it named none). -/
def reported (named returnTo : Int64) : State :=
  groupState returnTo [failRow 3 "checker" "c" "h2" 500, passRow 4 "critic" "r" "h2" 450]

/-- Rule 2, the return. Every report is of `h2`: the task returns once (its count of returns raised by one) to the step
the checker's failure on `h2` names, the planner (1) where it named it and the implementer (2) where it named none,
owing that step's start, carrying both members' reports. Under the fault, which kept the planner the stale failure
named, the second case returns to the planner too. -/
theorem return_to_earliest_named :
    ((settled (reported 1 1)).s.tasks.getD 0 default).«at» = 1 ∧
    ((settled (reported 1 1)).s.tasks.getD 0 default).pass = 1 ∧
    ((settled (reported 0 2)).s.tasks.getD 0 default).«at» = 2 ∧
    ((settled (reported 0 2)).s.tasks.getD 0 default).pass = 1 ∧
    ((settled (reported 0 1)).s.tasks.getD 0 default).«at» = 1 ∧
    owedPlaces (settled (reported 0 2)) = [2] ∧
    ((settled (reported 0 2)).effects.filter (·.kind == EffectOweTask)).map (fun f => f.owe.groupReports.map (·.place))
      = [[3, 4]] := by
  decide +kernel

/-! ## 3. A member's report after its group decided -/

/-- `a`'s group passed and is held at the gate, its settle run: `a` waits for its attestation at the group's last
member and no member's run is open. -/
def heldState : State :=
  { (groupState 0 [passRow 3 "checker" "c" "h2" 300, passRow 4 "critic" "r" "h2" 310]) with
    tasks := [{ groupTask 0 with «at» := 4, groupTaken := [], wait := WaitAttestation }],
    runs := [{ (default : Run) with task := "a", place := 3, role := "checker", claim := "c", entry := 1, given := true },
             { (default : Run) with task := "a", place := 4, role := "critic", claim := "r", entry := 1, given := true }] }

/-- The checker's report sent again: its run ended at the settle, so it serves none. -/
def resent (serving : Int64) : Report :=
  { (default : Report) with key := "checker-again", claim := "c", role := "checker", task := "a", generation := 1,
    serving, entry := 1, commit := "h2", verdict := VerdictPass, summary := "passes" }

/-- Rule 3. The report serves no run: it is refused `HANDOFF_NO_RUN`, unspent, and no task changes. -/
theorem late_report_no_run :
    (step heldState (NewReport 600 (resent 0))).2.map (·.refuse.code) = ["HANDOFF_NO_RUN"] ∧
    (step heldState (NewReport 600 (resent 0))).1.tasks = heldState.tasks ∧
    (step heldState (NewReport 600 (resent 0))).1.applied = heldState.applied := by
  decide +kernel

/-! ## 4. A completion with no fail passes for the group -/

/-- Task `a`: its implementation, then a checker and a planner joined; both reported at `h2`, the checker its pass and
the planner its completion, which carries no verdict. -/
def passTask : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning, groupTaken := [2, 3],
    line := [implStep, roleStep "checker" "c", { planStep with together := true }] }

def passState : State :=
  { (groupState 0 [passRow 2 "checker" "c" "h2" 300,
      { (default : Row) with task := "a", place := 3, role := Planner, claim := "p", commit := "h2", summary := "planned",
        completed := 310 }]) with
    tasks := [passTask] }

/-- Rule 4. The planner's completion with no verdict passes (`rowPasses`), where the rule before (`verdict == pass`)
failed it; the group moves on past its last member, with no return. -/
theorem completion_passes :
    (readMember { s := passState, effects := [], «at» := 400 } passTask 3).passed = true ∧
    ((rowAt passState.rows "a" 3 Planner).verdict == VerdictPass) = false ∧
    ((settled passState).s.tasks.getD 0 default).pass = 0 ∧
    ((settled passState).s.tasks.getD 0 default).state ≠ TaskRunning := by
  decide +kernel

/-- Rule 4, in general: a member that is no reviewer passes exactly where its row completed with no fail. -/
theorem readMember_passed {st : Stepping} {t : Task} {p : Int64}
    (hp : ((stepAt t p).1.phase != Reviewing) = true) :
    (readMember st t p).passed = rowPasses (rowAt st.s.rows t.id p (stepAt t p).1.role) := by
  unfold readMember
  simp only [hp, ↓reduceIte]

/-- info: 'Workflow.JoinRules.member_wait_reloads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_wait_reloads

/-- info: 'Workflow.JoinRules.member_free_starts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_free_starts

/-- info: 'Workflow.JoinRules.stale_failure_reruns_both' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_failure_reruns_both

/-- info: 'Workflow.JoinRules.return_to_earliest_named' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_to_earliest_named

/-- info: 'Workflow.JoinRules.late_report_no_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms late_report_no_run

/-- info: 'Workflow.JoinRules.completion_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completion_passes

end Workflow.JoinRules
