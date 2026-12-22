import Cores.Workflow.Step

/-!
# The real member paths into a merged task's gate

The report and pull request events finish the group while its merge gate is still shut. The next ordinary settle,
with the merged pull request loaded, takes the merge without a member's take. The otherwise identical serial
cases can take the merge in the pull request event itself.
-/

namespace Workflow.Witnesses.MergedGateUnloaded
open Workflow

namespace RealEvents

private def implFor (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true }

private def gateMerge : LineStep :=
  { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }

private def given (task role claim : String) (p entry : Int64) : Run :=
  { (default : Run) with task, role, claim, place := p, entry, given := true }

private def inputTask (id claim head : String) : Task :=
  { (default : Task) with
    id, line := [implFor claim], «at» := 1, state := TaskPassed,
    passedHead := head, joinedHead := head, joinedInputs := [{ key := s!"head:{id}", head }], readComparedKnown := true }

private def inputs : List Input := [{ key := "a", head := "a1" }, { key := "b", head := "b1" }]

private def attestReport (role claim key record body : String) (place : Int64) : Report :=
  { (default : Report) with
    key, claim, role, task := "c", generation := 3, serving := 3, entry := 1,
    commit := "c1", verdict := VerdictPass, body, record, version := 1,
    read := { task := "c", position := place, entry := 1, attempt := 1, head := "c1", inputs } }

def reportInput (joined : Bool) : State :=
  let c : Task := { (default : Task) with
    id := "c", «at» := 1, state := TaskRunning, needs := ["a", "b"], joinedHead := "c1", joinedInputs := inputs,
    joinAttempt := 1, pullState := PullRequestOpen, pullHead := "c1", pullRepo := "o/r", pullNumber := 12,
    line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true },
      { (default : LineStep) with
        phase := Reviewing, role := Reviewer, claim := "LEG-7/reviewer", attests := true, together := joined }, gateMerge] }
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true, movedAt := 100,
    pullRequest := { (default : PullRequest) with
      state := PullRequestOpen, head := "c1", repo := "o/r", number := 12, task := "c", mergeState := MergeStateClean },
    tasks := [inputTask "a" "LEG-7/impl-a" "a1", inputTask "b" "LEG-7/impl-b" "b1", c],
    runs := [given "a" Implementer "LEG-7/impl-a" 1 1, given "b" Implementer "LEG-7/impl-b" 1 2,
      given "c" Tester "LEG-7/tester" 1 1] ++
      (if joined then [given "c" Reviewer "LEG-7/reviewer" 2 1] else []) }

def tested (joined : Bool) : State :=
  (step (reportInput joined) (NewReport 200 (attestReport Tester "LEG-7/tester" "c-pass" "rec-c" "{}" 1))).1

def reviewed (joined : Bool) : State :=
  let s := tested joined
  let row := { (default : Row) with
    task := "c", place := 2, role := Reviewer,
    decision := { (default : ReviewDecision) with state := DecisionApproved, head := "c1", person := true } }
  (step { s with rows := putRow s.rows row }
    (NewReport 300 (attestReport Reviewer "LEG-7/reviewer" "c-review" "rec-c-review" "{}" 2))).1

private def mergedAt (s : State) (i : Nat) : State :=
  { s with
    pullRequest.state := PullRequestMerged
    tasks := s.tasks.set i { s.tasks.getD i default with pullState := PullRequestMerged } }

private def takes (s : State) (effects : List Effect) (i : Nat) (task repo : String) (number : Int64) : Prop :=
  let T := s.tasks.getD i default
  T.«at» = 3 ∧ T.state = TaskVerifying ∧ T.wait = "" ∧ T.pass = 0 ∧
    ((effects.filter (·.kind == EffectTakeMerge)).map (fun f => (f.step.task, f.step.place, f.merge.repo, f.merge.number))) =
      [(task, 3, repo, number)]

instance (s : State) (effects : List Effect) (i : Nat) (task repo : String) (number : Int64) :
    Decidable (takes s effects i task repo number) := by unfold takes; infer_instance

/-- The actual tester and reviewer reports record the joined completion. The merge is taken by `NewSettle`. -/
theorem report_joined :
    let c0 := (tested true).tasks.getD 2 default
    let s := reviewed true
    let c := s.tasks.getD 2 default
    let out := step (mergedAt s 2) (NewSettle 400)
    c0.«at» = 1 ∧ c0.groupTaken = [1] ∧ (s.tasks.getD 0 default).state = TaskDone ∧
      (s.tasks.getD 1 default).state = TaskDone ∧ c.state = TaskRunning ∧ c.«at» = 2 ∧
      c.wait = WaitAttestation ∧ c.passedHead = "c1" ∧ takes out.1 out.2 2 "c" "o/r" 12 := by
  decide +kernel

theorem report_serial :
    let s := reviewed false
    let out := step (mergedAt s 2) (NewSettle 400)
    ((tested false).tasks.getD 2 default).«at» = 2 ∧
      (s.tasks.getD 2 default).wait = WaitAttestation ∧ takes out.1 out.2 2 "c" "o/r" 12 := by
  decide +kernel

private def implPull (head status : String) : PullRequest :=
  { (default : PullRequest) with
    state := status, head, repo := "acme/widgets", number := 42,
    branch := "legion/LEG-7", workingCopy := "\"$LEGION_WORKSPACE\"" }

