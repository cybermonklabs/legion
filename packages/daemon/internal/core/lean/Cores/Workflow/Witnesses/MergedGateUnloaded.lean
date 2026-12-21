import Cores.Workflow.MergedGateCore
import Cores.Workflow.Witnesses.MergedGate
set_option maxErrors 100000

/-!
# MergedGateUnloaded: a Settle that loads no pull request takes the merge already made

LEGION's decision of 2026-12-17 05:01Z (INFRA-3570): the `Settle` loads the task's own pull request whenever the task
stands at its merge's gate, so a merge already made is taken at once and no merger start is owed. In the copy that is
the loader's contract on the state a `Settle` steps (`MergedGate.GatePullLoaded`), and `merged_gate_takes_merge` proves
the move takes the merge under it. Before LEGION's decision of 2026-12-18 01:51Z the move into a merge read the state's
pull request, so a `Settle` with no pull request loaded owed the merger here instead (this module was then the planted
fault `Faults/MergedGateUnloaded.lean`, which showed the contract was needed). The move now reads the moving task's own
pull request (`takesMergeAtMove s t`), so the take needs no pull request loaded in the state.

`unloadedCase` is `Witnesses.MergedGate`'s gate (`m` merges, waits at the gate, its own pull request merged to main,
the read of its head lacking `a`; `a` done) with no pull request in the state: the contract is broken, and the move
still takes `m`'s own merge, named by `m`'s own pull request #7 (`unloaded_takes_merge`). `control` is the contract-met
case, `loadedCase` (the same with `m`'s pull request loaded), which takes the same merge.
-/

namespace Workflow.Witnesses.MergedGateUnloaded

open Workflow Workflow.MergedGate Workflow.Witnesses.MergedGate

/-- The settle's stepping at `m`'s move with `m`'s own pull request loaded (the contract met). -/
def loadedCase : Stepping := { s := mergedLacking, effects := [], «at» := 100 }

/-- The same with no pull request in the state (the contract broken). -/
def unloadedCase : Stepping := { s := atGate lackingRead PullRequestMerged false default, effects := [], «at» := 100 }

/-- The broken contract: no pull request loaded for `m`, which waits at its merge's gate; the move takes `m`'s own merge
already made: `m` is verifying at its merge and `take_merge` names `m`'s own pull request #7. -/
theorem unloaded_takes_merge :
    MergedAtGate unloadedCase 1 ∧ ¬ GatePullLoaded unloadedCase.s ∧
    ((moveOn unloadedCase 1 default default default).s.tasks.getD 1 default).state = TaskVerifying ∧
    ((moveOn unloadedCase 1 default default default).effects.any fun f =>
      f.kind == EffectTakeMerge && f.step.task == "m" && f.merge.number == 7) = true ∧
    TakesMerge unloadedCase 1 default default default := by
  decide +kernel

/-- The control, the contract met: the same gate with `m`'s own pull request loaded; the move takes the merge. -/
theorem control :
    MergedAtGate loadedCase 1 ∧ GatePullLoaded loadedCase.s ∧ TakesMerge loadedCase 1 default default default := by
  decide +kernel

/-- A synthetic active take only records the move. The real settle starts from `loadedCase`, without the take. -/
theorem grouped_does_not_take :
    let x := { loadedCase with group := some { place := 1 } }
    MergedAtGate x 1 ∧ GatePullLoaded x.s ∧
      (moveOn x 1 default default default).group = some { place := 1, reported := true } ∧
      ¬ TakesMerge x 1 default default default := by
  decide +kernel

namespace RealEvents

private def implFor (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true }

private def gateMerge : LineStep := { mergeStep with claim := "LEG-7/merger" }

private def given (task role claim : String) (p entry : Int64) : Run :=
  { (default : Run) with task, role, claim, place := p, entry, given := true }

private def inputTask (id claim head : String) : Task :=
  { (default : Task) with id, line := [implFor claim], «at» := 1, state := TaskPassed,
    passedHead := head, joinedHead := head, joinedInputs := [{ key := s!"head:{id}", head }], readComparedKnown := true }

private def inputs : List Input := [{ key := "a", head := "a1" }, { key := "b", head := "b1" }]

private def attestReport (role claim key record body : String) (place : Int64) : Report :=
  { (default : Report) with key, claim, role, task := "c", generation := 3, serving := 3, entry := 1,
    commit := "c1", verdict := VerdictPass, body, record, version := 1,
    read := { task := "c", position := place, entry := 1, attempt := 1, head := "c1", inputs } }

def reportInput (joined : Bool) : State :=
  let c : Task := { (default : Task) with
    id := "c", «at» := 1, state := TaskRunning, needs := ["a", "b"], joinedHead := "c1", joinedInputs := inputs,
    joinAttempt := 1, pullState := PullRequestOpen, pullHead := "c1", pullRepo := "o/r", pullNumber := 12,
    line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true },
      { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-7/reviewer", attests := true,
        together := joined }, gateMerge] }
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true, movedAt := 100,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "c1", repo := "o/r", number := 12,
      task := "c", mergeState := MergeStateClean },
    tasks := [inputTask "a" "LEG-7/impl-a" "a1", inputTask "b" "LEG-7/impl-b" "b1", c],
    runs := [given "a" Implementer "LEG-7/impl-a" 1 1, given "b" Implementer "LEG-7/impl-b" 1 2,
      given "c" Tester "LEG-7/tester" 1 1] ++
      (if joined then [given "c" Reviewer "LEG-7/reviewer" 2 1] else []) }

