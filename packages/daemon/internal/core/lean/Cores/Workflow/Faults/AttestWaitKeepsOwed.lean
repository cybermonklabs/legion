import Cores.Workflow.StartAgentRelease
import Cores.Workflow.StartAgentReport
import Cores.Workflow.Witnesses.Restated

/-!
# AttestWaitKeepsOwed: the attestation wait leaves an owed start behind the occupant it forgets

`waitAttestation` here is the copy's before LEGION's decision of 2026-12-16 17:05Z: it forgets the task's occupant and
makes it wait for its attestation, but keeps the starts still owed at the task's place and role. A task that runs and
is owed a start at its place is still a live start (`LiveTask`), so it reserves an agent that no occupant holds any
more: the busy read of every other task sees that agent free, and a second start of it follows. INFRA-6532 found it
while proving the per-agent invariant through every event (`StartAgentMove.lean`); the copy's `waitAttestation` now
withdraws those starts (entry superseded) before it forgets the occupant, as an entry does before it waits for an
agent.

Three runs reach the wait with a start still owed, each on `Witnesses.gatedState` (task `a` at its tester step of an
attesting line that merges, task `z` keeping the merge's gate shut), each kept here as a planted fault with its control:

- `moveOn`: the tester's pass moved on and held at the gate (`moveOn_fires`, refuting `MoveOnKeeps`; `moveOn_fixed`).
- `pullRequestEvent`: the implementation's own pull request moves `a` on, held at the gate (`pullRequest_fires`,
  refuting `PullRequestKeeps`; `pullRequest_fixed`).
- `report`: the tester reports entry 2 while the start of its entry 1 is still owed. `report` closes only the starts of
  the run it names, so the held pass meets the leftover start (`report_reaches_wait`: the fixed copy withdraws it, a
  moot of effect 1; `report_fixed`). The old `report` is the copy's `report` with `moveOn` as below; it is not copied
  here (170 lines), and the wait it reaches is the one `waitOld_breaks` refutes, on the stepping `report` hands it.

The statements refuted are the per-event ones the copy meets: `moveOn_keeps`, `pullRequest_keeps`, and for the wait
alone `waitAttestation_keeps` (`StartAgentMove.lean`, `StartAgentRelease.lean`).
-/

namespace Workflow.Faults.AttestWaitKeepsOwed

open Workflow Workflow.Witnesses

/-! ## The three runs (INFRA-6532's counterexamples, found 2026-12-16)

Task `a` stands at the tester step (place 2) of an attesting plan whose line merges; task `z` keeps the merge's gate
shut (`Witnesses.gatedState`). The core owes `a` its tester start at place 2, not yet delivered; `a` runs with no wait,
under its own occupant. -/

def occA : AgentOccupant := { task := "a", place := 2, agent := "", claimAgent := "t", childrenHeld := false }
def occZ : AgentOccupant := { task := "z", place := 1, agent := "", claimAgent := "q", childrenHeld := false }

/-- The core owes `a` its tester start at place 2 (entry 1), not yet delivered. -/
def owedA : Owed := { (default : Owed) with effect := 1, claim := "t", task := "a", place := 2, role := Tester, entry := 1 }

def cexState : State :=
  { gatedState with runningAgentsKnown := true, runningAgents := [occA, occZ], owed := [owedA], lastEffect := 1 }

def cexStepping : Stepping := { s := cexState, effects := [], «at» := 200 }

def cexReportState : State :=
  { cexState with runs := gatedState.runs ++ [{ gatedRun 2 Tester "t" with entry := 2 }] }

def cexReport : Report := { gatedReport with entry := 2 }

def prLine : List LineStep := [lineStep Implementing Implementer "i" true, lineStep Merging Merger "m"]

def prOpen : PullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" }