def heldInput (joined : Bool) : State :=
  let T : Task := { (default : Task) with
    id := "a", «at» := if joined then 1 else 2, state := TaskRunning,
    groupTaken := if joined then [1] else [],
    pullState := PullRequestOpen, pullRepo := "acme/widgets", pullNumber := 42, pullHead := "h2",
    line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "LEG-7/planner" },
      { implFor "LEG-7/implementer" with together := joined }, gateMerge] }
  let plan : Row := { (default : Row) with
    task := "a", place := 1, role := Planner, claim := "LEG-7/planner",
    commit := (if joined then "h2" else ""), completed := 100 }
  let impl : Row := { (default : Row) with
    task := "a", place := 2, role := Implementer, claim := "LEG-7/implementer",
    commit := "h2", completed := 200, record := "rec-impl", summary := "implemented", report := "{}", version := 1,
    session := "s-impl" }
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", owner := "LEG-1/architect", implementer := "LEG-7/implementer", generation := 3,
    tasks := [T], rows := [plan, impl], runs := [given "a" Planner "LEG-7/planner" 1 1,
      given "a" Implementer "LEG-7/implementer" 2 1], movedAt := 200, lastEffect := 1, attests := true,
    pullRequest := implPull "h1" PullRequestOpen }

def pulling (joined : Bool) : State :=
  (step (heldInput joined) (NewPullRequest 300 {
    task := "a", pullRequest := implPull "h2" PullRequestOpen, own := true, tells := false })).1

def merged (joined : Bool) : State × List Effect :=
  let s := pulling joined
  step { s with tasks := s.tasks.set 0 { s.tasks.getD 0 default with pullState := PullRequestMerged } }
    (NewPullRequest 400 { task := "a", pullRequest := implPull "h2" PullRequestMerged, own := true, tells := false })

/-- The actual pull request takes the member's held completion; the ordinary settle takes the later merge. -/
theorem pull_request_joined :
    let a := (pulling true).tasks.getD 0 default
    let mre := merged true
    let out := step mre.1 (NewSettle 400)
    a.«at» = 2 ∧ a.wait = WaitAttestation ∧ a.groupTaken = [] ∧
      (mre.1.tasks.getD 0 default).wait = WaitAttestation ∧ mre.2 = [] ∧ takes out.1 out.2 0 "a" "acme/widgets" 42 := by
  decide +kernel

/-- The serial pull request takes the merge earlier, so count the effect across the two events. -/
theorem pull_request_serial :
    let mre := merged false
    let out := step mre.1 (NewSettle 400)
    ((pulling false).tasks.getD 0 default).wait = WaitAttestation ∧
      takes out.1 (mre.2 ++ out.2) 0 "a" "acme/widgets" 42 := by
  decide +kernel

end RealEvents

/--
info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.report_joined' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms RealEvents.report_joined
/--
info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.report_serial' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms RealEvents.report_serial
/--
info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.pull_request_joined' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms RealEvents.pull_request_joined
/--
info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.pull_request_serial' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms RealEvents.pull_request_serial

namespace HeldTake

private def merge : LineStep := { (default : LineStep) with
  role := Merger, phase := Merging, claim := "m" }

private def task : Task := { (default : Task) with
  id := "a", «at» := 1, line := [merge], state := TaskRunning, wait := WaitAgent
  pullState := PullRequestMerged }

private def waiter : AgentWaiter := { (default : AgentWaiter) with
  task := "a", place := 1, role := Merger, claim := "m", claimAgent := "m", episode := 1, generation := 3
  start := { (default : Owe) with task := "a", place := 1, role := Merger, phase := Merging, claim := "m" } }

private def own : AgentOccupant :=
  { task := "a", place := 1, agent := "", claimAgent := "m", childrenHeld := false }

private def other : AgentOccupant :=
  { task := "b", place := 1, agent := "", claimAgent := "x", childrenHeld := false }

private def input (closeHeld : Bool) : State := { (default : State) with
  issue := "L-7", generation := 3, lastEffect := 1, tasks := [task], agentWaiters := [waiter]
  runningAgentsKnown := true, runningAgents := [own, other], closeHeld }

/-- Taking the already-merged work clears only its own occupant, even when started from an agent wait. -/
theorem held_take_witness :
    let s := input false
    let out := agentAvailable s 200 s.generation none
    invalidAgentWait s waiter = "" ∧ agentWaitReady s 0 = true ∧
      out.2.map (·.kind) = [EffectClose, EffectTakeMerge] ∧
      (out.1.tasks.getD 0 default).state = TaskVerifying ∧ out.1.runningAgents = [other] ∧
      out.1.runningAgents ≠ s.runningAgents := by
  decide +kernel

/-- A close hold prevents the take. The ordinary owed start keeps an occupant at the task's own place. -/
theorem untaken_control :
    let s := input true
    let out := agentAvailable s 200 s.generation none
    out.2.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen, EffectTellCloseHolds] ∧
      (out.1.tasks.getD 0 default).state = TaskRunning ∧
      out.1.runningAgents.any (fun a => a.task == task.id && a.place == task.«at») = true := by
  decide +kernel

/--
info: 'Workflow.Witnesses.MergedGateUnloaded.HeldTake.held_take_witness' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms held_take_witness
/--
info: 'Workflow.Witnesses.MergedGateUnloaded.HeldTake.untaken_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms untaken_control

end HeldTake

end Workflow.Witnesses.MergedGateUnloaded