def tested (joined : Bool) : State :=
  (step (reportInput joined) (NewReport 200 (attestReport Tester "LEG-7/tester" "c-pass" "rec-c" "{}" 1))).1

def reviewed (joined : Bool) : State :=
  let s := tested joined
  let row := { (default : Row) with task := "c", place := 2, role := Reviewer,
    decision := { (default : ReviewDecision) with state := DecisionApproved, head := "c1", person := true } }
  (step { s with rows := putRow s.rows row }
    (NewReport 300 (attestReport Reviewer "LEG-7/reviewer" "c-review" "rec-c-review" "{}" 2))).1

private def mergedAt (s : State) (i : Nat) : State :=
  { s with pullRequest.state := PullRequestMerged,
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
  { (default : PullRequest) with state := status, head, repo := "acme/widgets", number := 42,
    branch := "legion/LEG-7", workingCopy := "\"$LEGION_WORKSPACE\"" }

def heldInput (joined : Bool) : State :=
  let T : Task := { (default : Task) with
    id := "a", «at» := if joined then 1 else 2, state := TaskRunning,
    groupTaken := if joined then [1] else [],
    pullState := PullRequestOpen, pullRepo := "acme/widgets", pullNumber := 42, pullHead := "h2",
    line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "LEG-7/planner" },
      { implFor "LEG-7/implementer" with together := joined }, gateMerge] }
  let plan : Row := { (default : Row) with task := "a", place := 1, role := Planner,
    claim := "LEG-7/planner", commit := if joined then "h2" else "", completed := 100 }
  let impl : Row := { (default : Row) with task := "a", place := 2, role := Implementer, claim := "LEG-7/implementer",
    commit := "h2", completed := 200, record := "rec-impl", summary := "implemented", report := "{}", version := 1,
    session := "s-impl" }
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", owner := "LEG-1/architect", implementer := "LEG-7/implementer", generation := 3,
    tasks := [T], rows := [plan, impl], runs := [given "a" Planner "LEG-7/planner" 1 1,
      given "a" Implementer "LEG-7/implementer" 2 1], movedAt := 200, lastEffect := 1, attests := true,
    pullRequest := implPull "h1" PullRequestOpen }

def pulling (joined : Bool) : State :=
  (step (heldInput joined) (NewPullRequest 300 { task := "a", pullRequest := implPull "h2" PullRequestOpen,
    own := true, tells := false })).1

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

/-- info: 'Workflow.Witnesses.MergedGateUnloaded.grouped_does_not_take' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grouped_does_not_take
/-- info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.report_joined' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RealEvents.report_joined
/-- info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.report_serial' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RealEvents.report_serial
/-- info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.pull_request_joined' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RealEvents.pull_request_joined
/-- info: 'Workflow.Witnesses.MergedGateUnloaded.RealEvents.pull_request_serial' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms RealEvents.pull_request_serial

/-- info: 'Workflow.Witnesses.MergedGateUnloaded.unloaded_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unloaded_takes_merge
/-- info: 'Workflow.Witnesses.MergedGateUnloaded.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Witnesses.MergedGateUnloaded