def prState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, pullRequest := prOpen,
  tasks := [
    { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line := prLine },
    { (default : Task) with id := "z", «at» := 1, state := TaskRunning, line := [lineStep Planning Planner "q"] }],
  runs := [gatedRun 1 Implementer "i"],
  rows := [{ (default : Row) with task := "a", place := 1, role := Implementer, claim := "i", commit := "h2" }],
  owed := [{ (default : Owed) with effect := 1, claim := "i", task := "a", place := 1, role := Implementer, entry := 1 }],
  runningAgentsKnown := true,
  runningAgents := [{ occA with place := 1, claimAgent := "i" }, occZ],
  lastEffect := 1 }

/-- The implementation's own pull request: `prState` holds it (`prOpen`'s Repo and Number), so the core derives Own
(`State.ownsPullRequest`, INFRA-6532's slice S1). -/
def prEvent : PullRequestEvent := { (default : PullRequestEvent) with task := "a", pullRequest := prOpen }

/-! ## The copy after the decision keeps the invariant on the same runs -/

/-- Control on the fixed copy: the same move withdraws `a`'s owed start, so the invariant holds after it. -/
theorem moveOn_fixed :
    0 < cexStepping.s.tasks.length ∧ AgentInv cexStepping.s ∧
    (passAttested cexStepping 0).1 = true ∧
    ((moveOn cexStepping 0 default default default).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (moveOn cexStepping 0 default default default).s.owed = [] ∧
    (moveOn cexStepping 0 default default default).s.runningAgents = [occZ] ∧
    AgentInv (moveOn cexStepping 0 default default default).s := by
  refine ⟨by decide, ⟨?_, ?_, ?_⟩, ?_, ?_, ?_, ?_, ⟨?_, ?_, ?_⟩⟩
  all_goals first
    | decide +kernel
    | (unfold C5Frames.DistinctTasks; decide +kernel)

/-- Control on the fixed copy: the held pass withdraws the start still owed for entry 1 (a moot), and the invariant
holds after the report. -/
theorem report_fixed :
    AgentInv cexReportState ∧
    (report cexReportState 200 cexReport).2.any (·.kind == EffectMoot) = true ∧
    ((report cexReportState 200 cexReport).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (report cexReportState 200 cexReport).1.owed = [] ∧
    (report cexReportState 200 cexReport).1.runningAgents = [occZ] ∧
    AgentInv (report cexReportState 200 cexReport).1 := by
  refine ⟨⟨?_, ?_, ?_⟩, ?_, ?_, ?_, ?_, ⟨?_, ?_, ?_⟩⟩
  all_goals first
    | decide +kernel
    | (unfold C5Frames.DistinctTasks; decide +kernel)

/-- Control on the fixed copy: the pull request's move withdraws `a`'s owed start, and the invariant holds. -/
theorem pullRequest_fixed :
    AgentInv prState ∧
    ((pullRequestEvent prState 300 prEvent).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (pullRequestEvent prState 300 prEvent).1.owed = [] ∧
    (pullRequestEvent prState 300 prEvent).1.runningAgents = [occZ] ∧
    AgentInv (pullRequestEvent prState 300 prEvent).1 := by
  refine ⟨⟨?_, ?_, ?_⟩, ?_, ?_, ?_, ⟨?_, ?_, ?_⟩⟩
  all_goals first
    | decide +kernel
    | (unfold C5Frames.DistinctTasks; decide +kernel)


/-- The copy's `waitAttestation` before the decision: the occupant forgotten and the wait set, the owed starts kept. -/
def waitOld (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait != WaitAttestation then
    let st := forgetRunningAgent st t.id
    { st with s.tasks := putTask st.s.tasks ti { t with wait := WaitAttestation } }
  else st

/-- The copy's `passAttested` with `waitOld`. -/
def passOld (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitOld st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

/-- The copy's `moveOn` with `passOld`; past the pass, as the merged copy (`moveOnWithApproval` with no approval to
bind: `moveOn` binds none), a task that leaves its place moots each start still owed to it there. -/
def moveOnOld (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping :=
    Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passOld st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at») Core.NoLongerWanted
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The copy's `pullRequestEvent` (merged: `Step.lean:1203-1250`) with `moveOnOld`: the pull request the gate keeps
(`gatePull`), the merger told off implementing (`tellMerger`), a passed task moved by nothing, the row of the step the
task stands at (`stepRow`, main's 86d67ff9), and a pull request that can change no more ending the hold. -/
def pullRequestOld (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !s.ownsPullRequest p.pullRequest then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := gatePull s.pullRequest p }
  let (ti, found) := taskIndex s.tasks p.task
  if !found then
    return (st.s, [])
  if standing (s.tasks.getD ti default) != Implementing then
    st := tellMerger st ti
    return (st.s, st.effects)
  let t := s.tasks.getD ti default
  if stepsPassed t then
    return (st.s, [])
  let row := stepRow s t
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1
        st := applyOnMain st «at» ti { word, version := row.version, role := row.role, session := row.session,
                                       head := row.commit, verdict := row.verdict, summary := row.summary,
                                       body := row.report } ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOnOld st ti { word, version := row.version, role := row.role, session := row.session,
                               head := row.commit, verdict := row.verdict, summary := row.summary,
                               body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-! ## The statements, met by the copy -/

/-- The attestation wait keeps the per-agent invariant. -/
def WaitKeepsInv (wait : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, ti < st.s.tasks.length → AgentInv st.s → AgentInv (wait st ti).s

/-- A move on keeps the per-agent invariant. -/
def MoveOnKeeps (mv : Stepping → Nat → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti c n w, ti < st.s.tasks.length → AgentInv st.s → AgentInv (mv st ti c n w).s

/-- A pull request event keeps the per-agent invariant. -/
def PullRequestKeeps (pr : State → Core.Time → PullRequestEvent → State × List Effect) : Prop :=
  ∀ s at_ p, AgentInv s → AgentInv (pr s at_ p).1

theorem wait_control : WaitKeepsInv waitAttestation := fun st ti hti h => waitAttestation_keeps st ti hti h

theorem moveOn_control : MoveOnKeeps moveOn := fun st ti c n w hti h => moveOn_keeps st ti c n w hti h

theorem pullRequest_control : PullRequestKeeps pullRequestEvent := fun s at_ p h => pullRequest_keeps s at_ p h

/-! ## The faults -/

/-- The old wait on `a` at its tester place, owed its start there: the start stays owed with no occupant. -/
theorem waitOld_breaks :
    AgentInv cexStepping.s ∧ (waitOld cexStepping 0).s.owed = [owedA] ∧
      (waitOld cexStepping 0).s.runningAgents = [occZ] ∧ ¬ AgentInv (waitOld cexStepping 0).s := by
  refine ⟨⟨?_, ?_, ?_⟩, ?_, ?_, ?_⟩
  all_goals first
    | decide +kernel
    | (unfold C5Frames.DistinctTasks; decide +kernel)
    | (intro h; exact absurd h.1 (by decide +kernel))

/-- CLOSED: `WaitKeepsInv` refuses the old wait. -/
theorem wait_refutes : ¬ WaitKeepsInv waitOld := fun h =>
  waitOld_breaks.2.2.2 (h cexStepping 0 (by decide) waitOld_breaks.1)

/-- The tester's pass held at the gate through the old move: `a` waits for its attestation, owed its start with no
occupant. -/
theorem moveOn_fires :
    AgentInv cexStepping.s ∧
    ((moveOnOld cexStepping 0 default default default).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (moveOnOld cexStepping 0 default default default).s.owed = [owedA] ∧
    (moveOnOld cexStepping 0 default default default).s.runningAgents = [occZ] ∧
    ¬ AgentInv (moveOnOld cexStepping 0 default default default).s := by
  refine ⟨⟨?_, ?_, ?_⟩, ?_, ?_, ?_, ?_⟩
  all_goals first
    | decide +kernel
    | (unfold C5Frames.DistinctTasks; decide +kernel)
    | (intro h; exact absurd h.1 (by decide +kernel))

/-- CLOSED: `MoveOnKeeps` refuses the old move. -/
theorem moveOn_refutes : ¬ MoveOnKeeps moveOnOld := fun h =>
  moveOn_fires.2.2.2.2 (h cexStepping 0 default default default (by decide) moveOn_fires.1)

/-- The implementation's pull request held at the gate through the old move. -/
theorem pullRequest_fires :
    AgentInv prState ∧
    ((pullRequestOld prState 300 prEvent).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (pullRequestOld prState 300 prEvent).1.owed = prState.owed ∧
    (pullRequestOld prState 300 prEvent).1.runningAgents = [occZ] ∧
    ¬ AgentInv (pullRequestOld prState 300 prEvent).1 := by
  refine ⟨⟨?_, ?_, ?_⟩, ?_, ?_, ?_, ?_⟩
  all_goals first
    | decide +kernel
    | (unfold C5Frames.DistinctTasks; decide +kernel)
    | (intro h; exact absurd h.1 (by decide +kernel))

/-- CLOSED: `PullRequestKeeps` refuses the old pull request event. -/
theorem pullRequest_refutes : ¬ PullRequestKeeps pullRequestOld := fun h =>
  pullRequest_fires.2.2.2.2 (h prState 300 prEvent pullRequest_fires.1)

/-- The report run reaches the wait with the start of entry 1 still owed: the copy's held pass withdraws it (a moot
of its effect, 1), which the old wait would have left. -/
theorem report_reaches_wait :
    AgentInv cexReportState ∧
    (report cexReportState 200 cexReport).2.any (fun f => f.kind == EffectMoot && f.moot.episode == 1) = true ∧
    ((report cexReportState 200 cexReport).1.tasks.getD 0 default).wait = WaitAttestation := by
  refine ⟨⟨?_, ?_, ?_⟩, ?_, ?_⟩
  all_goals first
    | decide +kernel
    | (unfold C5Frames.DistinctTasks; decide +kernel)

/-! ## The controls on the copy: the same runs keep the invariant, the start withdrawn -/

theorem moveOn_fixed_control :
    ((moveOn cexStepping 0 default default default).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (moveOn cexStepping 0 default default default).s.owed = [] ∧
    AgentInv (moveOn cexStepping 0 default default default).s :=
  ⟨moveOn_fixed.2.2.2.1, moveOn_fixed.2.2.2.2.1, moveOn_fixed.2.2.2.2.2.2⟩

theorem pullRequest_fixed_control :
    ((pullRequestEvent prState 300 prEvent).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (pullRequestEvent prState 300 prEvent).1.owed = [] ∧ AgentInv (pullRequestEvent prState 300 prEvent).1 :=
  ⟨pullRequest_fixed.2.1, pullRequest_fixed.2.2.1, pullRequest_fixed.2.2.2.2⟩

theorem report_fixed_control :
    (report cexReportState 200 cexReport).1.owed = [] ∧ AgentInv (report cexReportState 200 cexReport).1 :=
  ⟨report_fixed.2.2.2.1, report_fixed.2.2.2.2.2⟩

/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.wait_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wait_refutes
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.moveOn_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_refutes
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.pullRequest_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequest_refutes
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.report_reaches_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_reaches_wait
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.wait_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wait_control
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.moveOn_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_control
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.pullRequest_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequest_control
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.moveOn_fixed_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_fixed_control
/--
info: 'Workflow.Faults.AttestWaitKeepsOwed.pullRequest_fixed_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms pullRequest_fixed_control
/-- info: 'Workflow.Faults.AttestWaitKeepsOwed.report_fixed_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_fixed_control

end Workflow.Faults.AttestWaitKeepsOwed
